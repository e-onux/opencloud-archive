// SPDX-License-Identifier: Apache-2.0
// Copyright (c) 2026 SidreLabs.

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
)

// apiError is an answer the client is meant to read: a status and a JSON body
// that always carries "ok": false and "error".
type apiError struct {
	status     int
	body       map[string]any
	retryAfter string
}

func (e *apiError) Error() string { return fmt.Sprint(e.body["error"]) }

func failure(status int, reason string, extra map[string]any) *apiError {
	body := map[string]any{"ok": false, "error": reason}
	for key, value := range extra {
		body[key] = value
	}
	return &apiError{status: status, body: body}
}

func badRequest(reason string, extra map[string]any) *apiError {
	return failure(http.StatusBadRequest, reason, extra)
}

// busy is a 503 the client may retry: the service is short of disk or of
// slots, not refusing the request itself.
func busy(reason string) *apiError {
	err := failure(http.StatusServiceUnavailable, reason, map[string]any{"retry": true})
	err.retryAfter = "30"
	return err
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		slog.Warn("could not write the reply", "error", err)
	}
}

// handlerFunc is an HTTP handler that may fail with an apiError (written as
// JSON) or any other error (logged, answered as a plain 500).
type handlerFunc func(http.ResponseWriter, *http.Request) error

func (h handlerFunc) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	err := h(w, r)
	if err == nil {
		return
	}
	var api *apiError
	if errors.As(err, &api) {
		if api.retryAfter != "" {
			w.Header().Set("Retry-After", api.retryAfter)
		}
		writeJSON(w, api.status, api.body)
		return
	}
	slog.Error("request failed", "method", r.Method, "path", r.URL.Path, "error", err)
	writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "internal error"})
}
