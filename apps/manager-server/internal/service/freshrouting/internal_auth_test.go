package freshrouting

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestManagerInternalTokenFromEnv(t *testing.T) {
	t.Setenv(ManagerInternalTokenEnv, "")
	if got := ManagerInternalTokenFromEnv(); got != "" {
		t.Fatalf("empty env = %q, want empty", got)
	}
	t.Setenv(ManagerInternalTokenEnv, "  \t tok-123 \n ")
	if got := ManagerInternalTokenFromEnv(); got != "tok-123" {
		t.Fatalf("trimmed env = %q, want %q", got, "tok-123")
	}
}

func TestIsLoopbackRemoteAddr(t *testing.T) {
	cases := []struct {
		addr string
		want bool
	}{
		{"127.0.0.1:12345", true},
		{"127.0.0.2:80", true},
		{"127.255.255.254:443", true},
		{"127.0.0.1", true},
		{"[::1]:12345", true},
		{"::1", true},
		{"[::1]", true},
		{"[::ffff:127.0.0.1]:8080", true},
		{"::ffff:127.0.0.1", true},
		{"  127.0.0.1:9000  ", true},
		{"192.0.2.1:1234", false},
		{"10.0.0.5:4321", false},
		{"172.16.0.10:8317", false},
		{"[2001:db8::1]:443", false},
		{"2001:db8::1", false},
		{"[::ffff:192.0.2.1]:8080", false},
		{"0.0.0.0:80", false},
		{"::", false},
		{"", false},
		{"   ", false},
		{"localhost:8080", false},
		{"[::1", false},
		{"::1]", false},
		{"[[::1]]", false},
		{"not-an-ip", false},
	}
	for _, tc := range cases {
		if got := IsLoopbackRemoteAddr(tc.addr); got != tc.want {
			t.Errorf("IsLoopbackRemoteAddr(%q) = %v, want %v", tc.addr, got, tc.want)
		}
	}
}

func TestAuthorizedBearerToken(t *testing.T) {
	const secret = "expected-secret-token-0123456789abcdef"
	makeReq := func(headers ...string) *http.Request {
		req := httptest.NewRequest(http.MethodGet, AuthorityPath, nil)
		for _, h := range headers {
			req.Header.Add("Authorization", h)
		}
		return req
	}

	cases := []struct {
		name     string
		req      *http.Request
		expected string
		want     bool
	}{
		{"exact_match", makeReq("Bearer " + secret), secret, true},
		{"missing_header", makeReq(), secret, false},
		{"empty_header", makeReq(""), secret, false},
		{"wrong_token", makeReq("Bearer wrong"), secret, false},
		{"prefix_truncated", makeReq("Bearer " + secret[:len(secret)-1]), secret, false},
		{"extra_suffix", makeReq("Bearer " + secret + "x"), secret, false},
		{"lowercase_scheme", makeReq("bearer " + secret), secret, false},
		{"uppercase_scheme", makeReq("BEARER " + secret), secret, false},
		{"basic_scheme", makeReq("Basic " + secret), secret, false},
		{"raw_token_no_scheme", makeReq(secret), secret, false},
		{"tab_after_scheme", makeReq("Bearer\t" + secret), secret, false},
		{"leading_space_in_token", makeReq("Bearer  " + secret), secret, false},
		{"trailing_space_in_token", makeReq("Bearer " + secret + " "), secret, false},
		{"trailing_tab_in_token", makeReq("Bearer " + secret + "\t"), secret, false},
		{"empty_presented_token", makeReq("Bearer "), secret, false},
		{"whitespace_presented_token", makeReq("Bearer    "), secret, false},
		{"empty_expected", makeReq("Bearer "), "", false},
		{"whitespace_expected", makeReq("Bearer    "), "   ", false},
		{"expected_with_leading_space", makeReq("Bearer " + secret), " " + secret, false},
		{"expected_with_trailing_space", makeReq("Bearer " + secret), secret + " ", false},
		{"duplicate_auth_headers_valid_first", makeReq("Bearer "+secret, "Bearer other"), secret, false},
		{"duplicate_auth_headers_both_valid", makeReq("Bearer "+secret, "Bearer "+secret), secret, false},
		{"nil_request", nil, secret, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := AuthorizedBearerToken(tc.req, tc.expected); got != tc.want {
				t.Fatalf("AuthorizedBearerToken = %v, want %v", got, tc.want)
			}
		})
	}
}

