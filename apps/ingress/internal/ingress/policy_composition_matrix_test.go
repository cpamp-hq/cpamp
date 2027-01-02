package ingress

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func makeMatrixHexID(prefix byte, n int) string {
	return fmt.Sprintf("%02x%030x", prefix, n)
}

func TestPolicyCompositionFullCapacity144RulesAtomicAndRollback(t *testing.T) {
	t.Parallel()

	stateDir := filepath.Join(t.TempDir(), "ingress-full-144")
	var clockMu sync.Mutex
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}

	key1 := "sk-matrix-144-key-1"
	key2 := "sk-matrix-144-key-2"

	// Build 16 personal rules mixing durability, window kinds, and model scopes.
	personalRules := make([]KeyRequestQuotaRule, 0, MaxRequestQuotaRules)
	for i := range MaxRequestQuotaRules {
		rule := KeyRequestQuotaRule{
			RuleID:      makeMatrixHexID(0xa1, i+1),
			Enforcement: QuotaEnforcementHard,
			Durability:  QuotaDurabilityRuntimeLocal,
			Limit:       10,
			Window:      QuotaWindowSpec{Kind: QuotaWindowKindLifetime},
		}
		switch i % 4 {
		case 0:
			rule.Durability = QuotaDurabilityCrashDurable
			rule.Window = QuotaWindowSpec{Kind: QuotaWindowKindLifetime}
		case 1:
			rule.Durability = QuotaDurabilityRuntimeLocal
			rule.Window = QuotaWindowSpec{Kind: QuotaWindowKindRolling, DurationMs: 60_000}
		case 2:
			rule.Durability = QuotaDurabilityCrashDurable
			rule.Window = QuotaWindowSpec{
				Kind:       QuotaWindowKindFixed,
				DurationMs: 86_400_000,
				AnchorMs: time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC).UnixMilli(),
				Timezone:   "UTC",
			}
		case 3:
			rule.Durability = QuotaDurabilityCrashDurable
			rule.Window = QuotaWindowSpec{Kind: QuotaWindowKindFirstUse, DurationMs: 86_400_000}
			rule.FirstUseAnchorMs = now.Add(-time.Minute).UnixMilli()
		}
		if i == 14 {
			rule.ModelSelector = "gpt-4o"
			rule.Limit = 6
		} else if i == 15 {
			rule.ModelSelector = "claude-sonnet-4"
			rule.Limit = 7
		}
		personalRules = append(personalRules, rule)
	}

	// Build 8 active shared pools x 16 rules = 128 pool rules (144 total with personal 16).
	// Pool #8 rule #16 is scoped to gpt-4o with limit=3 so it triggers first on gpt-4o.
	pools := make([]PolicySnapshotSharedPool, 0, MaxPoolsPerKey)
	poolIDs := make([]string, 0, MaxPoolsPerKey)
	for p := range MaxPoolsPerKey {
		poolID := makeMatrixHexID(0xb0+byte(p), p+1)
		poolIDs = append(poolIDs, poolID)
		rules := make([]KeyRequestQuotaRule, 0, MaxRequestQuotaRules)
		for r := range MaxRequestQuotaRules {
			rule := KeyRequestQuotaRule{
				RuleID:      makeMatrixHexID(0xc0+byte(p), r+1),
				Enforcement: QuotaEnforcementHard,
				Durability:  QuotaDurabilityRuntimeLocal,
				Limit:       20,
				Window:      QuotaWindowSpec{Kind: QuotaWindowKindLifetime},
			}
			if r%2 == 0 {
				rule.Durability = QuotaDurabilityCrashDurable
			}
			if r == 14 {
				rule.ModelSelector = "claude-sonnet-4"
				rule.Limit = 12
			}
			if r == 15 {
				rule.ModelSelector = "gpt-4o"
				if p == MaxPoolsPerKey-1 {
					rule.Limit = 3 // Bottleneck on the very last rule of the 8th pool!
					rule.Durability = QuotaDurabilityCrashDurable
				} else {
					rule.Limit = 12
				}
			}
			rules = append(rules, rule)
		}
		pools = append(pools, PolicySnapshotSharedPool{
			PoolID:       poolID,
			PoolRevision: int64(p + 1),
			RequestQuota: rules,
		})
	}
	if len(personalRules)+len(pools)*MaxRequestQuotaRules != 144 {
		t.Fatalf("expected 144 total rules")
	}

	lastPoolID := poolIDs[MaxPoolsPerKey-1]
	lastPoolRuleID := pools[MaxPoolsPerKey-1].RequestQuota[MaxRequestQuotaRules-1].RuleID

	buildSnap := func(rev int64) PolicySnapshot {
		return PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-matrix-144",
			Generation:     "gen-matrix-144",
			Revision:       rev,
			RestoreEpoch:   1,
			GeneratedAtMs:  getNow().UnixMilli(),
			ExpiresAtMs:    getNow().Add(5 * time.Minute).UnixMilli(),
			GlobalTraffic: &GlobalTrafficLimits{
				GlobalRPM:             100,
				GlobalBurst:           100,
				MaxConcurrentRequests: 32,
			},
			Pools: pools,
			Keys: []PolicyKeyEntry{
				{
					KeyID:     "key-matrix-1",
					KeyDigest: HashAPIKey(key1),
					Lifecycle: KeyLifecycleActive,
					PoolIDs:   poolIDs,
					Traffic: &KeyTrafficLimits{
						PolicyID:       makeMatrixHexID(0xd1, 1),
						PolicyRevision: 1,
						RPM:            10,
						Burst:          10,
						MaxConcurrent:  4,
						ModelLimits: []ModelTrafficSpec{{
							RuleID:        makeMatrixHexID(0xd2, 1),
							Model:         "gpt-4o",
							RPM:           10,
							Burst:         10,
							MaxConcurrent: 4,
						}},
					},
					RequestQuota: &KeyRequestQuotaSpec{
						PolicyID:       makeMatrixHexID(0xd1, 1),
						PolicyRevision: 1,
						Rules:          personalRules,
					},
				},
				{
					KeyID:     "key-matrix-2",
					KeyDigest: HashAPIKey(key2),
					Lifecycle: KeyLifecycleActive,
					PoolIDs:   []string{poolIDs[0], lastPoolID},
				},
			},
		}
	}

	store := NewPolicyStore(
		nil,
		WithPolicyClock(getNow),
		WithDurableStateDir(stateDir),
		WithPolicyFailClosedOnUnknown(true),
	)
	if err := store.Apply(buildSnap(1)); err != nil {
		t.Fatalf("Apply full-capacity 144-rule snapshot failed: %v", err)
	}

	post := func(s *PolicyStore, secret, model string) PolicyDecision {
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(fmt.Sprintf(`{"model":%q}`, model)))
		r.RemoteAddr = "10.20.30.40:50000"
		r.Header.Set("Authorization", "Bearer "+secret)
		dec := s.EvaluateRequest(r)
		if dec.Allowed && dec.Release != nil {
			dec.Release()
		}
		return dec
	}

	// 1. Key 2 consumes 1 gpt-4o request against shared pools #1 and #8 (pool #8 rule #16 now 1/3).
	if dec := post(store, key2, "gpt-4o"); !dec.Allowed {
		t.Fatalf("key2 gpt-4o #1 denied: %+v", dec)
	}

	// 2. Key 1 consumes 2 gpt-4o requests (personal all-model=2/10, personal gpt-4o=2/6, personal claude=0/7, pool #8 rule #16=3/3).
	for i := range 2 {
		if dec := post(store, key1, "gpt-4o"); !dec.Allowed {
			t.Fatalf("key1 gpt-4o #%d denied: %+v", i+1, dec)
		}
	}

	// 3. Key 1's 3rd gpt-4o request hits the 144th rule (pool #8 rule #16, 3/3).
	// Repeat 5 times to guarantee zero partial burn on personal rules, pools #1-#7, RPM tokens, and concurrency slots!
	for i := range 5 {
		dec := post(store, key1, "gpt-4o")
		if dec.Allowed || dec.StatusCode != http.StatusTooManyRequests || dec.ErrorCode != "shared_pool_quota_exceeded" || dec.PoolID != lastPoolID || dec.RuleID != lastPoolRuleID {
			t.Fatalf("attempt %d: got %+v, want 429 shared_pool_quota_exceeded pool=%s rule=%s", i+1, dec, lastPoolID, lastPoolRuleID)
		}
	}

	// 4. Prove ZERO partial burn on personal rules & RPM:
	// Key 1 personal claude-sonnet-4 limit is 7 (and all-model limit is 10 with 2 used -> 8 remaining, RPM burst is 10 with 2 used -> 8 remaining).
	// So EXACTLY 7 claude-sonnet-4 requests must succeed, and #8 must hit personal claude rule (index 15)!
	for i := range 7 {
		if dec := post(store, key1, "claude-sonnet-4"); !dec.Allowed {
			t.Fatalf("key1 claude-sonnet-4 #%d failed (partial burn or RPM leak on prior pool #8 denials!): %+v", i+1, dec)
		}
	}
	if dec := post(store, key1, "claude-sonnet-4"); dec.Allowed || dec.ErrorCode != "quota_exceeded" || dec.RuleID != personalRules[15].RuleID {
		t.Fatalf("key1 claude-sonnet-4 #8 = %+v, want personal claude rule %s exceeded", dec, personalRules[15].RuleID)
	}
	// Key 1 still has 1 remaining on personal all-model rules (2 gpt-4o + 7 claude = 9/10) and 1 RPM token (9/10) for a 3rd model.
	if dec := post(store, key1, "gemini-2.5-pro"); !dec.Allowed {
		t.Fatalf("key1 gemini-2.5-pro (10th overall request) denied: %+v", dec)
	}
	// 11th request hits personal all-model limit (10/10).
	if dec := post(store, key1, "gemini-2.5-pro"); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests || dec.ErrorCode != "quota_exceeded" {
		t.Fatalf("key1 11th overall request = %+v, want 429 quota_exceeded", dec)
	}

	// Verify zero leaked concurrency slots.
	if diag := store.Diagnostics(); diag.ActiveInFlight != 0 {
		t.Fatalf("leaked ActiveInFlight = %d, want 0", diag.ActiveInFlight)
	}
	store.Close()

	// 5. Restart recovery: recreate PolicyStore against same durableStateDir.
	// Both key1's crash_durable personal all-model rules (10/10) and pool #8's crash_durable gpt-4o rule (3/3) MUST remain exhausted!
	restarted := NewPolicyStore(
		nil,
		WithPolicyClock(getNow),
		WithDurableStateDir(stateDir),
		WithPolicyFailClosedOnUnknown(true),
	)
	defer restarted.Close()
	if err := restarted.Apply(buildSnap(2)); err != nil {
		t.Fatalf("Apply after restart failed: %v", err)
	}
	if dec := post(restarted, key2, "gpt-4o"); dec.Allowed || dec.ErrorCode != "shared_pool_quota_exceeded" || dec.PoolID != lastPoolID {
		t.Fatalf("restarted key2 gpt-4o = %+v, want persisted shared_pool_quota_exceeded on %s", dec, lastPoolID)
	}
	if dec := post(restarted, key1, "gemini-2.5-pro"); dec.Allowed || dec.ErrorCode != "quota_exceeded" {
		t.Fatalf("restarted key1 personal durable rule = %+v, want persisted quota_exceeded", dec)
	}
}

