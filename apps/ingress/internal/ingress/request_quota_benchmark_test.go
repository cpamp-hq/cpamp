package ingress

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func newDurableQuotaBenchmarkStore(
	b *testing.B,
	window QuotaWindowSpec,
	limit int64,
	nowFn func() time.Time,
) (*PolicyStore, string) {
	b.Helper()
	dir := filepath.Join(b.TempDir(), "ingress-bench-state")
	secret := "sk-bench-durable-quota"
	store := NewPolicyStore(
		nil,
		WithDurableStateDir(dir),
		WithPolicyClock(nowFn),
		WithPolicyFailClosedOnUnknown(true),
	)
	b.Cleanup(func() {
		_ = store.Close()
	})
	start := nowFn()
	snap := PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-bench",
		Generation:     "gen-bench",
		Revision:       1,
		RestoreEpoch:   1,
		GeneratedAtMs:  start.UnixMilli(),
		ExpiresAtMs:    start.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{
			{
				KeyID:     "key-bench",
				KeyDigest: HashAPIKey(secret),
				Lifecycle: KeyLifecycleActive,
				RequestQuota: &KeyRequestQuotaSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					Rules: []KeyRequestQuotaRule{
						{
							RuleID:      testRuleID1,
							Enforcement: QuotaEnforcementHard,
							Durability:  QuotaDurabilityCrashDurable,
							Limit:       limit,
							Window:      window,
						},
					},
				},
			},
		},
	}
	if err := store.Apply(snap); err != nil {
		b.Fatalf("Apply: %v", err)
	}
	return store, secret
}

func BenchmarkDurableQuotaAdmission_Fixed(b *testing.B) {
	now := time.UnixMilli(1_700_000_000_000)
	store, secret := newDurableQuotaBenchmarkStore(
		b,
		QuotaWindowSpec{
			Kind:       QuotaWindowKindFixed,
			DurationMs: 24 * 60 * 60 * 1000,
			AnchorMs:   now.UnixMilli(),
		},
		1_000_000_000,
		func() time.Time { return now },
	)
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	req.Header.Set("Authorization", "Bearer "+secret)

	b.ReportAllocs()
	for b.Loop() {
		dec := store.EvaluateRequest(req)
		if !dec.Allowed {
			b.Fatalf("unexpected denial: %+v", dec)
		}
		if dec.Release != nil {
			dec.Release()
		}
	}
}

func benchmarkDurableQuotaRolling(b *testing.B, steadyEntries int) {
	b.Helper()
	var clockMu sync.Mutex
	now := time.UnixMilli(1_700_000_000_000)
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advanceMs := func() {
		clockMu.Lock()
		now = now.Add(time.Millisecond)
		clockMu.Unlock()
	}

	durationMs := int64(steadyEntries)
	store, secret := newDurableQuotaBenchmarkStore(
		b,
		QuotaWindowSpec{
			Kind:       QuotaWindowKindRolling,
			DurationMs: durationMs,
		},
		MaxHardRollingRequestLimit,
		getNow,
	)

	req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	req.Header.Set("Authorization", "Bearer "+secret)

	// Pre-populate steadyEntries - 1 entries spaced 1ms apart so each iteration
	// evaluates and writes steady-state N active rolling timestamps.
	for i := range steadyEntries - 1 {
		dec := store.EvaluateRequest(req)
		if !dec.Allowed {
			b.Fatalf("warmup %d denied: %+v", i, dec)
		}
		if dec.Release != nil {
			dec.Release()
		}
		advanceMs()
	}

	b.ReportAllocs()
	for b.Loop() {
		advanceMs()
		dec := store.EvaluateRequest(req)
		if !dec.Allowed {
			b.Fatalf("unexpected denial: %+v", dec)
		}
		if dec.Release != nil {
			dec.Release()
		}
	}
}

func BenchmarkDurableQuotaAdmission_Rolling100(b *testing.B) {
	benchmarkDurableQuotaRolling(b, 100)
}

func BenchmarkDurableQuotaAdmission_Rolling1000(b *testing.B) {
	benchmarkDurableQuotaRolling(b, 1000)
}

func BenchmarkDurableQuotaAdmission_Concurrent(b *testing.B) {
	now := time.UnixMilli(1_700_000_000_000)
	dir := filepath.Join(b.TempDir(), "ingress-bench-concurrent")
	store := NewPolicyStore(
		nil,
		WithDurableStateDir(dir),
		WithPolicyClock(func() time.Time { return now }),
		WithPolicyFailClosedOnUnknown(true),
	)
	b.Cleanup(func() {
		_ = store.Close()
	})

	const numKeys = 16
	secrets := make([]string, numKeys)
	keys := make([]PolicyKeyEntry, numKeys)
	for i := range numKeys {
		sec := fmt.Sprintf("sk-bench-conc-%02d", i)
		secrets[i] = sec
		keys[i] = PolicyKeyEntry{
			KeyID:     fmt.Sprintf("key-conc-%02d", i),
			KeyDigest: HashAPIKey(sec),
			Lifecycle: KeyLifecycleActive,
			RequestQuota: &KeyRequestQuotaSpec{
				PolicyID:       testPolicyID1,
				PolicyRevision: 1,
				Rules: []KeyRequestQuotaRule{
					{
						RuleID:      testRuleID1,
						Enforcement: QuotaEnforcementHard,
						Durability:  QuotaDurabilityCrashDurable,
						Limit:       1_000_000_000,
						Window: QuotaWindowSpec{
							Kind:       QuotaWindowKindFixed,
							DurationMs: 24 * 60 * 60 * 1000,
							AnchorMs:   now.UnixMilli(),
						},
					},
				},
			},
		}
	}
	snap := PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-bench-conc",
		Generation:     "gen-bench-conc",
		Revision:       1,
		RestoreEpoch:   1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys:           keys,
	}
	if err := store.Apply(snap); err != nil {
		b.Fatalf("Apply: %v", err)
	}

	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		idx := 0
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		for pb.Next() {
			req.Header.Set("Authorization", "Bearer "+secrets[idx%numKeys])
			idx++
			dec := store.EvaluateRequest(req)
			if !dec.Allowed {
				b.Fatalf("concurrent admission denied: %+v", dec)
			}
			if dec.Release != nil {
				dec.Release()
			}
		}
	})
	b.StopTimer()
}
