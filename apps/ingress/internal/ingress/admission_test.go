package ingress

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"
)

func committedProjection() FreshRouteState {
	return FreshRouteState{InstallationID: "install-one", Generation: "generation-one", OperationID: "fresh-operation", Revision: 3, Target: "/control", InferenceTarget: "/inference", Committed: true, InferenceCommitted: true}
}

func admittedReply(state FreshRouteState) FreshAuthority {
	return FreshAuthority{
		FreshRouteState: state,
		GatewayAdmission: &GatewayAdmission{
			InstallationID: state.InstallationID,
			Generation:     state.Generation,
			Admitted:       true,
		},
	}
}

func TestFreshAuthorityAdmissionRequiresConsistentCommittedBinding(t *testing.T) {
	state := committedProjection()
	pending := state
	pending.Committed = false
	mutate := func(change func(*FreshAuthority)) func() FreshAuthority {
		return func() FreshAuthority {
			reply := admittedReply(state)
			change(&reply)
			return reply
		}
	}
	for _, test := range []struct {
		name    string
		reply   func() FreshAuthority
		current FreshRouteState
		want    bool
	}{
		{name: "positive", reply: func() FreshAuthority { return admittedReply(state) }, current: state, want: true},
		{name: "older-manager-without-admission", reply: func() FreshAuthority { return FreshAuthority{FreshRouteState: state} }, current: state},
		{name: "manager-denied", reply: mutate(func(r *FreshAuthority) { r.GatewayAdmission.Admitted = false }), current: state},
		{name: "admission-installation-mismatch", reply: mutate(func(r *FreshAuthority) { r.GatewayAdmission.InstallationID = "other-install" }), current: state},
		{name: "admission-generation-mismatch", reply: mutate(func(r *FreshAuthority) { r.GatewayAdmission.Generation = "other-generation" }), current: state},
		{name: "projection-target-mismatch", reply: mutate(func(r *FreshAuthority) { r.Target = "/other-control" }), current: state},
		{name: "projection-revision-mismatch", reply: mutate(func(r *FreshAuthority) { r.Revision++ }), current: state},
		{name: "projection-not-committed", reply: func() FreshAuthority { return admittedReply(pending) }, current: pending},
		{name: "empty-projection", reply: func() FreshAuthority { return admittedReply(FreshRouteState{}) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			admission, ok := test.reply().AdmittedFor(test.current)
			if ok != test.want {
				t.Fatalf("AdmittedFor = %v, want %v", ok, test.want)
			}
			if ok && (admission.InstallationID != test.current.InstallationID || admission.Generation != test.current.Generation) {
				t.Fatalf("admission is not bound to the projection: %+v", admission)
			}
		})
	}
}

func TestGatewayAdmitterRequiresPositiveAnswerAndReconfirmsAfterTTL(t *testing.T) {
	routes := &FreshRoutes{}
	routes.state = committedProjection()
	var answer atomic.Value
	answer.Store(admittedReply(routes.State()))
	var queries atomic.Int32
	var fail atomic.Bool
	admitter := NewGatewayAdmitter(routes, func(context.Context) (FreshAuthority, error) {
		queries.Add(1)
		if fail.Load() {
			return FreshAuthority{}, errors.New("Manager unreachable")
		}
		return answer.Load().(FreshAuthority), nil
	}, 15*time.Second)
	now := time.Unix(1_700_000_000, 0)
	admitter.now = func() time.Time { return now }

	if !admitter.Admitted(t.Context()) {
		t.Fatal("positive Manager answer not admitted")
	}
	// One positive answer is reused inside its TTL.
	now = now.Add(14 * time.Second)
	if !admitter.Admitted(t.Context()) || queries.Load() != 1 {
		t.Fatalf("positive answer not cached: queries=%d", queries.Load())
	}
	// TTL expiry re-reads Manager; a withdrawn answer closes the Gateway.
	answer.Store(FreshAuthority{FreshRouteState: routes.State()})
	now = now.Add(2 * time.Second)
	if admitter.Admitted(t.Context()) || queries.Load() != 2 {
		t.Fatalf("expired answer still admitted: queries=%d", queries.Load())
	}
	// The negative answer is also bounded, then a fresh positive reopens.
	answer.Store(admittedReply(routes.State()))
	now = now.Add(DefaultGatewayAdmissionDeniedTTL)
	if !admitter.Admitted(t.Context()) {
		t.Fatal("recovered Manager answer not admitted")
	}
	// An unreachable Manager never admits.
	now = now.Add(time.Minute)
	fail.Store(true)
	if admitter.Admitted(t.Context()) {
		t.Fatal("Manager outage admitted Gateway traffic")
	}
}

