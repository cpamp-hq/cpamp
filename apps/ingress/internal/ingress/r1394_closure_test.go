package ingress

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type syncBodyReader struct {
	data    []byte
	offset  int
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (r *syncBodyReader) Read(p []byte) (int, error) {
	r.once.Do(func() {
		if r.started != nil {
			close(r.started)
		}
		if r.release != nil {
			<-r.release
		}
	})
	if r.offset >= len(r.data) {
		return 0, io.EOF
	}
	n := copy(p, r.data[r.offset:])
	r.offset += n
	return n, nil
}

func (r *syncBodyReader) Close() error {
	return nil
}

func newR1394SyncedJSONRequest(key, xff string, body []byte, contentLength int64, started, release chan struct{}) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", &syncBodyReader{
		data:    body,
		started: started,
		release: release,
	})
	req.ContentLength = contentLength
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("X-Forwarded-For", xff)
	req.RemoteAddr = "127.0.0.1:41000"
	return req
}

func newR1394WSRequest(key, xff string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Sec-WebSocket-Version", "13")
	req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("X-Forwarded-For", xff)
	req.RemoteAddr = "127.0.0.1:41001"
	return req
}

func waitSignalTimeout(t *testing.T, ch <-chan struct{}, label string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", label)
	}
}

func TestR139407PublicationVersionValidationAndRegression(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_600_000_000)
	store := NewPolicyStore(nil, WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
	key := "sk-r139407-pubver"

	makeSnap := func(rev, pubVer int64, schema int) PolicySnapshot {
		return PolicySnapshot{
			SchemaVersion:      schema,
			InstallationID:     "inst-pubver",
			Generation:         "gen-1",
			Revision:           rev,
			PublicationVersion: pubVer,
			GeneratedAtMs:      now.UnixMilli(),
			ExpiresAtMs:        now.Add(5 * time.Minute).UnixMilli(),
			Keys: []PolicyKeyEntry{{
				KeyID:     "key-pubver",
				KeyDigest: HashAPIKey(key),
				Lifecycle: KeyLifecycleActive,
			}},
		}
	}

	// Negative publicationVersion must be rejected.
	if err := store.Apply(makeSnap(1, -1, PolicySnapshotSchemaVersion)); err == nil {
		t.Fatal("expected negative publicationVersion to be rejected")
	}

	// Schema v1/v2/v3 omitting publicationVersion (0) remain backward-compatible.
	for _, schema := range []int{LegacyPolicySnapshotSchemaVersion, PolicySnapshotSchemaVersionV2, PolicySnapshotSchemaVersion} {
		s := NewPolicyStore(nil, WithPolicyClock(func() time.Time { return now }))
		raw := fmt.Sprintf(
			`{"schemaVersion":%d,"installationId":"inst-compat","revision":1,"generatedAtMs":%d,"expiresAtMs":%d,"keys":[{"keyId":"k1","keyDigest":%q,"lifecycle":"active","expiresAtMs":0}]}`,
			schema, now.UnixMilli(), now.Add(5*time.Minute).UnixMilli(), HashAPIKey(key),
		)
		decoded, err := DecodePolicySnapshot(strings.NewReader(raw))
		if err != nil {
			t.Fatalf("schema %d decode failed: %v", schema, err)
		}
		if decoded.PublicationVersion != 0 {
			t.Fatalf("schema %d decoded PublicationVersion = %d, want 0", schema, decoded.PublicationVersion)
		}
		if err := s.Apply(decoded); err != nil {
			t.Fatalf("schema %d Apply failed: %v", schema, err)
		}
	}

	// Apply rev=1 pubVer=3, then reject regression to pubVer=2 without latching rollback.
	if err := store.Apply(makeSnap(1, 3, PolicySnapshotSchemaVersion)); err != nil {
		t.Fatalf("Apply rev=1 pubVer=3 failed: %v", err)
	}
	if err := store.Apply(makeSnap(1, 2, PolicySnapshotSchemaVersion)); err == nil {
		t.Fatal("expected publicationVersion regression (3 -> 2) at same revision to fail")
	}
	if store.Diagnostics().DurableRollbackLatched {
		t.Fatal("same-revision publicationVersion regression must not latch FC-02 rollback fault")
	}

	// Same revision pubVer=4 succeeds, and higher revision rev=2 can reset pubVer=1.
	if err := store.Apply(makeSnap(1, 4, PolicySnapshotSchemaVersion)); err != nil {
		t.Fatalf("Apply rev=1 pubVer=4 failed: %v", err)
	}
	if err := store.Apply(makeSnap(2, 1, PolicySnapshotSchemaVersion)); err != nil {
		t.Fatalf("Apply rev=2 pubVer=1 failed: %v", err)
	}
}

func TestR139407SameRevisionSoftHoldBarrierDuringBodyReadAndLockWait(t *testing.T) {
	t.Parallel()

	type barrierScenario struct {
		name           string
		withPubVer     bool
		withHardQuota  bool
		durability     string
		usePoolHold    bool
		holdState      string
		wantStatus     int
		wantErrCode    string
		crossBodyRead  bool
		chunkedPreRead bool
	}

	scenarios := []barrierScenario{
		{
			name:          "soft_hold_only_key_lock_wait_blocked_with_pubver",
			withPubVer:    true,
			holdState:     SoftQuotaStateBlocked,
			wantStatus:    http.StatusTooManyRequests,
			wantErrCode:   "soft_quota_exceeded",
			crossBodyRead: false,
		},
		{
			name:          "soft_hold_only_key_lock_wait_coverage_blocked_without_pubver",
			withPubVer:    false,
			holdState:     SoftQuotaStateCoverageBlocked,
			wantStatus:    http.StatusServiceUnavailable,
			wantErrCode:   "quota_coverage_unavailable",
			crossBodyRead: false,
		},
		{
			name:          "soft_hold_only_key_body_read_blocked_without_pubver",
			withPubVer:    false,
			holdState:     SoftQuotaStateBlocked,
			wantStatus:    http.StatusTooManyRequests,
			wantErrCode:   "soft_quota_exceeded",
			crossBodyRead: true,
		},
		{
			name:          "soft_hold_only_key_body_read_coverage_blocked_with_pubver",
			withPubVer:    true,
			holdState:     SoftQuotaStateCoverageBlocked,
			wantStatus:    http.StatusServiceUnavailable,
			wantErrCode:   "quota_coverage_unavailable",
			crossBodyRead: true,
		},
		{
			name:           "hard_quota_runtime_local_chunked_body_read_blocked",
			withPubVer:     true,
			withHardQuota:  true,
			durability:     QuotaDurabilityRuntimeLocal,
			holdState:      SoftQuotaStateBlocked,
			wantStatus:     http.StatusTooManyRequests,
			wantErrCode:    "soft_quota_exceeded",
			crossBodyRead:  true,
			chunkedPreRead: true,
		},
		{
			name:          "hard_quota_crash_durable_lock_wait_coverage_blocked",
			withPubVer:    false,
			withHardQuota: true,
			durability:    QuotaDurabilityCrashDurable,
			holdState:     SoftQuotaStateCoverageBlocked,
			wantStatus:    http.StatusServiceUnavailable,
			wantErrCode:   "quota_coverage_unavailable",
			crossBodyRead: false,
		},
		{
			name:          "shared_pool_soft_hold_body_read_blocked_without_pubver",
			withPubVer:    false,
			usePoolHold:   true,
			holdState:     SoftQuotaStateBlocked,
			wantStatus:    http.StatusTooManyRequests,
			wantErrCode:   "shared_pool_quota_exceeded",
			crossBodyRead: true,
		},
		{
			name:          "shared_pool_soft_hold_lock_wait_coverage_blocked_with_pubver",
			withPubVer:    true,
			usePoolHold:   true,
			holdState:     SoftQuotaStateCoverageBlocked,
			wantStatus:    http.StatusServiceUnavailable,
			wantErrCode:   "quota_coverage_unavailable",
			crossBodyRead: false,
		},
	}

	for _, sc := range scenarios {
		sc := sc
		t.Run(sc.name, func(t *testing.T) {
			t.Parallel()

			now := time.UnixMilli(1_700_610_000_000)
			key := "sk-r139407-" + sc.name
			keyID := "key-" + sc.name
			xff := "203.0.113.42"
			opts := []PolicyStoreOption{
				WithPolicyClock(func() time.Time { return now }),
				WithPolicyFailClosedOnUnknown(true),
				WithTrustedProxies([]string{"127.0.0.1"}),
			}
			if sc.durability == QuotaDurabilityCrashDurable {
				opts = append(opts, WithDurableStateDir(filepath.Join(t.TempDir(), "durable-state")))
			}
			store := NewPolicyStore(nil, opts...)
			defer func() { _ = store.Close() }()

			buildSnap := func(pubVer int64, activateHold bool) PolicySnapshot {
				var softKey *KeySoftQuotaSpec
				var pools []PolicySnapshotSharedPool
				var poolIDs []string

				makeHold := func() []SoftQuotaHoldSpec {
					if !activateHold {
						return nil
					}
					h := SoftQuotaHoldSpec{
						RuleID: testRuleID2,
						Metric: QuotaMetricToken,
						State:  sc.holdState,
						Reason: "dynamic hold activated",
					}
					if sc.holdState == SoftQuotaStateBlocked {
						h.CoverageStatus = CoverageStatusComplete
						h.Limit = 100
						h.Used = 100
						h.WindowStartMs = now.Add(-time.Minute).UnixMilli()
						h.WindowEndMs = now.Add(time.Minute).UnixMilli()
						h.ResumesAtMs = now.Add(time.Minute).UnixMilli()
					} else {
						h.CoverageStatus = CoverageStatusIncomplete
					}
					return []SoftQuotaHoldSpec{h}
				}

				if sc.usePoolHold {
					poolIDs = []string{testPoolID1}
					pools = []PolicySnapshotSharedPool{{
						PoolID:       testPoolID1,
						PoolRevision: 1,
						SoftQuota:    makeHold(),
					}}
				} else if holds := makeHold(); len(holds) > 0 {
					softKey = &KeySoftQuotaSpec{
						PolicyID:       testPolicyID1,
						PolicyRevision: 1,
						Holds:          holds,
					}
				}

				var rq *KeyRequestQuotaSpec
				if sc.withHardQuota {
					rq = &KeyRequestQuotaSpec{
						PolicyID:       testPolicyID1,
						PolicyRevision: 1,
						Rules: []KeyRequestQuotaRule{{
							RuleID:      testRuleID1,
							Enforcement: QuotaEnforcementHard,
							Durability:  sc.durability,
							Limit:       1,
							Window:      QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: int64(time.Hour / time.Millisecond), AnchorMs: now.UnixMilli()},
						}},
					}
				}

				// Set tight RPM/RPS=1 across Global, IP, Key, and Model layers so ANY leak/double charge
				// would immediately exhaust the bucket and reject the subsequent clean request.
				return PolicySnapshot{
					SchemaVersion:      PolicySnapshotSchemaVersion,
					InstallationID:     "inst-r139407",
					Generation:         "gen-1",
					Revision:           5,
					PublicationVersion: pubVer,
					GeneratedAtMs:      now.UnixMilli(),
					ExpiresAtMs:        now.Add(5 * time.Minute).UnixMilli(),
					GlobalTraffic: &GlobalTrafficLimits{
						GlobalRPM:       1,
						GlobalBurst:     1,
						GlobalRPS:       1,
						GlobalRPSBurst:  1,
						IPRPM:           1,
						IPBurst:         1,
						IPRPS:           1,
						IPRPSBurst:      1,
						IPMaxConcurrent: 1,
					},
					Pools: pools,
					Keys: []PolicyKeyEntry{{
						KeyID:     keyID,
						KeyDigest: HashAPIKey(key),
						Lifecycle: KeyLifecycleActive,
						PoolIDs:   poolIDs,
						Traffic: &KeyTrafficLimits{
							PolicyID:            testPolicyID1,
							PolicyRevision:      1,
							RPM:                 1,
							Burst:               1,
							RPS:                 1,
							RPSBurst:            1,
							MaxConcurrent:       1,
							MaxRequestBodyBytes: 4096,
							ModelLimits: []ModelTrafficSpec{{
								RuleID:        testRuleID3,
								Model:         "gpt-4o",
								RPM:           1,
								Burst:         1,
								RPS:           1,
								RPSBurst:      1,
								MaxConcurrent: 1,
							}},
						},
						RequestQuota: rq,
						SoftQuota:    softKey,
					}},
				}
			}

			initPubVer := int64(0)
			nextPubVer := int64(0)
			if sc.withPubVer {
				initPubVer = 1
				nextPubVer = 2
			}
			if err := store.Apply(buildSnap(initPubVer, false)); err != nil {
				t.Fatalf("initial Apply failed: %v", err)
			}

			bodyBytes := []byte(`{"model":"gpt-4o","input":"hello"}`)
			hookReached := make(chan struct{})
			allowResume := make(chan struct{})
			var hookOnce sync.Once

			var req *http.Request
			if sc.crossBodyRead {
				cl := int64(len(bodyBytes))
				if sc.chunkedPreRead {
					cl = -1
				}
				req = newR1394SyncedJSONRequest(key, xff, bodyBytes, cl, hookReached, allowResume)
			} else {
				store.testBeforeQuotaLock = func() {
					hookOnce.Do(func() {
						close(hookReached)
						<-allowResume
					})
				}
				req = newR1394SyncedJSONRequest(key, xff, bodyBytes, int64(len(bodyBytes)), nil, nil)
			}

			type evalOut struct {
				dec PolicyDecision
			}
			done := make(chan evalOut, 1)
			go func() {
				done <- evalOut{dec: store.EvaluateRequest(req)}
			}()

			waitSignalTimeout(t, hookReached, "request hook")
			if err := store.Apply(buildSnap(nextPubVer, true)); err != nil {
				close(allowResume)
				t.Fatalf("concurrent same-revision Apply failed: %v", err)
			}
			close(allowResume)

			res := <-done
			store.testBeforeQuotaLock = nil
			if res.dec.Allowed {
				if res.dec.Release != nil {
					res.dec.Release()
				}
				t.Fatalf("expected concurrent same-revision soft hold to reject, got Allowed=true")
			}
			if res.dec.StatusCode != sc.wantStatus || res.dec.ErrorCode != sc.wantErrCode {
				t.Fatalf("got (%d, %q), want (%d, %q)", res.dec.StatusCode, res.dec.ErrorCode, sc.wantStatus, sc.wantErrCode)
			}

			diag := store.Diagnostics()
			if diag.ActiveInFlight != 0 {
				t.Fatalf("ActiveInFlight = %d, want 0 (concurrency leak)", diag.ActiveInFlight)
			}

			// Verify 0 rate tokens (Global/IP/Key/Model RPM/RPS) and 0 hard quota were charged:
			// lifting the hold at next pubVer must allow a clean follow-up request with all 1-token caps!
			liftPubVer := int64(0)
			if sc.withPubVer {
				liftPubVer = 3
			}
			if err := store.Apply(buildSnap(liftPubVer, false)); err != nil {
				t.Fatalf("lift Apply failed: %v", err)
			}
			followReq := newR1394SyncedJSONRequest(key, xff, bodyBytes, int64(len(bodyBytes)), nil, nil)
			followDec := store.EvaluateRequest(followReq)
			if !followDec.Allowed {
				t.Fatalf("expected follow-up request to succeed with zero prior token/quota consumption, got (%d, %q, %q)",
					followDec.StatusCode, followDec.ErrorCode, followDec.Message)
			}
			if followDec.Release != nil {
				followDec.Release()
			}
			if diag := store.Diagnostics(); diag.ActiveInFlight != 0 {
				t.Fatalf("ActiveInFlight after release = %d, want 0", diag.ActiveInFlight)
			}
		})
	}
}

func TestR139407WebSocketAdmissionAndHijackBarrier(t *testing.T) {
	t.Parallel()

	for _, withPubVer := range []bool{false, true} {
		for _, usePool := range []bool{false, true} {
			for _, holdState := range []string{SoftQuotaStateBlocked, SoftQuotaStateCoverageBlocked} {
				withPubVer := withPubVer
				usePool := usePool
				holdState := holdState
				name := fmt.Sprintf("pubVer=%v_pool=%v_%s", withPubVer, usePool, holdState)
				t.Run("EvaluateRequest_"+name, func(t *testing.T) {
					t.Parallel()

					now := time.UnixMilli(1_700_620_000_000)
					key := "sk-r139407-ws-" + name
					xff := "198.51.100.10"
					store := NewPolicyStore(
						nil,
						WithPolicyClock(func() time.Time { return now }),
						WithPolicyFailClosedOnUnknown(true),
						WithTrustedProxies([]string{"127.0.0.1"}),
					)

					makeSnap := func(pubVer int64, activateHold bool) PolicySnapshot {
						var holds []SoftQuotaHoldSpec
						if activateHold {
							h := SoftQuotaHoldSpec{
								RuleID: testRuleID2,
								Metric: QuotaMetricToken,
								State:  holdState,
							}
							if holdState == SoftQuotaStateBlocked {
								h.CoverageStatus = CoverageStatusComplete
								h.Limit = 10
								h.Used = 10
								h.WindowStartMs = now.Add(-time.Minute).UnixMilli()
								h.WindowEndMs = now.Add(time.Minute).UnixMilli()
								h.ResumesAtMs = now.Add(time.Minute).UnixMilli()
							} else {
								h.CoverageStatus = CoverageStatusIncomplete
							}
							holds = []SoftQuotaHoldSpec{h}
						}
						var pools []PolicySnapshotSharedPool
						var poolIDs []string
						var softKey *KeySoftQuotaSpec
						if usePool {
							poolIDs = []string{testPoolID1}
							pools = []PolicySnapshotSharedPool{{
								PoolID:       testPoolID1,
								PoolRevision: 1,
								SoftQuota:    holds,
							}}
						} else if len(holds) > 0 {
							softKey = &KeySoftQuotaSpec{
								PolicyID:       testPolicyID1,
								PolicyRevision: 1,
								Holds:          holds,
							}
						}
						return PolicySnapshot{
							SchemaVersion:      PolicySnapshotSchemaVersion,
							InstallationID:     "inst-ws-r139407",
							Revision:           7,
							PublicationVersion: pubVer,
							GeneratedAtMs:      now.UnixMilli(),
							ExpiresAtMs:        now.Add(5 * time.Minute).UnixMilli(),
							GlobalTraffic: &GlobalTrafficLimits{
								GlobalRPM:        1,
								GlobalBurst:      1,
								IPRPM:            1,
								IPBurst:          1,
								IPMaxConcurrent:  1,
								MaxWSConnections: 1,
							},
							Pools: pools,
							Keys: []PolicyKeyEntry{{
								KeyID:     "key-ws-" + name,
								KeyDigest: HashAPIKey(key),
								Lifecycle: KeyLifecycleActive,
								PoolIDs:   poolIDs,
								Traffic: &KeyTrafficLimits{
									PolicyID:         testPolicyID1,
									PolicyRevision:   1,
									RPM:              1,
									Burst:            1,
									MaxConcurrent:    1,
									MaxWSConnections: 1,
								},
								SoftQuota: softKey,
							}},
						}
					}

					pub1, pub2, pub3 := int64(0), int64(0), int64(0)
					if withPubVer {
						pub1, pub2, pub3 = 1, 2, 3
					}
					if err := store.Apply(makeSnap(pub1, false)); err != nil {
						t.Fatalf("Apply failed: %v", err)
					}

					hookReached := make(chan struct{})
					allowResume := make(chan struct{})
					var once sync.Once
					store.testBeforeQuotaLock = func() {
						once.Do(func() {
							close(hookReached)
							<-allowResume
						})
					}

					done := make(chan PolicyDecision, 1)
					go func() {
						done <- store.EvaluateRequest(newR1394WSRequest(key, xff))
					}()

					waitSignalTimeout(t, hookReached, "WS testBeforeQuotaLock")
					if err := store.Apply(makeSnap(pub2, true)); err != nil {
						close(allowResume)
						t.Fatalf("concurrent Apply failed: %v", err)
					}
					close(allowResume)

					dec := <-done
					store.testBeforeQuotaLock = nil
					if dec.Allowed {
						if dec.Release != nil {
							dec.Release()
						}
						t.Fatal("expected WS upgrade to be rejected under concurrent same-revision soft hold")
					}
					wantStatus := http.StatusTooManyRequests
					if holdState == SoftQuotaStateCoverageBlocked {
						wantStatus = http.StatusServiceUnavailable
					}
					if dec.StatusCode != wantStatus {
						t.Fatalf("WS status = %d, want %d (%q)", dec.StatusCode, wantStatus, dec.ErrorCode)
					}
					diag := store.Diagnostics()
					if diag.ActiveWSConnections != 0 || diag.ActiveInFlight != 0 {
						t.Fatalf("WS/concurrency leak: ws=%d inf=%d", diag.ActiveWSConnections, diag.ActiveInFlight)
					}

					// Lift hold and confirm 1-token rate limits + 1 WS slot were never burned.
					if err := store.Apply(makeSnap(pub3, false)); err != nil {
						t.Fatalf("lift Apply failed: %v", err)
					}
					okDec := store.EvaluateRequest(newR1394WSRequest(key, xff))
					if !okDec.Allowed {
						t.Fatalf("expected clean WS upgrade after hold lifted, got (%d, %q)", okDec.StatusCode, okDec.ErrorCode)
					}
					if okDec.Release != nil {
						okDec.Release()
					}
				})
			}
		}
	}

	// End-to-end Handler + Hijack proxy barrier: concurrent same-revision soft hold
	// either rejects upgrade or synchronously evicts the registered tracked WS connection.
	t.Run("Handler_Hijack_SyncEviction", func(t *testing.T) {
		t.Parallel()

		now := time.UnixMilli(1_700_621_000_000)
		key := "sk-r139407-ws-proxy"
		store := NewPolicyStore(
			nil,
			WithPolicyClock(func() time.Time { return now }),
			WithPolicyFailClosedOnUnknown(true),
			WithTrustedProxies([]string{"127.0.0.1"}),
		)
		snapFn := func(pubVer int64, activateHold bool) PolicySnapshot {
			var sq *KeySoftQuotaSpec
			if activateHold {
				sq = &KeySoftQuotaSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					Holds: []SoftQuotaHoldSpec{{
						RuleID:         testRuleID2,
						Metric:         QuotaMetricToken,
						State:          SoftQuotaStateBlocked,
						CoverageStatus: CoverageStatusComplete,
						Limit:          10,
						Used:           10,
						WindowStartMs:  now.Add(-time.Minute).UnixMilli(),
						WindowEndMs:    now.Add(time.Minute).UnixMilli(),
						ResumesAtMs:    now.Add(time.Minute).UnixMilli(),
					}},
				}
			}
			return PolicySnapshot{
				SchemaVersion:      PolicySnapshotSchemaVersion,
				InstallationID:     "inst-ws-proxy-r139407",
				Revision:           3,
				PublicationVersion: pubVer,
				GeneratedAtMs:      now.UnixMilli(),
				ExpiresAtMs:        now.Add(5 * time.Minute).UnixMilli(),
				GlobalTraffic:      &GlobalTrafficLimits{MaxWSConnections: 2},
				Keys: []PolicyKeyEntry{{
					KeyID:     "key-ws-proxy",
					KeyDigest: HashAPIKey(key),
					Lifecycle: KeyLifecycleActive,
					SoftQuota: sq,
				}},
			}
		}
		if err := store.Apply(snapFn(1, false)); err != nil {
			t.Fatalf("Apply failed: %v", err)
		}

		upstreamEntered := make(chan struct{})
		releaseUpstream := make(chan struct{})
		upstreamClosed := make(chan struct{})
		var enteredOnce sync.Once
		h, _ := newTestGatewayHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			enteredOnce.Do(func() {
				close(upstreamEntered)
				<-releaseUpstream
			})
			hj, ok := w.(http.Hijacker)
			if !ok {
				http.Error(w, "no hijack", http.StatusInternalServerError)
				return
			}
			conn, rw, err := hj.Hijack()
			if err != nil {
				return
			}
			defer func() {
				_ = conn.Close()
				close(upstreamClosed)
			}()
			_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
			_ = rw.Flush()
			_, _ = io.Copy(io.Discard, rw)
		}), store)
		gwSrv := httptest.NewServer(h)
		defer gwSrv.Close()

		addr := strings.TrimPrefix(gwSrv.URL, "http://")
		c, err := net.DialTimeout("tcp", addr, 2*time.Second)
		if err != nil {
			t.Fatalf("dial failed: %v", err)
		}
		defer c.Close()

		reqStr := fmt.Sprintf(
			"GET /v1/responses HTTP/1.1\r\nHost: %s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nAuthorization: Bearer %s\r\n\r\n",
			addr, key,
		)
		if _, err := io.WriteString(c, reqStr); err != nil {
			t.Fatalf("write ws upgrade: %v", err)
		}

		waitSignalTimeout(t, upstreamEntered, "upstream WS handler")
		// Apply same-revision soft hold while WS request is mid-handshake before 101 Hijack!
		if err := store.Apply(snapFn(2, true)); err != nil {
			close(releaseUpstream)
			t.Fatalf("Apply(pubVer=2, blocked) failed: %v", err)
		}
		close(releaseUpstream)

		// Client must either get non-101 / EOF from rejected hijack OR see connection closed immediately.
		_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
		br := bufio.NewReader(c)
		resp, err := http.ReadResponse(br, nil)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusSwitchingProtocols {
				buf := make([]byte, 16)
				if _, readErr := br.Read(buf); readErr == nil {
					t.Fatal("expected evicted WebSocket connection to be closed")
				}
			}
		}

		select {
		case <-upstreamClosed:
		case <-time.After(2 * time.Second):
		}
		h.wsTracker.mu.Lock()
		gotWS := len(h.wsTracker.conns[HashAPIKey(key)])
		h.wsTracker.mu.Unlock()
		if gotWS != 0 {
			t.Fatalf("tracked WS connections = %d, want 0", gotWS)
		}
		if diag := store.Diagnostics(); diag.ActiveWSConnections != 0 || diag.ActiveInFlight != 0 {
			t.Fatalf("ActiveWSConnections=%d ActiveInFlight=%d, want 0/0", diag.ActiveWSConnections, diag.ActiveInFlight)
		}
	})

	// Retry exhaustion under continuous same-revision soft-hold races returns 503 with 0 leaks.
	t.Run("RetryExhaustion_503_NoLeak", func(t *testing.T) {
		t.Parallel()

		now := time.UnixMilli(1_700_622_000_000)
		key := "sk-r139407-retry-exhaust"
		store := NewPolicyStore(nil, WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		snapFn := func(pubVer int64) PolicySnapshot {
			return PolicySnapshot{
				SchemaVersion:      PolicySnapshotSchemaVersion,
				InstallationID:     "inst-retry",
				Revision:           1,
				PublicationVersion: pubVer,
				GeneratedAtMs:      now.UnixMilli(),
				ExpiresAtMs:        now.Add(5 * time.Minute).UnixMilli(),
				GlobalTraffic:      &GlobalTrafficLimits{GlobalRPM: 1, GlobalBurst: 1, MaxConcurrentRequests: 1},
				Keys: []PolicyKeyEntry{{
					KeyID:     "key-retry",
					KeyDigest: HashAPIKey(key),
					Lifecycle: KeyLifecycleActive,
					Traffic: &KeyTrafficLimits{
						PolicyID:       testPolicyID1,
						PolicyRevision: 1,
						RPM:            1,
						Burst:          1,
						MaxConcurrent:  1,
					},
				}},
			}
		}
		if err := store.Apply(snapFn(1)); err != nil {
			t.Fatalf("Apply failed: %v", err)
		}
		var nextPub atomic.Int64
		nextPub.Store(2)
		store.testBeforeQuotaLock = func() {
			_ = store.Apply(snapFn(nextPub.Add(1)))
		}
		dec := store.EvaluateRequest(newR1394SyncedJSONRequest(key, "127.0.0.1", []byte(`{}`), 2, nil, nil))
		store.testBeforeQuotaLock = nil
		if dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable || dec.ErrorCode != "policy_generation_mismatch" {
			t.Fatalf("got (%v, %d, %q), want (false, 503, policy_generation_mismatch)", dec.Allowed, dec.StatusCode, dec.ErrorCode)
		}
		if diag := store.Diagnostics(); diag.ActiveInFlight != 0 {
			t.Fatalf("ActiveInFlight = %d, want 0", diag.ActiveInFlight)
		}
	})
}

