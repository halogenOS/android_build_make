// SPDX-FileCopyrightText: The halogenOS Project
// SPDX-License-Identifier: Apache-2.0

// compliance_unfreefiles checks the license metadata of the installed files of a product and writes
// unfree-files.json: the unfree files, which the dist package leaves out, together with the public
// source that each one is fetched from.
//
//	compliance_unfreefiles -o unfree-files.json {-licensed <name>:<file>:<meta_lic>} {-unlicensed <name>:<file>}
//
// -licensed names an installed file with its license metadata, -unlicensed an installed file that
// has none. <name> is the path of the file in the product directory, <file> the path the file is
// read from. The signing run reads the files it signed again from its own output directory and
// all others from the output directory of the build, so the name cannot be derived from <file>.
// Arguments can also come from a response file, @<file>. Symlinks and directories have no content
// and need no license. The command fails for a file without license metadata, for an unfree file
// found in no public source and for a file of an archive declared without a SHA-256, naming every
// such file.
package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"

	"google.golang.org/protobuf/encoding/prototext"

	"android/soong/compliance/filedigest"
	"android/soong/compliance/license_metadata_proto"
	"android/soong/response"
)

// unfreeLicenseKind is the license_kind module that marks a file as unfree.
const unfreeLicenseKind = "unfree"

// systemPartition is the partition whose image also has the root directory.
const systemPartition = "system"

// unfreeFilesFormat is the version of the format of unfree-files.json. Format 2 adds image
// archive sources and the delta files of our edits, format 3 the fixups of extract-utils.
const unfreeFilesFormat = 3

// unfreeFiles is the content of unfree-files.json.
type unfreeFiles struct {
	Format  int            `json:"format"`
	Sources []publicSource `json:"sources"`
	Files   []unfreeFile   `json:"files"`
}

type publicSource struct {
	Name         string         `json:"name"`
	Git          *gitRepository `json:"git,omitempty"`
	Archive      *archive       `json:"archive,omitempty"`
	ImageArchive *imageArchive  `json:"image_archive,omitempty"`
}

type gitRepository struct {
	Url    string `json:"url"`
	Commit string `json:"commit"`
}

type archive struct {
	Url    string `json:"url"`
	Sha256 string `json:"sha256"`
	// Size is the length of the archive in bytes.
	Size int64 `json:"size"`
}

// imageArchive is a 7z archive of partition images split into parts. Each part is listed like an
// archive.
type imageArchive struct {
	Parts []archive `json:"parts"`
}

type unfreeFile struct {
	// Partition and Path are where the file lies in the built image, Path relative to the root of
	// the filesystem of that image.
	Partition string `json:"partition"`
	Path      string `json:"path"`
	// Tree is the file in the source tree that the build installed from: our copy of the file of
	// the public source, which can carry our edits.
	Tree       string `json:"tree"`
	Source     string `json:"source"`
	SourcePath string `json:"source_path"`
	// SourceSha256 is the SHA-256 of the file in the public source, which the installer checks the
	// download against.
	SourceSha256 string `json:"source_sha256"`
	// SourceSize is the length of the file in the public source, when it is declared.
	SourceSize *int64 `json:"source_size,omitempty"`
	// Delta is the file in the source tree with our edits to the file of the public source, which
	// turns the download with its fixups made into Tree.
	Delta string `json:"delta,omitempty"`
	// Fixups are the fixups of extract-utils, made in order on the download before Delta.
	Fixups          []fixup `json:"fixups,omitempty"`
	InstalledSha256 string  `json:"installed_sha256"`
}

// fixup is a fixup of extract-utils as the installer reads it: the edit replace_needed with from and
// to, add_needed with library, set_soname with soname, binary_regex_replace or regex_replace with
// pattern and replacement, or add_line_if_missing with line.
type fixup struct {
	Edit        string  `json:"edit"`
	From        string  `json:"from,omitempty"`
	To          string  `json:"to,omitempty"`
	Library     string  `json:"library,omitempty"`
	Soname      string  `json:"soname,omitempty"`
	Pattern     string  `json:"pattern,omitempty"`
	Replacement *string `json:"replacement,omitempty"`
	Line        string  `json:"line,omitempty"`
}