func TestGatewayAdmitterWithdrawsWhenProjectionChanges(t *testing.T) {
	routes := &FreshRoutes{}
	routes.state = committedProjection()
	var queries atomic.Int32
	admitter := NewGatewayAdmitter(routes, func(context.Context) (FreshAuthority, error) {
		queries.Add(1)
		return FreshAuthority{FreshRouteState: routes.State()}, nil
	}, time.Minute)
	now := time.Unix(1_700_000_000, 0)
	admitter.now = func() time.Time { return now }
	if admitter.Admitted(t.Context()) {
		t.Fatal("projection with a non-admitting Manager answer was admitted")
	}
	// A negative answer is cached, so the second read stays closed.
	if admitter.Admitted(t.Context()) || queries.Load() != 1 {
		t.Fatalf("negative answer not cached: queries=%d", queries.Load())
	}
	// Losing the projection closes immediately, before any TTL.
	routes.state = FreshRouteState{}
	now = now.Add(2 * DefaultGatewayAdmissionDeniedTTL)
	if admitter.Admitted(t.Context()) || queries.Load() != 1 {
		t.Fatal("absent projection admitted Gateway traffic")
	}
}

func TestGatewayAdmitterNeverAdmitsWithoutLiveInputs(t *testing.T) {
	query := func(context.Context) (FreshAuthority, error) {
		return admittedReply(committedProjection()), nil
	}
	routes := &FreshRoutes{}
	routes.state = committedProjection()
	if (*GatewayAdmitter)(nil).Admitted(t.Context()) {
		t.Fatal("nil admitter admitted")
	}
	if NewGatewayAdmitter(nil, query, time.Minute).Admitted(t.Context()) {
		t.Fatal("admitter without routes admitted")
	}
	if NewGatewayAdmitter(routes, nil, time.Minute).Admitted(t.Context()) {
		t.Fatal("admitter without Manager query admitted")
	}
	if NewGatewayAdmitter(routes, query, 0).Admitted(t.Context()) {
		t.Fatal("admitter without a bounded TTL admitted")
	}
	if got := NewGatewayAdmitter(routes, query, time.Minute).queryTimeout; got != DefaultGatewayAdmissionQueryTimeout {
		t.Fatalf("Manager read bound = %s, want %s", got, DefaultGatewayAdmissionQueryTimeout)
	}
}

func TestGatewayAdmitterCancelledCallerSkipsBusyLock(t *testing.T) {
	routes := &FreshRoutes{state: committedProjection()}
	admitter := NewGatewayAdmitter(routes, func(context.Context) (FreshAuthority, error) {
		t.Error("cancelled caller queried Manager")
		return FreshAuthority{}, nil
	}, time.Minute)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	admitter.refreshMu.Lock()
	done := make(chan bool, 1)
	go func() { done <- admitter.Admitted(ctx) }()
	select {
	case admitted := <-done:
		admitter.refreshMu.Unlock()
		if admitted {
			t.Fatal("cancelled caller admitted")
		}
	case <-time.After(time.Second):
		admitter.refreshMu.Unlock()
		<-done
		t.Fatal("cancelled caller waited for the admission lock")
	}
}

type admissionWaitContext struct {
	context.Context
	checked chan struct{}
}

func (c admissionWaitContext) Err() error {
	// Capture the live result before letting the test cancel the waiter.
	err := c.Context.Err()
	if err == nil {
		select {
		case c.checked <- struct{}{}:
		default:
		}
	}
	return err
}

