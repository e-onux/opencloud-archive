// SPDX-License-Identifier: Apache-2.0
// Copyright (c) 2026 SidreLabs.

package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

// scanError means the scanner gave no verdict. Callers must fail closed on it.
type scanError struct{ reason string }

func (e *scanError) Error() string { return e.reason }

func scanFailed(format string, args ...any) error {
	return &scanError{reason: fmt.Sprintf(format, args...)}
}

var infectedMarker = regexp.MustCompile(`(?i)\bFOUND\b`)

// scanFile gives one verdict for one file, or a *scanError when there is no
// verdict.
func (s *Server) scanFile(ctx context.Context, path string) (clean bool, detail string, err error) {
	info, err := os.Stat(path)
	if err != nil {
		return false, "", scanFailed("cannot read the file to scan: %v", err)
	}
	if info.Size() > s.cfg.ScanMaxBytes {
		return false, "", scanFailed("file larger than SCAN_MAX_BYTES (%d)", s.cfg.ScanMaxBytes)
	}
	if s.cfg.ScanMode == "clamd" {
		return scanWithClamd(s.cfg.ClamdAddr, s.cfg.ScanTimeout, path)
	}
	return scanWithCommand(ctx, s.cfg.ScanCommand, s.cfg.ScanTimeout, path)
}

// scanWithClamd streams the file to clamd with INSTREAM and reads one verdict.
// The protocol is small on purpose: no client library is needed, which keeps
// the service easy to maintain and easy to point at any clamd.
func scanWithClamd(addr string, timeout time.Duration, path string) (bool, string, error) {
	if !strings.Contains(addr, ":") {
		return false, "", scanFailed("CLAMD_ADDR must be host:port")
	}
	conn, err := net.DialTimeout("tcp", addr, timeout)
	if err != nil {
		return false, "", scanFailed("clamd unreachable at %s", addr)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(timeout)); err != nil {
		return false, "", scanFailed("clamd connection failed: %v", err)
	}
	file, err := os.Open(path)
	if err != nil {
		return false, "", scanFailed("cannot read the file to scan: %v", err)
	}
	defer file.Close()

	if _, err := conn.Write([]byte("zINSTREAM\x00")); err != nil {
		return false, "", scanFailed("clamd stream failed: %v", err)
	}
	chunk := make([]byte, 64*1024)
	size := make([]byte, 4)
	for {
		n, readErr := file.Read(chunk)
		if n > 0 {
			binary.BigEndian.PutUint32(size, uint32(n))
			if _, err := conn.Write(append(size, chunk[:n]...)); err != nil {
				return false, "", scanFailed("clamd stream failed: %v", err)
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return false, "", scanFailed("cannot read the file to scan: %v", readErr)
		}
	}
	if _, err := conn.Write([]byte{0, 0, 0, 0}); err != nil {
		return false, "", scanFailed("clamd stream failed: %v", err)
	}
	raw, err := io.ReadAll(io.LimitReader(conn, 4096))
	if err != nil && len(raw) == 0 {
		return false, "", scanFailed("clamd gave no answer: %v", err)
	}
	// A "z" command gets a reply terminated by a NUL byte, not a newline.
	reply := strings.TrimSpace(strings.Trim(string(raw), "\x00"))
	switch {
	case reply == "":
		return false, "", scanFailed("clamd gave no answer")
	case strings.HasSuffix(reply, "OK"):
		return true, "clean", nil
	case infectedMarker.MatchString(reply):
		_, verdict, _ := strings.Cut(reply, ":")
		return false, strings.TrimSpace(verdict), nil
	}
	return false, "", scanFailed("clamd said: %s", truncate(reply, 200))
}

// scanWithCommand runs SCAN_COMMAND. Exit 0 means clean, 1 means infected,
// anything else is an error. That is the clamscan convention, which most
// scanners follow or can be wrapped into, so "easy to hook up" does not mean
// "only ClamAV".
func scanWithCommand(ctx context.Context, command string, timeout time.Duration, path string) (bool, string, error) {
	if !strings.Contains(command, "{path}") {
		return false, "", scanFailed("SCAN_COMMAND must contain {path}")
	}
	argv := strings.Fields(command)
	for i, part := range argv {
		argv[i] = strings.ReplaceAll(part, "{path}", path)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var output bytes.Buffer
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Stdout = &output
	cmd.Stderr = &output
	err := cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return false, "", scanFailed("scan command timed out")
	}
	text := strings.TrimSpace(output.String())
	var exit *exec.ExitError
	switch {
	case err == nil:
		return true, "clean", nil
	case errors.As(err, &exit) && exit.ExitCode() == 1:
		if text == "" {
			return false, "infected", nil
		}
		return false, lastRunes(text, 200), nil
	case errors.As(err, &exit):
		return false, "", scanFailed("scan command exit %d: %s", exit.ExitCode(), lastRunes(text, 200))
	}
	return false, "", scanFailed("scan command failed to run: %v", err)
}

func truncate(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit])
}

func lastRunes(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[len(runes)-limit:])
}
