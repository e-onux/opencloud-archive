// SPDX-License-Identifier: Apache-2.0
// Copyright (c) 2026 SidreLabs.

package main

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

var (
	unsafeName  = regexp.MustCompile(`[\x00-\x1f\x7f]`)
	driveLetter = regexp.MustCompile(`^[A-Za-z]:`)
)

// safeRelativePath returns a safe relative path, or false when the name must
// not be written. It rejects absolute paths, drive letters, any ".." segment,
// control characters and segments longer than 255 characters. Backslashes
// become separators, because archives written on Windows use them.
func safeRelativePath(name string) (string, bool) {
	if name == "" {
		return "", false
	}
	candidate := strings.ReplaceAll(name, `\`, "/")
	if unsafeName.MatchString(candidate) {
		return "", false
	}
	if strings.HasPrefix(candidate, "/") || driveLetter.MatchString(candidate) {
		return "", false
	}
	parts := make([]string, 0, strings.Count(candidate, "/")+1)
	for _, part := range strings.Split(candidate, "/") {
		switch {
		case part == "" || part == ".":
			continue
		case part == "..":
			return "", false
		case utf8.RuneCountInString(part) > 255:
			return "", false
		}
		parts = append(parts, part)
	}
	if len(parts) == 0 {
		return "", false
	}
	return strings.Join(parts, "/"), true
}

// Which tool reads what. bsdtar walks a whole tar.<codec> chain in one pass,
// which 7-Zip would need two passes for; 7-Zip reads the container formats
// libarchive does not (rar, rar5, cab), as measured from "7z i".
var (
	tarSuffixes = []string{
		".tar", ".tar.gz", ".tgz", ".tar.bz2", ".tbz", ".tbz2", ".tar.xz", ".txz",
		".tar.zst", ".tzst", ".tar.lz4", ".tar.lz", ".tar.lzma", ".tar.z",
	}
	sevenZipSuffixes = []string{".7z", ".rar", ".r00", ".zip", ".cab", ".iso", ".arj", ".lzh"}
)

const (
	toolTar      = "tar"
	toolSevenZip = "7z"
)

// pickTool chooses the external tool that reads this archive, from the name
// only. A tool rejects a file whose content does not match and handleOpen
// then retries with the other one, so a misleading extension costs one failed
// run and nothing else. Plain codec files (.gz, .xz, ...) and unknown names go
// to the tar tool first.
func pickTool(fileName string) string {
	lowered := strings.ToLower(fileName)
	if hasAnySuffix(lowered, tarSuffixes) {
		return toolTar
	}
	if hasAnySuffix(lowered, sevenZipSuffixes) {
		return toolSevenZip
	}
	return toolTar
}

func otherTool(tool string) string {
	if tool == toolTar {
		return toolSevenZip
	}
	return toolTar
}

func hasAnySuffix(name string, suffixes []string) bool {
	for _, suffix := range suffixes {
		if strings.HasSuffix(name, suffix) {
			return true
		}
	}
	return false
}
