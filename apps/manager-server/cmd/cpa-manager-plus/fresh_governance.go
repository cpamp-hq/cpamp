package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"os"
	"strings"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/freshkeys"
	governancesvc "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/governance"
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

const governancePolicyBodyLimitBytes = 64 << 10

type governancePolicyMutationResponse struct {
	Policy            governancesvc.PolicyView `json:"policy"`
	EnforcementStatus string                   `json:"enforcementStatus"`
}

type governancePolicyListResponse struct {
	Policies []governancesvc.PolicyView `json:"policies"`
}

type governancePolicyDeleteResponse struct {
	Deleted           bool   `json:"deleted"`
	PolicyID          string `json:"policyId"`
	EnforcementStatus string `json:"enforcementStatus"`
}

type governanceBindingMutationResponse struct {
	Binding           governancesvc.KeyBindingView `json:"binding"`
	EnforcementStatus string                       `json:"enforcementStatus"`
}

type governanceBindingDeleteResponse struct {
	Unbound           bool   `json:"unbound"`
	APIKeyID          string `json:"apiKeyId"`
	EnforcementStatus string `json:"enforcementStatus"`
}

func isGovernancePolicyResource(resource string) (string, bool) {
	trimmed := strings.TrimPrefix(resource, "cpamp/")
	if trimmed == "governance/policies" {
		return "", true
	}
	if strings.HasPrefix(trimmed, "governance/policies/") {
		return strings.TrimPrefix(trimmed, "governance/policies"), true
	}
	return "", false
}

func isCPAMPKeyGovernanceResource(resource string) (string, bool) {
	if !strings.HasPrefix(resource, "cpamp/api-keys/") {
		return "", false
	}
	canonical := strings.TrimPrefix(resource, "cpamp/")
	if strings.Count(canonical, "/") != 2 {
		return "", false
	}
	if strings.HasSuffix(canonical, "/policy") || strings.HasSuffix(canonical, "/effective-policy") {
		return canonical, true
	}
	return "", false
}

func isClientKeyGovernanceSubresource(resource string) bool {
	if !strings.HasPrefix(resource, "api-keys/") || strings.Count(resource, "/") != 2 {
		return false
	}
	return strings.HasSuffix(resource, "/policy") ||
		strings.HasSuffix(resource, "/effective-policy") ||
		strings.HasSuffix(resource, "/pause") ||
		strings.HasSuffix(resource, "/resume") ||
		strings.HasSuffix(resource, "/expiry")
}

func writeGovernanceUnsupportedExternal(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNotImplemented)
	writeFreshJSON(w, governanceErrorResponse{
		Code:   governanceUnsupportedExternalCode,
		Detail: governanceUnsupportedExternalDetail,
	})
}

func writeGovernanceEnforcementDisabled(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNotImplemented)
	writeFreshJSON(w, governanceErrorResponse{
		Code:   governanceEnforcementDisabledCode,
		Detail: governanceEnforcementDisabledDetail,
	})
}

func decodeStrictGovernanceJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type"))), "application/json") {
		w.WriteHeader(http.StatusUnsupportedMediaType)
		return false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, governancePolicyBodyLimitBytes))
	dec.DisallowUnknownFields()
	var trailing any
	if err := dec.Decode(dst); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		writeFreshJSON(w, governanceErrorResponse{
			Code:   "governance_invalid_request",
			Detail: "Request body must be valid JSON matching the governance schema.",
		})
		return false
	}
	if err := dec.Decode(&trailing); err != io.EOF {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		writeFreshJSON(w, governanceErrorResponse{
			Code:   "governance_invalid_request",
			Detail: "Request body must contain a single JSON object.",
		})
		return false
	}
	return true
}