func TestR139407EmptyHardPlansLinearizationBarrier(t *testing.T) {
	t.Parallel()

	type emptyPlanScenario struct {
		name          string
		isCatalogList bool
		holdModel     string
		holdState     string
		wantStatus    int
		wantErrCode   string
	}

	scenarios := []emptyPlanScenario{
		{
			name:        "claude4_sonnet_overall_blocked",
			holdState:   SoftQuotaStateBlocked,
			wantStatus:  http.StatusTooManyRequests,
			wantErrCode: "soft_quota_exceeded",
		},
		{
			name:        "claude4_sonnet_overall_coverage_blocked",
			holdState:   SoftQuotaStateCoverageBlocked,
			wantStatus:  http.StatusServiceUnavailable,
			wantErrCode: "quota_coverage_unavailable",
		},
		{
			name:        "claude4_sonnet_model_scoped_blocked",
			holdModel:   "claude-4-sonnet",
			holdState:   SoftQuotaStateBlocked,
			wantStatus:  http.StatusTooManyRequests,
			wantErrCode: "soft_quota_exceeded",
		},
		{
			name:        "claude4_sonnet_model_scoped_coverage_blocked",
			holdModel:   "claude-4-sonnet",
			holdState:   SoftQuotaStateCoverageBlocked,
			wantStatus:  http.StatusServiceUnavailable,
			wantErrCode: "quota_coverage_unavailable",
		},
		{
			name:          "catalog_models_list_overall_blocked",
			isCatalogList: true,
			holdState:     SoftQuotaStateBlocked,
			wantStatus:    http.StatusTooManyRequests,
			wantErrCode:   "soft_quota_exceeded",
		},
		{
			name:          "catalog_models_list_overall_coverage_blocked",
			isCatalogList: true,
			holdState:     SoftQuotaStateCoverageBlocked,
			wantStatus:    http.StatusServiceUnavailable,
			wantErrCode:   "quota_coverage_unavailable",
		},
	}

	for _, sc := range scenarios {
		sc := sc
		t.Run(sc.name, func(t *testing.T) {
			t.Parallel()

			now := time.UnixMilli(1_700_615_000_000)
			key := "sk-r139407-empty-plans-" + sc.name
			xff := "203.0.113.77"
			store := NewPolicyStore(
				nil,
				WithPolicyClock(func() time.Time { return now }),
				WithPolicyFailClosedOnUnknown(true),
				WithTrustedProxies([]string{"127.0.0.1"}),
			)
			defer func() { _ = store.Close() }()

			buildSnap := func(pubVer int64, activateHold bool) PolicySnapshot {
				var softKey *KeySoftQuotaSpec
				if activateHold {
					h := SoftQuotaHoldSpec{
						RuleID:        testRuleID2,
						ModelSelector: sc.holdModel,
						Metric:        QuotaMetricToken,
						State:         sc.holdState,
						Reason:        "dynamic hold activated",
					}
					if sc.holdState == SoftQuotaStateBlocked {
						h.CoverageStatus = CoverageStatusComplete
						h.Limit = 100
						h.Used = 100
						h.WindowStartMs = now.Add(-time.Minute).UnixMilli()
						h.WindowEndMs = now.Add(time.Minute).UnixMilli()
						h.ResumesAtMs = now.Add(time.Minute).UnixMilli()
					} else {
						h.CoverageStatus = CoverageStatusIncomplete
					}
					softKey = &KeySoftQuotaSpec{
						PolicyID:       testPolicyID1,
						PolicyRevision: 1,
						Holds:          []SoftQuotaHoldSpec{h},
					}
				}

				return PolicySnapshot{
					SchemaVersion:      PolicySnapshotSchemaVersion,
					InstallationID:     "inst-r139407-empty-plans",
					Generation:         "gen-1",
					Revision:           1,
					PublicationVersion: pubVer,
					GeneratedAtMs:      now.UnixMilli(),
					ExpiresAtMs:        now.Add(5 * time.Minute).UnixMilli(),
					GlobalTraffic: &GlobalTrafficLimits{
						GlobalRPM:       1,
						GlobalBurst:     1,
						GlobalRPS:       1,
						GlobalRPSBurst:  1,
						IPRPM:           1,
						IPBurst:         1,
						IPRPS:           1,
						IPRPSBurst:      1,
						IPMaxConcurrent: 1,
					},
					Keys: []PolicyKeyEntry{{
						KeyID:     "key-empty-plans-" + sc.name,
						KeyDigest: HashAPIKey(key),
						Lifecycle: KeyLifecycleActive,
						Traffic: &KeyTrafficLimits{
							PolicyID:            testPolicyID1,
							PolicyRevision:      1,
							RPM:                 1,
							Burst:               1,
							RPS:                 1,
							RPSBurst:            1,
							MaxConcurrent:       1,
							MaxRequestBodyBytes: 4096,
							ModelLimits: []ModelTrafficSpec{{
								RuleID:        testRuleID3,
								Model:         "claude-4-sonnet",
								RPM:           1,
								Burst:         1,
								RPS:           1,
								RPSBurst:      1,
								MaxConcurrent: 1,
							}},
						},
						RequestQuota: &KeyRequestQuotaSpec{
							PolicyID:       testPolicyID1,
							PolicyRevision: 1,
							Rules: []KeyRequestQuotaRule{{
								RuleID:        testRuleID1,
								Enforcement:   QuotaEnforcementHard,
								Durability:    QuotaDurabilityRuntimeLocal,
								ModelSelector: "gpt-4o",
								Limit:         1,
								Window:        QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: int64(time.Hour / time.Millisecond), AnchorMs: now.UnixMilli()},
							}},
						},
						SoftQuota: softKey,
					}},
				}
			}

			if err := store.Apply(buildSnap(1, false)); err != nil {
				t.Fatalf("initial Apply(Rev=1, PubVer=1) failed: %v", err)
			}

			newReq := func() *http.Request {
				if sc.isCatalogList {
					req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
					req.Header.Set("Authorization", "Bearer "+key)
					req.Header.Set("X-Forwarded-For", xff)
					req.RemoteAddr = "127.0.0.1:41000"
					return req
				}
				body := []byte(`{"model":"claude-4-sonnet","input":"hello"}`)
				return newR1394SyncedJSONRequest(key, xff, body, int64(len(body)), nil, nil)
			}

			hookReached := make(chan struct{})
			allowResume := make(chan struct{})
			var hookOnce sync.Once
			store.testBeforeQuotaLock = func() {
				hookOnce.Do(func() {
					close(hookReached)
					<-allowResume
				})
			}

			done := make(chan PolicyDecision, 1)
			go func() {
				done <- store.EvaluateRequest(newReq())
			}()

			waitSignalTimeout(t, hookReached, "len(plans)==0 testBeforeQuotaLock")
			if err := store.Apply(buildSnap(2, true)); err != nil {
				close(allowResume)
				t.Fatalf("concurrent Apply(Rev=1, PubVer=2) failed: %v", err)
			}
			close(allowResume)

			dec := <-done
			store.testBeforeQuotaLock = nil
			if dec.Allowed {
				if dec.Release != nil {
					dec.Release()
				}
				t.Fatal("expected request with len(plans)==0 to re-adjudicate and reject under concurrent same-revision soft hold")
			}
			if dec.StatusCode != sc.wantStatus || dec.ErrorCode != sc.wantErrCode {
				t.Fatalf("got (%d, %q), want (%d, %q)", dec.StatusCode, dec.ErrorCode, sc.wantStatus, sc.wantErrCode)
			}
			if diag := store.Diagnostics(); diag.ActiveInFlight != 0 {
				t.Fatalf("ActiveInFlight = %d, want 0", diag.ActiveInFlight)
			}

			// Lift hold at PubVer=3 and confirm all 1-token rate buckets remain unburned.
			if err := store.Apply(buildSnap(3, false)); err != nil {
				t.Fatalf("lift Apply(Rev=1, PubVer=3) failed: %v", err)
			}
			followDec := store.EvaluateRequest(newReq())
			if !followDec.Allowed {
				t.Fatalf("follow-up request expected Allowed with zero prior rate burn, got (%d, %q, %q)", followDec.StatusCode, followDec.ErrorCode, followDec.Message)
			}
			if followDec.Release != nil {
				followDec.Release()
			}
			if diag := store.Diagnostics(); diag.ActiveInFlight != 0 {
				t.Fatalf("ActiveInFlight after follow-up release = %d, want 0", diag.ActiveInFlight)
			}
		})
	}

	t.Run("LenPlansZero_RetrySuccess_ZeroDoubleCharge", func(t *testing.T) {
		t.Parallel()

		now := time.UnixMilli(1_700_616_000_000)
		key := "sk-r139407-empty-plans-double-charge"
		xff := "203.0.113.78"
		store := NewPolicyStore(
			nil,
			WithPolicyClock(func() time.Time { return now }),
			WithPolicyFailClosedOnUnknown(true),
			WithTrustedProxies([]string{"127.0.0.1"}),
		)
		defer func() { _ = store.Close() }()

		makeSnap := func(pubVer int64, withGPT4oSoftHold bool) PolicySnapshot {
			var softKey *KeySoftQuotaSpec
			if withGPT4oSoftHold {
				softKey = &KeySoftQuotaSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					Holds: []SoftQuotaHoldSpec{{
						RuleID:         testRuleID2,
						ModelSelector:  "gpt-4o",
						Metric:         QuotaMetricToken,
						State:          SoftQuotaStateBlocked,
						CoverageStatus: CoverageStatusComplete,
						Limit:          10,
						Used:           10,
						WindowStartMs:  now.Add(-time.Minute).UnixMilli(),
						WindowEndMs:    now.Add(time.Minute).UnixMilli(),
						ResumesAtMs:    now.Add(time.Minute).UnixMilli(),
					}},
				}
			}
			return PolicySnapshot{
				SchemaVersion:      PolicySnapshotSchemaVersion,
				InstallationID:     "inst-r139407-empty-retry",
				Generation:         "gen-1",
				Revision:           1,
				PublicationVersion: pubVer,
				GeneratedAtMs:      now.UnixMilli(),
				ExpiresAtMs:        now.Add(5 * time.Minute).UnixMilli(),
				GlobalTraffic: &GlobalTrafficLimits{
					GlobalRPM:       60,
					GlobalBurst:     2,
					IPRPM:           60,
					IPBurst:         2,
					IPMaxConcurrent: 2,
				},
				Keys: []PolicyKeyEntry{{
					KeyID:     "key-empty-retry",
					KeyDigest: HashAPIKey(key),
					Lifecycle: KeyLifecycleActive,
					Traffic: &KeyTrafficLimits{
						PolicyID:       testPolicyID1,
						PolicyRevision: 1,
						RPM:            60,
						Burst:          2,
						MaxConcurrent:  2,
						ModelLimits: []ModelTrafficSpec{{
							RuleID:        testRuleID3,
							Model:         "claude-4-sonnet",
							RPM:           60,
							Burst:         2,
							MaxConcurrent: 2,
						}},
					},
					RequestQuota: &KeyRequestQuotaSpec{
						PolicyID:       testPolicyID1,
						PolicyRevision: 1,
						Rules: []KeyRequestQuotaRule{{
							RuleID:        testRuleID1,
							Enforcement:   QuotaEnforcementHard,
							Durability:    QuotaDurabilityRuntimeLocal,
							ModelSelector: "gpt-4o",
							Limit:         1,
							Window:        QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: int64(time.Hour / time.Millisecond), AnchorMs: now.UnixMilli()},
						}},
					},
					SoftQuota: softKey,
				}},
			}
		}

		if err := store.Apply(makeSnap(1, false)); err != nil {
			t.Fatalf("Apply(PubVer=1) failed: %v", err)
		}

		hookReached := make(chan struct{})
		allowResume := make(chan struct{})
		var once sync.Once
		store.testBeforeQuotaLock = func() {
			once.Do(func() {
				close(hookReached)
				<-allowResume
			})
		}

		newReq := func() *http.Request {
			body := []byte(`{"model":"claude-4-sonnet","input":"ok"}`)
			return newR1394SyncedJSONRequest(key, xff, body, int64(len(body)), nil, nil)
		}

		done := make(chan PolicyDecision, 1)
		go func() {
			done <- store.EvaluateRequest(newReq())
		}()

		waitSignalTimeout(t, hookReached, "retry testBeforeQuotaLock")
		if err := store.Apply(makeSnap(2, true)); err != nil {
			close(allowResume)
			t.Fatalf("Apply(PubVer=2) failed: %v", err)
		}
		close(allowResume)

		dec1 := <-done
		store.testBeforeQuotaLock = nil
		if !dec1.Allowed {
			t.Fatalf("req1 retry on PubVer=2 expected Allowed, got %+v", dec1)
		}
		if dec1.Release != nil {
			dec1.Release()
		}

		dec2 := store.EvaluateRequest(newReq())
		if !dec2.Allowed {
			t.Fatalf("req2 expected Allowed (1/2 burst remaining -> single charge by req1), got %+v", dec2)
		}
		if dec2.Release != nil {
			dec2.Release()
		}

		if dec3 := store.EvaluateRequest(newReq()); dec3.Allowed || dec3.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("req3 expected 429 rate limit (2/2 burst consumed), got %+v", dec3)
		}
	})

	t.Run("PendingRevisionBarrier_ZeroHardPlans", func(t *testing.T) {
		t.Parallel()

		for _, tc := range []struct {
			name          string
			hasHardRule   bool
			isCatalogList bool
		}{
			{name: "len_plans_zero_claude4_sonnet", hasHardRule: true, isCatalogList: false},
			{name: "len_plans_zero_catalog_models", hasHardRule: true, isCatalogList: true},
			{name: "no_hard_quota_key", hasHardRule: false, isCatalogList: false},
		} {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				now := time.UnixMilli(1_700_617_000_000)
				dir := filepath.Join(t.TempDir(), "durable-state")
				key := "sk-r139407-barrier-" + tc.name
				xff := "203.0.113.79"
				store := NewPolicyStore(
					nil,
					WithDurableStateDir(dir),
					WithPolicyClock(func() time.Time { return now }),
					WithPolicyFailClosedOnUnknown(true),
					WithTrustedProxies([]string{"127.0.0.1"}),
				)
				defer func() { _ = store.Close() }()

				makeSnap := func(rev int64) PolicySnapshot {
					var rq *KeyRequestQuotaSpec
					if tc.hasHardRule {
						rq = &KeyRequestQuotaSpec{
							PolicyID:       testPolicyID1,
							PolicyRevision: rev,
							Rules: []KeyRequestQuotaRule{{
								RuleID:        testRuleID1,
								Enforcement:   QuotaEnforcementHard,
								Durability:    QuotaDurabilityCrashDurable,
								ModelSelector: "gpt-4o",
								Limit:         5,
								Window:        QuotaWindowSpec{Kind: QuotaWindowKindLifetime},
							}},
						}
					}
					return PolicySnapshot{
						SchemaVersion:  PolicySnapshotSchemaVersion,
						InstallationID: "inst-r139407-barrier-" + tc.name,
						Generation:     "gen-1",
						RestoreEpoch:   1,
						Revision:       rev,
						GeneratedAtMs:  now.UnixMilli(),
						ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
						GlobalTraffic: &GlobalTrafficLimits{
							GlobalRPM:       1,
							GlobalBurst:     1,
							IPRPM:           1,
							IPBurst:         1,
							IPMaxConcurrent: 1,
						},
						Keys: []PolicyKeyEntry{{
							KeyID:     "key-barrier-" + tc.name,
							KeyDigest: HashAPIKey(key),
							Lifecycle: KeyLifecycleActive,
							Traffic: &KeyTrafficLimits{
								PolicyID:       testPolicyID1,
								PolicyRevision: rev,
								RPM:            1,
								Burst:          1,
								MaxConcurrent:  1,
								ModelLimits: []ModelTrafficSpec{{
									RuleID:        testRuleID3,
									Model:         "claude-4-sonnet",
									RPM:           1,
									Burst:         1,
									MaxConcurrent: 1,
								}},
							},
							RequestQuota: rq,
						}},
					}
				}

				if err := store.Apply(makeSnap(1)); err != nil {
					t.Fatalf("Apply rev=1 failed: %v", err)
				}

				newReq := func() *http.Request {
					if tc.isCatalogList {
						req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
						req.Header.Set("Authorization", "Bearer "+key)
						req.Header.Set("X-Forwarded-For", xff)
						req.RemoteAddr = "127.0.0.1:41000"
						return req
					}
					body := []byte(`{"model":"claude-4-sonnet","input":"hi"}`)
					return newR1394SyncedJSONRequest(key, xff, body, int64(len(body)), nil, nil)
				}

				hookReached := make(chan struct{})
				allowResume := make(chan struct{})
				var once sync.Once
				store.testBeforeQuotaLock = func() {
					once.Do(func() {
						close(hookReached)
						<-allowResume
					})
				}

				done := make(chan PolicyDecision, 1)
				go func() {
					done <- store.EvaluateRequest(newReq())
				}()

				waitSignalTimeout(t, hookReached, "barrier testBeforeQuotaLock")
				// Fail Apply(rev=2) between meta rename and state rename: latches pendingRevisionBarrier
				// while s.current remains at compiled (rev=1).
				store.durableState.setTestHooks(nil, func() error {
					return errors.New("simulated mid-apply failure latching barrier")
				}, nil, nil, nil)
				if err := store.Apply(makeSnap(2)); err == nil {
					close(allowResume)
					t.Fatal("expected Apply rev=2 failure")
				}
				store.durableState.setTestHooks(nil, nil, nil, nil, nil)
				close(allowResume)

				dec := <-done
				store.testBeforeQuotaLock = nil
				if dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable || dec.ErrorCode != "durable_quota_state_unavailable" {
					t.Fatalf("expected 503 durable_quota_state_unavailable during pending barrier, got %+v", dec)
				}
				if diag := store.Diagnostics(); diag.ActiveInFlight != 0 {
					t.Fatalf("ActiveInFlight = %d, want 0", diag.ActiveInFlight)
				}

				// Recover with clean Apply(rev=2) -> barrier clears and Burst=1 remains unburned.
				if err := store.Apply(makeSnap(2)); err != nil {
					t.Fatalf("recovery Apply rev=2 failed: %v", err)
				}
				followDec := store.EvaluateRequest(newReq())
				if !followDec.Allowed {
					t.Fatalf("follow-up after barrier recovery expected Allowed, got %+v", followDec)
				}
				if followDec.Release != nil {
					followDec.Release()
				}
			})
		}
	})
}

