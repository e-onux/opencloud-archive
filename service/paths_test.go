// SPDX-License-Identifier: Apache-2.0
// Copyright (c) 2026 SidreLabs.

package main

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSafeRelativePath(t *testing.T) {
	accepted := map[string]string{
		"folder/sub/file.txt":    "folder/sub/file.txt",
		"./a//b.txt":             "a/b.txt",
		`win\folder\file.txt`:    "win/folder/file.txt",
		"naïve/ünïcode.txt":      "naïve/ünïcode.txt",
		strings.Repeat("ş", 255): strings.Repeat("ş", 255),
	}
	for input, want := range accepted {
		if got, ok := safeRelativePath(input); !ok || got != want {
			t.Errorf("safeRelativePath(%q) = %q, %v; want %q", input, got, ok, want)
		}
	}
	for _, hostile := range []string{
		"../etc/passwd", "a/../../b", "/etc/passwd", "C:/Windows/x.dll", "..", "",
		"bad\x00name", "line\nbreak", "del\x7fete", ".", "./", strings.Repeat("a", 256),
	} {
		if got, ok := safeRelativePath(hostile); ok {
			t.Errorf("safeRelativePath(%q) accepted as %q", hostile, got)
		}
	}
}

func TestPickTool(t *testing.T) {
	cases := map[string]string{
		"archive.tar.gz":  toolTar,
		"archive.tar.zst": toolTar,
		"archive.tgz":     toolTar,
		"archive.7z":      toolSevenZip,
		"archive.RAR":     toolSevenZip,
		"archive.zip":     toolSevenZip,
		"notes.txt.xz":    toolTar,
		"mystery.bin":     toolTar,
	}
	for name, want := range cases {
		if got := pickTool(name); got != want {
			t.Errorf("pickTool(%q) = %q, want %q", name, got, want)
		}
	}
	if otherTool(toolTar) != toolSevenZip || otherTool(toolSevenZip) != toolTar {
		t.Error("otherTool does not swap the two tools")
	}
}

func TestAuthHeader(t *testing.T) {
	for _, accepted := range []string{"Bearer abcdefghijklmnop", "Basic ZW1pcjp0b2tlbg==", "basic ZW1pcjp0b2tlbg=="} {
		request := httptest.NewRequest("GET", "/", nil)
		request.Header.Set("Authorization", accepted)
		if got, err := authHeader(request); err != nil || got != accepted {
			t.Errorf("authHeader(%q) = %q, %v; want it passed on unchanged", accepted, got, err)
		}
	}
	for _, refused := range []string{"", "Bearer", "Bearer short", "Token abcdefghijklmnop", "abcdefghijklmnop"} {
		request := httptest.NewRequest("GET", "/", nil)
		if refused != "" {
			request.Header.Set("Authorization", refused)
		}
		if _, err := authHeader(request); err == nil {
			t.Errorf("authHeader accepted a bad header: %q", refused)
		}
	}
}

func TestDavURLQuotesEveryPart(t *testing.T) {
	s := NewServer(Config{OpenCloudURL: "http://cloud"})
	cases := map[[2]string]string{
		{"space$id!x", ""}:                "http://cloud/remote.php/dav/spaces/space%24id%21x",
		{"f1", "folder one/a?b#c"}:        "http://cloud/remote.php/dav/spaces/f1/folder%20one/a%3Fb%23c",
		{"f1", "/target//sub/ünï.txt"}:    "http://cloud/remote.php/dav/spaces/f1/target/sub/%C3%BCn%C3%AF.txt",
		{"f1", "keep-_.~ and+plus&amp=1"}: "http://cloud/remote.php/dav/spaces/f1/keep-_.~%20and%2Bplus%26amp%3D1",
	}
	for input, want := range cases {
		if got := s.davURL(input[0], input[1]); got != want {
			t.Errorf("davURL(%q, %q) = %q, want %q", input[0], input[1], got, want)
		}
	}
}