func TestGatewayAdmitterCancellationWhileWaiting(t *testing.T) {
	routes := &FreshRoutes{state: committedProjection()}
	queries := 0
	admitter := NewGatewayAdmitter(routes, func(context.Context) (FreshAuthority, error) {
		queries++
		return admittedReply(routes.State()), nil
	}, time.Minute)
	// Cold cache: a waiter cancelled while blocked on refreshMu must not query Manager.
	ctx, cancel := context.WithCancel(t.Context())
	waiter := admissionWaitContext{Context: ctx, checked: make(chan struct{}, 1)}
	admitter.refreshMu.Lock()
	done := make(chan bool, 1)
	go func() { done <- admitter.Admitted(waiter) }()
	select {
	case <-waiter.checked:
	case <-time.After(time.Second):
		cancel()
		admitter.refreshMu.Unlock()
		<-done
		t.Fatal("waiter did not check cancellation before locking")
	}
	cancel()
	admitter.refreshMu.Unlock()
	if admitted := <-done; admitted || queries != 0 {
		t.Fatalf("cancelled waiter: admitted=%v queries=%d, want false and 0", admitted, queries)
	}
	if !admitter.Admitted(t.Context()) || queries != 1 {
		t.Fatalf("next live caller should warm cache with one shared refresh, queries=%d", queries)
	}
	// Warm cache: a live caller reads lock-free even while refreshMu is held,
	// while an already-cancelled caller is still denied without querying Manager.
	admitter.refreshMu.Lock()
	if !admitter.Admitted(t.Context()) || queries != 1 {
		admitter.refreshMu.Unlock()
		t.Fatalf("warm cache live caller should reuse lock-free snapshot, queries=%d", queries)
	}
	cancelledCtx, cancelWarm := context.WithCancel(t.Context())
	cancelWarm()
	if admitter.Admitted(cancelledCtx) || queries != 1 {
		admitter.refreshMu.Unlock()
		t.Fatalf("cancelled warm-cache caller should be denied without querying, queries=%d", queries)
	}
	admitter.refreshMu.Unlock()
}

func TestCancelledCallerNeverDeniesTheNextCaller(t *testing.T) {
	routes := &FreshRoutes{}
	routes.state = committedProjection()
	callerCtx, cancelCaller := context.WithCancel(t.Context())
	var attempts atomic.Int32
	var queryCtxCancelled atomic.Bool
	query := func(ctx context.Context) (FreshAuthority, error) {
		if attempts.Add(1) == 1 {
			// The triggering client leaves while the shared refresh is running.
			cancelCaller()
			time.Sleep(10 * time.Millisecond)
			queryCtxCancelled.Store(ctx.Err() != nil)
			return FreshAuthority{}, MarkTransientAdmissionError(errors.New("Manager unavailable"))
		}
		return admittedReply(routes.State()), nil
	}
	admitter := NewGatewayAdmitter(routes, query, time.Minute)
	admitter.queryTimeout = 200 * time.Millisecond
	if admitter.Admitted(callerCtx) {
		t.Fatal("failed Manager read admitted Gateway traffic")
	}
	if queryCtxCancelled.Load() {
		t.Fatal("the shared refresh inherited the departed caller's context")
	}
	// The abandoned attempt must not have cached a denial: the next caller
	// re-reads Manager immediately and is admitted.
	if !admitter.Admitted(t.Context()) || attempts.Load() != 2 {
		t.Fatalf("departed caller closed the Gateway for the next caller: attempts=%d", attempts.Load())
	}
}

func TestGatewayAdmitterMixedWaitersAfterFailedRefresh(t *testing.T) {
	for _, tc := range []struct {
		name          string
		cancelTrigger bool
		wantQueries   int32
	}{
		{"departed trigger allows immediate retry", true, 2},
		{"live trigger protects denial window", false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			routes := &FreshRoutes{state: committedProjection()}
			trigger, cancelTrigger := context.WithCancel(t.Context())
			defer cancelTrigger()
			queued, cancelQueued := context.WithCancel(t.Context())
			defer cancelQueued()
			started := make(chan struct{})
			release := make(chan struct{})
			var queries atomic.Int32
			admitter := NewGatewayAdmitter(routes, func(ctx context.Context) (FreshAuthority, error) {
				if queries.Add(1) == 1 {
					close(started)
					select {
					case <-release:
					case <-t.Context().Done():
						return FreshAuthority{}, t.Context().Err()
					}
					if ctx.Err() != nil {
						t.Error("trigger cancellation reached the shared Manager read")
					}
					return FreshAuthority{}, MarkTransientAdmissionError(errors.New("Manager unavailable"))
				}
				return admittedReply(routes.State()), nil
			}, time.Minute)
			now := time.Unix(1_700_000_000, 0)
			admitter.now = func() time.Time { return now }

			start := func(ctx context.Context) <-chan bool {
				done := make(chan bool, 1)
				go func() { done <- admitter.Admitted(ctx) }()
				return done
			}
			await := func(signal <-chan struct{}) {
				t.Helper()
				select {
				case <-signal:
				case <-time.After(time.Second):
					t.Fatal("timed out staging the in-flight refresh and its waiters")
				}
			}
			first := start(trigger)
			await(started)
			// Both callers pass the initial cancellation check while the first
			// Manager read holds the lock. Either waiter may acquire it next.
			departing := admissionWaitContext{Context: queued, checked: make(chan struct{}, 1)}
			live := admissionWaitContext{Context: t.Context(), checked: make(chan struct{}, 1)}
			cancelledDone, liveDone := start(departing), start(live)
			await(departing.checked)
			await(live.checked)
			cancelQueued()
			if tc.cancelTrigger {
				cancelTrigger()
			}
			close(release)
			triggerOK, cancelledOK, liveOK := <-first, <-cancelledDone, <-liveDone
			if triggerOK || cancelledOK || liveOK != tc.cancelTrigger || queries.Load() != tc.wantQueries {
				t.Fatalf("admission: trigger=%v cancelled=%v live=%v queries=%d", triggerOK, cancelledOK, liveOK, queries.Load())
			}
			if !tc.cancelTrigger {
				// Neither caller may refresh or extend the original denial window.
				now = now.Add(DefaultGatewayAdmissionDeniedTTL - time.Nanosecond)
				if admitter.Admitted(queued) || admitter.Admitted(t.Context()) || queries.Load() != 1 {
					t.Fatalf("refreshed before denial expired: queries=%d", queries.Load())
				}
				now = now.Add(time.Nanosecond)
			}
			// Reuse the successful retry, or recover exactly at denial expiry.
			if !admitter.Admitted(t.Context()) || queries.Load() != 2 {
				t.Fatalf("expected recovery in two Manager reads, got %d", queries.Load())
			}
		})
	}
}

