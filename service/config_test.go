// SPDX-License-Identifier: Apache-2.0
// Copyright (c) 2026 SidreLabs.

package main

import "testing"

func TestDefaultConfiguration(t *testing.T) {
	cfg := testConfig(t, nil)
	if err := cfg.Validate(); err != nil {
		t.Fatalf("default configuration rejected: %v", err)
	}
	if cfg.ScanningEnabled() {
		t.Error("scanning is on by default; a fresh deployment must write without a scanner")
	}
	if cfg.MaxArchiveBytes <= 0 || cfg.MaxTotalBytes < cfg.MaxArchiveBytes || cfg.OpenTTL <= 0 {
		t.Errorf("limits not set sensibly: archive %d, total %d, ttl %v",
			cfg.MaxArchiveBytes, cfg.MaxTotalBytes, cfg.OpenTTL)
	}
	if cfg.TarBin == "" || cfg.SevenZipBin == "" {
		t.Error("tool names not resolved")
	}
	if cfg.officeConvertible("report.docx") {
		t.Error("office preview is on although COLLABORA_URL is empty")
	}
}

func TestBasePath(t *testing.T) {
	for raw, want := range map[string]string{"": "", "/": "", " archive ": "/archive", "/archive/": "/archive", "a/b": "/a/b"} {
		if got := basePath(raw); got != want {
			t.Errorf("basePath(%q) = %q, want %q", raw, got, want)
		}
	}
}

// A half-configured scanner, or a typo in a limit, must stop the service at
// startup, not at runtime.
func TestBrokenConfigurationRefused(t *testing.T) {
	for _, broken := range []map[string]string{
		{"SCAN_MODE": "clamd", "CLAMD_ADDR": ""},
		{"SCAN_MODE": "command", "SCAN_COMMAND": "clamscan --no-summary"},
		{"SCAN_MODE": "sometimes"},
		{"SCAN_MODE": "command", "SCAN_COMMAND": "/bin/true {path}", "SCAN_ACTION": "maybe"},
		{"MAX_OPEN_PER_USER": "0"},
	} {
		cfg := testConfig(t, broken)
		if err := cfg.Validate(); err == nil {
			t.Errorf("broken configuration accepted: %v", broken)
		}
	}
	for _, typo := range []map[string]string{{"MAX_TOTAL_BYTES": "8G"}, {"TOOL_TIMEOUT_S": "ten"}} {
		values := map[string]string{"WORK_DIR": t.TempDir()}
		for key, value := range typo {
			values[key] = value
		}
		if _, err := LoadConfig(func(name string) string { return values[name] }); err == nil {
			t.Errorf("malformed value accepted: %v", typo)
		}
	}
	// Permitted twin: the same scanner settings, completed, are fine.
	cfg := testConfig(t, map[string]string{"SCAN_MODE": "command", "SCAN_COMMAND": "/bin/true {path}"})
	if err := cfg.Validate(); err != nil || !cfg.ScanningEnabled() {
		t.Errorf("complete scanner configuration refused: %v", err)
	}
}
