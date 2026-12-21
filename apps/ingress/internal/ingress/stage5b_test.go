package ingress

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	stage5bPolicyID = "33333333333333333333333333333301"
	stage5bRuleID1  = "44444444444444444444444444444401"
	stage5bRuleID2  = "44444444444444444444444444444402"
	stage5bRuleID3  = "44444444444444444444444444444403"
	stage5bRuleID4  = "44444444444444444444444444444404"
)

func waitForQueuedCount(t *testing.T, store *PolicyStore, want int64, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if store.Diagnostics().QueuedNow == want {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for QueuedNow=%d, got %d", want, store.Diagnostics().QueuedNow)
}

func makeStage5BRequest(ctx context.Context, path, apiKey, remoteAddr, body string) *http.Request {
	var bodyReader io.Reader
	if body != "" {
		bodyReader = strings.NewReader(body)
	}
	req := httptest.NewRequest(http.MethodPost, path, bodyReader)
	if ctx != nil {
		req = req.WithContext(ctx)
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	if remoteAddr != "" {
		req.RemoteAddr = remoteAddr
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	return req
}

func TestStage5BTR07QueueFIFOWakeupAndFullTimeoutCancel(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	secret := "sk-tr07-fifo"
	store := NewPolicyStore(
		nil,
		WithPolicyClock(func() time.Time { return now }),
		WithPolicyFailClosedOnUnknown(true),
	)
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-tr07",
		Generation:     "gen-tr07",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{{
			KeyID:     "key-tr07",
			KeyDigest: HashAPIKey(secret),
			Lifecycle: KeyLifecycleActive,
			Traffic: &KeyTrafficLimits{
				PolicyID:          stage5bPolicyID,
				PolicyRevision:    7,
				MaxConcurrent:     1,
				ConcurrencyRuleID: stage5bRuleID1,
				QueueMaxDepth:     2,
				QueueTimeoutMs:    1500,
			},
		}},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	// Hold the single concurrency slot.
	holder := store.EvaluateRequest(makeStage5BRequest(context.Background(), "/v1/responses", secret, "198.51.100.10:1234", `{"model":"gpt-6-astra"}`))
	if !holder.Allowed || holder.Release == nil {
		t.Fatalf("expected holder allowed, got %+v", holder)
	}

	type wakeResult struct {
		id  int
		dec PolicyDecision
	}
	var orderMu sync.Mutex
	var wakeOrder []int
	resCh := make(chan wakeResult, 2)

	// Enqueue waiter #1 and wait until it is visibly queued before enqueuing waiter #2 so FIFO order is deterministic.
	go func() {
		dec := store.EvaluateRequest(makeStage5BRequest(context.Background(), "/v1/responses", secret, "198.51.100.10:1235", `{"model":"gpt-6-astra"}`))
		if dec.Allowed {
			orderMu.Lock()
			wakeOrder = append(wakeOrder, 1)
			orderMu.Unlock()
		}
		resCh <- wakeResult{id: 1, dec: dec}
	}()
	waitForQueuedCount(t, store, 1, time.Second)

	go func() {
		dec := store.EvaluateRequest(makeStage5BRequest(context.Background(), "/v1/responses", secret, "198.51.100.10:1236", `{"model":"gpt-6-astra"}`))
		if dec.Allowed {
			orderMu.Lock()
			wakeOrder = append(wakeOrder, 2)
			orderMu.Unlock()
		}
		resCh <- wakeResult{id: 2, dec: dec}
	}()
	waitForQueuedCount(t, store, 2, time.Second)

	// 3rd concurrent waiter exceeds QueueMaxDepth=2 -> immediate 429 queue_full.
	fullDec := store.EvaluateRequest(makeStage5BRequest(context.Background(), "/v1/responses", secret, "198.51.100.10:1237", `{"model":"gpt-6-astra"}`))
	if fullDec.Allowed || fullDec.StatusCode != http.StatusTooManyRequests || fullDec.ErrorCode != "queue_full" ||
		fullDec.RetryAfterSeconds != 1 || fullDec.RuleID != stage5bRuleID1 || fullDec.PolicyRevision != 7 ||
		fullDec.KeyID != "key-tr07" || fullDec.Revision != 1 {
		t.Fatalf("unexpected queue_full decision: %+v", fullDec)
	}
	if diag := store.Diagnostics(); diag.QueueRejectedFull != 1 || diag.QueuedNow != 2 {
		t.Fatalf("diagnostics after queue_full = %+v", diag)
	}

	// Release holder -> waiter #1 must wake first and acquire the slot.
	holder.Release()
	r1 := <-resCh
	if r1.id != 1 || !r1.dec.Allowed || r1.dec.Release == nil {
		t.Fatalf("expected waiter #1 allowed first, got %+v", r1)
	}
	waitForQueuedCount(t, store, 1, time.Second)

	// Release waiter #1 -> waiter #2 wakes and acquires the slot.
	r1.dec.Release()
	r2 := <-resCh
	if r2.id != 2 || !r2.dec.Allowed || r2.dec.Release == nil {
		t.Fatalf("expected waiter #2 allowed second, got %+v", r2)
	}
	r2.dec.Release()

	orderMu.Lock()
	gotOrder := append([]int(nil), wakeOrder...)
	orderMu.Unlock()
	if len(gotOrder) != 2 || gotOrder[0] != 1 || gotOrder[1] != 2 {
		t.Fatalf("FIFO wake order = %v, want [1 2]", gotOrder)
	}
	waitForQueuedCount(t, store, 0, time.Second)
}

func TestStage5BTR07QueueTimeoutAndContextCancel(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	secret := "sk-tr07-timeout-cancel"
	store := NewPolicyStore(
		nil,
		WithPolicyClock(func() time.Time { return now }),
		WithPolicyFailClosedOnUnknown(true),
	)
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-tr07-tc",
		Generation:     "gen-tr07-tc",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{{
			KeyID:     "key-tr07-tc",
			KeyDigest: HashAPIKey(secret),
			Lifecycle: KeyLifecycleActive,
			Traffic: &KeyTrafficLimits{
				PolicyID:          stage5bPolicyID,
				PolicyRevision:    2,
				MaxConcurrent:     1,
				ConcurrencyRuleID: stage5bRuleID1,
				QueueMaxDepth:     4,
				QueueTimeoutMs:    80,
			},
		}},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	holder := store.EvaluateRequest(makeStage5BRequest(context.Background(), "/v1/responses", secret, "198.51.100.20:1001", ""))
	if !holder.Allowed || holder.Release == nil {
		t.Fatalf("expected holder allowed, got %+v", holder)
	}
	defer holder.Release()

	// 1. Client context cancel while queued -> immediate 408 queue_canceled and QueuedNow drops back to 0.
	ctx, cancel := context.WithCancel(context.Background())
	cancelDone := make(chan PolicyDecision, 1)
	go func() {
		cancelDone <- store.EvaluateRequest(makeStage5BRequest(ctx, "/v1/responses", secret, "198.51.100.20:1002", ""))
	}()
	waitForQueuedCount(t, store, 1, time.Second)
	cancel()
	cancelDec := <-cancelDone
	if cancelDec.Allowed || cancelDec.StatusCode != http.StatusRequestTimeout || cancelDec.ErrorCode != "queue_canceled" {
		t.Fatalf("unexpected queue_canceled decision: %+v", cancelDec)
	}
	waitForQueuedCount(t, store, 0, time.Second)

	// 2. Queue timeout -> 429 queue_timeout with RetryAfterSeconds=1.
	toDec := store.EvaluateRequest(makeStage5BRequest(context.Background(), "/v1/responses", secret, "198.51.100.20:1003", ""))
	if toDec.Allowed || toDec.StatusCode != http.StatusTooManyRequests || toDec.ErrorCode != "queue_timeout" || toDec.RetryAfterSeconds != 1 {
		t.Fatalf("unexpected queue_timeout decision: %+v", toDec)
	}
	diag := store.Diagnostics()
	if diag.QueuedNow != 0 || diag.QueueCanceled != 1 || diag.QueueTimedOut != 1 {
		t.Fatalf("unexpected diagnostics: %+v", diag)
	}
}

func TestStage5BTR07DequeueReadmissionAfterRevokePauseACLQuotaAndApplyWake(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	secret := "sk-tr07-readmit"

	cases := []struct {
		name           string
		mutateSnap     func(s *PolicySnapshot)
		releaseOnApply bool
		wantStatus     int
		wantErrorCode  string
	}{
		{
			name: "key_paused_while_queued",
			mutateSnap: func(s *PolicySnapshot) {
				s.Keys[0].Lifecycle = KeyLifecyclePaused
			},
			wantStatus:    http.StatusForbidden,
			wantErrorCode: "client_key_paused",
		},
		{
			name: "key_revoked_while_queued",
			mutateSnap: func(s *PolicySnapshot) {
				s.Keys[0].Lifecycle = KeyLifecycleRevoked
			},
			wantStatus:    http.StatusForbidden,
			wantErrorCode: "client_key_revoked",
		},
		{
			name: "model_acl_tightened_while_queued",
			mutateSnap: func(s *PolicySnapshot) {
				s.Keys[0].ModelAccess = &KeyModelAccessSpec{
					PolicyID:       stage5bPolicyID,
					PolicyRevision: 2,
					RuleID:         stage5bRuleID2,
					Mode:           ModelAccessModeAllowlist,
					Models:         []string{"claude-opus-4-6"},
				}
			},
			wantStatus:    http.StatusForbidden,
			wantErrorCode: "model_not_allowed",
		},
		{
			name: "soft_quota_exhausted_while_queued",
			mutateSnap: func(s *PolicySnapshot) {
				s.Keys[0].SoftQuota = &KeySoftQuotaSpec{
					PolicyID:       stage5bPolicyID,
					PolicyRevision: 2,
					Holds: []SoftQuotaHoldSpec{{
						RuleID:         stage5bRuleID3,
						Metric:         QuotaMetricToken,
						State:          SoftQuotaStateBlocked,
						Reason:         "token_limit_exceeded",
						CoverageStatus: CoverageStatusComplete,
						Limit:          1000,
						Used:           1200,
					}},
				}
			},
			wantStatus:    http.StatusTooManyRequests,
			wantErrorCode: "soft_quota_exceeded",
		},
		{
			name: "hard_request_quota_exhausted_while_queued",
			mutateSnap: func(s *PolicySnapshot) {
				s.Keys[0].RequestQuota = &KeyRequestQuotaSpec{
					PolicyID:       stage5bPolicyID,
					PolicyRevision: 2,
					Rules: []KeyRequestQuotaRule{{
						RuleID:      stage5bRuleID3,
						Enforcement: QuotaEnforcementHard,
						Durability:  QuotaDurabilityRuntimeLocal,
						Limit:       1,
						Window: QuotaWindowSpec{
							Kind:       QuotaWindowKindRolling,
							DurationMs: int64(time.Hour / time.Millisecond),
						},
					}},
				}
			},
			releaseOnApply: true,
			wantStatus:     http.StatusTooManyRequests,
			wantErrorCode:  "quota_exceeded",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			store := NewPolicyStore(
				nil,
				WithPolicyClock(func() time.Time { return now }),
				WithPolicyFailClosedOnUnknown(true),
			)
			baseSnap := PolicySnapshot{
				SchemaVersion:  PolicySnapshotSchemaVersion,
				InstallationID: "inst-readmit",
				Generation:     "gen-readmit",
				Revision:       1,
				GeneratedAtMs:  now.UnixMilli(),
				ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
				Keys: []PolicyKeyEntry{{
					KeyID:     "key-readmit",
					KeyDigest: HashAPIKey(secret),
					Lifecycle: KeyLifecycleActive,
					Traffic: &KeyTrafficLimits{
						PolicyID:          stage5bPolicyID,
						PolicyRevision:    1,
						MaxConcurrent:     1,
						ConcurrencyRuleID: stage5bRuleID1,
						QueueMaxDepth:     2,
						QueueTimeoutMs:    2000,
					},
					RequestQuota: &KeyRequestQuotaSpec{
						PolicyID:       stage5bPolicyID,
						PolicyRevision: 1,
						Rules: []KeyRequestQuotaRule{{
							RuleID:      stage5bRuleID3,
							Enforcement: QuotaEnforcementHard,
							Durability:  QuotaDurabilityRuntimeLocal,
							Limit:       2,
							Window: QuotaWindowSpec{
								Kind:       QuotaWindowKindRolling,
								DurationMs: int64(time.Hour / time.Millisecond),
							},
						}},
					},
					ModelAccess: &KeyModelAccessSpec{
						PolicyID:       stage5bPolicyID,
						PolicyRevision: 1,
						RuleID:         stage5bRuleID2,
						Mode:           ModelAccessModeAllowlist,
						Models:         []string{"gpt-6-astra"},
					},
				}},
			}
			if err := store.Apply(baseSnap); err != nil {
				t.Fatalf("Apply rev 1 failed: %v", err)
			}

			holder := store.EvaluateRequest(makeStage5BRequest(context.Background(), "/v1/responses", secret, "198.51.100.30:1001", `{"model":"gpt-6-astra"}`))
			if !holder.Allowed || holder.Release == nil {
				t.Fatalf("expected holder allowed, got %+v", holder)
			}
			defer holder.Release()

			waiterReq := makeStage5BRequest(context.Background(), "/v1/responses", secret, "198.51.100.30:1002", `{"model":"gpt-6-astra"}`)
			decCh := make(chan PolicyDecision, 1)
			go func() {
				decCh <- store.EvaluateRequest(waiterReq)
			}()
			waitForQueuedCount(t, store, 1, time.Second)

			// Apply rev 2 while request is queued -> must wake waiters immediately without deadlock and reject on re-admission.
			nextSnap := baseSnap
			nextSnap.Revision = 2
			nextSnap.Keys = []PolicyKeyEntry{baseSnap.Keys[0]}
			tc.mutateSnap(&nextSnap)
			if err := store.Apply(nextSnap); err != nil {
				t.Fatalf("Apply rev 2 failed: %v", err)
			}
			if tc.releaseOnApply {
				holder.Release()
			}
			select {
			case dec := <-decCh:
				if dec.Allowed || dec.StatusCode != tc.wantStatus || dec.ErrorCode != tc.wantErrorCode {
					t.Fatalf("re-admission after %s = %+v, want status=%d code=%q", tc.name, dec, tc.wantStatus, tc.wantErrorCode)
				}
			case <-time.After(time.Second):
				t.Fatalf("waiter was not woken by Apply() for %s", tc.name)
			}
			waitForQueuedCount(t, store, 0, time.Second)
		})
	}
}

func TestStage5BTR07WSAndRPMDoNotQueueAndGlobalIPModelQueueWork(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	secret := "sk-tr07-scope"
	store := NewPolicyStore(
		nil,
		WithPolicyClock(func() time.Time { return now }),
		WithPolicyFailClosedOnUnknown(true),
	)
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-tr07-scope",
		Generation:     "gen-tr07-scope",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		GlobalTraffic: &GlobalTrafficLimits{
			MaxConcurrentRequests: 2,
			IPMaxConcurrent:       2,
			QueueMaxDepth:         4,
			QueueTimeoutMs:        500,
		},
		Keys: []PolicyKeyEntry{{
			KeyID:     "key-tr07-scope",
			KeyDigest: HashAPIKey(secret),
			Lifecycle: KeyLifecycleActive,
			Traffic: &KeyTrafficLimits{
				PolicyID:            stage5bPolicyID,
				PolicyRevision:      1,
				RPM:                 2,
				Burst:               2,
				RPMRuleID:           stage5bRuleID1,
				MaxConcurrent:       1,
				ConcurrencyRuleID:   stage5bRuleID2,
				MaxWSConnections:    1,
				WSConnectionsRuleID: stage5bRuleID3,
				QueueMaxDepth:       2,
				QueueTimeoutMs:      500,
			},
		}},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	// 1. WebSocket upgrade does NOT queue on concurrency/WS denial (immediate 429).
	wsReq1 := makeStage5BRequest(context.Background(), "/v1/realtime", secret, "198.51.100.40:1001", "")
	wsReq1.Method = http.MethodGet
	wsReq1.Header.Set("Connection", "Upgrade")
	wsReq1.Header.Set("Upgrade", "websocket")
	wsDec1 := store.EvaluateRequest(wsReq1)
	if !wsDec1.Allowed || wsDec1.Release == nil {
		t.Fatalf("expected first WS allowed, got %+v", wsDec1)
	}

	wsReq2 := makeStage5BRequest(context.Background(), "/v1/realtime", secret, "198.51.100.40:1002", "")
	wsReq2.Method = http.MethodGet
	wsReq2.Header.Set("Connection", "Upgrade")
	wsReq2.Header.Set("Upgrade", "websocket")
	start := time.Now()
	wsDec2 := store.EvaluateRequest(wsReq2)
	if wsDec2.Allowed || wsDec2.StatusCode != http.StatusTooManyRequests || time.Since(start) > 150*time.Millisecond {
		t.Fatalf("expected immediate WS 429 without queueing, got %+v elapsed=%v", wsDec2, time.Since(start))
	}
	wsDec1.Release()

	// 2. RPM denial does NOT queue (burst=2: 1 already used by wsReq1, next HTTP uses 2nd, 3rd hits immediate 429 rate_limit_exceeded).
	req2 := store.EvaluateRequest(makeStage5BRequest(context.Background(), "/v1/responses", secret, "198.51.100.40:1003", ""))
	if !req2.Allowed || req2.Release == nil {
		t.Fatalf("expected 2nd request allowed, got %+v", req2)
	}
	req2.Release()

	start = time.Now()
	rpmDec := store.EvaluateRequest(makeStage5BRequest(context.Background(), "/v1/responses", secret, "198.51.100.40:1004", ""))
	if rpmDec.Allowed || rpmDec.StatusCode != http.StatusTooManyRequests || rpmDec.ErrorCode != "rate_limit_exceeded" || time.Since(start) > 150*time.Millisecond {
		t.Fatalf("expected immediate RPM 429 without queueing, got %+v elapsed=%v", rpmDec, time.Since(start))
	}
}

func TestStage5BAC06ScheduleValidationCrossMidnightDSTAndPrecedence(t *testing.T) {
	t.Parallel()

	// 1. Validation rejections: Local, empty, invalid IANA, Start==End, End==0, dup days, >16 windows.
	badSpecs := []*ScheduleAccessSpec{
		{RuleID: stage5bRuleID1, Mode: ScheduleAccessModeAllowlist, Timezone: "Local", Windows: []ScheduleWindowSpec{{Days: []int{1}, StartMinute: 540, EndMinute: 1080}}},
		{RuleID: stage5bRuleID1, Mode: ScheduleAccessModeAllowlist, Timezone: "", Windows: []ScheduleWindowSpec{{Days: []int{1}, StartMinute: 540, EndMinute: 1080}}},
		{RuleID: stage5bRuleID1, Mode: ScheduleAccessModeAllowlist, Timezone: "Mars/Olympus_Mons", Windows: []ScheduleWindowSpec{{Days: []int{1}, StartMinute: 540, EndMinute: 1080}}},
		{RuleID: stage5bRuleID1, Mode: ScheduleAccessModeAllowlist, Timezone: "UTC", Windows: []ScheduleWindowSpec{{Days: []int{1}, StartMinute: 600, EndMinute: 600}}},
		{RuleID: stage5bRuleID1, Mode: ScheduleAccessModeAllowlist, Timezone: "UTC", Windows: []ScheduleWindowSpec{{Days: []int{1}, StartMinute: 1320, EndMinute: 0}}},
		{RuleID: stage5bRuleID1, Mode: ScheduleAccessModeAllowlist, Timezone: "UTC", Windows: []ScheduleWindowSpec{{Days: []int{1, 1}, StartMinute: 540, EndMinute: 1080}}},
		{RuleID: stage5bRuleID1, Mode: ScheduleAccessModeAllowlist, Timezone: "UTC", Windows: nil},
		{RuleID: stage5bRuleID1, Mode: ScheduleAccessModeAllowlist, Timezone: "UTC", Windows: make([]ScheduleWindowSpec, MaxScheduleAccessWindows+1)},
	}
	for j := range badSpecs[len(badSpecs)-1].Windows {
		badSpecs[len(badSpecs)-1].Windows[j] = ScheduleWindowSpec{Days: []int{1}, StartMinute: j * 60, EndMinute: (j + 1) * 60}
	}
	for i, spec := range badSpecs {
		if _, _, err := validateAndCompileGlobalScheduleAccess(spec); err == nil {
			t.Fatalf("badSpecs[%d] (%+v) unexpectedly compiled", i, spec)
		}
	}
	// Full-day window [0, 1440] compiles and matches 00:00 and 23:59.
	_, fullDayCompiled, err := validateAndCompileGlobalScheduleAccess(&ScheduleAccessSpec{
		RuleID:   stage5bRuleID1,
		Mode:     ScheduleAccessModeAllowlist,
		Timezone: "UTC",
		Windows:  []ScheduleWindowSpec{{Days: []int{int(time.Monday)}, StartMinute: 0, EndMinute: 1440}},
	})
	if err != nil {
		t.Fatalf("compile full-day schedule: %v", err)
	}
	if !fullDayCompiled.allowsAt(time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC)) ||
		!fullDayCompiled.allowsAt(time.Date(2026, 6, 15, 23, 59, 59, 0, time.UTC)) ||
		fullDayCompiled.allowsAt(time.Date(2026, 6, 16, 0, 0, 0, 0, time.UTC)) {
		t.Fatal("full-day [0, 1440] schedule mismatch")
	}

	// 2. Cross-midnight allowlist: Monday (1) 22:00 (1320) -> Tuesday 06:00 (360) UTC.
	_, crossCompiled, err := validateAndCompileGlobalScheduleAccess(&ScheduleAccessSpec{
		RuleID:   stage5bRuleID1,
		Mode:     ScheduleAccessModeAllowlist,
		Timezone: "UTC",
		Windows:  []ScheduleWindowSpec{{Days: []int{int(time.Monday)}, StartMinute: 22 * 60, EndMinute: 6 * 60}},
	})
	if err != nil {
		t.Fatalf("compile cross-midnight failed: %v", err)
	}
	// 2026-06-15 is Monday.
	if crossCompiled.allowsAt(time.Date(2026, 6, 15, 21, 59, 0, 0, time.UTC)) {
		t.Fatal("Monday 21:59 UTC should be denied")
	}
	if !crossCompiled.allowsAt(time.Date(2026, 6, 15, 22, 0, 0, 0, time.UTC)) {
		t.Fatal("Monday 22:00 UTC should be allowed")
	}
	if !crossCompiled.allowsAt(time.Date(2026, 6, 16, 5, 59, 0, 0, time.UTC)) {
		t.Fatal("Tuesday 05:59 UTC should be allowed (from Monday cross-midnight)")
	}
	if crossCompiled.allowsAt(time.Date(2026, 6, 16, 6, 0, 0, 0, time.UTC)) {
		t.Fatal("Tuesday 06:00 UTC should be denied")
	}
	if crossCompiled.allowsAt(time.Date(2026, 6, 17, 1, 0, 0, 0, time.UTC)) {
		t.Fatal("Wednesday 01:00 UTC should be denied")
	}

	// 3. Denylist mode (invert of allowlist).
	_, denyCompiled, err := validateAndCompileGlobalScheduleAccess(&ScheduleAccessSpec{
		RuleID:   stage5bRuleID1,
		Mode:     ScheduleAccessModeDenylist,
		Timezone: "UTC",
		Windows:  []ScheduleWindowSpec{{Days: []int{int(time.Monday)}, StartMinute: 22 * 60, EndMinute: 6 * 60}},
	})
	if err != nil {
		t.Fatalf("compile denylist failed: %v", err)
	}
	if !denyCompiled.allowsAt(time.Date(2026, 6, 15, 21, 59, 0, 0, time.UTC)) {
		t.Fatal("denylist Monday 21:59 UTC should be allowed")
	}
	if denyCompiled.allowsAt(time.Date(2026, 6, 16, 2, 0, 0, 0, time.UTC)) {
		t.Fatal("denylist Tuesday 02:00 UTC should be denied")
	}

	// 4. America/New_York DST spring-forward (2026-03-08 02:00 EST -> 03:00 EDT) and fall-back (2026-11-01 01:59 EDT -> 01:00 EST).
	nyLoc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatalf("load America/New_York failed: %v", err)
	}
	_, dstCompiled, err := validateAndCompileGlobalScheduleAccess(&ScheduleAccessSpec{
		RuleID:   stage5bRuleID2,
		Mode:     ScheduleAccessModeAllowlist,
		Timezone: "America/New_York",
		Windows:  []ScheduleWindowSpec{{Days: []int{int(time.Sunday)}, StartMinute: 1*60 + 30, EndMinute: 3*60 + 30}},
	})
	if err != nil {
		t.Fatalf("compile NY DST schedule failed: %v", err)
	}
	// Spring forward: 06:59 UTC = 01:59 EST (allowed), 07:00 UTC = 03:00 EDT (allowed), 07:30 UTC = 03:30 EDT (denied).
	if !dstCompiled.allowsAt(time.Date(2026, 3, 8, 6, 59, 0, 0, time.UTC)) {
		t.Fatal("spring-forward 01:59 EST should be allowed")
	}
	if !dstCompiled.allowsAt(time.Date(2026, 3, 8, 7, 0, 0, 0, time.UTC)) {
		t.Fatal("spring-forward 03:00 EDT should be allowed")
	}
	if dstCompiled.allowsAt(time.Date(2026, 3, 8, 7, 30, 0, 0, time.UTC)) {
		t.Fatal("spring-forward 03:30 EDT should be denied")
	}
	// Fall back: 2026-11-01 05:45 UTC = 01:45 EDT (allowed), 06:15 UTC = 01:15 EST (denied < 01:30), 06:45 UTC = 01:45 EST (allowed).
	if got := time.Date(2026, 11, 1, 5, 45, 0, 0, time.UTC).In(nyLoc); got.Hour() != 1 || got.Minute() != 45 {
		t.Fatalf("sanity check fall-back first 01:45 failed: %v", got)
	}
	if !dstCompiled.allowsAt(time.Date(2026, 11, 1, 5, 45, 0, 0, time.UTC)) {
		t.Fatal("fall-back 01:45 EDT should be allowed")
	}
	if dstCompiled.allowsAt(time.Date(2026, 11, 1, 6, 15, 0, 0, time.UTC)) {
		t.Fatal("fall-back 01:15 EST should be denied")
	}
	if !dstCompiled.allowsAt(time.Date(2026, 11, 1, 6, 45, 0, 0, time.UTC)) {
		t.Fatal("fall-back 01:45 EST should be allowed")
	}

	// 5. Global vs per-key schedule precedence + WS active connection closed on schedule exit.
	var clockMu sync.Mutex
	curNow := time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC) // Monday 10:00 UTC
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curNow
	}
	setNow := func(ts time.Time) {
		clockMu.Lock()
		curNow = ts
		clockMu.Unlock()
	}

	secret := "sk-ac06-prec"
	store := NewPolicyStore(nil, WithPolicyClock(getNow), WithPolicyFailClosedOnUnknown(true))
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-ac06",
		Generation:     "gen-ac06",
		Revision:       1,
		GeneratedAtMs:  curNow.UnixMilli(),
		ExpiresAtMs:    curNow.Add(5 * time.Minute).UnixMilli(),
		GlobalAccess: &GlobalAccessLimits{
			ScheduleAccess: &ScheduleAccessSpec{
				RuleID:   stage5bRuleID1,
				Mode:     ScheduleAccessModeAllowlist,
				Timezone: "UTC",
				Windows:  []ScheduleWindowSpec{{Days: []int{int(time.Monday)}, StartMinute: 10 * 60, EndMinute: 10*60 + 3}},
			},
		},
		Keys: []PolicyKeyEntry{{
			KeyID:     "key-ac06",
			KeyDigest: HashAPIKey(secret),
			Lifecycle: KeyLifecycleActive,
			ScheduleAccess: &KeyScheduleAccessSpec{
				PolicyID:       stage5bPolicyID,
				PolicyRevision: 3,
				RuleID:         stage5bRuleID2,
				Mode:           ScheduleAccessModeAllowlist,
				Timezone:       "UTC",
				Windows:        []ScheduleWindowSpec{{Days: []int{int(time.Monday)}, StartMinute: 10 * 60, EndMinute: 10*60 + 1}},
			},
		}},
	}); err != nil {
		t.Fatalf("Apply AC-06 snapshot failed: %v", err)
	}

	// Monday 10:00 UTC -> inside both global (08..18) and key (09..12): allowed.
	if dec := store.EvaluateRequest(makeStage5BRequest(context.Background(), "/v1/responses", secret, "198.51.100.50:1001", "")); !dec.Allowed {
		t.Fatalf("expected allowed at 10:00 UTC, got %+v", dec)
	}
	if !store.IsTrackedWSConnActive("198.51.100.50", ProtocolOpenAIResponsesWS, "/v1/realtime", false, HashAPIKey(secret), true) {
		t.Fatal("expected WS active at 10:00 UTC")
	}

	// Monday 10:02 UTC -> inside global (10:00..10:03), outside key (10:00..10:01): per-key schedule_access_denied + WS inactive.
	setNow(time.Date(2026, 6, 15, 10, 2, 0, 0, time.UTC))
	decKey := store.EvaluateRequest(makeStage5BRequest(context.Background(), "/v1/responses", secret, "198.51.100.50:1002", ""))
	if decKey.Allowed || decKey.StatusCode != http.StatusForbidden || decKey.ErrorCode != "schedule_access_denied" ||
		decKey.RuleID != stage5bRuleID2 || decKey.PolicyRevision != 3 {
		t.Fatalf("expected key schedule_access_denied at 13:00 UTC, got %+v", decKey)
	}
	if store.IsTrackedWSConnActive("198.51.100.50", ProtocolOpenAIResponsesWS, "/v1/realtime", false, HashAPIKey(secret), true) {
		t.Fatal("expected WS closed when exiting key schedule window")
	}
	// Verify wsConnTracker closes active WS connection on schedule exit.
	tracker := newWSConnTracker()
	serverConn, clientConn := net.Pipe()
	defer clientConn.Close()
	tracked := tracker.trackWithMeta(HashAPIKey(secret), true, "198.51.100.50", ProtocolOpenAIResponsesWS, "/v1/realtime", false, nil, serverConn)
	defer tracked.Close()
	tracker.CloseIneligible(store.IsTrackedWSConnActive)
	var one [1]byte
	if _, err := clientConn.Read(one[:]); err == nil {
		t.Fatal("expected active WS connection closed on schedule exit")
	}

	// Monday 10:04 UTC -> outside global (10:00..10:03): global_schedule_denied takes precedence before key check.
	setNow(time.Date(2026, 6, 15, 10, 4, 0, 0, time.UTC))
	decGlobal := store.EvaluateRequest(makeStage5BRequest(context.Background(), "/v1/responses", secret, "198.51.100.50:1003", ""))
	if decGlobal.Allowed || decGlobal.StatusCode != http.StatusForbidden || decGlobal.ErrorCode != "global_schedule_denied" || decGlobal.RuleID != stage5bRuleID1 {
		t.Fatalf("expected global_schedule_denied at 19:00 UTC, got %+v", decGlobal)
	}
	if diag := store.Diagnostics(); diag.RejectedScheduleACL != 2 {
		t.Fatalf("RejectedScheduleACL = %d, want 2", diag.RejectedScheduleACL)
	}
}