func TestPolicyCompositionOverlappingRulesMatrix(t *testing.T) {
	t.Parallel()

	t.Run("SameMetricSameWindowMultipleHardRules", func(t *testing.T) {
		t.Parallel()

		stateDir := filepath.Join(t.TempDir(), "overlap-hard")
		now := time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC)
		anchor := time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC).UnixMilli()
		key := "sk-overlap-hard"
		policyID := makeMatrixHexID(0xe1, 1)
		looseRuleID := makeMatrixHexID(0xe2, 1)
		strictRuleID := makeMatrixHexID(0xe2, 2)

		store := NewPolicyStore(nil, WithPolicyClock(func() time.Time { return now }), WithDurableStateDir(stateDir), WithPolicyFailClosedOnUnknown(true))
		defer store.Close()

		applyRules := func(rev int64, rules []KeyRequestQuotaRule) {
			if err := store.Apply(PolicySnapshot{
				SchemaVersion:  PolicySnapshotSchemaVersion,
				InstallationID: "inst-overlap",
				Generation:     "gen-overlap",
				Revision:       rev,
				RestoreEpoch:   1,
				GeneratedAtMs:  now.UnixMilli(),
				ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
				Keys: []PolicyKeyEntry{{
					KeyID:     "key-overlap-hard",
					KeyDigest: HashAPIKey(key),
					Lifecycle: KeyLifecycleActive,
					RequestQuota: &KeyRequestQuotaSpec{
						PolicyID:       policyID,
						PolicyRevision: rev,
						Rules:          rules,
					},
				}},
			}); err != nil {
				t.Fatalf("Apply rev %d failed: %v", rev, err)
			}
		}

		looseRule := KeyRequestQuotaRule{
			RuleID:      looseRuleID,
			Enforcement: QuotaEnforcementHard,
			Durability:  QuotaDurabilityRuntimeLocal,
			Limit:       5,
			Window:      QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 86_400_000, AnchorMs: anchor, Timezone: "UTC"},
		}
		strictRule := KeyRequestQuotaRule{
			RuleID:      strictRuleID,
			Enforcement: QuotaEnforcementHard,
			Durability:  QuotaDurabilityCrashDurable,
			Limit:       2,
			Window:      QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 86_400_000, AnchorMs: anchor, Timezone: "UTC"},
		}
		applyRules(1, []KeyRequestQuotaRule{looseRule, strictRule})

		post := func() PolicyDecision {
			r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o"}`))
			r.Header.Set("Authorization", "Bearer "+key)
			return store.EvaluateRequest(r)
		}

		// First 2 requests succeed, incrementing BOTH loose (2/5) and strict (2/2).
		for i := range 2 {
			if dec := post(); !dec.Allowed {
				t.Fatalf("req #%d denied: %+v", i+1, dec)
			}
		}
		// Requests 3..6 are blocked by the stricter rule without incrementing the looser rule!
		for i := range 4 {
			if dec := post(); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests || dec.ErrorCode != "quota_exceeded" || dec.RuleID != strictRuleID {
				t.Fatalf("blocked req #%d = %+v, want strict rule %s", i+1, dec, strictRuleID)
			}
		}

		// Remove the stricter rule in rev 2: loose rule MUST still have exact 3 remaining (5 - 2 = 3)!
		applyRules(2, []KeyRequestQuotaRule{looseRule})
		for i := range 3 {
			if dec := post(); !dec.Allowed {
				t.Fatalf("post-relax req #%d denied (loose rule burned during strict rejections!): %+v", i+1, dec)
			}
		}
		if dec := post(); dec.Allowed || dec.RuleID != looseRuleID {
			t.Fatalf("post-relax req #4 = %+v, want loose rule %s exceeded", dec, looseRuleID)
		}
	})

	t.Run("AllModelAndSingleModelHardOverlap", func(t *testing.T) {
		t.Parallel()

		now := time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC)
		key := "sk-overlap-model"
		allModelRuleID := makeMatrixHexID(0xe3, 1)
		gptRuleID := makeMatrixHexID(0xe3, 2)

		store := NewPolicyStore(nil, WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		defer store.Close()

		if err := store.Apply(PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-overlap-model",
			Revision:       1,
			GeneratedAtMs:  now.UnixMilli(),
			ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
			Keys: []PolicyKeyEntry{{
				KeyID:     "key-overlap-model",
				KeyDigest: HashAPIKey(key),
				Lifecycle: KeyLifecycleActive,
				RequestQuota: &KeyRequestQuotaSpec{
					PolicyID:       makeMatrixHexID(0xe3, 9),
					PolicyRevision: 1,
					Rules: []KeyRequestQuotaRule{
						{
							RuleID:      allModelRuleID,
							Enforcement: QuotaEnforcementHard,
							Durability:  QuotaDurabilityRuntimeLocal,
							Limit:       5,
							Window:      QuotaWindowSpec{Kind: QuotaWindowKindLifetime},
						},
						{
							RuleID:        gptRuleID,
							Enforcement:   QuotaEnforcementHard,
							Durability:    QuotaDurabilityRuntimeLocal,
							ModelSelector: "gpt-4o",
							Limit:         2,
							Window:        QuotaWindowSpec{Kind: QuotaWindowKindLifetime},
						},
					},
				},
			}},
		}); err != nil {
			t.Fatalf("Apply failed: %v", err)
		}

		post := func(model string) PolicyDecision {
			r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(fmt.Sprintf(`{"model":%q}`, model)))
			r.Header.Set("Authorization", "Bearer "+key)
			return store.EvaluateRequest(r)
		}

		for i := range 2 {
			if dec := post("gpt-4o"); !dec.Allowed {
				t.Fatalf("gpt-4o #%d denied: %+v", i+1, dec)
			}
		}
		// 3rd gpt-4o hits single-model rule without burning all-model rule (remains 2/5).
		if dec := post("gpt-4o"); dec.Allowed || dec.RuleID != gptRuleID {
			t.Fatalf("gpt-4o #3 = %+v, want %s", dec, gptRuleID)
		}
		// claude-sonnet-4 uses remaining 3 of all-model rule cleanly!
		for i := range 3 {
			if dec := post("claude-sonnet-4"); !dec.Allowed {
				t.Fatalf("claude #%d denied: %+v", i+1, dec)
			}
		}
		if dec := post("claude-sonnet-4"); dec.Allowed || dec.RuleID != allModelRuleID {
			t.Fatalf("claude #4 = %+v, want all-model rule %s", dec, allModelRuleID)
		}
	})

	t.Run("SameModelHardSoftAndObservedPrecedenceAndRecovery", func(t *testing.T) {
		t.Parallel()

		var clockMu sync.Mutex
		now := time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC)
		getNow := func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		}
		key := "sk-overlap-tri"
		hardRuleID := makeMatrixHexID(0xe4, 1)
		softRuleID := makeMatrixHexID(0xe4, 2)
		resumeAt := now.Add(30 * time.Second).UnixMilli()

		store := NewPolicyStore(nil, WithPolicyClock(getNow), WithPolicyFailClosedOnUnknown(true))
		defer store.Close()

		if err := store.Apply(PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-overlap-tri",
			Revision:       1,
			GeneratedAtMs:  now.UnixMilli(),
			ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
			Keys: []PolicyKeyEntry{{
				KeyID:     "key-overlap-tri",
				KeyDigest: HashAPIKey(key),
				Lifecycle: KeyLifecycleActive,
				Traffic: &KeyTrafficLimits{
					PolicyID:       makeMatrixHexID(0xe4, 9),
					PolicyRevision: 1,
					RPM:            3,
					Burst:          3,
				},
				RequestQuota: &KeyRequestQuotaSpec{
					PolicyID:       makeMatrixHexID(0xe4, 9),
					PolicyRevision: 1,
					Rules: []KeyRequestQuotaRule{{
						RuleID:        hardRuleID,
						Enforcement:   QuotaEnforcementHard,
						Durability:    QuotaDurabilityRuntimeLocal,
						ModelSelector: "gpt-4o",
						Limit:         3,
						Window:        QuotaWindowSpec{Kind: QuotaWindowKindLifetime},
					}},
				},
				SoftQuota: &KeySoftQuotaSpec{
					PolicyID:       makeMatrixHexID(0xe4, 9),
					PolicyRevision: 1,
					Holds: []SoftQuotaHoldSpec{{
						RuleID:         softRuleID,
						Metric:         QuotaMetricToken,
						ModelSelector:  "gpt-4o",
						State:          SoftQuotaStateBlocked,
						Reason:         "soft_quota_exceeded",
						CoverageStatus: CoverageStatusComplete,
						Limit:          1000,
						Used:           1500,
						ResumesAtMs:    resumeAt,
					}},
				},
			}},
		}); err != nil {
			t.Fatalf("Apply failed: %v", err)
		}

		post := func(model string) PolicyDecision {
			r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(fmt.Sprintf(`{"model":%q}`, model)))
			r.Header.Set("Authorization", "Bearer "+key)
			return store.EvaluateRequest(r)
		}

		// While soft hold is active, 4 requests on gpt-4o are blocked at Step 6 (429 soft_quota_exceeded)
		// with ZERO hard quota burn AND ZERO RPM token burn!
		for i := range 4 {
			dec := post("gpt-4o")
			if dec.Allowed || dec.StatusCode != http.StatusTooManyRequests || dec.ErrorCode != "soft_quota_exceeded" || dec.RuleID != softRuleID {
				t.Fatalf("active soft hold #%d = %+v, want 429 soft_quota_exceeded rule=%s", i+1, dec, softRuleID)
			}
		}

		// Advancing wall clock past ResumesAtMs on stale rev 1 stays fail-closed (never auto-clears locally)
		// with RetryAfter=1 and STILL burns 0 hard/RPM!
		clockMu.Lock()
		now = time.UnixMilli(resumeAt).Add(time.Second)
		clockMu.Unlock()
		if dec := post("gpt-4o"); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests || dec.ErrorCode != "soft_quota_exceeded" || dec.RetryAfterSeconds != 1 {
			t.Fatalf("stale snapshot past ResumesAtMs = %+v, want fail-closed 429 soft_quota_exceeded RetryAfter=1", dec)
		}

		// Manager publishes rev 2 clearing the soft hold -> exact 3 hard/RPM requests must succeed, #4 hits hard rule!
		if err := store.Apply(PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-overlap-tri",
			Revision:       2,
			GeneratedAtMs:  getNow().UnixMilli(),
			ExpiresAtMs:    getNow().Add(5 * time.Minute).UnixMilli(),
			Keys: []PolicyKeyEntry{{
				KeyID:     "key-overlap-tri",
				KeyDigest: HashAPIKey(key),
				Lifecycle: KeyLifecycleActive,
				Traffic: &KeyTrafficLimits{
					PolicyID:       makeMatrixHexID(0xe4, 9),
					PolicyRevision: 1,
					RPM:            3,
					Burst:          3,
				},
				RequestQuota: &KeyRequestQuotaSpec{
					PolicyID:       makeMatrixHexID(0xe4, 9),
					PolicyRevision: 1,
					Rules: []KeyRequestQuotaRule{{
						RuleID:        hardRuleID,
						Enforcement:   QuotaEnforcementHard,
						Durability:    QuotaDurabilityRuntimeLocal,
						ModelSelector: "gpt-4o",
						Limit:         3,
						Window:        QuotaWindowSpec{Kind: QuotaWindowKindLifetime},
					}},
				},
			}},
		}); err != nil {
			t.Fatalf("Apply rev 2 failed: %v", err)
		}
		for i := range 3 {
			if dec := post("gpt-4o"); !dec.Allowed {
				t.Fatalf("post-recovery gpt-4o #%d denied (soft hold leaked hard/RPM!): %+v", i+1, dec)
			}
		}
		if dec := post("gpt-4o"); dec.Allowed || dec.ErrorCode != "quota_exceeded" || dec.RuleID != hardRuleID {
			t.Fatalf("post-recovery gpt-4o #4 = %+v, want hard rule %s", dec, hardRuleID)
		}
	})

	t.Run("PersonalAndPoolSoftHoldPrecedenceModelFailClosedAndCoverage503", func(t *testing.T) {
		t.Parallel()

		now := time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC)
		key := "sk-soft-overlap"
		personalSoftID := makeMatrixHexID(0xe5, 1)
		poolSoftID := makeMatrixHexID(0xe5, 2)
		pool1ID := makeMatrixHexID(0xe5, 3)
		pool2ID := makeMatrixHexID(0xe5, 4)
		pool2UnknownID := makeMatrixHexID(0xe5, 5)

		store := NewPolicyStore(nil, WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		defer store.Close()

		if err := store.Apply(PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-soft-overlap",
			Revision:       1,
			GeneratedAtMs:  now.UnixMilli(),
			ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
			Pools: []PolicySnapshotSharedPool{
				{
					PoolID:       pool1ID,
					PoolRevision: 1,
					SoftQuota: []SoftQuotaHoldSpec{{
						RuleID:         poolSoftID,
						Metric:         QuotaMetricToken,
						ModelSelector:  "gpt-4o",
						State:          SoftQuotaStateBlocked,
						Reason:         "soft_quota_exceeded",
						CoverageStatus: CoverageStatusComplete,
						Limit:          100,
						Used:           200,
					}},
				},
				{
					PoolID:       pool2ID,
					PoolRevision: 1,
					SoftQuota: []SoftQuotaHoldSpec{{
						RuleID:         pool2UnknownID,
						Metric:         QuotaMetricToken,
						ModelSelector:  "claude-sonnet-4",
						State:          SoftQuotaStateCoverageBlocked,
						Reason:         "quota_coverage_unavailable",
						CoverageStatus: CoverageStatusUnavailable,
						Limit:          100,
					}},
				},
			},
			Keys: []PolicyKeyEntry{{
				KeyID:     "key-soft-overlap",
				KeyDigest: HashAPIKey(key),
				Lifecycle: KeyLifecycleActive,
				PoolIDs:   []string{pool1ID, pool2ID},
				SoftQuota: &KeySoftQuotaSpec{
					PolicyID:       makeMatrixHexID(0xe5, 9),
					PolicyRevision: 1,
					Holds: []SoftQuotaHoldSpec{{
						RuleID:         personalSoftID,
						Metric:         QuotaMetricToken,
						ModelSelector:  "gpt-4o",
						State:          SoftQuotaStateBlocked,
						Reason:         "soft_quota_exceeded",
						CoverageStatus: CoverageStatusComplete,
						Limit:          50,
						Used:           80,
					}},
				},
			}},
		}); err != nil {
			t.Fatalf("Apply failed: %v", err)
		}

		eval := func(method, path, body string) PolicyDecision {
			r := httptest.NewRequest(method, path, strings.NewReader(body))
			r.Header.Set("Authorization", "Bearer "+key)
			return store.EvaluateRequest(r)
		}

		// Personal soft hold takes precedence over pool1 soft hold on gpt-4o.
		if dec := eval(http.MethodPost, "/v1/chat/completions", `{"model":"gpt-4o"}`); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests || dec.ErrorCode != "soft_quota_exceeded" || dec.RuleID != personalSoftID || dec.PoolID != "" {
			t.Fatalf("personal vs pool soft hold = %+v, want personal rule %s", dec, personalSoftID)
		}
		// Model-less inference request fails closed (400 model_required) when a model-scoped soft hold is active.
		if dec := eval(http.MethodPost, "/v1/chat/completions", `{}`); dec.Allowed || dec.StatusCode != http.StatusBadRequest || dec.ErrorCode != "model_required" {
			t.Fatalf("model-less inference under model soft hold = %+v, want fail-closed 400 model_required", dec)
		}
		// Catalog GET /v1/models bypasses model-scoped soft holds.
		if dec := eval(http.MethodGet, "/v1/models", ""); !dec.Allowed {
			t.Fatalf("GET /v1/models under model soft hold = %+v, want allowed", dec)
		}
		// Pool2 unknown coverage on claude-sonnet-4 fails closed with 503 quota_coverage_unavailable.
		if dec := eval(http.MethodPost, "/v1/chat/completions", `{"model":"claude-sonnet-4"}`); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable || dec.ErrorCode != "quota_coverage_unavailable" || dec.PoolID != pool2ID || dec.RuleID != pool2UnknownID {
			t.Fatalf("pool2 unknown coverage = %+v, want 503 quota_coverage_unavailable pool=%s", dec, pool2ID)
		}
	})
}

