// SPDX-License-Identifier: Apache-2.0
// Copyright (c) 2026 SidreLabs.

// Command archive-service is the OpenCloud Archive Service: server-side
// archive extraction for OpenCloud. Project home:
// https://github.com/e-onux/opencloud-archive
//
// # Why this service exists
//
// OpenCloud web extensions run in the browser: they are Module Federation
// remotes served from the web assets directory, and there is no server-side
// plugin loader. A browser extension can read zip, tar and gzip on its own,
// but rar, 7z, bzip2, xz and zstd need codecs no browser ships, and a large
// archive does not fit in a tab. This service fills exactly that gap and
// nothing else.
//
// It is written in Go because OpenCloud's own server is: an OpenCloud
// contributor can read, build and change it with the toolchain they already
// use, and it compiles to one static binary with no third-party modules.
//
// # What it does not do
//
// It holds no credentials, no database and no state beyond the extraction it
// is working on. It never decides who someone is: the browser sends the
// user's own OpenCloud access token, and every read and write goes back to
// OpenCloud with that token, so OpenCloud alone decides what the caller may
// touch. The service only adds CPU. It cannot read a file the caller could
// not read, cannot write where the caller could not write, and has no
// identity of its own to steal.
//
// # Lifecycle
//
//	POST   /v1/open               download as the user, extract into a private
//	                              temp directory, return the entry list (names
//	                              and sizes read from disk, no tool output parsing)
//	GET    /v1/open/{id}/entry    the first bytes of one entry, for previewing
//	GET    /v1/open/{id}/office   one office document rendered as PDF
//	POST   /v1/convert            office bytes the caller already holds, as PDF
//	POST   /v1/write              upload chosen entries into a folder as the user
//	DELETE /v1/open/{id}          drop an extraction early
//	GET    /health                liveness; details for signed-in callers
//
// An extraction belongs to the user who created it; another valid token
// cannot read, render, write or close it.
//
// # Optional virus scanning
//
// Off by default. One variable turns it on, and no code changes:
//
//	SCAN_MODE=clamd    CLAMD_ADDR=clamav:3310
//	SCAN_MODE=command  SCAN_COMMAND="clamscan --no-summary {path}"
//
// Extracted files are scanned BEFORE they reach the cloud, which is the
// point: an archive is exactly where unscanned content hides. SCAN_ACTION
// decides what a finding means: "block" (default) refuses that entry, "flag"
// uploads it and marks it in the response. A scanner that is configured but
// unreachable fails CLOSED: nothing is written, because a scan that did not
// happen is not a pass.
//
// # Gates
//
// Enforced before anything is written back: archive size, extracted total,
// entry count, single entry size, wall clock per tool run, the service-wide
// disk budget, and the path rules in safeRelativePath (no absolute paths, no
// "..", no control characters). External tools run without path-override
// flags, so libarchive's and 7-Zip's own sanitising stays on; our check is
// the second gate, not the only one.
package main