func TestR139408FirstUseAnchorImmutableUnderEarlierAnchorRefresh(t *testing.T) {
	t.Parallel()

	for _, durability := range []string{QuotaDurabilityRuntimeLocal, QuotaDurabilityCrashDurable} {
		for _, isPool := range []bool{false, true} {
			durability := durability
			isPool := isPool
			name := fmt.Sprintf("%s_pool=%v", durability, isPool)
			t.Run(name, func(t *testing.T) {
				t.Parallel()

				t1000 := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
				var mu sync.Mutex
				now := t1000
				clock := func() time.Time {
					mu.Lock()
					defer mu.Unlock()
					return now
				}
				setNow := func(ts time.Time) {
					mu.Lock()
					now = ts
					mu.Unlock()
				}

				dir := ""
				var opts []PolicyStoreOption
				if durability == QuotaDurabilityCrashDurable {
					dir = filepath.Join(t.TempDir(), "durable-state")
					opts = append(opts, WithDurableStateDir(dir))
				}
				opts = append(opts, WithPolicyClock(clock), WithPolicyFailClosedOnUnknown(true))

				store := NewPolicyStore(nil, opts...)
				key := "sk-r139408-" + name

				makeSnap := func(rev int64, epoch uint64, anchorMs int64, dur time.Duration) PolicySnapshot {
					cur := clock()
					rule := KeyRequestQuotaRule{
						RuleID:           testRuleID1,
						Enforcement:      QuotaEnforcementHard,
						Durability:       durability,
						Limit:            1,
						FirstUseAnchorMs: anchorMs,
						Window: QuotaWindowSpec{
							Kind:       QuotaWindowKindFirstUse,
							DurationMs: int64(dur / time.Millisecond),
						},
					}
					var pools []PolicySnapshotSharedPool
					var poolIDs []string
					var keyRQ *KeyRequestQuotaSpec
					if isPool {
						poolIDs = []string{testPoolID1}
						pools = []PolicySnapshotSharedPool{{
							PoolID:       testPoolID1,
							PoolRevision: rev,
							RequestQuota: []KeyRequestQuotaRule{rule},
						}}
					} else {
						keyRQ = &KeyRequestQuotaSpec{
							PolicyID:       testPolicyID1,
							PolicyRevision: rev,
							Rules:          []KeyRequestQuotaRule{rule},
						}
					}
					return PolicySnapshot{
						SchemaVersion:  PolicySnapshotSchemaVersion,
						InstallationID: "inst-r139408",
						Generation:     "gen-1",
						RestoreEpoch:   epoch,
						Revision:       rev,
						GeneratedAtMs:  cur.UnixMilli(),
						ExpiresAtMs:    cur.Add(5 * time.Minute).UnixMilli(),
						Pools:          pools,
						Keys: []PolicyKeyEntry{{
							KeyID:        "key-r139408",
							KeyDigest:    HashAPIKey(key),
							Lifecycle:    KeyLifecycleActive,
							PoolIDs:      poolIDs,
							RequestQuota: keyRQ,
						}},
					}
				}

				// 10:00 — Establish [10:00, 11:00) window and exhaust limit=1.
				if err := store.Apply(makeSnap(1, 1, t1000.UnixMilli(), time.Hour)); err != nil {
					t.Fatalf("Apply rev=1 failed: %v", err)
				}
				dec1 := store.EvaluateRequest(newR1394SyncedJSONRequest(key, "127.0.0.1", []byte(`{}`), 2, nil, nil))
				if !dec1.Allowed {
					t.Fatalf("expected 10:00 request Allowed, got (%d, %q)", dec1.StatusCode, dec1.ErrorCode)
				}
				if dec1.Release != nil {
					dec1.Release()
				}

				// Snapshot refreshes with FirstUseAnchorMs shifted 5 min earlier (09:55) under same windowHash!
				t0955 := t1000.Add(-5 * time.Minute)
				t1055 := t1000.Add(55 * time.Minute)
				setNow(t1055)
				if err := store.Apply(makeSnap(2, 1, t0955.UnixMilli(), time.Hour)); err != nil {
					t.Fatalf("Apply rev=2 (09:55 anchor) failed: %v", err)
				}
				// At 10:55, window [10:00, 11:00) MUST stay exhausted!
				dec1055 := store.EvaluateRequest(newR1394SyncedJSONRequest(key, "127.0.0.1", []byte(`{}`), 2, nil, nil))
				if dec1055.Allowed || dec1055.StatusCode != http.StatusTooManyRequests {
					t.Fatalf("at 10:55 with 09:55 anchor refresh: got (%v, %d, %q), want exhausted 429",
						dec1055.Allowed, dec1055.StatusCode, dec1055.ErrorCode)
				}
				if dec1055.WindowStartMs != t1000.UnixMilli() || dec1055.WindowEndMs != t1000.Add(time.Hour).UnixMilli() {
					t.Fatalf("window = [%d, %d), want [%d, %d)",
						dec1055.WindowStartMs, dec1055.WindowEndMs, t1000.UnixMilli(), t1000.Add(time.Hour).UnixMilli())
				}

				// For crash_durable, verify immutability across clean restart as well.
				if durability == QuotaDurabilityCrashDurable {
					if err := store.Close(); err != nil {
						t.Fatalf("Close failed: %v", err)
					}
					store = NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(clock), WithPolicyFailClosedOnUnknown(true))
					if err := store.Apply(makeSnap(3, 1, t0955.UnixMilli(), time.Hour)); err != nil {
						t.Fatalf("reopened Apply rev=3 failed: %v", err)
					}
					decRestart := store.EvaluateRequest(newR1394SyncedJSONRequest(key, "127.0.0.1", []byte(`{}`), 2, nil, nil))
					if decRestart.Allowed || decRestart.StatusCode != http.StatusTooManyRequests {
						t.Fatalf("after restart at 10:55: got (%v, %d, %q), want exhausted 429",
							decRestart.Allowed, decRestart.StatusCode, decRestart.ErrorCode)
					}
				}

				// At 11:00+, window advances cleanly to [11:00, 12:00) while keeping 10:00 anchor!
				// At 11:00+, refresh snapshot TTL while still sending earlier 09:55 anchor:
				// window advances cleanly to [11:00, 12:00) while keeping established 10:00 anchor!
				t1100 := t1000.Add(time.Hour)
				setNow(t1100)
				if err := store.Apply(makeSnap(4, 1, t0955.UnixMilli(), time.Hour)); err != nil {
					t.Fatalf("Apply rev=4 at 11:00 failed: %v", err)
				}
				dec1100 := store.EvaluateRequest(newR1394SyncedJSONRequest(key, "127.0.0.1", []byte(`{}`), 2, nil, nil))
				if !dec1100.Allowed {
					t.Fatalf("at 11:00 expected window rollover Allowed, got (%d, %q)", dec1100.StatusCode, dec1100.ErrorCode)
				}
				if dec1100.Release != nil {
					dec1100.Release()
				}
				// Verify [11:00, 12:00) is now exhausted (not [10:55, 11:55)!).
				setNow(t1100.Add(4 * time.Minute))
				dec1104 := store.EvaluateRequest(newR1394SyncedJSONRequest(key, "127.0.0.1", []byte(`{}`), 2, nil, nil))
				if dec1104.Allowed || dec1104.WindowStartMs != t1100.UnixMilli() {
					t.Fatalf("at 11:04 got allowed=%v start=%d, want exhausted start=%d",
						dec1104.Allowed, dec1104.WindowStartMs, t1100.UnixMilli())
				}
				// Window-spec edit (windowHash change: 1h -> 2h) adopts the new anchor cleanly.
				if err := store.Apply(makeSnap(5, 1, t0955.UnixMilli(), 2*time.Hour)); err != nil {
					t.Fatalf("Apply rev=5 (2h spec edit) failed: %v", err)
				}
				decSpecEdit := store.EvaluateRequest(newR1394SyncedJSONRequest(key, "127.0.0.1", []byte(`{}`), 2, nil, nil))
				if !decSpecEdit.Allowed {
					t.Fatalf("expected windowHash edit to reset and allow, got (%d, %q)", decSpecEdit.StatusCode, decSpecEdit.ErrorCode)
				}
				if decSpecEdit.Release != nil {
					decSpecEdit.Release()
				}

				// Explicit restoreEpoch advancement resets and adopts new anchor cleanly.
				if err := store.Apply(makeSnap(6, 2, t1100.UnixMilli(), 2*time.Hour)); err != nil {
					t.Fatalf("Apply rev=6 epoch=2 failed: %v", err)
				}
				decEpoch := store.EvaluateRequest(newR1394SyncedJSONRequest(key, "127.0.0.1", []byte(`{}`), 2, nil, nil))
				if !decEpoch.Allowed {
					t.Fatalf("expected restoreEpoch bump to reset and allow, got (%d, %q)", decEpoch.StatusCode, decEpoch.ErrorCode)
				}
				if decEpoch.Release != nil {
					decEpoch.Release()
				}
				_ = store.Close()
			})
		}
	}
}

func TestR139408FirstUseAnchorImmutableAcrossSIGKILL(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "durable-state")
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}

	cmd := exec.Command(exe, "-test.run=^TestR1394SubprocessHelper$")
	cmd.Env = append(os.Environ(),
		"CPAMP_R1394_SUBPROCESS_MODE=first_use_exhaust",
		"CPAMP_R1394_DIR="+dir,
	)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("Start helper: %v", err)
	}
	br := bufio.NewReader(stdout)
	line, err := br.ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "READY" {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatalf("helper failed before READY: line=%q err=%v", line, err)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatalf("Kill helper: %v", err)
	}
	_ = cmd.Wait()

	// Reopen in fresh process state at 10:55 with an earlier 09:55 anchor in snapshot.
	t1000 := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	t0955 := t1000.Add(-5 * time.Minute)
	t1055 := t1000.Add(55 * time.Minute)
	t1100 := t1000.Add(time.Hour)

	var mu sync.Mutex
	cur := t1055
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return cur
	}
	setClock := func(ts time.Time) {
		mu.Lock()
		cur = ts
		mu.Unlock()
	}

	store := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(clock), WithPolicyFailClosedOnUnknown(true))
	defer func() { _ = store.Close() }()

	buildSnap := func(rev int64) PolicySnapshot {
		now := clock()
		rule := KeyRequestQuotaRule{
			RuleID:           testRuleID1,
			Enforcement:      QuotaEnforcementHard,
			Durability:       QuotaDurabilityCrashDurable,
			Limit:            1,
			FirstUseAnchorMs: t0955.UnixMilli(),
			Window:           QuotaWindowSpec{Kind: QuotaWindowKindFirstUse, DurationMs: int64(time.Hour / time.Millisecond)},
		}
		return PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-sigkill-r139408",
			Generation:     "gen-1",
			RestoreEpoch:   1,
			Revision:       rev,
			GeneratedAtMs:  now.UnixMilli(),
			ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
			Pools: []PolicySnapshotSharedPool{{
				PoolID:       testPoolID1,
				PoolRevision: rev,
				RequestQuota: []KeyRequestQuotaRule{rule},
			}},
			Keys: []PolicyKeyEntry{
				{
					KeyID:     "key-personal",
					KeyDigest: HashAPIKey("sk-sigkill-personal"),
					Lifecycle: KeyLifecycleActive,
					RequestQuota: &KeyRequestQuotaSpec{
						PolicyID:       testPolicyID1,
						PolicyRevision: rev,
						Rules:          []KeyRequestQuotaRule{rule},
					},
				},
				{
					KeyID:     "key-pool",
					KeyDigest: HashAPIKey("sk-sigkill-pool"),
					Lifecycle: KeyLifecycleActive,
					PoolIDs:   []string{testPoolID1},
				},
			},
		}
	}

	if err := store.Apply(buildSnap(2)); err != nil {
		t.Fatalf("post-SIGKILL Apply failed: %v", err)
	}

	// Both personal and shared pool MUST stay exhausted at 10:55!
	decP := store.EvaluateRequest(newR1394SyncedJSONRequest("sk-sigkill-personal", "127.0.0.1", []byte(`{}`), 2, nil, nil))
	if decP.Allowed || decP.StatusCode != http.StatusTooManyRequests || decP.WindowStartMs != t1000.UnixMilli() {
		t.Fatalf("post-SIGKILL personal at 10:55 = %+v, want exhausted [10:00, 11:00)", decP)
	}
	decPool := store.EvaluateRequest(newR1394SyncedJSONRequest("sk-sigkill-pool", "127.0.0.1", []byte(`{}`), 2, nil, nil))
	if decPool.Allowed || decPool.StatusCode != http.StatusTooManyRequests || decPool.WindowStartMs != t1000.UnixMilli() {
		t.Fatalf("post-SIGKILL pool at 10:55 = %+v, want exhausted [10:00, 11:00)", decPool)
	}

	// At 11:00, refresh snapshot TTL (still with 09:55 anchor): both roll over cleanly to [11:00, 12:00).
	setClock(t1100)
	if err := store.Apply(buildSnap(3)); err != nil {
		t.Fatalf("post-SIGKILL Apply rev=3 at 11:00 failed: %v", err)
	}
	if dec := store.EvaluateRequest(newR1394SyncedJSONRequest("sk-sigkill-personal", "127.0.0.1", []byte(`{}`), 2, nil, nil)); !dec.Allowed {
		t.Fatalf("post-SIGKILL personal at 11:00 failed: %+v", dec)
	}
	if dec := store.EvaluateRequest(newR1394SyncedJSONRequest("sk-sigkill-pool", "127.0.0.1", []byte(`{}`), 2, nil, nil)); !dec.Allowed {
		t.Fatalf("post-SIGKILL pool at 11:00 failed: %+v", dec)
	}
}

func TestR1394SubprocessHelper(t *testing.T) {
	mode := os.Getenv("CPAMP_R1394_SUBPROCESS_MODE")
	if mode == "" {
		return
	}
	dir := os.Getenv("CPAMP_R1394_DIR")
	t1000 := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)

	switch mode {
	case "first_use_exhaust":
		store := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return t1000 }), WithPolicyFailClosedOnUnknown(true))
		rule := KeyRequestQuotaRule{
			RuleID:           testRuleID1,
			Enforcement:      QuotaEnforcementHard,
			Durability:       QuotaDurabilityCrashDurable,
			Limit:            1,
			FirstUseAnchorMs: t1000.UnixMilli(),
			Window:           QuotaWindowSpec{Kind: QuotaWindowKindFirstUse, DurationMs: int64(time.Hour / time.Millisecond)},
		}
		if err := store.Apply(PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-sigkill-r139408",
			Generation:     "gen-1",
			RestoreEpoch:   1,
			Revision:       1,
			GeneratedAtMs:  t1000.UnixMilli(),
			ExpiresAtMs:    t1000.Add(5 * time.Minute).UnixMilli(),
			Pools: []PolicySnapshotSharedPool{{
				PoolID:       testPoolID1,
				PoolRevision: 1,
				RequestQuota: []KeyRequestQuotaRule{rule},
			}},
			Keys: []PolicyKeyEntry{
				{
					KeyID:     "key-personal",
					KeyDigest: HashAPIKey("sk-sigkill-personal"),
					Lifecycle: KeyLifecycleActive,
					RequestQuota: &KeyRequestQuotaSpec{
						PolicyID:       testPolicyID1,
						PolicyRevision: 1,
						Rules:          []KeyRequestQuotaRule{rule},
					},
				},
				{
					KeyID:     "key-pool",
					KeyDigest: HashAPIKey("sk-sigkill-pool"),
					Lifecycle: KeyLifecycleActive,
					PoolIDs:   []string{testPoolID1},
				},
			},
		}); err != nil {
			t.Fatalf("helper Apply failed: %v", err)
		}
		if dec := store.EvaluateRequest(newR1394SyncedJSONRequest("sk-sigkill-personal", "127.0.0.1", []byte(`{}`), 2, nil, nil)); !dec.Allowed {
			t.Fatalf("helper personal admit failed: %+v", dec)
		}
		if dec := store.EvaluateRequest(newR1394SyncedJSONRequest("sk-sigkill-pool", "127.0.0.1", []byte(`{}`), 2, nil, nil)); !dec.Allowed {
			t.Fatalf("helper pool admit failed: %+v", dec)
		}
		fmt.Println("READY")
		select {}

	case "durable_retain_crash":
		store := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return t1000 }), WithPolicyFailClosedOnUnknown(true))
		snap := PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-sigkill-r139412",
			Generation:     "gen-1",
			RestoreEpoch:   1,
			Revision:       1,
			GeneratedAtMs:  t1000.UnixMilli(),
			ExpiresAtMs:    t1000.Add(5 * time.Minute).UnixMilli(),
			DurableRetain: &PolicySnapshotDurableRetain{
				LiveKeyIDs:         []string{"key-temp-paused", "key-perm-revoked"},
				LivePolicyRuleKeys: []string{testPolicyID1 + ":" + testRuleID1, testPolicyID2 + ":" + testRuleID2},
				LivePoolRuleKeys:   []string{testPoolID1 + ":" + testRuleID3},
			},
			Pools: []PolicySnapshotSharedPool{{
				PoolID:       testPoolID1,
				PoolRevision: 1,
				RequestQuota: []KeyRequestQuotaRule{{
					RuleID:      testRuleID3,
					Enforcement: QuotaEnforcementHard,
					Durability:  QuotaDurabilityCrashDurable,
					Limit:       2,
					Window:      QuotaWindowSpec{Kind: QuotaWindowKindLifetime},
				}},
			}},
			Keys: []PolicyKeyEntry{
				{
					KeyID:     "key-temp-paused",
					KeyDigest: HashAPIKey("sk-temp-paused"),
					Lifecycle: KeyLifecycleActive,
					PoolIDs:   []string{testPoolID1},
					RequestQuota: &KeyRequestQuotaSpec{
						PolicyID:       testPolicyID1,
						PolicyRevision: 1,
						Rules: []KeyRequestQuotaRule{
							{
								RuleID:      testRuleID1,
								Enforcement: QuotaEnforcementHard,
								Durability:  QuotaDurabilityCrashDurable,
								Limit:       2,
								Window:      QuotaWindowSpec{Kind: QuotaWindowKindLifetime},
							},
							{
								RuleID:           testRuleID2,
								Enforcement:      QuotaEnforcementHard,
								Durability:       QuotaDurabilityCrashDurable,
								Limit:            2,
								FirstUseAnchorMs: t1000.UnixMilli(),
								Window:           QuotaWindowSpec{Kind: QuotaWindowKindFirstUse, DurationMs: int64(time.Hour / time.Millisecond)},
							},
						},
					},
				},
				{
					KeyID:     "key-perm-revoked",
					KeyDigest: HashAPIKey("sk-perm-revoked"),
					Lifecycle: KeyLifecycleActive,
					RequestQuota: &KeyRequestQuotaSpec{
						PolicyID:       testPolicyID2,
						PolicyRevision: 1,
						Rules: []KeyRequestQuotaRule{{
							RuleID:      testRuleID2,
							Enforcement: QuotaEnforcementHard,
							Durability:  QuotaDurabilityCrashDurable,
							Limit:       2,
							Window:      QuotaWindowSpec{Kind: QuotaWindowKindLifetime},
						}},
					},
				},
			},
		}
		// Helper puts both rules on key-temp-paused cleanly using policyID1.
		snap.DurableRetain.LivePolicyRuleKeys = []string{
			testPolicyID1 + ":" + testRuleID1,
			testPolicyID1 + ":" + testRuleID2,
			testPolicyID2 + ":" + testRuleID2,
		}
		if err := store.Apply(snap); err != nil {
			t.Fatalf("helper Apply failed: %v", err)
		}
		if dec := store.EvaluateRequest(newR1394SyncedJSONRequest("sk-temp-paused", "127.0.0.1", []byte(`{}`), 2, nil, nil)); !dec.Allowed {
			t.Fatalf("helper temp-paused admit failed: %+v", dec)
		}
		if dec := store.EvaluateRequest(newR1394SyncedJSONRequest("sk-perm-revoked", "127.0.0.1", []byte(`{}`), 2, nil, nil)); !dec.Allowed {
			t.Fatalf("helper perm-revoked admit failed: %+v", dec)
		}
		fmt.Println("READY")
		select {}
	}
}

