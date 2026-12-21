package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"mime"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/freshkeyapply"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/freshkeys"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/freshrouting"
	governancesvc "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/governance"
)

const (
	governancePolicySnapshotPath                = freshkeys.PolicySnapshotPath
	governanceUnsupportedExternalCode           = "governance_unsupported_in_external_mode"
	governanceUnsupportedExternalDetail         = "Client key lifecycle governance is only supported in embedded managed mode."
	governanceInternalForbiddenCode             = freshrouting.InternalEndpointForbiddenCode
	governanceEnforcementDisabledCode           = "governance_enforcement_disabled"
	governanceEnforcementDisabledDetail         = "Client key governance enforcement is disabled because CPAMP_POLICY_SNAPSHOT_ENABLED is false."
	governanceSnapshotDisabledDetail            = "Policy snapshot enforcement is disabled."
	governanceSnapshotUnsupportedExternalCode   = "governance_unsupported_external"
	governanceSnapshotUnsupportedExternalDetail = "Policy snapshot is unavailable in external CPA mode."
	governanceSnapshotTooLargeCode              = "policy_snapshot_too_large"
	governanceSnapshotTooLargeDetail            = "Governance policy snapshot exceeds the 4 MiB wire budget; current keys are never silently truncated. Reduce capacity by revoking/deleting unused keys, trimming oversized per-policy ACL/traffic rule lists, or removing unused pools/memberships, then verify recovery on Ingress /internal/governance/status."
)

const governanceRefreshWakeupTimeout = 1500 * time.Millisecond

// governanceRefreshNotifier coalesces best-effort asynchronous wakeup
// notifications to Ingress's POST /internal/governance/refresh endpoint.
// At most one wakeup request runs at a time; concurrent mutations set a pending
// flag so one follow-up wakeup runs after the in-flight request completes.
type governanceRefreshNotifier struct {
	mu      sync.Mutex
	running bool
	pending bool
	closed  bool
	wg      sync.WaitGroup
	ctx     context.Context
	cancel  context.CancelFunc
	send    func(context.Context) error
	onClose func()
}

func newGovernanceRefreshNotifier(parentCtx context.Context, send func(context.Context) error) *governanceRefreshNotifier {
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	ctx, cancel := context.WithCancel(parentCtx)
	var onClose func()
	if send == nil {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.Proxy = nil
		client := &http.Client{
			Transport: transport,
			Timeout:   governanceRefreshWakeupTimeout,
		}
		onClose = transport.CloseIdleConnections
		send = func(reqCtx context.Context) error {
			if isPolicySnapshotEnforcementDisabled() {
				return nil
			}
			controlURL := strings.TrimSpace(os.Getenv("CPAMP_INGRESS_CONTROL_URL"))
			if controlURL == "" {
				return nil
			}
			driver, err := freshrouting.NewHTTPDriver(freshrouting.HTTPConfig{
				IngressControlURL: controlURL,
				ControlToken:      freshrouting.IngressControlTokenFromEnv(),
				Client:            client,
			})
			if err != nil {
				return err
			}
			return driver.NotifyGovernanceRefresh(reqCtx)
		}
	}
	return &governanceRefreshNotifier{
		ctx:     ctx,
		cancel:  cancel,
		send:    send,
		onClose: onClose,
	}
}

func (n *governanceRefreshNotifier) Notify() {
	if n == nil {
		return
	}
	n.mu.Lock()
	if n.closed {
		n.mu.Unlock()
		return
	}
	if n.running {
		n.pending = true
		n.mu.Unlock()
		return
	}
	n.running = true
	n.wg.Add(1)
	n.mu.Unlock()
	go n.loop()
}

func (n *governanceRefreshNotifier) loop() {
	defer n.wg.Done()
	for {
		reqCtx, cancel := context.WithTimeout(n.ctx, governanceRefreshWakeupTimeout)
		_ = n.send(reqCtx)
		cancel()

		n.mu.Lock()
		if !n.pending || n.closed {
			n.running = false
			n.pending = false
			n.mu.Unlock()
			return
		}
		n.pending = false
		n.mu.Unlock()
	}
}

func (n *governanceRefreshNotifier) Close() {
	if n == nil {
		return
	}
	n.mu.Lock()
	n.closed = true
	n.pending = false
	n.mu.Unlock()
	n.cancel()
	n.wg.Wait()
	if n.onClose != nil {
		n.onClose()
	}
}

func notifyGovernanceChanged(callbacks []func()) {
	for _, cb := range callbacks {
		if cb != nil {
			cb()
		}
	}
}

type governanceErrorResponse struct {
	Code     string                           `json:"code"`
	Detail   string                           `json:"detail,omitempty"`
	Capacity *governanceSnapshotCapacityError `json:"capacity,omitempty"`
}

// governanceSnapshotCapacityError carries structured capacity diagnostics for
// policy_snapshot_too_large responses so operators can see exactly which
// snapshot dimensions drove the payload over the wire budget and which lever
// restores recovery.
type governanceSnapshotCapacityError struct {
	EncodedBytes int `json:"encodedBytes"`
	MaxBytes     int `json:"maxBytes"`
	KeyCount     int `json:"keyCount"`
	// ActiveKeyCount counts snapshot.Keys entries whose lifecycle is active.
	ActiveKeyCount int `json:"activeKeyCount"`
	// RevokedEntryCount counts every revoked entry in snapshot.Keys, i.e. both
	// revoked current keys and the bounded rotated-out retired secret history
	// tombstones appended newest-first.
	RevokedEntryCount  int    `json:"revokedEntryCount"`
	PoolCount          int    `json:"poolCount"`
	DurableRetainKeys  int    `json:"durableRetainKeys"`
	DurableRetainRules int    `json:"durableRetainRules"`
	RecoveryHint       string `json:"recoveryHint"`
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

func writePolicySnapshotUnavailableError(w http.ResponseWriter, code, detail string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusServiceUnavailable)
	_ = json.NewEncoder(w).Encode(governanceErrorResponse{
		Code:   code,
		Detail: detail,
	})
}

