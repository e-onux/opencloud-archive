// SPDX-License-Identifier: Apache-2.0
// Copyright (c) 2026 SidreLabs.

//go:build !linux

package main

// capFileSize has no portable equivalent outside Linux; the watchdog in
// runTool alone applies there. The service is built and run on Linux.
func capFileSize(int, int64) {}