func TestR139409DynamicIPAndModelConcurrencyActivationLifecycle(t *testing.T) {
	t.Parallel()

	t.Run("HTTP_DynamicIPMaxConcurrent_FromZeroAndFromRPM", func(t *testing.T) {
		t.Parallel()

		for _, startWithIPRPM := range []bool{false, true} {
			startWithIPRPM := startWithIPRPM
			t.Run(fmt.Sprintf("startIPRPM=%v", startWithIPRPM), func(t *testing.T) {
				t.Parallel()

				now := time.UnixMilli(1_700_630_000_000)
				key := "sk-r139409-ip"
				store := NewPolicyStore(
					nil,
					WithPolicyClock(func() time.Time { return now }),
					WithPolicyFailClosedOnUnknown(true),
					WithTrustedProxies([]string{"127.0.0.1"}),
				)

				makeSnap := func(rev int64, ipMaxConc int) PolicySnapshot {
					ipRPM, ipBurst := 0, 0
					if startWithIPRPM {
						ipRPM, ipBurst = 60, 60
					}
					return PolicySnapshot{
						SchemaVersion:  PolicySnapshotSchemaVersion,
						InstallationID: "inst-r139409-ip",
						Revision:       rev,
						GeneratedAtMs:  now.UnixMilli(),
						ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
						GlobalTraffic: &GlobalTrafficLimits{
							IPRPM:           ipRPM,
							IPBurst:         ipBurst,
							IPMaxConcurrent: ipMaxConc,
						},
						Keys: []PolicyKeyEntry{{
							KeyID:     "key-r139409-ip",
							KeyDigest: HashAPIKey(key),
							Lifecycle: KeyLifecycleActive,
						}},
					}
				}
				if err := store.Apply(makeSnap(1, 0)); err != nil {
					t.Fatalf("Apply rev=1 failed: %v", err)
				}

				inFlightStarted := make(chan struct{})
				releaseInFlight := make(chan struct{})
				var firstOnce sync.Once
				h, _ := newTestGatewayHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Header.Get("X-Hold") == "1" {
						firstOnce.Do(func() {
							close(inFlightStarted)
							<-releaseInFlight
						})
					}
					w.WriteHeader(http.StatusOK)
				}), store)
				gw := httptest.NewServer(h)
				defer gw.Close()

				doReq := func(hold bool) int {
					req, err := http.NewRequest(http.MethodPost, gw.URL+"/v1/responses", bytes.NewReader([]byte(`{"model":"gpt-4o"}`)))
					if err != nil {
						t.Fatalf("NewRequest: %v", err)
					}
					req.Header.Set("Authorization", "Bearer "+key)
					req.Header.Set("X-Forwarded-For", "203.0.113.99")
					if hold {
						req.Header.Set("X-Hold", "1")
					}
					resp, err := http.DefaultClient.Do(req)
					if err != nil {
						t.Fatalf("Do: %v", err)
					}
					_ = resp.Body.Close()
					return resp.StatusCode
				}

				if startWithIPRPM {
					// Warm per-IP entry first so R1 holds an active node.inFlight lease when rev=2 activates IPMaxConcurrent=1.
					if code := doReq(false); code != http.StatusOK {
						t.Fatalf("warm IP request status = %d, want 200", code)
					}
				}
				r1Done := make(chan int, 1)
				go func() { r1Done <- doReq(true) }()
				waitSignalTimeout(t, inFlightStarted, "in-flight HTTP request")

				// Activate IPMaxConcurrent=1 dynamically while R1 is in flight.
				if err := store.Apply(makeSnap(2, 1)); err != nil {
					close(releaseInFlight)
					t.Fatalf("Apply rev=2 failed: %v", err)
				}

				if startWithIPRPM {
					// R1 already tracked node.inFlight=1 -> next request is blocked immediately.
					if code := doReq(false); code != http.StatusTooManyRequests {
						close(releaseInFlight)
						t.Fatalf("subsequent request status = %d, want 429", code)
					}
				} else {
					// R1 started with zero IP config (no per-IP allocation). New requests enforce IPMaxConcurrent=1.
					d2 := store.EvaluateRequest(newR1394SyncedJSONRequest(key, "203.0.113.99", []byte(`{}`), 2, nil, nil))
					if !d2.Allowed {
						close(releaseInFlight)
						t.Fatalf("d2 expected Allowed under IPMaxConcurrent=1 (R1 unpreempted from zero-alloc), got %+v", d2)
					}
					d3 := store.EvaluateRequest(newR1394SyncedJSONRequest(key, "203.0.113.99", []byte(`{}`), 2, nil, nil))
					if d3.Allowed || d3.StatusCode != http.StatusTooManyRequests || d3.ErrorCode != "global_ip_concurrency_exceeded" {
						d2.Release()
						close(releaseInFlight)
						t.Fatalf("d3 got (%v, %d, %q), want (false, 429, global_ip_concurrency_exceeded)", d3.Allowed, d3.StatusCode, d3.ErrorCode)
					}
					d2.Release()
				}

				close(releaseInFlight)
				if code := <-r1Done; code != http.StatusOK {
					t.Fatalf("already-admitted R1 status = %d, want 200 (must not be preempted)", code)
				}
				waitActiveInFlightZero := func(label string) {
					t.Helper()
					deadline := time.Now().Add(2 * time.Second)
					for {
						if diag := store.Diagnostics(); diag.ActiveInFlight == 0 {
							return
						} else if time.Now().After(deadline) {
							t.Fatalf("%s = %d, want 0 (negative counter or leak)", label, diag.ActiveInFlight)
						}
						time.Sleep(2 * time.Millisecond)
					}
				}
				waitActiveInFlightZero("ActiveInFlight")
				if code := doReq(false); code != http.StatusOK {
					t.Fatalf("post-drain request status = %d, want 200", code)
				}
				waitActiveInFlightZero("ActiveInFlight after post-drain")
			})
		}
	})

	t.Run("HTTP_DynamicModelMaxConcurrent_And_WebSocket", func(t *testing.T) {
		t.Parallel()

		now := time.UnixMilli(1_700_635_000_000)
		key := "sk-r139409-model"
		store := NewPolicyStore(
			nil,
			WithPolicyClock(func() time.Time { return now }),
			WithPolicyFailClosedOnUnknown(true),
			WithTrustedProxies([]string{"127.0.0.1"}),
		)

		makeSnap := func(rev int64, modelMaxConc int, includeModelLimit bool, ipMaxConc int) PolicySnapshot {
			var ml []ModelTrafficSpec
			if includeModelLimit {
				ml = []ModelTrafficSpec{{
					RuleID:        testRuleID3,
					Model:         "gpt-4o",
					RPM:           60,
					Burst:         60,
					MaxConcurrent: modelMaxConc,
				}}
			}
			return PolicySnapshot{
				SchemaVersion:  PolicySnapshotSchemaVersion,
				InstallationID: "inst-r139409-model",
				Revision:       rev,
				GeneratedAtMs:  now.UnixMilli(),
				ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
				GlobalTraffic:  &GlobalTrafficLimits{IPMaxConcurrent: ipMaxConc},
				Keys: []PolicyKeyEntry{{
					KeyID:     "key-r139409-model",
					KeyDigest: HashAPIKey(key),
					Lifecycle: KeyLifecycleActive,
					Traffic: &KeyTrafficLimits{
						PolicyID:       testPolicyID1,
						PolicyRevision: rev,
						ModelLimits:    ml,
					},
				}},
			}
		}

		// Rev 1: no ModelLimits & no IPMaxConcurrent (zero unnecessary body parse!).
		if err := store.Apply(makeSnap(1, 0, false, 0)); err != nil {
			t.Fatalf("Apply rev=1 failed: %v", err)
		}

		// Admit a long-running invalid-JSON HTTP request (proving zero unnecessary body parsing at rev 1)
		// and a long-running WebSocket request before dynamic activation.
		dHTTP := store.EvaluateRequest(newR1394SyncedJSONRequest(key, "198.51.100.5", []byte(`{not-json`), 9, nil, nil))
		if !dHTTP.Allowed {
			t.Fatalf("rev=1 HTTP expected Allowed without unnecessary body parse, got %+v", dHTTP)
		}
		dWS := store.EvaluateRequest(newR1394WSRequest(key, "198.51.100.5"))
		if !dWS.Allowed {
			dHTTP.Release()
			t.Fatalf("rev=1 WS expected Allowed, got %+v", dWS)
		}

		// Rev 2: enable IPMaxConcurrent=1 AND ModelLimits[{Model: "gpt-4o", MaxConcurrent: 1}] while HTTP & WS are open.
		if err := store.Apply(makeSnap(2, 1, true, 1)); err != nil {
			dHTTP.Release()
			dWS.Release()
			t.Fatalf("Apply rev=2 failed: %v", err)
		}

		// Subsequent request for gpt-4o uses its newly activated cap=1 (allowed once, second blocked!).
		dM1 := store.EvaluateRequest(newR1394SyncedJSONRequest(key, "198.51.100.6", []byte(`{"model":"gpt-4o"}`), 18, nil, nil))
		if !dM1.Allowed {
			dHTTP.Release()
			dWS.Release()
			t.Fatalf("first post-activation gpt-4o request expected Allowed, got %+v", dM1)
		}
		dM2 := store.EvaluateRequest(newR1394SyncedJSONRequest(key, "198.51.100.7", []byte(`{"model":"gpt-4o"}`), 18, nil, nil))
		if dM2.Allowed || dM2.StatusCode != http.StatusTooManyRequests || dM2.ErrorCode != "model_concurrency_exceeded" {
			dM1.Release()
			dHTTP.Release()
			dWS.Release()
			t.Fatalf("second post-activation gpt-4o got (%v, %d, %q), want (false, 429, model_concurrency_exceeded)",
				dM2.Allowed, dM2.StatusCode, dM2.ErrorCode)
		}

		// Drain all pre-activation and post-activation leases cleanly -> zero leak, zero negative counter.
		dM1.Release()
		dHTTP.Release()
		dWS.Release()
		if diag := store.Diagnostics(); diag.ActiveInFlight != 0 || diag.ActiveWSConnections != 0 {
			t.Fatalf("post-drain ActiveInFlight=%d ActiveWSConnections=%d, want 0/0", diag.ActiveInFlight, diag.ActiveWSConnections)
		}

		// Post-drain request succeeds cleanly.
		dM3 := store.EvaluateRequest(newR1394SyncedJSONRequest(key, "198.51.100.6", []byte(`{"model":"gpt-4o"}`), 18, nil, nil))
		if !dM3.Allowed {
			t.Fatalf("post-drain gpt-4o failed: %+v", dM3)
		}
		dM3.Release()
		if diag := store.Diagnostics(); diag.ActiveInFlight != 0 {
			t.Fatalf("final ActiveInFlight = %d, want 0", diag.ActiveInFlight)
		}
	})
}

