// SPDX-License-Identifier: Apache-2.0
// Copyright (c) 2026 SidreLabs.

// Extraction is tested against archives produced by the REAL tools in the
// image (bsdtar, 7-Zip), because the point of this service is that those tools
// read what their own producers wrote. Tests that only used archives we built
// ourselves could share our mistakes; our own writer is used only for hostile
// fixtures the real tools refuse to produce.

package main

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

const (
	bombBytes  = 50 * mib
	guardLimit = 1 * mib
)

func buildSourceTree(t *testing.T, root string) (files []string, total int64) {
	t.Helper()
	contents := map[string][]byte{
		"note.txt":      []byte("first line\nsecond line\nlong: " + strings.Repeat("x", 300) + "\n"),
		"deep/data.csv": []byte("a,b\n1,2\n"),
		"deep/deeper/bytes.bin": func() []byte {
			b := make([]byte, 256)
			for i := range b {
				b[i] = byte(i)
			}
			return b
		}(),
	}
	for name, data := range contents {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
		files = append(files, name)
		total += int64(len(data))
	}
	sort.Strings(files)
	return files, total
}

// produce runs a real tool to build an archive from dir; it skips the case
// when that tool cannot write the format here.
func produce(t *testing.T, dir string, argv ...string) {
	t.Helper()
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = dir
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("could not build the fixture with %v: %v %s", argv, err, output)
	}
}

// extractWithFallback mirrors handleOpen: the tool picked by name, then the other one.
func extractWithFallback(t *testing.T, s *Server, name, archive string) (string, []entry, int64) {
	t.Helper()
	into := t.TempDir()
	tool := pickTool(name)
	ok, tail := s.runTool(context.Background(), tool, archive, into, nil)
	if !ok {
		if err := os.RemoveAll(into); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(into, 0o700); err != nil {
			t.Fatal(err)
		}
		tool = otherTool(tool)
		ok, tail = s.runTool(context.Background(), tool, archive, into, nil)
	}
	if !ok {
		t.Fatalf("%s: extraction failed: %s", name, tail)
	}
	entries, total := collectEntries(into)
	return tool, entries, total
}

func TestRealArchivesRoundTrip(t *testing.T) {
	cfg := testConfig(t, nil)
	s := NewServer(cfg)
	source := t.TempDir()
	wantFiles, wantTotal := buildSourceTree(t, source)

	type fixture struct {
		name string
		argv func(archive string) []string
		tool string
	}
	fixtures := []fixture{
		{"p.tar", func(a string) []string { return []string{cfg.TarBin, "-c", "-f", a, "."} }, cfg.TarBin},
		{"p.tar.gz", func(a string) []string { return []string{cfg.TarBin, "-c", "-z", "-f", a, "."} }, cfg.TarBin},
		{"p.tar.bz2", func(a string) []string { return []string{cfg.TarBin, "-c", "-j", "-f", a, "."} }, cfg.TarBin},
		{"p.tar.xz", func(a string) []string { return []string{cfg.TarBin, "-c", "-J", "-f", a, "."} }, cfg.TarBin},
		{"p.tar.zst", func(a string) []string { return []string{cfg.TarBin, "-c", "--zstd", "-f", a, "."} }, cfg.TarBin},
		{"p.7z", func(a string) []string { return []string{cfg.SevenZipBin, "a", "-bso0", "-bse0", a, "."} }, cfg.SevenZipBin},
		{"p.zip", func(a string) []string { return []string{cfg.SevenZipBin, "a", "-bso0", "-bse0", a, "."} }, cfg.SevenZipBin},
	}
	for _, f := range fixtures {
		t.Run(f.name, func(t *testing.T) {
			requireTool(t, f.tool)
			archive := filepath.Join(t.TempDir(), f.name)
			produce(t, source, f.argv(archive)...)
			tool, entries, total := extractWithFallback(t, s, f.name, archive)
			var got []string
			for _, e := range entries {
				if !e.IsDir {
					got = append(got, e.Name)
				}
			}
			sort.Strings(got)
			if fmt.Sprint(got) != fmt.Sprint(wantFiles) {
				t.Errorf("files via %s = %v, want %v", tool, got, wantFiles)
			}
			if total != wantTotal {
				t.Errorf("total via %s = %d, want %d", tool, total, wantTotal)
			}
		})
	}
}

