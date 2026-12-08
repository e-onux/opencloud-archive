// SPDX-License-Identifier: Apache-2.0
// Copyright (c) 2026 SidreLabs.

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const shortOfDisk = "the archive service is short of disk right now; try again shortly"

func (s *Server) limitError(g *guard) error {
	switch g.stopped {
	case stopBudget:
		return busy(shortOfDisk)
	case stopEntries:
		return badRequest("too many entries", g.detail)
	}
	return badRequest("extracted total over the limit", g.detail)
}

// authenticate checks the header shape, then asks OpenCloud who the caller is.
func (s *Server) authenticate(r *http.Request) (auth, userID string, err error) {
	auth, err = authHeader(r)
	if err != nil {
		return "", "", err
	}
	userID, err = s.whoAmI(r.Context(), auth)
	return auth, userID, err
}

// handleOpen downloads an archive as the user and extracts it under guard.
func (s *Server) handleOpen(w http.ResponseWriter, r *http.Request) error {
	auth, userID, err := s.authenticate(r)
	if err != nil {
		return err
	}
	body, err := s.readJSONObject(w, r)
	if err != nil {
		return err
	}
	fileID := strings.TrimSpace(asString(body["fileId"]))
	fileName := asString(body["fileName"])
	if fileName == "" {
		fileName = "archive"
	}
	fileName = strings.TrimSpace(fileName)
	if fileID == "" {
		return badRequest("fileId required", nil)
	}

	s.dropExpired()
	s.mu.Lock()
	if s.inFlightUsers[userID] >= s.cfg.MaxInFlightPerUser {
		s.mu.Unlock()
		return failure(http.StatusTooManyRequests, "another archive of yours is still opening", nil)
	}
	closed := s.makeRoomForLocked(userID)
	if s.diskCommittedLocked() >= s.cfg.WorkBudgetBytes {
		s.mu.Unlock()
		for _, dir := range closed {
			removeAll(dir)
		}
		return busy(shortOfDisk)
	}
	token := randomHex(8)
	s.inFlight[token] = 0
	s.inFlightUsers[userID]++
	s.mu.Unlock()
	for _, dir := range closed {
		removeAll(dir)
	}
	defer func() {
		s.mu.Lock()
		delete(s.inFlight, token)
		if s.inFlightUsers[userID]--; s.inFlightUsers[userID] <= 0 {
			delete(s.inFlightUsers, userID)
		}
		s.mu.Unlock()
	}()

	if err := os.MkdirAll(s.cfg.WorkDir, 0o700); err != nil {
		return err
	}
	dir, err := os.MkdirTemp(s.cfg.WorkDir, "open-")
	if err != nil {
		return err
	}
	kept := false
	defer func() {
		if !kept {
			removeAll(dir)
		}
	}()
	archivePath := filepath.Join(dir, "archive.bin")
	root := filepath.Join(dir, "tree")
	if err := os.Mkdir(root, 0o700); err != nil {
		return err
	}

	account := func(onDisk int64) error {
		s.mu.Lock()
		s.inFlight[token] = onDisk
		over := s.diskCommittedLocked() > s.cfg.WorkBudgetBytes
		s.mu.Unlock()
		if over {
			return busy(shortOfDisk)
		}
		return nil
	}

	archiveBytes, err := s.download(r.Context(), auth, fileID, archivePath, account)
	if err != nil {
		return err
	}
	tool := pickTool(fileName)
	g := &guard{
		byteLimit:  s.cfg.MaxTotalBytes,
		entryLimit: s.cfg.MaxEntries,
		progress:   func(tree int64) error { return account(archiveBytes + tree) },
	}
	ok, tail := s.runTool(r.Context(), tool, archivePath, root, g)
	if !ok && g.stopped == "" {
		other := otherTool(tool)
		slog.Info("tool failed, retrying with the other one", "tool", tool, "file", fileName, "other", other)
		removeAll(root)
		if err := os.Mkdir(root, 0o700); err != nil {
			return err
		}
		ok, tail = s.runTool(r.Context(), other, archivePath, root, g)
		tool = other
	}
	if g.stopped != "" {
		slog.Warn("stopped an extraction", "file", fileName, "user", userID, "limit", g.stopped, "detail", g.detail)
		return s.limitError(g)
	}
	if !ok {
		return badRequest("archive could not be opened", map[string]any{"detail": tail})
	}

	entries, total := collectEntries(root)
	if len(entries) > s.cfg.MaxEntries {
		return badRequest("too many entries", map[string]any{"count": len(entries), "limit": s.cfg.MaxEntries})
	}
	if total > s.cfg.MaxTotalBytes {
		return badRequest("extracted total over the limit", map[string]any{"total": total, "limit": s.cfg.MaxTotalBytes})
	}
	if err := os.Remove(archivePath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		slog.Warn("could not remove the downloaded archive", "error", err)
	}

	openID := randomID(18)
	s.mu.Lock()
	s.opens[openID] = &openArchive{
		id: openID, userID: userID, fileID: fileID, fileName: fileName,
		dir: dir, tool: tool, diskBytes: total, created: time.Now(),
	}
	s.mu.Unlock()
	kept = true

	fileCount := 0
	for _, e := range entries {
		if !e.IsDir {
			fileCount++
		}
	}
	slog.Info("opened an archive", "file", fileName, "archiveBytes", archiveBytes, "tool", tool,
		"user", userID, "entries", len(entries), "bytes", total)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "openId": openID, "tool": tool, "entries": entries,
		"totalBytes": total, "fileCount": fileCount,
		"scanning":         s.cfg.scanningLabel(),
		"expiresInSeconds": int(s.cfg.OpenTTL.Seconds()),
	})
	return nil
}

