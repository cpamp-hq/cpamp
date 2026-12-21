package ingress

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestStage4SoftQuotaCoverageAndTimeDrivenRecovery(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_200_000_000)
	var mu sync.Mutex
	curNow := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	keyTimed := "sk-soft-timed"
	keyCov := "sk-soft-cov"
	keyModel := "sk-soft-model"
	keyPool := "sk-soft-pool"

	store := NewPolicyStore(nil, WithPolicyClock(curNow), WithPolicyFailClosedOnUnknown(true))

	// Invalid soft hold configurations fail closed on Apply.
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-soft-bad",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{{
			KeyID:     "key-bad-soft",
			KeyDigest: HashAPIKey(keyTimed),
			Lifecycle: KeyLifecycleActive,
			SoftQuota: &KeySoftQuotaSpec{
				PolicyID:       testPolicyID1,
				PolicyRevision: 1,
				Holds: []SoftQuotaHoldSpec{{
					RuleID:         testRuleID1,
					Metric:         QuotaMetricToken,
					State:          SoftQuotaStateCoverageBlocked,
					CoverageStatus: CoverageStatusIncomplete,
					ResumesAtMs:    now.Add(time.Minute).UnixMilli(), // forbidden on coverage_blocked
				}},
			},
		}},
	}); err == nil {
		t.Fatal("expected coverage_blocked with non-zero resumesAtMs to be rejected")
	}

	resumesAt := now.Add(30 * time.Second).UnixMilli()
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-soft",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Pools: []PolicySnapshotSharedPool{{
			PoolID:       testPoolID1,
			PoolRevision: 4,
			SoftQuota: []SoftQuotaHoldSpec{{
				RuleID:         testRuleID4,
				Metric:         QuotaMetricToken,
				State:          SoftQuotaStateBlocked,
				CoverageStatus: CoverageStatusComplete,
				WindowStartMs:  now.UnixMilli(),
				WindowEndMs:    resumesAt,
				Limit:          1000,
				Used:           1200,
				ResumesAtMs:    resumesAt,
				Reason:         "shared pool token ceiling reached",
			}},
		}},
		Keys: []PolicyKeyEntry{
			{
				KeyID:     "key-soft-timed",
				KeyDigest: HashAPIKey(keyTimed),
				Lifecycle: KeyLifecycleActive,
				Traffic: &KeyTrafficLimits{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					RPM:            60,
					Burst:          1,
				},
				SoftQuota: &KeySoftQuotaSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 5,
					Holds: []SoftQuotaHoldSpec{{
						RuleID:         testRuleID1,
						Metric:         QuotaMetricToken,
						State:          SoftQuotaStateBlocked,
						CoverageStatus: CoverageStatusComplete,
						WindowStartMs:  now.UnixMilli(),
						WindowEndMs:    resumesAt,
						Limit:          500,
						Used:           550,
						ResumesAtMs:    resumesAt,
						Reason:         "spend ceiling reached",
					}},
				},
			},
			{
				KeyID:     "key-soft-cov",
				KeyDigest: HashAPIKey(keyCov),
				Lifecycle: KeyLifecycleActive,
				SoftQuota: &KeySoftQuotaSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 6,
					Holds: []SoftQuotaHoldSpec{{
						RuleID:         testRuleID2,
						Metric:         QuotaMetricToken,
						State:          SoftQuotaStateCoverageBlocked,
						CoverageStatus: CoverageStatusIncomplete,
						Reason:         "usage collector gap",
					}},
				},
			},
			{
				KeyID:     "key-soft-model",
				KeyDigest: HashAPIKey(keyModel),
				Lifecycle: KeyLifecycleActive,
				SoftQuota: &KeySoftQuotaSpec{
					PolicyID:       testPolicyID2,
					PolicyRevision: 7,
					Holds: []SoftQuotaHoldSpec{{
						RuleID:         testRuleID3,
						Metric:         QuotaMetricToken,
						State:          SoftQuotaStateBlocked,
						CoverageStatus: CoverageStatusIncomplete,
						ModelSelector:  "GPT-4O (high)",
						Limit:          100,
						Used:           100,
					}},
				},
			},
			{
				KeyID:     "key-soft-pool",
				KeyDigest: HashAPIKey(keyPool),
				Lifecycle: KeyLifecycleActive,
				PoolIDs:   []string{testPoolID1},
			},
		},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	postChat := func(key, model string) PolicyDecision {
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(fmt.Sprintf(`{"model":%q}`, model)))
		r.Header.Set("Authorization", "Bearer "+key)
		return store.EvaluateRequest(r)
	}

	// 1. keyTimed blocked with 429 soft_quota_exceeded + Retry-After=30, and DOES NOT consume its RPM burst (1)!
	dTimed := postChat(keyTimed, "gpt-4o")
	if dTimed.Allowed || dTimed.StatusCode != http.StatusTooManyRequests || dTimed.ErrorCode != "soft_quota_exceeded" || dTimed.RetryAfterSeconds != 30 {
		t.Fatalf("timed soft hold = %+v, want 429 soft_quota_exceeded RetryAfter=30", dTimed)
	}

	// 2. keyPool blocked with 429 shared_pool_quota_exceeded + PoolID!
	dPool := postChat(keyPool, "gpt-4o")
	if dPool.Allowed || dPool.StatusCode != http.StatusTooManyRequests || dPool.ErrorCode != "shared_pool_quota_exceeded" || dPool.PoolID != testPoolID1 || dPool.RetryAfterSeconds != 30 {
		t.Fatalf("pool soft hold = %+v, want 429 shared_pool_quota_exceeded PoolID=%s", dPool, testPoolID1)
	}

	// 3. keyCov blocked with 503 quota_coverage_unavailable.
	dCov := postChat(keyCov, "gpt-4o")
	if dCov.Allowed || dCov.StatusCode != http.StatusServiceUnavailable || dCov.ErrorCode != "quota_coverage_unavailable" {
		t.Fatalf("coverage hold = %+v, want 503 quota_coverage_unavailable", dCov)
	}

	// 4. keyModel skips GET /v1/models and claude-sonnet, blocks canonicalized gpt-4o, fails closed on unknown path.
	rCatalog := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	rCatalog.Header.Set("Authorization", "Bearer "+keyModel)
	if dec := store.EvaluateRequest(rCatalog); !dec.Allowed {
		t.Fatalf("catalog list under model-scoped soft hold = %+v, want allowed", dec)
	}
	if dec := postChat(keyModel, "claude-sonnet"); !dec.Allowed {
		t.Fatalf("other model under model-scoped soft hold = %+v, want allowed", dec)
	}
	if dec := postChat(keyModel, "models/gpt-4o (high)"); dec.Allowed || dec.ErrorCode != "soft_quota_exceeded" || dec.RequestedModel != "gpt-4o" {
		t.Fatalf("matching canonicalized model = %+v, want soft_quota_exceeded gpt-4o", dec)
	}
	rUnknown := httptest.NewRequest(http.MethodPost, "/v1/unknown", strings.NewReader(`{"model":"gpt-4o"}`))
	rUnknown.Header.Set("Authorization", "Bearer "+keyModel)
	if dec := store.EvaluateRequest(rUnknown); dec.Allowed || dec.ErrorCode != "model_acl_protocol_unsupported" {
		t.Fatalf("unknown path under model-scoped soft hold = %+v, want model_acl_protocol_unsupported", dec)
	}

	// 5. Advancing past resumesAt WITHOUT a refreshed snapshot keeps soft holds
	// blocked (429, Retry-After: 1), preserves keyTimed's RPM burst, and triggers
	// an asynchronous refresh wakeup; recovery takes effect once Manager publishes
	// a refreshed snapshot with the holds cleared.
	advance(31 * time.Second)
	if dec := postChat(keyTimed, "gpt-4o"); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests || dec.ErrorCode != "soft_quota_exceeded" || dec.RetryAfterSeconds != 1 {
		t.Fatalf("keyTimed after resumesAt without refreshed snapshot = %+v, want 429 soft_quota_exceeded RetryAfter=1", dec)
	}
	select {
	case <-store.refreshTriggerCh:
	default:
		t.Fatal("expected elapsed resumesAt soft hold to trigger refresh wakeup")
	}
	if dec := postChat(keyPool, "gpt-4o"); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests || dec.ErrorCode != "shared_pool_quota_exceeded" || dec.RetryAfterSeconds != 1 {
		t.Fatalf("keyPool after resumesAt without refreshed snapshot = %+v, want 429 shared_pool_quota_exceeded RetryAfter=1", dec)
	}
	// Coverage hold remains 503 across time advance.
	if dec := postChat(keyCov, "gpt-4o"); dec.Allowed || dec.ErrorCode != "quota_coverage_unavailable" {
		t.Fatalf("coverage hold after time advance = %+v, want 503", dec)
	}

	// Apply refreshed snapshot with elapsed timed/pool holds cleared.
	cur := curNow()
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-soft",
		Revision:       2,
		GeneratedAtMs:  cur.UnixMilli(),
		ExpiresAtMs:    cur.Add(5 * time.Minute).UnixMilli(),
		Pools: []PolicySnapshotSharedPool{{
			PoolID:       testPoolID1,
			PoolRevision: 5,
		}},
		Keys: []PolicyKeyEntry{
			{
				KeyID:     "key-soft-timed",
				KeyDigest: HashAPIKey(keyTimed),
				Lifecycle: KeyLifecycleActive,
				Traffic: &KeyTrafficLimits{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					RPM:            60,
					Burst:          1,
				},
			},
			{
				KeyID:     "key-soft-cov",
				KeyDigest: HashAPIKey(keyCov),
				Lifecycle: KeyLifecycleActive,
				SoftQuota: &KeySoftQuotaSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 6,
					Holds: []SoftQuotaHoldSpec{{
						RuleID:         testRuleID2,
						Metric:         QuotaMetricToken,
						State:          SoftQuotaStateCoverageBlocked,
						CoverageStatus: CoverageStatusIncomplete,
						Reason:         "usage collector gap",
					}},
				},
			},
			{
				KeyID:     "key-soft-pool",
				KeyDigest: HashAPIKey(keyPool),
				Lifecycle: KeyLifecycleActive,
				PoolIDs:   []string{testPoolID1},
			},
		},
	}); err != nil {
		t.Fatalf("Apply rev2 cleared holds failed: %v", err)
	}
	if dec := postChat(keyTimed, "gpt-4o"); !dec.Allowed {
		t.Fatalf("keyTimed after cleared snapshot = %+v, want allowed (with preserved RPM burst)", dec)
	} else {
		dec.Release()
	}
	if dec := postChat(keyPool, "gpt-4o"); !dec.Allowed {
		t.Fatalf("keyPool after cleared snapshot = %+v, want allowed", dec)
	}
	if dec := postChat(keyCov, "gpt-4o"); dec.Allowed || dec.ErrorCode != "quota_coverage_unavailable" {
		t.Fatalf("coverage hold after rev2 = %+v, want 503", dec)
	}
	if diag := store.Diagnostics(); diag.RejectedSoftQuota < 5 || diag.RejectedSoftCoverage < 3 || diag.RejectedSharedPoolQuota < 2 {
		t.Fatalf("soft diagnostics mismatch: %+v", diag)
	}
}

func TestStage4LifetimeFirstUseAndStage3StateUpgrade(t *testing.T) {
	t.Parallel()

	stateDir := filepath.Join(t.TempDir(), "ingress-state")
	now := time.UnixMilli(1_700_300_000_000)
	var mu sync.Mutex
	curNow := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	// Pre-populate Stage 3 v1 quota-state.json (entries lack scopeType & scopeId) + matching policy meta.
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatalf("mkdir stateDir: %v", err)
	}
	v1Meta := durablePolicyMetaFile{
		SchemaVersion:       durablePolicyMetaSchemaVersion,
		InstallationID:      "inst-life",
		Generation:          "gen-life",
		RestoreEpoch:        1,
		LastAppliedRevision: 1,
		UpdatedAtMs:         now.UnixMilli(),
	}
	v1MetaBytes, _ := json.Marshal(v1Meta)
	if err := os.WriteFile(filepath.Join(stateDir, durablePolicyMetaFileName), append(v1MetaBytes, '\n'), 0o600); err != nil {
		t.Fatalf("write meta: %v", err)
	}
	v1State := durableQuotaStateFile{
		SchemaVersion:       durableQuotaStateSchemaVersion,
		InstallationID:      "inst-life",
		Generation:          "gen-life",
		RestoreEpoch:        1,
		LastAppliedRevision: 1,
		UpdatedAtMs:         now.UnixMilli(),
		Entries: []durableQuotaCounterRecord{{
			KeyID:         "key-upgraded",
			PolicyID:      testPolicyID1,
			RuleID:        testRuleID1,
			Kind:          QuotaWindowKindFixed,
			WindowStartMs: now.UnixMilli() - 10_000,
			WindowEndMs:   now.UnixMilli() + 50_000,
			Count:         2,
		}},
	}
	v1StateBytes, _ := json.Marshal(v1State)
	if err := os.WriteFile(filepath.Join(stateDir, durableQuotaStateFileName), append(v1StateBytes, '\n'), 0o600); err != nil {
		t.Fatalf("write v1 state: %v", err)
	}

	keyUpgraded := "sk-v1-upgrade"
	keyLife := "sk-lifetime-firstuse"
	snap := PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-life",
		Generation:     "gen-life",
		Revision:       2,
		RestoreEpoch:   1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{
			{
				KeyID:     "key-upgraded",
				KeyDigest: HashAPIKey(keyUpgraded),
				Lifecycle: KeyLifecycleActive,
				RequestQuota: &KeyRequestQuotaSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					Rules: []KeyRequestQuotaRule{{
						RuleID:      testRuleID1,
						Enforcement: QuotaEnforcementHard,
						Durability:  QuotaDurabilityCrashDurable,
						Limit:       2,
						Window: QuotaWindowSpec{
							Kind:       QuotaWindowKindFixed,
							AnchorMs:   now.UnixMilli() - 10_000,
							DurationMs: 60_000,
						},
					}},
				},
			},
			{
				KeyID:     "key-life",
				KeyDigest: HashAPIKey(keyLife),
				Lifecycle: KeyLifecycleActive,
				RequestQuota: &KeyRequestQuotaSpec{
					PolicyID:       testPolicyID2,
					PolicyRevision: 1,
					Rules: []KeyRequestQuotaRule{
						{
							RuleID:      testRuleID2,
							Enforcement: QuotaEnforcementHard,
							Durability:  QuotaDurabilityCrashDurable,
							Limit:       5,
							Window:      QuotaWindowSpec{Kind: QuotaWindowKindLifetime},
						},
						{
							RuleID:      testRuleID3,
							Enforcement: QuotaEnforcementHard,
							Durability:  QuotaDurabilityCrashDurable,
							Limit:       2,
							Window: QuotaWindowSpec{
								Kind:       QuotaWindowKindFirstUse,
								DurationMs: 60_000,
							},
						},
					},
				},
			},
		},
	}

	store1 := NewPolicyStore(nil, WithPolicyClock(curNow), WithDurableStateDir(stateDir), WithPolicyFailClosedOnUnknown(true))
	if err := store1.Apply(snap); err != nil {
		t.Fatalf("store1.Apply failed: %v", err)
	}

	post := func(st *PolicyStore, key string) PolicyDecision {
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o"}`))
		r.Header.Set("Authorization", "Bearer "+key)
		return st.EvaluateRequest(r)
	}

	// Stage 3 v1 migrated entry already has 2/2 count -> rejected immediately!
	if dec := post(store1, keyUpgraded); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests || dec.ErrorCode != "quota_exceeded" {
		t.Fatalf("migrated Stage 3 entry = %+v, want 429 quota_exceeded", dec)
	}

	// keyLife: 2 requests succeed inside first_use [t0, t0+60s), 3rd hits first_use limit with Retry-After=50!
	t0 := now.UnixMilli()
	if dec := post(store1, keyLife); !dec.Allowed {
		t.Fatalf("keyLife #1 = %+v, want allowed", dec)
	}
	advance(10 * time.Second)
	if dec := post(store1, keyLife); !dec.Allowed {
		t.Fatalf("keyLife #2 = %+v, want allowed", dec)
	}
	decFU := post(store1, keyLife)
	if decFU.Allowed || decFU.ErrorCode != "quota_exceeded" || decFU.RuleID != testRuleID3 || decFU.RetryAfterSeconds != 50 ||
		decFU.WindowStartMs != t0 || decFU.WindowEndMs != t0+60_000 {
		t.Fatalf("first_use limit = %+v, want quota_exceeded RetryAfter=50 [%d,%d)", decFU, t0, t0+60_000)
	}
	_ = store1.Close()

	// Restart into store2 at t0 + 70s (first_use rolled to [t0+60s, t0+120s), lifetime persists at 2/5!).
	advance(60 * time.Second) // now = t0 + 70s
	store2 := NewPolicyStore(nil, WithPolicyClock(curNow), WithDurableStateDir(stateDir), WithPolicyFailClosedOnUnknown(true))
	defer store2.Close()
	snap.Revision = 3
	snap.GeneratedAtMs = curNow().UnixMilli()
	snap.ExpiresAtMs = curNow().Add(5 * time.Minute).UnixMilli()
	if err := store2.Apply(snap); err != nil {
		t.Fatalf("store2.Apply failed: %v", err)
	}

	// 2 requests allowed in cycle 2 [t0+60s, t0+120s) -> lifetime reaches 4/5.
	for i := range 2 {
		if dec := post(store2, keyLife); !dec.Allowed {
			t.Fatalf("cycle 2 req #%d = %+v, want allowed", i+1, dec)
		}
	}
	// Advance to cycle 3 [t0+120s, t0+180s) -> 1 request allowed (lifetime=5/5), next hits lifetime limit (Retry-After=0!).
	advance(60 * time.Second)
	if dec := post(store2, keyLife); !dec.Allowed {
		t.Fatalf("cycle 3 req #1 = %+v, want allowed (5/5 lifetime)", dec)
	}
	decLife := post(store2, keyLife)
	if decLife.Allowed || decLife.ErrorCode != "quota_exceeded" || decLife.RuleID != testRuleID2 || decLife.RetryAfterSeconds != 0 {
		t.Fatalf("lifetime limit = %+v, want quota_exceeded rule=%s RetryAfter=0", decLife, testRuleID2)
	}
}

func TestStage4JointAtomicPersonalAndSharedPoolQuotasAndConcurrency(t *testing.T) {
	t.Parallel()

	stateDir := filepath.Join(t.TempDir(), "ingress-state")
	now := time.UnixMilli(1_700_300_000_000)
	key1 := "sk-pool-key-1"
	key2 := "sk-pool-key-2"

	store := NewPolicyStore(nil, WithPolicyClock(func() time.Time { return now }), WithDurableStateDir(stateDir), WithPolicyFailClosedOnUnknown(true))
	defer store.Close()

	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-pools",
		Generation:     "gen-pools",
		Revision:       1,
		RestoreEpoch:   1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Pools: []PolicySnapshotSharedPool{
			{
				PoolID:       testPoolID1,
				PoolRevision: 10,
				RequestQuota: []KeyRequestQuotaRule{{
					RuleID:      testRuleID1,
					Enforcement: QuotaEnforcementHard,
					Durability:  QuotaDurabilityCrashDurable,
					Limit:       10,
					Window:      QuotaWindowSpec{Kind: QuotaWindowKindLifetime},
				}},
			},
			{
				PoolID:       testPoolID2,
				PoolRevision: 20,
				RequestQuota: []KeyRequestQuotaRule{{
					RuleID:        testRuleID2,
					Enforcement:   QuotaEnforcementHard,
					Durability:    QuotaDurabilityRuntimeLocal,
					ModelSelector: "gpt-4o",
					Limit:         2,
					Window:        QuotaWindowSpec{Kind: QuotaWindowKindRolling, DurationMs: 60_000},
				}},
			},
		},
		Keys: []PolicyKeyEntry{
			{
				KeyID:     "key-pool-1",
				KeyDigest: HashAPIKey(key1),
				Lifecycle: KeyLifecycleActive,
				PoolIDs:   []string{testPoolID1, testPoolID2},
				RequestQuota: &KeyRequestQuotaSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 5,
					Rules: []KeyRequestQuotaRule{{
						RuleID:      testRuleID3,
						Enforcement: QuotaEnforcementHard,
						Durability:  QuotaDurabilityCrashDurable,
						Limit:       5,
						Window:      QuotaWindowSpec{Kind: QuotaWindowKindLifetime},
					}},
				},
			},
			{
				KeyID:     "key-pool-2",
				KeyDigest: HashAPIKey(key2),
				Lifecycle: KeyLifecycleActive,
				PoolIDs:   []string{testPoolID1, testPoolID2},
			},
		},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	post := func(key, model string) PolicyDecision {
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(fmt.Sprintf(`{"model":%q}`, model)))
		r.Header.Set("Authorization", "Bearer "+key)
		return store.EvaluateRequest(r)
	}

	// Exhaust pool2 gpt-4o limit (2) using key2 (pool1=2/10, pool2[gpt-4o]=2/2, key1 personal=0/5).
	for i := range 2 {
		if dec := post(key2, "gpt-4o"); !dec.Allowed {
			t.Fatalf("key2 gpt-4o #%d failed: %+v", i+1, dec)
		}
	}

	// Now key1 requests gpt-4o -> fails on pool2 (429 shared_pool_quota_exceeded, PoolID=testPoolID2).
	// Joint atomicity guarantees BOTH pool1 (remains 2/10) AND key1 personal (remains 0/5) are untouched!
	decDenied := post(key1, "gpt-4o")
	if decDenied.Allowed || decDenied.StatusCode != http.StatusTooManyRequests || decDenied.ErrorCode != "shared_pool_quota_exceeded" || decDenied.PoolID != testPoolID2 || decDenied.RuleID != testRuleID2 {
		t.Fatalf("pool2 exhaustion on key1 = %+v, want shared_pool_quota_exceeded pool2", decDenied)
	}

	// Verify key1 personal limit (5) still allows 5 full requests on claude-sonnet (pool2 gpt-4o skipped -> pool1 reaches 7/10)!
	for i := range 5 {
		if dec := post(key1, "claude-sonnet"); !dec.Allowed {
			t.Fatalf("key1 claude-sonnet #%d failed: %+v (expected 0 partial burn on earlier pool2 denial)", i+1, dec)
		}
	}
	// 6th request on key1 hits key1 personal limit (5/5) without burning pool1 (remains 7/10)!
	if dec := post(key1, "claude-sonnet"); dec.Allowed || dec.ErrorCode != "quota_exceeded" || dec.PoolID != "" {
		t.Fatalf("key1 personal exhaustion = %+v, want personal quota_exceeded", dec)
	}

	// Now key2 fires 20 concurrent requests on claude-sonnet: pool1 has 3/10 left -> EXACTLY 3 must succeed, 17 rejected!
	var allowedCount, rejectedPoolCount atomic.Int64
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			dec := post(key2, "claude-sonnet")
			if dec.Allowed {
				allowedCount.Add(1)
				return
			}
			if dec.ErrorCode == "shared_pool_quota_exceeded" && dec.PoolID == testPoolID1 {
				rejectedPoolCount.Add(1)
			}
		}()
	}
	wg.Wait()
	if allowedCount.Load() != 3 || rejectedPoolCount.Load() != 17 {
		t.Fatalf("concurrent pool1 results: allowed=%d rejectedPool1=%d, want 3 / 17", allowedCount.Load(), rejectedPoolCount.Load())
	}
	if diag := store.Diagnostics(); diag.RejectedSharedPoolQuota != 18 || diag.RejectedQuota != 19 {
		t.Fatalf("shared pool diagnostics = %+v, want RejectedSharedPoolQuota=18 RejectedQuota=19", diag)
	}
}

