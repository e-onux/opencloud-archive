// SPDX-License-Identifier: Apache-2.0
// Copyright (c) 2026 SidreLabs.

package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

func main() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stdout, nil)))
	if err := run(); err != nil {
		slog.Error("the archive service stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := LoadConfig(os.Getenv)
	if err != nil {
		return err
	}
	if err := cfg.Validate(); err != nil {
		return err
	}
	if err := os.MkdirAll(cfg.WorkDir, 0o700); err != nil {
		return err
	}
	// A restart must not inherit someone else's half-written tree.
	leftovers, _ := filepath.Glob(filepath.Join(cfg.WorkDir, "open-*"))
	for _, leftover := range leftovers {
		removeAll(leftover)
	}

	server := NewServer(cfg)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				server.dropExpired()
			}
		}
	}()

	httpServer := &http.Server{
		Addr:              net.JoinHostPort(cfg.ListenHost, strconv.Itoa(cfg.ListenPort)),
		Handler:           server.Routes(),
		ReadHeaderTimeout: 30 * time.Second,
	}
	mount := cfg.BasePath
	if mount == "" {
		mount = "/"
	}
	slog.Info(Product+" "+Version, "listen", httpServer.Addr, "basePath", mount,
		"opencloud", cfg.OpenCloudURL, "tar", cfg.TarBin, "sevenZip", cfg.SevenZipBin,
		"scanning", cfg.ScanMode)

	failed := make(chan error, 1)
	go func() { failed <- httpServer.ListenAndServe() }()
	select {
	case err := <-failed:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutdown)
	}
	server.closeAll()
	return nil
}
