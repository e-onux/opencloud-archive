// SPDX-License-Identifier: Apache-2.0
// Copyright (c) 2026 SidreLabs.

package main

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func sampleFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sample.txt")
	if err := os.WriteFile(path, []byte("sample\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestScanCommandVerdicts(t *testing.T) {
	path := sampleFile(t)
	clean := NewServer(testConfig(t, map[string]string{"SCAN_MODE": "command", "SCAN_COMMAND": "true {path}"}))
	if ok, detail, err := clean.scanFile(context.Background(), path); err != nil || !ok {
		t.Errorf("exit 0 should mean clean, got %v %q %v", ok, detail, err)
	}
	infected := NewServer(testConfig(t, map[string]string{"SCAN_MODE": "command", "SCAN_COMMAND": "false {path}"}))
	if ok, _, err := infected.scanFile(context.Background(), path); err != nil || ok {
		t.Errorf("exit 1 should mean infected, got clean=%v err=%v", ok, err)
	}
	// Run through sh: the test tmpfs is mounted noexec in the image.
	script := filepath.Join(t.TempDir(), "exit2.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexit 2\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	broken := NewServer(testConfig(t, map[string]string{"SCAN_MODE": "command", "SCAN_COMMAND": "sh " + script + " {path}"}))
	var scanErr *scanError
	if _, _, err := broken.scanFile(context.Background(), path); !errors.As(err, &scanErr) || !strings.Contains(err.Error(), "exit 2") {
		t.Errorf("an exit code other than 0 or 1 must be a scan failure, got %v", err)
	}
}

// An unreachable clamd must be an error, never a quiet pass. This is the gate
// that keeps "the scanner was down" from turning into "the file was clean".
func TestUnreachableClamdFailsClosed(t *testing.T) {
	s := NewServer(testConfig(t, map[string]string{"SCAN_MODE": "clamd", "CLAMD_ADDR": "127.0.0.1:1"}))
	var scanErr *scanError
	if _, _, err := s.scanFile(context.Background(), sampleFile(t)); !errors.As(err, &scanErr) {
		t.Fatalf("unreachable clamd did not fail closed: %v", err)
	}
}

// fakeClamd speaks just enough INSTREAM to check the client: it reads chunks
// until the zero-length one, then answers like clamd does to a "z" command,
// with a NUL-terminated line.
func fakeClamd(t *testing.T, reply string) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				command := make([]byte, len("zINSTREAM\x00"))
				if _, err := io.ReadFull(conn, command); err != nil || string(command) != "zINSTREAM\x00" {
					return
				}
				size := make([]byte, 4)
				for {
					if _, err := io.ReadFull(conn, size); err != nil {
						return
					}
					n := int64(size[0])<<24 | int64(size[1])<<16 | int64(size[2])<<8 | int64(size[3])
					if n == 0 {
						break
					}
					if _, err := io.CopyN(io.Discard, conn, n); err != nil {
						return
					}
				}
				_, _ = conn.Write([]byte(reply + "\x00"))
			}(conn)
		}
	}()
	return listener.Addr().String()
}

func TestClamdVerdicts(t *testing.T) {
	path := sampleFile(t)
	for reply, wantClean := range map[string]bool{
		"stream: OK":                         true,
		"stream: Eicar-Test-Signature FOUND": false,
	} {
		s := NewServer(testConfig(t, map[string]string{"SCAN_MODE": "clamd", "CLAMD_ADDR": fakeClamd(t, reply)}))
		clean, detail, err := s.scanFile(context.Background(), path)
		if err != nil || clean != wantClean {
			t.Errorf("reply %q: clean=%v detail=%q err=%v, want clean=%v", reply, clean, detail, err, wantClean)
		}
		if !wantClean && detail != "Eicar-Test-Signature FOUND" {
			t.Errorf("reply %q: detail %q does not name the finding", reply, detail)
		}
	}
	s := NewServer(testConfig(t, map[string]string{"SCAN_MODE": "clamd", "CLAMD_ADDR": fakeClamd(t, "INSTREAM size limit exceeded. ERROR")}))
	var scanErr *scanError
	if _, _, err := s.scanFile(context.Background(), path); !errors.As(err, &scanErr) {
		t.Errorf("a clamd error reply must be a scan failure, got %v", err)
	}
}