func TestSlowManagerRefreshStaysBounded(t *testing.T) {
	routes := &FreshRoutes{}
	routes.state = committedProjection()
	var attempts atomic.Int32
	query := func(ctx context.Context) (FreshAuthority, error) {
		attempts.Add(1)
		<-ctx.Done()
		return FreshAuthority{}, ctx.Err()
	}
	admitter := NewGatewayAdmitter(routes, query, time.Minute)
	admitter.queryTimeout = 30 * time.Millisecond
	if admitter.queryTimeout != 30*time.Millisecond {
		t.Fatal("test did not bound the Manager read")
	}
	started := time.Now()
	if admitter.Admitted(t.Context()) {
		t.Fatal("hung Manager read admitted Gateway traffic")
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("hung Manager read was not bounded: %s", elapsed)
	}
	if attempts.Load() != 1 {
		t.Fatalf("hung Manager read attempted %d times", attempts.Load())
	}
}

func TestHandlerAdmitsFreshGatewayTrafficOnlyWhileManagerAdmits(t *testing.T) {
	manager := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	defer manager.Close()
	var gatewayHits atomic.Int32
	var authorization atomic.Value
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gatewayHits.Add(1)
		authorization.Store(r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusOK)
	}))
	defer gateway.Close()
	managerURL, err := url.Parse(manager.URL)
	if err != nil {
		t.Fatal(err)
	}
	gatewayURL, err := url.Parse(gateway.URL)
	if err != nil {
		t.Fatal(err)
	}
	routes := &FreshRoutes{}
	routes.state = committedProjection()
	reply := &atomic.Pointer[FreshAuthority]{}
	initial := admittedReply(committedProjection())
	reply.Store(&initial)
	var failing atomic.Bool
	var queries atomic.Int32
	admitter := NewGatewayAdmitter(routes, func(context.Context) (FreshAuthority, error) {
		queries.Add(1)
		if failing.Load() {
			return FreshAuthority{}, errors.New("Manager unreachable")
		}
		return *reply.Load(), nil
	}, 15*time.Second)
	now := time.Unix(1_700_000_000, 0)
	admitter.now = func() time.Time { return now }
	handler := NewFreshHandler(routes, managerURL, gatewayURL, log.New(io.Discard, "", 0), nil)
	handler.EnableFreshGatewayAdmission(admitter.Admitted)
	request := func() int {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/inference/v1/responses", nil)
		req.Header.Set("Authorization", "Bearer cpamp_sk_client")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w.Code
	}

	if code := request(); code != http.StatusOK || gatewayHits.Load() != 1 || authorization.Load() != "Bearer cpamp_sk_client" {
		t.Fatalf("admitted request status=%d hits=%d auth=%v", code, gatewayHits.Load(), authorization.Load())
	}
	// The positive answer survives its TTL without another Manager read.
	now = now.Add(14 * time.Second)
	if code := request(); code != http.StatusOK || queries.Load() != 1 {
		t.Fatalf("cached admission status=%d queries=%d", code, queries.Load())
	}
	// TTL expiry re-reads Manager; a withdrawn answer closes the Gateway.
	withdrawn := FreshAuthority{FreshRouteState: committedProjection()}
	reply.Store(&withdrawn)
	now = now.Add(2 * time.Second)
	if code := request(); code != http.StatusServiceUnavailable || gatewayHits.Load() != 2 {
		t.Fatalf("withdrawn admission forwarded: status=%d hits=%d", code, gatewayHits.Load())
	}
	// The negative answer is bounded, then a fresh positive reopens Gateway.
	reply.Store(&initial)
	now = now.Add(DefaultGatewayAdmissionDeniedTTL)
	if code := request(); code != http.StatusOK || gatewayHits.Load() != 3 {
		t.Fatalf("recovered admission status=%d hits=%d", code, gatewayHits.Load())
	}
	// A projection that no longer matches the Manager answer closes at once,
	// without waiting for the TTL.
	changed := committedProjection()
	changed.Generation = "generation-two"
	routes.state = changed
	if code := request(); code != http.StatusServiceUnavailable || gatewayHits.Load() != 3 {
		t.Fatalf("changed projection forwarded: status=%d hits=%d", code, gatewayHits.Load())
	}
	// An unreachable Manager never admits.
	routes.state = committedProjection()
	failing.Store(true)
	now = now.Add(2 * DefaultGatewayAdmissionDeniedTTL)
	if code := request(); code != http.StatusServiceUnavailable || gatewayHits.Load() != 3 {
		t.Fatalf("Manager outage forwarded: status=%d hits=%d", code, gatewayHits.Load())
	}
	// Losing the projection closes Gateway even with a cached positive answer.
	failing.Store(false)
	now = now.Add(2 * DefaultGatewayAdmissionDeniedTTL)
	if code := request(); code != http.StatusOK {
		t.Fatalf("restored projection status=%d", code)
	}
	routes.state = FreshRouteState{}
	if code := request(); code != http.StatusServiceUnavailable || gatewayHits.Load() != 4 {
		t.Fatalf("absent projection forwarded: status=%d hits=%d", code, gatewayHits.Load())
	}
}

