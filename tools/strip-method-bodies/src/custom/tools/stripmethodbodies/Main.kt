// SPDX-FileCopyrightText: The halogenOS Project
// SPDX-License-Identifier: Apache-2.0

@file:JvmName("Main")

package custom.tools.stripmethodbodies

import com.github.javaparser.JavaParser
import com.github.javaparser.JavaToken
import com.github.javaparser.ParserConfiguration
import com.github.javaparser.ParserConfiguration.LanguageLevel
import com.github.javaparser.ast.CompilationUnit
import com.github.javaparser.ast.body.AnnotationDeclaration
import com.github.javaparser.ast.body.ConstructorDeclaration
import com.github.javaparser.ast.body.MethodDeclaration
import com.github.javaparser.ast.body.TypeDeclaration
import com.github.javaparser.ast.stmt.BlockStmt
import com.github.javaparser.ast.stmt.SynchronizedStmt
import java.nio.file.Files
import java.nio.file.Path
import java.util.Collections
import java.util.IdentityHashMap
import java.util.stream.Collectors
import java.util.zip.ZipFile
import kotlin.io.path.Path
import kotlin.io.path.createDirectories
import kotlin.io.path.extension
import kotlin.io.path.isRegularFile
import kotlin.io.path.readBytes
import kotlin.io.path.readLines
import kotlin.io.path.writeBytes
import kotlin.jvm.optionals.getOrNull

/**
 * The annotations that turn the annotation class marked with them into a typedef, as listed by
 * `AnnotationItem.isTypeDefAnnotation` in
 * tools/metalava/metalava-model/src/main/java/com/android/tools/metalava/model/AnnotationItem.kt
 * (checked on 2026-11-14 at tools/metalava e33bb96bcd).
 */
private val TYPEDEF_ANNOTATIONS =
    setOf(
        "android.annotation.IntDef",
        "android.annotation.LongDef",
        "android.annotation.StringDef",
        "androidx.annotation.IntDef",
        "androidx.annotation.LongDef",
        "androidx.annotation.StringDef",
    )

/**
 * The simple names of [TYPEDEF_ANNOTATIONS]. A match by simple name can only leave more bodies in
 * the copies than metalava reads.
 */
private val TYPEDEF_ANNOTATION_NAMES =
    TYPEDEF_ANNOTATIONS.map { it.substringAfterLast('.') }.toSet()

/**
 * Writes the copies of the sources read by metalava, with the method and constructor bodies emptied
 * except those read by metalava.
 *
 * The arguments are the directory of the copies, the copy list and the srcjars read by metalava.
 * The copy list contains the path of each source, followed on the next line by the path of the copy
 * made from it.
 *
 * A copy is written only when its content changed. So an edit inside a body leaves the copies, and
 * the metalava runs that read them, up to date. Files in the directory of the copies that are
 * missing from the copy list are deleted. Metalava then does not find a class whose source was
 * deleted.
 */
fun main(args: Array<String>) {
  require(args.size >= 2) { "usage: strip-method-bodies <copy directory> <copy list> [srcjar...]" }
  val parser = JavaSourceParser()
  val copyDirectory = Path(args[0])
  val copies = readCopyList(Path(args[1]))
  val srcjars = args.drop(2).map(::Path)

  val typedefs =
      copies
          .map { it.source }
          .filter { it.isJava }
          .parallelStream()
          .flatMap { parser.findTypedefNames(it.toString(), it.readBytes()).stream() }
          .collect(Collectors.toSet()) +
          srcjars
              .parallelStream()
              .flatMap { findTypedefNamesInSrcjar(it, parser).stream() }
              .collect(Collectors.toSet())
  copies.parallelStream().forEach { it.writeIfChanged(parser.readStripped(it.source, typedefs)) }
  deleteFilesOutside(copyDirectory, copies.map { it.copy }.toSet())
}

private data class SourceCopy(val source: Path, val copy: Path) {
  init {
    require(source.toString().isNotEmpty() && copy.toString().isNotEmpty()) {
      "empty path in the copy list: '$source' to '$copy'"
    }
  }

  /**
   * Writes [content] unless the copy already contains it. An unchanged copy has its old time stamp.
   */
  fun writeIfChanged(content: ByteArray) {
    if (copy.isRegularFile() && copy.readBytes().contentEquals(content)) return
    copy.parent.createDirectories()
    copy.writeBytes(content)
  }
}

private fun readCopyList(file: Path): List<SourceCopy> {
  val lines = file.readLines()
  require(lines.size % 2 == 0) { "$file: the last source has no path of a copy" }
  return lines.chunked(2) { (source, copy) -> SourceCopy(source = Path(source), copy = Path(copy)) }
}

/** Deletes the files in [directory] that are not in [copies], and the directories left empty. */
private fun deleteFilesOutside(directory: Path, copies: Set<Path>) {
  for (file in directory.toFile().walkBottomUp()) {
    val path = file.toPath()
    val isEmptyDirectory =
        file.isDirectory && path != directory && Files.list(path).use { it.findAny().isEmpty }
    if ((file.isFile && path !in copies) || isEmptyDirectory) Files.delete(path)
  }
}

