# SPDX-FileCopyrightText: The halogenOS Project
# SPDX-License-Identifier: Apache-2.0

# The goal distpackage writes the dist package of the product, from which the installer page
# builds the images that contain unfree files. It belongs in the signing run: dist-package dist
# reads the signed target files, the signed OTA package and the OTA package signed with an
# uncompressed payload, reads the release name from ro.custom.version in the product properties of
# the target files, and writes the package into the folder named after the release,
# $(PRODUCT_OUT)/dist_package/<release name>/. The product properties contain the date of the
# release only in the signing run.
#
# A file is unfree when its license kinds contain unfree. compliance_unfreefiles checks the license
# metadata of every installed file and every radio file, and fails for a file without license
# metadata, for an unfree file found in no public source and for a file of an archive declared
# without a sha256. It writes unfree-files.json, which lists every unfree file with its public
# source and, for a file we edit, the delta file in the source tree that turns the public copy into
# our file. dist-package dist copies the delta files into the dist package and downloads nothing.
# A changed delta file changes the license metadata, so unfree-files.json is written again.
#
# main.mk includes this file for every product with an OTA package, after the license metadata of
# every target is declared. Kati does not see the goals of a build, so the rules exist in every
# build and run only for the goal distpackage. main.mk sets installed_files, the installed files of
# the product.

DISTPACKAGE_UNFREE_FILES := $(PRODUCT_OUT)/unfree-files.json

# The fake packages are timestamps of modules that install nothing on the phone.
distpackage_fake_packages := $(foreach d,DATA VENDOR ODM PRODUCT SYSTEM_EXT,$(TARGET_OUT_$(d)_FAKE)/%)

# The files that the build generates itself (0p) need no license.
distpackage_files := $(foreach f,$(filter-out $(distpackage_fake_packages),$(installed_files)) $(INSTALLED_RADIOIMAGE_TARGET),\
  $(if $(filter 0p,$(ALL_TARGETS.$(f).META_LIC)),,$(f)))

# $(1): an installed file
# Returns the arguments of compliance_unfreefiles for the file. The name of the file in the product
# directory is known here: the signing run moves the paths of the files it signs again to its own
# output directory.
define distpackage-file-arguments
$(strip \
  $(eval _name := $(patsubst $(PRODUCT_OUT)/%,%,$(1))) \
  $(eval _meta_lic := $(call corresponding-license-metadata,$(1))) \
  $(if $(_meta_lic),-licensed $(_name):$(1):$(_meta_lic),-unlicensed $(_name):$(1)))
endef

$(DISTPACKAGE_UNFREE_FILES): PRIVATE_ARGUMENTS := $(foreach f,$(distpackage_files),$(call distpackage-file-arguments,$(f)))
$(DISTPACKAGE_UNFREE_FILES): $(distpackage_files) $(call corresponding-license-metadata,$(distpackage_files)) \
    $(COMPLIANCE_UNFREEFILES)
	$(call dump-words-to-file,$(PRIVATE_ARGUMENTS),$@.arguments)
	$(COMPLIANCE_UNFREEFILES) -o $@ @$@.arguments

# The name of the dist package folder is known only when the recipe runs, so the folder cannot be
# an output of a rule. The output is dist_package_folder.txt, the path of the folder that
# dist-package dist prints once the folder is complete. The signing run moves both to the signed
# product out, since neither exists in the regular build.
DISTPACKAGE_DIR := $(PRODUCT_OUT)/dist_package
DISTPACKAGE_FOLDER_FILE := $(PRODUCT_OUT)/dist_package_folder.txt

# The build environment names dist-package by its full path in DIST_PACKAGE. The build allows no
# program from PATH that is not part of the source tree.
$(DISTPACKAGE_FOLDER_FILE): PRIVATE_TARGET_FILES := $(patsubst %.zip,%,$(BUILT_TARGET_FILES_PACKAGE))
$(DISTPACKAGE_FOLDER_FILE): PRIVATE_DIST_PACKAGE := $(DIST_PACKAGE)
$(DISTPACKAGE_FOLDER_FILE): $(DISTPACKAGE_UNFREE_FILES) $(BUILT_TARGET_FILES_DIR) $(INTERNAL_OTA_PACKAGE_TARGET) \
    $(INTERNAL_OTA_UNCOMPRESSED_PACKAGE_TARGET)
	$(if $(PRIVATE_DIST_PACKAGE),,echo "distpackage: DIST_PACKAGE does not name dist-package" >&2 && exit 1)
	$(PRIVATE_DIST_PACKAGE) dist \
	    --target-files $(PRIVATE_TARGET_FILES) \
	    --ota-package $(INTERNAL_OTA_PACKAGE_TARGET) \
	    --uncompressed-ota-package $(INTERNAL_OTA_UNCOMPRESSED_PACKAGE_TARGET) \
	    --unfree-files $(DISTPACKAGE_UNFREE_FILES) \
	    --device $(TARGET_DEVICE) \
	    --output-parent $(DISTPACKAGE_DIR) > $@.tmp
	mv $@.tmp $@

.PHONY: distpackage
distpackage: $(DISTPACKAGE_FOLDER_FILE)