func writeGovernanceServiceError(w http.ResponseWriter, err error) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	switch {
	case errors.Is(err, governancesvc.ErrInvalidInput):
		w.WriteHeader(http.StatusBadRequest)
		writeFreshJSON(w, governanceErrorResponse{Code: "governance_invalid_request", Detail: err.Error()})
	case errors.Is(err, governancesvc.ErrNotFound):
		w.WriteHeader(http.StatusNotFound)
		writeFreshJSON(w, governanceErrorResponse{Code: "governance_not_found", Detail: err.Error()})
	case errors.Is(err, governancesvc.ErrRevisionConflict):
		w.WriteHeader(http.StatusConflict)
		writeFreshJSON(w, governanceErrorResponse{Code: "governance_revision_conflict", Detail: err.Error()})
	case errors.Is(err, governancesvc.ErrPolicyInUse):
		w.WriteHeader(http.StatusConflict)
		writeFreshJSON(w, governanceErrorResponse{Code: "governance_policy_in_use", Detail: err.Error()})
	case errors.Is(err, governancesvc.ErrRuleIDRetired):
		w.WriteHeader(http.StatusConflict)
		writeFreshJSON(w, governanceErrorResponse{Code: "governance_rule_id_retired", Detail: err.Error()})
	case errors.Is(err, governancesvc.ErrSupersededKey):
		w.WriteHeader(http.StatusConflict)
		writeFreshJSON(w, governanceErrorResponse{Code: "governance_key_retired", Detail: err.Error()})
	default:
		w.WriteHeader(http.StatusServiceUnavailable)
		writeFreshJSON(w, governanceErrorResponse{Code: "governance_unavailable"})
	}
}

