// SPDX-License-Identifier: Apache-2.0
// Copyright (c) 2026 SidreLabs.

package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// renderTypes is what a render may come back as. No HTML on purpose: the
// service answers on the same origin as OpenCloud, and an HTML rendering of a
// document from an archive is attacker-shaped markup. The browser extension
// only ever asks for PDF.
var renderTypes = []struct{ format, contentType string }{
	{"pdf", "application/pdf"},
	{"png", "image/png"},
	{"txt", "text/plain; charset=utf-8"},
}

func renderFormat(r *http.Request) (format, contentType string, err error) {
	format = strings.ToLower(r.URL.Query().Get("format"))
	if format == "" {
		format = "pdf"
	}
	var known []string
	for _, candidate := range renderTypes {
		if candidate.format == format {
			return format, candidate.contentType, nil
		}
		known = append(known, candidate.format)
	}
	return "", "", badRequest("format must be one of: "+strings.Join(known, ", "), nil)
}

// convertOffice renders an office document through Collabora, in memory.
//
// Nothing is written to the user's cloud: the bytes come out of the archive,
// go to the converter and come back as a PDF (or PNG, or text). That is what
// makes previewing a document inside an archive possible without extracting
// the archive first.
func (s *Server) convertOffice(ctx context.Context, data []byte, fileName, format string) ([]byte, error) {
	if s.cfg.CollaboraURL == "" {
		return nil, failure(http.StatusServiceUnavailable, "office preview is not configured", nil)
	}
	if int64(len(data)) > s.cfg.ConvertMaxBytes {
		return nil, badRequest("file too large to render", map[string]any{"limit": s.cfg.ConvertMaxBytes})
	}
	if fileName == "" {
		fileName = "document"
	}
	var form bytes.Buffer
	writer := multipart.NewWriter(&form)
	part, err := writer.CreateFormFile("data", fileName)
	if err != nil {
		return nil, err
	}
	if _, err := part.Write(data); err != nil {
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, s.cfg.ConvertTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost,
		s.cfg.CollaboraURL+"/cool/convert-to/"+format, &form)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", writer.FormDataContentType())
	const hint = "check that COLLABORA_URL carries the service root, e.g. .../office"
	response, err := s.client.Do(request)
	if err != nil {
		return nil, failure(http.StatusBadGateway, "converter did not answer", map[string]any{"hint": hint})
	}
	defer response.Body.Close()
	rendered, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK || len(rendered) == 0 {
		return nil, failure(http.StatusBadGateway,
			fmt.Sprintf("converter answered HTTP %d", response.StatusCode), map[string]any{"hint": hint})
	}
	return rendered, nil
}

func writeRendered(w http.ResponseWriter, contentType string, rendered []byte) {
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(rendered)
}

// handleOffice renders one archived office document (default: PDF).
func (s *Server) handleOffice(w http.ResponseWriter, r *http.Request) error {
	_, userID, err := s.authenticate(r)
	if err != nil {
		return err
	}
	open, err := s.lookup(r.PathValue("id"), userID)
	if err != nil {
		return err
	}
	if _, ok := safeRelativePath(r.URL.Query().Get("name")); !ok {
		return badRequest("name required and must be a safe relative path", nil)
	}
	format, contentType, err := renderFormat(r)
	if err != nil {
		return err
	}
	file, err := resolveEntry(open, r.URL.Query().Get("name"))
	if err != nil {
		return err
	}
	name := filepath.Base(file)
	if !s.cfg.officeConvertible(name) {
		return badRequest("this file type is not rendered", map[string]any{"name": name})
	}
	// Size BEFORE reading: an extracted entry can be gigabytes, and reading it
	// whole just to have the converter refuse it would exhaust memory first.
	info, err := os.Stat(file)
	if err != nil {
		return failure(http.StatusNotFound, "entry not found", nil)
	}
	if info.Size() > s.cfg.ConvertMaxBytes {
		return badRequest("file too large to render", map[string]any{"limit": s.cfg.ConvertMaxBytes})
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	rendered, err := s.convert(r.Context(), data, name, format)
	if err != nil {
		return err
	}
	slog.Info("rendered an entry", "entry", name, "archive", open.fileName, "format", format, "bytes", len(rendered))
	writeRendered(w, contentType, rendered)
	return nil
}

// handleConvert renders office bytes the CALLER already has.
//
// The browser half opens zip and tar itself, so it holds the document but has
// no way to render it. Rather than making it open the archive a second time
// on the server, it posts the bytes here and gets a PDF back. The caller is
// still authenticated, and nothing is stored: the bytes live for one request.
func (s *Server) handleConvert(w http.ResponseWriter, r *http.Request) error {
	if _, _, err := s.authenticate(r); err != nil {
		return err
	}
	name := r.URL.Query().Get("name")
	if name == "" {
		name = "document"
	}
	name = name[strings.LastIndex(name, "/")+1:]
	format, contentType, err := renderFormat(r)
	if err != nil {
		return err
	}
	if !s.cfg.officeConvertible(name) {
		return badRequest("this file type is not rendered", map[string]any{"name": name})
	}
	// One byte past the limit is enough to know the body is too large.
	data, err := io.ReadAll(io.LimitReader(r.Body, s.cfg.ConvertMaxBytes+1))
	if err != nil {
		return badRequest("the body could not be read", nil)
	}
	if len(data) == 0 {
		return badRequest("empty body", nil)
	}
	if int64(len(data)) > s.cfg.ConvertMaxBytes {
		return badRequest("file too large to render", map[string]any{"limit": s.cfg.ConvertMaxBytes})
	}
	rendered, err := s.convert(r.Context(), data, name, format)
	if err != nil {
		return err
	}
	slog.Info("rendered a posted document", "name", name, "format", format, "in", len(data), "out", len(rendered))
	writeRendered(w, contentType, rendered)
	return nil
}