// An installedFile is a file of the product: its path in the product directory and the path it is
// read from.
type installedFile struct {
	name string
	file string
}

// parseInstalledFile reads the value <name>:<file> of -unlicensed.
func parseInstalledFile(value string) (installedFile, error) {
	name, file, found := strings.Cut(value, ":")
	if !found {
		return installedFile{}, fmt.Errorf("expected <name>:<file>, not %q", value)
	}
	return installedFile{name: name, file: file}, nil
}

// A licensedFile is an installed file together with its license metadata.
type licensedFile struct {
	installedFile
	metaLic string
}

// parseLicensedFile reads the value <name>:<file>:<meta_lic> of -licensed.
func parseLicensedFile(value string) (licensedFile, error) {
	i := strings.LastIndex(value, ":")
	if i < 0 {
		return licensedFile{}, fmt.Errorf("expected <name>:<file>:<meta_lic>, not %q", value)
	}
	installed, err := parseInstalledFile(value[:i])
	if err != nil {
		return licensedFile{}, err
	}
	return licensedFile{installedFile: installed, metaLic: value[i+1:]}, nil
}

// hasContent reports whether the installed file is a regular file. Symlinks and directories have
// no content of their own.
func hasContent(file installedFile) (bool, error) {
	info, err := os.Lstat(file.file)
	if err != nil {
		return false, err
	}
	return info.Mode().IsRegular(), nil
}

// A listedUnfreeFile is an unfree file together with the public source that it is fetched from.
type listedUnfreeFile struct {
	file   unfreeFile
	source publicSource
}

// A knownPublicSource is a public source together with the tree file of the first unfree file
// listed from it.
type knownPublicSource struct {
	source    publicSource
	firstTree string
}

func main() {
	args, err := expandResponseFiles(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "distpackage:", err)
		os.Exit(2)
	}
	flags := flag.NewFlagSet("compliance_unfreefiles", flag.ExitOnError)
	output := flags.String("o", "", "unfree-files.json to write")
	var licensed []licensedFile
	var unlicensed []installedFile
	flags.Func("licensed", "an installed file and its license metadata, as <name>:<file>:<meta_lic>", func(value string) error {
		file, err := parseLicensedFile(value)
		if err != nil {
			return err
		}
		licensed = append(licensed, file)
		return nil
	})
	flags.Func("unlicensed", "an installed file without license metadata, as <name>:<file>", func(value string) error {
		file, err := parseInstalledFile(value)
		if err != nil {
			return err
		}
		unlicensed = append(unlicensed, file)
		return nil
	})
	flags.Parse(args)

	listing, err := listUnfreeFiles(licensed, unlicensed)
	if err == nil {
		err = writeUnfreeFiles(*output, listing)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "distpackage:", err)
		os.Exit(1)
	}
}

// listUnfreeFiles returns the unfree files among the installed files, with their public sources.
// It fails naming every file that cannot be listed.
func listUnfreeFiles(licensed []licensedFile, unlicensed []installedFile) (unfreeFiles, error) {
	var problems []error
	for _, installed := range unlicensed {
		content, err := hasContent(installed)
		switch {
		case err != nil:
			problems = append(problems, err)
		case content:
			problems = append(problems, fmt.Errorf("%s: no license", installed.name))
		}
	}

	listing := unfreeFiles{Format: unfreeFilesFormat, Sources: []publicSource{}, Files: []unfreeFile{}}
	// unfree-files.json names each source by its name, which two packages can give to different
	// sources.
	sources := make(map[string]knownPublicSource)
	// The files installed by one module share its license metadata.
	metadataByFile := make(map[string]*license_metadata_proto.LicenseMetadata)
	for _, file := range licensed {
		content, err := hasContent(file.installedFile)
		if err != nil {
			problems = append(problems, err)
			continue
		}
		if !content {
			continue
		}
		metadata, read := metadataByFile[file.metaLic]
		if !read {
			var err error
			metadata, err = readLicenseMetadata(file.metaLic)
			if err != nil {
				problems = append(problems, err)
				continue
			}
			metadataByFile[file.metaLic] = metadata
		}
		listed, err := listUnfreeFile(file.installedFile, metadata)
		if err != nil {
			problems = append(problems, err)
			continue
		}
		if listed == nil {
			continue
		}
		listing.Files = append(listing.Files, listed.file)
		known, seen := sources[listed.source.Name]
		switch {
		case !seen:
			sources[listed.source.Name] = knownPublicSource{source: listed.source, firstTree: listed.file.Tree}
		case !reflect.DeepEqual(known.source, listed.source):
			problems = append(problems, fmt.Errorf("%s and %s come from two different public sources named %s",
				known.firstTree, listed.file.Tree, listed.source.Name))
		}
	}
	if err := errors.Join(problems...); err != nil {
		return unfreeFiles{}, err
	}

	for _, listed := range sources {
		listing.Sources = append(listing.Sources, listed.source)
	}
	slices.SortFunc(listing.Sources, func(a, b publicSource) int { return strings.Compare(a.Name, b.Name) })
	slices.SortFunc(listing.Files, func(a, b unfreeFile) int {
		return cmp.Or(strings.Compare(a.Partition, b.Partition), strings.Compare(a.Path, b.Path))
	})
	return listing, nil
}