// governancePolicySnapshot serves GET /internal/governance/policy-snapshot for
// Manager-internal Ingress synchronization. Public Ingress denies /internal/*.
func (a *freshApplication) governancePolicySnapshot(w http.ResponseWriter, r *http.Request) {
	if !freshrouting.RequirePolicySnapshotAuth(w, r, freshrouting.ManagerInternalTokenFromEnv()) {
		return
	}
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if isPolicySnapshotEnforcementDisabled() {
		writePolicySnapshotUnavailableError(w, governanceEnforcementDisabledCode, governanceSnapshotDisabledDetail)
		return
	}
	op, err := a.current(r.Context())
	if err != nil || op.Validate() != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	var authority *freshkeyapply.Service
	if a.keyApply != nil {
		authority = a.keyApply.ForOperation(op)
	}
	if isExternalGovernanceStrategy(op, authority) {
		writePolicySnapshotUnavailableError(w, governanceSnapshotUnsupportedExternalCode, governanceSnapshotUnsupportedExternalDetail)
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
		activeKeyCount := 0
		revokedEntryCount := 0
		for i := range snapshot.Keys {
			switch snapshot.Keys[i].Lifecycle {
			case freshkeys.PolicyLifecycleActive:
				activeKeyCount++
			case freshkeys.PolicyLifecycleRevoked:
				revokedEntryCount++
			}
		}
		durableRetainKeys := 0
		durableRetainRules := 0
		if snapshot.DurableRetain != nil {
			durableRetainKeys = len(snapshot.DurableRetain.LiveKeyIDs)
			durableRetainRules = len(snapshot.DurableRetain.LivePolicyRuleKeys) + len(snapshot.DurableRetain.LivePoolRuleKeys)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		writeFreshJSON(w, governanceErrorResponse{
			Code:   governanceSnapshotTooLargeCode,
			Detail: governanceSnapshotTooLargeDetail,
			Capacity: &governanceSnapshotCapacityError{
				EncodedBytes:       len(payload),
				MaxBytes:           maxBytes,
				KeyCount:           len(snapshot.Keys),
				ActiveKeyCount:     activeKeyCount,
				RevokedEntryCount:  revokedEntryCount,
				PoolCount:          len(snapshot.Pools),
				DurableRetainKeys:  durableRetainKeys,
				DurableRetainRules: durableRetainRules,
				RecoveryHint:       governanceSnapshotTooLargeDetail,
			},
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
	onMutated ...func(),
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
		if !isStrictJSONContentType(r) {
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
		notifyGovernanceChanged(onMutated)
		writeFreshJSON(w, governanceKeyResponse{
			Key:               key,
			EnforcementStatus: "pending",
		})
	}
}

const (
	governancePolicyBodyLimitBytes       = 128 << 10
	governanceRestoreEpochBodyLimitBytes = 4 << 10
)

// serveGovernanceStatus serves the read-only discovery endpoint
// GET /api/v2/cpamp/governance/status. Unlike every other governance route, an
// external installation reports supported=false (200) instead of 501 so the
// console can distinguish "governance unavailable in this mode" from a
// transport error without network console noise. Mode/reason/supported are
// supplied by the caller; live revision/restoreEpoch/usageWatermark are read
// only for an embedded completed installation.
//
// governanceStatusReadsLiveState reports whether a status projection has to
// load live revision / restoreEpoch / usageWatermark from the governance store.
// It mirrors the early-return in governance.Service.GovernanceStatus: every
// other projection (external, incomplete install, unavailable mode) is a pure
// static view that needs no database.
func governanceStatusReadsLiveState(supported bool, reason string) bool {
	return supported && reason != governancesvc.GovernanceStatusReasonUnavailable &&
		reason != governancesvc.GovernanceStatusReasonInstallIncomplete &&
		reason != governancesvc.GovernanceStatusReasonExternalUnsupported
}

func serveGovernanceStatus(
	w http.ResponseWriter,
	r *http.Request,
	svc *governancesvc.Service,
	mode string,
	supported bool,
	enforcementEnabled bool,
	reason string,
) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	// A status answer that never reads live state still has to reach the
	// console when no governance store is available (minimal or External
	// installations may hold no usage DB); the discovery contract stays 200
	// with supported=false rather than turning into a 503 transport error.
	if svc == nil && !governanceStatusReadsLiveState(supported, reason) {
		svc = governancesvc.New(nil)
	}
	if svc == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	view, err := svc.GovernanceStatus(r.Context(), mode, supported, enforcementEnabled, reason, 0)
	if err != nil {
		writeGovernanceServiceError(w, err)
		return
	}
	writeFreshJSON(w, view)
}

// serveGovernancePolicyBindings serves
// GET /api/v2/cpamp/governance/policies/{policyId}/bindings. The external 501
// and policyId validation are enforced by serveGovernancePolicies.
func serveGovernancePolicyBindings(
	w http.ResponseWriter,
	r *http.Request,
	svc *governancesvc.Service,
	rawPolicyID string,
) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if svc == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	view, err := svc.ListPolicyBindings(r.Context(), rawPolicyID)
	if err != nil {
		writeGovernanceServiceError(w, err)
		return
	}
	writeFreshJSON(w, view)
}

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

type governanceGlobalConfigMutationResponse struct {
	GlobalConfig      governancesvc.GlobalConfigView `json:"globalConfig"`
	EnforcementStatus string                         `json:"enforcementStatus"`
}

type governancePoolMutationResponse struct {
	Pool              governancesvc.PoolView `json:"pool"`
	EnforcementStatus string                 `json:"enforcementStatus"`
}

type governancePoolListResponse struct {
	Pools []governancesvc.PoolView `json:"pools"`
}

type governancePoolDeleteResponse struct {
	Deleted           bool   `json:"deleted"`
	PoolID            string `json:"poolId"`
	EnforcementStatus string `json:"enforcementStatus"`
}

type governancePoolMembershipResponse struct {
	Membership        governancesvc.PoolMembershipView `json:"membership"`
	EnforcementStatus string                           `json:"enforcementStatus"`
}

type governancePoolMembershipDeleteResponse struct {
	Removed           bool   `json:"removed"`
	PoolID            string `json:"poolId"`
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

func isGovernanceGlobalResource(resource string) bool {
	trimmed := strings.TrimPrefix(resource, "cpamp/")
	return trimmed == "governance/global"
}

func isGovernancePoolResource(resource string) (string, bool) {
	trimmed := strings.TrimPrefix(resource, "cpamp/")
	if trimmed == "governance/pools" {
		return "", true
	}
	if strings.HasPrefix(trimmed, "governance/pools/") {
		return strings.TrimPrefix(trimmed, "governance/pools"), true
	}
	return "", false
}

func isGovernanceRestoreEpochResource(resource string) bool {
	trimmed := strings.TrimPrefix(resource, "cpamp/")
	return trimmed == "governance/restore-epoch"
}

func isGovernanceStatusResource(resource string) bool {
	trimmed := strings.TrimPrefix(resource, "cpamp/")
	return trimmed == "governance/status"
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

func isStrictJSONContentType(r *http.Request) bool {
	if r == nil {
		return false
	}
	vals := r.Header.Values("Content-Type")
	if len(vals) != 1 {
		return false
	}
	mediaType, _, err := mime.ParseMediaType(vals[0])
	if err != nil {
		return false
	}
	return mediaType == "application/json"
}

// parseStrictGovernanceObjectFields parses body as a single JSON object,
// rejecting non-objects (including JSON null, arrays, and primitives),
// duplicate keys, unknown or case-mismatched keys, and trailing tokens.
func parseStrictGovernanceObjectFields(body []byte, allowedKeys map[string]struct{}) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return nil, governancesvc.ErrInvalidInput
	}
	fields := make(map[string]json.RawMessage, len(allowedKeys))
	seenLower := make(map[string]struct{}, len(allowedKeys))
	for dec.More() {
		keyTok, err := dec.Token()
		key, ok := keyTok.(string)
		if err != nil || !ok {
			return nil, governancesvc.ErrInvalidInput
		}
		if _, allowed := allowedKeys[key]; !allowed {
			return nil, governancesvc.ErrInvalidInput
		}
		lowerKey := strings.ToLower(key)
		if _, dup := fields[key]; dup {
			return nil, governancesvc.ErrInvalidInput
		}
		if _, dup := seenLower[lowerKey]; dup {
			return nil, governancesvc.ErrInvalidInput
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, governancesvc.ErrInvalidInput
		}
		fields[key] = raw
		seenLower[lowerKey] = struct{}{}
	}
	endTok, err := dec.Token()
	if err != nil || endTok != json.Delim('}') {
		return nil, governancesvc.ErrInvalidInput
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, governancesvc.ErrInvalidInput
	}
	return fields, nil
}

// parseStrictUint64JSON parses a JSON unsigned base-10 integer literal,
// rejecting null, strings, floats, signs, and booleans.
func parseStrictUint64JSON(raw json.RawMessage) (uint64, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return 0, governancesvc.ErrInvalidInput
	}
	for _, b := range trimmed {
		if b < '0' || b > '9' {
			return 0, governancesvc.ErrInvalidInput
		}
	}
	v, err := strconv.ParseUint(string(trimmed), 10, 64)
	if err != nil {
		return 0, governancesvc.ErrInvalidInput
	}
	return v, nil
}

func writeGovernanceInvalidRequest(w http.ResponseWriter, status int, detail string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	writeFreshJSON(w, governanceErrorResponse{
		Code:   "governance_invalid_request",
		Detail: detail,
	})
}

var jsonRawMessageType = reflect.TypeOf(json.RawMessage(nil))

func structExactJSONFields(t reflect.Type, visited map[reflect.Type]struct{}) map[string]reflect.Type {
	out := make(map[string]reflect.Type)
	if t == nil {
		return out
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return out
	}
	if visited == nil {
		visited = make(map[reflect.Type]struct{})
	}
	if _, seen := visited[t]; seen {
		return out
	}
	visited[t] = struct{}{}

	var embedded []reflect.Type
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		tag := f.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		if f.Anonymous && name == "" {
			ft := f.Type
			for ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			if ft.Kind() == reflect.Struct {
				embedded = append(embedded, ft)
				continue
			}
		}
		if name == "" {
			name = f.Name
		}
		if _, exists := out[name]; !exists {
			out[name] = f.Type
		}
	}
	for _, emb := range embedded {
		for k, ft := range structExactJSONFields(emb, visited) {
			if _, exists := out[k]; !exists {
				out[k] = ft
			}
		}
	}
	return out
}

