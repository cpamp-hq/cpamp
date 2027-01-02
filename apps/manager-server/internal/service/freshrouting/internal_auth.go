package freshrouting

import (
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"net/netip"
	"os"
	"strings"
)

// ManagerInternalTokenEnv names the shared credential Ingress presents to
// Manager's private /internal/* endpoints.
const ManagerInternalTokenEnv = "CPAMP_MANAGER_INTERNAL_TOKEN"

const (
	InternalEndpointForbiddenCode    = "internal_endpoint_forbidden"
	InternalEndpointUnauthorizedCode = "internal_endpoint_unauthorized"

	policySnapshotForbiddenDetail    = "Internal governance endpoint only accepts loopback requests."
	policySnapshotUnauthorizedDetail = "Internal governance endpoint requires a valid bearer token."
	authorityForbiddenDetail         = "Internal routing authority endpoint only accepts loopback requests."
	authorityUnauthorizedDetail      = "Internal routing authority endpoint requires a valid bearer token."
)

type internalAuthErrorResponse struct {
	Code   string `json:"code"`
	Detail string `json:"detail,omitempty"`
}

// ManagerInternalTokenFromEnv reads the shared Manager internal token, trimmed.
// An empty value keeps the loopback-only contract for private endpoints.
func ManagerInternalTokenFromEnv() string {
	return strings.TrimSpace(os.Getenv(ManagerInternalTokenEnv))
}

// IsLoopbackRemoteAddr reports whether remoteAddr parses as a loopback IP
// address (with or without a port, including IPv4-mapped IPv6 loopback).
// Empty or unparseable addresses return false.
func IsLoopbackRemoteAddr(remoteAddr string) bool {
	raw := strings.TrimSpace(remoteAddr)
	if raw == "" {
		return false
	}
	if ap, err := netip.ParseAddrPort(raw); err == nil {
		return ap.Addr().Unmap().IsLoopback()
	}
	if strings.HasPrefix(raw, "[") && strings.HasSuffix(raw, "]") {
		raw = raw[1 : len(raw)-1]
	}
	if addr, err := netip.ParseAddr(raw); err == nil {
		return addr.Unmap().IsLoopback()
	}
	return false
}

// AuthorizedBearerToken reports whether r presents exactly one Authorization
// header with the exact "Bearer " prefix whose token equals expected using
// constant-time comparison. Empty or whitespace-padded expected tokens and
// presented tokens with leading or trailing whitespace are rejected.
func AuthorizedBearerToken(r *http.Request, expected string) bool {
	if r == nil || expected == "" || strings.TrimSpace(expected) != expected {
		return false
	}
	values := r.Header.Values("Authorization")
	if len(values) != 1 {
		return false
	}
	const prefix = "Bearer "
	if !strings.HasPrefix(values[0], prefix) {
		return false
	}
	presented := values[0][len(prefix):]
	if presented == "" || strings.TrimSpace(presented) != presented {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(presented), []byte(expected)) == 1
}

// RequirePolicySnapshotAuth enforces the access boundary for
// /internal/governance/policy-snapshot: peers must always be loopback (403
// otherwise), and when token is non-empty after trimming, a valid Bearer token
// is also required (401 otherwise).
func RequirePolicySnapshotAuth(w http.ResponseWriter, r *http.Request, token string) bool {
	w.Header().Set("Cache-Control", "no-store")
	if r == nil || !IsLoopbackRemoteAddr(r.RemoteAddr) {
		writeInternalAuthError(w, http.StatusForbidden, InternalEndpointForbiddenCode, policySnapshotForbiddenDetail)
		return false
	}
	if tok := strings.TrimSpace(token); tok != "" && !AuthorizedBearerToken(r, tok) {
		writeInternalAuthError(w, http.StatusUnauthorized, InternalEndpointUnauthorizedCode, policySnapshotUnauthorizedDetail)
		return false
	}
	return true
}

// RequireAuthorityAuth enforces the access boundary for
// /internal/routing/fresh-authority: when token is non-empty after trimming, a
// valid Bearer token is required on both loopback and non-loopback peers (401
// otherwise); when empty, only loopback peers are accepted (403 otherwise).
func RequireAuthorityAuth(w http.ResponseWriter, r *http.Request, token string) bool {
	w.Header().Set("Cache-Control", "no-store")
	if tok := strings.TrimSpace(token); tok != "" {
		if !AuthorizedBearerToken(r, tok) {
			writeInternalAuthError(w, http.StatusUnauthorized, InternalEndpointUnauthorizedCode, authorityUnauthorizedDetail)
			return false
		}
		return true
	}
	if r == nil || !IsLoopbackRemoteAddr(r.RemoteAddr) {
		writeInternalAuthError(w, http.StatusForbidden, InternalEndpointForbiddenCode, authorityForbiddenDetail)
		return false
	}
	return true
}

// RequireAuthorityAuthWithControlFallback enforces the access boundary for
// /internal/routing/fresh-authority, aligning with Ingress's token resolution:
// CPAMP_MANAGER_INTERNAL_TOKEN takes precedence; when unset and requireToken is
// true (for example linux-user-external or CPAMP_INGRESS_CONTROL_REQUIRE_TOKEN=1),
// CPAMP_INGRESS_CONTROL_TOKEN / CPAMP_INGRESS_CONTROL_TOKEN_FILE is used, and
// an unset token fails closed with 403 even for loopback peers.
func RequireAuthorityAuthWithControlFallback(w http.ResponseWriter, r *http.Request, requireToken bool) bool {
	tok := ManagerInternalTokenFromEnv()
	if tok == "" && requireToken {
		tok = IngressControlTokenFromEnv()
		if tok == "" {
			writeInternalAuthError(w, http.StatusForbidden, InternalEndpointForbiddenCode, authorityForbiddenDetail)
			return false
		}
	}
	return RequireAuthorityAuth(w, r, tok)
}

func writeInternalAuthError(w http.ResponseWriter, status int, code, detail string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(internalAuthErrorResponse{
		Code:   code,
		Detail: detail,
	})
}
