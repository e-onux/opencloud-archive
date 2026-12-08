// SPDX-License-Identifier: Apache-2.0
// Copyright (c) 2026 SidreLabs.

package main

import (
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

const (
	// Version is the service version reported by /health.
	Version = "0.6.0"
	// Product is the name reported by /health.
	Product = "OpenCloud Archive Service by SidreLabs"
)

const (
	mib = int64(1) << 20
	gib = int64(1) << 30
)

// officeSuffixes is what Collabora can usefully render. Anything else is not
// sent to the converter at all.
var officeSuffixes = []string{
	".docx", ".doc", ".odt", ".rtf", ".xlsx", ".xls", ".ods", ".csv",
	".pptx", ".ppt", ".odp", ".odg", ".vsd", ".pub", ".epub",
}

// Config holds every setting. Each one comes from the environment and has a
// working default, so the service starts with no configuration file at all.
type Config struct {
	// OpenCloudURL is where tokens are checked and files are read and
	// written. There is no installation-specific default: point it at yours.
	OpenCloudURL string
	ListenHost   string
	ListenPort   int
	// BasePath is where the service is mounted behind a reverse proxy. Set it
	// when the proxy forwards the path as it came in (Traefik does), so no
	// stripPrefix middleware is needed: BASE_PATH=/archive makes the routes
	// /archive/health, /archive/v1/open, and so on.
	BasePath string

	MaxArchiveBytes int64
	MaxTotalBytes   int64
	MaxEntryBytes   int64
	MaxEntries      int
	ToolTimeout     time.Duration
	OpenTTL         time.Duration
	WorkDir         string
	// WorkBudgetBytes is everything this service keeps on disk AT ONCE:
	// downloaded archives plus the trees extracted from them, across all
	// users. Set it below the real size of the volume behind WorkDir (on
	// Kubernetes: below the emptyDir sizeLimit), so the service refuses work
	// before the kubelet evicts the pod.
	WorkBudgetBytes int64
	// MaxOpenPerUser and MaxInFlightPerUser are how many archives one user
	// may hold open, and open in parallel.
	MaxOpenPerUser     int
	MaxInFlightPerUser int
	// WatchInterval is how often a running extraction is measured against
	// its limits.
	WatchInterval time.Duration

	ScanMode     string
	ScanAction   string
	ClamdAddr    string
	ScanCommand  string
	ScanTimeout  time.Duration
	ScanMaxBytes int64

	// CollaboraURL turns on office preview; empty means off, and then the
	// panel simply offers no preview for office files. Point it at a
	// Collabora/CODE instance INSIDE the cluster.
	//
	// GOTCHA, measured: Collabora refuses convert-to from a browser address
	// (net.post_allow), and the path must carry its service root. With
	// net.service_root=/office the endpoint is /office/cool/convert-to/<format>,
	// and a request to /cool/convert-to answers 400 "does not start with prefix".
	CollaboraURL    string
	ConvertTimeout  time.Duration
	ConvertMaxBytes int64

	PreviewDefaultBytes int64
	PreviewMaxBytes     int64

	TarBin      string
	SevenZipBin string
}

// envReader reads typed values and remembers the first malformed one, so a
// typo in a limit stops the service at startup instead of silently using a
// default.
type envReader struct {
	get func(string) string
	err error
}

func (e *envReader) str(name, fallback string) string {
	if value := strings.TrimSpace(e.get(name)); value != "" {
		return value
	}
	return fallback
}

func (e *envReader) int64(name string, fallback int64) int64 {
	raw := strings.TrimSpace(e.get(name))
	if raw == "" {
		return fallback
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil && e.err == nil {
		e.err = fmt.Errorf("%s must be a whole number (got %q)", name, raw)
	}
	return value
}

func (e *envReader) seconds(name string, fallback float64) time.Duration {
	raw := strings.TrimSpace(e.get(name))
	value := fallback
	if raw != "" {
		parsed, err := strconv.ParseFloat(raw, 64)
		if err != nil && e.err == nil {
			e.err = fmt.Errorf("%s must be a number of seconds (got %q)", name, raw)
		}
		value = parsed
	}
	return time.Duration(value * float64(time.Second))
}

// LoadConfig reads the configuration through getenv (os.Getenv in
// production, a map in tests).
func LoadConfig(getenv func(string) string) (Config, error) {
	env := &envReader{get: getenv}
	cfg := Config{
		OpenCloudURL: strings.TrimRight(env.str("OPENCLOUD_URL", "http://opencloud:80"), "/"),
		ListenHost:   env.str("LISTEN_HOST", "0.0.0.0"),
		ListenPort:   int(env.int64("LISTEN_PORT", 8080)),
		BasePath:     basePath(getenv("BASE_PATH")),

		MaxArchiveBytes:    env.int64("MAX_ARCHIVE_BYTES", 2*gib),
		MaxTotalBytes:      env.int64("MAX_TOTAL_BYTES", 8*gib),
		MaxEntryBytes:      env.int64("MAX_ENTRY_BYTES", 2*gib),
		MaxEntries:         int(env.int64("MAX_ENTRIES", 20000)),
		ToolTimeout:        env.seconds("TOOL_TIMEOUT_S", 600),
		OpenTTL:            env.seconds("OPEN_TTL_S", 900),
		WorkDir:            env.str("WORK_DIR", "/tmp/archive-service"),
		WorkBudgetBytes:    env.int64("WORK_BUDGET_BYTES", 10*gib),
		MaxOpenPerUser:     int(env.int64("MAX_OPEN_PER_USER", 2)),
		MaxInFlightPerUser: int(env.int64("MAX_INFLIGHT_PER_USER", 1)),
		WatchInterval:      env.seconds("WATCH_INTERVAL_S", 0.2),

		ScanMode:     strings.ToLower(env.str("SCAN_MODE", "off")),
		ScanAction:   strings.ToLower(env.str("SCAN_ACTION", "block")),
		ClamdAddr:    env.str("CLAMD_ADDR", ""),
		ScanCommand:  env.str("SCAN_COMMAND", ""),
		ScanTimeout:  env.seconds("SCAN_TIMEOUT_S", 120),
		ScanMaxBytes: env.int64("SCAN_MAX_BYTES", 256*mib),

		CollaboraURL:    strings.TrimRight(env.str("COLLABORA_URL", ""), "/"),
		ConvertTimeout:  env.seconds("CONVERT_TIMEOUT_S", 120),
		ConvertMaxBytes: env.int64("CONVERT_MAX_BYTES", 64*mib),

		PreviewDefaultBytes: env.int64("PREVIEW_DEFAULT_BYTES", mib),
		PreviewMaxBytes:     env.int64("PREVIEW_MAX_BYTES", 8*mib),

		TarBin:      firstTool([]string{"bsdtar", "tar"}, env.str("TAR_BIN", "")),
		SevenZipBin: firstTool([]string{"7zz", "7z", "7za"}, env.str("SEVENZIP_BIN", "")),
	}
	return cfg, env.err
}

func basePath(raw string) string {
	trimmed := strings.Trim(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		return ""
	}
	return "/" + trimmed
}

// firstTool picks the first tool that exists, so a different base image needs
// no edit. Deliberately not a hardcoded path: Debian ships the official 7-Zip
// CLI as "7zz" in some releases and "7z" in others (measured: Debian trixie's
// 7zip package installs /usr/bin/7z), and other distributions differ again.
func firstTool(candidates []string, override string) string {
	if override != "" {
		return override
	}
	for _, name := range candidates {
		if _, err := exec.LookPath(name); err == nil {
			return name
		}
	}
	return candidates[0]
}

// Validate refuses a configuration that cannot work. Starting with a
// half-configured scanner would be the worst outcome: writes would fail one
// by one at runtime instead of at deploy time.
func (c Config) Validate() error {
	switch c.ScanMode {
	case "off", "clamd", "command":
	default:
		return fmt.Errorf("SCAN_MODE must be off, clamd or command (got %q)", c.ScanMode)
	}
	switch c.ScanAction {
	case "block", "flag":
	default:
		return fmt.Errorf("SCAN_ACTION must be block or flag (got %q)", c.ScanAction)
	}
	if c.ScanMode == "clamd" && !strings.Contains(c.ClamdAddr, ":") {
		return errors.New("SCAN_MODE=clamd needs CLAMD_ADDR=host:port")
	}
	if c.ScanMode == "command" && !strings.Contains(c.ScanCommand, "{path}") {
		return errors.New("SCAN_MODE=command needs SCAN_COMMAND with a {path} placeholder")
	}
	if c.MaxArchiveBytes <= 0 || c.MaxTotalBytes <= 0 || c.MaxEntryBytes <= 0 || c.MaxEntries <= 0 {
		return errors.New("the size and entry limits must be positive")
	}
	if c.MaxOpenPerUser < 1 || c.MaxInFlightPerUser < 1 {
		return errors.New("MAX_OPEN_PER_USER and MAX_INFLIGHT_PER_USER must be at least 1")
	}
	if c.WatchInterval <= 0 || c.ToolTimeout <= 0 || c.OpenTTL <= 0 {
		return errors.New("WATCH_INTERVAL_S, TOOL_TIMEOUT_S and OPEN_TTL_S must be positive")
	}
	return nil
}

// ScanningEnabled reports whether extracted files are scanned before upload.
func (c Config) ScanningEnabled() bool {
	return c.ScanMode == "clamd" || c.ScanMode == "command"
}

// scanningLabel is what the API reports as the scan mode.
func (c Config) scanningLabel() string {
	if c.ScanningEnabled() {
		return c.ScanMode
	}
	return "off"
}

// officeConvertible reports whether a file with this name is sent to the
// converter.
func (c Config) officeConvertible(name string) bool {
	if c.CollaboraURL == "" {
		return false
	}
	lowered := strings.ToLower(name)
	for _, suffix := range officeSuffixes {
		if strings.HasSuffix(lowered, suffix) {
			return true
		}
	}
	return false
}
