package ingress

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	perfBenchPolicyID  = "55555555555555555555555555555501"
	perfBenchRuleIPG   = "66666666666666666666666666666601"
	perfBenchRuleEPG   = "66666666666666666666666666666602"
	perfBenchRuleSchG  = "66666666666666666666666666666603"
	perfBenchRuleBanG  = "66666666666666666666666666666604"
	perfBenchRuleIPK   = "66666666666666666666666666666611"
	perfBenchRuleEPK   = "66666666666666666666666666666612"
	perfBenchRuleSchK  = "66666666666666666666666666666613"
	perfBenchRuleModK  = "66666666666666666666666666666614"
	perfBenchRuleRPM   = "66666666666666666666666666666615"
	perfBenchRuleRPS   = "66666666666666666666666666666616"
	perfBenchRuleConc  = "66666666666666666666666666666617"
	perfBenchRuleBody  = "66666666666666666666666666666618"
	perfBenchRuleQuota = "66666666666666666666666666666619"
)

type perfPolicyOptions struct {
	keyCount           int
	maxRequestBody     int64
	enableModelACL     bool
	enableQueue        bool
	enableAnomalyIPBan bool
	invalidKeyRPM      int
	invalidKeyBurst    int
	trustedProxies     []string
}

func defaultFullGovernanceOpts(keyCount int) perfPolicyOptions {
	return perfPolicyOptions{
		keyCount:           keyCount,
		maxRequestBody:     16 << 20, // 16 MiB
		enableModelACL:     true,
		enableQueue:        true,
		enableAnomalyIPBan: true,
		invalidKeyRPM:      60,
		invalidKeyBurst:    10,
	}
}

func buildFullGovernanceSnapshot(now time.Time, opts perfPolicyOptions) (PolicySnapshot, []string) {
	if opts.keyCount <= 0 {
		opts.keyCount = 1
	}
	secrets := make([]string, opts.keyCount)
	keys := make([]PolicyKeyEntry, opts.keyCount)

	for i := range opts.keyCount {
		secret := fmt.Sprintf("sk-perf-bench-key-%04d", i)
		secrets[i] = secret

		traffic := &KeyTrafficLimits{
			PolicyID:            perfBenchPolicyID,
			PolicyRevision:      5,
			RPM:                 10_000_000,
			Burst:               10_000_000,
			RPS:                 1_000_000,
			RPSBurst:            1_000_000,
			MaxConcurrent:       4096,
			MaxRequestBodyBytes: opts.maxRequestBody,
			RPMRuleID:           perfBenchRuleRPM,
			RPSRuleID:           perfBenchRuleRPS,
			ConcurrencyRuleID:   perfBenchRuleConc,
			BodySizeRuleID:      perfBenchRuleBody,
		}
		if opts.enableQueue {
			traffic.QueueMaxDepth = 256
			traffic.QueueTimeoutMs = 5000
		}

		entry := PolicyKeyEntry{
			KeyID:     fmt.Sprintf("key-perf-%04d", i),
			KeyDigest: HashAPIKey(secret),
			Lifecycle: KeyLifecycleActive,
			Traffic:   traffic,
			IPAccess: &KeyIPAccessSpec{
				PolicyID:       perfBenchPolicyID,
				PolicyRevision: 5,
				RuleID:         perfBenchRuleIPK,
				Mode:           IPAccessModeDenylist,
				CIDRs:          []string{"192.0.2.0/24", "198.51.100.0/24"},
			},
			EndpointAccess: &KeyEndpointAccessSpec{
				PolicyID:       perfBenchPolicyID,
				PolicyRevision: 5,
				RuleID:         perfBenchRuleEPK,
				Mode:           EndpointAccessModeAllowlist,
				Protocols:      []string{ProtocolOpenAIChat, ProtocolOpenAIResponses, ProtocolAnthropicMessages, ProtocolOpenAIModels},
				Endpoints:      []string{"/v1/chat/completions", "/v1/responses", "/v1/messages", "/v1/models"},
			},
			ScheduleAccess: &KeyScheduleAccessSpec{
				PolicyID:       perfBenchPolicyID,
				PolicyRevision: 5,
				RuleID:         perfBenchRuleSchK,
				Mode:           ScheduleAccessModeAllowlist,
				Timezone:       "UTC",
				Windows: []ScheduleWindowSpec{
					{Days: []int{0, 1, 2, 3, 4, 5, 6}, StartMinute: 0, EndMinute: 1440},
				},
			},
			RequestQuota: &KeyRequestQuotaSpec{
				PolicyID:       perfBenchPolicyID,
				PolicyRevision: 5,
				Rules: []KeyRequestQuotaRule{
					{
						RuleID:      perfBenchRuleQuota,
						Enforcement: QuotaEnforcementHard,
						Durability:  QuotaDurabilityRuntimeLocal,
						Limit:       100_000_000,
						Window: QuotaWindowSpec{
							Kind:       QuotaWindowKindFixed,
							DurationMs: int64(24 * time.Hour / time.Millisecond),
							AnchorMs:   now.Truncate(24 * time.Hour).UnixMilli(),
							Timezone:   "UTC",
						},
					},
				},
			},
		}
		if opts.enableModelACL {
			entry.ModelAccess = &KeyModelAccessSpec{
				PolicyID:             perfBenchPolicyID,
				PolicyRevision:       5,
				RuleID:               perfBenchRuleModK,
				Mode:                 ModelAccessModeAllowlist,
				Models:               []string{"gpt-6-astra", "claude-4.6-sonnet", "gemini-4-neon"},
				DenyReservedPrefixes: true,
			}
		}
		keys[i] = entry
	}

	globalAccess := &GlobalAccessLimits{
		IPAccess: &IPAccessSpec{
			RuleID: perfBenchRuleIPG,
			Mode:   IPAccessModeDenylist,
			CIDRs:  []string{"203.0.113.0/24"},
		},
		EndpointAccess: &EndpointAccessSpec{
			RuleID:    perfBenchRuleEPG,
			Mode:      EndpointAccessModeAllowlist,
			Protocols: []string{ProtocolOpenAIChat, ProtocolOpenAIResponses, ProtocolAnthropicMessages, ProtocolOpenAIModels},
			Endpoints: []string{"/v1/chat/completions", "/v1/responses", "/v1/messages", "/v1/models"},
		},
		ScheduleAccess: &ScheduleAccessSpec{
			RuleID:   perfBenchRuleSchG,
			Mode:     ScheduleAccessModeAllowlist,
			Timezone: "UTC",
			Windows: []ScheduleWindowSpec{
				{Days: []int{0, 1, 2, 3, 4, 5, 6}, StartMinute: 0, EndMinute: 1440},
			},
		},
	}
	if opts.enableAnomalyIPBan {
		globalAccess.AnomalyIPBan = &AnomalyIPBanSpec{
			RuleID:             perfBenchRuleBanG,
			Enabled:            true,
			FailureThreshold:   5,
			WindowSeconds:      60,
			BanDurationSeconds: 120,
			MaxTrackedIPs:      MaxAnomalyIPBanTrackedIPs,
		}
	}

	globalTraffic := &GlobalTrafficLimits{
		MaxConcurrentRequests: 8192,
		MaxRequestBodyBytes:   opts.maxRequestBody,
		InvalidKeyRPM:         opts.invalidKeyRPM,
		InvalidKeyBurst:       opts.invalidKeyBurst,
		GlobalRPM:             20_000_000,
		GlobalBurst:           20_000_000,
		GlobalRPS:             2_000_000,
		GlobalRPSBurst:        2_000_000,
		IPRPM:                 10_000_000,
		IPBurst:               10_000_000,
		IPMaxConcurrent:       4096,
	}
	if opts.enableQueue {
		globalTraffic.QueueMaxDepth = 512
		globalTraffic.QueueTimeoutMs = 5000
	}

	return PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-perf-ab",
		Generation:     "gen-perf-ab",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		GlobalAccess:   globalAccess,
		GlobalTraffic:  globalTraffic,
		Keys:           keys,
	}, secrets
}