type writeResult struct {
	Name    string `json:"name"`
	OK      bool   `json:"ok"`
	Reason  string `json:"reason,omitempty"`
	Flagged string `json:"flagged,omitempty"`
}

type selectedFile struct {
	relative string // safe path inside the target folder
	path     string // file on disk
	size     int64
}

// handleWrite uploads chosen entries of an extraction into a folder, as the user.
func (s *Server) handleWrite(w http.ResponseWriter, r *http.Request) error {
	auth, userID, err := s.authenticate(r)
	if err != nil {
		return err
	}
	body, err := s.readJSONObject(w, r)
	if err != nil {
		return err
	}
	openID := asString(body["openId"])
	folderID := strings.TrimSpace(asString(body["targetFolderId"]))
	targetName, nameOK := safeRelativePath(asString(body["targetFolderName"]))
	if folderID == "" || !nameOK {
		return badRequest("targetFolderId and targetFolderName required", nil)
	}
	var names map[string]bool // nil means every file
	switch wanted := body["names"].(type) {
	case nil:
	case []any:
		names = make(map[string]bool, len(wanted))
		for _, name := range wanted {
			names[asString(name)] = true
		}
	default:
		return badRequest("names must be a list", nil)
	}

	open, err := s.lookup(openID, userID)
	if err != nil {
		return err
	}

	root := filepath.Join(open.dir, "tree")
	var selected []selectedFile
	results := make([]writeResult, 0)
	_ = filepath.WalkDir(root, func(file string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || !d.Type().IsRegular() {
			return nil
		}
		relative, relErr := filepath.Rel(root, file)
		if relErr != nil {
			return nil
		}
		relative = filepath.ToSlash(relative)
		if names != nil && !names[relative] {
			return nil
		}
		safe, ok := safeRelativePath(relative)
		if !ok {
			results = append(results, writeResult{Name: relative, Reason: "unsafe path"})
			return nil
		}
		info, infoErr := d.Info()
		if infoErr != nil {
			results = append(results, writeResult{Name: relative, Reason: "unreadable"})
			return nil
		}
		if info.Size() > s.cfg.MaxEntryBytes {
			results = append(results, writeResult{Name: relative, Reason: "entry over the size limit"})
			return nil
		}
		selected = append(selected, selectedFile{relative: safe, path: file, size: info.Size()})
		return nil
	})

	var total int64
	for _, file := range selected {
		total += file.size
	}
	if total > s.cfg.MaxTotalBytes {
		return badRequest("selection over the total limit", map[string]any{"total": total, "limit": s.cfg.MaxTotalBytes})
	}

	// Scan BEFORE uploading. A configured scanner that cannot answer stops
	// the whole write: a scan that did not happen is not a pass.
	findings := map[string]string{}
	if s.cfg.ScanningEnabled() && len(selected) > 0 {
		kept := selected[:0:0]
		for _, file := range selected {
			clean, detail, scanErr := s.scanFile(r.Context(), file.path)
			if scanErr != nil {
				slog.Error("scanner unavailable, refusing to write", "error", scanErr)
				return failure(http.StatusServiceUnavailable, "virus scanner unavailable, nothing was written",
					map[string]any{"detail": scanErr.Error(), "scanMode": s.cfg.ScanMode})
			}
			if !clean {
				findings[file.relative] = detail
				slog.Warn("infected entry", "entry", file.relative, "archive", open.fileName, "detail", detail)
				if s.cfg.ScanAction == "block" {
					results = append(results, writeResult{Name: file.relative, Reason: "virus found: " + detail})
					continue
				}
			}
			kept = append(kept, file)
		}
		selected = kept
	}

	ctx := r.Context()
	if err := s.makeFolder(ctx, auth, folderID, targetName); err != nil {
		return failure(http.StatusBadGateway, "the target folder could not be created",
			map[string]any{"detail": err.Error()})
	}
	for _, folder := range parentFolders(targetName, selected) {
		if err := s.makeFolder(ctx, auth, folderID, folder); err != nil {
			results = append(results, writeResult{Name: folder, Reason: err.Error()})
		}
	}
	for _, file := range selected {
		if err := s.putFile(ctx, auth, folderID, targetName+"/"+file.relative, file.path); err != nil {
			results = append(results, writeResult{Name: file.relative, Reason: err.Error()})
			continue
		}
		results = append(results, writeResult{Name: file.relative, OK: true, Flagged: findings[file.relative]})
	}

	written, allOK := 0, true
	for _, result := range results {
		if result.OK {
			written++
		} else {
			allOK = false
		}
	}
	slog.Info("wrote entries", "written", written, "selected", len(selected), "archive", open.fileName, "user", userID)
	if keep, _ := body["keepOpen"].(bool); !keep {
		s.closeOpen(open.id)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": allOK, "written": written, "targetFolder": targetName,
		"infected": len(findings), "scanning": s.cfg.scanningLabel(), "results": results,
	})
	return nil
}