func TestR139405SharedPoolMembershipMigration(t *testing.T) {
	t.Parallel()

	for _, durability := range []string{QuotaDurabilityRuntimeLocal, QuotaDurabilityCrashDurable} {
		durability := durability
		t.Run(durability, func(t *testing.T) {
			t.Parallel()

			now := time.UnixMilli(1_700_640_000_000)
			dir := ""
			var opts []PolicyStoreOption
			if durability == QuotaDurabilityCrashDurable {
				dir = filepath.Join(t.TempDir(), "durable-state")
				opts = append(opts, WithDurableStateDir(dir))
			}
			opts = append(opts, WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
			store := NewPolicyStore(nil, opts...)

			keyA := "sk-r139405-a"
			keyB := "sk-r139405-b"
			makeSnap := func(rev int64, aPools, bPools []string) PolicySnapshot {
				return PolicySnapshot{
					SchemaVersion:  PolicySnapshotSchemaVersion,
					InstallationID: "inst-r139405",
					Generation:     "gen-1",
					RestoreEpoch:   1,
					Revision:       rev,
					GeneratedAtMs:  now.UnixMilli(),
					ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
					Pools: []PolicySnapshotSharedPool{{
						PoolID:       testPoolID1,
						PoolRevision: rev,
						RequestQuota: []KeyRequestQuotaRule{{
							RuleID:      testRuleID1,
							Enforcement: QuotaEnforcementHard,
							Durability:  durability,
							Limit:       3,
							Window:      QuotaWindowSpec{Kind: QuotaWindowKindLifetime},
						}},
					}},
					Keys: []PolicyKeyEntry{
						{KeyID: "key-a", KeyDigest: HashAPIKey(keyA), Lifecycle: KeyLifecycleActive, PoolIDs: aPools},
						{KeyID: "key-b", KeyDigest: HashAPIKey(keyB), Lifecycle: KeyLifecycleActive, PoolIDs: bPools},
					},
				}
			}

			// Rev 1: Key A in Pool P, Key B not in Pool P. Key A consumes 2/3.
			if err := store.Apply(makeSnap(1, []string{testPoolID1}, nil)); err != nil {
				t.Fatalf("Apply rev=1 failed: %v", err)
			}
			for i := range 2 {
				d := store.EvaluateRequest(newR1394SyncedJSONRequest(keyA, "127.0.0.1", []byte(`{}`), 2, nil, nil))
				if !d.Allowed {
					t.Fatalf("Key A request %d failed: %+v (diag=%+v)", i+1, d, store.Diagnostics())
				}
			}

			// Rev 2: Key B joins Pool P. Key B consumes the 3rd slot (3/3); then both A and B are blocked.
			if err := store.Apply(makeSnap(2, []string{testPoolID1}, []string{testPoolID1})); err != nil {
				t.Fatalf("Apply rev=2 failed: %v", err)
			}
			if d := store.EvaluateRequest(newR1394SyncedJSONRequest(keyB, "127.0.0.1", []byte(`{}`), 2, nil, nil)); !d.Allowed {
				t.Fatalf("Key B joining pool expected 3rd slot Allowed, got %+v", d)
			}
			for _, k := range []string{keyA, keyB} {
				d := store.EvaluateRequest(newR1394SyncedJSONRequest(k, "127.0.0.1", []byte(`{}`), 2, nil, nil))
				if d.Allowed || d.StatusCode != http.StatusTooManyRequests || d.ErrorCode != "shared_pool_quota_exceeded" {
					t.Fatalf("exhausted pool check for %s = %+v, want 429 shared_pool_quota_exceeded", k, d)
				}
			}

			// Rev 3: Key A leaves Pool P while Key B stays. Key A is Allowed and does not touch Pool P; Key B stays blocked.
			if err := store.Apply(makeSnap(3, nil, []string{testPoolID1})); err != nil {
				t.Fatalf("Apply rev=3 failed: %v", err)
			}
			if d := store.EvaluateRequest(newR1394SyncedJSONRequest(keyA, "127.0.0.1", []byte(`{}`), 2, nil, nil)); !d.Allowed {
				t.Fatalf("departed Key A expected Allowed, got %+v", d)
			}
			if d := store.EvaluateRequest(newR1394SyncedJSONRequest(keyB, "127.0.0.1", []byte(`{}`), 2, nil, nil)); d.Allowed || d.StatusCode != http.StatusTooManyRequests {
				t.Fatalf("remaining Key B expected blocked 3/3, got %+v", d)
			}

			// Rev 4: Pool temporarily has 0 members, then Rev 5 (even across restart for crash_durable) Key A rejoins.
			if err := store.Apply(makeSnap(4, nil, nil)); err != nil {
				t.Fatalf("Apply rev=4 failed: %v", err)
			}
			if durability == QuotaDurabilityCrashDurable {
				if err := store.Close(); err != nil {
					t.Fatalf("Close failed: %v", err)
				}
				store = NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
			}
			if err := store.Apply(makeSnap(5, []string{testPoolID1}, []string{testPoolID1})); err != nil {
				t.Fatalf("Apply rev=5 failed: %v", err)
			}
			dRejoin := store.EvaluateRequest(newR1394SyncedJSONRequest(keyA, "127.0.0.1", []byte(`{}`), 2, nil, nil))
			if dRejoin.Allowed || dRejoin.StatusCode != http.StatusTooManyRequests || dRejoin.ErrorCode != "shared_pool_quota_exceeded" {
				t.Fatalf("rejoined Key A expected blocked with persisted pool count 3/3, got %+v", dRejoin)
			}
			if dRejoin.QuotaUsed == nil || *dRejoin.QuotaUsed != 3 {
				t.Fatalf("rejoined Key A QuotaUsed = %v, want 3", dRejoin.QuotaUsed)
			}
			_ = store.Close()
		})
	}
}

func TestR139412DurableRetainLifecycleReclamation(t *testing.T) {
	t.Parallel()

	t.Run("TemporaryPreserve_vs_PermanentReclaim_RuntimeAndDurable", func(t *testing.T) {
		t.Parallel()

		for _, durability := range []string{QuotaDurabilityRuntimeLocal, QuotaDurabilityCrashDurable} {
			durability := durability
			t.Run(durability, func(t *testing.T) {
				t.Parallel()

				t1000 := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
				var mu sync.Mutex
				cur := t1000
				clock := func() time.Time {
					mu.Lock()
					defer mu.Unlock()
					return cur
				}

				dir := ""
				var opts []PolicyStoreOption
				if durability == QuotaDurabilityCrashDurable {
					dir = filepath.Join(t.TempDir(), "durable-state")
					opts = append(opts, WithDurableStateDir(dir))
				}
				opts = append(opts, WithPolicyClock(clock), WithPolicyFailClosedOnUnknown(true))
				store := NewPolicyStore(nil, opts...)

				keyTemp := "sk-r139412-temp"
				keyPerm := "sk-r139412-perm"
				ruleLife := KeyRequestQuotaRule{
					RuleID:      testRuleID1,
					Enforcement: QuotaEnforcementHard,
					Durability:  durability,
					Limit:       2,
					Window:      QuotaWindowSpec{Kind: QuotaWindowKindLifetime},
				}
				ruleFirst := KeyRequestQuotaRule{
					RuleID:           testRuleID2,
					Enforcement:      QuotaEnforcementHard,
					Durability:       durability,
					Limit:            2,
					FirstUseAnchorMs: t1000.UnixMilli(),
					Window:           QuotaWindowSpec{Kind: QuotaWindowKindFirstUse, DurationMs: int64(time.Hour / time.Millisecond)},
				}
				poolRule := KeyRequestQuotaRule{
					RuleID:      testRuleID3,
					Enforcement: QuotaEnforcementHard,
					Durability:  durability,
					Limit:       2,
					Window:      QuotaWindowSpec{Kind: QuotaWindowKindLifetime},
				}

				// Rev 1: both keys & pool active, commit 1 count each.
				snap1 := PolicySnapshot{
					SchemaVersion:  PolicySnapshotSchemaVersion,
					InstallationID: "inst-r139412",
					Generation:     "gen-1",
					RestoreEpoch:   1,
					Revision:       1,
					GeneratedAtMs:  t1000.UnixMilli(),
					ExpiresAtMs:    t1000.Add(5 * time.Minute).UnixMilli(),
					DurableRetain: &PolicySnapshotDurableRetain{
						LiveKeyIDs:         []string{"key-temp", "key-perm"},
						LivePolicyRuleKeys: []string{testPolicyID1 + ":" + testRuleID1, testPolicyID1 + ":" + testRuleID2, testPolicyID2 + ":" + testRuleID1},
						LivePoolRuleKeys:   []string{testPoolID1 + ":" + testRuleID3},
					},
					Pools: []PolicySnapshotSharedPool{{
						PoolID:       testPoolID1,
						PoolRevision: 1,
						RequestQuota: []KeyRequestQuotaRule{poolRule},
					}},
					Keys: []PolicyKeyEntry{
						{
							KeyID:     "key-temp",
							KeyDigest: HashAPIKey(keyTemp),
							Lifecycle: KeyLifecycleActive,
							PoolIDs:   []string{testPoolID1},
							RequestQuota: &KeyRequestQuotaSpec{
								PolicyID:       testPolicyID1,
								PolicyRevision: 1,
								Rules:          []KeyRequestQuotaRule{ruleLife, ruleFirst},
							},
						},
						{
							KeyID:     "key-perm",
							KeyDigest: HashAPIKey(keyPerm),
							Lifecycle: KeyLifecycleActive,
							RequestQuota: &KeyRequestQuotaSpec{
								PolicyID:       testPolicyID2,
								PolicyRevision: 1,
								Rules:          []KeyRequestQuotaRule{ruleLife},
							},
						},
					},
				}
				if err := store.Apply(snap1); err != nil {
					t.Fatalf("Apply rev=1 failed: %v", err)
				}
				if d := store.EvaluateRequest(newR1394SyncedJSONRequest(keyTemp, "127.0.0.1", []byte(`{}`), 2, nil, nil)); !d.Allowed {
					t.Fatalf("rev=1 keyTemp admit failed: %+v", d)
				}
				if d := store.EvaluateRequest(newR1394SyncedJSONRequest(keyPerm, "127.0.0.1", []byte(`{}`), 2, nil, nil)); !d.Allowed {
					t.Fatalf("rev=1 keyPerm admit failed: %+v", d)
				}

				// Rev 2: temporarily pause keyTemp, unbind its policy, temporarily disable pool,
				// AND permanently delete key-perm & policy2:rule1 from DurableRetain!
				snap2 := PolicySnapshot{
					SchemaVersion:  PolicySnapshotSchemaVersion,
					InstallationID: "inst-r139412",
					Generation:     "gen-1",
					RestoreEpoch:   1,
					Revision:       2,
					GeneratedAtMs:  t1000.Add(time.Minute).UnixMilli(),
					ExpiresAtMs:    t1000.Add(5 * time.Minute).UnixMilli(),
					DurableRetain: &PolicySnapshotDurableRetain{
						LiveKeyIDs:         []string{"key-temp"},
						LivePolicyRuleKeys: []string{testPolicyID1 + ":" + testRuleID1, testPolicyID1 + ":" + testRuleID2},
						LivePoolRuleKeys:   []string{testPoolID1 + ":" + testRuleID3},
					},
					Keys: []PolicyKeyEntry{{
						KeyID:     "key-temp",
						KeyDigest: HashAPIKey(keyTemp),
						Lifecycle: KeyLifecyclePaused,
					}},
				}
				if err := store.Apply(snap2); err != nil {
					t.Fatalf("Apply rev=2 failed: %v", err)
				}

				if durability == QuotaDurabilityCrashDurable {
					if err := store.Close(); err != nil {
						t.Fatalf("Close failed: %v", err)
					}
					store = NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(clock), WithPolicyFailClosedOnUnknown(true))
				}

				// Rev 3: restore keyTemp + pool + policy1 AND re-introduce deleted key-perm & policy2.
				// keyTemp & pool MUST still have count=1/2 (limit=2 -> 1 request Allowed, 2nd Blocked!),
				// while key-perm was reclaimed (count=0/2 -> 2 requests Allowed!).
				// Also shift ruleFirst FirstUseAnchorMs 5 min earlier to verify immutable anchor survived pause/unbind!
				t0955 := t1000.Add(-5 * time.Minute)
				mu.Lock()
				cur = t1000.Add(55 * time.Minute)
				mu.Unlock()
				ruleFirstShifted := ruleFirst
				ruleFirstShifted.FirstUseAnchorMs = t0955.UnixMilli()

				snap3 := snap1
				snap3.Revision = 3
				snap3.GeneratedAtMs = clock().UnixMilli()
				snap3.ExpiresAtMs = clock().Add(5 * time.Minute).UnixMilli()
				snap3.Keys = append([]PolicyKeyEntry(nil), snap1.Keys...)
				snap3.Keys[0].RequestQuota = &KeyRequestQuotaSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 3,
					Rules:          []KeyRequestQuotaRule{ruleLife, ruleFirstShifted},
				}
				if err := store.Apply(snap3); err != nil {
					t.Fatalf("Apply rev=3 failed: %v", err)
				}

				// keyTemp: 2nd request succeeds (2/2), 3rd request MUST be blocked with [10:00, 11:00) window!
				if d := store.EvaluateRequest(newR1394SyncedJSONRequest(keyTemp, "127.0.0.1", []byte(`{}`), 2, nil, nil)); !d.Allowed {
					t.Fatalf("rev=3 keyTemp 2/2 failed: %+v", d)
				}
				if d := store.EvaluateRequest(newR1394SyncedJSONRequest(keyTemp, "127.0.0.1", []byte(`{}`), 2, nil, nil)); d.Allowed || d.StatusCode != http.StatusTooManyRequests {
					t.Fatalf("rev=3 keyTemp 3rd request expected 429 (preserved count 2/2), got %+v", d)
				}

				// keyPerm was reclaimed at rev 2, so it has a fresh 0/2 counter -> 2 requests Allowed!
				for i := range 2 {
					if d := store.EvaluateRequest(newR1394SyncedJSONRequest(keyPerm, "127.0.0.1", []byte(`{}`), 2, nil, nil)); !d.Allowed {
						t.Fatalf("reclaimed keyPerm request %d failed: %+v", i+1, d)
					}
				}
				if d := store.EvaluateRequest(newR1394SyncedJSONRequest(keyPerm, "127.0.0.1", []byte(`{}`), 2, nil, nil)); d.Allowed || d.StatusCode != http.StatusTooManyRequests {
					t.Fatalf("keyPerm 3rd request expected 429, got %+v", d)
				}
				_ = store.Close()
			})
		}
	})

	t.Run("SIGKILL_Preserves_TemporarilyDisabled_And_Reclaims_Revoked", func(t *testing.T) {
		t.Parallel()

		dir := filepath.Join(t.TempDir(), "durable-state")
		exe, err := os.Executable()
		if err != nil {
			t.Fatalf("os.Executable: %v", err)
		}
		cmd := exec.Command(exe, "-test.run=^TestR1394SubprocessHelper$")
		cmd.Env = append(os.Environ(),
			"CPAMP_R1394_SUBPROCESS_MODE=durable_retain_crash",
			"CPAMP_R1394_DIR="+dir,
		)
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatalf("StdoutPipe: %v", err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatalf("Start helper: %v", err)
		}
		br := bufio.NewReader(stdout)
		line, err := br.ReadString('\n')
		if err != nil || strings.TrimSpace(line) != "READY" {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			t.Fatalf("helper failed: line=%q err=%v", line, err)
		}
		_ = cmd.Process.Kill()
		_ = cmd.Wait()

		t1000 := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
		now := t1000.Add(55 * time.Minute)
		store := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		defer func() { _ = store.Close() }()

		// Rev 2: key-temp-paused temporarily paused/unbound & pool temporarily disabled (kept in DurableRetain),
		// key-perm-revoked permanently revoked (dropped from DurableRetain).
		if err := store.Apply(PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-sigkill-r139412",
			Generation:     "gen-1",
			RestoreEpoch:   1,
			Revision:       2,
			GeneratedAtMs:  now.UnixMilli(),
			ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
			DurableRetain: &PolicySnapshotDurableRetain{
				LiveKeyIDs:         []string{"key-temp-paused"},
				LivePolicyRuleKeys: []string{testPolicyID1 + ":" + testRuleID1, testPolicyID1 + ":" + testRuleID2},
				LivePoolRuleKeys:   []string{testPoolID1 + ":" + testRuleID3},
			},
			Keys: []PolicyKeyEntry{{
				KeyID:     "key-temp-paused",
				KeyDigest: HashAPIKey("sk-temp-paused"),
				Lifecycle: KeyLifecyclePaused,
			}},
		}); err != nil {
			t.Fatalf("post-SIGKILL Apply rev=2 failed: %v", err)
		}

		// Verify quota-state.json retained key-temp-paused (2 entries) + pool (1 entry) = 3, and reclaimed key-perm-revoked!
		if diag := store.Diagnostics(); diag.DurableEntryCount != 3 {
			t.Fatalf("DurableEntryCount = %d, want 3 (2 key-temp-paused + 1 pool)", diag.DurableEntryCount)
		}

		// Rev 3: unpause/rebind key-temp-paused + pool with shifted 09:55 anchor and re-introduce key-perm-revoked.
		t0955 := t1000.Add(-5 * time.Minute)
		if err := store.Apply(PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-sigkill-r139412",
			Generation:     "gen-1",
			RestoreEpoch:   1,
			Revision:       3,
			GeneratedAtMs:  now.Add(time.Second).UnixMilli(),
			ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
			DurableRetain: &PolicySnapshotDurableRetain{
				LiveKeyIDs:         []string{"key-temp-paused", "key-perm-revoked"},
				LivePolicyRuleKeys: []string{testPolicyID1 + ":" + testRuleID1, testPolicyID1 + ":" + testRuleID2, testPolicyID2 + ":" + testRuleID2},
				LivePoolRuleKeys:   []string{testPoolID1 + ":" + testRuleID3},
			},
			Pools: []PolicySnapshotSharedPool{{
				PoolID:       testPoolID1,
				PoolRevision: 3,
				RequestQuota: []KeyRequestQuotaRule{{
					RuleID:      testRuleID3,
					Enforcement: QuotaEnforcementHard,
					Durability:  QuotaDurabilityCrashDurable,
					Limit:       2,
					Window:      QuotaWindowSpec{Kind: QuotaWindowKindLifetime},
				}},
			}},
			Keys: []PolicyKeyEntry{
				{
					KeyID:     "key-temp-paused",
					KeyDigest: HashAPIKey("sk-temp-paused"),
					Lifecycle: KeyLifecycleActive,
					PoolIDs:   []string{testPoolID1},
					RequestQuota: &KeyRequestQuotaSpec{
						PolicyID:       testPolicyID1,
						PolicyRevision: 3,
						Rules: []KeyRequestQuotaRule{
							{RuleID: testRuleID1, Enforcement: QuotaEnforcementHard, Durability: QuotaDurabilityCrashDurable, Limit: 2, Window: QuotaWindowSpec{Kind: QuotaWindowKindLifetime}},
							{RuleID: testRuleID2, Enforcement: QuotaEnforcementHard, Durability: QuotaDurabilityCrashDurable, Limit: 2, FirstUseAnchorMs: t0955.UnixMilli(), Window: QuotaWindowSpec{Kind: QuotaWindowKindFirstUse, DurationMs: int64(time.Hour / time.Millisecond)}},
						},
					},
				},
				{
					KeyID:     "key-perm-revoked",
					KeyDigest: HashAPIKey("sk-perm-revoked"),
					Lifecycle: KeyLifecycleActive,
					RequestQuota: &KeyRequestQuotaSpec{
						PolicyID:       testPolicyID2,
						PolicyRevision: 3,
						Rules: []KeyRequestQuotaRule{{
							RuleID:      testRuleID2,
							Enforcement: QuotaEnforcementHard,
							Durability:  QuotaDurabilityCrashDurable,
							Limit:       2,
							Window:      QuotaWindowSpec{Kind: QuotaWindowKindLifetime},
						}},
					},
				},
			},
		}); err != nil {
			t.Fatalf("post-SIGKILL Apply rev=3 failed: %v", err)
		}
		if d := store.EvaluateRequest(newR1394SyncedJSONRequest("sk-temp-paused", "127.0.0.1", []byte(`{}`), 2, nil, nil)); !d.Allowed {
			t.Fatalf("post-SIGKILL key-temp-paused 2/2 failed: %+v", d)
		}
		if d := store.EvaluateRequest(newR1394SyncedJSONRequest("sk-temp-paused", "127.0.0.1", []byte(`{}`), 2, nil, nil)); d.Allowed || d.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("post-SIGKILL key-temp-paused 3rd request expected 429, got %+v", d)
		}
		for i := range 2 {
			if d := store.EvaluateRequest(newR1394SyncedJSONRequest("sk-perm-revoked", "127.0.0.1", []byte(`{}`), 2, nil, nil)); !d.Allowed {
				t.Fatalf("post-SIGKILL reclaimed key-perm-revoked %d failed: %+v", i+1, d)
			}
		}
		if d := store.EvaluateRequest(newR1394SyncedJSONRequest("sk-perm-revoked", "127.0.0.1", []byte(`{}`), 2, nil, nil)); d.Allowed || d.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("post-SIGKILL reclaimed key-perm-revoked 3rd request expected 429, got %+v", d)
		}
	})

	t.Run("ChurnReclamationShrinksDurableStateBytes", func(t *testing.T) {
		t.Parallel()

		now := time.UnixMilli(1_700_650_000_000)
		dir := filepath.Join(t.TempDir(), "durable-state")
		store := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		defer func() { _ = store.Close() }()

		const totalKeys = 30
		var keys []PolicyKeyEntry
		var liveKeys []string
		var liveRules []string
		for i := range totalKeys {
			kid := fmt.Sprintf("churn-key-%02d", i)
			sec := fmt.Sprintf("sk-churn-%02d", i)
			liveKeys = append(liveKeys, kid)
			rid := fmt.Sprintf("%032x", i+1)
			liveRules = append(liveRules, testPolicyID1+":"+rid)
			keys = append(keys, PolicyKeyEntry{
				KeyID:     kid,
				KeyDigest: HashAPIKey(sec),
				Lifecycle: KeyLifecycleActive,
				RequestQuota: &KeyRequestQuotaSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					Rules: []KeyRequestQuotaRule{{
						RuleID:           rid,
						Enforcement:      QuotaEnforcementHard,
						Durability:       QuotaDurabilityCrashDurable,
						Limit:            5,
						FirstUseAnchorMs: now.UnixMilli(),
						Window:           QuotaWindowSpec{Kind: QuotaWindowKindFirstUse, DurationMs: int64(time.Hour / time.Millisecond)},
					}},
				},
			})
		}

		if err := store.Apply(PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-churn",
			Generation:     "gen-1",
			RestoreEpoch:   1,
			Revision:       1,
			GeneratedAtMs:  now.UnixMilli(),
			ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
			DurableRetain: &PolicySnapshotDurableRetain{
				LiveKeyIDs:         liveKeys,
				LivePolicyRuleKeys: liveRules,
			},
			Keys: keys,
		}); err != nil {
			t.Fatalf("Apply rev=1 failed: %v", err)
		}
		for i := range totalKeys {
			d := store.EvaluateRequest(newR1394SyncedJSONRequest(fmt.Sprintf("sk-churn-%02d", i), "127.0.0.1", []byte(`{}`), 2, nil, nil))
			if !d.Allowed {
				t.Fatalf("churn admit %d failed: %+v", i, d)
			}
		}

		bytesBefore := store.Diagnostics().DurableStateBytes
		entriesBefore := store.Diagnostics().DurableEntryCount
		if entriesBefore != totalKeys || bytesBefore <= 0 {
			t.Fatalf("before reclaim: entries=%d bytes=%d", entriesBefore, bytesBefore)
		}

		// Permanently delete 28 keys/rules, keeping only 2.
		if err := store.Apply(PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-churn",
			Generation:     "gen-1",
			RestoreEpoch:   1,
			Revision:       2,
			GeneratedAtMs:  now.Add(time.Second).UnixMilli(),
			ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
			DurableRetain: &PolicySnapshotDurableRetain{
				LiveKeyIDs:         liveKeys[:2],
				LivePolicyRuleKeys: liveRules[:2],
			},
			Keys: keys[:2],
		}); err != nil {
			t.Fatalf("Apply rev=2 failed: %v", err)
		}

		diagAfter := store.Diagnostics()
		if diagAfter.DurableEntryCount != 2 {
			t.Fatalf("after reclaim entries = %d, want 2", diagAfter.DurableEntryCount)
		}
		if diagAfter.DurableStateBytes >= bytesBefore {
			t.Fatalf("DurableStateBytes did not shrink: before=%d after=%d", bytesBefore, diagAfter.DurableStateBytes)
		}
	})

	t.Run("FaultAndPendingSyncGuardsNeverPruneCounters", func(t *testing.T) {
		t.Parallel()

		now := time.UnixMilli(1_700_660_000_000)

		// Case 1: pendingRevisionSync catches up without DurableRetain pruning.
		t.Run("pendingRevisionSync", func(t *testing.T) {
			t.Parallel()

			dir := filepath.Join(t.TempDir(), "durable-state")
			key := "sk-r139412-guard-sync"
			store1 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
			snap1 := PolicySnapshot{
				SchemaVersion:  PolicySnapshotSchemaVersion,
				InstallationID: "inst-guard",
				Generation:     "gen-1",
				RestoreEpoch:   1,
				Revision:       1,
				GeneratedAtMs:  now.UnixMilli(),
				ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
				DurableRetain: &PolicySnapshotDurableRetain{
					LiveKeyIDs:         []string{"key-guard"},
					LivePolicyRuleKeys: []string{testPolicyID1 + ":" + testRuleID1},
				},
				Keys: []PolicyKeyEntry{{
					KeyID:     "key-guard",
					KeyDigest: HashAPIKey(key),
					Lifecycle: KeyLifecycleActive,
					RequestQuota: &KeyRequestQuotaSpec{
						PolicyID:       testPolicyID1,
						PolicyRevision: 1,
						Rules: []KeyRequestQuotaRule{{
							RuleID:      testRuleID1,
							Enforcement: QuotaEnforcementHard,
							Durability:  QuotaDurabilityCrashDurable,
							Limit:       2,
							Window:      QuotaWindowSpec{Kind: QuotaWindowKindLifetime},
						}},
					},
				}},
			}
			if err := store1.Apply(snap1); err != nil {
				t.Fatalf("store1 Apply rev=1 failed: %v", err)
			}
			if d := store1.EvaluateRequest(newR1394SyncedJSONRequest(key, "127.0.0.1", []byte(`{}`), 2, nil, nil)); !d.Allowed {
				t.Fatalf("store1 admit failed: %+v", d)
			}
			// Inject crash between policy-meta.json (rev=2) and quota-state.json (still rev=1).
			store1.durableState.afterMetaRenameBeforeStateRename = func() error {
				return errors.New("simulated crash before state rename")
			}
			snap2 := snap1
			snap2.Revision = 2
			snap2.GeneratedAtMs = now.Add(time.Second).UnixMilli()
			if err := store1.Apply(snap2); err == nil {
				t.Fatal("expected injected crash on rev=2 Apply")
			}
			_ = store1.Close()

			// Reopen -> pendingRevisionSync == true!
			store2 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
			defer func() { _ = store2.Close() }()
			if !store2.durableState.pendingRevisionSync {
				t.Fatal("expected pendingRevisionSync=true on reopen")
			}
			// Apply rev=2 with empty DurableRetain: pendingRevisionSync MUST NOT prune durable entries!
			snapCatchup := PolicySnapshot{
				SchemaVersion:  PolicySnapshotSchemaVersion,
				InstallationID: "inst-guard",
				Generation:     "gen-1",
				RestoreEpoch:   1,
				Revision:       2,
				GeneratedAtMs:  now.Add(2 * time.Second).UnixMilli(),
				ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
				DurableRetain:  &PolicySnapshotDurableRetain{},
				Keys:           []PolicyKeyEntry{},
			}
			if err := store2.Apply(snapCatchup); err != nil {
				t.Fatalf("catchup Apply rev=2 failed: %v", err)
			}
			if got := store2.Diagnostics().DurableEntryCount; got != 1 {
				t.Fatalf("pendingRevisionSync pruned DurableEntryCount = %d, want 1", got)
			}
		})

		// Case 2: rollbackLatchedEpoch never prunes durable or runtime entries.
		t.Run("rollbackLatchedEpoch", func(t *testing.T) {
			t.Parallel()

			dir := filepath.Join(t.TempDir(), "durable-state")
			key := "sk-r139412-guard-rb"
			store := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
			defer func() { _ = store.Close() }()

			snap2 := PolicySnapshot{
				SchemaVersion:  PolicySnapshotSchemaVersion,
				InstallationID: "inst-guard-rb",
				Generation:     "gen-1",
				RestoreEpoch:   1,
				Revision:       2,
				GeneratedAtMs:  now.UnixMilli(),
				ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
				DurableRetain: &PolicySnapshotDurableRetain{
					LiveKeyIDs:         []string{"key-rb"},
					LivePolicyRuleKeys: []string{testPolicyID1 + ":" + testRuleID1, testPolicyID1 + ":" + testRuleID2},
				},
				Keys: []PolicyKeyEntry{{
					KeyID:     "key-rb",
					KeyDigest: HashAPIKey(key),
					Lifecycle: KeyLifecycleActive,
					RequestQuota: &KeyRequestQuotaSpec{
						PolicyID:       testPolicyID1,
						PolicyRevision: 2,
						Rules: []KeyRequestQuotaRule{
							{RuleID: testRuleID1, Enforcement: QuotaEnforcementHard, Durability: QuotaDurabilityCrashDurable, Limit: 2, Window: QuotaWindowSpec{Kind: QuotaWindowKindLifetime}},
							{RuleID: testRuleID2, Enforcement: QuotaEnforcementHard, Durability: QuotaDurabilityRuntimeLocal, Limit: 2, Window: QuotaWindowSpec{Kind: QuotaWindowKindLifetime}},
						},
					},
				}},
			}
			if err := store.Apply(snap2); err != nil {
				t.Fatalf("Apply rev=2 failed: %v", err)
			}
			if d := store.EvaluateRequest(newR1394SyncedJSONRequest(key, "127.0.0.1", []byte(`{}`), 2, nil, nil)); !d.Allowed {
				t.Fatalf("admit failed: %+v", d)
			}

			// Trigger rollback fault by submitting rev=1.
			snapRegress := snap2
			snapRegress.Revision = 1
			if err := store.Apply(snapRegress); err == nil {
				t.Fatal("expected rollback error on rev=1")
			}

			// Submit rev=3 with empty DurableRetain under latched rollback: MUST NOT prune either store!
			snap3 := PolicySnapshot{
				SchemaVersion:  PolicySnapshotSchemaVersion,
				InstallationID: "inst-guard-rb",
				Generation:     "gen-1",
				RestoreEpoch:   1,
				Revision:       3,
				GeneratedAtMs:  now.Add(time.Second).UnixMilli(),
				ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
				DurableRetain:  &PolicySnapshotDurableRetain{},
				Keys:           []PolicyKeyEntry{},
			}
			if err := store.Apply(snap3); err != nil {
				t.Fatalf("Apply rev=3 failed: %v", err)
			}
			if got := store.Diagnostics().DurableEntryCount; got != 1 {
				t.Fatalf("rollbackLatchedEpoch pruned DurableEntryCount = %d, want 1", got)
			}
		})

		// Case 3: Legacy snapshots omitting DurableRetain preserve durable entries conservatively.
		t.Run("NilDurableRetainConservative", func(t *testing.T) {
			t.Parallel()

			dir := filepath.Join(t.TempDir(), "durable-state")
			key := "sk-r139412-nil"
			store := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
			defer func() { _ = store.Close() }()

			snap1 := PolicySnapshot{
				SchemaVersion:  PolicySnapshotSchemaVersion,
				InstallationID: "inst-nil-retain",
				Generation:     "gen-1",
				RestoreEpoch:   1,
				Revision:       1,
				GeneratedAtMs:  now.UnixMilli(),
				ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
				Keys: []PolicyKeyEntry{{
					KeyID:     "key-nil",
					KeyDigest: HashAPIKey(key),
					Lifecycle: KeyLifecycleActive,
					RequestQuota: &KeyRequestQuotaSpec{
						PolicyID:       testPolicyID1,
						PolicyRevision: 1,
						Rules: []KeyRequestQuotaRule{{
							RuleID:      testRuleID1,
							Enforcement: QuotaEnforcementHard,
							Durability:  QuotaDurabilityCrashDurable,
							Limit:       2,
							Window:      QuotaWindowSpec{Kind: QuotaWindowKindLifetime},
						}},
					},
				}},
			}
			if err := store.Apply(snap1); err != nil {
				t.Fatalf("Apply rev=1 failed: %v", err)
			}
			if d := store.EvaluateRequest(newR1394SyncedJSONRequest(key, "127.0.0.1", []byte(`{}`), 2, nil, nil)); !d.Allowed {
				t.Fatalf("admit failed: %+v", d)
			}
			snap2 := PolicySnapshot{
				SchemaVersion:  PolicySnapshotSchemaVersion,
				InstallationID: "inst-nil-retain",
				Generation:     "gen-1",
				RestoreEpoch:   1,
				Revision:       2,
				GeneratedAtMs:  now.Add(time.Second).UnixMilli(),
				ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
				DurableRetain:  nil,
				Keys:           []PolicyKeyEntry{},
			}
			if err := store.Apply(snap2); err != nil {
				t.Fatalf("Apply rev=2 failed: %v", err)
			}
			if got := store.Diagnostics().DurableEntryCount; got != 1 {
				t.Fatalf("nil DurableRetain pruned entries = %d, want 1", got)
			}
		})

		// Case 4: initFailed + persistUncertain + ledgerCorrupt never prune durable entries.
		t.Run("initFailed_and_ledgerCorrupt", func(t *testing.T) {
			t.Parallel()

			dir := filepath.Join(t.TempDir(), "durable-state")
			key := "sk-r139412-corrupt"
			store1 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
			snap1 := PolicySnapshot{
				SchemaVersion:  PolicySnapshotSchemaVersion,
				InstallationID: "inst-corrupt",
				Generation:     "gen-1",
				RestoreEpoch:   1,
				Revision:       1,
				GeneratedAtMs:  now.UnixMilli(),
				ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
				DurableRetain: &PolicySnapshotDurableRetain{
					LiveKeyIDs:         []string{"key-c"},
					LivePolicyRuleKeys: []string{testPolicyID1 + ":" + testRuleID1},
				},
				Keys: []PolicyKeyEntry{{
					KeyID:     "key-c",
					KeyDigest: HashAPIKey(key),
					Lifecycle: KeyLifecycleActive,
					RequestQuota: &KeyRequestQuotaSpec{
						PolicyID:       testPolicyID1,
						PolicyRevision: 1,
						Rules: []KeyRequestQuotaRule{{
							RuleID:      testRuleID1,
							Enforcement: QuotaEnforcementHard,
							Durability:  QuotaDurabilityCrashDurable,
							Limit:       2,
							Window:      QuotaWindowSpec{Kind: QuotaWindowKindLifetime},
						}},
					},
				}},
			}
			if err := store1.Apply(snap1); err != nil {
				t.Fatalf("Apply rev=1 failed: %v", err)
			}
			if d := store1.EvaluateRequest(newR1394SyncedJSONRequest(key, "127.0.0.1", []byte(`{}`), 2, nil, nil)); !d.Allowed {
				t.Fatalf("admit failed: %+v", d)
			}
			// Inject post-rename dir sync error -> initFailed=true, persistUncertain=true!
			store1.durableState.afterStateRenameBeforeDirSync = func() error {
				return errors.New("simulated post-rename dir sync failure")
			}
			snap2 := snap1
			snap2.Revision = 2
			snap2.GeneratedAtMs = now.Add(time.Second).UnixMilli()
			if err := store1.Apply(snap2); err == nil {
				t.Fatal("expected post-rename error on rev=2")
			}
			store1.durableState.afterStateRenameBeforeDirSync = nil

			// Now Apply rev=3 with empty DurableRetain while initFailed=true -> MUST NOT prune!
			snap3 := PolicySnapshot{
				SchemaVersion:  PolicySnapshotSchemaVersion,
				InstallationID: "inst-corrupt",
				Generation:     "gen-1",
				RestoreEpoch:   1,
				Revision:       3,
				GeneratedAtMs:  now.Add(2 * time.Second).UnixMilli(),
				ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
				DurableRetain:  &PolicySnapshotDurableRetain{},
				Keys:           []PolicyKeyEntry{},
			}
			if err := store1.Apply(snap3); err != nil {
				t.Fatalf("Apply rev=3 under initFailed failed: %v", err)
			}
			if got := store1.Diagnostics().DurableEntryCount; got != 1 {
				t.Fatalf("initFailed pruned DurableEntryCount = %d, want 1", got)
			}

			// Corrupt quota-state.json on disk, reopen -> ledgerCorrupt=true, initFailed=true.
			_ = store1.Close()
			if err := os.WriteFile(filepath.Join(dir, durableQuotaStateFileName), []byte("{corrupt"), 0o600); err != nil {
				t.Fatalf("corrupt file: %v", err)
			}
			store2 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
			defer func() { _ = store2.Close() }()
			if err := store2.Apply(snap3); err != nil {
				t.Fatalf("Apply under ledgerCorrupt failed: %v", err)
			}
			rawOnDisk, err := os.ReadFile(filepath.Join(dir, durableQuotaStateFileName))
			if err != nil {
				t.Fatalf("ReadFile: %v", err)
			}
			if string(rawOnDisk) != "{corrupt" {
				t.Fatalf("ledgerCorrupt overwrote quota-state.json: %q", string(rawOnDisk))
			}
			// Verified corrupt file remained untouched on disk.
		})
	})

	t.Run("NilDurableRetain_Preserves_RuntimeLocal_LifetimeAndFirstUse_WhilePruningFixed", func(t *testing.T) {
		t.Parallel()

		t1000 := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
		t0955 := t1000.Add(-5 * time.Minute)
		t1055 := t1000.Add(55 * time.Minute)
		var mu sync.Mutex
		cur := t1000
		clock := func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return cur
		}

		store := NewPolicyStore(nil, WithPolicyClock(clock), WithPolicyFailClosedOnUnknown(true))
		defer func() { _ = store.Close() }()

		keyTemp := "sk-r139412-nil-runtime"
		const (
			fixedRuleID    = "11111111111111111111111111111114"
			poolLifeRuleID = "11111111111111111111111111111115"
			poolFirstRule  = "11111111111111111111111111111116"
		)

		buildRules := func(anchor time.Time, firstDur time.Duration, withFixed bool) ([]KeyRequestQuotaRule, []KeyRequestQuotaRule) {
			keyRules := []KeyRequestQuotaRule{
				{
					RuleID:      testRuleID1,
					Enforcement: QuotaEnforcementHard,
					Durability:  QuotaDurabilityRuntimeLocal,
					Limit:       5,
					Window:      QuotaWindowSpec{Kind: QuotaWindowKindLifetime},
				},
				{
					RuleID:           testRuleID2,
					Enforcement:      QuotaEnforcementHard,
					Durability:       QuotaDurabilityRuntimeLocal,
					Limit:            2,
					FirstUseAnchorMs: anchor.UnixMilli(),
					Window:           QuotaWindowSpec{Kind: QuotaWindowKindFirstUse, DurationMs: int64(firstDur / time.Millisecond)},
				},
			}
			if withFixed {
				keyRules = append(keyRules, KeyRequestQuotaRule{
					RuleID:      fixedRuleID,
					Enforcement: QuotaEnforcementHard,
					Durability:  QuotaDurabilityRuntimeLocal,
					Limit:       2,
					Window:      QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: int64(time.Hour / time.Millisecond), AnchorMs: t1000.UnixMilli()},
				})
			}
			poolRules := []KeyRequestQuotaRule{
				{
					RuleID:      poolLifeRuleID,
					Enforcement: QuotaEnforcementHard,
					Durability:  QuotaDurabilityRuntimeLocal,
					Limit:       5,
					Window:      QuotaWindowSpec{Kind: QuotaWindowKindLifetime},
				},
				{
					RuleID:           poolFirstRule,
					Enforcement:      QuotaEnforcementHard,
					Durability:       QuotaDurabilityRuntimeLocal,
					Limit:            2,
					FirstUseAnchorMs: anchor.UnixMilli(),
					Window:           QuotaWindowSpec{Kind: QuotaWindowKindFirstUse, DurationMs: int64(firstDur / time.Millisecond)},
				},
			}
			return keyRules, poolRules
		}

		keyRules1, poolRules1 := buildRules(t1000, time.Hour, true)
		snap1 := PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersionV2,
			InstallationID: "inst-r139412-nil-rt",
			Generation:     "gen-1",
			RestoreEpoch:   1,
			Revision:       1,
			GeneratedAtMs:  t1000.UnixMilli(),
			ExpiresAtMs:    t1000.Add(5 * time.Minute).UnixMilli(),
			DurableRetain:  nil,
			Pools: []PolicySnapshotSharedPool{{
				PoolID:       testPoolID1,
				PoolRevision: 1,
				RequestQuota: poolRules1,
			}},
			Keys: []PolicyKeyEntry{{
				KeyID:     "key-nil-rt",
				KeyDigest: HashAPIKey(keyTemp),
				Lifecycle: KeyLifecycleActive,
				PoolIDs:   []string{testPoolID1},
				RequestQuota: &KeyRequestQuotaSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					Rules:          keyRules1,
				},
			}},
		}
		if err := store.Apply(snap1); err != nil {
			t.Fatalf("Apply rev=1 failed: %v", err)
		}
		if d := store.EvaluateRequest(newR1394SyncedJSONRequest(keyTemp, "127.0.0.1", []byte(`{}`), 2, nil, nil)); !d.Allowed {
			t.Fatalf("rev=1 admit failed: %+v", d)
		}

		// Rev 2 (DurableRetain == nil): pause keyTemp, unbind its policy & pool, and omit pool completely (len(keepRuntime) == 0).
		snap2 := PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersionV2,
			InstallationID: "inst-r139412-nil-rt",
			Generation:     "gen-1",
			RestoreEpoch:   1,
			Revision:       2,
			GeneratedAtMs:  t1000.Add(time.Minute).UnixMilli(),
			ExpiresAtMs:    t1000.Add(5 * time.Minute).UnixMilli(),
			DurableRetain:  nil,
			Keys: []PolicyKeyEntry{{
				KeyID:     "key-nil-rt",
				KeyDigest: HashAPIKey(keyTemp),
				Lifecycle: KeyLifecyclePaused,
			}},
		}
		if err := store.Apply(snap2); err != nil {
			t.Fatalf("Apply rev=2 failed: %v", err)
		}

		// Verify fixed rule was pruned while lifetime & first_use counters/anchors survived across both key & pool!
		keyShard := store.runtimeQuota.shardForScope(QuotaScopeTypeKey, "key-nil-rt")
		keyShard.mu.Lock()
		_, hasFixed := keyShard.entries[quotaCounterKey{scopeType: QuotaScopeTypeKey, scopeID: "key-nil-rt", policyID: testPolicyID1, ruleID: fixedRuleID}]
		lifeSt := keyShard.entries[quotaCounterKey{scopeType: QuotaScopeTypeKey, scopeID: "key-nil-rt", policyID: testPolicyID1, ruleID: testRuleID1}]
		firstSt := keyShard.entries[quotaCounterKey{scopeType: QuotaScopeTypeKey, scopeID: "key-nil-rt", policyID: testPolicyID1, ruleID: testRuleID2}]
		keyShard.mu.Unlock()
		if hasFixed {
			t.Fatal("expected runtime_local fixed entry to be pruned when omitted under DurableRetain == nil")
		}
		if lifeSt == nil || lifeSt.count != 1 {
			t.Fatalf("expected runtime_local lifetime count=1 preserved, got %+v", lifeSt)
		}
		if firstSt == nil || firstSt.count != 1 || firstSt.firstUseAnchorMs != t1000.UnixMilli() {
			t.Fatalf("expected runtime_local first_use count=1 anchor=%d preserved, got %+v", t1000.UnixMilli(), firstSt)
		}

		poolShard := store.runtimeQuota.shardForScope(QuotaScopeTypePool, testPoolID1)
		poolShard.mu.Lock()
		poolLifeSt := poolShard.entries[quotaCounterKey{scopeType: QuotaScopeTypePool, scopeID: testPoolID1, policyID: testPoolID1, ruleID: poolLifeRuleID}]
		poolFirstSt := poolShard.entries[quotaCounterKey{scopeType: QuotaScopeTypePool, scopeID: testPoolID1, policyID: testPoolID1, ruleID: poolFirstRule}]
		poolShard.mu.Unlock()
		if poolLifeSt == nil || poolLifeSt.count != 1 {
			t.Fatalf("expected pool runtime_local lifetime count=1 preserved, got %+v", poolLifeSt)
		}
		if poolFirstSt == nil || poolFirstSt.count != 1 || poolFirstSt.firstUseAnchorMs != t1000.UnixMilli() {
			t.Fatalf("expected pool runtime_local first_use count=1 anchor=%d preserved, got %+v", t1000.UnixMilli(), poolFirstSt)
		}

		// Rev 3 (DurableRetain == nil) at 10:55 with earlier FirstUseAnchorMs=09:55:
		// 2nd request succeeds (2/2), 3rd request hits 429 on key first_use with immutable [10:00, 11:00) window!
		mu.Lock()
		cur = t1055
		mu.Unlock()
		keyRules3, poolRules3 := buildRules(t0955, time.Hour, false)
		snap3 := snap1
		snap3.Revision = 3
		snap3.GeneratedAtMs = t1055.UnixMilli()
		snap3.ExpiresAtMs = t1055.Add(5 * time.Minute).UnixMilli()
		snap3.Pools = []PolicySnapshotSharedPool{{
			PoolID:       testPoolID1,
			PoolRevision: 3,
			RequestQuota: poolRules3,
		}}
		snap3.Keys = []PolicyKeyEntry{{
			KeyID:     "key-nil-rt",
			KeyDigest: HashAPIKey(keyTemp),
			Lifecycle: KeyLifecycleActive,
			PoolIDs:   []string{testPoolID1},
			RequestQuota: &KeyRequestQuotaSpec{
				PolicyID:       testPolicyID1,
				PolicyRevision: 3,
				Rules:          keyRules3,
			},
		}}
		if err := store.Apply(snap3); err != nil {
			t.Fatalf("Apply rev=3 failed: %v", err)
		}
		if d := store.EvaluateRequest(newR1394SyncedJSONRequest(keyTemp, "127.0.0.1", []byte(`{}`), 2, nil, nil)); !d.Allowed {
			t.Fatalf("rev=3 2/2 request failed: %+v", d)
		}
		dBlocked := store.EvaluateRequest(newR1394SyncedJSONRequest(keyTemp, "127.0.0.1", []byte(`{}`), 2, nil, nil))
		if dBlocked.Allowed || dBlocked.StatusCode != http.StatusTooManyRequests || dBlocked.RuleID != testRuleID2 ||
			dBlocked.WindowStartMs != t1000.UnixMilli() || dBlocked.WindowEndMs != t1000.Add(time.Hour).UnixMilli() {
			t.Fatalf("rev=3 3rd request = %+v, want 429 rule=%s window=[%d,%d)", dBlocked, testRuleID2, t1000.UnixMilli(), t1000.Add(time.Hour).UnixMilli())
		}

		// Rev 4 (DurableRetain == nil): unbind keyFirst so poolFirst is observable -> still at 2/2 with [10:00, 11:00)!
		snap4 := snap3
		snap4.Revision = 4
		snap4.GeneratedAtMs = t1055.Add(time.Second).UnixMilli()
		snap4.Keys = []PolicyKeyEntry{{
			KeyID:     "key-nil-rt",
			KeyDigest: HashAPIKey(keyTemp),
			Lifecycle: KeyLifecycleActive,
			PoolIDs:   []string{testPoolID1},
			RequestQuota: &KeyRequestQuotaSpec{
				PolicyID:       testPolicyID1,
				PolicyRevision: 4,
				Rules:          []KeyRequestQuotaRule{keyRules3[0]},
			},
		}}
		if err := store.Apply(snap4); err != nil {
			t.Fatalf("Apply rev=4 failed: %v", err)
		}
		dPoolBlocked := store.EvaluateRequest(newR1394SyncedJSONRequest(keyTemp, "127.0.0.1", []byte(`{}`), 2, nil, nil))
		if dPoolBlocked.Allowed || dPoolBlocked.StatusCode != http.StatusTooManyRequests || dPoolBlocked.PoolID != testPoolID1 ||
			dPoolBlocked.RuleID != poolFirstRule || dPoolBlocked.WindowStartMs != t1000.UnixMilli() || dPoolBlocked.WindowEndMs != t1000.Add(time.Hour).UnixMilli() {
			t.Fatalf("rev=4 pool first_use = %+v, want 429 pool=%s rule=%s window=[%d,%d)", dPoolBlocked, testPoolID1, poolFirstRule, t1000.UnixMilli(), t1000.Add(time.Hour).UnixMilli())
		}

		// Rev 5 (DurableRetain == nil): changing windowHash (DurationMs 1h -> 2h) on active keepRuntime entry resets it cleanly.
		_, poolRules5 := buildRules(t1055, 2*time.Hour, false)
		snap5 := snap4
		snap5.Revision = 5
		snap5.GeneratedAtMs = t1055.Add(2 * time.Second).UnixMilli()
		snap5.Pools = []PolicySnapshotSharedPool{{
			PoolID:       testPoolID1,
			PoolRevision: 5,
			RequestQuota: poolRules5,
		}}
		if err := store.Apply(snap5); err != nil {
			t.Fatalf("Apply rev=5 failed: %v", err)
		}
		if d := store.EvaluateRequest(newR1394SyncedJSONRequest(keyTemp, "127.0.0.1", []byte(`{}`), 2, nil, nil)); !d.Allowed {
			t.Fatalf("rev=5 after windowHash change expected Allowed, got %+v", d)
		}
	})

	t.Run("UnsafeAllowRetainPruneFalse_NeverPrunes_RuntimeLocal", func(t *testing.T) {
		t.Parallel()

		t.Run("rollbackLatchedEpoch_NilDurableRetain", func(t *testing.T) {
			t.Parallel()

			t1000 := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
			var mu sync.Mutex
			cur := t1000
			clock := func() time.Time {
				mu.Lock()
				defer mu.Unlock()
				return cur
			}
			dir := filepath.Join(t.TempDir(), "durable-state")
			key := "sk-r139412-unsafe-rb-nil"
			store := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(clock), WithPolicyFailClosedOnUnknown(true))
			defer func() { _ = store.Close() }()

			const fixedRuleID = "22222222222222222222222222222224"
			rtRules := func(anchor time.Time) []KeyRequestQuotaRule {
				return []KeyRequestQuotaRule{
					{RuleID: fixedRuleID, Enforcement: QuotaEnforcementHard, Durability: QuotaDurabilityRuntimeLocal, Limit: 2, Window: QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: int64(time.Hour / time.Millisecond), AnchorMs: t1000.UnixMilli()}},
					{RuleID: testRuleID2, Enforcement: QuotaEnforcementHard, Durability: QuotaDurabilityRuntimeLocal, Limit: 5, Window: QuotaWindowSpec{Kind: QuotaWindowKindLifetime}},
					{RuleID: testRuleID3, Enforcement: QuotaEnforcementHard, Durability: QuotaDurabilityRuntimeLocal, Limit: 3, FirstUseAnchorMs: anchor.UnixMilli(), Window: QuotaWindowSpec{Kind: QuotaWindowKindFirstUse, DurationMs: int64(time.Hour / time.Millisecond)}},
				}
			}
			allRules := append([]KeyRequestQuotaRule{{
				RuleID: testRuleID1, Enforcement: QuotaEnforcementHard, Durability: QuotaDurabilityCrashDurable, Limit: 2, Window: QuotaWindowSpec{Kind: QuotaWindowKindLifetime},
			}}, rtRules(t1000)...)

			snap2 := PolicySnapshot{
				SchemaVersion:  PolicySnapshotSchemaVersion,
				InstallationID: "inst-unsafe-rb-nil",
				Generation:     "gen-1",
				RestoreEpoch:   1,
				Revision:       2,
				GeneratedAtMs:  t1000.UnixMilli(),
				ExpiresAtMs:    t1000.Add(5 * time.Minute).UnixMilli(),
				DurableRetain:  nil,
				Keys: []PolicyKeyEntry{{
					KeyID:     "key-rb-nil",
					KeyDigest: HashAPIKey(key),
					Lifecycle: KeyLifecycleActive,
					RequestQuota: &KeyRequestQuotaSpec{
						PolicyID:       testPolicyID1,
						PolicyRevision: 2,
						Rules:          allRules,
					},
				}},
			}
			if err := store.Apply(snap2); err != nil {
				t.Fatalf("Apply rev=2 failed: %v", err)
			}
			if d := store.EvaluateRequest(newR1394SyncedJSONRequest(key, "127.0.0.1", []byte(`{}`), 2, nil, nil)); !d.Allowed {
				t.Fatalf("rev=2 admit failed: %+v", d)
			}

			// Trigger rollback latch (rev=2 -> rev=1).
			snapRegress := snap2
			snapRegress.Revision = 1
			if err := store.Apply(snapRegress); err == nil {
				t.Fatal("expected rollback error on rev=1")
			}

			// Apply rev=3 with empty Keys and DurableRetain == nil: allowRetainPrune == false MUST NOT prune even fixed!
			snap3 := PolicySnapshot{
				SchemaVersion:  PolicySnapshotSchemaVersion,
				InstallationID: "inst-unsafe-rb-nil",
				Generation:     "gen-1",
				RestoreEpoch:   1,
				Revision:       3,
				GeneratedAtMs:  t1000.Add(time.Second).UnixMilli(),
				ExpiresAtMs:    t1000.Add(5 * time.Minute).UnixMilli(),
				DurableRetain:  nil,
				Keys:           []PolicyKeyEntry{},
			}
			if err := store.Apply(snap3); err != nil {
				t.Fatalf("Apply rev=3 under rollback latch failed: %v", err)
			}
			if got := store.Diagnostics().DurableEntryCount; got != 1 {
				t.Fatalf("DurableEntryCount = %d, want 1", got)
			}

			shard := store.runtimeQuota.shardForScope(QuotaScopeTypeKey, "key-rb-nil")
			shard.mu.Lock()
			fixSt := shard.entries[quotaCounterKey{scopeType: QuotaScopeTypeKey, scopeID: "key-rb-nil", policyID: testPolicyID1, ruleID: fixedRuleID}]
			lifeSt := shard.entries[quotaCounterKey{scopeType: QuotaScopeTypeKey, scopeID: "key-rb-nil", policyID: testPolicyID1, ruleID: testRuleID2}]
			firstSt := shard.entries[quotaCounterKey{scopeType: QuotaScopeTypeKey, scopeID: "key-rb-nil", policyID: testPolicyID1, ruleID: testRuleID3}]
			shard.mu.Unlock()
			if fixSt == nil || fixSt.count != 1 {
				t.Fatalf("rollbackLatchedEpoch pruned runtime_local fixed counter: %+v", fixSt)
			}
			if lifeSt == nil || lifeSt.count != 1 {
				t.Fatalf("rollbackLatchedEpoch pruned runtime_local lifetime counter: %+v", lifeSt)
			}
			if firstSt == nil || firstSt.count != 1 || firstSt.firstUseAnchorMs != t1000.UnixMilli() {
				t.Fatalf("rollbackLatchedEpoch pruned runtime_local first_use counter/anchor: %+v", firstSt)
			}

			// Restore runtime_local rules at rev=4 (still same epoch with rollback latched):
			// Under global rollback latch (P2-3), requests fail closed with 503 durable_quota_state_unavailable
			// while all unpruned runtime_local counters remain intact in memory.
			mu.Lock()
			cur = t1000.Add(30 * time.Minute)
			mu.Unlock()
			snap4 := PolicySnapshot{
				SchemaVersion:  PolicySnapshotSchemaVersion,
				InstallationID: "inst-unsafe-rb-nil",
				Generation:     "gen-1",
				RestoreEpoch:   1,
				Revision:       4,
				GeneratedAtMs:  cur.UnixMilli(),
				ExpiresAtMs:    cur.Add(5 * time.Minute).UnixMilli(),
				DurableRetain:  nil,
				Keys: []PolicyKeyEntry{{
					KeyID:     "key-rb-nil",
					KeyDigest: HashAPIKey(key),
					Lifecycle: KeyLifecycleActive,
					RequestQuota: &KeyRequestQuotaSpec{
						PolicyID:       testPolicyID1,
						PolicyRevision: 4,
						Rules:          rtRules(t1000.Add(-5 * time.Minute)),
					},
				}},
			}
			if err := store.Apply(snap4); err != nil {
				t.Fatalf("Apply rev=4 failed: %v", err)
			}
			if d := store.EvaluateRequest(newR1394SyncedJSONRequest(key, "127.0.0.1", []byte(`{}`), 2, nil, nil)); d.Allowed || d.StatusCode != http.StatusServiceUnavailable || d.ErrorCode != "durable_quota_state_unavailable" {
				t.Fatalf("rev=4 under latched rollback = %+v, want 503 durable_quota_state_unavailable", d)
			}
			shard.mu.Lock()
			fixStAfter := shard.entries[quotaCounterKey{scopeType: QuotaScopeTypeKey, scopeID: "key-rb-nil", policyID: testPolicyID1, ruleID: fixedRuleID}]
			lifeStAfter := shard.entries[quotaCounterKey{scopeType: QuotaScopeTypeKey, scopeID: "key-rb-nil", policyID: testPolicyID1, ruleID: testRuleID2}]
			firstStAfter := shard.entries[quotaCounterKey{scopeType: QuotaScopeTypeKey, scopeID: "key-rb-nil", policyID: testPolicyID1, ruleID: testRuleID3}]
			shard.mu.Unlock()
			if fixStAfter == nil || fixStAfter.count != 1 || lifeStAfter == nil || lifeStAfter.count != 1 || firstStAfter == nil || firstStAfter.count != 1 {
				t.Fatalf("expected unpruned runtime_local counters intact across rev=4 under rollback latch: fix=%+v life=%+v first=%+v", fixStAfter, lifeStAfter, firstStAfter)
			}
		})

		t.Run("pendingRevisionSync_NilDurableRetain", func(t *testing.T) {
			t.Parallel()

			now := time.UnixMilli(1_700_665_000_000)
			dir := filepath.Join(t.TempDir(), "durable-state")
			key := "sk-r139412-unsafe-sync-nil"
			store1 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
			snap1 := PolicySnapshot{
				SchemaVersion:  PolicySnapshotSchemaVersion,
				InstallationID: "inst-unsafe-sync",
				Generation:     "gen-1",
				RestoreEpoch:   1,
				Revision:       1,
				GeneratedAtMs:  now.UnixMilli(),
				ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
				DurableRetain:  nil,
				Keys: []PolicyKeyEntry{{
					KeyID:     "key-sync-nil",
					KeyDigest: HashAPIKey(key),
					Lifecycle: KeyLifecycleActive,
					RequestQuota: &KeyRequestQuotaSpec{
						PolicyID:       testPolicyID1,
						PolicyRevision: 1,
						Rules: []KeyRequestQuotaRule{{
							RuleID:      testRuleID1,
							Enforcement: QuotaEnforcementHard,
							Durability:  QuotaDurabilityCrashDurable,
							Limit:       2,
							Window:      QuotaWindowSpec{Kind: QuotaWindowKindLifetime},
						}},
					},
				}},
			}
			if err := store1.Apply(snap1); err != nil {
				t.Fatalf("store1 Apply rev=1 failed: %v", err)
			}
			if d := store1.EvaluateRequest(newR1394SyncedJSONRequest(key, "127.0.0.1", []byte(`{}`), 2, nil, nil)); !d.Allowed {
				t.Fatalf("store1 admit failed: %+v", d)
			}
			store1.durableState.afterMetaRenameBeforeStateRename = func() error {
				return errors.New("simulated crash before state rename")
			}
			snap2 := snap1
			snap2.Revision = 2
			snap2.GeneratedAtMs = now.Add(time.Second).UnixMilli()
			if err := store1.Apply(snap2); err == nil {
				t.Fatal("expected injected crash on rev=2 Apply")
			}
			_ = store1.Close()

			store2 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
			defer func() { _ = store2.Close() }()
			if !store2.durableState.pendingRevisionSync {
				t.Fatal("expected pendingRevisionSync=true on reopen")
			}
			// Populate runtimeQuota entries before catchup Apply with DurableRetain == nil.
			rtKeyFixed := quotaCounterKey{scopeType: QuotaScopeTypeKey, scopeID: "key-sync-nil", policyID: testPolicyID1, ruleID: testRuleID2}
			rtKeyFirst := quotaCounterKey{scopeType: QuotaScopeTypeKey, scopeID: "key-sync-nil", policyID: testPolicyID1, ruleID: testRuleID3}
			shard := store2.runtimeQuota.shardForScope(QuotaScopeTypeKey, "key-sync-nil")
			shard.mu.Lock()
			shard.entries[rtKeyFixed] = &runtimeQuotaCounter{kind: QuotaWindowKindFixed, windowStartMs: now.UnixMilli(), windowEndMs: now.Add(time.Hour).UnixMilli(), count: 1}
			shard.entries[rtKeyFirst] = &runtimeQuotaCounter{kind: QuotaWindowKindFirstUse, windowStartMs: now.UnixMilli(), windowEndMs: now.Add(time.Hour).UnixMilli(), count: 1, firstUseAnchorMs: now.UnixMilli()}
			shard.mu.Unlock()

			snapCatchup := PolicySnapshot{
				SchemaVersion:  PolicySnapshotSchemaVersion,
				InstallationID: "inst-unsafe-sync",
				Generation:     "gen-1",
				RestoreEpoch:   1,
				Revision:       2,
				GeneratedAtMs:  now.Add(2 * time.Second).UnixMilli(),
				ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
				DurableRetain:  nil,
				Keys:           []PolicyKeyEntry{},
			}
			if err := store2.Apply(snapCatchup); err != nil {
				t.Fatalf("catchup Apply rev=2 failed: %v", err)
			}
			if got := store2.Diagnostics().DurableEntryCount; got != 1 {
				t.Fatalf("pendingRevisionSync pruned DurableEntryCount = %d, want 1", got)
			}
			shard.mu.Lock()
			gotFixed := shard.entries[rtKeyFixed]
			gotFirst := shard.entries[rtKeyFirst]
			shard.mu.Unlock()
			if gotFixed == nil || gotFixed.count != 1 {
				t.Fatalf("pendingRevisionSync pruned runtime_local fixed counter: %+v", gotFixed)
			}
			if gotFirst == nil || gotFirst.count != 1 || gotFirst.firstUseAnchorMs != now.UnixMilli() {
				t.Fatalf("pendingRevisionSync pruned runtime_local first_use counter/anchor: %+v", gotFirst)
			}
		})

		t.Run("initFailed_NilDurableRetain", func(t *testing.T) {
			t.Parallel()

			now := time.UnixMilli(1_700_670_000_000)
			dir := filepath.Join(t.TempDir(), "durable-state")
			key := "sk-r139412-unsafe-init-nil"
			store := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
			defer func() { _ = store.Close() }()

			snap1 := PolicySnapshot{
				SchemaVersion:  PolicySnapshotSchemaVersion,
				InstallationID: "inst-unsafe-init",
				Generation:     "gen-1",
				RestoreEpoch:   1,
				Revision:       1,
				GeneratedAtMs:  now.UnixMilli(),
				ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
				DurableRetain:  nil,
				Keys: []PolicyKeyEntry{{
					KeyID:     "key-init-nil",
					KeyDigest: HashAPIKey(key),
					Lifecycle: KeyLifecycleActive,
					RequestQuota: &KeyRequestQuotaSpec{
						PolicyID:       testPolicyID1,
						PolicyRevision: 1,
						Rules: []KeyRequestQuotaRule{
							{RuleID: testRuleID1, Enforcement: QuotaEnforcementHard, Durability: QuotaDurabilityCrashDurable, Limit: 2, Window: QuotaWindowSpec{Kind: QuotaWindowKindLifetime}},
							{RuleID: testRuleID2, Enforcement: QuotaEnforcementHard, Durability: QuotaDurabilityRuntimeLocal, Limit: 2, Window: QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: int64(time.Hour / time.Millisecond), AnchorMs: now.UnixMilli()}},
							{RuleID: testRuleID3, Enforcement: QuotaEnforcementHard, Durability: QuotaDurabilityRuntimeLocal, Limit: 2, FirstUseAnchorMs: now.UnixMilli(), Window: QuotaWindowSpec{Kind: QuotaWindowKindFirstUse, DurationMs: int64(time.Hour / time.Millisecond)}},
						},
					},
				}},
			}
			if err := store.Apply(snap1); err != nil {
				t.Fatalf("Apply rev=1 failed: %v", err)
			}
			if d := store.EvaluateRequest(newR1394SyncedJSONRequest(key, "127.0.0.1", []byte(`{}`), 2, nil, nil)); !d.Allowed {
				t.Fatalf("admit rev=1 failed: %+v", d)
			}

			store.durableState.afterStateRenameBeforeDirSync = func() error {
				return errors.New("simulated post-rename dir sync failure")
			}
			snap2 := snap1
			snap2.Revision = 2
			snap2.GeneratedAtMs = now.Add(time.Second).UnixMilli()
			if err := store.Apply(snap2); err == nil {
				t.Fatal("expected post-rename error on rev=2")
			}
			store.durableState.afterStateRenameBeforeDirSync = nil

			snap3 := PolicySnapshot{
				SchemaVersion:  PolicySnapshotSchemaVersion,
				InstallationID: "inst-unsafe-init",
				Generation:     "gen-1",
				RestoreEpoch:   1,
				Revision:       3,
				GeneratedAtMs:  now.Add(2 * time.Second).UnixMilli(),
				ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
				DurableRetain:  nil,
				Keys:           []PolicyKeyEntry{},
			}
			if err := store.Apply(snap3); err != nil {
				t.Fatalf("Apply rev=3 under initFailed failed: %v", err)
			}
			if got := store.Diagnostics().DurableEntryCount; got != 1 {
				t.Fatalf("initFailed pruned DurableEntryCount = %d, want 1", got)
			}
			shard := store.runtimeQuota.shardForScope(QuotaScopeTypeKey, "key-init-nil")
			shard.mu.Lock()
			gotFixed := shard.entries[quotaCounterKey{scopeType: QuotaScopeTypeKey, scopeID: "key-init-nil", policyID: testPolicyID1, ruleID: testRuleID2}]
			gotFirst := shard.entries[quotaCounterKey{scopeType: QuotaScopeTypeKey, scopeID: "key-init-nil", policyID: testPolicyID1, ruleID: testRuleID3}]
			shard.mu.Unlock()
			if gotFixed == nil || gotFixed.count != 1 {
				t.Fatalf("initFailed pruned runtime_local fixed counter: %+v", gotFixed)
			}
			if gotFirst == nil || gotFirst.count != 1 || gotFirst.firstUseAnchorMs != now.UnixMilli() {
				t.Fatalf("initFailed pruned runtime_local first_use counter/anchor: %+v", gotFirst)
			}
		})
	})
}

