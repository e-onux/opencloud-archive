// SPDX-License-Identifier: Apache-2.0
// Copyright (c) 2026 SidreLabs.

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// idleTimeout is how long a transfer to or from OpenCloud may sit without a
// single byte moving before it is abandoned. A slow but moving download of a
// large archive is fine; a stalled one is not.
const idleTimeout = 120 * time.Second

// authHeader takes the caller's Authorization header to pass it on UNCHANGED.
//
// The service deliberately does not parse or re-sign credentials. Whatever
// OpenCloud accepts, this accepts: an OIDC access token (what the browser
// extension holds) or Basic with an OpenCloud app token (what a script or an
// operator's test would use). Fewer code paths, and nothing here can widen
// what the caller may do.
func authHeader(r *http.Request) (string, error) {
	header := r.Header.Get("Authorization")
	scheme, _, found := strings.Cut(header, " ")
	scheme = strings.ToLower(scheme)
	if !found || (scheme != "bearer" && scheme != "basic") || len(header) < 16 {
		return "", failure(http.StatusUnauthorized,
			"Authorization header required (Bearer token or Basic app token)", nil)
	}
	return header, nil
}

// whoAmIOpenCloud asks OpenCloud who this caller is. That is the whole
// authentication story.
func (s *Server) whoAmIOpenCloud(ctx context.Context, auth string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, s.cfg.OpenCloudURL+"/graph/v1.0/me", nil)
	if err != nil {
		return "", err
	}
	request.Header.Set("Authorization", auth)
	response, err := s.client.Do(request)
	if err != nil {
		return "", failure(http.StatusBadGateway, "OpenCloud did not answer", nil)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", failure(http.StatusUnauthorized, "token rejected by OpenCloud", nil)
	}
	var me struct {
		ID any `json:"id"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, mib)).Decode(&me); err != nil {
		return "", failure(http.StatusUnauthorized, "no user id in OpenCloud reply", nil)
	}
	userID := asString(me.ID)
	if userID == "" {
		return "", failure(http.StatusUnauthorized, "no user id in OpenCloud reply", nil)
	}
	return userID, nil
}

// quotePart percent-encodes everything except the unreserved characters, so a
// name from an archive can never change the shape of the URL.
func quotePart(part string) string {
	const hex = "0123456789ABCDEF"
	var out strings.Builder
	for i := 0; i < len(part); i++ {
		c := part[i]
		if 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || '0' <= c && c <= '9' ||
			c == '-' || c == '_' || c == '.' || c == '~' {
			out.WriteByte(c)
			continue
		}
		out.WriteByte('%')
		out.WriteByte(hex[c>>4])
		out.WriteByte(hex[c&15])
	}
	return out.String()
}

func (s *Server) davURL(resourceID, relative string) string {
	base := s.cfg.OpenCloudURL + "/remote.php/dav/spaces/" + quotePart(resourceID)
	var parts []string
	for _, part := range strings.Split(relative, "/") {
		if part != "" {
			parts = append(parts, quotePart(part))
		}
	}
	if len(parts) == 0 {
		return base
	}
	return base + "/" + strings.Join(parts, "/")
}

// idleReader cancels its request when no byte has arrived for idleTimeout.
type idleReader struct {
	io.Reader
	timer *time.Timer
}

func (r idleReader) Read(buffer []byte) (int, error) {
	n, err := r.Reader.Read(buffer)
	r.timer.Reset(idleTimeout)
	return n, err
}

// download streams the archive to disk as the user, stopping at the size
// limit. progress is called with the bytes written so far after every chunk;
// an error from it stops the download (the disk budget uses that).
func (s *Server) download(ctx context.Context, auth, fileID, target string, progress func(int64) error) (int64, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stall := time.AfterFunc(idleTimeout, cancel)
	defer stall.Stop()

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, s.davURL(fileID, ""), nil)
	if err != nil {
		return 0, err
	}
	request.Header.Set("Authorization", auth)
	response, err := s.client.Do(request)
	if err != nil {
		return 0, failure(http.StatusBadGateway, "OpenCloud did not answer the download", nil)
	}
	defer response.Body.Close()
	switch {
	case response.StatusCode == http.StatusNotFound:
		return 0, badRequest("file not found", map[string]any{"fileId": fileID})
	case response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden:
		return 0, failure(http.StatusForbidden, "OpenCloud refused the read", nil)
	case response.StatusCode != http.StatusOK:
		return 0, badRequest(fmt.Sprintf("download failed with HTTP %d", response.StatusCode), nil)
	}

	file, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	body := idleReader{Reader: response.Body, timer: stall}
	buffer := make([]byte, mib)
	var written int64
	for {
		n, readErr := body.Read(buffer)
		if n > 0 {
			written += int64(n)
			if written > s.cfg.MaxArchiveBytes {
				return written, badRequest("archive larger than the limit",
					map[string]any{"limit": s.cfg.MaxArchiveBytes})
			}
			if progress != nil {
				if err := progress(written); err != nil {
					return written, err
				}
			}
			if _, err := file.Write(buffer[:n]); err != nil {
				return written, err
			}
		}
		if readErr == io.EOF {
			return written, file.Close()
		}
		if readErr != nil {
			return written, failure(http.StatusBadGateway, "the download from OpenCloud broke off", nil)
		}
	}
}

// putFile uploads one extracted file as the user.
func (s *Server) putFile(ctx context.Context, auth, folderID, relative, path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPut, s.davURL(folderID, relative), file)
	if err != nil {
		return err
	}
	request.ContentLength = info.Size()
	request.Header.Set("Authorization", auth)
	request.Header.Set("Content-Type", "application/octet-stream")
	response, err := s.client.Do(request)
	if err != nil {
		return fmt.Errorf("PUT failed: %w", err)
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, mib))
	switch response.StatusCode {
	case http.StatusOK, http.StatusCreated, http.StatusNoContent:
		return nil
	}
	return fmt.Errorf("PUT returned HTTP %d", response.StatusCode)
}

// makeFolder creates one folder as the user. 405 means it already exists,
// which is not an error here.
func (s *Server) makeFolder(ctx context.Context, auth, folderID, relative string) error {
	request, err := http.NewRequestWithContext(ctx, "MKCOL", s.davURL(folderID, relative), nil)
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", auth)
	response, err := s.client.Do(request)
	if err != nil {
		return fmt.Errorf("MKCOL failed: %w", err)
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, mib))
	if response.StatusCode != http.StatusCreated && response.StatusCode != http.StatusMethodNotAllowed {
		return fmt.Errorf("MKCOL returned HTTP %d", response.StatusCode)
	}
	return nil
}