func TestStage4SoftQuotaBlockedWithUnknownAndUnavailableCoverage(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_400_000_000)
	var mu sync.Mutex
	curNow := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	keyUnknownCov := "sk-soft-blocked-unknown-cov"
	keyUnavailCovPool := "sk-soft-blocked-unavail-pool"
	store := NewPolicyStore(nil, WithPolicyClock(curNow), WithPolicyFailClosedOnUnknown(true))

	// Validation invariants: non-complete blocked holds require used >= limit and resumesAtMs == 0.
	for _, tc := range []struct {
		name   string
		cov    string
		used   int64
		resume int64
	}{
		{"unknown with used < limit", CoverageStatusUnknown, 99, 0},
		{"unavailable with non-zero resumesAtMs", CoverageStatusUnavailable, 100, now.Add(time.Minute).UnixMilli()},
	} {
		if err := store.Apply(PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-soft-noncomplete-bad",
			Revision:       1,
			GeneratedAtMs:  now.UnixMilli(),
			ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
			Keys: []PolicyKeyEntry{{
				KeyID:     "key-bad",
				KeyDigest: HashAPIKey(keyUnknownCov),
				Lifecycle: KeyLifecycleActive,
				SoftQuota: &KeySoftQuotaSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					Holds: []SoftQuotaHoldSpec{{
						RuleID:         testRuleID1,
						Metric:         QuotaMetricToken,
						State:          SoftQuotaStateBlocked,
						CoverageStatus: tc.cov,
						Limit:          100,
						Used:           tc.used,
						ResumesAtMs:    tc.resume,
					}},
				},
			}},
		}); err == nil {
			t.Fatalf("expected invalid %s to fail Apply", tc.name)
		}
	}

	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-soft-noncomplete",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Pools: []PolicySnapshotSharedPool{{
			PoolID:       testPoolID1,
			PoolRevision: 9,
			SoftQuota: []SoftQuotaHoldSpec{{
				RuleID:         testRuleID2,
				Metric:         QuotaMetricToken,
				State:          SoftQuotaStateBlocked,
				CoverageStatus: CoverageStatusUnavailable,
				WindowStartMs:  now.UnixMilli(),
				WindowEndMs:    now.Add(5 * time.Minute).UnixMilli(),
				Limit:          1000,
				Used:           1000,
				ResumesAtMs:    0,
				Reason:         "lower-bound exceeded while collector unavailable",
			}},
		}},
		Keys: []PolicyKeyEntry{
			{
				KeyID:     "key-unknown-cov",
				KeyDigest: HashAPIKey(keyUnknownCov),
				Lifecycle: KeyLifecycleActive,
				SoftQuota: &KeySoftQuotaSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 3,
					Holds: []SoftQuotaHoldSpec{{
						RuleID:         testRuleID1,
						Metric:         QuotaMetricToken,
						State:          SoftQuotaStateBlocked,
						CoverageStatus: CoverageStatusUnknown,
						WindowStartMs:  now.UnixMilli(),
						WindowEndMs:    now.Add(5 * time.Minute).UnixMilli(),
						Limit:          500,
						Used:           650,
						ResumesAtMs:    0,
						Reason:         "lower-bound exceeded while collector warming",
					}},
				},
			},
			{
				KeyID:     "key-unavail-cov-pool",
				KeyDigest: HashAPIKey(keyUnavailCovPool),
				Lifecycle: KeyLifecycleActive,
				PoolIDs:   []string{testPoolID1},
			},
		},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	post := func(key string) PolicyDecision {
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o"}`))
		r.Header.Set("Authorization", "Bearer "+key)
		return store.EvaluateRequest(r)
	}

	dKey := post(keyUnknownCov)
	if dKey.Allowed || dKey.StatusCode != http.StatusTooManyRequests || dKey.ErrorCode != "soft_quota_exceeded" || dKey.RuleID != testRuleID1 || dKey.RetryAfterSeconds != 0 {
		t.Fatalf("unknown coverage blocked hold = %+v, want 429 soft_quota_exceeded RetryAfter=0", dKey)
	}
	dPool := post(keyUnavailCovPool)
	if dPool.Allowed || dPool.StatusCode != http.StatusTooManyRequests || dPool.ErrorCode != "shared_pool_quota_exceeded" || dPool.PoolID != testPoolID1 || dPool.RuleID != testRuleID2 || dPool.RetryAfterSeconds != 0 {
		t.Fatalf("unavailable coverage pool blocked hold = %+v, want 429 shared_pool_quota_exceeded RetryAfter=0", dPool)
	}

	// Since resumesAtMs == 0, advancing time within snapshot TTL never auto-releases either hold.
	advance(4 * time.Minute)
	if dec := post(keyUnknownCov); dec.Allowed || dec.ErrorCode != "soft_quota_exceeded" {
		t.Fatalf("unknown coverage hold unexpectedly released after time advance: %+v", dec)
	}
	if dec := post(keyUnavailCovPool); dec.Allowed || dec.ErrorCode != "shared_pool_quota_exceeded" {
		t.Fatalf("unavailable coverage pool hold unexpectedly released after time advance: %+v", dec)
	}
}

func TestStage4HardQuotaWebSocketRejectionConsumesZeroTrafficTokens(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_400_000_000)
	keyPersonal := "sk-ws-zero-rpm-personal"
	keyPool := "sk-ws-zero-rpm-pool"

	store := NewPolicyStore(nil, WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-ws-zero-rpm",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Pools: []PolicySnapshotSharedPool{{
			PoolID:       testPoolID1,
			PoolRevision: 7,
			RequestQuota: []KeyRequestQuotaRule{{
				RuleID:      testRuleID2,
				Enforcement: QuotaEnforcementHard,
				Durability:  QuotaDurabilityRuntimeLocal,
				Limit:       5,
				Window:      QuotaWindowSpec{Kind: QuotaWindowKindRolling, DurationMs: 60_000},
			}},
		}},
		Keys: []PolicyKeyEntry{
			{
				KeyID:     "key-ws-personal",
				KeyDigest: HashAPIKey(keyPersonal),
				Lifecycle: KeyLifecycleActive,
				Traffic: &KeyTrafficLimits{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					RPM:            2,
					Burst:          2,
				},
				RequestQuota: &KeyRequestQuotaSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 4,
					Rules: []KeyRequestQuotaRule{{
						RuleID:      testRuleID1,
						Enforcement: QuotaEnforcementHard,
						Durability:  QuotaDurabilityRuntimeLocal,
						Limit:       5,
						Window:      QuotaWindowSpec{Kind: QuotaWindowKindRolling, DurationMs: 60_000},
					}},
				},
			},
			{
				KeyID:     "key-ws-pool",
				KeyDigest: HashAPIKey(keyPool),
				Lifecycle: KeyLifecycleActive,
				PoolIDs:   []string{testPoolID1},
				Traffic: &KeyTrafficLimits{
					PolicyID:       testPolicyID2,
					PolicyRevision: 1,
					RPM:            2,
					Burst:          2,
				},
			},
		},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	wsReq := func(key string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
		r.Header.Set("Connection", "Upgrade")
		r.Header.Set("Upgrade", "websocket")
		r.Header.Set("Authorization", "Bearer "+key)
		return r
	}
	httpReq := func(key string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o"}`))
		r.Header.Set("Authorization", "Bearer "+key)
		return r
	}

	// Repeat WS upgrades 5x on both keys -> every upgrade returns 403 governance_ws_unsupported_for_request_quota
	// with the first hard rule metadata and burns 0 RPM tokens.
	for range 5 {
		decP := store.EvaluateRequest(wsReq(keyPersonal))
		if decP.Allowed || decP.StatusCode != http.StatusForbidden || decP.ErrorCode != "governance_ws_unsupported_for_request_quota" ||
			decP.PoolID != "" || decP.RuleID != testRuleID1 || decP.PolicyRevision != 4 {
			t.Fatalf("personal hard quota WS = %+v, want 403 governance_ws_unsupported_for_request_quota rule=%s", decP, testRuleID1)
		}
		decPool := store.EvaluateRequest(wsReq(keyPool))
		if decPool.Allowed || decPool.StatusCode != http.StatusForbidden || decPool.ErrorCode != "governance_ws_unsupported_for_request_quota" ||
			decPool.PoolID != testPoolID1 || decPool.RuleID != testRuleID2 || decPool.PolicyRevision != 7 {
			t.Fatalf("pool hard quota WS = %+v, want 403 governance_ws_unsupported_for_request_quota pool=%s rule=%s", decPool, testPoolID1, testRuleID2)
		}
	}

	// Both keys still have their full RPM=2 / Burst=2 budget intact for normal HTTP requests.
	for _, key := range []string{keyPersonal, keyPool} {
		for i := range 2 {
			dec := store.EvaluateRequest(httpReq(key))
			if !dec.Allowed {
				t.Fatalf("normal HTTP #%d for %s failed after WS rejections: %+v", i+1, key, dec)
			}
			dec.Release()
		}
		if dec3 := store.EvaluateRequest(httpReq(key)); dec3.Allowed || dec3.ErrorCode != "rate_limit_exceeded" {
			t.Fatalf("3rd normal HTTP for %s = %+v, want 429 rate_limit_exceeded", key, dec3)
		}
	}
}

func TestStage4DurablePreRenameFailureRefundsAllRateTokens(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_200_000_000)
	durableDir := filepath.Join(t.TempDir(), "ingress-state")
	keyDur := "sk-dur-refund"
	clientIP := "198.51.100.77"

	store := NewPolicyStore(
		nil,
		WithPolicyClock(func() time.Time { return now }),
		WithPolicyFailClosedOnUnknown(true),
		WithDurableStateDir(durableDir),
	)
	defer store.Close()
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-dur-refund",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		GlobalTraffic: &GlobalTrafficLimits{
			GlobalRPM:   10,
			GlobalBurst: 1,
			IPRPM:       10,
			IPBurst:     1,
		},
		Keys: []PolicyKeyEntry{{
			KeyID:     "key-dur-refund",
			KeyDigest: HashAPIKey(keyDur),
			Lifecycle: KeyLifecycleActive,
			Traffic: &KeyTrafficLimits{
				PolicyID:       testPolicyID1,
				PolicyRevision: 1,
				RPM:            10,
				Burst:          1,
				ModelLimits: []ModelTrafficSpec{{
					RuleID: testRuleID1,
					Model:  "gpt-4o",
					RPM:    10,
					Burst:  1,
				}},
			},
			RequestQuota: &KeyRequestQuotaSpec{
				PolicyID:       testPolicyID1,
				PolicyRevision: 1,
				Rules: []KeyRequestQuotaRule{{
					RuleID:        testRuleID2,
					Enforcement:   QuotaEnforcementHard,
					Durability:    QuotaDurabilityCrashDurable,
					ModelSelector: "gpt-4o",
					Limit:         5,
					Window:        QuotaWindowSpec{Kind: QuotaWindowKindLifetime},
				}},
			},
		}},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	mkReq := func() *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o"}`))
		r.RemoteAddr = clientIP + ":51000"
		r.Header.Set("Authorization", "Bearer "+keyDur)
		return r
	}

	// Inject a deterministic cross-platform pre-rename failure on quota-state.json
	// (works identically on Linux, macOS, and Windows NTFS, where chmod 0500 does not
	// block directory writes) -> triggers refundRateBuckets without marking stateReplaced.
	store.durableState.setTestHooks(nil, nil, func() error {
		return errors.New("injected pre-rename state write failure")
	}, nil, nil)
	decFail := store.EvaluateRequest(mkReq())
	if decFail.Allowed || decFail.StatusCode != http.StatusServiceUnavailable || decFail.ErrorCode != "durable_quota_state_unavailable" {
		t.Fatalf("pre-rename durable failure = %+v, want 503 durable_quota_state_unavailable", decFail)
	}
	if diag := store.Diagnostics(); diag.ActiveInFlight != 0 {
		t.Fatalf("ActiveInFlight leaked after pre-rename durable failure: %d", diag.ActiveInFlight)
	}

	// Clear the injected pre-rename failure; the refunded burst=1 tokens across
	// Global/IP/Key/Model MUST allow the very next request at the exact same timestamp!
	store.durableState.setTestHooks(nil, nil, nil, nil, nil)
	decOK := store.EvaluateRequest(mkReq())
	if !decOK.Allowed {
		t.Fatalf("next request after pre-rename durable failure = %+v, want allowed (tokens refunded)", decOK)
	}
	if decOK.Release != nil {
		decOK.Release()
	}
	if decExhausted := store.EvaluateRequest(mkReq()); decExhausted.Allowed || decExhausted.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("burst=1 should now be exhausted after decOK, got %+v", decExhausted)
	}
}

func TestStage4DurablePostRenameSyncFailureLatchesAndSyncsMemoryToDisk(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_200_000_000)
	durableDir := filepath.Join(t.TempDir(), "ingress-state")
	keyDur := "sk-dur-postrename"
	snap := PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-dur-postrename",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{{
			KeyID:     "key-dur-postrename",
			KeyDigest: HashAPIKey(keyDur),
			Lifecycle: KeyLifecycleActive,
			RequestQuota: &KeyRequestQuotaSpec{
				PolicyID:       testPolicyID1,
				PolicyRevision: 1,
				Rules: []KeyRequestQuotaRule{{
					RuleID:      testRuleID1,
					Enforcement: QuotaEnforcementHard,
					Durability:  QuotaDurabilityCrashDurable,
					Limit:       5,
					Window:      QuotaWindowSpec{Kind: QuotaWindowKindLifetime},
				}},
			},
		}},
	}

	store := NewPolicyStore(
		nil,
		WithPolicyClock(func() time.Time { return now }),
		WithPolicyFailClosedOnUnknown(true),
		WithDurableStateDir(durableDir),
	)
	defer store.Close()
	if err := store.Apply(snap); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	mkReq := func() *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o"}`))
		r.Header.Set("Authorization", "Bearer "+keyDur)
		return r
	}

	// 1. First request persists cleanly -> disk count = 1.
	if dec1 := store.EvaluateRequest(mkReq()); !dec1.Allowed {
		t.Fatalf("req1 = %+v, want allowed", dec1)
	} else if dec1.Release != nil {
		dec1.Release()
	}

	// 2. Inject post-rename directory sync error; rename already committed count=2 on disk.
	store.durableState.mu.Lock()
	store.durableState.syncDirFn = func(string) error {
		return errors.New("simulated post-rename dir sync error")
	}
	store.durableState.mu.Unlock()

	dec2 := store.EvaluateRequest(mkReq())
	if dec2.Allowed || dec2.StatusCode != http.StatusServiceUnavailable || dec2.ErrorCode != "durable_quota_state_unavailable" {
		t.Fatalf("post-rename sync failure = %+v, want 503 durable_quota_state_unavailable", dec2)
	}

	// Clear hook; uncertain latch and Healthy==false MUST persist and match renamed disk state (count=2).
	store.durableState.mu.Lock()
	store.durableState.syncDirFn = nil
	ck := quotaCounterKey{
		scopeType: QuotaScopeTypeKey,
		scopeID:   "key-dur-postrename",
		policyID:  testPolicyID1,
		ruleID:    testRuleID1,
	}
	memEntry := store.durableState.entries[ck]
	uncertain := store.durableState.persistUncertain
	initFailed := store.durableState.initFailed
	store.durableState.mu.Unlock()

	if !uncertain || !initFailed {
		t.Fatalf("expected persistUncertain=true and initFailed=true, got uncertain=%v initFailed=%v", uncertain, initFailed)
	}
	if memEntry == nil || memEntry.count != 2 {
		t.Fatalf("in-memory entry after post-rename sync failure = %+v, want count=2 synced with renamed disk state", memEntry)
	}
	if diag := store.Diagnostics(); diag.DurableStateHealthy || !diag.DurablePersistUncertain {
		t.Fatalf("expected DurableStateHealthy=false and DurablePersistUncertain=true after post-rename sync failure, got %+v", diag)
	}
	if dec3 := store.EvaluateRequest(mkReq()); dec3.Allowed || dec3.ErrorCode != "durable_quota_state_unavailable" {
		t.Fatalf("subsequent req3 while uncertain = %+v, want 503 durable_quota_state_unavailable", dec3)
	}

	_ = store.Close()
	// Reopen durableDir in a fresh store and confirm disk counter == 2.
	reopened := NewPolicyStore(
		nil,
		WithPolicyClock(func() time.Time { return now }),
		WithPolicyFailClosedOnUnknown(true),
		WithDurableStateDir(durableDir),
	)
	defer reopened.Close()
	if err := reopened.Apply(snap); err != nil {
		t.Fatalf("reopened.Apply failed: %v", err)
	}
	reopened.durableState.mu.Lock()
	diskEntry := reopened.durableState.entries[ck]
	reopened.durableState.mu.Unlock()
	if diskEntry == nil || diskEntry.count != 2 {
		t.Fatalf("reopened disk counter = %+v, want count=2", diskEntry)
	}
}