func assertInternalAuthErrorResponse(t *testing.T, rec *httptest.ResponseRecorder, wantStatus int, wantCode, wantDetail string) {
	t.Helper()
	if rec.Code != wantStatus {
		t.Fatalf("status = %d (%s), want %d", rec.Code, rec.Body.String(), wantStatus)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json; charset=utf-8" {
		t.Fatalf("Content-Type = %q, want application/json; charset=utf-8", got)
	}
	var payload internalAuthErrorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode error JSON: %v (%s)", err, rec.Body.String())
	}
	if payload.Code != wantCode || payload.Detail != wantDetail {
		t.Fatalf("payload = %+v, want code=%q detail=%q", payload, wantCode, wantDetail)
	}
}

func TestRequirePolicySnapshotAuth(t *testing.T) {
	const tok = "snapshot-secret-token"
	cases := []struct {
		name       string
		remoteAddr string
		auth       string
		token      string
		wantOK     bool
		wantStatus int
		wantCode   string
		wantDetail string
	}{
		{"empty_token_loopback_v4", "127.0.0.1:1234", "", "", true, 0, "", ""},
		{"empty_token_loopback_v6", "[::1]:1234", "", "", true, 0, "", ""},
		{"empty_token_loopback_mapped", "[::ffff:127.0.0.1]:1234", "", "", true, 0, "", ""},
		{"whitespace_token_loopback", "127.0.0.1:1234", "", "   ", true, 0, "", ""},
		{"empty_token_remote", "192.0.2.1:1234", "", "", false, http.StatusForbidden, InternalEndpointForbiddenCode, policySnapshotForbiddenDetail},
		{"empty_token_blank_remote", "", "", "", false, http.StatusForbidden, InternalEndpointForbiddenCode, policySnapshotForbiddenDetail},
		{"configured_token_remote_no_auth", "192.0.2.1:1234", "", tok, false, http.StatusForbidden, InternalEndpointForbiddenCode, policySnapshotForbiddenDetail},
		{"configured_token_remote_valid_bearer_still_403", "192.0.2.1:1234", "Bearer " + tok, tok, false, http.StatusForbidden, InternalEndpointForbiddenCode, policySnapshotForbiddenDetail},
		{"configured_token_loopback_missing", "127.0.0.1:1234", "", tok, false, http.StatusUnauthorized, InternalEndpointUnauthorizedCode, policySnapshotUnauthorizedDetail},
		{"configured_token_loopback_wrong", "127.0.0.1:1234", "Bearer nope", tok, false, http.StatusUnauthorized, InternalEndpointUnauthorizedCode, policySnapshotUnauthorizedDetail},
		{"configured_token_loopback_bad_scheme", "127.0.0.1:1234", "bearer " + tok, tok, false, http.StatusUnauthorized, InternalEndpointUnauthorizedCode, policySnapshotUnauthorizedDetail},
		{"configured_token_loopback_valid", "127.0.0.1:1234", "Bearer " + tok, tok, true, 0, "", ""},
		{"configured_token_trimmed_loopback_valid", "127.0.0.1:1234", "Bearer " + tok, "  " + tok + "\n", true, 0, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/internal/governance/policy-snapshot", nil)
			req.RemoteAddr = tc.remoteAddr
			if tc.auth != "" {
				req.Header.Set("Authorization", tc.auth)
			}
			ok := RequirePolicySnapshotAuth(rec, req, tc.token)
			if ok != tc.wantOK {
				t.Fatalf("RequirePolicySnapshotAuth = %v, want %v (status=%d body=%s)", ok, tc.wantOK, rec.Code, rec.Body.String())
			}
			if got := rec.Header().Get("Cache-Control"); got != "no-store" {
				t.Fatalf("Cache-Control = %q, want no-store", got)
			}
			if !tc.wantOK {
				assertInternalAuthErrorResponse(t, rec, tc.wantStatus, tc.wantCode, tc.wantDetail)
			}
		})
	}

	t.Run("nil_request_rejected_403", func(t *testing.T) {
		rec := httptest.NewRecorder()
		if RequirePolicySnapshotAuth(rec, nil, tok) {
			t.Fatal("nil request unexpectedly authorized")
		}
		assertInternalAuthErrorResponse(t, rec, http.StatusForbidden, InternalEndpointForbiddenCode, policySnapshotForbiddenDetail)
	})
}