// parentFolders lists the folders the selected files need, shallowest first,
// so each MKCOL has its parent already.
func parentFolders(target string, selected []selectedFile) []string {
	seen := map[string]bool{}
	var folders []string
	for _, file := range selected {
		for parent := path.Dir(file.relative); parent != "."; parent = path.Dir(parent) {
			folder := target + "/" + parent
			if !seen[folder] {
				seen[folder] = true
				folders = append(folders, folder)
			}
		}
	}
	sort.Slice(folders, func(i, j int) bool {
		di, dj := strings.Count(folders[i], "/"), strings.Count(folders[j], "/")
		if di != dj {
			return di < dj
		}
		return folders[i] < folders[j]
	})
	return folders
}

// resolveEntry turns a requested name into a file inside the extraction. Even
// with a safe-looking name, the resolved path must stay under the extraction
// root: a symlinked directory in the tree could point elsewhere.
func resolveEntry(open *openArchive, query string) (string, error) {
	safe, ok := safeRelativePath(query)
	if !ok {
		return "", badRequest("name required and must be a safe relative path", nil)
	}
	notFound := failure(http.StatusNotFound, "entry not found", nil)
	root, err := filepath.EvalSymlinks(filepath.Join(open.dir, "tree"))
	if err != nil {
		return "", notFound
	}
	resolved, err := filepath.EvalSymlinks(filepath.Join(root, filepath.FromSlash(safe)))
	if err != nil {
		return "", notFound
	}
	if !strings.HasPrefix(resolved, root+string(os.PathSeparator)) {
		return "", failure(http.StatusForbidden, "entry is outside the extraction", nil)
	}
	info, err := os.Lstat(resolved)
	if err != nil || !info.Mode().IsRegular() {
		return "", notFound
	}
	return resolved, nil
}

// handleEntry returns the first bytes of one extracted entry, for previewing.
//
// Preview is why this exists: the browser panel shows a text or image entry
// before anything is written to the cloud, and for rar or 7z it cannot read
// the archive itself. Only a prefix is sent, so a huge entry cannot be pulled
// through a preview click.
func (s *Server) handleEntry(w http.ResponseWriter, r *http.Request) error {
	_, userID, err := s.authenticate(r)
	if err != nil {
		return err
	}
	open, err := s.lookup(r.PathValue("id"), userID)
	if err != nil {
		return err
	}
	file, err := resolveEntry(open, r.URL.Query().Get("name"))
	if err != nil {
		return err
	}
	wanted := s.cfg.PreviewDefaultBytes
	if raw := r.URL.Query().Get("max"); raw != "" {
		if parsed, parseErr := strconv.ParseInt(raw, 10, 64); parseErr == nil {
			wanted = parsed
		}
	}
	wanted = max(1, min(wanted, s.cfg.PreviewMaxBytes))

	handle, err := os.Open(file)
	if err != nil {
		return failure(http.StatusNotFound, "entry not found", nil)
	}
	defer handle.Close()
	info, err := handle.Stat()
	if err != nil {
		return err
	}
	chunk := make([]byte, min(wanted, info.Size()))
	n, err := io.ReadFull(handle, chunk)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return err
	}
	chunk = chunk[:n]
	truncated := "0"
	if info.Size() > int64(n) {
		truncated = "1"
	}
	header := w.Header()
	header.Set("Content-Type", "application/octet-stream")
	header.Set("X-Entry-Size", strconv.FormatInt(info.Size(), 10))
	header.Set("X-Entry-Truncated", truncated)
	header.Set("Content-Length", strconv.Itoa(n))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(chunk)
	return nil
}