func newR1394PubOrderStore(t *testing.T, clockFn func() time.Time, extraOpts ...PolicyStoreOption) *PolicyStore {
	t.Helper()
	opts := []PolicyStoreOption{
		WithPolicyClock(clockFn),
		WithPolicyFailClosedOnUnknown(true),
		WithPolicyFailClosedOnEmpty(true),
		WithTrustedProxies([]string{"127.0.0.1"}),
	}
	opts = append(opts, extraOpts...)
	store := NewPolicyStore(nil, opts...)
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func makeR1394PubOrderSoftHold(holdState string, now time.Time) SoftQuotaHoldSpec {
	h := SoftQuotaHoldSpec{
		RuleID: testRuleID2,
		Metric: QuotaMetricToken,
		State:  holdState,
		Reason: "hold active",
	}
	if holdState == SoftQuotaStateBlocked {
		h.CoverageStatus = CoverageStatusComplete
		h.Limit = 100
		h.Used = 100
		h.WindowStartMs = now.Add(-time.Minute).UnixMilli()
		h.WindowEndMs = now.Add(time.Minute).UnixMilli()
		h.ResumesAtMs = now.Add(time.Minute).UnixMilli()
	} else {
		h.CoverageStatus = CoverageStatusIncomplete
	}
	return h
}

func TestR139413SameMillisecondOutOfOrderRejection(t *testing.T) {
	t.Parallel()

	type outOfOrderCase struct {
		name        string
		usePool     bool
		holdState   string
		wantStatus  int
		wantErrCode string
	}

	cases := []outOfOrderCase{
		{
			name:        "key_blocked_then_stale_allowed",
			holdState:   SoftQuotaStateBlocked,
			wantStatus:  http.StatusTooManyRequests,
			wantErrCode: "soft_quota_exceeded",
		},
		{
			name:        "key_coverage_blocked_then_stale_allowed",
			holdState:   SoftQuotaStateCoverageBlocked,
			wantStatus:  http.StatusServiceUnavailable,
			wantErrCode: "quota_coverage_unavailable",
		},
		{
			name:        "pool_blocked_then_stale_allowed",
			usePool:     true,
			holdState:   SoftQuotaStateBlocked,
			wantStatus:  http.StatusTooManyRequests,
			wantErrCode: "shared_pool_quota_exceeded",
		},
		{
			name:        "pool_coverage_blocked_then_stale_allowed",
			usePool:     true,
			holdState:   SoftQuotaStateCoverageBlocked,
			wantStatus:  http.StatusServiceUnavailable,
			wantErrCode: "quota_coverage_unavailable",
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			now := time.UnixMilli(1_700_710_000_000)
			key := "sk-r139413-ooo-" + tc.name
			xff := "203.0.113.55"
			store := newR1394PubOrderStore(t, func() time.Time { return now })

			buildSnap := func(pubVer int64, withHold bool) PolicySnapshot {
				var pools []PolicySnapshotSharedPool
				var poolIDs []string
				var keySoft *KeySoftQuotaSpec
				if tc.usePool {
					poolIDs = []string{testPoolID1}
					var holds []SoftQuotaHoldSpec
					if withHold {
						holds = []SoftQuotaHoldSpec{makeR1394PubOrderSoftHold(tc.holdState, now)}
					}
					pools = []PolicySnapshotSharedPool{{
						PoolID:       testPoolID1,
						PoolRevision: 1,
						SoftQuota:    holds,
					}}
				} else if withHold {
					keySoft = &KeySoftQuotaSpec{
						PolicyID:       testPolicyID1,
						PolicyRevision: 1,
						Holds:          []SoftQuotaHoldSpec{makeR1394PubOrderSoftHold(tc.holdState, now)},
					}
				}
				return PolicySnapshot{
					SchemaVersion:      PolicySnapshotSchemaVersion,
					InstallationID:     "inst-r139413-ooo",
					Generation:         "gen-1",
					Revision:           1,
					PublicationVersion: pubVer,
					GeneratedAtMs:      now.UnixMilli(),
					ExpiresAtMs:        now.Add(time.Minute).UnixMilli(),
					Pools:              pools,
					Keys: []PolicyKeyEntry{{
						KeyID:     "key-" + tc.name,
						KeyDigest: HashAPIKey(key),
						Lifecycle: KeyLifecycleActive,
						PoolIDs:   poolIDs,
						SoftQuota: keySoft,
					}},
				}
			}

			if err := store.Apply(buildSnap(102, true)); err != nil {
				t.Fatalf("Apply(pubVer=102, hold) failed: %v", err)
			}

			newReq := func() *http.Request {
				body := []byte(`{"model":"gpt-4o","input":"hello"}`)
				return newR1394SyncedJSONRequest(key, xff, body, int64(len(body)), nil, nil)
			}

			decBefore := store.EvaluateRequest(newReq())
			if decBefore.Allowed || decBefore.StatusCode != tc.wantStatus || decBefore.ErrorCode != tc.wantErrCode {
				t.Fatalf("before stale Apply: got (%v, %d, %q), want (false, %d, %q)",
					decBefore.Allowed, decBefore.StatusCode, decBefore.ErrorCode, tc.wantStatus, tc.wantErrCode)
			}

			// Out-of-order stale allowed snapshot (pubVer=101) at identical GeneratedAtMs must be rejected.
			err := store.Apply(buildSnap(101, false))
			if err == nil || !strings.Contains(err.Error(), "older than current 102") {
				t.Fatalf("Apply(pubVer=101, allowed) error = %v, want older than current 102", err)
			}
			if diag := store.Diagnostics(); diag.DurableRollbackLatched {
				t.Fatal("same-revision out-of-order publicationVersion must not latch FC-02 rollback fault")
			} else if !strings.Contains(diag.LastRefreshError, "older than current 102") {
				t.Fatalf("LastRefreshError = %q, want older than current 102", diag.LastRefreshError)
			}

			decAfter := store.EvaluateRequest(newReq())
			if decAfter.Allowed || decAfter.StatusCode != tc.wantStatus || decAfter.ErrorCode != tc.wantErrCode {
				t.Fatalf("after rejected stale Apply: got (%v, %d, %q), want (false, %d, %q)",
					decAfter.Allowed, decAfter.StatusCode, decAfter.ErrorCode, tc.wantStatus, tc.wantErrCode)
			}
		})
	}
}