func TestStage5BSE04TempIPBanThresholdExpiryExemptProxyLRUCapAndManagementExempt(t *testing.T) {
	t.Parallel()

	var clockMu sync.Mutex
	curNow := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curNow
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		curNow = curNow.Add(d)
		clockMu.Unlock()
	}

	validSecret := "sk-se04-valid"
	store := NewPolicyStore(
		nil,
		WithPolicyClock(getNow),
		WithPolicyFailClosedOnUnknown(true),
		WithTrustedProxies([]string{"10.0.0.0/8"}),
	)

	makeSnap := func(rev int64, ban *AnomalyIPBanSpec) PolicySnapshot {
		return PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-se04",
			Generation:     "gen-se04",
			Revision:       rev,
			GeneratedAtMs:  getNow().UnixMilli(),
			ExpiresAtMs:    getNow().Add(5 * time.Minute).UnixMilli(),
			GlobalAccess: &GlobalAccessLimits{
				AnomalyIPBan: ban,
			},
			Keys: []PolicyKeyEntry{{
				KeyID:     "key-se04",
				KeyDigest: HashAPIKey(validSecret),
				Lifecycle: KeyLifecycleActive,
			}},
		}
	}

	banCfg := &AnomalyIPBanSpec{
		RuleID:             stage5bRuleID4,
		Enabled:            true,
		FailureThreshold:   3,
		WindowSeconds:      60,
		BanDurationSeconds: 120,
		MaxTrackedIPs:      4096,
		ExemptCIDRs:        []string{"203.0.113.0/24"},
	}
	if err := store.Apply(makeSnap(1, banCfg)); err != nil {
		t.Fatalf("Apply SE-04 snapshot failed: %v", err)
	}

	// Build full ingress Handler to also verify Retry-After header and management/health exemption.
	gwUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer gwUpstream.Close()
	mgrUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"manager":true}`)
	}))
	defer mgrUpstream.Close()

	gwURL, err := url.Parse(gwUpstream.URL)
	if err != nil {
		t.Fatalf("parse gwUpstream URL: %v", err)
	}
	mgrURL, err := url.Parse(mgrUpstream.URL)
	if err != nil {
		t.Fatalf("parse mgrUpstream URL: %v", err)
	}
	handler := NewHandler(NewTransitionalClassifier(), mgrURL, gwURL, log.New(io.Discard, "", 0))
	handler.EnablePolicyStore(store)

	// 1. Direct client hits 3 invalid-key failures -> 3rd triggers 429 ip_temporarily_banned with Retry-After.
	clientAddr := "198.51.100.77:4321"
	for i := 1; i <= 2; i++ {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, makeStage5BRequest(context.Background(), "/v1/responses", "sk-bad", clientAddr, ""))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("invalid attempt %d status = %d, want 401", i, rec.Code)
		}
	}
	rec3 := httptest.NewRecorder()
	handler.ServeHTTP(rec3, makeStage5BRequest(context.Background(), "/v1/responses", "sk-bad", clientAddr, ""))
	if rec3.Code != http.StatusTooManyRequests {
		t.Fatalf("invalid attempt 3 status = %d, want 429, body=%s", rec3.Code, rec3.Body.String())
	}
	if ra := rec3.Header().Get("Retry-After"); ra != "120" {
		t.Fatalf("Retry-After = %q, want 120", ra)
	}
	var env policyErrorEnvelope
	if err := json.Unmarshal(rec3.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode error envelope: %v", err)
	}
	if env.Error.Code != "ip_temporarily_banned" || env.Error.RuleID != stage5bRuleID4 {
		t.Fatalf("unexpected ban envelope: %+v", env)
	}

	// 2. Subsequent valid-key request from banned IP is rejected before key auth, while /health & management routes stay accessible.
	advance(30 * time.Second)
	recBannedValid := httptest.NewRecorder()
	handler.ServeHTTP(recBannedValid, makeStage5BRequest(context.Background(), "/v1/responses", validSecret, clientAddr, ""))
	if recBannedValid.Code != http.StatusTooManyRequests || recBannedValid.Header().Get("Retry-After") != "90" {
		t.Fatalf("valid key while banned: status=%d retry-after=%q, want 429 / 90", recBannedValid.Code, recBannedValid.Header().Get("Retry-After"))
	}

	healthReq := httptest.NewRequest(http.MethodGet, "/health", nil)
	healthReq.RemoteAddr = clientAddr
	healthRec := httptest.NewRecorder()
	handler.ServeHTTP(healthRec, healthReq)
	if healthRec.Code != http.StatusOK {
		t.Fatalf("/health while banned status = %d, want 200", healthRec.Code)
	}
	mgrReq := httptest.NewRequest(http.MethodGet, FixedBootstrapDiscoveryPath, nil)
	mgrReq.RemoteAddr = clientAddr
	mgrRec := httptest.NewRecorder()
	handler.ServeHTTP(mgrRec, mgrReq)
	if mgrRec.Code != http.StatusOK {
		t.Fatalf("management route %s while banned status = %d, want 200", FixedBootstrapDiscoveryPath, mgrRec.Code)
	}

	// 3. Auto-expires after banDurationSeconds.
	advance(91 * time.Second)
	recAfterExpiry := httptest.NewRecorder()
	handler.ServeHTTP(recAfterExpiry, makeStage5BRequest(context.Background(), "/v1/responses", validSecret, clientAddr, ""))
	if recAfterExpiry.Code != http.StatusOK {
		t.Fatalf("valid key after ban expiry status = %d, want 200 body=%s", recAfterExpiry.Code, recAfterExpiry.Body.String())
	}

	// 4. Exempt CIDR never banned even after many invalid attempts.
	for i := range 6 {
		dec := store.EvaluateRequest(makeStage5BRequest(context.Background(), "/v1/responses", "sk-bad", "203.0.113.55:9000", ""))
		if dec.StatusCode != http.StatusUnauthorized || dec.ErrorCode != "client_key_unknown" {
			t.Fatalf("exempt CIDR attempt %d = %+v, want 401 client_key_unknown", i, dec)
		}
	}

	// 5. Trusted proxy with missing/malformed XFF (proxyUntrustedFallback) NEVER bans proxy IP.
	proxyAddr := "10.1.2.3:5000"
	for i := range 6 {
		reqNoXFF := makeStage5BRequest(context.Background(), "/v1/responses", "sk-bad", proxyAddr, "")
		dec := store.EvaluateRequest(reqNoXFF)
		if dec.StatusCode != http.StatusUnauthorized {
			t.Fatalf("proxy missing XFF attempt %d = %+v, want 401", i, dec)
		}
		reqBadXFF := makeStage5BRequest(context.Background(), "/v1/responses", "sk-bad", proxyAddr, "")
		reqBadXFF.Header.Set("X-Forwarded-For", "not-an-ip")
		decBad := store.EvaluateRequest(reqBadXFF)
		if decBad.StatusCode != http.StatusUnauthorized {
			t.Fatalf("proxy malformed XFF attempt %d = %+v, want 401", i, decBad)
		}
	}
	// Legitimate client behind same trusted proxy still succeeds.
	okViaProxy := makeStage5BRequest(context.Background(), "/v1/responses", validSecret, proxyAddr, "")
	okViaProxy.Header.Set("X-Forwarded-For", "198.51.100.88")
	if dec := store.EvaluateRequest(okViaProxy); !dec.Allowed {
		t.Fatalf("expected valid client via trusted proxy allowed, got %+v", dec)
	}

	// 6. Valid XFF through trusted proxy bans the real client IP (not the proxy IP).
	for i := 1; i <= 3; i++ {
		req := makeStage5BRequest(context.Background(), "/v1/responses", "sk-bad", proxyAddr, "")
		req.Header.Set("X-Forwarded-For", "198.51.100.99")
		dec := store.EvaluateRequest(req)
		if i < 3 && dec.StatusCode != http.StatusUnauthorized {
			t.Fatalf("valid XFF attempt %d = %+v, want 401", i, dec)
		}
		if i == 3 && (dec.StatusCode != http.StatusTooManyRequests || dec.ErrorCode != "ip_temporarily_banned") {
			t.Fatalf("valid XFF attempt 3 = %+v, want 429 ip_temporarily_banned", dec)
		}
	}
	// Different real client behind same proxy is unaffected.
	if dec := store.EvaluateRequest(okViaProxy); !dec.Allowed {
		t.Fatalf("other client behind trusted proxy was wrongly banned: %+v", dec)
	}

	// 7. Disabling AnomalyIPBan in Apply() immediately clears active bans.
	disabledCfg := *banCfg
	disabledCfg.Enabled = false
	if err := store.Apply(makeSnap(2, &disabledCfg)); err != nil {
		t.Fatalf("Apply disabled AnomalyIPBan failed: %v", err)
	}
	if diag := store.Diagnostics(); diag.TrackedBannedIPs != 0 {
		t.Fatalf("TrackedBannedIPs after disable = %d, want 0", diag.TrackedBannedIPs)
	}
	unbannedReq := makeStage5BRequest(context.Background(), "/v1/responses", validSecret, proxyAddr, "")
	unbannedReq.Header.Set("X-Forwarded-For", "198.51.100.99")
	if dec := store.EvaluateRequest(unbannedReq); !dec.Allowed {
		t.Fatalf("expected previously banned IP allowed after disable, got %+v", dec)
	}

	// 8. Re-enable and flood 6000 unique IPs -> TrackedBannedIPs stays strictly <= MaxTrackedIPs (4096).
	if err := store.Apply(makeSnap(3, banCfg)); err != nil {
		t.Fatalf("Apply re-enabled AnomalyIPBan failed: %v", err)
	}
	for i := range 6000 {
		ip := fmt.Sprintf("192.0.%d.%d:1234", (i/250)+1, (i%250)+1)
		_ = store.EvaluateRequest(makeStage5BRequest(context.Background(), "/v1/responses", "sk-bad", ip, ""))
	}
	diag := store.Diagnostics()
	if diag.TrackedBannedIPs <= 0 || diag.TrackedBannedIPs > int64(MaxAnomalyIPBanTrackedIPs) {
		t.Fatalf("TrackedBannedIPs = %d, want in (0, %d]", diag.TrackedBannedIPs, MaxAnomalyIPBanTrackedIPs)
	}
	if diag.RejectedTempIPBan < 3 {
		t.Fatalf("RejectedTempIPBan = %d, want >= 3", diag.RejectedTempIPBan)
	}
}

func TestStage5BTR07ConcurrentApplyStressNoDeadlock(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	secret := "sk-tr07-stress"
	store := NewPolicyStore(
		nil,
		WithPolicyClock(func() time.Time { return now }),
		WithPolicyFailClosedOnUnknown(true),
	)
	makeSnap := func(rev int64) PolicySnapshot {
		return PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-stress",
			Generation:     "gen-stress",
			Revision:       rev,
			GeneratedAtMs:  now.UnixMilli(),
			ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
			GlobalTraffic: &GlobalTrafficLimits{
				MaxConcurrentRequests: 2,
				QueueMaxDepth:         16,
				QueueTimeoutMs:        150,
			},
			Keys: []PolicyKeyEntry{{
				KeyID:     "key-stress",
				KeyDigest: HashAPIKey(secret),
				Lifecycle: KeyLifecycleActive,
				Traffic: &KeyTrafficLimits{
					PolicyID:          stage5bPolicyID,
					PolicyRevision:    rev,
					MaxConcurrent:     1,
					ConcurrencyRuleID: stage5bRuleID1,
					QueueMaxDepth:     8,
					QueueTimeoutMs:    150,
				},
			}},
		}
	}
	if err := store.Apply(makeSnap(1)); err != nil {
		t.Fatalf("Apply rev 1 failed: %v", err)
	}

	var admitted atomic.Int64
	var wg sync.WaitGroup
	// Concurrent Applier
	wg.Add(1)
	go func() {
		defer wg.Done()
		for rev := int64(2); rev <= 12; rev++ {
			if err := store.Apply(makeSnap(rev)); err != nil {
				t.Errorf("Apply rev %d failed: %v", rev, err)
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()

	// Concurrent request workers
	for i := range 12 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			body := []byte(`{"model":"gpt-6-astra","n":` + strconv.Itoa(idx) + `}`)
			req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+secret)
			req.RemoteAddr = fmt.Sprintf("198.51.100.%d:1234", idx+1)
			dec := store.EvaluateRequest(req)
			if dec.Allowed {
				admitted.Add(1)
				time.Sleep(10 * time.Millisecond)
				if dec.Release != nil {
					dec.Release()
				}
			}
		}(i)
	}
	wg.Wait()
	if admitted.Load() == 0 {
		t.Fatal("expected at least one request admitted under concurrent Apply + queue stress")
	}
	waitForQueuedCount(t, store, 0, time.Second)
}

func TestStage5BTR07GlobalIPModelQueuesAndValidation(t *testing.T) {
	t.Parallel()

	// Validation checks for queue config pairing & bounds.
	if err := ValidateGlobalTrafficLimits(GlobalTrafficLimits{MaxConcurrentRequests: 1, QueueMaxDepth: 4}); err == nil {
		t.Fatal("expected unpaired global QueueMaxDepth without QueueTimeoutMs to fail")
	}
	if err := ValidateGlobalTrafficLimits(GlobalTrafficLimits{QueueMaxDepth: 4, QueueTimeoutMs: 100}); err == nil {
		t.Fatal("expected global queue without concurrency limit to fail")
	}
	if err := validateKeyTrafficLimits("key-v", &KeyTrafficLimits{PolicyID: stage5bPolicyID, QueueMaxDepth: 4, QueueTimeoutMs: 100}); err == nil {
		t.Fatal("expected key queue without concurrency limit to fail")
	}
	if err := validateKeyTrafficLimits("key-v", &KeyTrafficLimits{
		PolicyID: stage5bPolicyID,
		ModelLimits: []ModelTrafficSpec{{
			Model:         "gpt-6-astra",
			RuleID:        stage5bRuleID1,
			MaxConcurrent: 1,
		}},
		QueueMaxDepth:  4,
		QueueTimeoutMs: 100,
	}); err != nil {
		t.Fatalf("expected key queue with model maxConcurrent to succeed, got %v", err)
	}

	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	secret := "sk-tr07-global-ip-model"
	store := NewPolicyStore(
		nil,
		WithPolicyClock(func() time.Time { return now }),
		WithPolicyFailClosedOnUnknown(true),
	)
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-gim",
		Generation:     "gen-gim",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		GlobalTraffic: &GlobalTrafficLimits{
			MaxConcurrentRequests: 2,
			IPMaxConcurrent:       1,
			QueueMaxDepth:         4,
			QueueTimeoutMs:        1000,
		},
		Keys: []PolicyKeyEntry{{
			KeyID:     "key-gim",
			KeyDigest: HashAPIKey(secret),
			Lifecycle: KeyLifecycleActive,
			Traffic: &KeyTrafficLimits{
				PolicyID:       stage5bPolicyID,
				PolicyRevision: 1,
				ModelLimits: []ModelTrafficSpec{{
					Model:         "gpt-6-astra",
					RuleID:        stage5bRuleID2,
					MaxConcurrent: 1,
				}},
				QueueMaxDepth:  4,
				QueueTimeoutMs: 1000,
			},
		}},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	// 1. Global per-IP concurrency queueing: same IP waits and wakes when holder releases.
	h1 := store.EvaluateRequest(makeStage5BRequest(context.Background(), "/v1/responses", secret, "198.51.100.61:1001", `{"model":"claude-opus-4-6"}`))
	if !h1.Allowed || h1.Release == nil {
		t.Fatalf("expected h1 allowed, got %+v", h1)
	}
	ipWaitCh := make(chan PolicyDecision, 1)
	go func() {
		ipWaitCh <- store.EvaluateRequest(makeStage5BRequest(context.Background(), "/v1/responses", secret, "198.51.100.61:1002", `{"model":"claude-opus-4-6"}`))
	}()
	waitForQueuedCount(t, store, 1, time.Second)
	h1.Release()
	ipDec := <-ipWaitCh
	if !ipDec.Allowed || ipDec.Release == nil {
		t.Fatalf("expected IP-queued waiter allowed after release, got %+v", ipDec)
	}
	ipDec.Release()

	// 2. Per-model concurrency queueing across two distinct IPs + body restored cleanly on dequeue.
	m1 := store.EvaluateRequest(makeStage5BRequest(context.Background(), "/v1/responses", secret, "198.51.100.62:1001", `{"model":"gpt-6-astra"}`))
	if !m1.Allowed || m1.Release == nil {
		t.Fatalf("expected m1 allowed, got %+v", m1)
	}
	modelReq2 := makeStage5BRequest(context.Background(), "/v1/responses", secret, "198.51.100.63:1001", `{"model":"gpt-6-astra"}`)
	modelWaitCh := make(chan PolicyDecision, 1)
	go func() {
		modelWaitCh <- store.EvaluateRequest(modelReq2)
	}()
	waitForQueuedCount(t, store, 1, time.Second)
	m1.Release()
	m2 := <-modelWaitCh
	if !m2.Allowed || m2.Release == nil {
		t.Fatalf("expected model-queued waiter allowed after release, got %+v", m2)
	}
	bodyAfter, err := io.ReadAll(modelReq2.Body)
	if err != nil || string(bodyAfter) != `{"model":"gpt-6-astra"}` {
		t.Fatalf("modelReq2 body after dequeue = %q (err=%v), want original JSON", string(bodyAfter), err)
	}
	m2.Release()
	waitForQueuedCount(t, store, 0, time.Second)
}

func TestStage5BRound1SecurityQueueAndIPBanEdgeCases(t *testing.T) {
	t.Parallel()

	t.Run("unsafe_special_ungoverned_path_cannot_bypass_schedule_or_ip_ban", func(t *testing.T) {
		t.Parallel()
		now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
		secret := "sk-unsafe-special-path"
		store := NewPolicyStore(nil, WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		if err := store.Apply(PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-safe-path",
			Generation:     "gen-safe-path",
			Revision:       1,
			GeneratedAtMs:  now.UnixMilli(),
			ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
			GlobalAccess: &GlobalAccessLimits{
				ScheduleAccess: &ScheduleAccessSpec{
					RuleID:   stage5bRuleID1,
					Mode:     ScheduleAccessModeDenylist,
					Timezone: "UTC",
					Windows:  []ScheduleWindowSpec{{Days: []int{0, 1, 2, 3, 4, 5, 6}, StartMinute: 0, EndMinute: 1440}},
				},
				AnomalyIPBan: &AnomalyIPBanSpec{
					RuleID:             stage5bRuleID2,
					Enabled:            true,
					FailureThreshold:   2,
					WindowSeconds:      60,
					BanDurationSeconds: 120,
				},
			},
			Keys: []PolicyKeyEntry{{
				KeyID:     "key-safe-path",
				KeyDigest: HashAPIKey(secret),
				Lifecycle: KeyLifecycleActive,
			}},
		}); err != nil {
			t.Fatalf("Apply failed: %v", err)
		}

		// Canonical special ungoverned paths MUST also enforce Schedule ACL and Temp IP Ban
		// (never exempted from schedule or anomaly IP ban controls).
		safeSpecial := makeStage5BRequest(context.Background(), "/v1/live/session", secret, "198.51.100.10:1234", "")
		if dec := store.EvaluateRequest(safeSpecial); dec.Allowed || dec.ErrorCode != "global_schedule_denied" {
			t.Fatalf("canonical /v1/live/session = %+v, want global_schedule_denied", dec)
		}
		// Non-normalized dot-segment traversal MUST NOT receive specialUngoverned exemption.
		traversalReq := makeStage5BRequest(context.Background(), "/v1/live/../v1/chat/completions", secret, "198.51.100.10:1234", "")
		if dec := store.EvaluateRequest(traversalReq); dec.Allowed || dec.StatusCode != http.StatusForbidden || dec.ErrorCode != "global_schedule_denied" {
			t.Fatalf("traversal path bypassed schedule ACL: %+v", dec)
		}

		// Encoded traversal MUST NOT receive exemption either.
		encodedReq := httptest.NewRequest(http.MethodPost, "/v1/live/chat", nil)
		encodedReq.RequestURI = "/v1/live/%2e%2e/chat/completions"
		encodedReq.Header.Set("Authorization", "Bearer "+secret)
		encodedReq.RemoteAddr = "198.51.100.10:1234"
		if dec := store.EvaluateRequest(encodedReq); dec.Allowed || dec.StatusCode != http.StatusForbidden || dec.ErrorCode != "global_schedule_denied" {
			t.Fatalf("encoded traversal bypassed schedule ACL: %+v", dec)
		}
	})

	t.Run("queue_anti_spin_global_cap_rejected_concurrency_and_deadline_tightening", func(t *testing.T) {
		t.Parallel()
		now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
		secret := "sk-queue-hardening"
		store := NewPolicyStore(nil, WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		makeSnap := func(rev int64, keyQDepth, keyQTimeout, globalQDepth, globalQTimeout int) PolicySnapshot {
			var gt *GlobalTrafficLimits
			if globalQDepth > 0 || globalQTimeout > 0 {
				gt = &GlobalTrafficLimits{
					MaxConcurrentRequests: 10,
					QueueMaxDepth:         globalQDepth,
					QueueTimeoutMs:        globalQTimeout,
				}
			}
			return PolicySnapshot{
				SchemaVersion:  PolicySnapshotSchemaVersion,
				InstallationID: "inst-qhard",
				Generation:     "gen-qhard",
				Revision:       rev,
				GeneratedAtMs:  now.UnixMilli(),
				ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
				GlobalTraffic:  gt,
				Keys: []PolicyKeyEntry{{
					KeyID:     "key-qhard",
					KeyDigest: HashAPIKey(secret),
					Lifecycle: KeyLifecycleActive,
					Traffic: &KeyTrafficLimits{
						PolicyID:          stage5bPolicyID,
						PolicyRevision:    rev,
						MaxConcurrent:     1,
						ConcurrencyRuleID: stage5bRuleID1,
						QueueMaxDepth:     keyQDepth,
						QueueTimeoutMs:    keyQTimeout,
					},
				}},
			}
		}
		// Per-key depth is 4, but global QueueMaxDepth caps total queued requests to 1.
		if err := store.Apply(makeSnap(1, 4, 2000, 1, 2000)); err != nil {
			t.Fatalf("Apply rev 1: %v", err)
		}
		holder := store.EvaluateRequest(makeStage5BRequest(context.Background(), "/v1/responses", secret, "198.51.100.11:1234", ""))
		if !holder.Allowed || holder.Release == nil {
			t.Fatalf("holder not allowed: %+v", holder)
		}

		// Enqueue 1 waiter (fills globalCap = 1).
		w1Done := make(chan PolicyDecision, 1)
		go func() {
			w1Done <- store.EvaluateRequest(makeStage5BRequest(context.Background(), "/v1/responses", secret, "198.51.100.11:1234", ""))
		}()
		waitForQueuedCount(t, store, 1, time.Second)

		// Even with colliding/bumping seq counters, 2nd waiter MUST hit queue_full due to globalCap=1 (no cap evasion or busy-spin).
		store.limiter.queue.wakeScope("unrelated-scope")
		w2 := store.EvaluateRequest(makeStage5BRequest(context.Background(), "/v1/responses", secret, "198.51.100.11:1234", ""))
		if w2.Allowed || w2.StatusCode != http.StatusTooManyRequests || w2.ErrorCode != "queue_full" {
			t.Fatalf("expected queue_full at globalCap=1, got %+v", w2)
		}
		// Tightening queueTimeoutMs via snapshot Apply must clamp w1's remaining deadline instead of waiting 2000ms.
		startTighten := time.Now()
		if err := store.Apply(makeSnap(2, 4, 60, 1, 60)); err != nil {
			t.Fatalf("Apply tightened timeout: %v", err)
		}
		decW1 := <-w1Done
		elapsed := time.Since(startTighten)
		if decW1.Allowed || decW1.ErrorCode != "queue_timeout" {
			t.Fatalf("expected w1 queue_timeout after tightening, got %+v", decW1)
		}
		if elapsed > 700*time.Millisecond {
			t.Fatalf("tightened queue deadline took too long: %v", elapsed)
		}
		// Queued denials (queue_full / queue_timeout) must NOT inflate RejectedConcurrency.
		if diag := store.Diagnostics(); diag.RejectedConcurrency != 0 {
			t.Fatalf("RejectedConcurrency = %d, want 0 while queue handled denials", diag.RejectedConcurrency)
		}
		holder.Release()

		// Disable queue and verify direct concurrency denial increments RejectedConcurrency exactly once.
		if err := store.Apply(makeSnap(3, 0, 0, 0, 0)); err != nil {
			t.Fatalf("Apply disabled queue: %v", err)
		}
		h2 := store.EvaluateRequest(makeStage5BRequest(context.Background(), "/v1/responses", secret, "198.51.100.11:1234", ""))
		if !h2.Allowed || h2.Release == nil {
			t.Fatalf("h2 not allowed: %+v", h2)
		}
		defer h2.Release()
		rej := store.EvaluateRequest(makeStage5BRequest(context.Background(), "/v1/responses", secret, "198.51.100.11:1234", ""))
		if rej.Allowed || rej.ErrorCode != "concurrency_limit_exceeded" {
			t.Fatalf("expected concurrency_limit_exceeded, got %+v", rej)
		}
		if diag := store.Diagnostics(); diag.RejectedConcurrency != 1 {
			t.Fatalf("RejectedConcurrency = %d, want 1", diag.RejectedConcurrency)
		}
	})

	t.Run("ip_ban_monotonic_reconcile_clock_skew_bind_scope_and_revoked_key", func(t *testing.T) {
		t.Parallel()
		base := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
		var curMu sync.Mutex
		cur := base
		getNow := func() time.Time {
			curMu.Lock()
			defer curMu.Unlock()
			return cur
		}
		setNow := func(ts time.Time) {
			curMu.Lock()
			cur = ts
			curMu.Unlock()
		}

		// 1. Direct monotonic reconcile & backward clock-skew check on ipBanTracker.
		tracker := newIPBanTracker()
		_, enabledCfg, err := validateAndCompileGlobalAnomalyIPBan(&AnomalyIPBanSpec{
			RuleID:             stage5bRuleID1,
			Enabled:            true,
			FailureThreshold:   2,
			WindowSeconds:      60,
			BanDurationSeconds: 120,
		})
		if err != nil {
			t.Fatalf("compileAnomalyIPBan: %v", err)
		}
		tracker.reconcile(enabledCfg, 2, 5, base)
		// Stale epoch (1 < 2) and stale revision (4 < 5) MUST NOT overwrite enabled config or regress epoch.
		tracker.reconcile(nil, 1, 99, base)
		tracker.reconcile(nil, 2, 4, base)
		if banned, _, _ := tracker.recordFailure("198.51.100.20", 2, base); banned {
			t.Fatal("first failure should not ban yet")
		}
		// Backward clock skew resets window instead of locking stale windowStart.
		if banned, _, _ := tracker.recordFailure("198.51.100.20", 2, base.Add(-10*time.Second)); banned {
			t.Fatal("backward clock skew should reset window rather than trigger ban")
		}
		if banned, _, _ := tracker.recordFailure("198.51.100.20", 2, base.Add(-5*time.Second)); !banned {
			t.Fatal("second failure in reset window should trigger ban")
		}
		// Newer revision disabling ban clears entries; stale rev 5 cannot re-enable.
		tracker.reconcile(nil, 2, 6, base)
		tracker.reconcile(enabledCfg, 2, 5, base)
		if tracker.trackedCount() != 0 {
			t.Fatalf("trackedCount = %d, want 0 after disable", tracker.trackedCount())
		}

		// 2. Revoked key triggers SE-04 ban and BindScope epoch change clears bans.
		revokedSecret := "sk-revoked-se04"
		store := NewPolicyStore(nil, WithPolicyClock(getNow), WithPolicyFailClosedOnUnknown(true))
		store.BindScope("inst-a", "gen-a")
		if err := store.Apply(PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-a",
			Generation:     "gen-a",
			Revision:       1,
			GeneratedAtMs:  base.UnixMilli(),
			ExpiresAtMs:    base.Add(5 * time.Minute).UnixMilli(),
			GlobalAccess: &GlobalAccessLimits{
				AnomalyIPBan: &AnomalyIPBanSpec{
					RuleID:             stage5bRuleID2,
					Enabled:            true,
					FailureThreshold:   2,
					WindowSeconds:      60,
					BanDurationSeconds: 120,
				},
			},
			Keys: []PolicyKeyEntry{{
				KeyID:     "key-revoked",
				KeyDigest: HashAPIKey(revokedSecret),
				Lifecycle: KeyLifecycleRevoked,
			}},
		}); err != nil {
			t.Fatalf("Apply revoked key snapshot: %v", err)
		}
		setNow(base.Add(time.Second))
		d1 := store.EvaluateRequest(makeStage5BRequest(context.Background(), "/v1/responses", revokedSecret, "198.51.100.33:9999", ""))
		if d1.StatusCode != http.StatusForbidden || d1.ErrorCode != "client_key_revoked" {
			t.Fatalf("revoked attempt 1 = %+v, want 403 client_key_revoked", d1)
		}
		d2 := store.EvaluateRequest(makeStage5BRequest(context.Background(), "/v1/responses", revokedSecret, "198.51.100.33:9999", ""))
		if d2.StatusCode != http.StatusTooManyRequests || d2.ErrorCode != "ip_temporarily_banned" {
			t.Fatalf("revoked attempt 2 = %+v, want 429 ip_temporarily_banned", d2)
		}
		if store.Diagnostics().TrackedBannedIPs != 1 {
			t.Fatalf("TrackedBannedIPs = %d, want 1", store.Diagnostics().TrackedBannedIPs)
		}
		// BindScope epoch change clears active bans immediately.
		store.BindScope("inst-b", "gen-b")
		if store.Diagnostics().TrackedBannedIPs != 0 {
			t.Fatalf("TrackedBannedIPs after BindScope = %d, want 0", store.Diagnostics().TrackedBannedIPs)
		}
	})

	t.Run("resolve_client_ip_with_meta_edge_cases", func(t *testing.T) {
		t.Parallel()
		trusted, err := ParseTrustedProxies([]string{"10.0.0.0/8"})
		if err != nil {
			t.Fatalf("ParseTrustedProxies: %v", err)
		}

		// IPv4-mapped IPv6 unmaps cleanly on direct client.
		reqMapped := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		reqMapped.RemoteAddr = "[::ffff:198.51.100.1]:5555"
		if ip, fallback := ResolveClientIPWithMeta(reqMapped, trusted); ip != "198.51.100.1" || fallback {
			t.Fatalf("IPv4-mapped IPv6 = (%q, %v), want (198.51.100.1, false)", ip, fallback)
		}

		// Proxy-only XFF falls back to proxy IP with fallback=true.
		reqProxyOnly := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		reqProxyOnly.RemoteAddr = "10.0.0.1:5555"
		reqProxyOnly.Header.Set("X-Forwarded-For", "10.0.0.2, 10.0.0.3")
		if ip, fallback := ResolveClientIPWithMeta(reqProxyOnly, trusted); ip != "10.0.0.2" || !fallback {
			t.Fatalf("proxy-only XFF = (%q, %v), want (10.0.0.2, true)", ip, fallback)
		}

		// Empty hop in XFF is malformed -> fallback=true.
		reqEmptyHop := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		reqEmptyHop.RemoteAddr = "10.0.0.1:5555"
		reqEmptyHop.Header.Set("X-Forwarded-For", "198.51.100.1, , 10.0.0.2")
		if ip, fallback := ResolveClientIPWithMeta(reqEmptyHop, trusted); ip != "10.0.0.2" || !fallback {
			t.Fatalf("empty hop XFF = (%q, %v), want (10.0.0.2, true)", ip, fallback)
		}

		// Multiple X-Real-IP headers -> fallback=true.
		reqMultiReal := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		reqMultiReal.RemoteAddr = "10.0.0.1:5555"
		reqMultiReal.Header.Add("X-Real-IP", "198.51.100.2")
		reqMultiReal.Header.Add("X-Real-IP", "198.51.100.3")
		if ip, fallback := ResolveClientIPWithMeta(reqMultiReal, trusted); ip != "10.0.0.1" || !fallback {
			t.Fatalf("multiple X-Real-IP = (%q, %v), want (10.0.0.1, true)", ip, fallback)
		}

		// Single X-Real-IP carrying a trusted proxy IP -> fallback=true.
		reqProxyReal := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		reqProxyReal.RemoteAddr = "10.0.0.1:5555"
		reqProxyReal.Header.Set("X-Real-IP", "10.9.9.9")
		if ip, fallback := ResolveClientIPWithMeta(reqProxyReal, trusted); ip != "10.9.9.9" || !fallback {
			t.Fatalf("trusted proxy X-Real-IP = (%q, %v), want (10.9.9.9, true)", ip, fallback)
		}
	})

	t.Run("ip_ban_two_tier_lru_protects_active_bans_from_unbanned_churn", func(t *testing.T) {
		t.Parallel()
		base := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
		tracker := newIPBanTracker()
		_, cfg, err := validateAndCompileGlobalAnomalyIPBan(&AnomalyIPBanSpec{
			RuleID:             stage5bRuleID1,
			Enabled:            true,
			FailureThreshold:   3,
			WindowSeconds:      60,
			BanDurationSeconds: 300,
			MaxTrackedIPs:      64,
		})
		if err != nil {
			t.Fatalf("compile anomaly ban: %v", err)
		}
		tracker.reconcile(cfg, 1, 1, base)

		// Ban attacker IP after 3 failures.
		for i := range 3 {
			banned, _, _ := tracker.recordFailure("198.51.100.99", 1, base.Add(time.Duration(i)*time.Second))
			if i == 2 && !banned {
				t.Fatal("attacker IP should be banned on 3rd failure")
			}
		}
		// Flood 200 distinct unbanned single-failure IPs (>> MaxTrackedIPs=64).
		for i := range 200 {
			ip := fmt.Sprintf("203.0.113.%d", i%250)
			if i >= 250 {
				ip = fmt.Sprintf("198.18.0.%d", i%250)
			}
			tracker.recordFailure(ip, 1, base.Add(5*time.Second))
		}
		if tracker.trackedCount() > 64 {
			t.Fatalf("trackedCount = %d, exceeds max 64", tracker.trackedCount())
		}
		if banned, _, _ := tracker.checkBanned("198.51.100.99", 1, base.Add(10*time.Second)); !banned {
			t.Fatal("active ban was evicted by unbanned single-failure IP churn")
		}
	})

	t.Run("backslash_and_control_chars_rejected_and_default_queue_merges_with_snapshot_concurrency", func(t *testing.T) {
		t.Parallel()
		reqBackslash := httptest.NewRequest(http.MethodPost, "/v1/live/session", nil)
		reqBackslash.RequestURI = `/v1/live\..\v1/chat/completions`
		if isSafeSpecialUngovernedRequest(reqBackslash) {
			t.Fatal("backslash traversal must not qualify as safe special ungoverned request")
		}
		reqCtrl := httptest.NewRequest(http.MethodPost, "/v1/live/session", nil)
		reqCtrl.RequestURI = "/v1/live/session\x07"
		if isSafeSpecialUngovernedRequest(reqCtrl) {
			t.Fatal("control character in RequestURI must not qualify as safe special ungoverned request")
		}

		def := sanitizeGlobalTrafficLimits(GlobalTrafficLimits{
			QueueMaxDepth:  16,
			QueueTimeoutMs: 2500,
		})
		merged := mergeGlobalTrafficLimits(def, &GlobalTrafficLimits{MaxConcurrentRequests: 4})
		if merged.QueueMaxDepth != 16 || merged.QueueTimeoutMs != 2500 {
			t.Fatalf("merged queue = (%d, %d), want (16, 2500)", merged.QueueMaxDepth, merged.QueueTimeoutMs)
		}
		noSnap := mergeGlobalTrafficLimits(def, nil)
		if noSnap.QueueMaxDepth != 0 || noSnap.QueueTimeoutMs != 0 {
			t.Fatalf("no-snapshot queue without concurrency = (%d, %d), want (0, 0)", noSnap.QueueMaxDepth, noSnap.QueueTimeoutMs)
		}
	})
}