func TestStage4WebSocketStep5PrecedenceOverHardQuota(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_200_000_000)
	keyWS := "sk-ws-step5-precedence"
	store := NewPolicyStore(nil, WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))

	buildSnap := func(rev int64, includeNonModelCoverage bool) PolicySnapshot {
		holds := []SoftQuotaHoldSpec{{
			RuleID:         testRuleID1,
			Metric:         QuotaMetricToken,
			ModelSelector:  "gpt-4o",
			State:          SoftQuotaStateBlocked,
			CoverageStatus: CoverageStatusComplete,
			Limit:          100,
			Used:           120,
			Reason:         "soft_quota_exceeded",
		}}
		if includeNonModelCoverage {
			holds = append(holds, SoftQuotaHoldSpec{
				RuleID:         testRuleID3,
				Metric:         QuotaMetricToken,
				State:          SoftQuotaStateCoverageBlocked,
				CoverageStatus: CoverageStatusUnavailable,
				Reason:         "collector_disconnected",
			})
		}
		return PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-ws-step5",
			Revision:       rev,
			GeneratedAtMs:  now.UnixMilli(),
			ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
			Keys: []PolicyKeyEntry{{
				KeyID:     "key-ws-step5",
				KeyDigest: HashAPIKey(keyWS),
				Lifecycle: KeyLifecycleActive,
				SoftQuota: &KeySoftQuotaSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: rev,
					Holds:          holds,
				},
				Traffic: &KeyTrafficLimits{
					PolicyID:       testPolicyID1,
					PolicyRevision: rev,
					RPM:            10,
					Burst:          1,
				},
				RequestQuota: &KeyRequestQuotaSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: rev,
					Rules: []KeyRequestQuotaRule{{
						RuleID:        testRuleID2,
						Enforcement:   QuotaEnforcementHard,
						Durability:    QuotaDurabilityRuntimeLocal,
						ModelSelector: "gpt-4o",
						Limit:         5,
						Window:        QuotaWindowSpec{Kind: QuotaWindowKindRolling, DurationMs: 60_000},
					}},
				},
			}},
		}
	}

	if err := store.Apply(buildSnap(1, true)); err != nil {
		t.Fatalf("Apply rev=1 failed: %v", err)
	}
	for _, path := range []string{"/v1/responses", "/v1/realtime"} {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("Connection", "Upgrade")
		r.Header.Set("Upgrade", "websocket")
		r.Header.Set("Authorization", "Bearer "+keyWS)
		dec := store.EvaluateRequest(r)
		if dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable || dec.ErrorCode != "quota_coverage_unavailable" {
			t.Fatalf("WS %s with Step5 coverage hold + hard quota = %+v, want 503 quota_coverage_unavailable", path, dec)
		}
	}

	// Clear non-model coverage hold while keeping model-scoped soft hold + hard quota ->
	// WS upgrade MUST fall through Step 5 to 403 governance_ws_unsupported_for_request_quota
	// and still leave Burst=1 untouched for normal HTTP!
	if err := store.Apply(buildSnap(2, false)); err != nil {
		t.Fatalf("Apply rev=2 failed: %v", err)
	}
	for _, path := range []string{"/v1/responses", "/v1/realtime"} {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("Connection", "Upgrade")
		r.Header.Set("Upgrade", "websocket")
		r.Header.Set("Authorization", "Bearer "+keyWS)
		dec := store.EvaluateRequest(r)
		if dec.Allowed || dec.StatusCode != http.StatusForbidden || dec.ErrorCode != "governance_ws_unsupported_for_request_quota" {
			t.Fatalf("WS %s with model-scoped soft hold + hard quota = %+v, want 403 governance_ws_unsupported_for_request_quota", path, dec)
		}
	}

	// Normal HTTP on non-held model confirms RPM Burst=1 is still intact.
	httpReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"claude-sonnet-4"}`))
	httpReq.Header.Set("Authorization", "Bearer "+keyWS)
	if dec := store.EvaluateRequest(httpReq); !dec.Allowed {
		t.Fatalf("normal HTTP after WS rejections = %+v, want allowed", dec)
	} else if dec.Release != nil {
		dec.Release()
	}
}

func TestStage4DurableStateRejectsInvalidScopeAndKeyIdentifiers(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		raw  string
	}{
		{
			name: "scopeId with control char",
			raw:  `{"schemaVersion":1,"installationId":"inst","restoreEpoch":1,"lastAppliedRevision":1,"updatedAtMs":1,"entries":[{"scopeType":"pool","scopeId":"pool\n1","policyId":"pool-1","ruleId":"11111111111111111111111111111111","kind":"lifetime","count":1}]}`,
		},
		{
			name: "keyId with control char",
			raw:  `{"schemaVersion":1,"installationId":"inst","restoreEpoch":1,"lastAppliedRevision":1,"updatedAtMs":1,"entries":[{"scopeType":"key","scopeId":"key\t1","keyId":"key\t1","policyId":"11111111111111111111111111111111","ruleId":"22222222222222222222222222222222","kind":"lifetime","count":1}]}`,
		},
		{
			name: "scopeId with control char on legacy v1 entry",
			raw:  `{"schemaVersion":1,"installationId":"inst","restoreEpoch":1,"lastAppliedRevision":1,"updatedAtMs":1,"entries":[{"keyId":"key\r1","policyId":"11111111111111111111111111111111","ruleId":"22222222222222222222222222222222","kind":"lifetime","count":1}]}`,
		},
		{
			name: "mismatched keyId and scopeId",
			raw:  `{"schemaVersion":1,"installationId":"inst","restoreEpoch":1,"lastAppliedRevision":1,"updatedAtMs":1,"entries":[{"scopeType":"key","scopeId":"key-a","keyId":"key-b","policyId":"11111111111111111111111111111111","ruleId":"22222222222222222222222222222222","kind":"lifetime","count":1}]}`,
		},
	}
	for _, tc := range cases {
		if _, err := decodeDurableQuotaStateFile([]byte(tc.raw)); err == nil {
			t.Fatalf("%s: expected decodeDurableQuotaStateFile to fail", tc.name)
		}
	}
}

func TestStage4MonotonicHardQuotaCrossWindowConcurrentBarrierAndDurableRestart(t *testing.T) {
	t.Parallel()

	const (
		poolFixedDurRuleID = "aaaa1111aaaa1111aaaa1111aaaa1111"
		poolFirstLocRuleID = "bbbb2222bbbb2222bbbb2222bbbb2222"
		poolRollDurRuleID  = "cccc3333cccc3333cccc3333cccc3333"
		keyFixedLocRuleID  = "dddd4444dddd4444dddd4444dddd4444"
		keyFirstDurRuleID  = "eeee5555eeee5555eeee5555eeee5555"
		keyRollLocRuleID   = "ffff6666ffff6666ffff6666ffff6666"
		poolID             = "99991111999911119999111199991111"
		instID             = "inst-monotonic-test"
		genID              = "gen-monotonic-1"
	)

	t0 := time.Unix(1_700_400_000, 0).UTC().Truncate(time.Minute) // aligned fixed window boundary
	t1 := t0.Add(65 * time.Second)                                // window 2 [t0+60s, t0+120s)

	buildSnap := func(genTime time.Time, limit int64) PolicySnapshot {
		return PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: instID,
			Generation:     genID,
			RestoreEpoch:   1,
			Revision:       1,
			GeneratedAtMs:  genTime.UnixMilli(),
			ExpiresAtMs:    genTime.Add(5 * time.Minute).UnixMilli(),
			Pools: []PolicySnapshotSharedPool{{
				PoolID:       poolID,
				PoolRevision: 1,
				RequestQuota: []KeyRequestQuotaRule{
					{
						RuleID:      poolFixedDurRuleID,
						Enforcement: QuotaEnforcementHard,
						Durability:  QuotaDurabilityCrashDurable,
						Limit:       limit,
						Window:      QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 60_000, AnchorMs: t0.UnixMilli()},
					},
					{
						RuleID:      poolFirstLocRuleID,
						Enforcement: QuotaEnforcementHard,
						Durability:  QuotaDurabilityRuntimeLocal,
						Limit:       limit,
						Window:      QuotaWindowSpec{Kind: QuotaWindowKindFirstUse, DurationMs: 60_000},
					},
					{
						RuleID:      poolRollDurRuleID,
						Enforcement: QuotaEnforcementHard,
						Durability:  QuotaDurabilityCrashDurable,
						Limit:       limit,
						Window:      QuotaWindowSpec{Kind: QuotaWindowKindRolling, DurationMs: 60_000},
					},
				},
			}},
			Keys: []PolicyKeyEntry{
				{
					KeyID:     "key-mono-a",
					KeyDigest: HashAPIKey("sk-mono-a"),
					Lifecycle: KeyLifecycleActive,
					PoolIDs:   []string{poolID},
					RequestQuota: &KeyRequestQuotaSpec{
						PolicyID:       testPolicyID1,
						PolicyRevision: 1,
						Rules: []KeyRequestQuotaRule{
							{
								RuleID:      keyFixedLocRuleID,
								Enforcement: QuotaEnforcementHard,
								Durability:  QuotaDurabilityRuntimeLocal,
								Limit:       limit,
								Window:      QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 60_000, AnchorMs: t0.UnixMilli()},
							},
							{
								RuleID:      keyFirstDurRuleID,
								Enforcement: QuotaEnforcementHard,
								Durability:  QuotaDurabilityCrashDurable,
								Limit:       limit,
								Window:      QuotaWindowSpec{Kind: QuotaWindowKindFirstUse, DurationMs: 60_000},
							},
							{
								RuleID:      keyRollLocRuleID,
								Enforcement: QuotaEnforcementHard,
								Durability:  QuotaDurabilityRuntimeLocal,
								Limit:       limit,
								Window:      QuotaWindowSpec{Kind: QuotaWindowKindRolling, DurationMs: 60_000},
							},
						},
					},
				},
				{
					KeyID:     "key-mono-b",
					KeyDigest: HashAPIKey("sk-mono-b"),
					Lifecycle: KeyLifecycleActive,
					PoolIDs:   []string{poolID},
				},
			},
		}
	}

	t.Run("barrier_prevents_stale_prelock_window_overwrite_and_survives_restart", func(t *testing.T) {
		t.Parallel()

		stateDir := filepath.Join(t.TempDir(), "state")
		var clockMu sync.Mutex
		now := t0
		curNow := func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		}
		setNow := func(next time.Time) {
			clockMu.Lock()
			now = next
			clockMu.Unlock()
		}

		store := NewPolicyStore(nil, WithPolicyClock(curNow), WithDurableStateDir(stateDir), WithPolicyFailClosedOnUnknown(true))
		if err := store.Apply(buildSnap(t0, 2)); err != nil {
			t.Fatalf("Apply failed: %v", err)
		}

		var heldOnce atomic.Bool
		enteredCh := make(chan struct{})
		releaseCh := make(chan struct{})
		store.testBeforeQuotaLock = func() {
			if heldOnce.CompareAndSwap(false, true) {
				close(enteredCh)
				<-releaseCh
			}
		}

		reqA := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o"}`))
		reqA.Header.Set("Authorization", "Bearer sk-mono-a")
		decCh := make(chan PolicyDecision, 1)
		go func() {
			decCh <- store.EvaluateRequest(reqA)
		}()

		<-enteredCh
		// Clock advances into window 2 while Goroutine A is paused before quota locks.
		setNow(t1)

		// Request B (keyA) commits count=1 in window 2 across personal + pool, fixed + first_use + rolling.
		reqB := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o"}`))
		reqB.Header.Set("Authorization", "Bearer sk-mono-a")
		if decB := store.EvaluateRequest(reqB); !decB.Allowed {
			t.Fatalf("reqB = %+v, want allowed", decB)
		}

		// Release Goroutine A: it must re-sample commitNowMs=t1 inside locks and increment window 2 to count=2.
		close(releaseCh)
		if decA := <-decCh; !decA.Allowed {
			t.Fatalf("reqA = %+v, want allowed (count 2/2 in window 2)", decA)
		}

		// Next request at t1 must be rejected at count=2/2 in window 2 [t0+60s, t0+120s).
		reqC := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o"}`))
		reqC.Header.Set("Authorization", "Bearer sk-mono-a")
		decC := store.EvaluateRequest(reqC)
		if decC.Allowed || decC.StatusCode != http.StatusTooManyRequests || decC.QuotaUsed == nil || *decC.QuotaUsed != 2 {
			t.Fatalf("reqC = %+v, want 429 used=2 in window 2", decC)
		}
		if decC.WindowStartMs != t0.Add(60*time.Second).UnixMilli() || decC.WindowEndMs != t0.Add(120*time.Second).UnixMilli() {
			t.Fatalf("reqC window = [%d, %d), want [%d, %d)", decC.WindowStartMs, decC.WindowEndMs, t0.Add(60*time.Second).UnixMilli(), t0.Add(120*time.Second).UnixMilli())
		}

		// Regression of fake clock backwards to window 1 (t0+10s) must NEVER overwrite window 2 backwards.
		setNow(t0.Add(10 * time.Second))
		reqBackwards := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o"}`))
		reqBackwards.Header.Set("Authorization", "Bearer sk-mono-a")
		decBack := store.EvaluateRequest(reqBackwards)
		if decBack.Allowed || decBack.StatusCode != http.StatusTooManyRequests || decBack.QuotaUsed == nil || *decBack.QuotaUsed != 2 {
			t.Fatalf("reqBackwards = %+v, want 429 used=2 (no backwards window reset)", decBack)
		}
		if decBack.WindowStartMs != t0.Add(60*time.Second).UnixMilli() || decBack.WindowEndMs != t0.Add(120*time.Second).UnixMilli() {
			t.Fatalf("reqBackwards window = [%d, %d), want high-water [%d, %d)", decBack.WindowStartMs, decBack.WindowEndMs, t0.Add(60*time.Second).UnixMilli(), t0.Add(120*time.Second).UnixMilli())
		}
		// Shared pool keyB must also see pool exhausted in window 2 even under backwards clock.
		reqPoolB := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o"}`))
		reqPoolB.Header.Set("Authorization", "Bearer sk-mono-b")
		decPoolB := store.EvaluateRequest(reqPoolB)
		if decPoolB.Allowed || decPoolB.StatusCode != http.StatusTooManyRequests || decPoolB.ErrorCode != "shared_pool_quota_exceeded" {
			t.Fatalf("reqPoolB = %+v, want 429 shared_pool_quota_exceeded", decPoolB)
		}

		_ = store.Close()
		// Simulate durable restart on the same stateDir while clock is still regressed, then at t1.
		store2 := NewPolicyStore(nil, WithPolicyClock(curNow), WithDurableStateDir(stateDir), WithPolicyFailClosedOnUnknown(true))
		defer store2.Close()
		if err := store2.Apply(buildSnap(t0, 2)); err != nil {
			t.Fatalf("store2 Apply failed: %v", err)
		}
		reqRestartBack := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o"}`))
		reqRestartBack.Header.Set("Authorization", "Bearer sk-mono-b")
		if dec := store2.EvaluateRequest(reqRestartBack); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests || dec.ErrorCode != "shared_pool_quota_exceeded" {
			t.Fatalf("store2 pool backwards = %+v, want 429 shared_pool_quota_exceeded", dec)
		}
		setNow(t1)
		reqRestartPool := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o"}`))
		reqRestartPool.Header.Set("Authorization", "Bearer sk-mono-b")
		if dec := store2.EvaluateRequest(reqRestartPool); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests || dec.ErrorCode != "shared_pool_quota_exceeded" {
			t.Fatalf("store2 pool at t1 = %+v, want 429 shared_pool_quota_exceeded", dec)
		}
		reqRestartKeyA := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o"}`))
		reqRestartKeyA.Header.Set("Authorization", "Bearer sk-mono-a")
		if dec := store2.EvaluateRequest(reqRestartKeyA); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("store2 keyA at t1 = %+v, want 429", dec)
		}
	})

	t.Run("barrier_exhausted_window2_rejects_stale_requester_and_rolling_uses_commit_time", func(t *testing.T) {
		t.Parallel()

		stateDir := filepath.Join(t.TempDir(), "state")
		var clockMu sync.Mutex
		now := t0
		curNow := func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		}
		setNow := func(next time.Time) {
			clockMu.Lock()
			now = next
			clockMu.Unlock()
		}

		// Case A: limit=1, window 2 is exhausted by keyB while keyA waits at testBeforeQuotaLock.
		store := NewPolicyStore(nil, WithPolicyClock(curNow), WithDurableStateDir(stateDir), WithPolicyFailClosedOnUnknown(true))
		defer store.Close()
		if err := store.Apply(buildSnap(t0, 1)); err != nil {
			t.Fatalf("Apply failed: %v", err)
		}

		var heldOnce atomic.Bool
		enteredCh := make(chan struct{})
		releaseCh := make(chan struct{})
		store.testBeforeQuotaLock = func() {
			if heldOnce.CompareAndSwap(false, true) {
				close(enteredCh)
				<-releaseCh
			}
		}
		reqA := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o"}`))
		reqA.Header.Set("Authorization", "Bearer sk-mono-a")
		decACh := make(chan PolicyDecision, 1)
		go func() { decACh <- store.EvaluateRequest(reqA) }()
		<-enteredCh

		setNow(t1)
		reqB := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o"}`))
		reqB.Header.Set("Authorization", "Bearer sk-mono-b")
		if decB := store.EvaluateRequest(reqB); !decB.Allowed {
			t.Fatalf("reqB = %+v, want allowed", decB)
		}
		close(releaseCh)
		if decA := <-decACh; decA.Allowed || decA.StatusCode != http.StatusTooManyRequests || decA.ErrorCode != "shared_pool_quota_exceeded" {
			t.Fatalf("stale reqA after window 2 exhausted = %+v, want 429 shared_pool_quota_exceeded", decA)
		}

		// Case B: rolling window commit time linearity (personal runtime_local + pool crash_durable, limit=2).
		// ReqA enters at t0, pauses; clock advances to t0+50s, reqB commits; reqA resumes -> commits t0+50s.
		// At t0+65s, t0 would have expired from a 60s rolling window, whereas t0+50s is still active -> 3rd req MUST 429!
		stateDirRoll := filepath.Join(t.TempDir(), "state-roll")
		setNow(t0)
		snapRoll := buildSnap(t0, 2)
		// Keep only rolling rules in pool + keyA so fixed/first_use don't mask rolling expiry.
		snapRoll.Pools[0].RequestQuota = []KeyRequestQuotaRule{snapRoll.Pools[0].RequestQuota[2]}
		snapRoll.Keys[0].RequestQuota.Rules = []KeyRequestQuotaRule{snapRoll.Keys[0].RequestQuota.Rules[2]}
		storeRoll := NewPolicyStore(nil, WithPolicyClock(curNow), WithDurableStateDir(stateDirRoll), WithPolicyFailClosedOnUnknown(true))
		if err := storeRoll.Apply(snapRoll); err != nil {
			t.Fatalf("Apply snapRoll failed: %v", err)
		}
		var heldRoll atomic.Bool
		enteredRoll := make(chan struct{})
		releaseRoll := make(chan struct{})
		storeRoll.testBeforeQuotaLock = func() {
			if heldRoll.CompareAndSwap(false, true) {
				close(enteredRoll)
				<-releaseRoll
			}
		}
		reqRA := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o"}`))
		reqRA.Header.Set("Authorization", "Bearer sk-mono-a")
		decRACh := make(chan PolicyDecision, 1)
		go func() { decRACh <- storeRoll.EvaluateRequest(reqRA) }()
		<-enteredRoll

		setNow(t0.Add(50 * time.Second))
		reqRB := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o"}`))
		reqRB.Header.Set("Authorization", "Bearer sk-mono-a")
		if dec := storeRoll.EvaluateRequest(reqRB); !dec.Allowed {
			t.Fatalf("reqRB = %+v, want allowed", dec)
		}
		close(releaseRoll)
		if dec := <-decRACh; !dec.Allowed {
			t.Fatalf("reqRA = %+v, want allowed", dec)
		}

		setNow(t0.Add(65 * time.Second))
		reqRC := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o"}`))
		reqRC.Header.Set("Authorization", "Bearer sk-mono-a")
		if dec := storeRoll.EvaluateRequest(reqRC); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("reqRC at t0+65s = %+v, want 429 (both rolling timestamps at t0+50s must still be active)", dec)
		}

		// Regressing clock to t0+10s must preserve monotonic rolling timestamps and never allow extra requests.
		setNow(t0.Add(10 * time.Second))
		reqRBack := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o"}`))
		reqRBack.Header.Set("Authorization", "Bearer sk-mono-a")
		if dec := storeRoll.EvaluateRequest(reqRBack); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("reqRBack at t0+10s = %+v, want 429", dec)
		}

		_ = storeRoll.Close()
		// Durable restart preserves pool rolling high-water timestamps even under regressed clock.
		storeRoll2 := NewPolicyStore(nil, WithPolicyClock(curNow), WithDurableStateDir(stateDirRoll), WithPolicyFailClosedOnUnknown(true))
		defer storeRoll2.Close()
		if err := storeRoll2.Apply(snapRoll); err != nil {
			t.Fatalf("storeRoll2 Apply failed: %v", err)
		}
		reqRRestart := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o"}`))
		reqRRestart.Header.Set("Authorization", "Bearer sk-mono-b")
		if dec := storeRoll2.EvaluateRequest(reqRRestart); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests || dec.ErrorCode != "shared_pool_quota_exceeded" {
			t.Fatalf("storeRoll2 reqRRestart = %+v, want 429 shared_pool_quota_exceeded", dec)
		}
	})

	t.Run("barrier_rechecks_snapshot_expiry_under_lock", func(t *testing.T) {
		t.Parallel()

		var clockMu sync.Mutex
		now := t0
		curNow := func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		}
		setNow := func(next time.Time) {
			clockMu.Lock()
			now = next
			clockMu.Unlock()
		}

		snap := buildSnap(t0, 2)
		snap.ExpiresAtMs = t0.Add(30 * time.Second).UnixMilli()
		snap.Pools = nil
		snap.Keys = []PolicyKeyEntry{{
			KeyID:     "key-exp-barrier",
			KeyDigest: HashAPIKey("sk-exp-barrier"),
			Lifecycle: KeyLifecycleActive,
			RequestQuota: &KeyRequestQuotaSpec{
				PolicyID:       testPolicyID1,
				PolicyRevision: 1,
				Rules: []KeyRequestQuotaRule{{
					RuleID:      keyFixedLocRuleID,
					Enforcement: QuotaEnforcementHard,
					Durability:  QuotaDurabilityRuntimeLocal,
					Limit:       1,
					Window:      QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 60_000, AnchorMs: t0.UnixMilli()},
				}},
			},
		}}
		store := NewPolicyStore(nil, WithPolicyClock(curNow), WithPolicyFailClosedOnUnknown(true))
		if err := store.Apply(snap); err != nil {
			t.Fatalf("Apply failed: %v", err)
		}

		entered := make(chan struct{})
		release := make(chan struct{})
		store.testBeforeQuotaLock = func() {
			close(entered)
			<-release
		}

		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o"}`))
		req.Header.Set("Authorization", "Bearer sk-exp-barrier")
		decCh := make(chan PolicyDecision, 1)
		go func() { decCh <- store.EvaluateRequest(req) }()
		<-entered
		setNow(t0.Add(30 * time.Second))
		close(release)
		if dec := <-decCh; dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable || dec.ErrorCode != "policy_snapshot_expired" {
			t.Fatalf("expired under lock = %+v, want 503 policy_snapshot_expired", dec)
		}
	})

	t.Run("direct_locked_helpers_forbid_backwards_overwrite", func(t *testing.T) {
		t.Parallel()

		t0Ms := t0.UnixMilli()
		t1Ms := t1.UnixMilli()
		w1 := ResolvedQuotaWindow{StartMs: t0Ms, EndMs: t0Ms + 60_000}
		w2 := ResolvedQuotaWindow{StartMs: t0Ms + 60_000, EndMs: t0Ms + 120_000}

		// Runtime tracker: fixed, first_use, rolling
		rt := newRuntimeQuotaTracker()
		fixedRule := compiledQuotaRule{rule: KeyRequestQuotaRule{RuleID: keyFixedLocRuleID, Durability: QuotaDurabilityRuntimeLocal, Limit: 2, Window: QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 60_000, AnchorMs: t0Ms}}, location: time.UTC}
		firstRule := compiledQuotaRule{rule: KeyRequestQuotaRule{RuleID: keyFirstDurRuleID, Durability: QuotaDurabilityRuntimeLocal, Limit: 2, Window: QuotaWindowSpec{Kind: QuotaWindowKindFirstUse, DurationMs: 60_000}}, location: time.UTC}
		rollRule := compiledQuotaRule{rule: KeyRequestQuotaRule{RuleID: keyRollLocRuleID, Durability: QuotaDurabilityRuntimeLocal, Limit: 2, Window: QuotaWindowSpec{Kind: QuotaWindowKindRolling, DurationMs: 60_000}}, location: time.UTC}

		ckFixed := quotaCounterKey{scopeType: QuotaScopeTypeKey, scopeID: "k1", policyID: testPolicyID1, ruleID: keyFixedLocRuleID}
		ckFirst := quotaCounterKey{scopeType: QuotaScopeTypeKey, scopeID: "k1", policyID: testPolicyID1, ruleID: keyFirstDurRuleID}
		ckRoll := quotaCounterKey{scopeType: QuotaScopeTypePool, scopeID: poolID, policyID: poolID, ruleID: keyRollLocRuleID}

		sFixed := &rt.shards[shardIdxForScope(ckFixed.scopeType, ckFixed.scopeID)]
		sFirst := &rt.shards[shardIdxForScope(ckFirst.scopeType, ckFirst.scopeID)]
		sRoll := &rt.shards[shardIdxForScope(ckRoll.scopeType, ckRoll.scopeID)]

		commitRuntimePlansLocked(rt, []quotaRulePlan{
			{counterKey: ckFixed, compiled: fixedRule, window: w2, shardIdx: shardIdxForScope(ckFixed.scopeType, ckFixed.scopeID)},
			{counterKey: ckFirst, compiled: firstRule, window: w2, firstUseAnchor: t0Ms + 60_000, shardIdx: shardIdxForScope(ckFirst.scopeType, ckFirst.scopeID)},
			{counterKey: ckRoll, compiled: rollRule, window: ResolvedQuotaWindow{StartMs: t1Ms - 60_000 + 1, EndMs: t1Ms + 1}, shardIdx: shardIdxForScope(ckRoll.scopeType, ckRoll.scopeID)},
		}, t1Ms)

		// Attempt stale evaluation & commit with w1 / t0Ms: must clamp to w2 / t1Ms and increment count=2!
		if used, viol := evaluateRuntimeRuleLocked(sFixed, ckFixed, fixedRule, w1, t0Ms, 1, ""); viol != nil || used != 1 {
			t.Fatalf("evaluateRuntimeRuleLocked fixed stale = (%d, %+v), want (1, nil)", used, viol)
		}
		if used, viol := evaluateRuntimeRuleLocked(sFirst, ckFirst, firstRule, w1, t0Ms, 1, ""); viol != nil || used != 1 {
			t.Fatalf("evaluateRuntimeRuleLocked first_use stale = (%d, %+v), want (1, nil)", used, viol)
		}
		if used, viol := evaluateRuntimeRuleLocked(sRoll, ckRoll, rollRule, ResolvedQuotaWindow{StartMs: t0Ms - 60_000 + 1, EndMs: t0Ms + 1}, t0Ms, 1, poolID); viol != nil || used != 1 {
			t.Fatalf("evaluateRuntimeRuleLocked rolling stale = (%d, %+v), want (1, nil)", used, viol)
		}
		commitRuntimePlansLocked(rt, []quotaRulePlan{
			{counterKey: ckFixed, compiled: fixedRule, window: w1, shardIdx: shardIdxForScope(ckFixed.scopeType, ckFixed.scopeID)},
			{counterKey: ckFirst, compiled: firstRule, window: w1, firstUseAnchor: t0Ms + 60_000, shardIdx: shardIdxForScope(ckFirst.scopeType, ckFirst.scopeID)},
			{counterKey: ckRoll, compiled: rollRule, window: ResolvedQuotaWindow{StartMs: t0Ms - 60_000 + 1, EndMs: t0Ms + 1}, shardIdx: shardIdxForScope(ckRoll.scopeType, ckRoll.scopeID)},
		}, t0Ms)

		if st := sFixed.entries[ckFixed]; st.windowStartMs != w2.StartMs || st.windowEndMs != w2.EndMs || st.count != 2 {
			t.Fatalf("runtime fixed counter regressed: %+v, want w2 count=2", st)
		}
		if st := sFirst.entries[ckFirst]; st.windowStartMs != w2.StartMs || st.windowEndMs != w2.EndMs || st.count != 2 {
			t.Fatalf("runtime first_use counter regressed: %+v, want w2 count=2", st)
		}
		if st := sRoll.entries[ckRoll]; len(st.timestamps) != 2 || st.timestamps[0] != t1Ms || st.timestamps[1] != t1Ms {
			t.Fatalf("runtime rolling timestamps regressed: %v, want [%d, %d]", st.timestamps, t1Ms, t1Ms)
		}

		// Durable state: fixed, first_use, rolling
		durDir := filepath.Join(t.TempDir(), "dur")
		ds := openDurableQuotaState(durDir, t1Ms)
		defer ds.Close()
		if _, _, _, err := ds.checkAndSyncSnapshot(PolicySnapshot{InstallationID: instID, Generation: genID, RestoreEpoch: 1, Revision: 1}, t1Ms); err != nil {
			t.Fatalf("durable sync failed: %v", err)
		}
		fixedDur := fixedRule
		fixedDur.rule.Durability = QuotaDurabilityCrashDurable
		firstDur := firstRule
		firstDur.rule.Durability = QuotaDurabilityCrashDurable
		rollDur := rollRule
		rollDur.rule.Durability = QuotaDurabilityCrashDurable
		if err := ds.commitPlansLocked([]quotaRulePlan{
			{counterKey: ckFixed, compiled: fixedDur, window: w2},
			{counterKey: ckFirst, compiled: firstDur, window: w2, firstUseAnchor: t0Ms + 60_000},
			{counterKey: ckRoll, compiled: rollDur, window: ResolvedQuotaWindow{StartMs: t1Ms - 60_000 + 1, EndMs: t1Ms + 1}},
		}, t1Ms); err != nil {
			t.Fatalf("durable commit w2 failed: %v", err)
		}
		if used, viol := ds.evaluateRuleLocked(ckFixed, fixedDur, w1, t0Ms, 1, ""); viol != nil || used != 1 {
			t.Fatalf("durable evaluate fixed stale = (%d, %+v), want (1, nil)", used, viol)
		}
		if used, viol := ds.evaluateRuleLocked(ckFirst, firstDur, w1, t0Ms, 1, ""); viol != nil || used != 1 {
			t.Fatalf("durable evaluate first_use stale = (%d, %+v), want (1, nil)", used, viol)
		}
		if used, viol := ds.evaluateRuleLocked(ckRoll, rollDur, ResolvedQuotaWindow{StartMs: t0Ms - 60_000 + 1, EndMs: t0Ms + 1}, t0Ms, 1, poolID); viol != nil || used != 1 {
			t.Fatalf("durable evaluate rolling stale = (%d, %+v), want (1, nil)", used, viol)
		}
		if err := ds.commitPlansLocked([]quotaRulePlan{
			{counterKey: ckFixed, compiled: fixedDur, window: w1},
			{counterKey: ckFirst, compiled: firstDur, window: w1, firstUseAnchor: t0Ms + 60_000},
			{counterKey: ckRoll, compiled: rollDur, window: ResolvedQuotaWindow{StartMs: t0Ms - 60_000 + 1, EndMs: t0Ms + 1}},
		}, t0Ms); err != nil {
			t.Fatalf("durable commit stale failed: %v", err)
		}
		if st := ds.entries[ckFixed]; st.windowStartMs != w2.StartMs || st.windowEndMs != w2.EndMs || st.count != 2 {
			t.Fatalf("durable fixed counter regressed: %+v, want w2 count=2", st)
		}
		if st := ds.entries[ckFirst]; st.windowStartMs != w2.StartMs || st.windowEndMs != w2.EndMs || st.count != 2 {
			t.Fatalf("durable first_use counter regressed: %+v, want w2 count=2", st)
		}
		if st := ds.entries[ckRoll]; len(st.timestamps) != 2 || st.timestamps[0] != t1Ms || st.timestamps[1] != t1Ms {
			t.Fatalf("durable rolling timestamps regressed: %v, want [%d, %d]", st.timestamps, t1Ms, t1Ms)
		}
	})
}