private val Path.isJava
  get() = extension == "java"

/** Names of the annotation classes declared as typedefs by the Java sources in [srcjar]. */
private fun findTypedefNamesInSrcjar(srcjar: Path, parser: JavaSourceParser): Set<String> =
    ZipFile(srcjar.toFile()).use { zip ->
      zip.stream()
          .filter { it.name.endsWith(".java") }
          .flatMap { entry ->
            val content = zip.getInputStream(entry).use { it.readBytes() }
            parser.findTypedefNames("$srcjar!${entry.name}", content).stream()
          }
          .collect(Collectors.toSet())
    }

/**
 * Parses Java sources at the newest language level of the parser. A module can compile its sources
 * at a newer Java version than the one given to metalava, which reads them all the same.
 */
private class JavaSourceParser {
  private val parsers =
      ThreadLocal.withInitial {
        JavaParser(
            ParserConfiguration()
                .setLanguageLevel(LanguageLevel.BLEEDING_EDGE)
                .setAttributeComments(false)
        )
      }

  /** Names of the annotation classes declared as typedefs by the Java source [content]. */
  fun findTypedefNames(origin: String, content: ByteArray): List<String> {
    val text = decode(origin, content)
    // Only a file that contains the name of a typedef annotation can declare a typedef.
    if (TYPEDEF_ANNOTATION_NAMES.none { it in text }) return emptyList()
    return parse(origin, text)
        .findAll(AnnotationDeclaration::class.java)
        .filter { declaration ->
          declaration.annotations.any { it.name.identifier in TYPEDEF_ANNOTATION_NAMES }
        }
        .map { it.nameAsString }
  }

  /** Reads [source], with the bodies emptied when it is a Java source. */
  fun readStripped(source: Path, typedefs: Set<String>): ByteArray {
    val content = source.readBytes()
    if (!source.isJava) return content
    val origin = source.toString()
    return emptyBodies(parse(origin, decode(origin, content)), typedefs).encodeToByteArray()
  }

  private fun parse(origin: String, text: String): CompilationUnit {
    val result = parsers.get().parse(text)
    return result.result.getOrNull()?.takeIf { result.isSuccessful }
        ?: error(
            "$origin: does not parse: ${result.problems.joinToString("; ") { it.verboseMessage }}"
        )
  }

  private fun decode(origin: String, content: ByteArray): String =
      try {
        content.decodeToString(throwOnInvalidSequence = true)
      } catch (e: CharacterCodingException) {
        throw IllegalStateException("$origin: is not UTF-8", e)
      }
}

/**
 * Returns the text of [unit] with the bodies emptied except those read by metalava. An emptied body
 * still contains its line breaks. Every declaration is on the same line as in the source.
 */
private fun emptyBodies(unit: CompilationUnit, typedefs: Set<String>): String {
  val emptied = Collections.newSetFromMap(IdentityHashMap<JavaToken, Boolean>())
  for (body in unit.types.flatMap { it.findBodiesUnreadByMetalava(typedefs) }) {
    emptied += body.tokenRange.get().drop(1).dropLast(1)
  }
  return unit.tokenRange.get().joinToString("") { token ->
    if (token in emptied) token.text.filter { it == '\n' || it == '\r' } else token.text
  }
}

/**
 * The bodies not read by metalava of the methods and constructors in this type and its member
 * types.
 */
private fun TypeDeclaration<*>.findBodiesUnreadByMetalava(typedefs: Set<String>): List<BlockStmt> =
    members.flatMap { member ->
      when (member) {
        is TypeDeclaration<*> -> member.findBodiesUnreadByMetalava(typedefs)
        is ConstructorDeclaration -> listOf(member.body)
        is MethodDeclaration ->
            listOfNotNull(member.body.getOrNull()).filterNot {
              member.bodyIsReadByMetalava(typedefs)
            }
        else -> emptyList()
      }
    }

/**
 * Metalava reads the body of a method with a synchronized block, reported by API lint. It also
 * reads the body of a method returning a typedef, and it checks the constants returned by that
 * method against the typedef. These are the Java readers of `CallableBody` in
 * tools/metalava/metalava-model/src/main/java/com/android/tools/metalava/model/CallableBody.kt,
 * `findVisiblySynchronizedLocations` and `verifyReturnedConstants`, implemented in
 * `PsiCallableBody` of tools/metalava/metalava-model-psi (checked on 2026-11-14 at tools/metalava
 * e33bb96bcd). Metalava does not read constructor bodies of Java sources.
 */
private fun MethodDeclaration.bodyIsReadByMetalava(typedefs: Set<String>) =
    findFirst(SynchronizedStmt::class.java).isPresent ||
        annotations.any { it.name.identifier in typedefs }