func TestHandlerAdmissionNeverForwardsManagementOrPrivatePaths(t *testing.T) {
	var managerPaths, gatewayHits atomic.Int32
	manager := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		managerPaths.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer manager.Close()
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		gatewayHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer gateway.Close()
	managerURL, err := url.Parse(manager.URL)
	if err != nil {
		t.Fatal(err)
	}
	gatewayURL, err := url.Parse(gateway.URL)
	if err != nil {
		t.Fatal(err)
	}
	routes := &FreshRoutes{}
	routes.state = committedProjection()
	handler := NewFreshHandler(routes, managerURL, gatewayURL, log.New(io.Discard, "", 0), nil)
	handler.EnableFreshGatewayAdmission(func(context.Context) bool { return true })

	for _, test := range []struct {
		target string
		want   int
	}{
		{target: "/v0/management/config", want: http.StatusNotFound},
		{target: "/management.html", want: http.StatusNotFound},
		{target: "/usage-service/config", want: http.StatusNotFound},
		{target: "/v8/management/config", want: http.StatusNotFound},
		{target: "/v8/management/config/access/api-keys", want: http.StatusNotFound},
		{target: "/v8/management/config/api-keys", want: http.StatusNotFound},
		{target: "/v8/management/config/api-keys/claude", want: http.StatusNotFound},
		{target: "/v8%2fmanagement%2fconfig", want: http.StatusNotFound},
		{target: FreshRoutingAuthorityPath, want: http.StatusNotFound},
		{target: FreshRoutingControlPath, want: http.StatusNotFound},
	} {
		req := httptest.NewRequest(http.MethodGet, test.target, nil)
		req.Header.Set("Authorization", "Bearer cpa-management-looking-secret")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != test.want {
			t.Fatalf("%s status = %d, want %d", test.target, w.Code, test.want)
		}
	}
	if gatewayHits.Load() != 0 {
		t.Fatalf("management/private path reached Gateway: %d", gatewayHits.Load())
	}
	if managerPaths.Load() != 0 {
		t.Fatalf("unprefixed management path reached Manager: %d", managerPaths.Load())
	}
	// The same handler still forwards ordinary model traffic once admitted.
	req := httptest.NewRequest(http.MethodPost, "/inference/v1/chat/completions", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK || gatewayHits.Load() != 1 {
		t.Fatalf("model traffic status=%d hits=%d", w.Code, gatewayHits.Load())
	}
}

func TestGatewayAdmitterTransientTransportFailurePreservesUnexpiredPositiveSnapshot(t *testing.T) {
	routes := &FreshRoutes{}
	state := committedProjection()
	routes.state = state

	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	var mode atomic.Int32 // 0 = positive, 1 = transport error, 2 = explicit denial

	admitter := NewGatewayAdmitter(routes, func(context.Context) (FreshAuthority, error) {
		switch mode.Load() {
		case 0:
			return FreshAuthority{
				FreshRouteState: state,
				GatewayAdmission: &GatewayAdmission{
					Admitted:       true,
					InstallationID: state.InstallationID,
					Generation:     state.Generation,
				},
			}, nil
		case 1:
			return FreshAuthority{}, MarkTransientAdmissionError(errors.New("manager dial timeout"))
		default:
			return FreshAuthority{
				FreshRouteState: state,
				GatewayAdmission: &GatewayAdmission{
					Admitted:       false,
					InstallationID: state.InstallationID,
					Generation:     state.Generation,
				},
			}, nil
		}
	}, 15*time.Second)
	admitter.now = func() time.Time { return now }

	// Initial positive admission establishes a 15s TTL window.
	if !admitter.Admitted(context.Background()) {
		t.Fatal("expected initial positive admission")
	}
	if got := admitter.RefreshFailures(); got != 0 {
		t.Fatalf("RefreshFailures() = %d, want 0", got)
	}

	// At t+7s, Manager experiences a transient transport failure during background Refresh.
	// The unexpired positive snapshot must be preserved without extending its original 15s expiry.
	now = now.Add(7 * time.Second)
	mode.Store(1)
	if !admitter.Refresh(context.Background()) {
		t.Fatal("expected transient transport failure to retain unexpired positive snapshot")
	}
	if got := admitter.RefreshFailures(); got != 1 {
		t.Fatalf("RefreshFailures() = %d, want 1", got)
	}
	if !admitter.Admitted(context.Background()) {
		t.Fatal("expected Admitted() to remain true before original 15s TTL expires")
	}

	// At t+14s (still before original 15s expiry), still admitted.
	now = now.Add(7 * time.Second)
	if !admitter.Admitted(context.Background()) {
		t.Fatal("expected Admitted() to remain true at t+14s")
	}

	// At t+15s (original TTL expired, never extended by the t+7s failed refresh),
	// Manager is still unreachable -> must fail closed.
	now = now.Add(1 * time.Second)
	if admitter.Admitted(context.Background()) {
		t.Fatal("expected Admitted() to fail closed once original 15s TTL expires")
	}
	if got := admitter.RefreshFailures(); got != 2 {
		t.Fatalf("RefreshFailures() = %d, want 2", got)
	}

	// Advance past deniedTTL and restore positive admission, then test explicit denial.
	now = now.Add(2 * time.Second)
	mode.Store(0)
	if !admitter.Admitted(context.Background()) {
		t.Fatal("expected admission to recover once Manager returns positive")
	}

	// Explicit denial at t+1s must revoke immediately without waiting for 15s TTL.
	now = now.Add(1 * time.Second)
	mode.Store(2)
	if admitter.Refresh(context.Background()) {
		t.Fatal("expected explicit denial to revoke immediately")
	}
	if admitter.Admitted(context.Background()) {
		t.Fatal("expected Admitted() to be false immediately after explicit denial")
	}
	if got := admitter.RefreshFailures(); got != 3 {
		t.Fatalf("RefreshFailures() = %d, want 3", got)
	}
}

func TestGatewayAdmitterNonTransientErrorRevokesImmediately(t *testing.T) {
	routes := &FreshRoutes{}
	state := committedProjection()
	routes.state = state
	now := time.Date(2026, 4, 21, 10, 0, 0, 0, time.UTC)
	var mode atomic.Int32
	admitter := NewGatewayAdmitter(routes, func(context.Context) (FreshAuthority, error) {
		if mode.Load() == 0 {
			return FreshAuthority{
				FreshRouteState: state,
				GatewayAdmission: &GatewayAdmission{
					Admitted:       true,
					InstallationID: state.InstallationID,
					Generation:     state.Generation,
				},
			}, nil
		}
		return FreshAuthority{}, errors.New("non-transient authority error")
	}, 15*time.Second)
	admitter.now = func() time.Time { return now }

	if !admitter.Admitted(context.Background()) {
		t.Fatal("expected initial positive admission")
	}
	now = now.Add(1 * time.Second)
	mode.Store(1)
	if admitter.Refresh(context.Background()) {
		t.Fatal("expected non-transient error to revoke immediately")
	}
	if admitter.Admitted(context.Background()) {
		t.Fatal("expected Admitted() to be false immediately after non-transient error")
	}
}

func TestGatewayAdmitterNonTransientErrorWithCancelledCallerCachesDenialAndRevokes(t *testing.T) {
	routes := &FreshRoutes{}
	state := committedProjection()
	routes.state = state
	now := time.Date(2026, 4, 21, 10, 0, 0, 0, time.UTC)
	var mode atomic.Int32
	var attempts atomic.Int32
	var revocations atomic.Int32

	callerCtx, cancelCaller := context.WithCancel(context.Background())
	admitter := NewGatewayAdmitter(routes, func(ctx context.Context) (FreshAuthority, error) {
		attempts.Add(1)
		if mode.Load() == 0 {
			return FreshAuthority{
				FreshRouteState: state,
				GatewayAdmission: &GatewayAdmission{
					Admitted:       true,
					InstallationID: state.InstallationID,
					Generation:     state.Generation,
				},
			}, nil
		}
		cancelCaller()
		if ctx.Err() != nil {
			return FreshAuthority{}, errors.New("unexpected query cancellation")
		}
		return FreshAuthority{}, errors.New("manager returned 404")
	}, 15*time.Second)
	admitter.now = func() time.Time { return now }
	admitter.SetRevocationHook(func() { revocations.Add(1) })

	if !admitter.Admitted(context.Background()) {
		t.Fatal("expected initial positive admission")
	}

	// Advance past TTL so Admitted performs a live Manager read while caller cancels.
	now = now.Add(16 * time.Second)
	mode.Store(1)
	if admitter.Admitted(callerCtx) {
		t.Fatal("expected non-transient denial to return false")
	}
	if revocations.Load() != 1 {
		t.Fatalf("revocations = %d, want 1", revocations.Load())
	}
	if attempts.Load() != 2 {
		t.Fatalf("attempts = %d, want 2", attempts.Load())
	}

	// Because non-transient errors are authoritative, the denial must be cached
	// for deniedTTL and subsequent callers must fail fast without re-querying.
	if admitter.Admitted(context.Background()) {
		t.Fatal("expected cached non-transient denial within deniedTTL")
	}
	if attempts.Load() != 2 {
		t.Fatalf("attempts after cached denial = %d, want 2", attempts.Load())
	}
}

func TestGatewayAdmitterExpiredSnapshotTransientFailureWithCancelledCallerRevokes(t *testing.T) {
	routes := &FreshRoutes{}
	state := committedProjection()
	routes.state = state
	now := time.Date(2026, 4, 21, 10, 0, 0, 0, time.UTC)
	var mode atomic.Int32
	var attempts atomic.Int32
	var revocations atomic.Int32

	callerCtx, cancelCaller := context.WithCancel(context.Background())
	admitter := NewGatewayAdmitter(routes, func(context.Context) (FreshAuthority, error) {
		attempts.Add(1)
		switch mode.Load() {
		case 0:
			return FreshAuthority{
				FreshRouteState: state,
				GatewayAdmission: &GatewayAdmission{
					Admitted:       true,
					InstallationID: state.InstallationID,
					Generation:     state.Generation,
				},
			}, nil
		case 1:
			cancelCaller()
			return FreshAuthority{}, MarkTransientAdmissionError(errors.New("transient manager timeout"))
		default:
			return FreshAuthority{
				FreshRouteState: state,
				GatewayAdmission: &GatewayAdmission{
					Admitted:       true,
					InstallationID: state.InstallationID,
					Generation:     state.Generation,
				},
			}, nil
		}
	}, 15*time.Second)
	admitter.now = func() time.Time { return now }
	admitter.SetRevocationHook(func() { revocations.Add(1) })

	if !admitter.Admitted(context.Background()) {
		t.Fatal("expected initial positive admission")
	}

	// Expire the cached positive snapshot, then trigger a transient failure on a cancelled caller.
	now = now.Add(16 * time.Second)
	mode.Store(1)
	if admitter.Admitted(callerCtx) {
		t.Fatal("expected expired transient failure to fail closed")
	}
	if revocations.Load() != 1 {
		t.Fatalf("revocations = %d, want 1 after expired transient failure", revocations.Load())
	}

	// Denial must NOT be cached for transient failure with a cancelled caller,
	// so recovery succeeds immediately without waiting for deniedTTL.
	mode.Store(2)
	if !admitter.Admitted(context.Background()) || attempts.Load() != 3 {
		t.Fatalf("expected immediate recovery after transient failure, attempts=%d", attempts.Load())
	}
}

func TestGatewayAdmitterUncommittedProjectionInAdmittedTriggersRevocation(t *testing.T) {
	routes := &FreshRoutes{}
	state := committedProjection()
	routes.state = state
	admitter := NewGatewayAdmitter(routes, func(context.Context) (FreshAuthority, error) {
		return admittedReply(state), nil
	}, time.Minute)

	var revocations atomic.Int32
	admitter.SetRevocationHook(func() { revocations.Add(1) })

	if !admitter.Admitted(context.Background()) {
		t.Fatal("expected initial admission")
	}

	// Transition to uncommitted projection -> Admitted must revoke immediately before returning false.
	routes.mu.Lock()
	routes.state.Committed = false
	routes.mu.Unlock()
	if admitter.Admitted(context.Background()) {
		t.Fatal("expected uncommitted projection to deny admission")
	}
	if revocations.Load() != 1 {
		t.Fatalf("revocations on uncommitted projection = %d, want 1", revocations.Load())
	}

	// Empty installation/generation must also invoke revocation hook.
	routes.mu.Lock()
	routes.state = FreshRouteState{}
	routes.mu.Unlock()
	if admitter.Admitted(context.Background()) {
		t.Fatal("expected empty projection to deny admission")
	}
	if revocations.Load() != 2 {
		t.Fatalf("revocations on empty projection = %d, want 2", revocations.Load())
	}
}

func TestGatewayAdmitterRefreshReReadsStateHandlesNilCtxAndCancelsOnStartShutdown(t *testing.T) {
	routes := &FreshRoutes{}
	s1 := committedProjection()
	s2 := s1
	s2.Generation = "gen-2"
	routes.state = s1

	// 1. Refresh(nil) and Admitted(nil) must not panic.
	admitter := NewGatewayAdmitter(routes, func(context.Context) (FreshAuthority, error) {
		return admittedReply(routes.State()), nil
	}, time.Minute)
	if !admitter.Admitted(nil) {
		t.Fatal("Admitted(nil) expected true")
	}
	if !admitter.Refresh(nil) {
		t.Fatal("Refresh(nil) expected true")
	}

	// 2. Refresh waiting on refreshMu must re-read routes.State() after acquiring
	// refreshMu so a generation transition does not falsely revoke S2.
	var revocations atomic.Int32
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var callNum atomic.Int32
	admitter2 := NewGatewayAdmitter(routes, func(context.Context) (FreshAuthority, error) {
		n := callNum.Add(1)
		if n == 1 {
			close(firstStarted)
			<-releaseFirst
		}
		return admittedReply(routes.State()), nil
	}, time.Minute)
	admitter2.SetRevocationHook(func() { revocations.Add(1) })

	done1 := make(chan bool, 1)
	go func() { done1 <- admitter2.Refresh(context.Background()) }()
	<-firstStarted

	// Queue a second Refresh while state transitions from s1 -> s2.
	done2 := make(chan bool, 1)
	go func() { done2 <- admitter2.Refresh(context.Background()) }()
	time.Sleep(15 * time.Millisecond)
	routes.mu.Lock()
	routes.state = s2
	routes.mu.Unlock()
	close(releaseFirst)

	<-done1
	if !<-done2 {
		t.Fatal("queued Refresh after generation switch should admit s2 without false mismatch")
	}
	if !admitter2.IsCurrentlyAdmitted() {
		t.Fatal("expected admitter2 admitted for s2")
	}

	// 3. Start background refresh must cancel in-flight query when ctx cancels.
	queryStarted := make(chan struct{}, 1)
	queryCanceled := make(chan struct{}, 1)
	admitter3 := NewGatewayAdmitter(routes, func(qctx context.Context) (FreshAuthority, error) {
		select {
		case queryStarted <- struct{}{}:
		default:
		}
		<-qctx.Done()
		select {
		case queryCanceled <- struct{}{}:
		default:
		}
		return FreshAuthority{}, qctx.Err()
	}, 400*time.Millisecond)
	admitter3.queryTimeout = 5 * time.Second

	startCtx, cancelStart := context.WithCancel(context.Background())
	admitter3.Start(startCtx)
	select {
	case <-queryStarted:
	case <-time.After(2 * time.Second):
		cancelStart()
		t.Fatal("timed out waiting for background refresh query to start")
	}
	cancelStart()
	select {
	case <-queryCanceled:
	case <-time.After(time.Second):
		t.Fatal("expected in-flight Start refresh query to cancel immediately on ctx shutdown")
	}
}