func TestStage4ExpiredModelScopedSoftHoldAllowsWSAndNonModelRequests(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_500_000_000)
	var clockMu sync.Mutex
	curNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	keyPersonal := "sk-expired-soft-personal"
	keyPool := "sk-expired-soft-pool"
	resumesAt := now.Add(30 * time.Second).UnixMilli()

	store := NewPolicyStore(nil, WithPolicyClock(curNow), WithPolicyFailClosedOnUnknown(true))
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-expired-soft-ws",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Pools: []PolicySnapshotSharedPool{{
			PoolID:       "88881111888811118888111188881111",
			PoolRevision: 1,
			SoftQuota: []SoftQuotaHoldSpec{{
				RuleID:         testRuleID2,
				Metric:         QuotaMetricToken,
				ModelSelector:  "gpt-4o",
				State:          SoftQuotaStateBlocked,
				CoverageStatus: CoverageStatusComplete,
				Limit:          100,
				Used:           120,
				WindowStartMs:  now.Add(-30 * time.Second).UnixMilli(),
				WindowEndMs:    resumesAt,
				ResumesAtMs:    resumesAt,
				Reason:         "soft_quota_exceeded",
			}},
		}},
		Keys: []PolicyKeyEntry{
			{
				KeyID:     "key-exp-soft-personal",
				KeyDigest: HashAPIKey(keyPersonal),
				Lifecycle: KeyLifecycleActive,
				SoftQuota: &KeySoftQuotaSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					Holds: []SoftQuotaHoldSpec{{
						RuleID:         testRuleID1,
						Metric:         QuotaMetricToken,
						ModelSelector:  "gpt-4o",
						State:          SoftQuotaStateBlocked,
						CoverageStatus: CoverageStatusComplete,
						Limit:          100,
						Used:           120,
						WindowStartMs:  now.Add(-30 * time.Second).UnixMilli(),
						WindowEndMs:    resumesAt,
						ResumesAtMs:    resumesAt,
						Reason:         "soft_quota_exceeded",
					}},
				},
			},
			{
				KeyID:     "key-exp-soft-pool",
				KeyDigest: HashAPIKey(keyPool),
				Lifecycle: KeyLifecycleActive,
				PoolIDs:   []string{"88881111888811118888111188881111"},
			},
		},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	snap := store.current.Load()
	ckPersonal := snap.byDigest[HashAPIKey(keyPersonal)]
	ckPool := snap.byDigest[HashAPIKey(keyPool)]

	// 1. While model-scoped soft hold is active (< resumesAtMs): WS is blocked & model extraction is required.
	for _, tc := range []struct {
		name string
		key  string
		ck   *compiledKeyEntry
	}{
		{"personal", keyPersonal, ckPersonal},
		{"pool", keyPool, ckPool},
	} {
		if isCompiledKeyWebSocketEligibleAt(tc.ck, curNow().UnixMilli()) {
			t.Fatalf("%s: expected isCompiledKeyWebSocketEligibleAt=false while model hold active", tc.name)
		}
		if store.IsDigestActive(HashAPIKey(tc.key), true) {
			t.Fatalf("%s: expected IsDigestActive=false while model hold active", tc.name)
		}
		wsReq := httptest.NewRequest(http.MethodGet, "/v1/realtime", nil)
		wsReq.Header.Set("Connection", "Upgrade")
		wsReq.Header.Set("Upgrade", "websocket")
		wsReq.Header.Set("Authorization", "Bearer "+tc.key)
		if dec := store.EvaluateRequest(wsReq); dec.Allowed || dec.StatusCode != http.StatusForbidden {
			t.Fatalf("%s active WS = %+v, want 403", tc.name, dec)
		}
		nonModelReq := httptest.NewRequest(http.MethodGet, "/v1/other", nil)
		nonModelReq.Header.Set("Authorization", "Bearer "+tc.key)
		if dec := store.EvaluateRequest(nonModelReq); dec.Allowed || dec.StatusCode != http.StatusForbidden {
			t.Fatalf("%s active non-model HTTP = %+v, want 403", tc.name, dec)
		}
		blockedModelReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o"}`))
		blockedModelReq.Header.Set("Authorization", "Bearer "+tc.key)
		if dec := store.EvaluateRequest(blockedModelReq); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("%s active blocked model = %+v, want 429", tc.name, dec)
		}
	}

	// 2. Advance clock past resumesAtMs with NO new snapshot: holds MUST remain
	// blocking (no silent local auto-clear) and trigger an async refresh wakeup.
	advance(30 * time.Second)
	nowMs := curNow().UnixMilli()
	for _, tc := range []struct {
		name string
		key  string
		ck   *compiledKeyEntry
	}{
		{"personal", keyPersonal, ckPersonal},
		{"pool", keyPool, ckPool},
	} {
		if isCompiledKeyWebSocketEligibleAt(tc.ck, nowMs) {
			t.Fatalf("%s: expected isCompiledKeyWebSocketEligibleAt=false on stale snapshot past resumesAtMs", tc.name)
		}
		if store.IsDigestActive(HashAPIKey(tc.key), true) {
			t.Fatalf("%s: expected IsDigestActive=false on stale snapshot past resumesAtMs", tc.name)
		}
		blockedModelReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o"}`))
		blockedModelReq.Header.Set("Authorization", "Bearer "+tc.key)
		if dec := store.EvaluateRequest(blockedModelReq); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests || dec.RetryAfterSeconds != 1 {
			t.Fatalf("%s past resumesAtMs without refresh = %+v, want 429 RetryAfter=1", tc.name, dec)
		}
	}
	select {
	case <-store.refreshTriggerCh:
	default:
		t.Fatal("expected elapsed model soft hold to trigger refresh wakeup")
	}

	// 3. Apply refreshed snapshot with holds cleared: WS eligibility & HTTP access restore cleanly.
	cur := curNow()
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-expired-soft-ws",
		Revision:       2,
		GeneratedAtMs:  cur.UnixMilli(),
		ExpiresAtMs:    cur.Add(5 * time.Minute).UnixMilli(),
		Pools: []PolicySnapshotSharedPool{{
			PoolID:       "88881111888811118888111188881111",
			PoolRevision: 2,
		}},
		Keys: []PolicyKeyEntry{
			{
				KeyID:     "key-exp-soft-personal",
				KeyDigest: HashAPIKey(keyPersonal),
				Lifecycle: KeyLifecycleActive,
			},
			{
				KeyID:     "key-exp-soft-pool",
				KeyDigest: HashAPIKey(keyPool),
				Lifecycle: KeyLifecycleActive,
				PoolIDs:   []string{"88881111888811118888111188881111"},
			},
		},
	}); err != nil {
		t.Fatalf("Apply rev2 cleared holds failed: %v", err)
	}
	snap2 := store.current.Load()
	ckPersonal = snap2.byDigest[HashAPIKey(keyPersonal)]
	ckPool = snap2.byDigest[HashAPIKey(keyPool)]

	h, _ := newTestGatewayHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			hj, ok := w.(http.Hijacker)
			if !ok {
				http.Error(w, "no hijack", http.StatusInternalServerError)
				return
			}
			conn, rw, err := hj.Hijack()
			if err != nil {
				return
			}
			defer conn.Close()
			_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
			_ = rw.Flush()
			_, _ = io.Copy(io.Discard, rw)
			return
		}
		w.WriteHeader(http.StatusOK)
	}), store)
	gwSrv := httptest.NewServer(h)
	defer gwSrv.Close()

	for _, tc := range []struct {
		name string
		key  string
		ck   *compiledKeyEntry
	}{
		{"personal", keyPersonal, ckPersonal},
		{"pool", keyPool, ckPool},
	} {
		if !isCompiledKeyWebSocketEligibleAt(tc.ck, nowMs) {
			t.Fatalf("%s: expected isCompiledKeyWebSocketEligibleAt=true once refreshed snapshot clears hold", tc.name)
		}
		if !store.IsDigestActive(HashAPIKey(tc.key), true) {
			t.Fatalf("%s: expected IsDigestActive=true once refreshed snapshot clears hold", tc.name)
		}
		if d := store.evaluateSoftQuotaHolds(tc.ck, "", false, false, nowMs, 2); d != nil {
			t.Fatalf("%s: evaluateSoftQuotaHolds with empty model after cleared snapshot = %+v, want nil", tc.name, d)
		}
		// Real WS upgrade through Proxy must succeed with 101 Switching Protocols!
		addr := strings.TrimPrefix(gwSrv.URL, "http://")
		c, err := net.DialTimeout("tcp", addr, 2*time.Second)
		if err != nil {
			t.Fatalf("%s dial %s: %v", tc.name, addr, err)
		}
		reqStr := fmt.Sprintf(
			"GET /v1/realtime HTTP/1.1\r\nHost: %s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nAuthorization: Bearer %s\r\n\r\n",
			addr, tc.key,
		)
		if _, err := io.WriteString(c, reqStr); err != nil {
			_ = c.Close()
			t.Fatalf("%s write ws: %v", tc.name, err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(c), nil)
		if err != nil {
			_ = c.Close()
			t.Fatalf("%s read ws resp: %v", tc.name, err)
		}
		_ = resp.Body.Close()
		_ = c.Close()
		if resp.StatusCode != http.StatusSwitchingProtocols {
			t.Fatalf("%s WS upgrade status = %d, want 101 Switching Protocols", tc.name, resp.StatusCode)
		}

		// Non-model HTTP requests must succeed without forced model extraction or 429!
		for _, req := range []*http.Request{
			httptest.NewRequest(http.MethodGet, "/v1/other", nil),
			httptest.NewRequest(http.MethodPost, "/v1/files", strings.NewReader("multipart-like-payload")),
			httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"messages":[{"role":"user","content":"hi"}]}`)),
		} {
			req.Header.Set("Authorization", "Bearer "+tc.key)
			dec := store.EvaluateRequest(req)
			if !dec.Allowed {
				t.Fatalf("%s non-model HTTP %s %s after hold expiry = %+v, want allowed", tc.name, req.Method, req.URL.Path, dec)
			}
			if dec.Release != nil {
				dec.Release()
			}
		}

		// Request for previously held model must also succeed.
		modelReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o"}`))
		modelReq.Header.Set("Authorization", "Bearer "+tc.key)
		if dec := store.EvaluateRequest(modelReq); !dec.Allowed {
			t.Fatalf("%s gpt-4o after hold expiry = %+v, want allowed", tc.name, dec)
		} else if dec.Release != nil {
			dec.Release()
		}
	}
}