func newFullGovernanceStore(tb testing.TB, opts perfPolicyOptions) (*PolicyStore, []string) {
	tb.Helper()
	now := time.Now().UTC()
	snap, secrets := buildFullGovernanceSnapshot(now, opts)
	storeOpts := []PolicyStoreOption{
		WithPolicyFailClosedOnEmpty(true),
		WithPolicyFailClosedOnUnknown(true),
	}
	if len(opts.trustedProxies) > 0 {
		storeOpts = append(storeOpts, WithTrustedProxies(opts.trustedProxies))
	}
	store := NewPolicyStore(nil, storeOpts...)
	tb.Cleanup(func() { _ = store.Close() })
	if err := store.Apply(snap); err != nil {
		tb.Fatalf("Apply full governance snapshot: %v", err)
	}
	return store, secrets
}

type perfProxyEnv struct {
	upstream *httptest.Server
	ingress  *httptest.Server
	store    *PolicyStore
	secrets  []string
	client   *http.Client
}

func newPerfProxyEnv(tb testing.TB, upstreamHandler http.Handler, governanceOn bool, opts perfPolicyOptions) *perfProxyEnv {
	tb.Helper()
	upstream := httptest.NewServer(upstreamHandler)
	tb.Cleanup(upstream.Close)

	managerURL, err := url.Parse("http://127.0.0.1:1")
	if err != nil {
		tb.Fatalf("parse manager url: %v", err)
	}
	gatewayURL, err := url.Parse(upstream.URL)
	if err != nil {
		tb.Fatalf("parse gateway url: %v", err)
	}

	h := NewHandler(NewTransitionalClassifier(), managerURL, gatewayURL, log.New(io.Discard, "", 0))
	var store *PolicyStore
	var secrets []string
	if governanceOn {
		store, secrets = newFullGovernanceStore(tb, opts)
		h.EnablePolicyStore(store)
	} else {
		_, secrets = buildFullGovernanceSnapshot(time.Now().UTC(), opts)
	}

	ingressSrv := httptest.NewServer(h)
	tb.Cleanup(ingressSrv.Close)

	tr := &http.Transport{
		Proxy: nil,
		DialContext: (&net.Dialer{
			Timeout:   5 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		MaxIdleConns:        1024,
		MaxIdleConnsPerHost: 1024,
		IdleConnTimeout:     60 * time.Second,
		DisableCompression:  true,
	}
	tb.Cleanup(tr.CloseIdleConnections)

	return &perfProxyEnv{
		upstream: upstream,
		ingress:  ingressSrv,
		store:    store,
		secrets:  secrets,
		client:   &http.Client{Transport: tr},
	}
}

func percentileDurationNs(samples []int64, pct float64) float64 {
	if len(samples) == 0 {
		return 0
	}
	cp := slices.Clone(samples)
	slices.Sort(cp)
	idx := int(float64(len(cp)-1) * pct)
	if idx < 0 {
		idx = 0
	}
	if idx >= len(cp) {
		idx = len(cp) - 1
	}
	return float64(cp[idx])
}

func buildLargeChatPayload(sizeBytes int, model string) []byte {
	prefix := []byte(`{"model":"` + model + `","stream":false,"messages":[{"role":"user","content":"`)
	suffix := []byte(`"}]}`)
	padLen := sizeBytes - len(prefix) - len(suffix)
	if padLen < 16 {
		padLen = 16
	}
	buf := make([]byte, 0, len(prefix)+padLen+len(suffix))
	buf = append(buf, prefix...)
	buf = append(buf, bytes.Repeat([]byte("a"), padLen)...)
	buf = append(buf, suffix...)
	return buf
}

func makeMockJSONUpstream() http.Handler {
	respBody := []byte(`{"id":"chatcmpl-perf","object":"chat.completion","model":"gpt-6-astra","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil {
			_, _ = io.Copy(io.Discard, r.Body)
			_ = r.Body.Close()
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", strconv.Itoa(len(respBody)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(respBody)
	})
}

func makeMockSSEUpstream(chunks int, chunkInterval time.Duration, holdUntilCancel bool) http.Handler {
	firstEvent := []byte("data: {\"id\":\"sse-0\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n")
	nextEvent := []byte("data: {\"id\":\"sse-n\",\"choices\":[{\"delta\":{\"content\":\".\"}}]}\n\n")
	doneEvent := []byte("data: [DONE]\n\n")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil {
			_, _ = io.Copy(io.Discard, r.Body)
			_ = r.Body.Close()
		}
		flusher, _ := w.(http.Flusher)
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(firstEvent)
		if flusher != nil {
			flusher.Flush()
		}
		if holdUntilCancel {
			if chunkInterval > 0 {
				ticker := time.NewTicker(chunkInterval)
				defer ticker.Stop()
				for {
					select {
					case <-r.Context().Done():
						return
					case <-ticker.C:
						if _, err := w.Write(nextEvent); err != nil {
							return
						}
						if flusher != nil {
							flusher.Flush()
						}
					}
				}
			}
			<-r.Context().Done()
			return
		}
		for i := 1; i < chunks; i++ {
			if chunkInterval > 0 {
				select {
				case <-r.Context().Done():
					return
				case <-time.After(chunkInterval):
				}
			}
			if _, err := w.Write(nextEvent); err != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		_, _ = w.Write(doneEvent)
		if flusher != nil {
			flusher.Flush()
		}
	})
}

// ---------------------------------------------------------------------------
// Group 1 — SSE Long-Lived Concurrency Ladder (Governance Off vs On)
// ---------------------------------------------------------------------------

func runSSELadderWave(tb testing.TB, env *perfProxyEnv, concurrency int, slowReadDelay time.Duration) (ttftP50Ms, ttftP99Ms float64, heapAllocKiB float64, goroutineDelta int) {
	tb.Helper()
	runtime.GC()
	gBefore := runtime.NumGoroutine()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ttftNs := make([]int64, concurrency)
	ready := make(chan struct{}, concurrency)
	errCh := make(chan error, concurrency)
	var wg sync.WaitGroup
	payload := []byte(`{"model":"gpt-6-astra","stream":true,"messages":[{"role":"user","content":"sse"}]}`)

	const rampBatch = 64
	for base := 0; base < concurrency; base += rampBatch {
		end := base + rampBatch
		if end > concurrency {
			end = concurrency
		}
		batchCount := end - base
		for i := base; i < end; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				req, err := http.NewRequestWithContext(ctx, http.MethodPost, env.ingress.URL+"/v1/chat/completions", bytes.NewReader(payload))
				if err != nil {
					errCh <- err
					return
				}
				req.Header.Set("Authorization", "Bearer "+env.secrets[idx%len(env.secrets)])
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Accept", "text/event-stream")

				start := time.Now()
				resp, err := env.client.Do(req)
				if err != nil {
					errCh <- err
					return
				}
				defer func() { _ = resp.Body.Close() }()
				if resp.StatusCode != http.StatusOK {
					errCh <- fmt.Errorf("sse status = %d", resp.StatusCode)
					return
				}
				buf := make([]byte, 256)
				n, err := resp.Body.Read(buf)
				if err != nil || n == 0 {
					errCh <- fmt.Errorf("sse first chunk read n=%d err=%v", n, err)
					return
				}
				ttftNs[idx] = time.Since(start).Nanoseconds()
				ready <- struct{}{}
				if slowReadDelay > 0 {
					select {
					case <-ctx.Done():
						return
					case <-time.After(slowReadDelay):
					}
				}
				<-ctx.Done()
			}(i)
		}
		for range batchCount {
			select {
			case err := <-errCh:
				cancel()
				wg.Wait()
				tb.Fatalf("SSE wave failed: %v", err)
			case <-ready:
			}
		}
	}

	var memPeak runtime.MemStats
	runtime.ReadMemStats(&memPeak)
	heapAllocKiB = float64(memPeak.HeapAlloc) / 1024.0

	// Cancel all concurrent SSE streams and confirm clean release.
	cancel()
	wg.Wait()

	if env.store != nil {
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if env.store.Diagnostics().ActiveInFlight == 0 {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		if inflight := env.store.Diagnostics().ActiveInFlight; inflight != 0 {
			tb.Fatalf("SSE post-cancel ActiveInFlight = %d, want 0", inflight)
		}
	}

	// Allow closed transport goroutines to wind down before sampling delta.
	env.client.CloseIdleConnections()
	deadline := time.Now().Add(1 * time.Second)
	for time.Now().Before(deadline) {
		if runtime.NumGoroutine()-gBefore <= 8 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	goroutineDelta = runtime.NumGoroutine() - gBefore
	ttftP50Ms = percentileDurationNs(ttftNs, 0.50) / 1e6
	ttftP99Ms = percentileDurationNs(ttftNs, 0.99) / 1e6
	return ttftP50Ms, ttftP99Ms, heapAllocKiB, goroutineDelta
}

func benchmarkGroup1SSE(b *testing.B, governanceOn bool, concurrency int) {
	opts := defaultFullGovernanceOpts(64)
	env := newPerfProxyEnv(b, makeMockSSEUpstream(0, 50*time.Millisecond, true), governanceOn, opts)

	var totalP50, totalP99, totalHeap float64
	var maxGoroutineDelta int
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		p50, p99, heapKiB, gDelta := runSSELadderWave(b, env, concurrency, 0)
		totalP50 += p50
		totalP99 += p99
		totalHeap += heapKiB
		if gDelta > maxGoroutineDelta {
			maxGoroutineDelta = gDelta
		}
	}
	b.StopTimer()
	if b.N > 0 {
		b.ReportMetric(totalP50/float64(b.N), "ttft-p50-ms")
		b.ReportMetric(totalP99/float64(b.N), "ttft-p99-ms")
		b.ReportMetric(totalHeap/float64(b.N), "peak-heap-KiB")
		b.ReportMetric(float64(maxGoroutineDelta), "goroutine-delta")
	}
}

func BenchmarkGovernanceAB_Group1_SSE100_Off(b *testing.B) {
	benchmarkGroup1SSE(b, false, 100)
}

func BenchmarkGovernanceAB_Group1_SSE100_On(b *testing.B) {
	benchmarkGroup1SSE(b, true, 100)
}

func BenchmarkGovernanceAB_Group1_SSE500_Off(b *testing.B) {
	benchmarkGroup1SSE(b, false, 500)
}

func BenchmarkGovernanceAB_Group1_SSE500_On(b *testing.B) {
	benchmarkGroup1SSE(b, true, 500)
}

func TestGovernancePerfInvariants_Group1_SSESlowReaderAndCancelRelease(t *testing.T) {
	opts := defaultFullGovernanceOpts(32)
	env := newPerfProxyEnv(t, makeMockSSEUpstream(0, 20*time.Millisecond, true), true, opts)
	p50, p99, _, _ := runSSELadderWave(t, env, 64, 30*time.Millisecond)
	if p50 < 0 || p99 < 0 {
		t.Fatalf("unexpected negative TTFT: p50=%f p99=%f", p50, p99)
	}
	if diag := env.store.Diagnostics(); diag.ActiveInFlight != 0 {
		t.Fatalf("expected ActiveInFlight=0 after SSE cancel, got %d", diag.ActiveInFlight)
	}
}

// ---------------------------------------------------------------------------
// Group 2 — High-RPS Short Requests (Admission Micro + Full HTTP Proxy A/B)
// ---------------------------------------------------------------------------

func benchmarkGroup2AdmissionMicro(b *testing.B, keyCount int) {
	opts := defaultFullGovernanceOpts(keyCount)
	opts.enableModelACL = false // pure memory admission baseline (body-free per §6)
	store, secrets := newFullGovernanceStore(b, opts)

	reqs := make([]*http.Request, keyCount)
	for i := range keyCount {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		req.RemoteAddr = fmt.Sprintf("10.10.%d.%d:44321", (i/250)%250, (i%250)+1)
		req.Header.Set("Authorization", "Bearer "+secrets[i])
		reqs[i] = req
	}

	var sampleMu sync.Mutex
	samples := make([]int64, 0, 8192)
	var seq atomic.Uint64

	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		const maxLocal = 1024
		localSamples := make([]int64, 0, 256)
		rng := rand.New(rand.NewPCG(0x5b2a11ce, seq.Add(1)+1))
		var seen uint64
		for pb.Next() {
			n := seq.Add(1)
			req := reqs[int(n)%keyCount]
			sample := (n & 63) == 0
			var start time.Time
			if sample {
				start = time.Now()
			}
			dec := store.EvaluateRequest(req)
			if !dec.Allowed {
				b.Errorf("unexpected denial: %+v", dec)
				return
			}
			if dec.Release != nil {
				dec.Release()
			}
			if sample {
				dt := time.Since(start).Nanoseconds()
				seen++
				if len(localSamples) < maxLocal {
					localSamples = append(localSamples, dt)
				} else if slot := rng.Uint64N(seen); slot < maxLocal {
					localSamples[slot] = dt
				}
			}
		}
		if len(localSamples) > 0 {
			sampleMu.Lock()
			samples = append(samples, localSamples...)
			sampleMu.Unlock()
		}
	})
	b.StopTimer()
	if len(samples) > 0 {
		b.ReportMetric(percentileDurationNs(samples, 0.50)/1e3, "p50-us")
		b.ReportMetric(percentileDurationNs(samples, 0.99)/1e3, "p99-us")
	}
	if diag := store.Diagnostics(); diag.ActiveInFlight != 0 {
		b.Fatalf("post-bench ActiveInFlight = %d, want 0", diag.ActiveInFlight)
	}
}

func BenchmarkGovernanceAB_Group2_Admission_HotKey_On(b *testing.B) {
	benchmarkGroup2AdmissionMicro(b, 1)
}

func BenchmarkGovernanceAB_Group2_Admission_MultiKey256_On(b *testing.B) {
	benchmarkGroup2AdmissionMicro(b, 256)
}

func benchmarkGroup2HTTPShortRequests(b *testing.B, governanceOn bool, keyCount int) {
	opts := defaultFullGovernanceOpts(keyCount)
	env := newPerfProxyEnv(b, makeMockJSONUpstream(), governanceOn, opts)

	payload := []byte(`{"model":"gpt-6-astra","stream":false,"messages":[{"role":"user","content":"ping"}]}`)
	var sampleMu sync.Mutex
	samples := make([]int64, 0, 8192)
	var seq atomic.Uint64

	runtime.GC()
	var gcBefore runtime.MemStats
	runtime.ReadMemStats(&gcBefore)
	startWall := time.Now()

	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		const maxLocal = 1024
		localSamples := make([]int64, 0, 512)
		rng := rand.New(rand.NewPCG(0x5b2b22de, seq.Add(1)+1))
		var seen uint64
		for pb.Next() {
			n := seq.Add(1)
			secret := env.secrets[int(n)%len(env.secrets)]
			req, err := http.NewRequest(http.MethodPost, env.ingress.URL+"/v1/chat/completions", bytes.NewReader(payload))
			if err != nil {
				b.Errorf("new request: %v", err)
				return
			}
			req.Header.Set("Authorization", "Bearer "+secret)
			req.Header.Set("Content-Type", "application/json")

			sample := (n & 15) == 0
			var t0 time.Time
			if sample {
				t0 = time.Now()
			}
			resp, err := env.client.Do(req)
			if err != nil {
				b.Errorf("client.Do: %v", err)
				return
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				b.Errorf("unexpected status = %d", resp.StatusCode)
				return
			}
			if sample {
				dt := time.Since(t0).Nanoseconds()
				seen++
				if len(localSamples) < maxLocal {
					localSamples = append(localSamples, dt)
				} else if slot := rng.Uint64N(seen); slot < maxLocal {
					localSamples[slot] = dt
				}
			}
		}
		if len(localSamples) > 0 {
			sampleMu.Lock()
			samples = append(samples, localSamples...)
			sampleMu.Unlock()
		}
	})
	b.StopTimer()
	elapsed := time.Since(startWall).Seconds()
	var gcAfter runtime.MemStats
	runtime.ReadMemStats(&gcAfter)

	if elapsed > 0 {
		b.ReportMetric(float64(b.N)/elapsed, "req/s")
	}
	if len(samples) > 0 {
		b.ReportMetric(percentileDurationNs(samples, 0.50)/1e3, "p50-us")
		b.ReportMetric(percentileDurationNs(samples, 0.99)/1e3, "p99-us")
	}
	b.ReportMetric(float64(gcAfter.NumGC-gcBefore.NumGC), "gc-cycles")
	if env.store != nil && env.store.Diagnostics().ActiveInFlight != 0 {
		b.Fatalf("post-bench ActiveInFlight = %d, want 0", env.store.Diagnostics().ActiveInFlight)
	}
}

func BenchmarkGovernanceAB_Group2_HTTP_HotKey_Off(b *testing.B) {
	benchmarkGroup2HTTPShortRequests(b, false, 1)
}

func BenchmarkGovernanceAB_Group2_HTTP_HotKey_On(b *testing.B) {
	benchmarkGroup2HTTPShortRequests(b, true, 1)
}

func BenchmarkGovernanceAB_Group2_HTTP_MultiKey256_Off(b *testing.B) {
	benchmarkGroup2HTTPShortRequests(b, false, 256)
}

func BenchmarkGovernanceAB_Group2_HTTP_MultiKey256_On(b *testing.B) {
	benchmarkGroup2HTTPShortRequests(b, true, 256)
}

// ---------------------------------------------------------------------------
// Group 3 — High-Frequency Reject & Invalid-Key / Anomaly-Source Flood
// ---------------------------------------------------------------------------

func benchmarkGroup3RejectFlood(b *testing.B, governanceOn bool) {
	opts := defaultFullGovernanceOpts(16)
	opts.trustedProxies = []string{"127.0.0.1/32", "::1/128"}
	// In GovernanceOff, mock upstream rejects invalid keys with 401 so A/B compares
	// real upstream rejection vs Ingress edge rejection + cardinality-bounded IP tracking.
	upstreamReject := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil {
			_, _ = io.Copy(io.Discard, r.Body)
			_ = r.Body.Close()
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":{"code":"invalid_api_key"}}`)
	})
	env := newPerfProxyEnv(b, upstreamReject, governanceOn, opts)

	const uniqueIPs = 8192
	ips := make([]string, uniqueIPs)
	for i := range uniqueIPs {
		ips[i] = fmt.Sprintf("10.%d.%d.%d", 1+(i/62500)%250, (i/250)%250, (i%250)+1)
	}

	var sampleMu sync.Mutex
	samples := make([]int64, 0, 8192)
	var seq atomic.Uint64
	startWall := time.Now()

	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		const maxLocal = 1024
		localSamples := make([]int64, 0, 512)
		rng := rand.New(rand.NewPCG(0x5b2c33ef, seq.Add(1)+1))
		var seen uint64
		for pb.Next() {
			n := seq.Add(1)
			ip := ips[int(n)%uniqueIPs]
			req, err := http.NewRequest(http.MethodPost, env.ingress.URL+"/v1/chat/completions", strings.NewReader(`{"model":"gpt-6-astra"}`))
			if err != nil {
				b.Errorf("new request: %v", err)
				return
			}
			req.Header.Set("Authorization", "Bearer sk-invalid-flood-"+strconv.FormatUint(n&1023, 10))
			req.Header.Set("X-Forwarded-For", ip)
			req.Header.Set("Content-Type", "application/json")

			sample := (n & 15) == 0
			var t0 time.Time
			if sample {
				t0 = time.Now()
			}
			resp, err := env.client.Do(req)
			if err != nil {
				b.Errorf("client.Do: %v", err)
				return
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusUnauthorized && resp.StatusCode != http.StatusTooManyRequests && resp.StatusCode != http.StatusForbidden {
				b.Errorf("unexpected flood status = %d", resp.StatusCode)
				return
			}
			if sample {
				dt := time.Since(t0).Nanoseconds()
				seen++
				if len(localSamples) < maxLocal {
					localSamples = append(localSamples, dt)
				} else if slot := rng.Uint64N(seen); slot < maxLocal {
					localSamples[slot] = dt
				}
			}
		}
		if len(localSamples) > 0 {
			sampleMu.Lock()
			samples = append(samples, localSamples...)
			sampleMu.Unlock()
		}
	})
	b.StopTimer()
	elapsed := time.Since(startWall).Seconds()
	if elapsed > 0 {
		b.ReportMetric(float64(b.N)/elapsed, "reject/s")
	}
	if len(samples) > 0 {
		b.ReportMetric(percentileDurationNs(samples, 0.50)/1e3, "p50-us")
		b.ReportMetric(percentileDurationNs(samples, 0.99)/1e3, "p99-us")
	}
	if env.store != nil {
		diag := env.store.Diagnostics()
		b.ReportMetric(float64(diag.TrackedInvalidIPs), "tracked-invalid-ips")
		b.ReportMetric(float64(diag.TrackedBannedIPs), "tracked-banned-ips")
		b.ReportMetric(float64(diag.TrackedClientIPs), "tracked-client-ips")
		if diag.TrackedInvalidIPs > maxInvalidKeyIPBuckets || diag.TrackedBannedIPs > MaxAnomalyIPBanTrackedIPs || diag.TrackedClientIPs > maxGlobalIPLimiterBuckets {
			b.Fatalf("cardinality cap exceeded: invalid=%d banned=%d client=%d",
				diag.TrackedInvalidIPs, diag.TrackedBannedIPs, diag.TrackedClientIPs)
		}
	}
}

