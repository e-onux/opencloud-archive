// SPDX-License-Identifier: Apache-2.0
// Copyright (c) 2026 SidreLabs.

package main

import (
	"context"
	"fmt"
	"io/fs"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// usage is the size and entry count of an extracted tree.
type usage struct {
	bytes   int64
	entries int
}

// measure walks a tree without following any link. Files that vanish or
// cannot be read while a tool is still writing are skipped, not fatal.
func measure(root string) usage {
	var total usage
	_ = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || path == root {
			return nil
		}
		total.entries++
		if entry.Type().IsRegular() {
			if info, infoErr := entry.Info(); infoErr == nil {
				total.bytes += info.Size()
			}
		}
		return nil
	})
	return total
}

// Reasons a guard stops a tool.
const (
	stopBytes   = "bytes"
	stopEntries = "entries"
	stopBudget  = "budget"
)

// guard holds the limits for ONE extraction, enforced WHILE the tool runs.
//
// MEASURED 6 Dec 2026 (bounded reproduction, 1 MiB limit): a 51 KB tar.gz and
// a 51 KB zip each wrote 50 MiB to disk before an after-the-fact total check
// ran. With the real limits that is how a small upload fills the work volume
// and gets the pod evicted. So the tool is (1) capped per file by
// RLIMIT_FSIZE, set on the child right after it starts, and (2) watched: the
// tree is measured every WatchInterval and the tool is killed as soon as the
// bytes, the entry count or the service-wide disk budget is exceeded.
type guard struct {
	byteLimit  int64
	entryLimit int
	// progress is told the tree's size on every measurement; an error from it
	// means the service-wide disk budget is exhausted.
	progress func(treeBytes int64) error

	stopped string         // why the guard killed the tool, if it did
	detail  map[string]any // numbers for the client
}

// judge records and returns why this usage breaks the guard ("" if it does not).
func (g *guard) judge(u usage) string {
	if g.progress != nil {
		if err := g.progress(u.bytes); err != nil {
			g.stopped, g.detail = stopBudget, nil
			return g.stopped
		}
	}
	switch {
	case u.bytes > g.byteLimit:
		g.stopped = stopBytes
		g.detail = map[string]any{"total": u.bytes, "limit": g.byteLimit}
	case u.entries > g.entryLimit:
		g.stopped = stopEntries
		g.detail = map[string]any{"count": u.entries, "limit": g.entryLimit}
	}
	return g.stopped
}

// tailBuffer keeps only the last bytes written to it, so a tool that prints a
// line per entry cannot grow the service's memory.
type tailBuffer struct {
	mu    sync.Mutex
	limit int
	data  []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.data = append(t.data, p...)
	if extra := len(t.data) - t.limit; extra > 0 {
		t.data = t.data[extra:]
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.data)
}

// toolArgs builds the command line. No flag here weakens path handling: bsdtar
// keeps its default refusal of absolute paths and "..", and 7-Zip is given no
// -spd.
//
// MEASURED 6 Dec 2026: 7-Zip 25.01 rejects "-snld-" ("Unsupported switch
// postfix"), and because a failed run falls back to the tar tool, every 7z and
// rar archive was silently handled by bsdtar instead, which would have broken
// rar, the one format bsdtar here cannot read. No link switch is needed:
// collectEntries skips symlinks and they are never uploaded, so a link inside
// the tree is inert.
func (s *Server) toolArgs(tool, archive, into string) []string {
	if tool == toolTar {
		return []string{s.cfg.TarBin, "-x", "-f", archive, "-C", into,
			"--no-same-owner", "--no-same-permissions"}
	}
	return []string{s.cfg.SevenZipBin, "x", archive, "-o" + into, "-y", "-bso0", "-bse1"}
}

// runTool extracts with one tool and returns whether it succeeded plus the
// last lines of its error output. With a guard, the run is also stopped the
// moment it outgrows its limits; the guard then says why, and the caller must
// not retry with the other tool. A cancelled ctx (the client went away) kills
// the tool too.
func (s *Server) runTool(ctx context.Context, tool, archive, into string, g *guard) (bool, string) {
	argv := s.toolArgs(tool, archive, into)
	cmd := exec.Command(argv[0], argv[1:]...)
	stderr := &tailBuffer{limit: 4096}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return false, fmt.Sprintf("%s could not be started: %v", argv[0], err)
	}
	if g != nil {
		capFileSize(cmd.Process.Pid, g.byteLimit)
	}
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()

	var ticks <-chan time.Time
	if g != nil {
		ticker := time.NewTicker(s.cfg.WatchInterval)
		defer ticker.Stop()
		ticks = ticker.C
	}
	deadline := time.NewTimer(s.cfg.ToolTimeout)
	defer deadline.Stop()

	var waitErr error
wait:
	for {
		select {
		case waitErr = <-waited:
			break wait
		case <-ticks:
			if g.judge(measure(into)) != "" {
				_ = cmd.Process.Kill()
				waitErr = <-waited
				break wait
			}
		case <-deadline.C:
			_ = cmd.Process.Kill()
			<-waited
			return false, fmt.Sprintf("%s timed out after %.0fs", argv[0], s.cfg.ToolTimeout.Seconds())
		case <-ctx.Done():
			_ = cmd.Process.Kill()
			<-waited
			return false, "the request was cancelled"
		}
	}

	if g != nil && g.stopped == "" {
		// MEASURED: a fast tool can finish before the first tick (bsdtar wrote
		// 50 MiB of zeros inside 0.2 s), and a tool stopped by the file-size
		// cap fails on its own. Judge the end state the same way, and count a
		// failed run that reached the cap as a byte-limit stop; otherwise the
		// caller would retry the same bomb with the other tool.
		final := measure(into)
		if g.judge(final) == "" && waitErr != nil && final.bytes >= g.byteLimit {
			g.stopped = stopBytes
			g.detail = map[string]any{"total": final.bytes, "limit": g.byteLimit}
		}
	}
	if g != nil && g.stopped != "" {
		return false, "stopped by the " + g.stopped + " limit"
	}
	return waitErr == nil, lastRunes(strings.TrimSpace(stderr.String()), 400)
}

// entry is one line of the listing the browser shows.
type entry struct {
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	IsDir   bool   `json:"isDir"`
	Skipped string `json:"skipped,omitempty"`
}

// collectEntries walks the extracted tree: exact names and sizes, straight
// from disk. Reading the tree instead of parsing tool output removes a class
// of bugs (locale-dependent columns, names with spaces, truncated listings).
// Symlinks are listed but never uploaded: there is nothing to copy, and
// following one would leave the tree.
func collectEntries(root string) ([]entry, int64) {
	entries := make([]entry, 0)
	var total int64
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == root {
			return nil
		}
		relative, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return nil
		}
		relative = filepath.ToSlash(relative)
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			entries = append(entries, entry{Name: relative, Skipped: "symlink"})
		case d.IsDir():
			entries = append(entries, entry{Name: relative + "/", IsDir: true})
		case !d.Type().IsRegular():
			entries = append(entries, entry{Name: relative, Skipped: "not a file"})
		default:
			info, infoErr := d.Info()
			if infoErr != nil {
				entries = append(entries, entry{Name: relative, Skipped: "unreadable"})
				return nil
			}
			total += info.Size()
			entries = append(entries, entry{Name: relative, Size: info.Size()})
		}
		return nil
	})
	return entries, total
}