func TestStage4WindowSpecEditVsClockRollback(t *testing.T) {
	t.Parallel()

	const (
		editRuleID      = "12341234123412341234123412341234"
		editPoolRuleID  = "56785678567856785678567856785678"
		editPoolID      = "77771111777711117777111177771111"
		calendarTZ      = "America/New_York"
		testModelString = "gpt-4o"
	)
	nyLoc, err := time.LoadLocation(calendarTZ)
	if err != nil {
		t.Fatalf("LoadLocation(%q): %v", calendarTZ, err)
	}

	makeKeyReq := func(secret string) *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"`+testModelString+`"}`))
		req.Header.Set("Authorization", "Bearer "+secret)
		return req
	}

	newManagedStore := func(t *testing.T, durability string, nowFn func() time.Time) (*PolicyStore, string) {
		t.Helper()
		var opts []PolicyStoreOption
		opts = append(opts, WithPolicyClock(nowFn), WithPolicyFailClosedOnUnknown(true))
		dir := ""
		if durability == QuotaDurabilityCrashDurable {
			dir = filepath.Join(t.TempDir(), "durable-state")
			opts = append(opts, WithDurableStateDir(dir))
		}
		store := NewPolicyStore(nil, opts...)
		t.Cleanup(func() { _ = store.Close() })
		return store, dir
	}

	t.Run("fixed_1h_exhausted_widened_to_24h_and_daily_to_monthly", func(t *testing.T) {
		t.Parallel()
		dayStart := time.Date(2026, 5, 10, 0, 0, 0, 0, time.UTC)
		hour17Start := dayStart.Add(17 * time.Hour)
		monthStart := time.Date(2026, 5, 1, 0, 0, 0, 0, nyLoc)
		monthEnd := time.Date(2026, 6, 1, 0, 0, 0, 0, nyLoc)

		for _, durability := range []string{QuotaDurabilityRuntimeLocal, QuotaDurabilityCrashDurable} {
			t.Run(durability+"_midwindow_and_post_expiry", func(t *testing.T) {
				t.Parallel()

				// Case A: Mid-window widening at 17:30 (while [17:00, 18:00) has NOT expired yet).
				var mu sync.Mutex
				now := hour17Start.Add(10 * time.Minute) // 17:10
				getNow := func() time.Time {
					mu.Lock()
					defer mu.Unlock()
					return now
				}
				setNow := func(next time.Time) {
					mu.Lock()
					now = next
					mu.Unlock()
				}

				store, dir := newManagedStore(t, durability, getNow)
				secret := "sk-widen-mid-" + durability
				poolSecret := "sk-widen-pool-" + durability
				buildSnap := func(rev int64, limit int64, win QuotaWindowSpec, cur time.Time) PolicySnapshot {
					return PolicySnapshot{
						SchemaVersion:  PolicySnapshotSchemaVersion,
						InstallationID: "inst-widen-mid",
						Generation:     "gen-widen-mid",
						RestoreEpoch:   1,
						Revision:       rev,
						GeneratedAtMs:  cur.UnixMilli(),
						ExpiresAtMs:    cur.Add(5 * time.Minute).UnixMilli(),
						Pools: []PolicySnapshotSharedPool{{
							PoolID:       editPoolID,
							PoolRevision: rev,
							RequestQuota: []KeyRequestQuotaRule{{
								RuleID:      editPoolRuleID,
								Enforcement: QuotaEnforcementHard,
								Durability:  durability,
								Limit:       limit,
								Window:      win,
							}},
						}},
						Keys: []PolicyKeyEntry{
							{
								KeyID:     "key-widen-personal",
								KeyDigest: HashAPIKey(secret),
								Lifecycle: KeyLifecycleActive,
								RequestQuota: &KeyRequestQuotaSpec{
									PolicyID:       testPolicyID1,
									PolicyRevision: rev,
									Rules: []KeyRequestQuotaRule{{
										RuleID:      editRuleID,
										Enforcement: QuotaEnforcementHard,
										Durability:  durability,
										Limit:       limit,
										Window:      win,
									}},
								},
							},
							{
								KeyID:     "key-widen-pool",
								KeyDigest: HashAPIKey(poolSecret),
								Lifecycle: KeyLifecycleActive,
								PoolIDs:   []string{editPoolID},
							},
						},
					}
				}

				w1h := QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: int64(time.Hour / time.Millisecond), AnchorMs: dayStart.UnixMilli()}
				if err := store.Apply(buildSnap(1, 1, w1h, getNow())); err != nil {
					t.Fatalf("Apply rev1: %v", err)
				}
				for _, sec := range []string{secret, poolSecret} {
					if dec := store.EvaluateRequest(makeKeyReq(sec)); !dec.Allowed {
						t.Fatalf("initial req (%s) denied: %+v", sec, dec)
					}
					if dec := store.EvaluateRequest(makeKeyReq(sec)); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests {
						t.Fatalf("expected 429 after exhausting 1h rule (%s), got %+v", sec, dec)
					}
				}

				// Advance to 17:30 (still inside [17:00, 18:00)) and widen the SAME RuleIDs to 24h [00:00, 24:00), limit=2.
				setNow(hour17Start.Add(30 * time.Minute))
				w24h := QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: int64(24 * time.Hour / time.Millisecond), AnchorMs: dayStart.UnixMilli()}
				if err := store.Apply(buildSnap(2, 2, w24h, getNow())); err != nil {
					t.Fatalf("Apply rev2 (24h): %v", err)
				}
				for _, sec := range []string{secret, poolSecret} {
					for i := range 2 {
						if dec := store.EvaluateRequest(makeKeyReq(sec)); !dec.Allowed {
							t.Fatalf("widened 24h req %d (%s) at 17:30 denied (must not inherit count or clamp to 1h): %+v", i+1, sec, dec)
						}
					}
					dec3 := store.EvaluateRequest(makeKeyReq(sec))
					if dec3.Allowed || dec3.StatusCode != http.StatusTooManyRequests {
						t.Fatalf("3rd req (%s) after exhausting widened limit=2 expected 429, got %+v", sec, dec3)
					}
					if dec3.WindowStartMs != dayStart.UnixMilli() || dec3.WindowEndMs != dayStart.Add(24*time.Hour).UnixMilli() {
						t.Fatalf("widened 24h window (%s) = [%d, %d), want [%d, %d)", sec, dec3.WindowStartMs, dec3.WindowEndMs, dayStart.UnixMilli(), dayStart.Add(24*time.Hour).UnixMilli())
					}
				}
				if durability == QuotaDurabilityCrashDurable {
					_ = store.Close()
					reopened := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(getNow), WithPolicyFailClosedOnUnknown(true))
					defer func() { _ = reopened.Close() }()
					if err := reopened.Apply(buildSnap(2, 2, w24h, getNow())); err != nil {
						t.Fatalf("reopened.Apply: %v", err)
					}
					for _, sec := range []string{secret, poolSecret} {
						dec := reopened.EvaluateRequest(makeKeyReq(sec))
						if dec.Allowed || dec.StatusCode != http.StatusTooManyRequests || dec.WindowEndMs != dayStart.Add(24*time.Hour).UnixMilli() {
							t.Fatalf("reopened widened 24h (%s) = %+v, want 429 on 24h window", sec, dec)
						}
					}
				}

				// Case B: Daily 24h exhausted -> edited mid-window to 1 calendar month on SAME RuleID.
				setNow(hour17Start.Add(40 * time.Minute))
				storeCal, _ := newManagedStore(t, durability, getNow)
				if err := storeCal.Apply(buildSnap(1, 1, w24h, getNow())); err != nil {
					t.Fatalf("storeCal Apply rev1: %v", err)
				}
				if dec := storeCal.EvaluateRequest(makeKeyReq(secret)); !dec.Allowed {
					t.Fatalf("storeCal initial 24h req denied: %+v", dec)
				}
				if dec := storeCal.EvaluateRequest(makeKeyReq(secret)); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests {
					t.Fatalf("storeCal expected 429 before monthly edit, got %+v", dec)
				}
				wMonthly := QuotaWindowSpec{
					Kind:           QuotaWindowKindFixed,
					CalendarMonths: 1,
					AnchorMs:       monthStart.UnixMilli(),
					Timezone:       calendarTZ,
				}
				if err := storeCal.Apply(buildSnap(2, 2, wMonthly, getNow())); err != nil {
					t.Fatalf("storeCal Apply rev2 (monthly): %v", err)
				}
				for i := range 2 {
					if dec := storeCal.EvaluateRequest(makeKeyReq(secret)); !dec.Allowed {
						t.Fatalf("storeCal monthly req %d denied: %+v", i+1, dec)
					}
				}
				decCal := storeCal.EvaluateRequest(makeKeyReq(secret))
				if decCal.Allowed || decCal.StatusCode != http.StatusTooManyRequests ||
					decCal.WindowStartMs != monthStart.UnixMilli() || decCal.WindowEndMs != monthEnd.UnixMilli() {
					t.Fatalf("storeCal monthly 3rd req = %+v, want 429 on [%d, %d)", decCal, monthStart.UnixMilli(), monthEnd.UnixMilli())
				}

				// Case C: Fixed 1h exhausted at 17:10 -> widened to 24h AFTER 18:05 (1h window already expired).
				setNow(hour17Start.Add(10 * time.Minute))
				storePost, _ := newManagedStore(t, durability, getNow)
				if err := storePost.Apply(buildSnap(1, 1, w1h, getNow())); err != nil {
					t.Fatalf("storePost Apply rev1: %v", err)
				}
				if dec := storePost.EvaluateRequest(makeKeyReq(secret)); !dec.Allowed {
					t.Fatalf("storePost initial 1h req denied: %+v", dec)
				}
				setNow(hour17Start.Add(65 * time.Minute)) // 18:05
				if err := storePost.Apply(buildSnap(2, 2, w24h, getNow())); err != nil {
					t.Fatalf("storePost Apply rev2 at 18:05: %v", err)
				}
				for i := range 2 {
					if dec := storePost.EvaluateRequest(makeKeyReq(secret)); !dec.Allowed {
						t.Fatalf("storePost 24h req %d at 18:05 denied: %+v", i+1, dec)
					}
				}
				if dec := storePost.EvaluateRequest(makeKeyReq(secret)); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests {
					t.Fatalf("storePost 3rd req at 18:05 expected 429, got %+v", dec)
				}
			})
		}
	})

	t.Run("cross_kind_rule_edits_on_same_rule_id_leak_zero_state", func(t *testing.T) {
		t.Parallel()
		dayStart := time.Date(2026, 5, 11, 0, 0, 0, 0, time.UTC)
		t17 := dayStart.Add(17 * time.Hour)

		type transitionCase struct {
			name        string
			firstRule   func() KeyRequestQuotaRule
			firstStart  time.Time
			secondRule  func() KeyRequestQuotaRule
			secondStart time.Time
		}
		hourMs := int64(time.Hour / time.Millisecond)
		dayMs := int64(24 * time.Hour / time.Millisecond)
		cases := []transitionCase{
			{
				name: "fixed_to_lifetime",
				firstRule: func() KeyRequestQuotaRule {
					return KeyRequestQuotaRule{
						RuleID:      editRuleID,
						Enforcement: QuotaEnforcementHard,
						Limit:       2,
						Window:      QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: hourMs, AnchorMs: dayStart.UnixMilli()},
					}
				},
				firstStart: t17.Add(10 * time.Minute),
				secondRule: func() KeyRequestQuotaRule {
					return KeyRequestQuotaRule{
						RuleID:      editRuleID,
						Enforcement: QuotaEnforcementHard,
						Limit:       2,
						Window:      QuotaWindowSpec{Kind: QuotaWindowKindLifetime},
					}
				},
				secondStart: t17.Add(20 * time.Minute),
			},
			{
				name: "first_use_to_fixed",
				firstRule: func() KeyRequestQuotaRule {
					return KeyRequestQuotaRule{
						RuleID:      editRuleID,
						Enforcement: QuotaEnforcementHard,
						Limit:       2,
						Window:      QuotaWindowSpec{Kind: QuotaWindowKindFirstUse, DurationMs: hourMs},
					}
				},
				firstStart: t17.Add(10 * time.Minute),
				secondRule: func() KeyRequestQuotaRule {
					return KeyRequestQuotaRule{
						RuleID:      editRuleID,
						Enforcement: QuotaEnforcementHard,
						Limit:       2,
						Window:      QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: dayMs, AnchorMs: dayStart.UnixMilli()},
					}
				},
				secondStart: t17.Add(25 * time.Minute),
			},
			{
				name: "fixed_to_rolling",
				firstRule: func() KeyRequestQuotaRule {
					return KeyRequestQuotaRule{
						RuleID:      editRuleID,
						Enforcement: QuotaEnforcementHard,
						Limit:       2,
						Window:      QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: hourMs, AnchorMs: dayStart.UnixMilli()},
					}
				},
				firstStart: t17.Add(10 * time.Minute),
				secondRule: func() KeyRequestQuotaRule {
					return KeyRequestQuotaRule{
						RuleID:      editRuleID,
						Enforcement: QuotaEnforcementHard,
						Limit:       2,
						Window:      QuotaWindowSpec{Kind: QuotaWindowKindRolling, DurationMs: 60_000},
					}
				},
				secondStart: t17.Add(15 * time.Minute),
			},
			{
				name: "rolling_60s_to_rolling_120s",
				firstRule: func() KeyRequestQuotaRule {
					return KeyRequestQuotaRule{
						RuleID:      editRuleID,
						Enforcement: QuotaEnforcementHard,
						Limit:       2,
						Window:      QuotaWindowSpec{Kind: QuotaWindowKindRolling, DurationMs: 60_000},
					}
				},
				firstStart: t17.Add(10 * time.Minute),
				secondRule: func() KeyRequestQuotaRule {
					return KeyRequestQuotaRule{
						RuleID:      editRuleID,
						Enforcement: QuotaEnforcementHard,
						Limit:       2,
						Window:      QuotaWindowSpec{Kind: QuotaWindowKindRolling, DurationMs: 120_000},
					}
				},
				secondStart: t17.Add(10*time.Minute + 10*time.Second),
			},
		}

		for _, tc := range cases {
			for _, durability := range []string{QuotaDurabilityRuntimeLocal, QuotaDurabilityCrashDurable} {
				t.Run(tc.name+"_"+durability, func(t *testing.T) {
					t.Parallel()
					var mu sync.Mutex
					now := tc.firstStart
					getNow := func() time.Time {
						mu.Lock()
						defer mu.Unlock()
						return now
					}
					setNow := func(next time.Time) {
						mu.Lock()
						now = next
						mu.Unlock()
					}
					store, dir := newManagedStore(t, durability, getNow)
					secret := "sk-xkind-" + tc.name + "-" + durability
					makeSnap := func(rev int64, rule KeyRequestQuotaRule, cur time.Time) PolicySnapshot {
						rule.Durability = durability
						return PolicySnapshot{
							SchemaVersion:  PolicySnapshotSchemaVersion,
							InstallationID: "inst-xkind",
							Generation:     "gen-xkind",
							RestoreEpoch:   1,
							Revision:       rev,
							GeneratedAtMs:  cur.UnixMilli(),
							ExpiresAtMs:    cur.Add(5 * time.Minute).UnixMilli(),
							Keys: []PolicyKeyEntry{{
								KeyID:     "key-xkind",
								KeyDigest: HashAPIKey(secret),
								Lifecycle: KeyLifecycleActive,
								RequestQuota: &KeyRequestQuotaSpec{
									PolicyID:       testPolicyID1,
									PolicyRevision: rev,
									Rules:          []KeyRequestQuotaRule{rule},
								},
							}},
						}
					}

					if err := store.Apply(makeSnap(1, tc.firstRule(), getNow())); err != nil {
						t.Fatalf("Apply rev1: %v", err)
					}
					for i := range 2 {
						if dec := store.EvaluateRequest(makeKeyReq(secret)); !dec.Allowed {
							t.Fatalf("rev1 req %d denied: %+v", i+1, dec)
						}
					}
					if dec := store.EvaluateRequest(makeKeyReq(secret)); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests {
						t.Fatalf("rev1 expected 429 before edit, got %+v", dec)
					}

					setNow(tc.secondStart)
					if err := store.Apply(makeSnap(2, tc.secondRule(), getNow())); err != nil {
						t.Fatalf("Apply rev2: %v", err)
					}
					// Edited rule with limit=2 MUST have 0 inherited count/timestamps/anchors!
					for i := range 2 {
						if dec := store.EvaluateRequest(makeKeyReq(secret)); !dec.Allowed {
							t.Fatalf("rev2 req %d denied (count/state leaked across %s): %+v", i+1, tc.name, dec)
						}
					}
					if dec := store.EvaluateRequest(makeKeyReq(secret)); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests {
						t.Fatalf("rev2 req 3 expected 429, got %+v", dec)
					}
					if durability == QuotaDurabilityCrashDurable {
						_ = store.Close()
						reopened := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(getNow), WithPolicyFailClosedOnUnknown(true))
						defer func() { _ = reopened.Close() }()
						if err := reopened.Apply(makeSnap(2, tc.secondRule(), getNow())); err != nil {
							t.Fatalf("reopened.Apply: %v", err)
						}
						if dec := reopened.EvaluateRequest(makeKeyReq(secret)); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests {
							t.Fatalf("reopened rev2 expected 429, got %+v", dec)
						}
					}
				})
			}
		}
	})

	t.Run("first_use_duration_edit_on_same_rule_id_resets_anchor_and_count", func(t *testing.T) {
		t.Parallel()
		tStart := time.Date(2026, 5, 12, 17, 0, 0, 0, time.UTC)
		tEdit := tStart.Add(30 * time.Minute) // 17:30

		for _, durability := range []string{QuotaDurabilityRuntimeLocal, QuotaDurabilityCrashDurable} {
			t.Run(durability, func(t *testing.T) {
				t.Parallel()
				var mu sync.Mutex
				now := tStart
				getNow := func() time.Time {
					mu.Lock()
					defer mu.Unlock()
					return now
				}
				setNow := func(next time.Time) {
					mu.Lock()
					now = next
					mu.Unlock()
				}
				store, dir := newManagedStore(t, durability, getNow)
				secret := "sk-fu-edit-" + durability
				poolSecret := "sk-fu-pool-edit-" + durability
				makeSnap := func(rev int64, dur time.Duration, limit int64, cur time.Time) PolicySnapshot {
					win := QuotaWindowSpec{Kind: QuotaWindowKindFirstUse, DurationMs: int64(dur / time.Millisecond)}
					return PolicySnapshot{
						SchemaVersion:  PolicySnapshotSchemaVersion,
						InstallationID: "inst-fu-edit",
						Generation:     "gen-fu-edit",
						RestoreEpoch:   1,
						Revision:       rev,
						GeneratedAtMs:  cur.UnixMilli(),
						ExpiresAtMs:    cur.Add(5 * time.Minute).UnixMilli(),
						Pools: []PolicySnapshotSharedPool{{
							PoolID:       editPoolID,
							PoolRevision: rev,
							RequestQuota: []KeyRequestQuotaRule{{
								RuleID:      editPoolRuleID,
								Enforcement: QuotaEnforcementHard,
								Durability:  durability,
								Limit:       limit,
								Window:      win,
							}},
						}},
						Keys: []PolicyKeyEntry{
							{
								KeyID:     "key-fu-personal",
								KeyDigest: HashAPIKey(secret),
								Lifecycle: KeyLifecycleActive,
								RequestQuota: &KeyRequestQuotaSpec{
									PolicyID:       testPolicyID1,
									PolicyRevision: rev,
									Rules: []KeyRequestQuotaRule{{
										RuleID:      editRuleID,
										Enforcement: QuotaEnforcementHard,
										Durability:  durability,
										Limit:       limit,
										Window:      win,
									}},
								},
							},
							{
								KeyID:     "key-fu-pool",
								KeyDigest: HashAPIKey(poolSecret),
								Lifecycle: KeyLifecycleActive,
								PoolIDs:   []string{editPoolID},
							},
						},
					}
				}

				if err := store.Apply(makeSnap(1, time.Hour, 1, getNow())); err != nil {
					t.Fatalf("Apply rev1: %v", err)
				}
				// Anchor both personal + pool 1h rules at tStart (17:00) and exhaust limit=1.
				for _, sec := range []string{secret, poolSecret} {
					if dec := store.EvaluateRequest(makeKeyReq(sec)); !dec.Allowed {
						t.Fatalf("rev1 req (%s) denied: %+v", sec, dec)
					}
					if dec := store.EvaluateRequest(makeKeyReq(sec)); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests {
						t.Fatalf("rev1 2nd req (%s) expected 429, got %+v", sec, dec)
					}
				}

				// Edit duration from 1h -> 24h at tEdit (17:30). Must reset anchor to 17:30 and count to 0!
				setNow(tEdit)
				if err := store.Apply(makeSnap(2, 24*time.Hour, 2, getNow())); err != nil {
					t.Fatalf("Apply rev2 (24h): %v", err)
				}
				for _, sec := range []string{secret, poolSecret} {
					if dec := store.EvaluateRequest(makeKeyReq(sec)); !dec.Allowed {
						t.Fatalf("rev2 req1 (%s) at 17:30 denied: %+v", sec, dec)
					}
				}
				setNow(tEdit.Add(1 * time.Minute))
				for _, sec := range []string{secret, poolSecret} {
					if dec := store.EvaluateRequest(makeKeyReq(sec)); !dec.Allowed {
						t.Fatalf("rev2 req2 (%s) denied: %+v", sec, dec)
					}
					dec3 := store.EvaluateRequest(makeKeyReq(sec))
					if dec3.Allowed || dec3.StatusCode != http.StatusTooManyRequests {
						t.Fatalf("rev2 req3 (%s) expected 429, got %+v", sec, dec3)
					}
					if dec3.WindowStartMs != tEdit.UnixMilli() || dec3.WindowEndMs != tEdit.Add(24*time.Hour).UnixMilli() {
						t.Fatalf("rev2 first_use window (%s) = [%d, %d), want new anchor [%d, %d) (must NOT inherit old 17:00 anchor)",
							sec, dec3.WindowStartMs, dec3.WindowEndMs, tEdit.UnixMilli(), tEdit.Add(24*time.Hour).UnixMilli())
					}
				}
				setNow(tEdit)
				if durability == QuotaDurabilityCrashDurable {
					_ = store.Close()
					reopened := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(getNow), WithPolicyFailClosedOnUnknown(true))
					defer func() { _ = reopened.Close() }()
					if err := reopened.Apply(makeSnap(2, 24*time.Hour, 2, getNow())); err != nil {
						t.Fatalf("reopened.Apply: %v", err)
					}
					for _, sec := range []string{secret, poolSecret} {
						dec := reopened.EvaluateRequest(makeKeyReq(sec))
						if dec.Allowed || dec.StatusCode != http.StatusTooManyRequests || dec.WindowStartMs != tEdit.UnixMilli() {
							t.Fatalf("reopened first_use (%s) = %+v, want 429 anchored at tEdit", sec, dec)
						}
					}
				}
			})
		}
	})

	t.Run("same_spec_clock_rollback_clamps_monotonically_personal_and_pool_across_restart", func(t *testing.T) {
		t.Parallel()
		t0 := time.Date(2026, 5, 13, 17, 0, 0, 0, time.UTC)
		tW2 := t0.Add(65 * time.Minute)      // 18:05 (W2 for 1h fixed)
		tBack := t0.Add(30 * time.Minute)    // 17:30 (W1 for 1h fixed)
		tBefore := t0.Add(-20 * time.Minute) // 16:40 (before first_use anchor at 17:00)

		var mu sync.Mutex
		now := tW2
		getNow := func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return now
		}
		setNow := func(next time.Time) {
			mu.Lock()
			now = next
			mu.Unlock()
		}

		dir := filepath.Join(t.TempDir(), "durable-rollback")
		store := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(getNow), WithPolicyFailClosedOnUnknown(true))
		defer func() { _ = store.Close() }()

		const (
			pFixed = "11112222333344441111222233334444"
			pFirst = "22223333444455552222333344445555"
			pRoll  = "33334444555566663333444455556666"
			kFixed = "44445555666677774444555566667777"
			kFirst = "55556666777788885555666677778888"
			kRoll  = "66667777888899996666777788889999"
		)
		makeSnap := func(cur time.Time) PolicySnapshot {
			hourMs := int64(time.Hour / time.Millisecond)
			return PolicySnapshot{
				SchemaVersion:  PolicySnapshotSchemaVersion,
				InstallationID: "inst-same-spec-rb",
				Generation:     "gen-same-spec-rb",
				RestoreEpoch:   1,
				Revision:       1,
				GeneratedAtMs:  cur.UnixMilli(),
				ExpiresAtMs:    cur.Add(5 * time.Minute).UnixMilli(),
				Pools: []PolicySnapshotSharedPool{{
					PoolID:       editPoolID,
					PoolRevision: 1,
					RequestQuota: []KeyRequestQuotaRule{
						{RuleID: pFixed, Enforcement: QuotaEnforcementHard, Durability: QuotaDurabilityCrashDurable, Limit: 2, Window: QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: hourMs, AnchorMs: t0.UnixMilli()}},
						{RuleID: pFirst, Enforcement: QuotaEnforcementHard, Durability: QuotaDurabilityCrashDurable, Limit: 2, Window: QuotaWindowSpec{Kind: QuotaWindowKindFirstUse, DurationMs: hourMs}},
						{RuleID: pRoll, Enforcement: QuotaEnforcementHard, Durability: QuotaDurabilityCrashDurable, Limit: 2, Window: QuotaWindowSpec{Kind: QuotaWindowKindRolling, DurationMs: 60_000}},
					},
				}},
				Keys: []PolicyKeyEntry{
					{
						KeyID:     "key-rb-personal",
						KeyDigest: HashAPIKey("sk-rb-personal"),
						Lifecycle: KeyLifecycleActive,
						RequestQuota: &KeyRequestQuotaSpec{
							PolicyID:       testPolicyID1,
							PolicyRevision: 1,
							Rules: []KeyRequestQuotaRule{
								{RuleID: kFixed, Enforcement: QuotaEnforcementHard, Durability: QuotaDurabilityCrashDurable, Limit: 2, Window: QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: hourMs, AnchorMs: t0.UnixMilli()}},
								{RuleID: kFirst, Enforcement: QuotaEnforcementHard, Durability: QuotaDurabilityCrashDurable, Limit: 2, Window: QuotaWindowSpec{Kind: QuotaWindowKindFirstUse, DurationMs: hourMs}},
								{RuleID: kRoll, Enforcement: QuotaEnforcementHard, Durability: QuotaDurabilityCrashDurable, Limit: 2, Window: QuotaWindowSpec{Kind: QuotaWindowKindRolling, DurationMs: 60_000}},
							},
						},
					},
					{
						KeyID:     "key-rb-pool",
						KeyDigest: HashAPIKey("sk-rb-pool"),
						Lifecycle: KeyLifecycleActive,
						PoolIDs:   []string{editPoolID},
					},
				},
			}
		}

		if err := store.Apply(makeSnap(getNow())); err != nil {
			t.Fatalf("Apply at tW2: %v", err)
		}
		// Consume 1/2 at tW2 (18:05) for both personal & pool.
		for _, sec := range []string{"sk-rb-personal", "sk-rb-pool"} {
			if dec := store.EvaluateRequest(makeKeyReq(sec)); !dec.Allowed {
				t.Fatalf("req1 at tW2 (%s) denied: %+v", sec, dec)
			}
		}
		// Roll clock back to tBack (17:30) and then tBefore (16:40): must preserve 1/2, allow 2/2, reject 3rd with 429!
		setNow(tBack)
		for _, sec := range []string{"sk-rb-personal", "sk-rb-pool"} {
			if dec := store.EvaluateRequest(makeKeyReq(sec)); !dec.Allowed {
				t.Fatalf("req2 at tBack (%s) denied: %+v", sec, dec)
			}
			dec3 := store.EvaluateRequest(makeKeyReq(sec))
			if dec3.Allowed || dec3.StatusCode != http.StatusTooManyRequests {
				t.Fatalf("req3 at tBack (%s) expected 429, got %+v", sec, dec3)
			}
		}

		setNow(tBefore)
		_ = store.Close()
		store2 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(getNow), WithPolicyFailClosedOnUnknown(true))
		defer func() { _ = store2.Close() }()
		if err := store2.Apply(makeSnap(getNow())); err != nil {
			t.Fatalf("store2 Apply under rolled-back clock: %v", err)
		}
		for _, sec := range []string{"sk-rb-personal", "sk-rb-pool"} {
			if dec := store2.EvaluateRequest(makeKeyReq(sec)); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests {
				t.Fatalf("store2 req (%s) under rolled-back clock expected 429, got %+v", sec, dec)
			}
		}
	})
}

func TestStage4SameScopeRevisionRefreshMonotonicUpdatedAtMs(t *testing.T) {
	t.Parallel()

	t1 := time.Date(2026, 5, 14, 12, 0, 0, 0, time.UTC)
	t2 := t1.Add(-1 * time.Hour)
	t3 := t1.Add(-2 * time.Hour)

	var mu sync.Mutex
	now := t1
	getNow := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	setNow := func(next time.Time) {
		mu.Lock()
		now = next
		mu.Unlock()
	}

	dir := filepath.Join(t.TempDir(), "durable-p2")
	store := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(getNow), WithPolicyFailClosedOnUnknown(true))
	defer func() { _ = store.Close() }()

	secret := "sk-p2-updated-at"
	makeSnap := func(rev int64, cur time.Time) PolicySnapshot {
		return PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-p2-upd",
			Generation:     "gen-p2-upd",
			RestoreEpoch:   1,
			Revision:       rev,
			GeneratedAtMs:  cur.UnixMilli(),
			ExpiresAtMs:    cur.Add(5 * time.Minute).UnixMilli(),
			Keys: []PolicyKeyEntry{{
				KeyID:     "key-p2",
				KeyDigest: HashAPIKey(secret),
				Lifecycle: KeyLifecycleActive,
				RequestQuota: &KeyRequestQuotaSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: rev,
					Rules: []KeyRequestQuotaRule{{
						RuleID:      testRuleID1,
						Enforcement: QuotaEnforcementHard,
						Durability:  QuotaDurabilityCrashDurable,
						Limit:       5,
						Window:      QuotaWindowSpec{Kind: QuotaWindowKindLifetime},
					}},
				},
			}},
		}
	}

	if err := store.Apply(makeSnap(1, t1)); err != nil {
		t.Fatalf("Apply rev1: %v", err)
	}
	req1 := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	req1.Header.Set("Authorization", "Bearer "+secret)
	if dec := store.EvaluateRequest(req1); !dec.Allowed {
		t.Fatalf("req1 denied: %+v", dec)
	}

	// Roll host clock backwards to t2 and advance snapshot revision to 2 in the same scope/epoch.
	setNow(t2)
	if err := store.Apply(makeSnap(2, t2)); err != nil {
		t.Fatalf("Apply rev2 under rolled-back clock: %v", err)
	}

	store.durableState.mu.Lock()
	memUpdatedAt := store.durableState.updatedAtMs
	store.durableState.mu.Unlock()
	if memUpdatedAt != t1.UnixMilli() {
		t.Fatalf("in-memory durable updatedAtMs regressed to %d, want monotonic %d", memUpdatedAt, t1.UnixMilli())
	}

	metaRaw, err := os.ReadFile(filepath.Join(dir, durablePolicyMetaFileName))
	if err != nil {
		t.Fatalf("ReadFile(policy-meta.json): %v", err)
	}
	var meta durablePolicyMetaFile
	if err := json.Unmarshal(metaRaw, &meta); err != nil {
		t.Fatalf("Unmarshal policy-meta.json: %v", err)
	}
	if meta.LastAppliedRevision != 2 || meta.UpdatedAtMs != t1.UnixMilli() {
		t.Fatalf("policy-meta.json = %+v, want rev=2 updatedAtMs=%d", meta, t1.UnixMilli())
	}

	stateRaw, err := os.ReadFile(filepath.Join(dir, durableQuotaStateFileName))
	if err != nil {
		t.Fatalf("ReadFile(quota-state.json): %v", err)
	}
	var state durableQuotaStateFile
	if err := json.Unmarshal(stateRaw, &state); err != nil {
		t.Fatalf("Unmarshal quota-state.json: %v", err)
	}
	if state.LastAppliedRevision != 2 || state.UpdatedAtMs != t1.UnixMilli() || len(state.Entries) != 1 || state.Entries[0].Count != 1 {
		t.Fatalf("quota-state.json = %+v, want rev=2 updatedAtMs=%d count=1", state, t1.UnixMilli())
	}

	// Also verify same-scope same-epoch metadata HWM advancement under persistUncertain/ledgerCorrupt never regresses updatedAtMs.
	store.durableState.mu.Lock()
	store.durableState.initFailed = true
	store.durableState.ledgerCorrupt = true
	store.durableState.mu.Unlock()
	setNow(t3)
	if err := store.Apply(makeSnap(3, t3)); err != nil {
		t.Fatalf("Apply rev3 under ledgerCorrupt + rolled-back clock: %v", err)
	}
	metaRaw3, err := os.ReadFile(filepath.Join(dir, durablePolicyMetaFileName))
	if err != nil {
		t.Fatalf("ReadFile(policy-meta.json rev3): %v", err)
	}
	var meta3 durablePolicyMetaFile
	if err := json.Unmarshal(metaRaw3, &meta3); err != nil {
		t.Fatalf("Unmarshal policy-meta.json rev3: %v", err)
	}
	if meta3.LastAppliedRevision != 3 || meta3.UpdatedAtMs != t1.UnixMilli() {
		t.Fatalf("policy-meta.json rev3 = %+v, want rev=3 updatedAtMs=%d", meta3, t1.UnixMilli())
	}
}

func TestStage4StaleQuotaRetryMultiLayerRateAndConcurrencyNoDoubleChargeOrLeak(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_600_000_000)
	dir := filepath.Join(t.TempDir(), "durable-retry-layers")
	store := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
	defer func() { _ = store.Close() }()

	const (
		secret       = "sk-stage4-stale-layers"
		modelName    = "gpt-4o"
		modelRuleID  = "10101010101010101010101010101010"
		quotaRuleID  = "20202020202020202020202020202020"
		clientIPAddr = "198.51.100.42:44321"
	)
	makeSnap := func(rev int64) PolicySnapshot {
		return PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-retry-layers",
			Generation:     "gen-retry-layers",
			RestoreEpoch:   1,
			Revision:       rev,
			GeneratedAtMs:  now.UnixMilli(),
			ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
			GlobalTraffic: &GlobalTrafficLimits{
				MaxConcurrentRequests: 1,
				GlobalRPM:             60,
				GlobalBurst:           2,
				GlobalRPS:             1,
				GlobalRPSBurst:        2,
				IPMaxConcurrent:       1,
				IPRPM:                 60,
				IPBurst:               2,
				IPRPS:                 1,
				IPRPSBurst:            2,
			},
			Keys: []PolicyKeyEntry{{
				KeyID:     "key-retry-layers",
				KeyDigest: HashAPIKey(secret),
				Lifecycle: KeyLifecycleActive,
				Traffic: &KeyTrafficLimits{
					PolicyID:       testPolicyID1,
					PolicyRevision: rev,
					RPM:            60,
					Burst:          2,
					RPS:            1,
					RPSBurst:       2,
					MaxConcurrent:  1,
					ModelLimits: []ModelTrafficSpec{{
						RuleID:        modelRuleID,
						Model:         modelName,
						RPM:           60,
						Burst:         2,
						RPS:           1,
						RPSBurst:      2,
						MaxConcurrent: 1,
					}},
				},
				RequestQuota: &KeyRequestQuotaSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: rev,
					Rules: []KeyRequestQuotaRule{{
						RuleID:      quotaRuleID,
						Enforcement: QuotaEnforcementHard,
						Durability:  QuotaDurabilityCrashDurable,
						Limit:       5,
						Window:      QuotaWindowSpec{Kind: QuotaWindowKindLifetime},
					}},
				},
			}},
		}
	}

	if err := store.Apply(makeSnap(1)); err != nil {
		t.Fatalf("Apply rev1: %v", err)
	}

	var hooked atomic.Bool
	store.testBeforeQuotaLock = func() {
		if hooked.CompareAndSwap(false, true) {
			if err := store.Apply(makeSnap(2)); err != nil {
				t.Errorf("concurrent Apply rev2 failed: %v", err)
			}
		}
	}

	mkReq := func() *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"`+modelName+`"}`))
		req.Header.Set("Authorization", "Bearer "+secret)
		req.RemoteAddr = clientIPAddr
		return req
	}

	// Request 1 hits rev1 -> stale retry -> succeeds on rev2. Must consume ONLY 1 token across
	// Global, IP, Key, and Model RPM/RPS (out of Burst=2) and leak 0 concurrency slots!
	dec1 := store.EvaluateRequest(mkReq())
	if !dec1.Allowed || dec1.Revision != 2 {
		t.Fatalf("req1 expected allowed on rev 2, got %+v", dec1)
	}
	if dec1.Release != nil {
		dec1.Release()
	}
	store.testBeforeQuotaLock = nil

	// Request 2 MUST succeed (proving Burst=2 had 1 full token left across ALL 4 layers, AND concurrency slot=1 was released).
	dec2 := store.EvaluateRequest(mkReq())
	if !dec2.Allowed {
		t.Fatalf("req2 expected allowed (burst=2, only 1 consumed by req1+retry), got %+v", dec2)
	}
	if dec2.Release != nil {
		dec2.Release()
	}

	// Request 3 MUST fail 429 rate-limit (proving both tokens of Burst=2 are now spent), leaving 0 active in-flight.
	if dec3 := store.EvaluateRequest(mkReq()); dec3.Allowed || dec3.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("req3 expected 429 rate-limit after spending burst=2, got %+v", dec3)
	}
	if diag := store.Diagnostics(); diag.ActiveInFlight != 0 {
		t.Fatalf("expected ActiveInFlight=0 after all requests, got %d", diag.ActiveInFlight)
	}

	// Also verify pre-rename durable failure refunds ALL 4 rate-limit layers (Global/IP/Key/Model) and releases concurrency!
	now = now.Add(time.Minute) // refill full Burst=2 at all 4 layers
	store.durableState.setTestHooks(nil, nil, func() error { return errors.New("injected beforeStateRename") }, nil, nil)
	if decFail := store.EvaluateRequest(mkReq()); decFail.Allowed || decFail.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on pre-rename durable failure, got %+v", decFail)
	}
	store.durableState.setTestHooks(nil, nil, nil, nil, nil)
	for i := range 2 {
		decOK := store.EvaluateRequest(mkReq())
		if !decOK.Allowed {
			t.Fatalf("req %d after pre-rename durable failure refund denied: %+v", i+1, decOK)
		}
		if decOK.Release != nil {
			decOK.Release()
		}
	}
	if diag := store.Diagnostics(); diag.ActiveInFlight != 0 {
		t.Fatalf("expected ActiveInFlight=0 after refund verification, got %d", diag.ActiveInFlight)
	}
}

