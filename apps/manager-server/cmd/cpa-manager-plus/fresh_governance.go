package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"os"
	"strings"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/freshkeys"
)

const (
	governancePolicySnapshotPath        = freshkeys.PolicySnapshotPath
	governanceUnsupportedExternalCode   = "governance_unsupported_in_external_mode"
	governanceUnsupportedExternalDetail = "Client key lifecycle governance is only supported in embedded managed mode."
	governanceInternalForbiddenCode     = "internal_endpoint_forbidden"
	governanceInternalForbiddenDetail   = "Internal governance endpoint only accepts loopback requests."
	governanceEnforcementDisabledCode   = "governance_enforcement_disabled"
	governanceEnforcementDisabledDetail = "Client key governance enforcement is disabled because CPAMP_POLICY_SNAPSHOT_ENABLED is false."
	governanceSnapshotTooLargeCode      = "policy_snapshot_too_large"
	governanceSnapshotTooLargeDetail    = "Governance policy snapshot exceeds the 4 MiB wire budget; current keys are never silently truncated. Reduce active key count and verify recovery on Ingress /internal/governance/status."
)

type governanceErrorResponse struct {
	Code   string `json:"code"`
	Detail string `json:"detail,omitempty"`
}

// governanceKeyResponse wraps a persisted client key record with its
// persistence-time Ingress PEP enforcement synchronization status.
//
// This response strictly represents the persisted Manager mutation result
// (enforcementStatus: "pending") and never claims an Ingress appliedRevision;
// actual applied enforcement state is served by the Ingress control plane at
// /internal/governance/status. EnforcementStatus is also independent of CPA's
// runtimeState on freshkeys.Key.
type governanceKeyResponse struct {
	freshkeys.Key
	// EnforcementStatus reports the persistence-time Ingress PEP policy
	// synchronization state ("pending" after mutation; applied revision is
	// reported by Ingress /internal/governance/status) and is independent of
	// CPA runtimeState.
	EnforcementStatus string `json:"enforcementStatus"`
}

func isPolicySnapshotEnforcementDisabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("CPAMP_POLICY_SNAPSHOT_ENABLED"))) {
	case "false", "0", "off", "no":
		return true
	default:
		return false
	}
}

// governancePolicySnapshot serves GET /internal/governance/policy-snapshot for
// Manager-internal Ingress synchronization. Public Ingress denies /internal/*.
func isLoopbackRemoteAddr(remoteAddr string) bool {
	raw := strings.TrimSpace(remoteAddr)
	if raw == "" {
		return false
	}
	if ap, err := netip.ParseAddrPort(raw); err == nil {
		return ap.Addr().Unmap().IsLoopback()
	}
	if addr, err := netip.ParseAddr(strings.Trim(raw, "[]")); err == nil {
		return addr.Unmap().IsLoopback()
	}
	return false
}

func requireInternalLoopback(w http.ResponseWriter, r *http.Request) bool {
	if r != nil && isLoopbackRemoteAddr(r.RemoteAddr) {
		return true
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusForbidden)
	writeFreshJSON(w, governanceErrorResponse{
		Code:   governanceInternalForbiddenCode,
		Detail: governanceInternalForbiddenDetail,
	})
	return false
}

func (a *freshApplication) governancePolicySnapshot(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !requireInternalLoopback(w, r) {
		return
	}
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	op, err := a.current(r.Context())
	if err != nil || op.Validate() != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if a.keys == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	snapshot, err := a.keys.BuildPolicySnapshot(r.Context(), op.Identity.InstallationID, string(op.Identity.Generation))
	if err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	writePolicySnapshotJSON(w, snapshot)
}

// writePolicySnapshotJSON enforces the shared 4 MiB snapshot capacity contract.
// Current keys are never silently truncated: if the serialized payload exceeds
// PolicySnapshotMaxBytes, Manager fails closed with HTTP 503
// policy_snapshot_too_large so Ingress records the refresh failure and blocks
// governed traffic once its valid snapshot expires or is absent.
func writePolicySnapshotJSON(w http.ResponseWriter, snapshot freshkeys.PolicySnapshot) {
	writePolicySnapshotJSONWithLimit(w, snapshot, freshkeys.PolicySnapshotMaxBytes)
}

func writePolicySnapshotJSONWithLimit(w http.ResponseWriter, snapshot freshkeys.PolicySnapshot, maxBytes int) {
	payload, err := json.Marshal(snapshot)
	if err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if maxBytes > 0 && len(payload) > maxBytes {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		writeFreshJSON(w, governanceErrorResponse{
			Code:   governanceSnapshotTooLargeCode,
			Detail: governanceSnapshotTooLargeDetail,
		})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(payload)
}

func serveClientKeyGovernance(
	w http.ResponseWriter,
	r *http.Request,
	keysSvc *freshkeys.Service,
	isExternal bool,
	id string,
	action string,
) {
	if isExternal {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotImplemented)
		writeFreshJSON(w, governanceErrorResponse{
			Code:   governanceUnsupportedExternalCode,
			Detail: governanceUnsupportedExternalDetail,
		})
		return
	}
	if isPolicySnapshotEnforcementDisabled() {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotImplemented)
		writeFreshJSON(w, governanceErrorResponse{
			Code:   governanceEnforcementDisabledCode,
			Detail: governanceEnforcementDisabledDetail,
		})
		return
	}
	if keysSvc == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}

	var (
		key freshkeys.Key
		err error
	)
	switch action {
	case "pause":
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		key, err = keysSvc.Pause(r.Context(), id)
	case "resume":
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		key, err = keysSvc.Resume(r.Context(), id)
	case "expiry":
		if r.Method != http.MethodPut {
			w.Header().Set("Allow", http.MethodPut)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type"))), "application/json") {
			w.WriteHeader(http.StatusUnsupportedMediaType)
			return
		}
		var req struct {
			ExpiresAtMS *int64 `json:"expiresAtMs"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048))
		dec.DisallowUnknownFields()
		var trailing any
		if dec.Decode(&req) != nil || req.ExpiresAtMS == nil || dec.Decode(&trailing) != io.EOF {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		key, err = keysSvc.SetExpiry(r.Context(), id, *req.ExpiresAtMS)
	default:
		w.WriteHeader(http.StatusNotFound)
		return
	}

	switch {
	case errors.Is(err, freshkeys.ErrRequest):
		w.WriteHeader(http.StatusBadRequest)
	case errors.Is(err, freshkeys.ErrNotFound):
		w.WriteHeader(http.StatusNotFound)
	case errors.Is(err, freshkeys.ErrRetired):
		w.WriteHeader(http.StatusConflict)
	case err != nil:
		w.WriteHeader(http.StatusServiceUnavailable)
	default:
		writeFreshJSON(w, governanceKeyResponse{
			Key:               key,
			EnforcementStatus: "pending",
		})
	}
}
