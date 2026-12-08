// SPDX-License-Identifier: Apache-2.0
// Copyright (c) 2026 SidreLabs.

package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"sort"
	"strconv"
	"sync"
	"time"
)

// openArchive is one extraction waiting for the user to preview or write from it.
type openArchive struct {
	id        string
	userID    string
	fileID    string
	fileName  string
	dir       string
	tool      string
	diskBytes int64
	created   time.Time
}

// Server is the whole service: configuration, the extractions it holds, and
// the two outside calls (OpenCloud, the office converter). Those two are
// fields so a test can stand in for them.
type Server struct {
	cfg    Config
	client *http.Client

	mu            sync.Mutex
	opens         map[string]*openArchive
	inFlight      map[string]int64 // opens still downloading or extracting: token -> bytes on disk now
	inFlightUsers map[string]int

	whoAmI  func(ctx context.Context, auth string) (string, error)
	convert func(ctx context.Context, data []byte, fileName, format string) ([]byte, error)
}

// NewServer builds a server for cfg. It does not touch the disk.
func NewServer(cfg Config) *Server {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// The token must only ever travel to OPENCLOUD_URL, never through a proxy
	// picked up from the environment.
	transport.Proxy = nil
	transport.ResponseHeaderTimeout = idleTimeout
	s := &Server{
		cfg:           cfg,
		client:        &http.Client{Transport: transport},
		opens:         map[string]*openArchive{},
		inFlight:      map[string]int64{},
		inFlightUsers: map[string]int{},
	}
	s.whoAmI = s.whoAmIOpenCloud
	s.convert = s.convertOffice
	return s
}

func (s *Server) expired(a *openArchive) bool {
	return time.Since(a.created) > s.cfg.OpenTTL
}

// diskCommittedLocked is the bytes this service holds on disk now: open trees
// plus work in flight. The caller holds s.mu.
func (s *Server) diskCommittedLocked() int64 {
	var total int64
	for _, open := range s.opens {
		total += open.diskBytes
	}
	for _, onDisk := range s.inFlight {
		total += onDisk
	}
	return total
}

func (s *Server) diskCommitted() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.diskCommittedLocked()
}

// lookup returns the caller's extraction, or the error the client should see.
func (s *Server) lookup(openID, userID string) (*openArchive, error) {
	s.mu.Lock()
	open := s.opens[openID]
	s.mu.Unlock()
	if open == nil || s.expired(open) {
		return nil, badRequest("openId unknown or expired; open the archive again", nil)
	}
	if open.userID != userID {
		return nil, failure(http.StatusForbidden, "this extraction belongs to another user", nil)
	}
	return open, nil
}

// closeOpen forgets an extraction and removes its directory.
func (s *Server) closeOpen(openID string) {
	s.mu.Lock()
	open := s.opens[openID]
	delete(s.opens, openID)
	s.mu.Unlock()
	if open != nil {
		removeAll(open.dir)
	}
}

func (s *Server) dropExpired() {
	s.mu.Lock()
	var gone []*openArchive
	for id, open := range s.opens {
		if s.expired(open) {
			gone = append(gone, open)
			delete(s.opens, id)
		}
	}
	s.mu.Unlock()
	for _, open := range gone {
		removeAll(open.dir)
		slog.Info("dropped expired extraction", "openId", open.id)
	}
}

// makeRoomForLocked keeps at most MaxOpenPerUser-1 older opens of this user,
// so the new one fits. It returns the directories to remove once s.mu is
// released. The caller holds s.mu.
func (s *Server) makeRoomForLocked(userID string) []string {
	var mine []*openArchive
	for _, open := range s.opens {
		if open.userID == userID {
			mine = append(mine, open)
		}
	}
	sort.Slice(mine, func(i, j int) bool { return mine[i].created.Before(mine[j].created) })
	excess := len(mine) - (s.cfg.MaxOpenPerUser - 1)
	var dirs []string
	for i := 0; i < excess; i++ {
		slog.Info("closing older extraction (per-user limit)", "openId", mine[i].id, "user", userID)
		delete(s.opens, mine[i].id)
		dirs = append(dirs, mine[i].dir)
	}
	return dirs
}

func removeAll(dir string) {
	if err := os.RemoveAll(dir); err != nil {
		slog.Warn("could not remove a work directory", "dir", dir, "error", err)
	}
}

// closeAll removes every extraction; used at shutdown.
func (s *Server) closeAll() {
	s.mu.Lock()
	opens := s.opens
	s.opens = map[string]*openArchive{}
	s.mu.Unlock()
	for _, open := range opens {
		removeAll(open.dir)
	}
}

// Routes returns the HTTP handler with every endpoint and the security headers.
func (s *Server) Routes() http.Handler {
	base := s.cfg.BasePath
	mux := http.NewServeMux()
	mux.Handle("GET "+base+"/health", handlerFunc(s.handleHealth))
	mux.Handle("POST "+base+"/v1/open", handlerFunc(s.handleOpen))
	mux.Handle("POST "+base+"/v1/write", handlerFunc(s.handleWrite))
	mux.Handle("GET "+base+"/v1/open/{id}/entry", handlerFunc(s.handleEntry))
	mux.Handle("GET "+base+"/v1/open/{id}/office", handlerFunc(s.handleOffice))
	mux.Handle("POST "+base+"/v1/convert", handlerFunc(s.handleConvert))
	mux.Handle("DELETE "+base+"/v1/open/{id}", handlerFunc(s.handleClose))
	if base != "" {
		// Also answer at the root, so a liveness probe inside the cluster does
		// not have to know the public mount point.
		mux.Handle("GET /health", handlerFunc(s.handleHealth))
	}
	return securityHeaders(mux)
}

// securityHeaders marks every answer as data for the extension's fetch(),
// never a page: nothing may be sniffed into HTML, framed, cached by a shared
// proxy or run as a document even if someone navigates to it directly.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header := w.Header()
		header.Set("X-Content-Type-Options", "nosniff")
		header.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; sandbox")
		header.Set("Cross-Origin-Resource-Policy", "same-origin")
		header.Set("Referrer-Policy", "no-referrer")
		header.Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

// bodyLimit is the largest request body accepted. The convert endpoint
// receives a whole document, so the limit follows the converter's limit.
func (s *Server) bodyLimit() int64 { return s.cfg.ConvertMaxBytes + mib }

// readJSONObject decodes a JSON object body.
func (s *Server) readJSONObject(w http.ResponseWriter, r *http.Request) (map[string]any, error) {
	var body map[string]any
	reader := http.MaxBytesReader(w, r.Body, s.bodyLimit())
	if err := json.NewDecoder(reader).Decode(&body); err != nil || body == nil {
		return nil, badRequest("body is not JSON", nil)
	}
	return body, nil
}

// asString turns a JSON value into text: strings as they are, numbers in
// their shortest form, anything else empty.
func asString(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case float64:
		return strconv.FormatFloat(typed, 'f', -1, 64)
	case json.Number:
		return typed.String()
	}
	return ""
}

func randomHex(n int) string {
	buffer := make([]byte, n)
	if _, err := io.ReadFull(rand.Reader, buffer); err != nil {
		panic("no randomness: " + err.Error())
	}
	return hex.EncodeToString(buffer)
}

func randomID(n int) string {
	buffer := make([]byte, n)
	if _, err := io.ReadFull(rand.Reader, buffer); err != nil {
		panic("no randomness: " + err.Error())
	}
	return base64.RawURLEncoding.EncodeToString(buffer)
}