func TestStage4ClockHighWaterPoolsSoftHoldsAndTTL(t *testing.T) {
	t.Parallel()

	const (
		poolID     = "88881111888811118888111188881111"
		pFixedID   = "88882222888822228888222288882222"
		pFirstID   = "88883333888833338888333388883333"
		pRollingID = "88884444888844448888444488884444"
		softRuleID = "88885555888855558888555588885555"
	)

	t.Run("shared_pool_fixed_first_use_rolling_clock_rollback_across_prune_and_restart", func(t *testing.T) {
		t.Parallel()
		tAnchor := time.Unix(1_700_000_000, 0).UTC()
		w1Time := tAnchor.Add(10 * time.Second)   // W1 [0s, 60s)
		w2Time := tAnchor.Add(75 * time.Second)   // W2 [60s, 120s), also > 60s rolling expiry from w1Time
		rollback := tAnchor.Add(20 * time.Second) // rolled back into W1
		w2StartMs := tAnchor.Add(60 * time.Second).UnixMilli()

		var mu sync.Mutex
		now := w1Time
		getNow := func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return now
		}
		setNow := func(next time.Time) {
			mu.Lock()
			now = next
			mu.Unlock()
		}

		dir := filepath.Join(t.TempDir(), "pool-hwm")
		store := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(getNow), WithPolicyFailClosedOnUnknown(true))
		closed := false
		defer func() {
			if !closed {
				_ = store.Close()
			}
		}()

		const (
			secA = "sk-pool-hwm-member-a"
			secB = "sk-pool-hwm-member-b"
		)
		makeSnap := func(rev int64, includeFirstUse bool, cur time.Time) PolicySnapshot {
			rules := []KeyRequestQuotaRule{
				{RuleID: pFixedID, Enforcement: QuotaEnforcementHard, Durability: QuotaDurabilityCrashDurable, Limit: 1, Window: QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 60_000, AnchorMs: tAnchor.UnixMilli()}},
				{RuleID: pRollingID, Enforcement: QuotaEnforcementHard, Durability: QuotaDurabilityCrashDurable, Limit: 1, Window: QuotaWindowSpec{Kind: QuotaWindowKindRolling, DurationMs: 60_000}},
			}
			if includeFirstUse {
				rules = append(rules, KeyRequestQuotaRule{
					RuleID: pFirstID, Enforcement: QuotaEnforcementHard, Durability: QuotaDurabilityCrashDurable, Limit: 1, Window: QuotaWindowSpec{Kind: QuotaWindowKindFirstUse, DurationMs: 60_000},
				})
			}
			return PolicySnapshot{
				SchemaVersion:  PolicySnapshotSchemaVersion,
				InstallationID: "inst-pool-hwm",
				Generation:     "gen-pool-hwm",
				RestoreEpoch:   1,
				Revision:       rev,
				GeneratedAtMs:  cur.UnixMilli(),
				ExpiresAtMs:    cur.Add(5 * time.Minute).UnixMilli(),
				Pools: []PolicySnapshotSharedPool{{
					PoolID:       poolID,
					PoolRevision: rev,
					RequestQuota: rules,
				}},
				Keys: []PolicyKeyEntry{
					{KeyID: "key-pool-a", KeyDigest: HashAPIKey(secA), Lifecycle: KeyLifecycleActive, PoolIDs: []string{poolID}},
					{KeyID: "key-pool-b", KeyDigest: HashAPIKey(secB), Lifecycle: KeyLifecycleActive, PoolIDs: []string{poolID}},
				},
			}
		}
		send := func(s *PolicyStore, sec string) PolicyDecision {
			req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			req.Header.Set("Authorization", "Bearer "+sec)
			dec := s.EvaluateRequest(req)
			if dec.Release != nil {
				dec.Release()
			}
			return dec
		}

		// W1: Member A consumes fixed+rolling pool quota.
		if err := store.Apply(makeSnap(1, false, getNow())); err != nil {
			t.Fatalf("Apply(rev=1): %v", err)
		}
		if dec := send(store, secA); !dec.Allowed {
			t.Fatalf("Member A W1 req denied: %+v", dec)
		}

		// Advance to W2 (w2Time), refresh snapshot introducing un-anchored first_use pool rule + pruning W1 fixed/rolling.
		setNow(w2Time)
		if err := store.Apply(makeSnap(2, true, getNow())); err != nil {
			t.Fatalf("Apply(rev=2) at W2: %v", err)
		}

		// Roll host clock back to W1 (rollback = 20s) BEFORE Member B uses the pool!
		setNow(rollback)
		if dec := send(store, secB); !dec.Allowed {
			t.Fatalf("Member B W2 req at rolled-back clock denied: %+v", dec)
		}
		// Second request by Member B MUST fail 429 in W2 (windowStartMs == 60s), and first_use + rolling MUST stamp at >= w2Time!
		decBlocked := send(store, secB)
		if decBlocked.Allowed || decBlocked.StatusCode != http.StatusTooManyRequests || decBlocked.WindowStartMs != w2StartMs {
			t.Fatalf("expected 429 in W2 (windowStartMs=%d) at rolled-back clock, got %+v", w2StartMs, decBlocked)
		}

		rawState, err := os.ReadFile(filepath.Join(dir, durableQuotaStateFileName))
		if err != nil {
			t.Fatalf("ReadFile(quota-state.json): %v", err)
		}
		parsedState, err := decodeDurableQuotaStateFile(rawState)
		if err != nil {
			t.Fatalf("decodeDurableQuotaStateFile: %v", err)
		}
		if parsedState.ClockHighWaterMs < w2Time.UnixMilli() {
			t.Fatalf("expected ClockHighWaterMs >= %d, got %d", w2Time.UnixMilli(), parsedState.ClockHighWaterMs)
		}
		for _, e := range parsedState.Entries {
			if e.ScopeType != QuotaScopeTypePool || e.ScopeID != poolID {
				continue
			}
			if e.Kind == QuotaWindowKindFirstUse && e.FirstUseAnchorMs < w2Time.UnixMilli() {
				t.Fatalf("pool first_use anchor initialized at %d < effectiveNowMs %d", e.FirstUseAnchorMs, w2Time.UnixMilli())
			}
			if e.Kind == QuotaWindowKindRolling && (len(e.Timestamps) != 1 || e.Timestamps[0] < w2Time.UnixMilli()) {
				t.Fatalf("pool rolling timestamps = %v, want stamped >= effectiveNowMs %d", e.Timestamps, w2Time.UnixMilli())
			}
		}

		// Durable restart while clock is still rolled back preserves W2 exhaustion.
		_ = store.Close()
		closed = true
		store2 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(getNow), WithPolicyFailClosedOnUnknown(true))
		defer func() { _ = store2.Close() }()
		if err := store2.Apply(makeSnap(2, true, getNow())); err != nil {
			t.Fatalf("store2.Apply at rolled-back clock: %v", err)
		}
		if dec := send(store2, secA); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests || dec.WindowStartMs != w2StartMs {
			t.Fatalf("store2 Member A at rolled-back clock expected 429 in W2, got %+v", dec)
		}
		// Advancing to rollback+60s (< w2Time+60s) must NOT early-expire rolling; w2Time+60s releases rolling (while fixed moves to W3).
		setNow(rollback.Add(60 * time.Second))
		if dec := send(store2, secB); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("expected 429 at rollback+60s before effectiveNowMs+60s, got %+v", dec)
		}
		setNow(w2Time.Add(60 * time.Second))
		if dec := send(store2, secB); !dec.Allowed {
			t.Fatalf("expected 200 after w2Time+60s natural expiry, got %+v", dec)
		}
	})

	t.Run("snapshot_ttl_and_soft_hold_recovery_use_raw_nowMs_independent_of_clockHighWaterMs", func(t *testing.T) {
		t.Parallel()
		base := time.Unix(1_700_000_000, 0).UTC()
		tHigh := base.Add(120 * time.Second)
		tCur := base.Add(10 * time.Second)
		holdResumes := tCur.Add(30 * time.Second) // < tHigh!
		snapExpires := tCur.Add(50 * time.Second) // < tHigh!

		var mu sync.Mutex
		now := tHigh
		getNow := func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return now
		}
		setNow := func(next time.Time) {
			mu.Lock()
			now = next
			mu.Unlock()
		}

		store := NewPolicyStore(nil, WithPolicyClock(getNow), WithPolicyFailClosedOnUnknown(true))
		defer func() { _ = store.Close() }()

		const (
			secHard = "sk-ttl-soft-hard"
			secSoft = "sk-ttl-soft-hold"
		)
		if err := store.Apply(PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-ttl-soft",
			Generation:     "gen-ttl-soft",
			RestoreEpoch:   1,
			Revision:       1,
			GeneratedAtMs:  tHigh.UnixMilli(),
			ExpiresAtMs:    tHigh.Add(4 * time.Minute).UnixMilli(),
			Keys: []PolicyKeyEntry{{
				KeyID:     "k-hard",
				KeyDigest: HashAPIKey(secHard),
				Lifecycle: KeyLifecycleActive,
				RequestQuota: &KeyRequestQuotaSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					Rules: []KeyRequestQuotaRule{{
						RuleID: pFixedID, Enforcement: QuotaEnforcementHard, Durability: QuotaDurabilityRuntimeLocal, Limit: 5,
						Window: QuotaWindowSpec{Kind: QuotaWindowKindLifetime},
					}},
				},
			}},
		}); err != nil {
			t.Fatalf("Apply rev1 at tHigh: %v", err)
		}
		// Elevate PolicyStore.clockHighWaterMs to tHigh.
		reqHard := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		reqHard.Header.Set("Authorization", "Bearer "+secHard)
		if dec := store.EvaluateRequest(reqHard); !dec.Allowed {
			t.Fatalf("reqHard at tHigh denied: %+v", dec)
		}

		// Switch clock to tCur (< holdResumes < snapExpires < tHigh) and apply rev2.
		setNow(tCur)
		if err := store.Apply(PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-ttl-soft",
			Generation:     "gen-ttl-soft",
			RestoreEpoch:   1,
			Revision:       2,
			GeneratedAtMs:  tCur.UnixMilli(),
			ExpiresAtMs:    snapExpires.UnixMilli(),
			Keys: []PolicyKeyEntry{{
				KeyID:     "k-soft",
				KeyDigest: HashAPIKey(secSoft),
				Lifecycle: KeyLifecycleActive,
				SoftQuota: &KeySoftQuotaSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 2,
					Holds: []SoftQuotaHoldSpec{{
						RuleID:         softRuleID,
						Metric:         QuotaMetricToken,
						State:          SoftQuotaStateBlocked,
						Reason:         "token hold until resumesAt",
						CoverageStatus: CoverageStatusComplete,
						Limit:          100,
						Used:           100,
						ResumesAtMs:    holdResumes.UnixMilli(),
					}},
				},
			}},
		}); err != nil {
			t.Fatalf("Apply rev2 at tCur: %v", err)
		}

		sendSoft := func() PolicyDecision {
			req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			req.Header.Set("Authorization", "Bearer "+secSoft)
			return store.EvaluateRequest(req)
		}
		// At tCur (< holdResumes < snapExpires < tHigh):
		// 1. Snapshot MUST NOT be falsely expired by clockHighWaterMs=tHigh.
		// 2. Soft hold MUST remain blocked (429) — NOT falsely recovered by clockHighWaterMs=tHigh!
		if dec := sendSoft(); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests || dec.ErrorCode != "soft_quota_exceeded" {
			t.Fatalf("at tCur expected 429 soft_quota_exceeded (raw nowMs < holdResumes < snapExpires), got %+v", dec)
		}

		// Advance raw nowMs to holdResumes (< snapExpires < tHigh): without a
		// refreshed snapshot, soft hold stays blocked (429, RetryAfter=1) and
		// requests a refresh rather than locally auto-clearing.
		setNow(holdResumes)
		if dec := sendSoft(); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests || dec.ErrorCode != "soft_quota_exceeded" || dec.RetryAfterSeconds != 1 {
			t.Fatalf("at holdResumes without refresh expected 429 soft_quota_exceeded RetryAfter=1, got %+v", dec)
		}
		// Once Manager publishes rev3 with the hold cleared, access restores cleanly.
		if err := store.Apply(PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-ttl-soft",
			Generation:     "gen-ttl-soft",
			RestoreEpoch:   1,
			Revision:       3,
			GeneratedAtMs:  holdResumes.UnixMilli(),
			ExpiresAtMs:    snapExpires.UnixMilli(),
			Keys: []PolicyKeyEntry{{
				KeyID:     "k-soft",
				KeyDigest: HashAPIKey(secSoft),
				Lifecycle: KeyLifecycleActive,
			}},
		}); err != nil {
			t.Fatalf("Apply rev3 cleared soft hold: %v", err)
		}
		if dec := sendSoft(); !dec.Allowed {
			t.Fatalf("at holdResumes after cleared rev3 expected 200 recovery, got %+v", dec)
		}

		// Advance raw nowMs to snapExpires: snapshot expires cleanly 503 policy_snapshot_expired.
		setNow(snapExpires)
		if dec := sendSoft(); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable || dec.ErrorCode != "policy_snapshot_expired" {
			t.Fatalf("at snapExpires expected 503 policy_snapshot_expired, got %+v", dec)
		}
	})
}