// validateExactJSONFields recursively checks JSON syntax for a single value,
// rejecting duplicate or case-folded-duplicate object keys at every nesting
// depth, explicit top-level null field values, and any key that does not match
// an exact case-sensitive `json:"..."` field name on dstType.
func validateExactJSONFields(dec *json.Decoder, dstType reflect.Type, depth int) error {
	if depth > 32 {
		return governancesvc.ErrInvalidInput
	}
	target := dstType
	for target != nil && target.Kind() == reflect.Pointer {
		target = target.Elem()
	}
	isRaw := target == jsonRawMessageType

	tok, err := dec.Token()
	if err != nil {
		return governancesvc.ErrInvalidInput
	}
	if depth == 0 && tok != json.Delim('{') {
		return governancesvc.ErrInvalidInput
	}
	delim, isDelim := tok.(json.Delim)
	if !isDelim {
		if tok == nil && !isRaw && target != nil &&
			target.Kind() != reflect.Pointer &&
			target.Kind() != reflect.Slice &&
			target.Kind() != reflect.Map &&
			target.Kind() != reflect.Interface {
			return governancesvc.ErrInvalidInput
		}
		return nil
	}
	switch delim {
	case '{':
		var fieldTypes map[string]reflect.Type
		var isMap bool
		if !isRaw && target != nil {
			switch target.Kind() {
			case reflect.Struct:
				fieldTypes = structExactJSONFields(target, nil)
			case reflect.Map:
				if target.Key().Kind() != reflect.String {
					return governancesvc.ErrInvalidInput
				}
				isMap = true
			default:
				return governancesvc.ErrInvalidInput
			}
		}
		seen := make(map[string]struct{})
		seenLower := make(map[string]struct{})
		for dec.More() {
			keyTok, err := dec.Token()
			key, ok := keyTok.(string)
			if err != nil || !ok {
				return governancesvc.ErrInvalidInput
			}
			lowerKey := strings.ToLower(key)
			if _, dup := seen[key]; dup {
				return governancesvc.ErrInvalidInput
			}
			if _, dup := seenLower[lowerKey]; dup {
				return governancesvc.ErrInvalidInput
			}
			seen[key] = struct{}{}
			seenLower[lowerKey] = struct{}{}

			var childType reflect.Type
			switch {
			case isRaw:
				childType = jsonRawMessageType
			case isMap:
				childType = target.Elem()
			case target != nil && target.Kind() == reflect.Struct:
				ft, exists := fieldTypes[key]
				if !exists {
					return governancesvc.ErrInvalidInput
				}
				childType = ft
			default:
				return governancesvc.ErrInvalidInput
			}

			if depth == 0 {
				var raw json.RawMessage
				if err := dec.Decode(&raw); err != nil {
					return governancesvc.ErrInvalidInput
				}
				if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
					return governancesvc.ErrInvalidInput
				}
				sub := json.NewDecoder(bytes.NewReader(raw))
				if err := validateExactJSONFields(sub, childType, depth+1); err != nil {
					return err
				}
				var extra any
				if err := sub.Decode(&extra); err != io.EOF {
					return governancesvc.ErrInvalidInput
				}
			} else {
				if err := validateExactJSONFields(dec, childType, depth+1); err != nil {
					return err
				}
			}
		}
		endTok, err := dec.Token()
		if err != nil || endTok != json.Delim('}') {
			return governancesvc.ErrInvalidInput
		}
		return nil
	case '[':
		var elemType reflect.Type
		switch {
		case isRaw:
			elemType = jsonRawMessageType
		case target != nil && (target.Kind() == reflect.Slice || target.Kind() == reflect.Array):
			elemType = target.Elem()
		default:
			return governancesvc.ErrInvalidInput
		}
		for dec.More() {
			if err := validateExactJSONFields(dec, elemType, depth+1); err != nil {
				return err
			}
		}
		endTok, err := dec.Token()
		if err != nil || endTok != json.Delim(']') {
			return governancesvc.ErrInvalidInput
		}
		return nil
	default:
		return governancesvc.ErrInvalidInput
	}
}

func decodeStrictGovernanceJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	if !isStrictJSONContentType(r) {
		w.WriteHeader(http.StatusUnsupportedMediaType)
		return false
	}
	if r.Body == nil {
		writeGovernanceInvalidRequest(w, http.StatusBadRequest, "Request body must be a JSON object.")
		return false
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, governancePolicyBodyLimitBytes))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeGovernanceInvalidRequest(w, http.StatusRequestEntityTooLarge, "Request body exceeds maximum allowed size.")
			return false
		}
		writeGovernanceInvalidRequest(w, http.StatusBadRequest, "Request body could not be read.")
		return false
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		writeGovernanceInvalidRequest(w, http.StatusBadRequest, "Request body must be a JSON object.")
		return false
	}
	checkDec := json.NewDecoder(bytes.NewReader(trimmed))
	if err := validateExactJSONFields(checkDec, reflect.TypeOf(dst), 0); err != nil {
		writeGovernanceInvalidRequest(w, http.StatusBadRequest, "Request body must be a single JSON object with exact schema field names, no duplicate keys, and no null top-level fields.")
		return false
	}
	var checkTrailing any
	if err := checkDec.Decode(&checkTrailing); err != io.EOF {
		writeGovernanceInvalidRequest(w, http.StatusBadRequest, "Request body must contain a single JSON object.")
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	var trailing any
	if err := dec.Decode(dst); err != nil {
		writeGovernanceInvalidRequest(w, http.StatusBadRequest, "Request body must be valid JSON matching the governance schema.")
		return false
	}
	if err := dec.Decode(&trailing); err != io.EOF {
		writeGovernanceInvalidRequest(w, http.StatusBadRequest, "Request body must contain a single JSON object.")
		return false
	}
	return true
}