func TestPolicyCompositionCrossLayerIntersectionAndPrecedenceMatrix(t *testing.T) {
	t.Parallel()

	t.Run("CrossLayerACLIntersectionAndEmptyIntersection", func(t *testing.T) {
		t.Parallel()

		// Monday 2026-06-15 10:00 UTC.
		now := time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC)

		type aclCase struct {
			name       string
			global     *GlobalAccessLimits
			keyEntry   PolicyKeyEntry
			remoteIP   string
			path       string
			model      string
			wantAllow  bool
			wantStatus int
			wantCode   string
		}

		makeKey := func(secret string, mod func(*PolicyKeyEntry)) PolicyKeyEntry {
			entry := PolicyKeyEntry{
				KeyID:     "key-acl-" + secret,
				KeyDigest: HashAPIKey(secret),
				Lifecycle: KeyLifecycleActive,
			}
			mod(&entry)
			return entry
		}

		cases := []aclCase{
			{
				name: "global_ip_allow_intersect_key_ip_deny_allows_difference",
				global: &GlobalAccessLimits{
					IPAccess: &IPAccessSpec{RuleID: makeMatrixHexID(0xf1, 1), Mode: IPAccessModeAllowlist, CIDRs: []string{"10.0.0.0/8"}},
				},
				keyEntry: makeKey("sk-c1", func(k *PolicyKeyEntry) {
					k.IPAccess = &KeyIPAccessSpec{PolicyID: makeMatrixHexID(0xf1, 9), RuleID: makeMatrixHexID(0xf1, 2), Mode: IPAccessModeDenylist, CIDRs: []string{"10.1.0.0/16"}}
				}),
				remoteIP:  "10.2.0.5",
				path:      "/v1/chat/completions",
				model:     "gpt-4o",
				wantAllow: true,
			},
			{
				name: "global_ip_allow_intersect_key_ip_deny_blocks_overlap",
				global: &GlobalAccessLimits{
					IPAccess: &IPAccessSpec{RuleID: makeMatrixHexID(0xf1, 1), Mode: IPAccessModeAllowlist, CIDRs: []string{"10.0.0.0/8"}},
				},
				keyEntry: makeKey("sk-c2", func(k *PolicyKeyEntry) {
					k.IPAccess = &KeyIPAccessSpec{PolicyID: makeMatrixHexID(0xf1, 9), RuleID: makeMatrixHexID(0xf1, 2), Mode: IPAccessModeDenylist, CIDRs: []string{"10.1.0.0/16"}}
				}),
				remoteIP:   "10.1.2.3",
				path:       "/v1/chat/completions",
				model:      "gpt-4o",
				wantAllow:  false,
				wantStatus: http.StatusForbidden,
				wantCode:   "ip_access_denied",
			},
			{
				name: "disjoint_global_and_key_ip_allowlists_deny_global_miss_first",
				global: &GlobalAccessLimits{
					IPAccess: &IPAccessSpec{RuleID: makeMatrixHexID(0xf1, 1), Mode: IPAccessModeAllowlist, CIDRs: []string{"10.0.0.0/8"}},
				},
				keyEntry: makeKey("sk-c3", func(k *PolicyKeyEntry) {
					k.IPAccess = &KeyIPAccessSpec{PolicyID: makeMatrixHexID(0xf1, 9), RuleID: makeMatrixHexID(0xf1, 2), Mode: IPAccessModeAllowlist, CIDRs: []string{"192.168.0.0/16"}}
				}),
				remoteIP:   "192.168.1.5",
				path:       "/v1/chat/completions",
				model:      "gpt-4o",
				wantAllow:  false,
				wantStatus: http.StatusForbidden,
				wantCode:   "global_ip_denied",
			},
			{
				name: "disjoint_global_and_key_ip_allowlists_deny_key_miss_second",
				global: &GlobalAccessLimits{
					IPAccess: &IPAccessSpec{RuleID: makeMatrixHexID(0xf1, 1), Mode: IPAccessModeAllowlist, CIDRs: []string{"10.0.0.0/8"}},
				},
				keyEntry: makeKey("sk-c4", func(k *PolicyKeyEntry) {
					k.IPAccess = &KeyIPAccessSpec{PolicyID: makeMatrixHexID(0xf1, 9), RuleID: makeMatrixHexID(0xf1, 2), Mode: IPAccessModeAllowlist, CIDRs: []string{"192.168.0.0/16"}}
				}),
				remoteIP:   "10.5.5.5",
				path:       "/v1/chat/completions",
				model:      "gpt-4o",
				wantAllow:  false,
				wantStatus: http.StatusForbidden,
				wantCode:   "ip_access_denied",
			},
			{
				name: "disjoint_global_and_key_endpoint_allowlists_empty_intersection",
				global: &GlobalAccessLimits{
					EndpointAccess: &EndpointAccessSpec{RuleID: makeMatrixHexID(0xf2, 1), Mode: EndpointAccessModeAllowlist, Protocols: []string{"openai_chat"}},
				},
				keyEntry: makeKey("sk-c5", func(k *PolicyKeyEntry) {
					k.EndpointAccess = &KeyEndpointAccessSpec{PolicyID: makeMatrixHexID(0xf2, 9), RuleID: makeMatrixHexID(0xf2, 2), Mode: EndpointAccessModeAllowlist, Protocols: []string{"openai_responses"}}
				}),
				remoteIP:   "10.5.5.5",
				path:       "/v1/chat/completions",
				model:      "gpt-4o",
				wantAllow:  false,
				wantStatus: http.StatusForbidden,
				wantCode:   "endpoint_access_denied",
			},
			{
				name: "global_and_key_schedule_partial_overlap_allows_intersection",
				global: &GlobalAccessLimits{
					ScheduleAccess: &ScheduleAccessSpec{
						RuleID:   makeMatrixHexID(0xf3, 1),
						Mode:     ScheduleAccessModeAllowlist,
						Timezone: "UTC",
						Windows:  []ScheduleWindowSpec{{Days: []int{int(time.Monday)}, StartMinute: 8 * 60, EndMinute: 12 * 60}},
					},
				},
				keyEntry: makeKey("sk-c6", func(k *PolicyKeyEntry) {
					k.ScheduleAccess = &KeyScheduleAccessSpec{
						PolicyID: makeMatrixHexID(0xf3, 9),
						RuleID:   makeMatrixHexID(0xf3, 2),
						Mode:     ScheduleAccessModeAllowlist,
						Timezone: "UTC",
						Windows:  []ScheduleWindowSpec{{Days: []int{int(time.Monday)}, StartMinute: 9 * 60, EndMinute: 18 * 60}},
					}
				}),
				remoteIP:  "10.5.5.5",
				path:      "/v1/chat/completions",
				model:     "gpt-4o",
				wantAllow: true,
			},
			{
				name: "disjoint_global_and_key_schedule_allowlists_denies_at_key_schedule",
				global: &GlobalAccessLimits{
					ScheduleAccess: &ScheduleAccessSpec{
						RuleID:   makeMatrixHexID(0xf3, 1),
						Mode:     ScheduleAccessModeAllowlist,
						Timezone: "UTC",
						Windows:  []ScheduleWindowSpec{{Days: []int{int(time.Monday)}, StartMinute: 8 * 60, EndMinute: 12 * 60}},
					},
				},
				keyEntry: makeKey("sk-c7", func(k *PolicyKeyEntry) {
					k.ScheduleAccess = &KeyScheduleAccessSpec{
						PolicyID: makeMatrixHexID(0xf3, 9),
						RuleID:   makeMatrixHexID(0xf3, 2),
						Mode:     ScheduleAccessModeAllowlist,
						Timezone: "UTC",
						Windows:  []ScheduleWindowSpec{{Days: []int{int(time.Monday)}, StartMinute: 13 * 60, EndMinute: 18 * 60}},
					}
				}),
				remoteIP:   "10.5.5.5",
				path:       "/v1/chat/completions",
				model:      "gpt-4o",
				wantAllow:  false,
				wantStatus: http.StatusForbidden,
				wantCode:   "schedule_access_denied",
			},
			{
				name: "empty_ip_allowlist_denies_all",
				keyEntry: makeKey("sk-c8", func(k *PolicyKeyEntry) {
					k.IPAccess = &KeyIPAccessSpec{PolicyID: makeMatrixHexID(0xf4, 9), RuleID: makeMatrixHexID(0xf4, 1), Mode: IPAccessModeAllowlist, CIDRs: []string{}}
				}),
				remoteIP:   "10.5.5.5",
				path:       "/v1/chat/completions",
				model:      "gpt-4o",
				wantAllow:  false,
				wantStatus: http.StatusForbidden,
				wantCode:   "ip_access_denied",
			},
			{
				name: "empty_endpoint_allowlist_denies_all",
				keyEntry: makeKey("sk-c9", func(k *PolicyKeyEntry) {
					k.EndpointAccess = &KeyEndpointAccessSpec{PolicyID: makeMatrixHexID(0xf4, 9), RuleID: makeMatrixHexID(0xf4, 2), Mode: EndpointAccessModeAllowlist}
				}),
				remoteIP:   "10.5.5.5",
				path:       "/v1/chat/completions",
				model:      "gpt-4o",
				wantAllow:  false,
				wantStatus: http.StatusForbidden,
				wantCode:   "endpoint_access_denied",
			},
			{
				name: "empty_model_allowlist_denies_all",
				keyEntry: makeKey("sk-c10", func(k *PolicyKeyEntry) {
					k.ModelAccess = &KeyModelAccessSpec{PolicyID: makeMatrixHexID(0xf4, 9), RuleID: makeMatrixHexID(0xf4, 3), Mode: ModelAccessModeAllowlist, Models: []string{}}
				}),
				remoteIP:   "10.5.5.5",
				path:       "/v1/chat/completions",
				model:      "gpt-4o",
				wantAllow:  false,
				wantStatus: http.StatusForbidden,
				wantCode:   "model_not_allowed",
			},
		}

		for _, tc := range cases {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				store := NewPolicyStore(
					nil,
					WithPolicyClock(func() time.Time { return now }),
					WithPolicyFailClosedOnUnknown(true),
					WithTrustedProxies([]string{"127.0.0.1"}),
				)
				defer store.Close()

				if err := store.Apply(PolicySnapshot{
					SchemaVersion:  PolicySnapshotSchemaVersion,
					InstallationID: "inst-acl-matrix",
					Revision:       1,
					GeneratedAtMs:  now.UnixMilli(),
					ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
					GlobalAccess:   tc.global,
					Keys:           []PolicyKeyEntry{tc.keyEntry},
				}); err != nil {
					t.Fatalf("Apply failed: %v", err)
				}

				secret := strings.TrimPrefix(tc.keyEntry.KeyID, "key-acl-")
				r := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(fmt.Sprintf(`{"model":%q}`, tc.model)))
				r.RemoteAddr = "127.0.0.1:40000"
				r.Header.Set("X-Forwarded-For", tc.remoteIP)
				r.Header.Set("Authorization", "Bearer "+secret)
				dec := store.EvaluateRequest(r)
				if dec.Allowed != tc.wantAllow {
					t.Fatalf("Allowed = %v, want %v (dec=%+v)", dec.Allowed, tc.wantAllow, dec)
				}
				if !tc.wantAllow && (dec.StatusCode != tc.wantStatus || dec.ErrorCode != tc.wantCode) {
					t.Fatalf("denial = (%d %s), want (%d %s) (dec=%+v)", dec.StatusCode, dec.ErrorCode, tc.wantStatus, tc.wantCode, dec)
				}
			})
		}
	})

	t.Run("StrictNineStepPrecedenceAndZeroLeak", func(t *testing.T) {
		t.Parallel()

		now := time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC) // Monday 10:00 UTC
		activeKey := "sk-precedence-active"
		pausedKey := "sk-precedence-paused"
		wsHardKey := "sk-precedence-ws-hard"
		hardRuleID := makeMatrixHexID(0xf5, 1)
		softRuleID := makeMatrixHexID(0xf5, 2)
		wsHardRuleID := makeMatrixHexID(0xf5, 3)

		store := NewPolicyStore(
			nil,
			WithPolicyClock(func() time.Time { return now }),
			WithPolicyFailClosedOnUnknown(true),
			WithTrustedProxies([]string{"127.0.0.1"}),
		)
		defer store.Close()

		if err := store.Apply(PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-precedence",
			Revision:       1,
			GeneratedAtMs:  now.UnixMilli(),
			ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
			GlobalAccess: &GlobalAccessLimits{
				IPAccess: &IPAccessSpec{RuleID: makeMatrixHexID(0xf5, 10), Mode: IPAccessModeAllowlist, CIDRs: []string{"10.0.0.0/8"}},
				EndpointAccess: &EndpointAccessSpec{
					RuleID:    makeMatrixHexID(0xf5, 11),
					Mode:      EndpointAccessModeAllowlist,
					Protocols: []string{"openai_chat", ProtocolOpenAIResponsesWS},
				},
				ScheduleAccess: &ScheduleAccessSpec{
					RuleID:   makeMatrixHexID(0xf5, 12),
					Mode:     ScheduleAccessModeAllowlist,
					Timezone: "UTC",
					Windows:  []ScheduleWindowSpec{{Days: []int{int(time.Monday)}, StartMinute: 9 * 60, EndMinute: 12 * 60}},
				},
			},
			GlobalTraffic: &GlobalTrafficLimits{
				MaxRequestBodyBytes: 128,
				IPRPM:               20,
				IPBurst:             20,
			},
			Keys: []PolicyKeyEntry{
				{
					KeyID:     "key-prec-paused",
					KeyDigest: HashAPIKey(pausedKey),
					Lifecycle: KeyLifecyclePaused,
				},
				{
					KeyID:     "key-prec-ws-hard",
					KeyDigest: HashAPIKey(wsHardKey),
					Lifecycle: KeyLifecycleActive,
					RequestQuota: &KeyRequestQuotaSpec{
						PolicyID:       makeMatrixHexID(0xf5, 29),
						PolicyRevision: 1,
						Rules: []KeyRequestQuotaRule{{
							RuleID:      wsHardRuleID,
							Enforcement: QuotaEnforcementHard,
							Durability:  QuotaDurabilityRuntimeLocal,
							Limit:       2,
							Window:      QuotaWindowSpec{Kind: QuotaWindowKindLifetime},
						}},
					},
				},
				{
					KeyID:     "key-prec-active",
					KeyDigest: HashAPIKey(activeKey),
					Lifecycle: KeyLifecycleActive,
					IPAccess: &KeyIPAccessSpec{
						PolicyID: makeMatrixHexID(0xf5, 20),
						RuleID:   makeMatrixHexID(0xf5, 21),
						Mode:     IPAccessModeAllowlist,
						CIDRs:    []string{"10.1.0.0/16"},
					},
					EndpointAccess: &KeyEndpointAccessSpec{
						PolicyID:  makeMatrixHexID(0xf5, 20),
						RuleID:    makeMatrixHexID(0xf5, 22),
						Mode:      EndpointAccessModeAllowlist,
						Protocols: []string{"openai_chat", ProtocolOpenAIResponsesWS},
					},
					ModelAccess: &KeyModelAccessSpec{
						PolicyID:             makeMatrixHexID(0xf5, 20),
						RuleID:               makeMatrixHexID(0xf5, 23),
						Mode:                 ModelAccessModeAllowlist,
						Models:               []string{"gpt-4o", "claude-sonnet-4"},
						DenyReservedPrefixes: true,
					},
					Traffic: &KeyTrafficLimits{
						PolicyID:            makeMatrixHexID(0xf5, 20),
						PolicyRevision:      1,
						RPM:                 2,
						Burst:               2,
						MaxConcurrent:       1,
						MaxRequestBodyBytes: 64, // Tighter than global 128 -> min=64!
					},
					RequestQuota: &KeyRequestQuotaSpec{
						PolicyID:       makeMatrixHexID(0xf5, 20),
						PolicyRevision: 1,
						Rules: []KeyRequestQuotaRule{{
							RuleID:      hardRuleID,
							Enforcement: QuotaEnforcementHard,
							Durability:  QuotaDurabilityRuntimeLocal,
							Limit:       2,
							Window:      QuotaWindowSpec{Kind: QuotaWindowKindLifetime},
						}},
					},
					SoftQuota: &KeySoftQuotaSpec{
						PolicyID:       makeMatrixHexID(0xf5, 20),
						PolicyRevision: 1,
						Holds: []SoftQuotaHoldSpec{{
							RuleID:         softRuleID,
							Metric:         QuotaMetricToken,
							ModelSelector:  "claude-sonnet-4",
							State:          SoftQuotaStateBlocked,
							Reason:         "soft_quota_exceeded",
							CoverageStatus: CoverageStatusComplete,
							Limit:          100,
							Used:           150,
						}},
					},
				},
			},
		}); err != nil {
			t.Fatalf("Apply failed: %v", err)
		}

		req := func(ip, path, secret, body string, extra func(*http.Request)) PolicyDecision {
			r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
			r.RemoteAddr = "127.0.0.1:40000"
			r.Header.Set("X-Forwarded-For", ip)
			if secret != "" {
				r.Header.Set("Authorization", "Bearer "+secret)
			}
			if extra != nil {
				extra(r)
			}
			return store.EvaluateRequest(r)
		}

		// Step 1a: Global IP beats everything (even bad endpoint + bad key + bad model).
		if dec := req("198.51.100.9", "/v1/responses", pausedKey, `{"model":"bad"}`, nil); dec.Allowed || dec.ErrorCode != "global_ip_denied" {
			t.Fatalf("Step 1a = %+v, want global_ip_denied", dec)
		}
		// Step 1b: Global Endpoint beats key lifecycle & key ACL.
		if dec := req("10.1.0.5", "/v1/responses", pausedKey, `{"model":"bad"}`, nil); dec.Allowed || dec.ErrorCode != "global_endpoint_denied" {
			t.Fatalf("Step 1b = %+v, want global_endpoint_denied", dec)
		}
		// Step 3: Key Lifecycle (paused) beats key IP/model/quota.
		if dec := req("10.2.0.5", "/v1/chat/completions", pausedKey, `{"model":"bad"}`, nil); dec.Allowed || dec.StatusCode != http.StatusForbidden {
			t.Fatalf("Step 3 paused = %+v, want 403", dec)
		}
		// Step 4a: Key IP beats body limit & model ACL.
		if dec := req("10.2.0.5", "/v1/chat/completions", activeKey, strings.Repeat("a", 80), nil); dec.Allowed || dec.ErrorCode != "ip_access_denied" {
			t.Fatalf("Step 4a = %+v, want ip_access_denied", dec)
		}
		// Step 4b: Body limit min(global=128, key=64)=64 beats model ACL.
		oversized := fmt.Sprintf(`{"model":"blocked-model","pad":%q}`, strings.Repeat("x", 60))
		if dec := req("10.1.0.5", "/v1/chat/completions", activeKey, oversized, nil); dec.Allowed || dec.StatusCode != http.StatusRequestEntityTooLarge || dec.ErrorCode != "request_body_too_large" {
			t.Fatalf("Step 4b = %+v, want 413 request_body_too_large", dec)
		}
		// Step 5a: Model ACL beats compressed body / soft hold / hard quota.
		if dec := req("10.1.0.5", "/v1/chat/completions", activeKey, `{"model":"gemini-2.5-pro"}`, nil); dec.Allowed || dec.ErrorCode != "model_not_allowed" {
			t.Fatalf("Step 5a = %+v, want model_not_allowed", dec)
		}
		// Step 5b: Compressed body rejected at Model ACL inspection (403 model_acl_protocol_unsupported).
		if dec := req("10.1.0.5", "/v1/chat/completions", activeKey, `{"model":"gpt-4o"}`, func(r *http.Request) {
			r.Header.Set("Content-Encoding", "gzip")
		}); dec.Allowed || dec.StatusCode != http.StatusForbidden || dec.ErrorCode != "model_acl_protocol_unsupported" {
			t.Fatalf("Step 5b = %+v, want 403 model_acl_protocol_unsupported", dec)
		}
		// Step 6: Soft hold on claude-sonnet-4 beats Hard quota & concurrency & RPM.
		if dec := req("10.1.0.5", "/v1/chat/completions", activeKey, `{"model":"claude-sonnet-4"}`, nil); dec.Allowed || dec.ErrorCode != "soft_quota_exceeded" || dec.RuleID != softRuleID {
			t.Fatalf("Step 6 = %+v, want soft_quota_exceeded", dec)
		}
		// Step 5c vs Step 7: WS upgrade on key with ModelAccess fails at Step 5 (model_acl_protocol_unsupported);
		// WS upgrade on key with Hard Quota (no ModelAccess) reaches Step 7 (governance_ws_unsupported_for_request_quota).
		wsReq := httptest.NewRequest(http.MethodGet, "/v1/responses?model=gpt-4o", nil)
		wsReq.RemoteAddr = "127.0.0.1:40000"
		wsReq.Header.Set("X-Forwarded-For", "10.1.0.5")
		wsReq.Header.Set("Authorization", "Bearer "+activeKey)
		wsReq.Header.Set("Connection", "Upgrade")
		wsReq.Header.Set("Upgrade", "websocket")
		if dec := store.EvaluateRequest(wsReq); dec.Allowed || dec.StatusCode != http.StatusForbidden || dec.ErrorCode != "model_acl_protocol_unsupported" {
			t.Fatalf("Step 5c WS+ModelACL = %+v, want 403 model_acl_protocol_unsupported", dec)
		}
		wsHardReq := httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
		wsHardReq.RemoteAddr = "127.0.0.1:40000"
		wsHardReq.Header.Set("X-Forwarded-For", "10.1.0.5")
		wsHardReq.Header.Set("Authorization", "Bearer "+wsHardKey)
		wsHardReq.Header.Set("Connection", "Upgrade")
		wsHardReq.Header.Set("Upgrade", "websocket")
		if dec := store.EvaluateRequest(wsHardReq); dec.Allowed || dec.StatusCode != http.StatusForbidden || dec.ErrorCode != "governance_ws_unsupported_for_request_quota" {
			t.Fatalf("Step 7 WS+Hard = %+v, want 403 governance_ws_unsupported_for_request_quota", dec)
		}

		// Step 8 & 9 Zero-Leak proof: ALL 9 prior rejections MUST have consumed 0 RPM & 0 Hard quota!
		// Acquire 1st valid request (holds concurrency slot 1/1, burns RPM 1/2 and Hard 1/2).
		dec1 := req("10.1.0.5", "/v1/chat/completions", activeKey, `{"model":"gpt-4o"}`, nil)
		if !dec1.Allowed || dec1.Release == nil {
			t.Fatalf("valid req #1 after 9 rejections denied: %+v", dec1)
		}
		// While slot 1/1 is held, concurrent request #2 fails at Step 8 (429 concurrent_limit_exceeded) with 0 RPM/Hard burn!
		if decConc := req("10.1.0.5", "/v1/chat/completions", activeKey, `{"model":"gpt-4o"}`, nil); decConc.Allowed || decConc.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("Step 8 concurrent = %+v, want 429 concurrency rejection", decConc)
		}
		dec1.Release()

		// Now 2nd valid request MUST still succeed (proving Step 8 denial burned 0 RPM and 0 Hard quota)!
		dec2 := req("10.1.0.5", "/v1/chat/completions", activeKey, `{"model":"gpt-4o"}`, nil)
		if !dec2.Allowed {
			t.Fatalf("valid req #2 denied (Step 8 leaked RPM/Hard!): %+v", dec2)
		}
		if dec2.Release != nil {
			dec2.Release()
		}
		// 3rd request hits Hard quota / RPM limit (2/2).
		if dec3 := req("10.1.0.5", "/v1/chat/completions", activeKey, `{"model":"gpt-4o"}`, nil); dec3.Allowed || dec3.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("req #3 = %+v, want 429 exhaustion", dec3)
		}
	})

	t.Run("FourLayerTrafficStrictMergeAndZeroTokenLeak", func(t *testing.T) {
		t.Parallel()

		now := time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC)
		key := "sk-four-layer-traffic"

		store := NewPolicyStore(
			nil,
			WithPolicyClock(func() time.Time { return now }),
			WithPolicyFailClosedOnUnknown(true),
			WithDefaultGlobalTraffic(GlobalTrafficLimits{
				GlobalRPM:           100,
				GlobalBurst:         100,
				MaxRequestBodyBytes: 96, // Tighter than snapshot global (200) and key (150)!
			}),
		)
		defer store.Close()

		if err := store.Apply(PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-4layer-traffic",
			Revision:       1,
			GeneratedAtMs:  now.UnixMilli(),
			ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
			GlobalTraffic: &GlobalTrafficLimits{
				GlobalRPM:           5,
				GlobalBurst:         5,
				MaxRequestBodyBytes: 200,
			},
			Keys: []PolicyKeyEntry{{
				KeyID:     "key-4layer",
				KeyDigest: HashAPIKey(key),
				Lifecycle: KeyLifecycleActive,
				Traffic: &KeyTrafficLimits{
					PolicyID:            makeMatrixHexID(0xf6, 1),
					PolicyRevision:      1,
					RPM:                 4,
					Burst:               4,
					MaxRequestBodyBytes: 150,
					ModelLimits: []ModelTrafficSpec{{
						RuleID: makeMatrixHexID(0xf6, 2),
						Model:  "gpt-4o",
						RPM:    2,
						Burst:  2,
					}},
				},
			}},
		}); err != nil {
			t.Fatalf("Apply failed: %v", err)
		}

		post := func(body string) PolicyDecision {
			r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
			r.RemoteAddr = "10.9.9.9:50000"
			r.Header.Set("Authorization", "Bearer "+key)
			dec := store.EvaluateRequest(r)
			if dec.Allowed && dec.Release != nil {
				dec.Release()
			}
			return dec
		}

		// Env body limit (96) wins over snapshot global (200) and key (150).
		bigBody := fmt.Sprintf(`{"model":"gpt-4o","pad":%q}`, strings.Repeat("z", 90))
		if dec := post(bigBody); dec.Allowed || dec.StatusCode != http.StatusRequestEntityTooLarge {
			t.Fatalf("env min body limit (96) = %+v, want 413", dec)
		}
		// Compressed body with model-scoped traffic limit fails closed at model extraction with 403 and 0 token burn.
		gzipReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o"}`))
		gzipReq.RemoteAddr = "10.9.9.9:50000"
		gzipReq.Header.Set("Authorization", "Bearer "+key)
		gzipReq.Header.Set("Content-Encoding", "gzip")
		if dec := store.EvaluateRequest(gzipReq); dec.Allowed || dec.StatusCode != http.StatusForbidden || dec.ErrorCode != "model_acl_protocol_unsupported" {
			t.Fatalf("gzip under model-scoped traffic = %+v, want 403 model_acl_protocol_unsupported", dec)
		}

		// Consume 2 gpt-4o requests (model RPM=2/2, key RPM=2/4, global RPM=2/5).
		for i := range 2 {
			if dec := post(`{"model":"gpt-4o"}`); !dec.Allowed {
				t.Fatalf("gpt-4o #%d denied: %+v", i+1, dec)
			}
		}
		// 3 rejected gpt-4o requests hit model RPM (2/2) and MUST NOT burn key RPM (2/4) or global RPM (2/5)!
		for i := range 3 {
			if dec := post(`{"model":"gpt-4o"}`); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests {
				t.Fatalf("model RPM exceeded #%d = %+v, want 429", i+1, dec)
			}
		}
		// Switch to claude-sonnet-4: exact 2 remaining key RPM tokens (4 - 2 = 2) MUST succeed!
		for i := range 2 {
			if dec := post(`{"model":"claude-sonnet-4"}`); !dec.Allowed {
				t.Fatalf("claude #%d denied (model RPM denial leaked key RPM!): %+v", i+1, dec)
			}
		}
		// 3rd claude request hits key RPM (4/4).
		if dec := post(`{"model":"claude-sonnet-4"}`); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("claude #3 = %+v, want 429 key RPM exhaustion", dec)
		}
	})
}