func TestRequireAuthorityAuth(t *testing.T) {
	const tok = "authority-secret-token"
	cases := []struct {
		name       string
		remoteAddr string
		auth       string
		token      string
		wantOK     bool
		wantStatus int
		wantCode   string
		wantDetail string
	}{
		{"empty_token_loopback_v4", "127.0.0.1:1234", "", "", true, 0, "", ""},
		{"empty_token_loopback_v6", "[::1]:1234", "", "", true, 0, "", ""},
		{"whitespace_token_loopback", "127.0.0.1:1234", "", "\t ", true, 0, "", ""},
		{"empty_token_remote", "192.0.2.1:1234", "", "", false, http.StatusForbidden, InternalEndpointForbiddenCode, authorityForbiddenDetail},
		{"empty_token_blank_remote", "", "", "", false, http.StatusForbidden, InternalEndpointForbiddenCode, authorityForbiddenDetail},
		{"configured_token_loopback_missing", "127.0.0.1:1234", "", tok, false, http.StatusUnauthorized, InternalEndpointUnauthorizedCode, authorityUnauthorizedDetail},
		{"configured_token_loopback_wrong", "127.0.0.1:1234", "Bearer nope", tok, false, http.StatusUnauthorized, InternalEndpointUnauthorizedCode, authorityUnauthorizedDetail},
		{"configured_token_loopback_bad_scheme", "127.0.0.1:1234", "Basic " + tok, tok, false, http.StatusUnauthorized, InternalEndpointUnauthorizedCode, authorityUnauthorizedDetail},
		{"configured_token_loopback_valid", "127.0.0.1:1234", "Bearer " + tok, tok, true, 0, "", ""},
		{"configured_token_remote_missing", "192.0.2.1:1234", "", tok, false, http.StatusUnauthorized, InternalEndpointUnauthorizedCode, authorityUnauthorizedDetail},
		{"configured_token_remote_wrong", "192.0.2.1:1234", "Bearer wrong", tok, false, http.StatusUnauthorized, InternalEndpointUnauthorizedCode, authorityUnauthorizedDetail},
		{"configured_token_remote_valid_allowed", "192.0.2.1:1234", "Bearer " + tok, tok, true, 0, "", ""},
		{"configured_token_trimmed_remote_valid", "10.0.0.9:5555", "Bearer " + tok, " " + tok + " ", true, 0, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, AuthorityPath, nil)
			req.RemoteAddr = tc.remoteAddr
			if tc.auth != "" {
				req.Header.Set("Authorization", tc.auth)
			}
			ok := RequireAuthorityAuth(rec, req, tc.token)
			if ok != tc.wantOK {
				t.Fatalf("RequireAuthorityAuth = %v, want %v (status=%d body=%s)", ok, tc.wantOK, rec.Code, rec.Body.String())
			}
			if got := rec.Header().Get("Cache-Control"); got != "no-store" {
				t.Fatalf("Cache-Control = %q, want no-store", got)
			}
			if !tc.wantOK {
				assertInternalAuthErrorResponse(t, rec, tc.wantStatus, tc.wantCode, tc.wantDetail)
			}
		})
	}

	t.Run("nil_request_rejected", func(t *testing.T) {
		recNoTok := httptest.NewRecorder()
		if RequireAuthorityAuth(recNoTok, nil, "") {
			t.Fatal("nil request without token unexpectedly authorized")
		}
		assertInternalAuthErrorResponse(t, recNoTok, http.StatusForbidden, InternalEndpointForbiddenCode, authorityForbiddenDetail)

		recWithTok := httptest.NewRecorder()
		if RequireAuthorityAuth(recWithTok, nil, tok) {
			t.Fatal("nil request with token unexpectedly authorized")
		}
		assertInternalAuthErrorResponse(t, recWithTok, http.StatusUnauthorized, InternalEndpointUnauthorizedCode, authorityUnauthorizedDetail)
	})
}