func serveGovernancePolicies(
	w http.ResponseWriter,
	r *http.Request,
	svc *governancesvc.Service,
	isExternal bool,
	subpath string,
) {
	w.Header().Set("Cache-Control", "no-store")
	if isExternal {
		writeGovernanceUnsupportedExternal(w)
		return
	}
	if svc == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}

	switch {
	case subpath == "":
		switch r.Method {
		case http.MethodGet:
			policies, err := svc.ListPolicies(r.Context())
			if err != nil {
				writeGovernanceServiceError(w, err)
				return
			}
			writeFreshJSON(w, governancePolicyListResponse{Policies: policies})
		case http.MethodPost:
			if isPolicySnapshotEnforcementDisabled() {
				writeGovernanceEnforcementDisabled(w)
				return
			}
			var req governancesvc.CreatePolicyRequest
			if !decodeStrictGovernanceJSON(w, r, &req) {
				return
			}
			created, err := svc.CreatePolicy(r.Context(), req)
			if err != nil {
				writeGovernanceServiceError(w, err)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			writeFreshJSON(w, governancePolicyMutationResponse{
				Policy:            created,
				EnforcementStatus: governancesvc.EnforcementStatusPending,
			})
		default:
			w.Header().Set("Allow", "GET, POST")
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	case strings.HasPrefix(subpath, "/") && strings.Count(subpath, "/") == 1:
		policyID := strings.TrimPrefix(subpath, "/")
		if policyID == "" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch r.Method {
		case http.MethodGet:
			policy, err := svc.GetPolicy(r.Context(), policyID)
			if err != nil {
				writeGovernanceServiceError(w, err)
				return
			}
			writeFreshJSON(w, policy)
		case http.MethodPut:
			if isPolicySnapshotEnforcementDisabled() {
				writeGovernanceEnforcementDisabled(w)
				return
			}
			var req governancesvc.UpdatePolicyRequest
			if !decodeStrictGovernanceJSON(w, r, &req) {
				return
			}
			updated, err := svc.UpdatePolicy(r.Context(), policyID, req)
			if err != nil {
				writeGovernanceServiceError(w, err)
				return
			}
			writeFreshJSON(w, governancePolicyMutationResponse{
				Policy:            updated,
				EnforcementStatus: governancesvc.EnforcementStatusPending,
			})
		case http.MethodDelete:
			if isPolicySnapshotEnforcementDisabled() {
				writeGovernanceEnforcementDisabled(w)
				return
			}
			if err := svc.DeletePolicy(r.Context(), policyID); err != nil {
				writeGovernanceServiceError(w, err)
				return
			}
			writeFreshJSON(w, governancePolicyDeleteResponse{
				Deleted:           true,
				PolicyID:          policyID,
				EnforcementStatus: governancesvc.EnforcementStatusPending,
			})
		default:
			w.Header().Set("Allow", "GET, PUT, DELETE")
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	case strings.HasPrefix(subpath, "/") && strings.HasSuffix(subpath, "/state") && strings.Count(subpath, "/") == 2:
		policyID := strings.TrimSuffix(strings.TrimPrefix(subpath, "/"), "/state")
		if policyID == "" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if isPolicySnapshotEnforcementDisabled() {
			writeGovernanceEnforcementDisabled(w)
			return
		}
		var req governancesvc.SetPolicyStateRequest
		if !decodeStrictGovernanceJSON(w, r, &req) {
			return
		}
		updated, err := svc.SetPolicyState(r.Context(), policyID, req)
		if err != nil {
			writeGovernanceServiceError(w, err)
			return
		}
		writeFreshJSON(w, governancePolicyMutationResponse{
			Policy:            updated,
			EnforcementStatus: governancesvc.EnforcementStatusPending,
		})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func serveClientKeyPolicyBinding(
	w http.ResponseWriter,
	r *http.Request,
	svc *governancesvc.Service,
	isExternal bool,
	rawKeyID string,
) {
	w.Header().Set("Cache-Control", "no-store")
	if isExternal {
		writeGovernanceUnsupportedExternal(w)
		return
	}
	if r.Method != http.MethodPut && r.Method != http.MethodDelete {
		w.Header().Set("Allow", "PUT, DELETE")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if isPolicySnapshotEnforcementDisabled() {
		writeGovernanceEnforcementDisabled(w)
		return
	}
	if svc == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	switch r.Method {
	case http.MethodPut:
		var req governancesvc.BindKeyPolicyRequest
		if !decodeStrictGovernanceJSON(w, r, &req) {
			return
		}
		binding, err := svc.BindKeyPolicy(r.Context(), rawKeyID, req)
		if err != nil {
			writeGovernanceServiceError(w, err)
			return
		}
		writeFreshJSON(w, governanceBindingMutationResponse{
			Binding:           binding,
			EnforcementStatus: governancesvc.EnforcementStatusPending,
		})
	case http.MethodDelete:
		if err := svc.UnbindKeyPolicy(r.Context(), rawKeyID); err != nil {
			writeGovernanceServiceError(w, err)
			return
		}
		writeFreshJSON(w, governanceBindingDeleteResponse{
			Unbound:           true,
			APIKeyID:          rawKeyID,
			EnforcementStatus: governancesvc.EnforcementStatusPending,
		})
	}
}

func serveClientKeyEffectivePolicy(
	w http.ResponseWriter,
	r *http.Request,
	svc *governancesvc.Service,
	isExternal bool,
	rawKeyID string,
) {
	w.Header().Set("Cache-Control", "no-store")
	if isExternal {
		writeGovernanceUnsupportedExternal(w)
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if svc == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	keyID, err := identity.ParseAPIKeyID(rawKeyID)
	if err != nil {
		writeGovernanceServiceError(w, governancesvc.ErrInvalidInput)
		return
	}
	var opts []governancesvc.EffectivePolicyOption
	if isPolicySnapshotEnforcementDisabled() {
		opts = append(opts, governancesvc.WithEnforcementStatus(governancesvc.EnforcementStatusDisabled))
	}
	view, err := svc.GetKeyEffectivePolicy(r.Context(), keyID, 0, opts...)
	if err != nil {
		writeGovernanceServiceError(w, err)
		return
	}
	writeFreshJSON(w, view)
}