// Each tool must open its OWN format without falling back. A silent fallback
// once hid a broken 7-Zip switch: everything "worked" because bsdtar picked up
// the slack, and rar would have been the casualty.
func TestEachToolOpensItsOwnFormat(t *testing.T) {
	cfg := testConfig(t, nil)
	s := NewServer(cfg)
	source := t.TempDir()
	buildSourceTree(t, source)
	t.Run("7-Zip reads 7z", func(t *testing.T) {
		requireTool(t, cfg.SevenZipBin)
		archive := filepath.Join(t.TempDir(), "direct.7z")
		produce(t, source, cfg.SevenZipBin, "a", "-bso0", "-bse0", archive, ".")
		if ok, tail := s.runTool(context.Background(), toolSevenZip, archive, t.TempDir(), nil); !ok {
			t.Errorf("7-Zip failed on its own archive: %s", tail)
		}
	})
	t.Run("bsdtar reads tar.zst", func(t *testing.T) {
		requireTool(t, cfg.TarBin)
		archive := filepath.Join(t.TempDir(), "direct.tar.zst")
		produce(t, source, cfg.TarBin, "-c", "--zstd", "-f", archive, ".")
		if ok, tail := s.runTool(context.Background(), toolTar, archive, t.TempDir(), nil); !ok {
			t.Errorf("bsdtar failed on tar.zst: %s", tail)
		}
	})
}