func TestR139413PublicationVersionZeroDowngradeAndLegacyUpgrade(t *testing.T) {
	t.Parallel()

	for _, holdState := range []string{SoftQuotaStateBlocked, SoftQuotaStateCoverageBlocked} {
		holdState := holdState
		t.Run(holdState, func(t *testing.T) {
			t.Parallel()

			now := time.UnixMilli(1_700_720_000_000)
			key := "sk-r139413-zerodown-" + holdState
			xff := "203.0.113.66"
			store := newR1394PubOrderStore(t, func() time.Time { return now })

			wantStatus := http.StatusTooManyRequests
			wantErrCode := "soft_quota_exceeded"
			if holdState == SoftQuotaStateCoverageBlocked {
				wantStatus = http.StatusServiceUnavailable
				wantErrCode = "quota_coverage_unavailable"
			}

			makeSnap := func(rev, pubVer int64, withHold bool, expOffset time.Duration) PolicySnapshot {
				var soft *KeySoftQuotaSpec
				if withHold {
					soft = &KeySoftQuotaSpec{
						PolicyID:       testPolicyID1,
						PolicyRevision: 1,
						Holds:          []SoftQuotaHoldSpec{makeR1394PubOrderSoftHold(holdState, now)},
					}
				}
				return PolicySnapshot{
					SchemaVersion:      PolicySnapshotSchemaVersion,
					InstallationID:     "inst-r139413-zero",
					Generation:         "gen-1",
					Revision:           rev,
					PublicationVersion: pubVer,
					GeneratedAtMs:      now.UnixMilli(),
					ExpiresAtMs:        now.Add(expOffset).UnixMilli(),
					Keys: []PolicyKeyEntry{{
						KeyID:     "key-zero-" + holdState,
						KeyDigest: HashAPIKey(key),
						Lifecycle: KeyLifecycleActive,
						SoftQuota: soft,
					}},
				}
			}
			newReq := func() *http.Request {
				body := []byte(`{"model":"gpt-4o","input":"hello"}`)
				return newR1394SyncedJSONRequest(key, xff, body, int64(len(body)), nil, nil)
			}

			// 1. First legacy zero snapshot succeeds and admits.
			if err := store.Apply(makeSnap(1, 0, false, time.Minute)); err != nil {
				t.Fatalf("first legacy zero Apply failed: %v", err)
			}
			if d := store.EvaluateRequest(newReq()); !d.Allowed {
				t.Fatalf("expected initial legacy zero snapshot to allow, got %+v", d)
			}

			// 2. Legacy-to-legacy (0 -> 0) transitions remain supported.
			if err := store.Apply(makeSnap(1, 0, true, 2*time.Minute)); err != nil {
				t.Fatalf("legacy 0->0 hold Apply failed: %v", err)
			}
			if d := store.EvaluateRequest(newReq()); d.Allowed || d.StatusCode != wantStatus || d.ErrorCode != wantErrCode {
				t.Fatalf("legacy 0->0 hold decision = %+v, want (%d, %q)", d, wantStatus, wantErrCode)
			}
			if err := store.Apply(makeSnap(1, 0, false, 2*time.Minute)); err != nil {
				t.Fatalf("legacy 0->0 clear Apply failed: %v", err)
			}
			if d := store.EvaluateRequest(newReq()); !d.Allowed {
				t.Fatalf("legacy 0->0 clear expected allow, got %+v", d)
			}

			// 3. Legacy-to-versioned upgrade (0 -> 101 -> 102 with hold) succeeds.
			if err := store.Apply(makeSnap(1, 101, false, 2*time.Minute)); err != nil {
				t.Fatalf("upgrade 0->101 Apply failed: %v", err)
			}
			if err := store.Apply(makeSnap(1, 102, true, 2*time.Minute)); err != nil {
				t.Fatalf("upgrade 101->102 Apply failed: %v", err)
			}
			if d := store.EvaluateRequest(newReq()); d.Allowed || d.StatusCode != wantStatus || d.ErrorCode != wantErrCode {
				t.Fatalf("versioned 102 hold decision = %+v, want (%d, %q)", d, wantStatus, wantErrCode)
			}

			// 4. Positive -> zero downgrade on same (scope, epoch, revision) must fail without FC-02 rollback latch.
			err := store.Apply(makeSnap(1, 0, false, 3*time.Minute))
			if err == nil || !strings.Contains(err.Error(), "publicationVersion 0 cannot downgrade versioned state 102 for revision 1") {
				t.Fatalf("positive->zero downgrade error = %v", err)
			}
			if diag := store.Diagnostics(); diag.DurableRollbackLatched {
				t.Fatal("positive->zero publicationVersion downgrade must not latch FC-02 rollback fault")
			} else if !strings.Contains(diag.LastRefreshError, "cannot downgrade versioned state 102") {
				t.Fatalf("LastRefreshError = %q", diag.LastRefreshError)
			}

			// Admission stays DENIED under pubVer=102.
			if d := store.EvaluateRequest(newReq()); d.Allowed || d.StatusCode != wantStatus || d.ErrorCode != wantErrCode {
				t.Fatalf("after rejected zero downgrade decision = %+v, want (%d, %q)", d, wantStatus, wantErrCode)
			}

			// 5. Higher revision (rev=2) cleanly allows resetting publicationVersion.
			if err := store.Apply(makeSnap(2, 0, false, 3*time.Minute)); err != nil {
				t.Fatalf("higher revision rev=2 pubVer=0 failed: %v", err)
			}
			if d := store.EvaluateRequest(newReq()); !d.Allowed {
				t.Fatalf("higher revision expected allow, got %+v", d)
			}
		})
	}
}