func readLicenseMetadata(file string) (*license_metadata_proto.LicenseMetadata, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("could not read the license metadata: %w", err)
	}
	metadata := &license_metadata_proto.LicenseMetadata{}
	if err := prototext.Unmarshal(data, metadata); err != nil {
		return nil, fmt.Errorf("could not parse the license metadata %s: %w", file, err)
	}
	return metadata, nil
}

// listUnfreeFile returns the listing of the installed file with the license metadata metadata,
// nil for a free file.
func listUnfreeFile(installed installedFile, metadata *license_metadata_proto.LicenseMetadata) (*listedUnfreeFile, error) {
	if !slices.Contains(metadata.GetLicenseKinds(), unfreeLicenseKind) {
		return nil, nil
	}

	installedSha256, err := filedigest.SHA256(installed.file)
	if err != nil {
		return nil, err
	}
	found := sourceFile(metadata.GetPublicSource(), installedSha256)
	if found == nil {
		return nil, fmt.Errorf("%s is unfree and has no public_source", installed.name)
	}
	source := metadata.GetPublicSource()
	sourceSha256, err := downloadSha256(source, found)
	if err != nil {
		return nil, err
	}
	fixups, err := listedFixups(found)
	if err != nil {
		return nil, err
	}
	partition, path := imageLocation(installed.name)
	return &listedUnfreeFile{
		file: unfreeFile{
			Partition:       partition,
			Path:            path,
			Tree:            found.GetFile(),
			Source:          source.GetName(),
			SourcePath:      found.GetPath(),
			SourceSha256:    sourceSha256,
			SourceSize:      found.Size,
			Delta:           found.GetDelta(),
			Fixups:          fixups,
			InstalledSha256: installedSha256,
		},
		source: listedPublicSource(source),
	}, nil
}

// imageLocation returns the partition whose image has the file installed at name in the product
// directory, and the path of the file in that image. The system image is built from the root
// directory with the system directory merged in, so its files keep their system/ prefix
// (https://source.android.com/docs/core/architecture/partitions/system-as-root, "the build always
// merges $TARGET_SYSTEM_OUT and $TARGET_ROOT_OUT into system.img", checked 2026-11-15).
func imageLocation(name string) (partition, path string) {
	partition, path, _ = strings.Cut(name, "/")
	if partition == systemPartition {
		return partition, name
	}
	return partition, path
}

// sourceFile returns the file of source that the build installed with the bytes installedSha256.
// A module built from one file of the tree installs that file, also when the signing run signed it
// again. A module built from several files installs the one with its bytes.
func sourceFile(source *license_metadata_proto.PublicSource, installedSha256 string) *license_metadata_proto.PublicSourceFile {
	files := source.GetFiles()
	if len(files) == 1 {
		return files[0]
	}
	i := slices.IndexFunc(files, func(f *license_metadata_proto.PublicSourceFile) bool {
		return f.GetInstalledSha256() == installedSha256
	})
	if i < 0 {
		return nil
	}
	return files[i]
}