func BenchmarkGovernanceAB_Group3_RejectFlood_Off(b *testing.B) {
	benchmarkGroup3RejectFlood(b, false)
}

func BenchmarkGovernanceAB_Group3_RejectFlood_On(b *testing.B) {
	benchmarkGroup3RejectFlood(b, true)
}

func TestGovernancePerfInvariants_Group3_RejectFloodCardinalityBounded(t *testing.T) {
	opts := defaultFullGovernanceOpts(8)
	opts.trustedProxies = []string{"127.0.0.1/32", "::1/128"}
	store, _ := newFullGovernanceStore(t, opts)

	// Flood 6,000 distinct source IPs (> 4096 cap), each failing 6 times to trigger
	// invalid-key tracking AND anomaly IP bans.
	for i := range 6000 {
		ip := fmt.Sprintf("10.%d.%d.%d", 1+(i/62500)%250, (i/250)%250, (i%250)+1)
		for attempt := range 6 {
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			req.RemoteAddr = "127.0.0.1:40000"
			req.Header.Set("X-Forwarded-For", ip)
			req.Header.Set("Authorization", fmt.Sprintf("Bearer sk-bad-%d-%d", i, attempt))
			dec := store.EvaluateRequest(req)
			if dec.Allowed {
				t.Fatalf("invalid key flood unexpectedly allowed at ip=%s", ip)
			}
		}
	}
	diag := store.Diagnostics()
	if diag.TrackedInvalidIPs > maxInvalidKeyIPBuckets {
		t.Fatalf("TrackedInvalidIPs=%d exceeds cap %d", diag.TrackedInvalidIPs, maxInvalidKeyIPBuckets)
	}
	if diag.TrackedBannedIPs > MaxAnomalyIPBanTrackedIPs {
		t.Fatalf("TrackedBannedIPs=%d exceeds cap %d", diag.TrackedBannedIPs, MaxAnomalyIPBanTrackedIPs)
	}
	if diag.TrackedClientIPs > maxGlobalIPLimiterBuckets {
		t.Fatalf("TrackedClientIPs=%d exceeds cap %d", diag.TrackedClientIPs, maxGlobalIPLimiterBuckets)
	}
	if diag.ActiveInFlight != 0 {
		t.Fatalf("ActiveInFlight=%d after reject flood, want 0", diag.ActiveInFlight)
	}
}