func decodeStrictBindKeyPolicyRequest(w http.ResponseWriter, r *http.Request) (governancesvc.BindKeyPolicyRequest, bool) {
	if !isStrictJSONContentType(r) {
		w.WriteHeader(http.StatusUnsupportedMediaType)
		return governancesvc.BindKeyPolicyRequest{}, false
	}
	if r.Body == nil {
		writeGovernanceInvalidRequest(w, http.StatusBadRequest, "Request body must be a valid JSON object.")
		return governancesvc.BindKeyPolicyRequest{}, false
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, governancePolicyBodyLimitBytes))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeGovernanceInvalidRequest(w, http.StatusRequestEntityTooLarge, "Request body exceeds maximum allowed size.")
			return governancesvc.BindKeyPolicyRequest{}, false
		}
		writeGovernanceInvalidRequest(w, http.StatusBadRequest, "Request body could not be read.")
		return governancesvc.BindKeyPolicyRequest{}, false
	}
	fields, err := parseStrictGovernanceObjectFields(body, map[string]struct{}{
		"policyId":                {},
		"enabled":                 {},
		"expectedBindingRevision": {},
		"expectedPolicyId":        {},
	})
	if err != nil {
		writeGovernanceInvalidRequest(w, http.StatusBadRequest, "Request body must be a single JSON object without unknown or duplicate keys.")
		return governancesvc.BindKeyPolicyRequest{}, false
	}
	var req governancesvc.BindKeyPolicyRequest
	rawPolicyID, hasPolicyID := fields["policyId"]
	if !hasPolicyID || bytes.Equal(bytes.TrimSpace(rawPolicyID), []byte("null")) {
		writeGovernanceInvalidRequest(w, http.StatusBadRequest, "policyId must be a non-null string.")
		return governancesvc.BindKeyPolicyRequest{}, false
	}
	var policyID string
	if err := json.Unmarshal(rawPolicyID, &policyID); err != nil {
		writeGovernanceInvalidRequest(w, http.StatusBadRequest, "policyId must be a valid string.")
		return governancesvc.BindKeyPolicyRequest{}, false
	}
	req.PolicyID = resourcepolicy.PolicyID(policyID)
	if rawEnabled, present := fields["enabled"]; present {
		if bytes.Equal(bytes.TrimSpace(rawEnabled), []byte("null")) {
			writeGovernanceInvalidRequest(w, http.StatusBadRequest, "enabled must be a boolean when provided.")
			return governancesvc.BindKeyPolicyRequest{}, false
		}
		var enabled bool
		if err := json.Unmarshal(rawEnabled, &enabled); err != nil {
			writeGovernanceInvalidRequest(w, http.StatusBadRequest, "enabled must be a boolean when provided.")
			return governancesvc.BindKeyPolicyRequest{}, false
		}
		req.Enabled = &enabled
	}
	if rawRev, present := fields["expectedBindingRevision"]; present {
		revVal, err := parseStrictUint64JSON(rawRev)
		if err != nil || revVal > math.MaxInt64 {
			writeGovernanceInvalidRequest(w, http.StatusBadRequest, "expectedBindingRevision must be a non-negative integer when provided.")
			return governancesvc.BindKeyPolicyRequest{}, false
		}
		rev := resourcepolicy.Revision(revVal)
		req.ExpectedBindingRevision = &rev
	}
	if rawExpectedPID, present := fields["expectedPolicyId"]; present {
		if bytes.Equal(bytes.TrimSpace(rawExpectedPID), []byte("null")) {
			writeGovernanceInvalidRequest(w, http.StatusBadRequest, "expectedPolicyId must be a non-null string when provided.")
			return governancesvc.BindKeyPolicyRequest{}, false
		}
		var expectedPID string
		if err := json.Unmarshal(rawExpectedPID, &expectedPID); err != nil {
			writeGovernanceInvalidRequest(w, http.StatusBadRequest, "expectedPolicyId must be a valid string when provided.")
			return governancesvc.BindKeyPolicyRequest{}, false
		}
		pid := resourcepolicy.PolicyID(expectedPID)
		req.ExpectedPolicyID = &pid
	}
	return req, true
}

// parseStrictCASRevisionValue parses a single non-empty revision value (from an
// explicitly supplied query parameter or If-Match header). Empty strings,
// wildcards, comma-separated multi-values, or out-of-range numbers are rejected
// with ErrInvalidInput (400) instead of silently downgrading to LWW.
func parseStrictCASRevisionValue(raw string, allowZero bool, allowETagQuotes bool) (resourcepolicy.Revision, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "*" || strings.Contains(trimmed, ",") {
		return 0, governancesvc.ErrInvalidInput
	}
	if allowETagQuotes {
		trimmed = strings.TrimPrefix(trimmed, "W/")
		trimmed = strings.TrimPrefix(trimmed, "w/")
		trimmed = strings.TrimSpace(trimmed)
		if len(trimmed) >= 2 && trimmed[0] == '"' && trimmed[len(trimmed)-1] == '"' {
			trimmed = trimmed[1 : len(trimmed)-1]
		}
	}
	if trimmed == "" {
		return 0, governancesvc.ErrInvalidInput
	}
	n, err := strconv.ParseUint(trimmed, 10, 63)
	if err != nil {
		return 0, governancesvc.ErrInvalidInput
	}
	if !allowZero && n < 1 {
		return 0, governancesvc.ErrInvalidInput
	}
	return resourcepolicy.Revision(n), nil
}

// parseOptionalCASQueryRevision parses r.URL.RawQuery strictly via url.ParseQuery
// so malformed percent-escapes or invalid query syntax return ErrInvalidInput
// (400) rather than silently falling back to LWW. When absent it returns (nil, nil).
// When explicitly present (including empty or repeated), exactly one valid
// revision value is required; otherwise ErrInvalidInput (400).
func parseOptionalCASQueryRevision(r *http.Request, param string, allowZero bool) (*resourcepolicy.Revision, error) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, governancesvc.ErrInvalidInput
	}
	vals, present := q[param]
	if !present {
		return nil, nil
	}
	if len(vals) != 1 {
		return nil, governancesvc.ErrInvalidInput
	}
	rev, err := parseStrictCASRevisionValue(vals[0], allowZero, false)
	if err != nil {
		return nil, err
	}
	return &rev, nil
}

// parseOptionalCASQueryPolicyID parses r.URL.RawQuery strictly via url.ParseQuery
// so malformed query encoding returns ErrInvalidInput (400). When absent it
// returns (nil, nil). When explicitly present (including empty or repeated),
// exactly one valid 32-hex PolicyID is required; otherwise ErrInvalidInput (400).
func parseOptionalCASQueryPolicyID(r *http.Request, param string) (*resourcepolicy.PolicyID, error) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, governancesvc.ErrInvalidInput
	}
	vals, present := q[param]
	if !present {
		return nil, nil
	}
	if len(vals) != 1 {
		return nil, governancesvc.ErrInvalidInput
	}
	pid, err := resourcepolicy.ParsePolicyID(strings.TrimSpace(vals[0]))
	if err != nil {
		return nil, governancesvc.ErrInvalidInput
	}
	return &pid, nil
}