// handleClose drops an extraction early. Closing someone else's is a no-op.
func (s *Server) handleClose(w http.ResponseWriter, r *http.Request) error {
	_, userID, err := s.authenticate(r)
	if err != nil {
		return err
	}
	id := r.PathValue("id")
	s.mu.Lock()
	open := s.opens[id]
	s.mu.Unlock()
	if open != nil && open.userID == userID {
		s.closeOpen(id)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

func toolVersion(ctx context.Context, argv ...string) string {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, argv[0], argv[1:]...).Output()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return fmt.Sprintf("missing (%v)", err)
	}
	for _, line := range strings.Split(string(output), "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			return trimmed
		}
	}
	return "unknown"
}

// handleHealth answers liveness for anyone, and what this deployment can do
// for signed-in callers.
//
// Reporting measured capability instead of a hardcoded promise means an image
// that lost a codec, or a scanner that is down, shows up here rather than at
// the first user. The details (tool versions, limits, load) are only given to
// a caller OpenCloud accepts: an anonymous probe gets liveness and nothing an
// attacker could use to pick an exploit for the decoders.
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) error {
	alive := map[string]any{"ok": true, "product": Product, "version": Version}
	if r.Header.Get("Authorization") == "" {
		writeJSON(w, http.StatusOK, alive)
		return nil
	}
	if _, _, err := s.authenticate(r); err != nil {
		writeJSON(w, http.StatusOK, alive)
		return nil
	}
	ctx := r.Context()

	scanner := map[string]any{"mode": s.cfg.ScanMode, "action": s.cfg.ScanAction}
	if s.cfg.ScanningEnabled() {
		scanner["reachable"], scanner["probe"] = s.probeScanner(ctx)
	}

	converter := map[string]any{"configured": s.cfg.CollaboraURL != "", "formats": officeSuffixes}
	if s.cfg.CollaboraURL != "" {
		probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		request, _ := http.NewRequestWithContext(probeCtx, http.MethodGet, s.cfg.CollaboraURL+"/hosting/discovery", nil)
		response, err := s.client.Do(request)
		if err != nil {
			converter["reachable"], converter["status"] = false, "unreachable"
		} else {
			_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, mib))
			response.Body.Close()
			converter["reachable"], converter["status"] = response.StatusCode == http.StatusOK, response.StatusCode
		}
		cancel()
	}

	s.mu.Lock()
	openCount, committed := len(s.opens), s.diskCommittedLocked()
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "product": Product, "version": Version,
		"openExtractions":    openCount,
		"diskCommittedBytes": committed,
		"officePreview":      converter,
		"tools": map[string]string{
			s.cfg.TarBin:      toolVersion(ctx, s.cfg.TarBin, "--version"),
			s.cfg.SevenZipBin: toolVersion(ctx, s.cfg.SevenZipBin, "i"),
		},
		"scanner": scanner,
		"limits": map[string]any{
			"archiveBytes": s.cfg.MaxArchiveBytes, "totalBytes": s.cfg.MaxTotalBytes,
			"entryBytes": s.cfg.MaxEntryBytes, "entries": s.cfg.MaxEntries,
			"toolTimeoutSeconds": s.cfg.ToolTimeout.Seconds(), "openTtlSeconds": s.cfg.OpenTTL.Seconds(),
			"workBudgetBytes": s.cfg.WorkBudgetBytes, "openPerUser": s.cfg.MaxOpenPerUser,
			"inFlightPerUser": s.cfg.MaxInFlightPerUser,
		},
	})
	return nil
}

// probeScanner scans a small harmless file and reports whether the scanner
// answered and what it said.
func (s *Server) probeScanner(ctx context.Context) (bool, string) {
	probe, err := os.CreateTemp("", "archive-service-probe-*")
	if err != nil {
		return false, "could not write a probe file: " + err.Error()
	}
	defer os.Remove(probe.Name())
	_, writeErr := probe.WriteString("archive service scanner probe\n")
	closeErr := probe.Close()
	if writeErr != nil || closeErr != nil {
		return false, "could not write a probe file"
	}
	clean, detail, err := s.scanFile(ctx, probe.Name())
	if err != nil {
		return false, err.Error()
	}
	if clean {
		return true, "clean"
	}
	return true, detail
}