// ---------------------------------------------------------------------------
// Group 4 — Large Context Body Parsing Amplification (1 MiB / 4 MiB / 16 MiB)
// ---------------------------------------------------------------------------

type chunkedBodyReader struct {
	r *bytes.Reader
}

func (c *chunkedBodyReader) Read(p []byte) (int, error) {
	return c.r.Read(p)
}

func benchmarkGroup4LargeBody(b *testing.B, governanceOn bool, enableModelACL bool, sizeBytes int, chunked bool) {
	opts := defaultFullGovernanceOpts(4)
	opts.enableModelACL = enableModelACL
	opts.maxRequestBody = 16 << 20
	env := newPerfProxyEnv(b, makeMockJSONUpstream(), governanceOn, opts)

	payload := buildLargeChatPayload(sizeBytes, "gpt-6-astra")
	secret := env.secrets[0]

	runtime.GC()
	var memBefore runtime.MemStats
	runtime.ReadMemStats(&memBefore)

	b.SetBytes(int64(len(payload)))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		var body io.Reader
		if chunked {
			body = &chunkedBodyReader{r: bytes.NewReader(payload)}
		} else {
			body = bytes.NewReader(payload)
		}
		req, err := http.NewRequest(http.MethodPost, env.ingress.URL+"/v1/chat/completions", body)
		if err != nil {
			b.Fatalf("new request: %v", err)
		}
		if chunked {
			req.ContentLength = -1
		}
		req.Header.Set("Authorization", "Bearer "+secret)
		req.Header.Set("Content-Type", "application/json")

		resp, err := env.client.Do(req)
		if err != nil {
			b.Fatalf("client.Do: %v", err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			b.Fatalf("status = %d, want 200", resp.StatusCode)
		}
	}
	b.StopTimer()
	var memAfter runtime.MemStats
	runtime.ReadMemStats(&memAfter)
	totalAllocDelta := float64(memAfter.TotalAlloc - memBefore.TotalAlloc)
	if b.N > 0 && len(payload) > 0 {
		amp := (totalAllocDelta / float64(b.N)) / float64(len(payload))
		b.ReportMetric(amp, "alloc-amp-x")
	}
	b.ReportMetric(float64(memAfter.NumGC-memBefore.NumGC), "gc-cycles")
}