// parseOptionalIfMatchRevision inspects all If-Match headers on r. When absent
// it returns (nil, nil). When present, exactly one non-empty valid revision
// token is required; empty, wildcard, multi-header, or comma-separated values
// return ErrInvalidInput (400).
func parseOptionalIfMatchRevision(r *http.Request, allowZero bool) (*resourcepolicy.Revision, error) {
	vals := r.Header.Values("If-Match")
	if len(vals) == 0 {
		return nil, nil
	}
	if len(vals) != 1 {
		return nil, governancesvc.ErrInvalidInput
	}
	rev, err := parseStrictCASRevisionValue(vals[0], allowZero, true)
	if err != nil {
		return nil, err
	}
	return &rev, nil
}

// resolveOptionalCASRevision reconciles an explicit revision (from query or
// JSON body) with any If-Match headers. If both are present and differ, or if
// any supplied precondition is malformed/ambiguous, it returns ErrInvalidInput
// (400). Only when no precondition is supplied at all does it return nil (LWW).
func resolveOptionalCASRevision(explicit *resourcepolicy.Revision, r *http.Request, allowZero bool) (*resourcepolicy.Revision, error) {
	ifMatchRev, err := parseOptionalIfMatchRevision(r, allowZero)
	if err != nil {
		return nil, err
	}
	if explicit != nil && ifMatchRev != nil && *explicit != *ifMatchRev {
		return nil, governancesvc.ErrInvalidInput
	}
	if explicit != nil {
		return explicit, nil
	}
	return ifMatchRev, nil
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
	case errors.Is(err, governancesvc.ErrPoolInUse):
		w.WriteHeader(http.StatusConflict)
		writeFreshJSON(w, governanceErrorResponse{Code: "governance_pool_in_use", Detail: err.Error()})
	case errors.Is(err, governancesvc.ErrPoolLimitExceeded):
		w.WriteHeader(http.StatusConflict)
		writeFreshJSON(w, governanceErrorResponse{Code: "governance_pool_limit_exceeded", Detail: err.Error()})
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

func serveGovernanceGlobal(
	w http.ResponseWriter,
	r *http.Request,
	svc *governancesvc.Service,
	isExternal bool,
	onMutated ...func(),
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
	switch r.Method {
	case http.MethodGet:
		view, err := svc.GetGlobalConfig(r.Context())
		if err != nil {
			writeGovernanceServiceError(w, err)
			return
		}
		writeFreshJSON(w, view)
	case http.MethodPut:
		if isPolicySnapshotEnforcementDisabled() {
			writeGovernanceEnforcementDisabled(w)
			return
		}
		var req governancesvc.UpdateGlobalConfigRequest
		if !decodeStrictGovernanceJSON(w, r, &req) {
			return
		}
		queryRev, err := parseOptionalCASQueryRevision(r, "expectedRevision", false)
		if err != nil {
			writeGovernanceServiceError(w, err)
			return
		}
		if queryRev != nil && req.ExpectedRevision != nil && *queryRev != *req.ExpectedRevision {
			writeGovernanceServiceError(w, governancesvc.ErrInvalidInput)
			return
		}
		explicitRev := req.ExpectedRevision
		if explicitRev == nil {
			explicitRev = queryRev
		}
		expectedRev, err := resolveOptionalCASRevision(explicitRev, r, false)
		if err != nil {
			writeGovernanceServiceError(w, err)
			return
		}
		req.ExpectedRevision = expectedRev
		updated, err := svc.UpdateGlobalConfig(r.Context(), req)
		if err != nil {
			writeGovernanceServiceError(w, err)
			return
		}
		notifyGovernanceChanged(onMutated)
		writeFreshJSON(w, governanceGlobalConfigMutationResponse{
			GlobalConfig:      updated,
			EnforcementStatus: governancesvc.EnforcementStatusPending,
		})
	default:
		w.Header().Set("Allow", "GET, PUT")
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func serveGovernancePools(
	w http.ResponseWriter,
	r *http.Request,
	svc *governancesvc.Service,
	isExternal bool,
	subpath string,
	onMutated ...func(),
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
			pools, err := svc.ListPools(r.Context())
			if err != nil {
				writeGovernanceServiceError(w, err)
				return
			}
			writeFreshJSON(w, governancePoolListResponse{Pools: pools})
		case http.MethodPost:
			if isPolicySnapshotEnforcementDisabled() {
				writeGovernanceEnforcementDisabled(w)
				return
			}
			var req governancesvc.CreatePoolRequest
			if !decodeStrictGovernanceJSON(w, r, &req) {
				return
			}
			created, err := svc.CreatePool(r.Context(), req)
			if err != nil {
				writeGovernanceServiceError(w, err)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			notifyGovernanceChanged(onMutated)
			writeFreshJSON(w, governancePoolMutationResponse{
				Pool:              created,
				EnforcementStatus: governancesvc.EnforcementStatusPending,
			})
		default:
			w.Header().Set("Allow", "GET, POST")
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	case strings.HasPrefix(subpath, "/") && strings.Count(subpath, "/") == 1:
		poolID := strings.TrimPrefix(subpath, "/")
		if poolID == "" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch r.Method {
		case http.MethodGet:
			pool, err := svc.GetPool(r.Context(), poolID)
			if err != nil {
				writeGovernanceServiceError(w, err)
				return
			}
			writeFreshJSON(w, pool)
		case http.MethodPut:
			if isPolicySnapshotEnforcementDisabled() {
				writeGovernanceEnforcementDisabled(w)
				return
			}
			var req governancesvc.UpdatePoolRequest
			if !decodeStrictGovernanceJSON(w, r, &req) {
				return
			}
			resolvedRev, err := resolveOptionalCASRevision(req.ExpectedRevision, r, false)
			if err != nil {
				writeGovernanceServiceError(w, err)
				return
			}
			req.ExpectedRevision = resolvedRev
			updated, err := svc.UpdatePool(r.Context(), poolID, req)
			if err != nil {
				writeGovernanceServiceError(w, err)
				return
			}
			notifyGovernanceChanged(onMutated)
			writeFreshJSON(w, governancePoolMutationResponse{
				Pool:              updated,
				EnforcementStatus: governancesvc.EnforcementStatusPending,
			})
		case http.MethodDelete:
			if isPolicySnapshotEnforcementDisabled() {
				writeGovernanceEnforcementDisabled(w)
				return
			}
			queryRev, err := parseOptionalCASQueryRevision(r, "expectedRevision", false)
			if err != nil {
				writeGovernanceServiceError(w, err)
				return
			}
			expectedRev, err := resolveOptionalCASRevision(queryRev, r, false)
			if err != nil {
				writeGovernanceServiceError(w, err)
				return
			}
			var delOpts []governancesvc.DeletePoolOption
			if expectedRev != nil {
				delOpts = append(delOpts, governancesvc.WithExpectedPoolRevision(*expectedRev))
			}
			if err := svc.DeletePool(r.Context(), poolID, delOpts...); err != nil {
				writeGovernanceServiceError(w, err)
				return
			}
			notifyGovernanceChanged(onMutated)
			writeFreshJSON(w, governancePoolDeleteResponse{
				Deleted:           true,
				PoolID:            poolID,
				EnforcementStatus: governancesvc.EnforcementStatusPending,
			})
		default:
			w.Header().Set("Allow", "GET, PUT, DELETE")
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	case strings.HasPrefix(subpath, "/") && strings.HasSuffix(subpath, "/state") && strings.Count(subpath, "/") == 2:
		poolID := strings.TrimSuffix(strings.TrimPrefix(subpath, "/"), "/state")
		if poolID == "" {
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
		var req governancesvc.SetPoolStateRequest
		if !decodeStrictGovernanceJSON(w, r, &req) {
			return
		}
		resolvedRev, err := resolveOptionalCASRevision(req.ExpectedRevision, r, false)
		if err != nil {
			writeGovernanceServiceError(w, err)
			return
		}
		req.ExpectedRevision = resolvedRev
		updated, err := svc.SetPoolState(r.Context(), poolID, req)
		if err != nil {
			writeGovernanceServiceError(w, err)
			return
		}
		notifyGovernanceChanged(onMutated)
		writeFreshJSON(w, governancePoolMutationResponse{
			Pool:              updated,
			EnforcementStatus: governancesvc.EnforcementStatusPending,
		})
	case strings.HasPrefix(subpath, "/") && strings.Count(subpath, "/") == 3:
		parts := strings.Split(strings.TrimPrefix(subpath, "/"), "/")
		if len(parts) != 3 || parts[0] == "" || parts[1] != "members" || parts[2] == "" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		poolID, keyID := parts[0], parts[2]
		switch r.Method {
		case http.MethodPut:
			if isPolicySnapshotEnforcementDisabled() {
				writeGovernanceEnforcementDisabled(w)
				return
			}
			if r.Body != nil {
				body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1024))
				if err != nil {
					var maxErr *http.MaxBytesError
					if errors.As(err, &maxErr) {
						writeGovernanceInvalidRequest(w, http.StatusRequestEntityTooLarge, "Request body exceeds maximum allowed size.")
						return
					}
					writeGovernanceInvalidRequest(w, http.StatusBadRequest, "Request body could not be read.")
					return
				}
				trimmed := bytes.TrimSpace(body)
				if len(trimmed) > 0 && string(trimmed) != "{}" {
					if !isStrictJSONContentType(r) {
						w.WriteHeader(http.StatusUnsupportedMediaType)
						return
					}
					if _, err := parseStrictGovernanceObjectFields(trimmed, map[string]struct{}{}); err != nil {
						writeGovernanceInvalidRequest(w, http.StatusBadRequest, "Membership body must be empty or {}.")
						return
					}
				}
			}
			membership, err := svc.AddPoolMember(r.Context(), poolID, keyID)
			if err != nil {
				writeGovernanceServiceError(w, err)
				return
			}
			notifyGovernanceChanged(onMutated)
			writeFreshJSON(w, governancePoolMembershipResponse{
				Membership:        membership,
				EnforcementStatus: governancesvc.EnforcementStatusPending,
			})
		case http.MethodDelete:
			if isPolicySnapshotEnforcementDisabled() {
				writeGovernanceEnforcementDisabled(w)
				return
			}
			if err := svc.RemovePoolMember(r.Context(), poolID, keyID); err != nil {
				writeGovernanceServiceError(w, err)
				return
			}
			notifyGovernanceChanged(onMutated)
			writeFreshJSON(w, governancePoolMembershipDeleteResponse{
				Removed:           true,
				PoolID:            poolID,
				APIKeyID:          keyID,
				EnforcementStatus: governancesvc.EnforcementStatusPending,
			})
		default:
			w.Header().Set("Allow", "PUT, DELETE")
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func serveGovernancePolicies(
	w http.ResponseWriter,
	r *http.Request,
	svc *governancesvc.Service,
	isExternal bool,
	subpath string,
	onMutated ...func(),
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
			notifyGovernanceChanged(onMutated)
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
			notifyGovernanceChanged(onMutated)
			writeFreshJSON(w, governancePolicyMutationResponse{
				Policy:            updated,
				EnforcementStatus: governancesvc.EnforcementStatusPending,
			})
		case http.MethodDelete:
			if isPolicySnapshotEnforcementDisabled() {
				writeGovernanceEnforcementDisabled(w)
				return
			}
			queryRev, err := parseOptionalCASQueryRevision(r, "expectedRevision", false)
			if err != nil {
				writeGovernanceServiceError(w, err)
				return
			}
			expectedRev, err := resolveOptionalCASRevision(queryRev, r, false)
			if err != nil {
				writeGovernanceServiceError(w, err)
				return
			}
			var delOpts []governancesvc.DeletePolicyOption
			if expectedRev != nil {
				delOpts = append(delOpts, governancesvc.WithExpectedPolicyRevision(*expectedRev))
			}
			if err := svc.DeletePolicy(r.Context(), policyID, delOpts...); err != nil {
				writeGovernanceServiceError(w, err)
				return
			}
			notifyGovernanceChanged(onMutated)
			writeFreshJSON(w, governancePolicyDeleteResponse{
				Deleted:           true,
				PolicyID:          policyID,
				EnforcementStatus: governancesvc.EnforcementStatusPending,
			})
		default:
			w.Header().Set("Allow", "GET, PUT, DELETE")
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	case strings.HasPrefix(subpath, "/") && strings.HasSuffix(subpath, "/bindings") && strings.Count(subpath, "/") == 2:
		policyID := strings.TrimSuffix(strings.TrimPrefix(subpath, "/"), "/bindings")
		if policyID == "" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		serveGovernancePolicyBindings(w, r, svc, policyID)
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
		notifyGovernanceChanged(onMutated)
		writeFreshJSON(w, governancePolicyMutationResponse{
			Policy:            updated,
			EnforcementStatus: governancesvc.EnforcementStatusPending,
		})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func serveGovernanceRestoreEpoch(
	w http.ResponseWriter,
	r *http.Request,
	svc *governancesvc.Service,
	isExternal bool,
	onMutated ...func(),
) {
	w.Header().Set("Cache-Control", "no-store")
	if isExternal {
		writeGovernanceUnsupportedExternal(w)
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
	if svc == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	var minRestoreEpoch []uint64
	if r.Body != nil {
		limited := http.MaxBytesReader(w, r.Body, governanceRestoreEpochBodyLimitBytes)
		body, err := io.ReadAll(limited)
		if err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				writeGovernanceInvalidRequest(w, http.StatusRequestEntityTooLarge, "Request body exceeds maximum allowed size.")
				return
			}
			writeGovernanceInvalidRequest(w, http.StatusBadRequest, "Request body could not be read.")
			return
		}
		trimmed := bytes.TrimSpace(body)
		if len(trimmed) > 0 {
			if !isStrictJSONContentType(r) {
				w.WriteHeader(http.StatusUnsupportedMediaType)
				return
			}
			fields, err := parseStrictGovernanceObjectFields(trimmed, map[string]struct{}{
				"minRestoreEpoch": {},
			})
			if err != nil {
				writeGovernanceInvalidRequest(w, http.StatusBadRequest, "Request body must be empty or a valid JSON object with optional integer minRestoreEpoch >= 2.")
				return
			}
			if rawMin, present := fields["minRestoreEpoch"]; present {
				val, err := parseStrictUint64JSON(rawMin)
				if err != nil || val < 2 || val > math.MaxInt64 {
					writeGovernanceInvalidRequest(w, http.StatusBadRequest, "minRestoreEpoch must be an integer between 2 and 9223372036854775807.")
					return
				}
				minRestoreEpoch = []uint64{val}
			}
		}
	}
	view, err := svc.BumpRestoreEpoch(r.Context(), minRestoreEpoch...)
	if err != nil {
		writeGovernanceServiceError(w, err)
		return
	}
	notifyGovernanceChanged(onMutated)
	writeFreshJSON(w, view)
}

func serveClientKeyPolicyBinding(
	w http.ResponseWriter,
	r *http.Request,
	svc *governancesvc.Service,
	isExternal bool,
	rawKeyID string,
	onMutated ...func(),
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
		req, ok := decodeStrictBindKeyPolicyRequest(w, r)
		if !ok {
			return
		}
		expectedRev, err := resolveOptionalCASRevision(req.ExpectedBindingRevision, r, true)
		if err != nil {
			writeGovernanceServiceError(w, err)
			return
		}
		req.ExpectedBindingRevision = expectedRev
		binding, err := svc.BindKeyPolicy(r.Context(), rawKeyID, req)
		if err != nil {
			writeGovernanceServiceError(w, err)
			return
		}
		notifyGovernanceChanged(onMutated)
		writeFreshJSON(w, governanceBindingMutationResponse{
			Binding:           binding,
			EnforcementStatus: governancesvc.EnforcementStatusPending,
		})
	case http.MethodDelete:
		queryRev, err := parseOptionalCASQueryRevision(r, "expectedBindingRevision", false)
		if err != nil {
			writeGovernanceServiceError(w, err)
			return
		}
		expectedRev, err := resolveOptionalCASRevision(queryRev, r, false)
		if err != nil {
			writeGovernanceServiceError(w, err)
			return
		}
		expectedPID, err := parseOptionalCASQueryPolicyID(r, "expectedPolicyId")
		if err != nil {
			writeGovernanceServiceError(w, err)
			return
		}
		var unbindOpts []governancesvc.UnbindKeyPolicyOption
		if expectedRev != nil {
			unbindOpts = append(unbindOpts, governancesvc.WithExpectedBindingRevision(*expectedRev))
		}
		if expectedPID != nil {
			unbindOpts = append(unbindOpts, governancesvc.WithExpectedBoundPolicyID(*expectedPID))
		}
		if err := svc.UnbindKeyPolicy(r.Context(), rawKeyID, unbindOpts...); err != nil {
			writeGovernanceServiceError(w, err)
			return
		}
		notifyGovernanceChanged(onMutated)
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
