package ingress

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func buildBenchPolicyStore(b *testing.B, keyCount int, withTraffic bool) (*PolicyStore, []*http.Request) {
	b.Helper()

	now := time.Now()
	keys := make([]PolicyKeyEntry, keyCount)
	reqs := make([]*http.Request, keyCount)
	for i := range keyCount {
		secret := fmt.Sprintf("cpamp_sk_bench_%04d", i)
		entry := PolicyKeyEntry{
			KeyID:     fmt.Sprintf("key-bench-%04d", i),
			KeyDigest: HashAPIKey(secret),
			Lifecycle: KeyLifecycleActive,
		}
		if withTraffic {
			entry.Traffic = &KeyTrafficLimits{
				PolicyID:            "0123456789abcdef0123456789abcdef",
				PolicyRevision:      1,
				RPM:                 10_000_000,
				Burst:               10_000_000,
				MaxConcurrent:       10_000,
				MaxRequestBodyBytes: 4 << 20,
				RPMRuleID:           "11111111111111111111111111111111",
				ConcurrencyRuleID:   "22222222222222222222222222222222",
				BodySizeRuleID:      "33333333333333333333333333333333",
			}
		}
		keys[i] = entry

		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		req.ContentLength = 1024
		req.Header.Set("Authorization", "Bearer "+secret)
		reqs[i] = req
	}

	snap := PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-bench",
		Generation:     "gen-bench",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys:           keys,
	}
	if withTraffic {
		snap.GlobalTraffic = &GlobalTrafficLimits{
			MaxConcurrentRequests: 100_000,
			MaxRequestBodyBytes:   8 << 20,
			InvalidKeyRPM:         1000,
			InvalidKeyBurst:       100,
		}
	}

	store := NewPolicyStore(nil, WithPolicyFailClosedOnEmpty(true), WithPolicyFailClosedOnUnknown(true))
	if err := store.Apply(snap); err != nil {
		b.Fatalf("Apply bench snapshot failed: %v", err)
	}
	return store, reqs
}

// BenchmarkEvaluateRequest_A_LifecycleOnly measures baseline Stage 1 lifecycle-only admission.
func BenchmarkEvaluateRequest_A_LifecycleOnly(b *testing.B) {
	store, reqs := buildBenchPolicyStore(b, 1, false)
	req := reqs[0]

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		dec := store.EvaluateRequest(req)
		if !dec.Allowed {
			b.Fatalf("unexpected denial: %+v", dec)
		}
		if dec.Release != nil {
			dec.Release()
		}
	}
}

// BenchmarkEvaluateRequest_B_LifecyclePlusTrafficLimits measures Stage 2 full admission
// (lifecycle + RPM + per-key/global concurrency + body size pre-check).
func BenchmarkEvaluateRequest_B_LifecyclePlusTrafficLimits(b *testing.B) {
	store, reqs := buildBenchPolicyStore(b, 1, true)
	req := reqs[0]

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		dec := store.EvaluateRequest(req)
		if !dec.Allowed {
			b.Fatalf("unexpected denial: %+v", dec)
		}
		if dec.Release != nil {
			dec.Release()
		}
	}
}

// BenchmarkEvaluateRequest_A_LifecycleOnly_Parallel measures parallel lifecycle-only throughput.
func BenchmarkEvaluateRequest_A_LifecycleOnly_Parallel(b *testing.B) {
	store, reqs := buildBenchPolicyStore(b, 1, false)
	req := reqs[0]

	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			dec := store.EvaluateRequest(req)
			if !dec.Allowed {
				b.Fatalf("unexpected denial: %+v", dec)
			}
			if dec.Release != nil {
				dec.Release()
			}
		}
	})
}

// BenchmarkEvaluateRequest_B_HotKey_Parallel measures high-concurrency single hot-key
// throughput and latency with RPM + concurrency + body cap active.
func BenchmarkEvaluateRequest_B_HotKey_Parallel(b *testing.B) {
	store, reqs := buildBenchPolicyStore(b, 1, true)
	req := reqs[0]

	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			dec := store.EvaluateRequest(req)
			if !dec.Allowed {
				b.Fatalf("unexpected denial: %+v", dec)
			}
			if dec.Release != nil {
				dec.Release()
			}
		}
	})
}

// BenchmarkEvaluateRequest_B_MultiKey_Parallel measures high-concurrency sharded throughput
// across 256 active keys with RPM + concurrency + body cap active.
func BenchmarkEvaluateRequest_B_MultiKey_Parallel(b *testing.B) {
	store, reqs := buildBenchPolicyStore(b, 256, true)

	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		idx := 0
		for pb.Next() {
			dec := store.EvaluateRequest(reqs[idx&255])
			idx++
			if !dec.Allowed {
				b.Fatalf("unexpected denial: %+v", dec)
			}
			if dec.Release != nil {
				dec.Release()
			}
		}
	})
}

func BenchmarkResolveClientIP_Direct(b *testing.B) {
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	req.RemoteAddr = "198.51.100.42:54321"
	req.Header.Set("X-Forwarded-For", "203.0.113.1, 10.0.0.1")

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if ip := ResolveClientIP(req, nil); ip == "" {
			b.Fatal("empty IP")
		}
	}
}

func BenchmarkResolveClientIP_TrustedProxyXFF(b *testing.B) {
	trusted, err := ParseTrustedProxies([]string{"10.0.0.0/8", "172.16.0.0/12"})
	if err != nil {
		b.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	req.RemoteAddr = "10.0.0.1:54321"
	req.Header.Set("X-Forwarded-For", "1.1.1.1, 203.0.113.42, 172.16.0.5, 10.0.0.9")

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if ip := ResolveClientIP(req, trusted); ip != "203.0.113.42" {
			b.Fatalf("unexpected IP: %q", ip)
		}
	}
}