func TestStage4PendingRevisionBarrierWithPoolsIPModelWS(t *testing.T) {
	t.Parallel()

	var clockMu sync.Mutex
	now := time.Unix(1_700_000_000, 0).UTC()
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	dir := filepath.Join(t.TempDir(), "stage4-barrier")
	store := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(getNow), WithPolicyFailClosedOnUnknown(true))
	defer func() { _ = store.Close() }()

	const (
		poolID      = "99991111999911119999111199991111"
		poolRuleID  = "99992222999922229999222299992222"
		ipRuleID    = "99993333999933339999333399993333"
		epRuleID    = "99994444999944449999444499994444"
		modelRuleID = "99995555999955559999555599995555"
		aclRuleID   = "99996666999966669999666699996666"
		secPool     = "sk-barrier-pool-key"
		secWS       = "sk-barrier-ws-key"
		clientIP    = "203.0.113.10:12345"
	)
	makeSnap := func(rev int64, poolLimit int64) PolicySnapshot {
		return PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-s4-barrier",
			Generation:     "gen-s4-barrier",
			RestoreEpoch:   1,
			Revision:       rev,
			GeneratedAtMs:  getNow().UnixMilli(),
			ExpiresAtMs:    getNow().Add(5 * time.Minute).UnixMilli(),
			GlobalTraffic: &GlobalTrafficLimits{
				MaxConcurrentRequests: 1,
				GlobalRPM:             60,
				GlobalBurst:           1,
				IPMaxConcurrent:       1,
				IPRPM:                 60,
				IPBurst:               1,
				MaxWSConnections:      1,
			},
			Pools: []PolicySnapshotSharedPool{{
				PoolID:       poolID,
				PoolRevision: rev,
				RequestQuota: []KeyRequestQuotaRule{{
					RuleID: poolRuleID, Enforcement: QuotaEnforcementHard, Durability: QuotaDurabilityCrashDurable, Limit: poolLimit,
					Window: QuotaWindowSpec{Kind: QuotaWindowKindLifetime},
				}},
			}},
			Keys: []PolicyKeyEntry{
				{
					KeyID:     "k-pool-barrier",
					KeyDigest: HashAPIKey(secPool),
					Lifecycle: KeyLifecycleActive,
					PoolIDs:   []string{poolID},
					IPAccess: &KeyIPAccessSpec{
						PolicyID: testPolicyID1, PolicyRevision: rev, RuleID: ipRuleID, Mode: IPAccessModeAllowlist, CIDRs: []string{"203.0.113.0/24"},
					},
					EndpointAccess: &KeyEndpointAccessSpec{
						PolicyID: testPolicyID1, PolicyRevision: rev, RuleID: epRuleID, Mode: EndpointAccessModeAllowlist, Endpoints: []string{"/v1/chat/completions"},
					},
					ModelAccess: &KeyModelAccessSpec{
						PolicyID: testPolicyID1, PolicyRevision: rev, RuleID: aclRuleID, Mode: ModelAccessModeAllowlist, Models: []string{"gpt-4o"},
					},
					Traffic: &KeyTrafficLimits{
						PolicyID: testPolicyID1, PolicyRevision: rev, RPM: 60, Burst: 1, MaxConcurrent: 1,
						ModelLimits: []ModelTrafficSpec{{
							RuleID: modelRuleID, Model: "gpt-4o", RPM: 60, Burst: 1, MaxConcurrent: 1,
						}},
					},
				},
				{
					KeyID:     "k-ws-barrier",
					KeyDigest: HashAPIKey(secWS),
					Lifecycle: KeyLifecycleActive,
					Traffic:   &KeyTrafficLimits{PolicyID: testPolicyID2, PolicyRevision: rev, MaxWSConnections: 1},
				},
			},
		}
	}

	if err := store.Apply(makeSnap(1, 5)); err != nil {
		t.Fatalf("Apply rev1: %v", err)
	}

	// Fail Apply(rev=2) after meta rename, before state rename.
	store.durableState.setTestHooks(nil, func() error {
		return errors.New("injected mid-sync failure")
	}, nil, nil, nil)
	if err := store.Apply(makeSnap(2, 2)); err == nil {
		t.Fatal("expected Apply rev2 failure")
	}

	// Verify shared-pool key (even with denied IP/endpoint/model or valid model) and WS upgrade
	// BOTH fail closed 503 durable_quota_state_unavailable with 0 RPM/concurrency/WS burned or leaked!
	sendPoolReq := func(ip, path, body string) PolicyDecision {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+secPool)
		req.RemoteAddr = ip
		dec := store.EvaluateRequest(req)
		if dec.Release != nil {
			dec.Release()
		}
		return dec
	}
	sendWS := func() PolicyDecision {
		req := httptest.NewRequest(http.MethodGet, "/v1/realtime", nil)
		req.Header.Set("Authorization", "Bearer "+secWS)
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Upgrade", "websocket")
		req.RemoteAddr = clientIP
		dec := store.EvaluateRequest(req)
		if dec.Release != nil {
			dec.Release()
		}
		return dec
	}

	for _, dec := range []PolicyDecision{
		sendPoolReq("198.51.100.9:1111", "/v1/embeddings", `{"model":"forbidden"}`),
		sendPoolReq(clientIP, "/v1/chat/completions", `{"model":"gpt-4o"}`),
	} {
		if dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable || dec.ErrorCode != "durable_quota_state_unavailable" ||
			dec.PoolID != poolID || dec.RuleID != poolRuleID || dec.PolicyRevision != 1 {
			t.Fatalf("pool key barrier decision = %+v, want 503 durable_quota_state_unavailable pool=%s rule=%s rev=1", dec, poolID, poolRuleID)
		}
	}
	if decWS := sendWS(); decWS.Allowed || decWS.StatusCode != http.StatusServiceUnavailable || decWS.ErrorCode != "durable_quota_state_unavailable" {
		t.Fatalf("WS upgrade barrier decision = %+v, want 503 durable_quota_state_unavailable", decWS)
	}

	// Also test mid-Apply beforeApplyPublish deadlock-freedom!
	store.durableState.setTestHooks(nil, nil, nil, nil, nil)
	hookReached := make(chan struct{})
	allowPublish := make(chan struct{})
	var once sync.Once
	store.beforeApplyPublish = func() {
		once.Do(func() {
			close(hookReached)
			<-allowPublish
		})
	}
	applyDone := make(chan error, 1)
	go func() {
		applyDone <- store.Apply(makeSnap(2, 2))
	}()
	<-hookReached
	if dec := sendPoolReq(clientIP, "/v1/chat/completions", `{"model":"gpt-4o"}`); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("mid-Apply pool req expected 503, got %+v", dec)
	}
	if decWS := sendWS(); decWS.Allowed || decWS.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("mid-Apply WS req expected 503, got %+v", decWS)
	}
	close(allowPublish)
	if err := <-applyDone; err != nil {
		t.Fatalf("recovery Apply rev2 failed: %v", err)
	}
	store.beforeApplyPublish = nil

	// All Burst=1 RPM buckets and concurrency=1 / WS=1 slots were completely untouched during the barrier!
	if dec := sendPoolReq(clientIP, "/v1/chat/completions", `{"model":"gpt-4o"}`); !dec.Allowed {
		t.Fatalf("post-recovery pool req expected 200 (Burst=1 unburned), got %+v", dec)
	}
	clockMu.Lock()
	now = now.Add(time.Second) // refill 1 GlobalRPM/IPRPM token for WS upgrade test
	clockMu.Unlock()
	if decWS := sendWS(); !decWS.Allowed {
		t.Fatalf("post-recovery WS req expected 200 (WS=1 unleaked), got %+v", decWS)
	}
	if diag := store.Diagnostics(); diag.ActiveInFlight != 0 || diag.ActiveWSConnections != 0 || diag.RejectedIPACL != 0 || diag.RejectedEndpointACL != 0 || diag.RejectedModelACL != 0 {
		t.Fatalf("unexpected residual state/rejections after barrier recovery: %+v", diag)
	}
}

func TestStage4PersistedRollbackLatchWithPoolsAcrossRestart(t *testing.T) {
	t.Parallel()

	now := time.Unix(1_700_000_000, 0).UTC()
	dir := filepath.Join(t.TempDir(), "pool-rollback-latch")
	const (
		poolID     = "aaaa1111aaaa1111aaaa1111aaaa1111"
		poolRuleID = "aaaa2222aaaa2222aaaa2222aaaa2222"
		secPool    = "sk-pool-rollback-latch"
	)
	makeSnap := func(rev int64, epoch uint64) PolicySnapshot {
		return PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-pool-rb",
			Generation:     "gen-pool-rb",
			RestoreEpoch:   epoch,
			Revision:       rev,
			GeneratedAtMs:  now.UnixMilli(),
			ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
			Pools: []PolicySnapshotSharedPool{{
				PoolID:       poolID,
				PoolRevision: rev,
				RequestQuota: []KeyRequestQuotaRule{{
					RuleID: poolRuleID, Enforcement: QuotaEnforcementHard, Durability: QuotaDurabilityCrashDurable, Limit: 5,
					Window: QuotaWindowSpec{Kind: QuotaWindowKindLifetime},
				}},
			}},
			Keys: []PolicyKeyEntry{{
				KeyID:     "k-pool-rb",
				KeyDigest: HashAPIKey(secPool),
				Lifecycle: KeyLifecycleActive,
				PoolIDs:   []string{poolID},
			}},
		}
	}
	send := func(s *PolicyStore) PolicyDecision {
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req.Header.Set("Authorization", "Bearer "+secPool)
		return s.EvaluateRequest(req)
	}

	s1 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
	if err := s1.Apply(makeSnap(3, 1)); err != nil {
		t.Fatalf("s1 Apply(3, 1): %v", err)
	}
	if dec := send(s1); !dec.Allowed {
		t.Fatalf("s1 req1 denied: %+v", dec)
	}
	_ = s1.Close()

	// Restart and feed rolled-back rev=2 in same epoch=1: must latch rollback on disk and fail closed!
	s2 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
	if err := s2.Apply(makeSnap(2, 1)); err == nil {
		t.Fatal("expected rollback error on Apply(2, 1)")
	}
	if diag := s2.Diagnostics(); !diag.DurableRollbackLatched || diag.DurableRollbackLatchedEpoch != 1 {
		t.Fatalf("expected rollback latched at epoch=1, got %+v", diag)
	}
	// Same-epoch rev=4 refresh MUST NOT clear the rollback latch!
	if err := s2.Apply(makeSnap(4, 1)); err != nil {
		t.Fatalf("s2 Apply(4, 1): %v", err)
	}
	if dec := send(s2); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable || dec.ErrorCode != "durable_quota_state_unavailable" {
		t.Fatalf("expected 503 rollback latch after same-epoch rev=4 refresh, got %+v", dec)
	}
	_ = s2.Close()

	// Another restart with same-epoch rev=5 still remains latched; only epoch=2 clears it while preserving nothing? (new epoch resets counters).
	s3 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
	defer func() { _ = s3.Close() }()
	if diag := s3.Diagnostics(); !diag.DurableRollbackLatched || diag.DurableRollbackLatchedEpoch != 1 || diag.DurableEntryCount != 1 {
		t.Fatalf("expected persisted rollback latch across restart with counter intact, got %+v", diag)
	}
	if err := s3.Apply(makeSnap(5, 1)); err != nil {
		t.Fatalf("s3 Apply(5, 1): %v", err)
	}
	if dec := send(s3); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 after restart + same-epoch rev=5, got %+v", dec)
	}
	if err := s3.Apply(makeSnap(1, 2)); err != nil {
		t.Fatalf("s3 Apply(1, 2) epoch bump: %v", err)
	}
	if diag := s3.Diagnostics(); diag.DurableRollbackLatched || diag.DurableRollbackLatchedEpoch != 0 || !diag.DurableStateHealthy {
		t.Fatalf("expected rollback latch cleared on epoch=2, got %+v", diag)
	}
	if dec := send(s3); !dec.Allowed {
		t.Fatalf("expected 200 after epoch=2 recovery, got %+v", dec)
	}
}