func TestR139413EqualPublicationVersionConflictingStateRejected(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_730_000_000)

	t.Run("BlockedToAllowedRejected", func(t *testing.T) {
		t.Parallel()
		key := "sk-r139413-eq-blocked"
		store := newR1394PubOrderStore(t, func() time.Time { return now })
		base := PolicySnapshot{
			SchemaVersion:      PolicySnapshotSchemaVersion,
			InstallationID:     "inst-eq-blocked",
			Generation:         "gen-1",
			Revision:           1,
			PublicationVersion: 102,
			GeneratedAtMs:      now.UnixMilli(),
			ExpiresAtMs:        now.Add(time.Minute).UnixMilli(),
			Keys: []PolicyKeyEntry{{
				KeyID:     "key-eq-blocked",
				KeyDigest: HashAPIKey(key),
				Lifecycle: KeyLifecycleActive,
				SoftQuota: &KeySoftQuotaSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					Holds:          []SoftQuotaHoldSpec{makeR1394PubOrderSoftHold(SoftQuotaStateBlocked, now)},
				},
			}},
		}
		if err := store.Apply(base); err != nil {
			t.Fatalf("base Apply failed: %v", err)
		}
		conflicting := base
		conflicting.Keys = []PolicyKeyEntry{{
			KeyID:     "key-eq-blocked",
			KeyDigest: HashAPIKey(key),
			Lifecycle: KeyLifecycleActive,
		}}
		err := store.Apply(conflicting)
		if err == nil || !strings.Contains(err.Error(), "has conflicting payload") {
			t.Fatalf("expected conflicting payload error, got %v", err)
		}
		if store.Diagnostics().DurableRollbackLatched {
			t.Fatal("must not latch rollback fault")
		}
		req := newR1394SyncedJSONRequest(key, "203.0.113.10", []byte(`{"model":"gpt-4o"}`), 18, nil, nil)
		if d := store.EvaluateRequest(req); d.Allowed || d.StatusCode != http.StatusTooManyRequests || d.ErrorCode != "soft_quota_exceeded" {
			t.Fatalf("admission = %+v, want 429 soft_quota_exceeded", d)
		}
	})

	t.Run("CoverageBlockedToAllowedRejected", func(t *testing.T) {
		t.Parallel()
		key := "sk-r139413-eq-cov"
		store := newR1394PubOrderStore(t, func() time.Time { return now })
		base := PolicySnapshot{
			SchemaVersion:      PolicySnapshotSchemaVersion,
			InstallationID:     "inst-eq-cov",
			Generation:         "gen-1",
			Revision:           1,
			PublicationVersion: 102,
			GeneratedAtMs:      now.UnixMilli(),
			ExpiresAtMs:        now.Add(time.Minute).UnixMilli(),
			Keys: []PolicyKeyEntry{{
				KeyID:     "key-eq-cov",
				KeyDigest: HashAPIKey(key),
				Lifecycle: KeyLifecycleActive,
				SoftQuota: &KeySoftQuotaSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					Holds:          []SoftQuotaHoldSpec{makeR1394PubOrderSoftHold(SoftQuotaStateCoverageBlocked, now)},
				},
			}},
		}
		if err := store.Apply(base); err != nil {
			t.Fatalf("base Apply failed: %v", err)
		}
		conflicting := base
		conflicting.Keys = []PolicyKeyEntry{{
			KeyID:     "key-eq-cov",
			KeyDigest: HashAPIKey(key),
			Lifecycle: KeyLifecycleActive,
		}}
		err := store.Apply(conflicting)
		if err == nil || !strings.Contains(err.Error(), "has conflicting payload") {
			t.Fatalf("expected conflicting payload error, got %v", err)
		}
		req := newR1394SyncedJSONRequest(key, "203.0.113.11", []byte(`{"model":"gpt-4o"}`), 18, nil, nil)
		if d := store.EvaluateRequest(req); d.Allowed || d.StatusCode != http.StatusServiceUnavailable || d.ErrorCode != "quota_coverage_unavailable" {
			t.Fatalf("admission = %+v, want 503 quota_coverage_unavailable", d)
		}
	})

	t.Run("PoolHoldMutatedRejected", func(t *testing.T) {
		t.Parallel()
		key := "sk-r139413-eq-pool"
		store := newR1394PubOrderStore(t, func() time.Time { return now })
		base := PolicySnapshot{
			SchemaVersion:      PolicySnapshotSchemaVersion,
			InstallationID:     "inst-eq-pool",
			Generation:         "gen-1",
			Revision:           1,
			PublicationVersion: 102,
			GeneratedAtMs:      now.UnixMilli(),
			ExpiresAtMs:        now.Add(time.Minute).UnixMilli(),
			Pools: []PolicySnapshotSharedPool{{
				PoolID:       testPoolID1,
				PoolRevision: 1,
				SoftQuota:    []SoftQuotaHoldSpec{makeR1394PubOrderSoftHold(SoftQuotaStateBlocked, now)},
			}},
			Keys: []PolicyKeyEntry{{
				KeyID:     "key-eq-pool",
				KeyDigest: HashAPIKey(key),
				Lifecycle: KeyLifecycleActive,
				PoolIDs:   []string{testPoolID1},
			}},
		}
		if err := store.Apply(base); err != nil {
			t.Fatalf("base Apply failed: %v", err)
		}
		conflicting := base
		conflicting.Pools = []PolicySnapshotSharedPool{{
			PoolID:       testPoolID1,
			PoolRevision: 1,
		}}
		err := store.Apply(conflicting)
		if err == nil || !strings.Contains(err.Error(), "has conflicting payload") {
			t.Fatalf("expected conflicting payload error, got %v", err)
		}
		req := newR1394SyncedJSONRequest(key, "203.0.113.12", []byte(`{"model":"gpt-4o"}`), 18, nil, nil)
		if d := store.EvaluateRequest(req); d.Allowed || d.StatusCode != http.StatusTooManyRequests || d.ErrorCode != "shared_pool_quota_exceeded" {
			t.Fatalf("admission = %+v, want 429 shared_pool_quota_exceeded", d)
		}
	})

	t.Run("KeyTrafficAndACLMutatedRejected", func(t *testing.T) {
		t.Parallel()
		key := "sk-r139413-eq-traffic-acl"
		store := newR1394PubOrderStore(t, func() time.Time { return now })
		base := PolicySnapshot{
			SchemaVersion:      PolicySnapshotSchemaVersion,
			InstallationID:     "inst-eq-traffic-acl",
			Generation:         "gen-1",
			Revision:           1,
			PublicationVersion: 102,
			GeneratedAtMs:      now.UnixMilli(),
			ExpiresAtMs:        now.Add(time.Minute).UnixMilli(),
			Keys: []PolicyKeyEntry{{
				KeyID:     "key-eq-traffic-acl",
				KeyDigest: HashAPIKey(key),
				Lifecycle: KeyLifecycleActive,
				IPAccess: &KeyIPAccessSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					RuleID:         testRuleID3,
					Mode:           IPAccessModeAllowlist,
					CIDRs:          []string{"203.0.113.10/32"},
				},
				ModelAccess: &KeyModelAccessSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					RuleID:         testRuleID4,
					Mode:           ModelAccessModeAllowlist,
					Models:         []string{"gpt-4o"},
				},
				Traffic: &KeyTrafficLimits{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					RPM:            1,
					Burst:          1,
					RPMRuleID:      testRuleID1,
				},
			}},
		}
		if err := store.Apply(base); err != nil {
			t.Fatalf("base Apply failed: %v", err)
		}

		// Mutate key traffic limits (relax RPM 1 -> 100) at equal pubVer=102.
		mutTraffic := base
		mutTraffic.Keys = []PolicyKeyEntry{base.Keys[0]}
		mutTraffic.Keys[0].Traffic = &KeyTrafficLimits{
			PolicyID:       testPolicyID1,
			PolicyRevision: 1,
			RPM:            100,
			Burst:          100,
			RPMRuleID:      testRuleID1,
		}
		if err := store.Apply(mutTraffic); err == nil || !strings.Contains(err.Error(), "has conflicting payload") {
			t.Fatalf("mutated key traffic error = %v", err)
		}

		// Mutate key IPAccess at equal pubVer=102.
		mutIP := base
		mutIP.Keys = []PolicyKeyEntry{base.Keys[0]}
		mutIP.Keys[0].IPAccess = &KeyIPAccessSpec{
			PolicyID:       testPolicyID1,
			PolicyRevision: 1,
			RuleID:         testRuleID3,
			Mode:           IPAccessModeAllowlist,
			CIDRs:          []string{"0.0.0.0/0"},
		}
		if err := store.Apply(mutIP); err == nil || !strings.Contains(err.Error(), "has conflicting payload") {
			t.Fatalf("mutated key IPAccess error = %v", err)
		}

		// Mutate key ModelAccess at equal pubVer=102.
		mutModel := base
		mutModel.Keys = []PolicyKeyEntry{base.Keys[0]}
		mutModel.Keys[0].ModelAccess = &KeyModelAccessSpec{
			PolicyID:       testPolicyID1,
			PolicyRevision: 1,
			RuleID:         testRuleID4,
			Mode:           ModelAccessModeAllowlist,
			Models:         []string{"gpt-4o", "claude-4-sonnet"},
		}
		if err := store.Apply(mutModel); err == nil || !strings.Contains(err.Error(), "has conflicting payload") {
			t.Fatalf("mutated key ModelAccess error = %v", err)
		}

		// Verify original IP ACL, Model ACL, and 1-RPM cap remain enforced.
		deniedIPReq := newR1394SyncedJSONRequest(key, "198.51.100.1", []byte(`{"model":"gpt-4o"}`), 18, nil, nil)
		if d := store.EvaluateRequest(deniedIPReq); d.Allowed || d.ErrorCode != "ip_access_denied" {
			t.Fatalf("denied IP decision = %+v, want ip_access_denied", d)
		}
		deniedModelReq := newR1394SyncedJSONRequest(key, "203.0.113.10", []byte(`{"model":"claude-4-sonnet"}`), 27, nil, nil)
		if d := store.EvaluateRequest(deniedModelReq); d.Allowed || d.ErrorCode != "model_not_allowed" {
			t.Fatalf("denied model decision = %+v, want model_not_allowed", d)
		}
		okReq1 := newR1394SyncedJSONRequest(key, "203.0.113.10", []byte(`{"model":"gpt-4o"}`), 18, nil, nil)
		d1 := store.EvaluateRequest(okReq1)
		if !d1.Allowed {
			t.Fatalf("first allowed request failed: %+v", d1)
		}
		if d1.Release != nil {
			d1.Release()
		}
		okReq2 := newR1394SyncedJSONRequest(key, "203.0.113.10", []byte(`{"model":"gpt-4o"}`), 18, nil, nil)
		if d2 := store.EvaluateRequest(okReq2); d2.Allowed || d2.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("second request expected 429 from original RPM=1 cap, got %+v", d2)
		}
	})

	t.Run("WatermarkDurableRetainSchemaAndGlobalMutatedRejected", func(t *testing.T) {
		t.Parallel()
		key := "sk-r139413-eq-meta"
		store := newR1394PubOrderStore(t, func() time.Time { return now }, WithDefaultGlobalTraffic(GlobalTrafficLimits{GlobalRPM: 10, GlobalBurst: 10}))
		base := PolicySnapshot{
			SchemaVersion:      PolicySnapshotSchemaVersion,
			InstallationID:     "inst-eq-meta",
			Generation:         "gen-1",
			Revision:           1,
			PublicationVersion: 102,
			GeneratedAtMs:      now.UnixMilli(),
			ExpiresAtMs:        now.Add(time.Minute).UnixMilli(),
			UsageWatermark: &PolicySnapshotUsageWatermark{
				State:                "lagging",
				Reason:               "collector_poll_stale",
				EvaluatedAtMs:        now.UnixMilli(),
				LastProcessedEventID: 10,
				MaxEventID:           12,
				MaxFreshnessLagMs:    60_000,
			},
			GlobalAccess: &GlobalAccessLimits{
				IPAccess: &IPAccessSpec{
					RuleID: testRuleID5,
					Mode:   IPAccessModeDenylist,
					CIDRs:  []string{"198.51.100.0/24"},
				},
			},
			GlobalTraffic: &GlobalTrafficLimits{
				GlobalRPM:   50,
				GlobalBurst: 50,
			},
			DurableRetain: &PolicySnapshotDurableRetain{
				LiveKeyIDs:         []string{"key-eq-meta"},
				LivePolicyRuleKeys: []string{testPolicyID1 + ":" + testRuleID1},
			},
			Keys: []PolicyKeyEntry{{
				KeyID:     "key-eq-meta",
				KeyDigest: HashAPIKey(key),
				Lifecycle: KeyLifecycleActive,
			}},
		}
		if err := store.Apply(base); err != nil {
			t.Fatalf("base Apply failed: %v", err)
		}

		mutWM := base
		mutWM.UsageWatermark = &PolicySnapshotUsageWatermark{
			State:                "current",
			Reason:               "current",
			EvaluatedAtMs:        now.UnixMilli(),
			LastProcessedEventID: 12,
			MaxEventID:           12,
			MaxFreshnessLagMs:    60_000,
		}
		if err := store.Apply(mutWM); err == nil || !strings.Contains(err.Error(), "has conflicting payload") {
			t.Fatalf("mutated watermark error = %v", err)
		}

		mutRetain := base
		mutRetain.DurableRetain = &PolicySnapshotDurableRetain{
			LiveKeyIDs:         []string{"key-eq-meta", "key-extra"},
			LivePolicyRuleKeys: []string{testPolicyID1 + ":" + testRuleID1},
		}
		if err := store.Apply(mutRetain); err == nil || !strings.Contains(err.Error(), "has conflicting payload") {
			t.Fatalf("mutated DurableRetain error = %v", err)
		}

		mutSchema := base
		mutSchema.SchemaVersion = PolicySnapshotSchemaVersionV2
		if err := store.Apply(mutSchema); err == nil || !strings.Contains(err.Error(), "has conflicting payload") {
			t.Fatalf("mutated SchemaVersion error = %v", err)
		}

		mutGlobalAccess := base
		mutGlobalAccess.GlobalAccess = nil
		if err := store.Apply(mutGlobalAccess); err == nil || !strings.Contains(err.Error(), "has conflicting payload") {
			t.Fatalf("mutated GlobalAccess error = %v", err)
		}

		mutGlobalTraffic := base
		mutGlobalTraffic.GlobalTraffic = &GlobalTrafficLimits{GlobalRPM: 100, GlobalBurst: 100}
		if err := store.Apply(mutGlobalTraffic); err == nil || !strings.Contains(err.Error(), "has conflicting payload") {
			t.Fatalf("mutated GlobalTraffic error = %v", err)
		}

		if diag := store.Diagnostics(); diag.UsageWatermarkState != "lagging" || diag.DurableRollbackLatched {
			t.Fatalf("Diagnostics mutated unexpectedly: %+v", diag)
		}
		snap, ok := store.Snapshot()
		if !ok || snap.SchemaVersion != PolicySnapshotSchemaVersion ||
			snap.DurableRetain == nil || len(snap.DurableRetain.LiveKeyIDs) != 1 || snap.DurableRetain.LiveKeyIDs[0] != "key-eq-meta" ||
			snap.GlobalTraffic == nil || snap.GlobalTraffic.GlobalRPM != 50 {
			t.Fatalf("preserved snapshot unexpected: ok=%v snap=%+v", ok, snap)
		}
		deniedGlobal := newR1394SyncedJSONRequest(key, "198.51.100.77", []byte(`{"model":"gpt-4o"}`), 18, nil, nil)
		if d := store.EvaluateRequest(deniedGlobal); d.Allowed || d.ErrorCode != "global_ip_denied" {
			t.Fatalf("global IP denial failed to persist: %+v", d)
		}
	})
}

func TestR139413EqualPublicationVersionIdempotentReplayAndTTLContract(t *testing.T) {
	t.Parallel()

	t.Run("IdempotentReplayPreservesVersionAndTTL_AdvanceRequiredForRefresh", func(t *testing.T) {
		t.Parallel()

		t0 := time.UnixMilli(1_700_740_000_000)
		var clockMu sync.Mutex
		curTime := t0
		nowFn := func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return curTime
		}
		setClock := func(next time.Time) {
			clockMu.Lock()
			curTime = next
			clockMu.Unlock()
		}

		key := "sk-r139413-replay-ttl"
		store := newR1394PubOrderStore(t, nowFn)
		makeSnap := func(pubVer int64, genAt, expAt time.Time) PolicySnapshot {
			return PolicySnapshot{
				SchemaVersion:      PolicySnapshotSchemaVersion,
				InstallationID:     "inst-replay-ttl",
				Generation:         "gen-1",
				Revision:           1,
				PublicationVersion: pubVer,
				GeneratedAtMs:      genAt.UnixMilli(),
				ExpiresAtMs:        expAt.UnixMilli(),
				Keys: []PolicyKeyEntry{{
					KeyID:     "key-replay-ttl",
					KeyDigest: HashAPIKey(key),
					Lifecycle: KeyLifecycleActive,
				}},
			}
		}
		newReq := func() *http.Request {
			body := []byte(`{"model":"gpt-4o"}`)
			return newR1394SyncedJSONRequest(key, "203.0.113.88", body, int64(len(body)), nil, nil)
		}

		origExp := t0.Add(time.Minute)
		if err := store.Apply(makeSnap(102, t0, origExp)); err != nil {
			t.Fatalf("initial Apply failed: %v", err)
		}
		store.applyMu.Lock()
		initialQSV := store.quotaStateVersion
		store.applyMu.Unlock()
		if initialQSV == 0 {
			t.Fatal("expected initial quotaStateVersion > 0")
		}

		// Advance clock inside validity window and perform exact idempotent replay.
		t30 := t0.Add(30 * time.Second)
		setClock(t30)
		if err := store.Apply(makeSnap(102, t0, origExp)); err != nil {
			t.Fatalf("idempotent replay failed: %v", err)
		}
		store.applyMu.Lock()
		afterReplayQSV := store.quotaStateVersion
		store.applyMu.Unlock()
		if afterReplayQSV != initialQSV {
			t.Fatalf("idempotent replay incremented quotaStateVersion: got %d, want %d", afterReplayQSV, initialQSV)
		}
		if diag := store.Diagnostics(); diag.ExpiresAtMs != origExp.UnixMilli() {
			t.Fatalf("idempotent replay altered ExpiresAtMs = %d, want %d", diag.ExpiresAtMs, origExp.UnixMilli())
		}
		if d := store.EvaluateRequest(newReq()); !d.Allowed {
			t.Fatalf("expected request allowed before original expiry, got %+v", d)
		}

		// Equal pubVer=102 with bumped ExpiresAtMs or bumped GeneratedAtMs must be rejected.
		if err := store.Apply(makeSnap(102, t0, t0.Add(90*time.Second))); err == nil || !strings.Contains(err.Error(), "TTL refresh must advance publicationVersion") {
			t.Fatalf("bumped ExpiresAtMs at equal pubVer error = %v", err)
		}
		if err := store.Apply(makeSnap(102, t30, t0.Add(90*time.Second))); err == nil || !strings.Contains(err.Error(), "TTL refresh must advance publicationVersion") {
			t.Fatalf("bumped GeneratedAtMs+ExpiresAtMs at equal pubVer error = %v", err)
		}
		if diag := store.Diagnostics(); diag.DurableRollbackLatched || diag.ExpiresAtMs != origExp.UnixMilli() {
			t.Fatalf("rejected TTL mismatch mutated state: %+v", diag)
		}

		// Advance clock past original ExpiresAtMs -> snapshot expires cleanly.
		setClock(origExp)
		if diag := store.Diagnostics(); !diag.SnapshotExpired {
			t.Fatal("expected SnapshotExpired=true at original ExpiresAtMs")
		}
		if d := store.EvaluateRequest(newReq()); d.Allowed || d.StatusCode != http.StatusServiceUnavailable || d.ErrorCode != "policy_snapshot_expired" {
			t.Fatalf("expired snapshot decision = %+v, want 503 policy_snapshot_expired", d)
		}

		// Advancing publicationVersion to 103 refreshes TTL and restores admission.
		nextExp := origExp.Add(time.Minute)
		if err := store.Apply(makeSnap(103, origExp, nextExp)); err != nil {
			t.Fatalf("Apply(pubVer=103) TTL refresh failed: %v", err)
		}
		store.applyMu.Lock()
		afterRefreshQSV := store.quotaStateVersion
		store.applyMu.Unlock()
		if afterRefreshQSV != initialQSV+1 {
			t.Fatalf("TTL refresh with pubVer=103 quotaStateVersion = %d, want %d", afterRefreshQSV, initialQSV+1)
		}
		if diag := store.Diagnostics(); diag.SnapshotExpired || diag.ExpiresAtMs != nextExp.UnixMilli() {
			t.Fatalf("after pubVer=103 refresh diagnostics = %+v", diag)
		}
		if d := store.EvaluateRequest(newReq()); !d.Allowed {
			t.Fatalf("after pubVer=103 refresh expected allow, got %+v", d)
		}
	})

	t.Run("IdempotentReplayPreservesPendingRevisionSyncRecovery", func(t *testing.T) {
		t.Parallel()

		now := time.UnixMilli(1_700_750_000_000)
		dir := filepath.Join(t.TempDir(), "durable-state")
		key := "sk-r139413-replay-sync"
		store1 := newR1394PubOrderStore(t, func() time.Time { return now }, WithDurableStateDir(dir))

		makeSnap := func(rev, pubVer int64, genAt time.Time) PolicySnapshot {
			return PolicySnapshot{
				SchemaVersion:      PolicySnapshotSchemaVersion,
				InstallationID:     "inst-replay-sync",
				Generation:         "gen-1",
				RestoreEpoch:       1,
				Revision:           rev,
				PublicationVersion: pubVer,
				GeneratedAtMs:      genAt.UnixMilli(),
				ExpiresAtMs:        genAt.Add(time.Minute).UnixMilli(),
				DurableRetain: &PolicySnapshotDurableRetain{
					LiveKeyIDs:         []string{"key-replay-sync"},
					LivePolicyRuleKeys: []string{testPolicyID1 + ":" + testRuleID1},
				},
				Keys: []PolicyKeyEntry{{
					KeyID:     "key-replay-sync",
					KeyDigest: HashAPIKey(key),
					Lifecycle: KeyLifecycleActive,
					RequestQuota: &KeyRequestQuotaSpec{
						PolicyID:       testPolicyID1,
						PolicyRevision: 1,
						Rules: []KeyRequestQuotaRule{{
							RuleID:      testRuleID1,
							Enforcement: QuotaEnforcementHard,
							Durability:  QuotaDurabilityCrashDurable,
							Limit:       2,
							Window:      QuotaWindowSpec{Kind: QuotaWindowKindLifetime},
						}},
					},
				}},
			}
		}
		if err := store1.Apply(makeSnap(1, 101, now)); err != nil {
			t.Fatalf("store1 Apply rev=1 failed: %v", err)
		}
		if d := store1.EvaluateRequest(newR1394SyncedJSONRequest(key, "127.0.0.1", []byte(`{}`), 2, nil, nil)); !d.Allowed {
			t.Fatalf("store1 admit failed: %+v", d)
		}
		store1.durableState.afterMetaRenameBeforeStateRename = func() error {
			return errors.New("simulated crash before state rename")
		}
		snap2 := makeSnap(2, 102, now.Add(time.Second))
		if err := store1.Apply(snap2); err == nil || !strings.Contains(err.Error(), "simulated crash before state rename") {
			t.Fatalf("expected simulated crash on rev=2 Apply, got %v", err)
		}
		_ = store1.Close()

		store2 := newR1394PubOrderStore(t, func() time.Time { return now.Add(2 * time.Second) }, WithDurableStateDir(dir))
		if !store2.durableState.pendingRevisionSync {
			t.Fatal("expected pendingRevisionSync=true on reopen")
		}
		if err := store2.Apply(snap2); err != nil {
			t.Fatalf("catchup Apply(rev=2, pubVer=102) failed: %v", err)
		}
		if store2.Diagnostics().DurablePendingRevisionSync || store2.durableState.hasPendingRevisionBarrier() {
			t.Fatal("expected pendingRevisionSync and barrier to clear after rev=2 apply")
		}
		// Re-arm pendingRevisionSync on already-applied store2 with prev != nil and verify
		// exact idempotent replay at equal PublicationVersion=102 still executes durable sync recovery.
		store2.durableState.mu.Lock()
		store2.durableState.pendingRevisionSync = true
		store2.durableState.pendingRevisionBarrier.Store(true)
		store2.durableState.mu.Unlock()
		store2.applyMu.Lock()
		qsvBefore := store2.quotaStateVersion
		store2.applyMu.Unlock()

		if err := store2.Apply(snap2); err != nil {
			t.Fatalf("idempotent replay Apply(rev=2, pubVer=102) under pendingRevisionSync failed: %v", err)
		}
		store2.applyMu.Lock()
		qsvAfter := store2.quotaStateVersion
		store2.applyMu.Unlock()
		if qsvAfter != qsvBefore {
			t.Fatalf("idempotent replay incremented quotaStateVersion: got %d, want %d", qsvAfter, qsvBefore)
		}
		if store2.Diagnostics().DurablePendingRevisionSync || store2.durableState.hasPendingRevisionBarrier() {
			t.Fatal("idempotent replay failed to clear pendingRevisionSync / barrier")
		}
		if d := store2.EvaluateRequest(newR1394SyncedJSONRequest(key, "127.0.0.1", []byte(`{}`), 2, nil, nil)); !d.Allowed {
			t.Fatalf("expected second durable quota request allowed (counter preserved at 1/2), got %+v", d)
		}
	})
}
