// SPDX-License-Identifier: Apache-2.0
// Copyright (c) 2026 SidreLabs.

package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// testConfig is the default configuration with a private work directory and
// the given overrides, read through the same LoadConfig as production.
func testConfig(t *testing.T, overrides map[string]string) Config {
	t.Helper()
	values := map[string]string{
		"OPENCLOUD_URL": "http://example.invalid",
		"WORK_DIR":      t.TempDir(),
	}
	for key, value := range overrides {
		values[key] = value
	}
	cfg, err := LoadConfig(func(name string) string { return values[name] })
	if err != nil {
		t.Fatalf("configuration: %v", err)
	}
	return cfg
}

// requireTool skips the test when a real tool is missing, so "skipped" shows
// up in `go test -v` and is never read as "passed".
func requireTool(t *testing.T, name string) {
	t.Helper()
	if _, err := exec.LookPath(name); err != nil {
		t.Skipf("%s is not installed here; run the tests inside the service image", name)
	}
}

// zeros is a reader of n zero bytes that allocates nothing.
type zeros struct{ left int64 }

func (z *zeros) Read(buffer []byte) (int, error) {
	if z.left == 0 {
		return 0, io.EOF
	}
	n := int64(len(buffer))
	if n > z.left {
		n = z.left
	}
	clear(buffer[:n])
	z.left -= n
	return int(n), nil
}

type tarMember struct {
	name string
	size int64 // filled with zeros when body is nil
	body []byte
}

// writeTar writes a tar (gzipped when the name ends in .gz) with our own
// writer. Used for hostile fixtures the real tools would refuse to produce.
func writeTar(t *testing.T, path string, members []tarMember) {
	t.Helper()
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var sink io.Writer = file
	var zipper *gzip.Writer
	if filepath.Ext(path) == ".gz" {
		zipper = gzip.NewWriter(file)
		sink = zipper
	}
	writer := tar.NewWriter(sink)
	for _, member := range members {
		size := member.size
		if member.body != nil {
			size = int64(len(member.body))
		}
		header := &tar.Header{Name: member.name, Mode: 0o644, Size: size, Typeflag: tar.TypeReg}
		if err := writer.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		var source io.Reader = &zeros{left: size}
		if member.body != nil {
			source = bytes.NewReader(member.body)
		}
		if _, err := io.Copy(writer, source); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if zipper != nil {
		if err := zipper.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