func TestStage4EpochClockResetAndSyncDirRetryRecovery(t *testing.T) {
	t.Parallel()

	const (
		rtRuleID = "bbbb1111bbbb1111bbbb1111bbbb1111"
		cdRuleID = "bbbb2222bbbb2222bbbb2222bbbb2222"
		secRT    = "sk-stage4-rt-clock-reset"
		secCD    = "sk-stage4-cd-clock-reset"
		instID   = "inst-s4-clock-reset"
		genID    = "gen-s4-clock-reset"
		clientIP = "203.0.113.42:12345"
	)
	send := func(s *PolicyStore, sec string) PolicyDecision {
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req.Header.Set("Authorization", "Bearer "+sec)
		req.RemoteAddr = clientIP
		dec := s.EvaluateRequest(req)
		if dec.Release != nil {
			dec.Release()
		}
		return dec
	}

	t.Run("trigger_a_inprocess_pending_epoch_reset_preserves_clock_hwm_for_runtime_local", func(t *testing.T) {
		t.Parallel()
		tAnchor := time.Unix(1_700_000_000, 0).UTC()
		w1 := tAnchor.Add(10 * time.Second)  // W1: [0s, 60s)
		w2 := tAnchor.Add(75 * time.Second)  // W2: [60s, 120s)
		w3 := tAnchor.Add(125 * time.Second) // W3: [120s, 180s)
		w2StartMs := tAnchor.Add(60 * time.Second).UnixMilli()

		var clockMu sync.Mutex
		now := w2
		getNow := func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		}
		setNow := func(next time.Time) {
			clockMu.Lock()
			now = next
			clockMu.Unlock()
		}

		dir := filepath.Join(t.TempDir(), "trigger-a")
		store := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(getNow), WithPolicyFailClosedOnUnknown(true))
		defer func() { _ = store.Close() }()

		makeSnap := func(epoch uint64, rev int64, cur time.Time) PolicySnapshot {
			return PolicySnapshot{
				SchemaVersion:  PolicySnapshotSchemaVersion,
				InstallationID: instID,
				Generation:     genID,
				RestoreEpoch:   epoch,
				Revision:       rev,
				GeneratedAtMs:  cur.UnixMilli(),
				ExpiresAtMs:    cur.Add(5 * time.Minute).UnixMilli(),
				Keys: []PolicyKeyEntry{
					{
						KeyID:     "k-rt",
						KeyDigest: HashAPIKey(secRT),
						Lifecycle: KeyLifecycleActive,
						RequestQuota: &KeyRequestQuotaSpec{
							PolicyID:       testPolicyID1,
							PolicyRevision: rev,
							Rules: []KeyRequestQuotaRule{{
								RuleID: rtRuleID, Enforcement: QuotaEnforcementHard, Durability: QuotaDurabilityRuntimeLocal, Limit: 1,
								Window: QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 60_000, AnchorMs: tAnchor.UnixMilli()},
							}},
						},
					},
					{
						KeyID:     "k-cd",
						KeyDigest: HashAPIKey(secCD),
						Lifecycle: KeyLifecycleActive,
						RequestQuota: &KeyRequestQuotaSpec{
							PolicyID:       testPolicyID2,
							PolicyRevision: rev,
							Rules: []KeyRequestQuotaRule{{
								RuleID: cdRuleID, Enforcement: QuotaEnforcementHard, Durability: QuotaDurabilityCrashDurable, Limit: 5,
								Window: QuotaWindowSpec{Kind: QuotaWindowKindLifetime},
							}},
						},
					},
				},
			}
		}

		if err := store.Apply(makeSnap(3, 1, getNow())); err != nil {
			t.Fatalf("Apply(3, 1) at W2: %v", err)
		}
		if dec := send(store, secRT); !dec.Allowed {
			t.Fatalf("epoch=3 req at W2 denied: %+v", dec)
		}
		if hwm := store.clockHighWaterMs.Load(); hwm != w2.UnixMilli() {
			t.Fatalf("expected clockHighWaterMs=%d at W2, got %d", w2.UnixMilli(), hwm)
		}

		// Fail Apply(epoch=4, rev=1) after meta rename, leaving pendingEpochReset=true on live store.
		store.durableState.setTestHooks(nil, func() error {
			return errors.New("injected fail after meta rename on epoch 4")
		}, nil, nil, nil)
		if err := store.Apply(makeSnap(4, 1, getNow())); err == nil {
			t.Fatal("expected Apply(4, 1) failure")
		}

		// Step clock back to W1 < W2 WITHOUT restarting store and complete recovery Apply(4, 1).
		store.durableState.setTestHooks(nil, nil, nil, nil, nil)
		setNow(w1)
		if err := store.Apply(makeSnap(4, 1, getNow())); err != nil {
			t.Fatalf("recovery Apply(4, 1) at W1 failed: %v", err)
		}
		if hwm := store.clockHighWaterMs.Load(); hwm < w2.UnixMilli() {
			t.Fatalf("expected PolicyStore.clockHighWaterMs >= %d (W2), got %d", w2.UnixMilli(), hwm)
		}

		// runtime_local evaluates in W2 (1 admission allowed, 2nd denied in W2, advancing to W2 stays denied -> no double admission in W1+W2).
		if dec := send(store, secRT); !dec.Allowed {
			t.Fatalf("epoch=4 req1 (evaluated at W2) expected 200, got %+v", dec)
		}
		if dec := send(store, secRT); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests || dec.WindowStartMs != w2StartMs {
			t.Fatalf("epoch=4 req2 at W1 expected 429 in W2 (windowStartMs=%d), got %+v", w2StartMs, dec)
		}
		setNow(w2)
		if dec := send(store, secRT); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests || dec.WindowStartMs != w2StartMs {
			t.Fatalf("epoch=4 req at actual W2 expected 429 (no double admission across W1+W2), got %+v", dec)
		}
		setNow(w3)
		if dec := send(store, secRT); !dec.Allowed {
			t.Fatalf("epoch=4 req at W3 expected 200, got %+v", dec)
		}
	})

	t.Run("trigger_b_cold_start_syncdir_failure_and_retry_resets_clock_hwm_to_t_now", func(t *testing.T) {
		t.Parallel()
		tAnchor := time.Unix(1_700_000_000, 0).UTC()
		tNow := tAnchor.Add(10 * time.Second)     // W1: [0s, 60s)
		w2 := tAnchor.Add(65 * time.Second)       // W2: [60s, 120s)
		tFuture := tAnchor.Add(185 * time.Second) // W4: [180s, 240s)
		w1StartMs := tAnchor.UnixMilli()

		var clockMu sync.Mutex
		now := tFuture
		getNow := func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		}
		setNow := func(next time.Time) {
			clockMu.Lock()
			now = next
			clockMu.Unlock()
		}

		makeSnap := func(epoch uint64, rev int64, cur time.Time) PolicySnapshot {
			return PolicySnapshot{
				SchemaVersion:  PolicySnapshotSchemaVersion,
				InstallationID: instID,
				Generation:     genID,
				RestoreEpoch:   epoch,
				Revision:       rev,
				GeneratedAtMs:  cur.UnixMilli(),
				ExpiresAtMs:    cur.Add(5 * time.Minute).UnixMilli(),
				Keys: []PolicyKeyEntry{{
					KeyID:     "k-rt",
					KeyDigest: HashAPIKey(secRT),
					Lifecycle: KeyLifecycleActive,
					RequestQuota: &KeyRequestQuotaSpec{
						PolicyID:       testPolicyID1,
						PolicyRevision: rev,
						Rules: []KeyRequestQuotaRule{{
							RuleID: rtRuleID, Enforcement: QuotaEnforcementHard, Durability: QuotaDurabilityRuntimeLocal, Limit: 1,
							Window: QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 60_000, AnchorMs: tAnchor.UnixMilli()},
						}},
					},
				}},
			}
		}

		dir := filepath.Join(t.TempDir(), "trigger-b")
		sInit := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(getNow), WithPolicyFailClosedOnUnknown(true))
		if err := sInit.Apply(makeSnap(1, 1, getNow())); err != nil {
			t.Fatalf("sInit Apply(1, 1) at tFuture: %v", err)
		}
		_ = sInit.Close()

		// Clock corrects to tNow < tFuture, then cold-start store loads epoch=1 with clockHighWaterMs=tFuture.
		setNow(tNow)
		store := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(getNow), WithPolicyFailClosedOnUnknown(true))
		defer func() { _ = store.Close() }()
		if hwm := store.clockHighWaterMs.Load(); hwm != tFuture.UnixMilli() {
			t.Fatalf("cold-start expected clockHighWaterMs=%d (tFuture), got %d", tFuture.UnixMilli(), hwm)
		}

		// Apply(epoch=2, rev=1) fails afterStateRenameBeforeDirSync (stateReplaced=true).
		store.durableState.setTestHooks(nil, nil, nil, func() error {
			return errors.New("injected post-state-rename dir sync fail")
		}, nil)
		if err := store.Apply(makeSnap(2, 1, getNow())); err == nil {
			t.Fatal("expected Apply(2, 1) afterStateRenameBeforeDirSync error")
		}
		if hwm := store.clockHighWaterMs.Load(); hwm != tNow.UnixMilli() {
			t.Fatalf("expected PolicyStore.clockHighWaterMs reset to tNow=%d on post-rename failure, got %d", tNow.UnixMilli(), hwm)
		}

		// Clear hook and retry Apply(epoch=2, rev=1): succeeds and clockHighWaterMs stays tNow (NOT tFuture).
		store.durableState.setTestHooks(nil, nil, nil, nil, nil)
		if err := store.Apply(makeSnap(2, 1, getNow())); err != nil {
			t.Fatalf("retry Apply(2, 1) failed: %v", err)
		}
		if hwm := store.clockHighWaterMs.Load(); hwm != tNow.UnixMilli() {
			t.Fatalf("expected PolicyStore.clockHighWaterMs == %d (tNow) after recovery, got %d", tNow.UnixMilli(), hwm)
		}

		// runtime_local evaluates in W1 (tNow's window) and rolls cleanly to W2 (< tFuture).
		if dec := send(store, secRT); !dec.Allowed {
			t.Fatalf("epoch=2 runtime_local req1 at tNow expected 200, got %+v", dec)
		}
		if dec := send(store, secRT); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests || dec.WindowStartMs != w1StartMs {
			t.Fatalf("epoch=2 runtime_local req2 expected 429 in W1 (windowStartMs=%d), got %+v", w1StartMs, dec)
		}
		setNow(w2)
		if dec := send(store, secRT); !dec.Allowed {
			t.Fatalf("epoch=2 runtime_local req at W2 (< tFuture) expected 200, got %+v", dec)
		}
	})

	t.Run("p2_meta_persisted_stays_false_until_sync_directory_succeeds", func(t *testing.T) {
		t.Parallel()
		now := time.Unix(1_700_000_000, 0).UTC()
		dir := filepath.Join(t.TempDir(), "p2-meta-persisted")
		store := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		defer func() { _ = store.Close() }()

		makeSnap := func(rev int64) PolicySnapshot {
			return PolicySnapshot{
				SchemaVersion:  PolicySnapshotSchemaVersion,
				InstallationID: instID,
				Generation:     genID,
				RestoreEpoch:   1,
				Revision:       rev,
				GeneratedAtMs:  now.UnixMilli(),
				ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
				Keys: []PolicyKeyEntry{
					{
						KeyID:     "k-rt",
						KeyDigest: HashAPIKey(secRT),
						Lifecycle: KeyLifecycleActive,
						Traffic:   &KeyTrafficLimits{RPM: 60, Burst: 1},
						RequestQuota: &KeyRequestQuotaSpec{
							PolicyID:       testPolicyID1,
							PolicyRevision: rev,
							Rules: []KeyRequestQuotaRule{{
								RuleID: rtRuleID, Enforcement: QuotaEnforcementHard, Durability: QuotaDurabilityRuntimeLocal, Limit: 2,
								Window: QuotaWindowSpec{Kind: QuotaWindowKindLifetime},
							}},
						},
					},
					{
						KeyID:     "k-cd",
						KeyDigest: HashAPIKey(secCD),
						Lifecycle: KeyLifecycleActive,
						RequestQuota: &KeyRequestQuotaSpec{
							PolicyID:       testPolicyID2,
							PolicyRevision: rev,
							Rules: []KeyRequestQuotaRule{{
								RuleID: cdRuleID, Enforcement: QuotaEnforcementHard, Durability: QuotaDurabilityCrashDurable, Limit: 5,
								Window: QuotaWindowSpec{Kind: QuotaWindowKindLifetime},
							}},
						},
					},
				},
			}
		}

		if err := store.Apply(makeSnap(4)); err != nil {
			t.Fatalf("Apply(4): %v", err)
		}

		// Fail Apply(5) in afterStateRenameBeforeDirSync: metaPersisted MUST become false!
		store.durableState.setTestHooks(nil, nil, nil, func() error {
			return errors.New("injected afterStateRenameBeforeDirSync failure")
		}, nil)
		if err := store.Apply(makeSnap(5)); err == nil {
			t.Fatal("expected Apply(5) failure")
		}
		if !store.durableState.hasPendingRevisionBarrier() {
			t.Fatal("expected pendingRevisionBarrier=true after Apply(5) post-rename failure")
		}
		if dec := send(store, secRT); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable || dec.ErrorCode != "durable_quota_state_unavailable" {
			t.Fatalf("expected 503 barrier after post-rename failure, got %+v", dec)
		}

		// Retry Apply(5) while syncDirFn still fails: MUST continue to fail and keep barrier active!
		var syncFailCalls atomic.Int32
		store.durableState.setTestHooks(nil, nil, nil, nil, func(string) error {
			syncFailCalls.Add(1)
			return errors.New("dir sync still failing")
		})
		if err := store.Apply(makeSnap(5)); err == nil {
			t.Fatal("expected retry Apply(5) to keep failing while syncDirFn fails")
		}
		if syncFailCalls.Load() == 0 {
			t.Fatal("expected syncDirFn invoked on retry Apply(5) while metaPersisted=false")
		}
		if !store.durableState.hasPendingRevisionBarrier() {
			t.Fatal("expected pendingRevisionBarrier to stay true while syncDirFn still fails")
		}
		if dec := send(store, secRT); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable || dec.ErrorCode != "durable_quota_state_unavailable" {
			t.Fatalf("expected 503 barrier while syncDirFn still fails, got %+v", dec)
		}

		// Once syncDirFn recovers, retry Apply(5) invokes syncDirFn to sync policy-meta.json and succeeds!
		var syncRecoverCalls atomic.Int32
		store.durableState.setTestHooks(nil, nil, nil, nil, func(d string) error {
			syncRecoverCalls.Add(1)
			return syncDirectoryNoFollow(d)
		})
		if err := store.Apply(makeSnap(5)); err != nil {
			t.Fatalf("expected Apply(5) to succeed once syncDirFn recovers: %v", err)
		}
		if syncRecoverCalls.Load() == 0 {
			t.Fatal("expected syncDirFn invoked on Apply(5) recovery to sync policy-meta.json")
		}
		if store.durableState.hasPendingRevisionBarrier() {
			t.Fatal("expected pendingRevisionBarrier cleared after Apply(5) publish")
		}
		if dec := send(store, secRT); !dec.Allowed {
			t.Fatalf("expected runtime_local 200 (Burst=1 RPM unburned) after recovery, got %+v", dec)
		}
		if dec := send(store, secCD); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable || dec.ErrorCode != "durable_quota_state_unavailable" {
			t.Fatalf("expected crash_durable still 503 due to persistUncertain until epoch bump, got %+v", dec)
		}
	})
}

func TestStage4StartupPendingEpochResetBarrier(t *testing.T) {
	t.Parallel()

	now := time.Unix(1_700_000_000, 0).UTC()
	dir := filepath.Join(t.TempDir(), "startup-pending-epoch")
	const (
		poolID     = "cccc1111cccc1111cccc1111cccc1111"
		poolRuleID = "cccc2222cccc2222cccc2222cccc2222"
		secPool    = "sk-startup-epoch-barrier-pool"
	)
	makeSnap := func(epoch uint64, rev int64) PolicySnapshot {
		return PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-startup-epoch",
			Generation:     "gen-startup-epoch",
			RestoreEpoch:   epoch,
			Revision:       rev,
			GeneratedAtMs:  now.UnixMilli(),
			ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
			Pools: []PolicySnapshotSharedPool{{
				PoolID:       poolID,
				PoolRevision: rev,
				RequestQuota: []KeyRequestQuotaRule{{
					RuleID: poolRuleID, Enforcement: QuotaEnforcementHard, Durability: QuotaDurabilityCrashDurable, Limit: 5,
					Window: QuotaWindowSpec{Kind: QuotaWindowKindLifetime},
				}},
			}},
			Keys: []PolicyKeyEntry{{
				KeyID:     "k-startup-epoch",
				KeyDigest: HashAPIKey(secPool),
				Lifecycle: KeyLifecycleActive,
				PoolIDs:   []string{poolID},
			}},
		}
	}

	// Step 1: persist epoch=1 cleanly, then simulate crash right after policy-meta.json advances to epoch=2.
	s1 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnEmpty(false), WithPolicyFailClosedOnUnknown(false))
	if err := s1.Apply(makeSnap(1, 1)); err != nil {
		t.Fatalf("s1 Apply(1, 1): %v", err)
	}
	s1.durableState.setTestHooks(nil, func() error {
		return errors.New("simulated crash after epoch=2 meta rename")
	}, nil, nil, nil)
	if err := s1.Apply(makeSnap(2, 1)); err == nil {
		t.Fatal("expected s1 Apply(2, 1) failure")
	}
	_ = s1.Close()

	// Step 2: restart with FailClosedOnEmpty(false) & FailClosedOnUnknown(false) -> MUST fail closed 503 at startup!
	s2 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnEmpty(false), WithPolicyFailClosedOnUnknown(false))
	defer func() { _ = s2.Close() }()
	if diag := s2.Diagnostics(); !diag.DurablePendingEpochReset || !s2.durableState.hasPendingRevisionBarrier() {
		t.Fatalf("expected DurablePendingEpochReset and pendingRevisionBarrier at startup, got diag=%+v", diag)
	}

	send := func(sec string) PolicyDecision {
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		if sec != "" {
			req.Header.Set("Authorization", "Bearer "+sec)
		}
		dec := s2.EvaluateRequest(req)
		if dec.Release != nil {
			dec.Release()
		}
		return dec
	}

	for _, sec := range []string{"", secPool} {
		dec := send(sec)
		if dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable || dec.ErrorCode != "durable_quota_state_unavailable" {
			t.Fatalf("pre-Apply startup pendingEpochReset req (key=%q) expected 503 durable_quota_state_unavailable, got %+v", sec, dec)
		}
	}

	// Step 3: mid-Apply inside beforeApplyPublish (after disk pendingEpochReset cleared, before s2.current.Store(next)):
	// barrier MUST still return 503!
	hookReached := make(chan struct{})
	allowPublish := make(chan struct{})
	var once sync.Once
	s2.beforeApplyPublish = func() {
		once.Do(func() {
			close(hookReached)
			<-allowPublish
		})
	}
	applyDone := make(chan error, 1)
	go func() {
		applyDone <- s2.Apply(makeSnap(2, 1))
	}()
	<-hookReached
	for _, sec := range []string{"", secPool} {
		dec := send(sec)
		if dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable || dec.ErrorCode != "durable_quota_state_unavailable" {
			t.Fatalf("mid-Apply beforeApplyPublish req (key=%q) expected 503 durable_quota_state_unavailable, got %+v", sec, dec)
		}
	}
	close(allowPublish)
	if err := <-applyDone; err != nil {
		t.Fatalf("s2 Apply(2, 1) recovery failed: %v", err)
	}
	s2.beforeApplyPublish = nil

	// Step 4: after Apply(epoch=2) publishes, store is healthy and requests pass cleanly!
	if diag := s2.Diagnostics(); diag.DurablePendingEpochReset || !diag.DurableStateHealthy || s2.durableState.hasPendingRevisionBarrier() {
		t.Fatalf("expected healthy recovery after Apply(2, 1), got diag=%+v", diag)
	}
	for _, sec := range []string{"", secPool} {
		if dec := send(sec); !dec.Allowed {
			t.Fatalf("post-recovery req (key=%q) expected 200, got %+v", sec, dec)
		}
	}
}