func BenchmarkGovernanceAB_Group4_LargeBody1MiB_Off(b *testing.B) {
	benchmarkGroup4LargeBody(b, false, false, 1<<20, false)
}

func BenchmarkGovernanceAB_Group4_LargeBody1MiB_On_NoModelACL(b *testing.B) {
	benchmarkGroup4LargeBody(b, true, false, 1<<20, false)
}

func BenchmarkGovernanceAB_Group4_LargeBody1MiB_On_ModelACL(b *testing.B) {
	benchmarkGroup4LargeBody(b, true, true, 1<<20, false)
}

func BenchmarkGovernanceAB_Group4_LargeBody4MiB_Off(b *testing.B) {
	benchmarkGroup4LargeBody(b, false, false, 4<<20, false)
}

func BenchmarkGovernanceAB_Group4_LargeBody4MiB_On_NoModelACL(b *testing.B) {
	benchmarkGroup4LargeBody(b, true, false, 4<<20, false)
}

func BenchmarkGovernanceAB_Group4_LargeBody4MiB_On_ModelACL(b *testing.B) {
	benchmarkGroup4LargeBody(b, true, true, 4<<20, false)
}

func BenchmarkGovernanceAB_Group4_LargeBody4MiB_Chunked_On_ModelACL(b *testing.B) {
	benchmarkGroup4LargeBody(b, true, true, 4<<20, true)
}

