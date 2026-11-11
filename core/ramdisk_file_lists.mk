# SPDX-FileCopyrightText: The halogenOS Project
# SPDX-License-Identifier: Apache-2.0

# Packing a ramdisk from the file lists of its staging directories, like a partition image.

# Arguments:
#   $(1): Ramdisk staging directories
define ramdisk-file-lists-for
$(foreach d,$(1),$(call intermediates-dir-for,PACKAGING,ramdisk_file_lists)/$(patsubst $(PRODUCT_OUT)/%,%,$(d)).txt)
endef

# Writes the file list of a ramdisk staging directory. Use with $(eval).
#
# Arguments:
#   $(1): The ramdisk staging directory
#   $(2): Files and directories to include in the ramdisk
define write-ramdisk-file-list
$(call write-partition-file-list,$(call ramdisk-file-lists-for,$(1)),$(1),$(2))
endef

RAMDISK_LISTED_FILES_DIR := $(call intermediates-dir-for,PACKAGING,ramdisk_listed_files)

# Arguments:
#   $(1): Output file of the ramdisk
define ramdisk-listed-files-root
$(RAMDISK_LISTED_FILES_DIR)/$(patsubst $(PRODUCT_OUT)/%,%,$(1))
endef

# Arguments:
#   $(1): Output file of the ramdisk
#   $(2): Staging directory
define ramdisk-listed-files-dir-for
$(call ramdisk-listed-files-root,$(1))/$(patsubst $(PRODUCT_OUT)/%,%,$(2))
endef

# A listed directory is created empty, and a listed file that is missing fails the copy.
#
# Arguments:
#   $(1): Staging directory
#   $(2): Directory to create with hard links to the listed files
define link-listed-ramdisk-files
mkdir -p $(2)
rsync -a --link-dest=$(abspath $(1)) --files-from=$(call ramdisk-file-lists-for,$(1)) $(1)/ $(2)/
endef

# Arguments:
#   $(1): Output file
#   $(2): Staging directories, packed in this order: a file of a later directory replaces the
#         file of the same path from an earlier one
#   $(3): Extra arguments for mkbootfs
define build-ramdisk-from-file-lists
rm -rf $(call ramdisk-listed-files-root,$(1))
$(foreach d,$(2),$(call link-listed-ramdisk-files,$(d),$(call ramdisk-listed-files-dir-for,$(1),$(d)))$(newline))
$(MKBOOTFS) $(3) -d $(TARGET_OUT) $(foreach d,$(2),$(call ramdisk-listed-files-dir-for,$(1),$(d))) | $(COMPRESSION_COMMAND) > $(1)
endef
