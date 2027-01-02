package cpa

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestFetchCodexUsagePayload(t *testing.T) {
	t.Run("v8 happy path with Chatgpt-Account-Id and string body", func(t *testing.T) {
		var gotPath, gotAuthHeader, gotAccountID, gotAuthIndex string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			gotAuthHeader = r.Header.Get("Authorization")
			var req struct {
				AuthIndex string            `json:"authIndex"`
				Method    string            `json:"method"`
				URL       string            `json:"url"`
				Header    map[string]string `json:"header"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Fatalf("decode request: %v", err)
			}
			gotAuthIndex = req.AuthIndex
			gotAccountID = req.Header["Chatgpt-Account-Id"]
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status_code":200,"body":"{\"plan_type\":\"pro\",\"rate_limit\":{\"allowed\":true,\"limit_reached\":false,\"primary_window\":{\"used_percent\":0,\"limit_window_seconds\":18000,\"reset_after_seconds\":18000,\"reset_at\":1767350000}}}"}`))
		}))
		defer server.Close()

		payload, err := FetchCodexUsagePayload(context.Background(), server.URL, "mgmt-key", "auth-1", "acct-1")
		if err != nil {
			t.Fatalf("FetchCodexUsagePayload() error = %v", err)
		}
		if gotPath != "/v8/management/requests/api-call" {
			t.Fatalf("path = %q, want /v8/management/requests/api-call", gotPath)
		}
		if gotAuthHeader != "Bearer mgmt-key" {
			t.Fatalf("Authorization = %q, want Bearer mgmt-key", gotAuthHeader)
		}
		if gotAuthIndex != "auth-1" || gotAccountID != "acct-1" {
			t.Fatalf("authIndex=%q accountID=%q, want auth-1 / acct-1", gotAuthIndex, gotAccountID)
		}
		if payload["plan_type"] != "pro" {
			t.Fatalf("plan_type = %v, want pro", payload["plan_type"])
		}
	})

	t.Run("falls back to legacy v0 api-call on 404", func(t *testing.T) {
		var paths []string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			paths = append(paths, r.URL.Path)
			if r.URL.Path == "/v8/management/requests/api-call" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status_code":200,"body":{"plan_type":"plus","rate_limit":{"allowed":true,"primary_window":{"used_percent":0,"limit_window_seconds":18000,"reset_after_seconds":18000}}}}`))
		}))
		defer server.Close()

		payload, err := FetchCodexUsagePayload(context.Background(), server.URL, "mgmt-key", "auth-1", "")
		if err != nil {
			t.Fatalf("FetchCodexUsagePayload() error = %v", err)
		}
		if len(paths) != 2 || paths[0] != "/v8/management/requests/api-call" || paths[1] != "/v0/management/api-call" {
			t.Fatalf("paths = %v, want v8 then v0 fallback", paths)
		}
		if payload["plan_type"] != "plus" {
			t.Fatalf("plan_type = %v, want plus", payload["plan_type"])
		}
	})

	t.Run("rejects upstream non-2xx and duplicate JSON keys", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status_code":401,"body":"{\"error\":\"unauthorized\"}"}`))
		}))
		defer server.Close()

		if _, err := FetchCodexUsagePayload(context.Background(), server.URL, "mgmt-key", "auth-1", ""); err == nil {
			t.Fatal("expected error for upstream 401")
		}

		dupServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status_code":200,"body":"{\"plan_type\":\"pro\",\"plan_type\":\"team\"}"}`))
		}))
		defer dupServer.Close()

		if _, err := FetchCodexUsagePayload(context.Background(), dupServer.URL, "mgmt-key", "auth-1", ""); err == nil {
			t.Fatal("expected error for duplicate JSON key")
		}
	})
}
