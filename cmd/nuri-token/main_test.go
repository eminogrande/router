package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRunAddListRevoke(t *testing.T) {
	var calls []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer synthetic-admin" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		calls = append(calls, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case http.MethodPost:
			body, _ := io.ReadAll(r.Body)
			var input map[string]string
			_ = json.Unmarshal(body, &input)
			if input["name"] != "friend" {
				t.Errorf("unexpected name: %q", input["name"])
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"id":"key_0123456789ab","name":"friend","api_key":"nuri_sk_synthetic","key_prefix":"nuri_sk_synthet","created_at":"2026-01-01T00:00:00Z"}`)
		case http.MethodGet:
			_, _ = io.WriteString(w, `{"keys":[]}`)
		case http.MethodDelete:
			_, _ = io.WriteString(w, `{"id":"key_0123456789ab","active":false}`)
		}
	}))
	defer server.Close()
	getenv := func(key string) string {
		if key == "ROUTER_URL" {
			return server.URL + "/"
		}
		if key == "ROUTER_INTERNAL_BEARER" {
			return "synthetic-admin"
		}
		return ""
	}
	for _, args := range [][]string{{"add", "friend"}, {"list"}, {"revoke", "key_0123456789ab"}} {
		var stdout, stderr bytes.Buffer
		if code := run(context.Background(), args, getenv, &stdout, &stderr); code != 0 {
			t.Fatalf("run(%v) = %d: %s", args, code, stderr.String())
		}
		if !json.Valid(bytes.TrimSpace(stdout.Bytes())) {
			t.Fatalf("run(%v) returned invalid JSON: %s", args, stdout.String())
		}
	}
	want := []string{"POST /v1/internal/nuri-keys", "GET /v1/internal/nuri-keys", "DELETE /v1/internal/nuri-keys/key_0123456789ab"}
	if len(calls) != len(want) {
		t.Fatalf("calls = %v", calls)
	}
	for i := range want {
		if calls[i] != want[i] {
			t.Errorf("call %d = %q, want %q", i, calls[i], want[i])
		}
	}
}

func TestRunRejectsUsageAndMissingEnvironment(t *testing.T) {
	for _, args := range [][]string{nil, {"add"}, {"unknown"}} {
		var stdout, stderr bytes.Buffer
		if code := run(context.Background(), args, func(string) string { return "" }, &stdout, &stderr); code != 2 {
			t.Errorf("run(%v) = %d, want 2", args, code)
		}
	}
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), []string{"list"}, func(string) string { return "" }, &stdout, &stderr); code != 2 {
		t.Errorf("missing environment = %d, want 2", code)
	}
}