// downloadSha256 returns the SHA-256 of file in source, the public source that contains it: the one
// that the declaration names. A file of a git source declared without one is the file of the
// package of a default_public_source, a checkout of the commit, so the file in the source tree has
// the bytes of the download. A file in the source tree is never the download of an archive or an
// image archive, so a file of either needs a declared SHA-256.
func downloadSha256(source *license_metadata_proto.PublicSource, file *license_metadata_proto.PublicSourceFile) (string, error) {
	switch {
	case file.Sha256 != nil:
		return file.GetSha256(), nil
	case source.GetGit() == nil:
		return "", fmt.Errorf("%s comes from the archive of public_source %s, which declares no sha256 for it",
			file.GetFile(), source.GetName())
	default:
		return file.GetFileSha256(), nil
	}
}

// listedFixups returns the fixups of file as unfree-files.json lists them.
func listedFixups(file *license_metadata_proto.PublicSourceFile) ([]fixup, error) {
	var fixups []fixup
	for _, f := range file.GetFixups() {
		switch {
		case f.GetReplaceNeeded() != nil:
			fixups = append(fixups, fixup{Edit: "replace_needed", From: f.GetReplaceNeeded().GetFrom(), To: f.GetReplaceNeeded().GetTo()})
		case f.GetAddNeeded() != "":
			fixups = append(fixups, fixup{Edit: "add_needed", Library: f.GetAddNeeded()})
		case f.GetSetSoname() != "":
			fixups = append(fixups, fixup{Edit: "set_soname", Soname: f.GetSetSoname()})
		case f.GetBinaryRegexReplace() != nil:
			// An empty replacement deletes each match, so it is written as well.
			replacement := f.GetBinaryRegexReplace().GetReplacement()
			fixups = append(fixups, fixup{Edit: "binary_regex_replace",
				Pattern: f.GetBinaryRegexReplace().GetPattern(), Replacement: &replacement})
		case f.GetRegexReplace() != nil:
			replacement := f.GetRegexReplace().GetReplacement()
			fixups = append(fixups, fixup{Edit: "regex_replace",
				Pattern: f.GetRegexReplace().GetPattern(), Replacement: &replacement})
		case f.GetAddLineIfMissing() != "":
			fixups = append(fixups, fixup{Edit: "add_line_if_missing", Line: f.GetAddLineIfMissing()})
		default:
			return nil, fmt.Errorf("%s: a fixup of this file does not set any edit that unfree-files.json can contain", file.GetFile())
		}
	}
	return fixups, nil
}

func listedPublicSource(source *license_metadata_proto.PublicSource) publicSource {
	listed := publicSource{Name: source.GetName()}
	if git := source.GetGit(); git != nil {
		listed.Git = &gitRepository{Url: git.GetUrl(), Commit: git.GetCommit()}
	}
	if a := source.GetArchive(); a != nil {
		listed.Archive = &archive{Url: a.GetUrl(), Sha256: a.GetSha256(), Size: a.GetSize()}
	}
	if images := source.GetImageArchive(); images != nil {
		listed.ImageArchive = &imageArchive{}
		for _, part := range images.GetParts() {
			listed.ImageArchive.Parts = append(listed.ImageArchive.Parts,
				archive{Url: part.GetUrl(), Sha256: part.GetSha256(), Size: part.GetSize()})
		}
	}
	return listed
}

// expandResponseFiles returns args with each @file replaced by the arguments in file.
func expandResponseFiles(args []string) ([]string, error) {
	var expanded []string
	for _, arg := range args {
		file, isResponseFile := strings.CutPrefix(arg, "@")
		if !isResponseFile {
			expanded = append(expanded, arg)
			continue
		}
		fileArgs, err := readResponseFile(file)
		if err != nil {
			return nil, err
		}
		expanded = append(expanded, fileArgs...)
	}
	return expanded, nil
}

func readResponseFile(file string) ([]string, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, fmt.Errorf("could not open the response file: %w", err)
	}
	defer f.Close()

	args, err := response.ReadRspFile(f)
	if err != nil {
		return nil, fmt.Errorf("could not read the response file %s: %w", file, err)
	}
	return args, nil
}

func writeUnfreeFiles(file string, listing unfreeFiles) error {
	data, err := json.MarshalIndent(listing, "", "  ")
	if err != nil {
		return fmt.Errorf("could not encode %s: %w", file, err)
	}
	if err := os.WriteFile(file, append(data, '\n'), 0o644); err != nil {
		return fmt.Errorf("could not write %s: %w", file, err)
	}
	return nil
}
