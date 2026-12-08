// SPDX-License-Identifier: Apache-2.0
// Copyright (c) 2026 SidreLabs.

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	aliceToken = "Bearer alice-token-0001"
	bobToken   = "Bearer bob-token-000001"
)

// fakeCloud stands in for OpenCloud: it knows two tokens, serves one archive,
// and behaves like WebDAV for writes (MKCOL and PUT need an existing parent,
// MKCOL on an existing folder answers 405).
type fakeCloud struct {
	archive []byte
	mu      sync.Mutex
	folders map[string]bool
	files   map[string][]byte
	server  *httptest.Server
}

func newFakeCloud(t *testing.T, archive []byte) *fakeCloud {
	t.Helper()
	cloud := &fakeCloud{archive: archive, folders: map[string]bool{"": true}, files: map[string][]byte{}}
	cloud.server = httptest.NewServer(http.HandlerFunc(cloud.serve))
	t.Cleanup(cloud.server.Close)
	return cloud
}

func (c *fakeCloud) serve(w http.ResponseWriter, r *http.Request) {
	users := map[string]string{aliceToken: "alice", bobToken: "bob"}
	user := users[r.Header.Get("Authorization")]
	if user == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	switch {
	case r.URL.Path == "/graph/v1.0/me":
		_ = json.NewEncoder(w).Encode(map[string]string{"id": user})
	case r.Method == http.MethodGet && r.URL.Path == "/remote.php/dav/spaces/archive-1":
		_, _ = w.Write(c.archive)
	case strings.HasPrefix(r.URL.Path, "/remote.php/dav/spaces/folder-1/"):
		name := strings.TrimPrefix(r.URL.Path, "/remote.php/dav/spaces/folder-1/")
		parent := path.Dir(name)
		if parent == "." {
			parent = ""
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		if !c.folders[parent] {
			http.Error(w, "parent missing", http.StatusConflict)
			return
		}
		switch r.Method {
		case "MKCOL":
			if c.folders[name] {
				http.Error(w, "exists", http.StatusMethodNotAllowed)
				return
			}
			c.folders[name] = true
			w.WriteHeader(http.StatusCreated)
		case http.MethodPut:
			data, _ := io.ReadAll(r.Body)
			c.files[name] = data
			w.WriteHeader(http.StatusCreated)
		default:
			http.Error(w, "unsupported", http.StatusMethodNotAllowed)
		}
	default:
		http.Error(w, "not found", http.StatusNotFound)
	}
}

func call(t *testing.T, handler http.Handler, method, target, auth string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var reader io.Reader
	switch typed := body.(type) {
	case nil:
	case []byte:
		reader = bytes.NewReader(typed)
	default:
		encoded, err := json.Marshal(typed)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(encoded)
	}
	request := httptest.NewRequest(method, target, reader)
	if auth != "" {
		request.Header.Set("Authorization", auth)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

func decode(t *testing.T, recorder *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("reply is not JSON (%d): %s", recorder.Code, recorder.Body.String())
	}
	return body
}

// The whole path against a stand-in OpenCloud: open as the user, preview,
// refuse another user, write back, and forget the extraction afterwards.
func TestOpenPreviewWriteEndToEnd(t *testing.T) {
	requireTool(t, testConfig(t, nil).TarBin)
	archivePath := filepath.Join(t.TempDir(), "kit.tar.gz")
	writeTar(t, archivePath, []tarMember{
		{name: "docs/readme.txt", body: []byte("hello from the archive\n")},
		// No file sits directly in docs/deep, so writing this one needs every
		// ancestor folder created first.
		{name: "docs/deep/deeper/notes.md", body: []byte("# notes\n")},
		{name: "top.bin", body: []byte{1, 2, 3}},
	})
	archive, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	cloud := newFakeCloud(t, archive)
	s := NewServer(testConfig(t, map[string]string{"OPENCLOUD_URL": cloud.server.URL, "BASE_PATH": "/archive"}))
	handler := s.Routes()

	opened := call(t, handler, "POST", "/archive/v1/open", aliceToken, map[string]any{"fileId": "archive-1", "fileName": "kit.tar.gz"})
	reply := decode(t, opened)
	if opened.Code != http.StatusOK || reply["ok"] != true {
		t.Fatalf("open failed: %d %v", opened.Code, reply)
	}
	openID, _ := reply["openId"].(string)
	if reply["tool"] != "tar" || reply["fileCount"] != float64(3) || reply["totalBytes"] != float64(23+8+3) {
		t.Errorf("open reply = %v, want tool tar, 3 files, 34 bytes", reply)
	}
	var names []string
	for _, item := range reply["entries"].([]any) {
		names = append(names, item.(map[string]any)["name"].(string))
	}
	want := []string{"docs/", "docs/deep/", "docs/deep/deeper/", "docs/deep/deeper/notes.md", "docs/readme.txt", "top.bin"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Errorf("entries = %v, want %v", names, want)
	}

	preview := call(t, handler, "GET", "/archive/v1/open/"+openID+"/entry?name=docs/readme.txt&max=5", aliceToken, nil)
	if preview.Code != http.StatusOK || preview.Body.String() != "hello" ||
		preview.Header().Get("X-Entry-Size") != "23" || preview.Header().Get("X-Entry-Truncated") != "1" {
		t.Errorf("preview = %d %q size=%s truncated=%s", preview.Code, preview.Body.String(),
			preview.Header().Get("X-Entry-Size"), preview.Header().Get("X-Entry-Truncated"))
	}
	if escape := call(t, handler, "GET", "/archive/v1/open/"+openID+"/entry?name=../kit.tar.gz", aliceToken, nil); escape.Code != http.StatusBadRequest {
		t.Errorf("a traversing preview name answered %d, want 400", escape.Code)
	}

	// Another valid user cannot touch alice's extraction.
	if got := call(t, handler, "GET", "/archive/v1/open/"+openID+"/entry?name=docs/readme.txt", bobToken, nil); got.Code != http.StatusForbidden {
		t.Errorf("bob's preview answered %d, want 403", got.Code)
	}
	writeBody := map[string]any{
		"openId": openID, "targetFolderId": "folder-1", "targetFolderName": "kit",
		"names": []string{"docs/readme.txt", "docs/deep/deeper/notes.md"},
	}
	if got := call(t, handler, "POST", "/archive/v1/write", bobToken, writeBody); got.Code != http.StatusForbidden {
		t.Errorf("bob's write answered %d, want 403", got.Code)
	}
	call(t, handler, "DELETE", "/archive/v1/open/"+openID, bobToken, nil)
	if got := call(t, handler, "GET", "/archive/v1/open/"+openID+"/entry?name=top.bin", aliceToken, nil); got.Code != http.StatusOK {
		t.Errorf("bob's close removed alice's extraction (%d)", got.Code)
	}

	written := call(t, handler, "POST", "/archive/v1/write", aliceToken, writeBody)
	result := decode(t, written)
	if written.Code != http.StatusOK || result["ok"] != true || result["written"] != float64(2) {
		t.Fatalf("write = %d %v", written.Code, result)
	}
	cloud.mu.Lock()
	var stored []string
	for name := range cloud.files {
		stored = append(stored, name)
	}
	readme := string(cloud.files["kit/docs/readme.txt"])
	cloud.mu.Unlock()
	sort.Strings(stored)
	if strings.Join(stored, ",") != "kit/docs/deep/deeper/notes.md,kit/docs/readme.txt" || readme != "hello from the archive\n" {
		t.Errorf("cloud holds %v (readme %q), want exactly the two chosen files", stored, readme)
	}

	// Without keepOpen the extraction is gone after the write.
	if got := call(t, handler, "GET", "/archive/v1/open/"+openID+"/entry?name=top.bin", aliceToken, nil); got.Code != http.StatusBadRequest {
		t.Errorf("extraction still readable after the write (%d)", got.Code)
	}
	if leftovers, _ := filepath.Glob(filepath.Join(s.cfg.WorkDir, "open-*")); len(leftovers) != 0 {
		t.Errorf("work directory not cleaned: %v", leftovers)
	}
	if got := call(t, handler, "GET", "/health", "", nil); got.Code != http.StatusOK {
		t.Errorf("root /health answered %d behind BASE_PATH", got.Code)
	}
}

func stubUser(s *Server, users map[string]string) {
	s.whoAmI = func(_ context.Context, auth string) (string, error) {
		if user, ok := users[auth]; ok {
			return user, nil
		}
		return "", failure(http.StatusUnauthorized, "token rejected by OpenCloud", nil)
	}
}

func TestSecondParallelOpenRefused(t *testing.T) {
	s := NewServer(testConfig(t, nil))
	stubUser(s, map[string]string{aliceToken: "alice"})
	s.inFlightUsers["alice"] = s.cfg.MaxInFlightPerUser
	got := call(t, s.Routes(), "POST", "/v1/open", aliceToken, map[string]any{"fileId": "x", "fileName": "a.zip"})
	if got.Code != http.StatusTooManyRequests {
		t.Errorf("second parallel open answered %d, want 429", got.Code)
	}
}

func TestPerUserOpenLimitAndBudget(t *testing.T) {
	s := NewServer(testConfig(t, map[string]string{"MAX_OPEN_PER_USER": "2"}))
	base := t.TempDir()
	for i, owner := range []string{"alice", "alice", "bob"} {
		dir := filepath.Join(base, "open-"+string(rune('0'+i)))
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		id := "id" + string(rune('0'+i))
		s.opens[id] = &openArchive{id: id, userID: owner, dir: dir, diskBytes: 10,
			created: time.Now().Add(time.Duration(i) * time.Second)}
	}
	s.mu.Lock()
	dirs := s.makeRoomForLocked("alice")
	s.mu.Unlock()
	for _, dir := range dirs {
		removeAll(dir)
	}
	var left []string
	for id := range s.opens {
		left = append(left, id)
	}
	sort.Strings(left)
	if strings.Join(left, ",") != "id1,id2" {
		t.Errorf("opens left = %v, want alice's oldest closed", left)
	}
	if _, err := os.Stat(filepath.Join(base, "open-0")); !os.IsNotExist(err) {
		t.Error("the closed extraction's directory was not removed")
	}
	if got := s.diskCommitted(); got != 20 {
		t.Errorf("disk committed = %d, want 20 (two open trees)", got)
	}
}

func TestOfficeRenderGates(t *testing.T) {
	s := NewServer(testConfig(t, map[string]string{
		"COLLABORA_URL": "http://converter.invalid", "CONVERT_MAX_BYTES": "1024",
	}))
	stubUser(s, map[string]string{aliceToken: "alice"})
	dir := t.TempDir()
	tree := filepath.Join(dir, "tree")
	if err := os.Mkdir(tree, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, size := range map[string]int{"big.docx": 4096, "small.docx": 100, "notes.txt": 10} {
		if err := os.WriteFile(filepath.Join(tree, name), make([]byte, size), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s.opens["o1"] = &openArchive{id: "o1", userID: "alice", dir: dir, created: time.Now()}
	converted := 0
	s.convert = func(_ context.Context, data []byte, _, _ string) ([]byte, error) {
		converted++
		if int64(len(data)) > s.cfg.ConvertMaxBytes {
			t.Error("an oversized document reached the converter")
		}
		return []byte("%PDF-1.7 rendered"), nil
	}
	handler := s.Routes()

	if got := call(t, handler, "GET", "/v1/open/o1/office?name=big.docx", aliceToken, nil); got.Code != http.StatusBadRequest {
		t.Errorf("oversized document answered %d, want 400 before reading it", got.Code)
	}
	if got := call(t, handler, "GET", "/v1/open/o1/office?name=small.docx", aliceToken, nil); got.Code != http.StatusOK ||
		got.Header().Get("Content-Type") != "application/pdf" {
		t.Errorf("permitted twin: small document answered %d %q, want a PDF", got.Code, got.Header().Get("Content-Type"))
	}
	if got := call(t, handler, "GET", "/v1/open/o1/office?name=small.docx&format=html", aliceToken, nil); got.Code != http.StatusBadRequest {
		t.Errorf("html rendering answered %d, want 400", got.Code)
	}
	if got := call(t, handler, "GET", "/v1/open/o1/office?name=notes.txt", aliceToken, nil); got.Code != http.StatusBadRequest {
		t.Errorf("a non-office file answered %d, want 400", got.Code)
	}
	if got := call(t, handler, "POST", "/v1/convert?name=posted.docx", aliceToken, make([]byte, 2048)); got.Code != http.StatusBadRequest {
		t.Errorf("oversized posted document answered %d, want 400", got.Code)
	}
	if got := call(t, handler, "POST", "/v1/convert?name=folder/posted.docx", aliceToken, make([]byte, 512)); got.Code != http.StatusOK {
		t.Errorf("permitted twin: small posted document answered %d", got.Code)
	}
	if converted != 2 {
		t.Errorf("converter called %d times, want 2 (the two permitted twins)", converted)
	}
}

func TestHealthDetailsOnlyForSignedIn(t *testing.T) {
	s := NewServer(testConfig(t, nil))
	stubUser(s, map[string]string{aliceToken: "alice"})
	handler := s.Routes()
	for _, auth := range []string{"", "Bearer not-a-known-token-1"} {
		body := decode(t, call(t, handler, "GET", "/health", auth, nil))
		var keys []string
		for key := range body {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		if strings.Join(keys, ",") != "ok,product,version" {
			t.Errorf("health for %q shows %v, want liveness only", auth, keys)
		}
	}
	body := decode(t, call(t, handler, "GET", "/health", aliceToken, nil))
	if body["tools"] == nil || body["limits"] == nil || body["version"] != Version {
		t.Errorf("signed-in health lacks the details: %v", body)
	}
}

// Every answer, errors and unknown paths included, carries the headers that
// keep it from becoming a page.
func TestSecurityHeadersOnEveryReply(t *testing.T) {
	s := NewServer(testConfig(t, nil))
	handler := s.Routes()
	for _, target := range []string{"/health", "/nowhere", "/v1/open/x/entry"} {
		got := call(t, handler, "GET", target, "", nil)
		header := got.Header()
		if header.Get("X-Content-Type-Options") != "nosniff" ||
			!strings.Contains(header.Get("Content-Security-Policy"), "sandbox") ||
			header.Get("Cache-Control") != "no-store" ||
			header.Get("Cross-Origin-Resource-Policy") != "same-origin" {
			t.Errorf("%s (%d) is missing security headers: %v", target, got.Code, header)
		}
	}
	if got := call(t, handler, "GET", "/v1/open/x/entry?name=a", "", nil); got.Code != http.StatusUnauthorized {
		t.Errorf("a call without a token answered %d, want 401", got.Code)
	}
}