func BenchmarkGovernanceAB_Group4_LargeBody16MiB_Off(b *testing.B) {
	benchmarkGroup4LargeBody(b, false, false, 16<<20, false)
}

func BenchmarkGovernanceAB_Group4_LargeBody16MiB_On_ModelACL(b *testing.B) {
	benchmarkGroup4LargeBody(b, true, true, 16<<20, false)
}

func TestGovernancePerfInvariants_Group4_LargeBodyOversizeBounded(t *testing.T) {
	opts := defaultFullGovernanceOpts(2)
	opts.maxRequestBody = 1 << 20 // 1 MiB limit
	opts.enableModelACL = true
	env := newPerfProxyEnv(t, makeMockJSONUpstream(), true, opts)
	secret := env.secrets[0]

	// 1) Content-Length oversize rejected at admission before buffering body.
	overPayload := buildLargeChatPayload(2<<20, "gpt-6-astra")
	req, err := http.NewRequest(http.MethodPost, env.ingress.URL+"/v1/chat/completions", bytes.NewReader(overPayload))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+secret)
	req.Header.Set("Content-Type", "application/json")
	resp, err := env.client.Do(req)
	if err != nil {
		t.Fatalf("client.Do Content-Length oversize: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("Content-Length oversize status = %d, want 413", resp.StatusCode)
	}

	// 2) Chunked oversize rejected boundedly without reading entire 8 MiB stream.
	chunkedPayload := buildLargeChatPayload(8<<20, "gpt-6-astra")
	req2, err := http.NewRequest(http.MethodPost, env.ingress.URL+"/v1/chat/completions", &chunkedBodyReader{r: bytes.NewReader(chunkedPayload)})
	if err != nil {
		t.Fatalf("new chunked request: %v", err)
	}
	req2.ContentLength = -1
	req2.Header.Set("Authorization", "Bearer "+secret)
	req2.Header.Set("Content-Type", "application/json")
	resp2, err := env.client.Do(req2)
	if err != nil {
		t.Fatalf("client.Do chunked oversize: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp2.Body)
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("chunked oversize status = %d, want 413", resp2.StatusCode)
	}

	diag := env.store.Diagnostics()
	if diag.RejectedBodyTooLarge < 2 {
		t.Fatalf("RejectedBodyTooLarge = %d, want >= 2", diag.RejectedBodyTooLarge)
	}
	if diag.ActiveInFlight != 0 {
		t.Fatalf("ActiveInFlight = %d after oversize rejections, want 0", diag.ActiveInFlight)
	}
}

func TestGovernancePerfInvariants_ZeroCopyJSONModelScannerEdgeCases(t *testing.T) {
	validCases := []struct {
		name string
		body []byte
		want string
	}{
		{
			name: "model before large messages",
			body: buildLargeChatPayload(256<<10, "gpt-6-astra"),
			want: "gpt-6-astra",
		},
		{
			name: "model after sibling numbers booleans null nested",
			body: []byte(`{"n":-0.5e+2,"z":0,"ok":true,"no":false,"nil":null,"arr":[1,"hi\u0020\n\t",{"x":[]}],"model":"claude-4.6-sonnet"}`),
			want: "claude-4.6-sonnet",
		},
		{
			name: "unicode escaped model key and value",
			body: []byte(`{"\u006dodel":"gpt-6\u002dastra"}`),
			want: "gpt-6-astra",
		},
		{
			name: "max depth containers with scalar allowed",
			body: []byte(`{"deep":` + strings.Repeat(`[`, maxJSONSkipDepth-1) + `1` + strings.Repeat(`]`, maxJSONSkipDepth-1) + `,"model":"gpt-6-astra"}`),
			want: "gpt-6-astra",
		},
	}
	for _, tc := range validCases {
		t.Run("valid/"+tc.name, func(t *testing.T) {
			got, err := extractTopLevelModelFromJSON(tc.body)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}

	invalidCases := []struct {
		name string
		body []byte
	}{
		{name: "duplicate exact model", body: []byte(`{"model":"a","model":"b"}`)},
		{name: "duplicate escaped model", body: []byte(`{"model":"a","\u006dodel":"b"}`)},
		{name: "case folded key", body: []byte(`{"Model":"a"}`)},
		{name: "escaped case folded key", body: []byte(`{"\u004dodel":"a"}`)},
		{name: "non string model", body: []byte(`{"model":123}`)},
		{name: "trailing comma", body: []byte(`{"model":"a",}`)},
		{name: "trailing garbage", body: []byte(`{"model":"a"} 123`)},
		{name: "invalid escape", body: []byte(`{"x":"\x20","model":"a"}`)},
		{name: "invalid unicode hex", body: []byte(`{"x":"\u123g","model":"a"}`)},
		{name: "raw control char", body: []byte("{\"x\":\"a\nb\",\"model\":\"a\"}")},
		{name: "invalid utf8 byte", body: []byte{'{', '"', 'x', '"', ':', '"', 0xff, '"', ',', '"', 'm', 'o', 'd', 'e', 'l', '"', ':', '"', 'a', '"', '}'}},
		{name: "leading zero number", body: []byte(`{"n":01,"model":"a"}`)},
		{name: "dangling decimal", body: []byte(`{"n":1.,"model":"a"}`)},
		{name: "dangling exponent", body: []byte(`{"n":1e+,"model":"a"}`)},
		{name: "depth exceeded", body: []byte(`{"deep":` + strings.Repeat(`[`, maxJSONSkipDepth) + `1` + strings.Repeat(`]`, maxJSONSkipDepth) + `,"model":"a"}`)},
		{name: "non object root", body: []byte(`["model"]`)},
	}
	for _, tc := range invalidCases {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			if got, err := extractTopLevelModelFromJSON(tc.body); err == nil {
				t.Fatalf("expected error, got model=%q", got)
			}
		})
	}
}

func TestGovernancePerfInvariants_ReadBoundedBodyWithHintAntiSpoof(t *testing.T) {
	// Spoofed Content-Length: 16 MiB with only 64 bytes sent must NOT allocate 16 MiB.
	small := bytes.Repeat([]byte("x"), 64)
	got, err := readBoundedBodyWithHint(bytes.NewReader(small), 16<<20, 16<<20)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(got, small) {
		t.Fatalf("payload mismatch")
	}
	if cap(got) > 64<<10 {
		t.Fatalf("spoofed sizeHint over-allocated cap=%d, want <= %d", cap(got), 64<<10)
	}

	// Oversize payload returns *http.MaxBytesError.
	over := bytes.Repeat([]byte("y"), 1025)
	if _, err := readBoundedBodyWithHint(bytes.NewReader(over), 1024, 1024); err == nil {
		t.Fatalf("expected MaxBytesError for oversize payload")
	}
}

func TestGovernancePerfInvariants_ReverseProxyTransportIdlePool(t *testing.T) {
	target, err := url.Parse("http://127.0.0.1:8317")
	if err != nil {
		t.Fatalf("parse url: %v", err)
	}
	rp := newReverseProxy(target, log.New(io.Discard, "", 0), false)
	tr, ok := rp.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("expected *http.Transport, got %T", rp.Transport)
	}
	if tr.MaxIdleConnsPerHost != 100 || tr.MaxIdleConns != 100 {
		t.Fatalf("MaxIdleConns=%d MaxIdleConnsPerHost=%d, want 100/100", tr.MaxIdleConns, tr.MaxIdleConnsPerHost)
	}
}