// NEGATIVE CONTROL: a file that is not an archive must fail in BOTH tools,
// otherwise the two-tool fallback proves nothing.
func TestJunkRejectedByBothTools(t *testing.T) {
	cfg := testConfig(t, nil)
	requireTool(t, cfg.TarBin)
	requireTool(t, cfg.SevenZipBin)
	s := NewServer(cfg)
	junk := filepath.Join(t.TempDir(), "junk.7z")
	if err := os.WriteFile(junk, []byte("this is not an archive, just a line of text\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	okTar, _ := s.runTool(context.Background(), toolTar, junk, t.TempDir(), nil)
	okSeven, _ := s.runTool(context.Background(), toolSevenZip, junk, t.TempDir(), nil)
	if okTar || okSeven {
		t.Errorf("junk accepted: tar=%v 7z=%v", okTar, okSeven)
	}
}

// A path-traversing member must not land outside the target directory. Both
// tools refuse it by default; this proves the defaults are on.
func TestTraversingMemberStaysInside(t *testing.T) {
	cfg := testConfig(t, nil)
	s := NewServer(cfg)
	evil := filepath.Join(t.TempDir(), "evil.tar")
	writeTar(t, evil, []tarMember{
		{name: "ok.txt", body: []byte("fine\n")},
		{name: "../escaped.txt", body: []byte("should not be here\n")},
	})
	for _, tool := range []string{toolTar, toolSevenZip} {
		t.Run(tool, func(t *testing.T) {
			if tool == toolTar {
				requireTool(t, cfg.TarBin)
			} else {
				requireTool(t, cfg.SevenZipBin)
			}
			parent := t.TempDir()
			into := filepath.Join(parent, "tree")
			if err := os.Mkdir(into, 0o700); err != nil {
				t.Fatal(err)
			}
			s.runTool(context.Background(), tool, evil, into, nil)
			if _, err := os.Stat(filepath.Join(parent, "escaped.txt")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("%s let a traversing member escape the directory", tool)
			}
			entries, _ := collectEntries(into)
			for _, e := range entries {
				if _, ok := safeRelativePath(strings.TrimSuffix(e.Name, "/")); !ok {
					t.Errorf("%s: collected an unsafe name %q", tool, e.Name)
				}
			}
		})
	}
}

func writeZipBomb(t *testing.T, path string) {
	t.Helper()
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	writer := zip.NewWriter(file)
	member, err := writer.CreateHeader(&zip.FileHeader{Name: "zeros.bin", Method: zip.Deflate})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(member, &zeros{left: bombBytes}); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
}

// Limits hold WHILE the tool runs. Reproduction first (6 Dec 2026): before the
// guard, a 51 KB archive wrote 50 MiB to disk under a 1 MiB limit, because the
// total was only checked afterwards. Every refusal below has a permitted twin,
// so "everything is refused" cannot pass.
func TestBombsStoppedWhileRunning(t *testing.T) {
	cfg := testConfig(t, nil)
	s := NewServer(cfg)
	work := t.TempDir()
	bombTgz := filepath.Join(work, "bomb.tar.gz")
	writeTar(t, bombTgz, []tarMember{{name: "zeros.bin", size: bombBytes}})
	bombZip := filepath.Join(work, "bomb.zip")
	writeZipBomb(t, bombZip)

	cases := []struct{ tool, bin, archive string }{
		{toolTar, cfg.TarBin, bombTgz},
		{toolSevenZip, cfg.SevenZipBin, bombZip},
		{toolTar, cfg.TarBin, bombZip},
	}
	for _, c := range cases {
		t.Run(c.tool+" "+filepath.Base(c.archive), func(t *testing.T) {
			requireTool(t, c.bin)
			into := t.TempDir()
			g := &guard{byteLimit: guardLimit, entryLimit: 1000}
			ok, tail := s.runTool(context.Background(), c.tool, c.archive, into, g)
			onDisk := measure(into).bytes
			if ok {
				t.Errorf("bomb accepted (%s)", tail)
			}
			if g.stopped != stopBytes {
				t.Errorf("bomb stopped by %q, want the byte limit", g.stopped)
			}
			// Bounded: the per-file cap stops it AT the limit, not after the
			// watchdog's next tick. Twice the limit leaves room for block slack.
			if onDisk > 2*guardLimit {
				t.Errorf("bomb reached %d bytes on disk under a %d limit", onDisk, guardLimit)
			}
		})
	}
}

func TestPermittedTwinsAndEntryLimit(t *testing.T) {
	cfg := testConfig(t, nil)
	requireTool(t, cfg.TarBin)
	s := NewServer(cfg)
	work := t.TempDir()
	small := filepath.Join(work, "small.tar.gz")
	writeTar(t, small, []tarMember{{name: "small.bin", size: 64 * 1024}})
	many := filepath.Join(work, "many.tar")
	members := make([]tarMember, 300)
	for i := range members {
		members[i] = tarMember{name: fmt.Sprintf("f%04d.txt", i), body: []byte{}}
	}
	writeTar(t, many, members)

	g := &guard{byteLimit: guardLimit, entryLimit: 1000}
	if ok, tail := s.runTool(context.Background(), toolTar, small, t.TempDir(), g); !ok || g.stopped != "" {
		t.Errorf("permitted twin: a 64 KiB archive under a 1 MiB limit was refused (%s, %q)", tail, g.stopped)
	}

	g = &guard{byteLimit: guardLimit, entryLimit: 50}
	if ok, _ := s.runTool(context.Background(), toolTar, many, t.TempDir(), g); ok || g.stopped != stopEntries {
		t.Errorf("entry bomb: ok=%v stopped=%q, want refused by the entry limit", ok, g.stopped)
	}
	g = &guard{byteLimit: guardLimit, entryLimit: 1000}
	if ok, _ := s.runTool(context.Background(), toolTar, many, t.TempDir(), g); !ok || g.stopped != "" {
		t.Errorf("permitted twin: 300 entries under a 1000 limit refused (%q)", g.stopped)
	}
}

// The service-wide disk budget: progress reporting "busy" stops the tool too,
// and the client is told it may retry.
func TestDiskBudgetStopsTheTool(t *testing.T) {
	cfg := testConfig(t, nil)
	requireTool(t, cfg.TarBin)
	s := NewServer(cfg)
	bomb := filepath.Join(t.TempDir(), "bomb.tar.gz")
	writeTar(t, bomb, []tarMember{{name: "zeros.bin", size: bombBytes}})
	g := &guard{
		byteLimit:  bombBytes * 2,
		entryLimit: 1000,
		progress:   func(int64) error { return busy("budget") },
	}
	if ok, _ := s.runTool(context.Background(), toolTar, bomb, t.TempDir(), g); ok || g.stopped != stopBudget {
		t.Fatalf("over-budget extraction: ok=%v stopped=%q, want stopped by the budget", ok, g.stopped)
	}
	var api *apiError
	if err := s.limitError(g); !errors.As(err, &api) || api.status != http.StatusServiceUnavailable {
		t.Errorf("budget stop answered %v, want 503 so the client may retry", err)
	}
}

func TestMeasureDoesNotFollowLinks(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "big.bin"), make([]byte, 4096), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("12345"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if got := measure(root); got.bytes != 5 || got.entries != 2 {
		t.Errorf("measure = %+v, want 5 bytes in 2 entries (the link counted, not followed)", got)
	}
	entries, total := collectEntries(root)
	if total != 5 || len(entries) != 2 || entries[1].Skipped != "symlink" {
		t.Errorf("collectEntries = %+v (total %d), want the link listed and skipped", entries, total)
	}
}
