// SPDX-License-Identifier: Apache-2.0
// Copyright (c) 2026 SidreLabs.

//go:build linux

package main

import (
	"log/slog"
	"syscall"
	"unsafe"
)

// capFileSize is best effort: no file the child writes may grow past limit
// bytes. prlimit(2) sets RLIMIT_FSIZE on the already started child; the
// standard library has no exported wrapper for another process, so the call
// is made directly. The watchdog in runTool still applies if this fails.
func capFileSize(pid int, limit int64) {
	value := syscall.Rlimit{Cur: uint64(limit), Max: uint64(limit)}
	_, _, errno := syscall.RawSyscall6(syscall.SYS_PRLIMIT64, uintptr(pid),
		uintptr(syscall.RLIMIT_FSIZE), uintptr(unsafe.Pointer(&value)), 0, 0, 0)
	if errno != 0 {
		slog.Warn("could not cap file size", "pid", pid, "error", errno.Error())
	}
}