type oneShotEOFReader struct {
	data []byte
	done bool
}

func (r *oneShotEOFReader) Read(p []byte) (int, error) {
	if r.done {
		return 0, io.EOF
	}
	r.done = true
	n := copy(p, r.data)
	return n, io.EOF
}

func TestGovernancePerfInvariants_ReadBoundedBodyWithHintBoundaries(t *testing.T) {
	// Negative limit fails cleanly with MaxBytesError.
	if _, err := readBoundedBodyWithHint(bytes.NewReader(nil), -1, -1); err == nil {
		t.Fatalf("expected error for negative limit")
	}
	// Zero limit allows empty body and rejects 1 byte.
	got, err := readBoundedBodyWithHint(bytes.NewReader(nil), 0, 0)
	if err != nil || len(got) != 0 {
		t.Fatalf("limit=0 empty body got=%d err=%v, want 0/nil", len(got), err)
	}
	if _, err := readBoundedBodyWithHint(bytes.NewReader([]byte("a")), 0, 1); err == nil {
		t.Fatalf("expected error for 1 byte with limit=0")
	}
	// MaxInt64 limit and MaxInt64 sizeHint must not overflow or panic.
	payload := bytes.Repeat([]byte("z"), 4096)
	got, err = readBoundedBodyWithHint(bytes.NewReader(payload), math.MaxInt64, math.MaxInt64)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("MaxInt64 boundary failed: len=%d err=%v", len(got), err)
	}
	// Reader returning (n > 0, io.EOF) at exact limit succeeds; limit+1 fails.
	exact := []byte("12345")
	got, err = readBoundedBodyWithHint(&oneShotEOFReader{data: exact}, 5, 5)
	if err != nil || !bytes.Equal(got, exact) {
		t.Fatalf("exact (n, io.EOF) failed: got=%q err=%v", string(got), err)
	}
	if _, err := readBoundedBodyWithHint(&oneShotEOFReader{data: []byte("123456")}, 5, 5); err == nil {
		t.Fatalf("expected MaxBytesError for oversize (n, io.EOF)")
	}
}

func TestGovernancePerfInvariants_Unsolicited101RejectedOnNonUpgrade(t *testing.T) {
	unsolicited101 := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusSwitchingProtocols)
	})
	env := newPerfProxyEnv(t, unsolicited101, true, defaultFullGovernanceOpts(2))
	req, err := http.NewRequest(http.MethodPost, env.ingress.URL+"/v1/chat/completions", strings.NewReader(`{"model":"gpt-6-astra"}`))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+env.secrets[0])
	req.Header.Set("Content-Type", "application/json")
	resp, err := env.client.Do(req)
	if err != nil {
		t.Fatalf("client.Do: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("unsolicited 101 status = %d, want 502", resp.StatusCode)
	}
}
