package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/bootstrap"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/httpapi"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/freshstore"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/sqlite"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/security"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/freshrouting"
	freshstrategy "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/freshstrategy"
)

func TestGovernanceRefreshWakeupCoalescedHTTPAndHandlerIntegration(t *testing.T) {
	// 1. Unit test HTTPDriver.NotifyGovernanceRefresh + coalescing notifier against a mock Ingress control server.
	var (
		hitCount  atomic.Int32
		authMu    sync.Mutex
		seenAuths []string
		firstHit  = make(chan struct{}, 1)
		release   = make(chan struct{})
	)
	mockIngress := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != freshrouting.GovernanceRefreshControlPath {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		authMu.Lock()
		seenAuths = append(seenAuths, r.Header.Get("Authorization"))
		authMu.Unlock()
		n := hitCount.Add(1)
		if n == 1 {
			select {
			case firstHit <- struct{}{}:
			default:
			}
			<-release
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"accepted":true}`))
	}))
	defer mockIngress.Close()

	t.Setenv("CPAMP_INGRESS_CONTROL_URL", mockIngress.URL)
	t.Setenv("CPAMP_INGRESS_CONTROL_TOKEN", "test-wakeup-token-123")
	t.Setenv("CPAMP_POLICY_SNAPSHOT_ENABLED", "true")

	notifier := newGovernanceRefreshNotifier(context.Background(), nil)
	defer notifier.Close()

	// Trigger first wakeup, wait until it is in flight, then burst 5 concurrent calls -> must coalesce into exactly 1 follow-up (total 2 requests).
	notifier.Notify()
	select {
	case <-firstHit:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for first wakeup request")
	}
	for range 5 {
		notifier.Notify()
	}
	close(release)

	deadline := time.Now().Add(3 * time.Second)
	for hitCount.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	notifier.Close()
	if got := hitCount.Load(); got != 2 {
		t.Fatalf("coalesced wakeup hitCount = %d, want 2", got)
	}
	authMu.Lock()
	for i, auth := range seenAuths {
		if auth != "Bearer test-wakeup-token-123" {
			t.Fatalf("request %d Authorization = %q, want Bearer test-wakeup-token-123", i, auth)
		}
	}
	authMu.Unlock()

	// 2. Verify freshApplication HTTP governance mutations fire governanceRefreshNotify deterministically.
	app := newInstallationTestApplication(t)
	markFreshProductComplete(t, app)

	var hookCalls atomic.Int32
	app.governanceRefreshNotify = func() {
		hookCalls.Add(1)
	}

	reqID, _ := identity.NewAPIKeyID()
	k1, _, err := app.keys.CreateNamed(context.Background(), string(reqID), "Wakeup Key")
	if err != nil {
		t.Fatal(err)
	}
	keyID := string(k1.Key.ID)

	policiesURL := currentInstallManagementAPIV2Prefix + "cpamp/governance/policies"
	poolsURL := currentInstallManagementAPIV2Prefix + "cpamp/governance/pools"
	globalURL := currentInstallManagementAPIV2Prefix + "cpamp/governance/global"
	restoreURL := currentInstallManagementAPIV2Prefix + "cpamp/governance/restore-epoch"

	before := hookCalls.Load()
	createPol := doAdminJSONReq(t, app, http.MethodPost, policiesURL, `{"name":"Wakeup Policy","traffic":{"maxConcurrent":4}}`)
	if createPol.Code != http.StatusCreated {
		t.Fatalf("create policy = %d %s", createPol.Code, createPol.Body.String())
	}
	var polResp governancePolicyMutationResponse
	if err := json.Unmarshal(createPol.Body.Bytes(), &polResp); err != nil {
		t.Fatal(err)
	}
	if hookCalls.Load() != before+1 {
		t.Fatalf("create policy did not trigger wakeup: before=%d after=%d", before, hookCalls.Load())
	}

	before = hookCalls.Load()
	bindResp := doAdminJSONReq(t, app, http.MethodPut, currentInstallManagementAPIV2Prefix+"cpamp/api-keys/"+keyID+"/policy", `{"policyId":"`+string(polResp.Policy.ID)+`"}`)
	if bindResp.Code != http.StatusOK {
		t.Fatalf("bind policy = %d %s", bindResp.Code, bindResp.Body.String())
	}
	if hookCalls.Load() != before+1 {
		t.Fatalf("bind policy did not trigger wakeup")
	}

	before = hookCalls.Load()
	pauseResp := doAdminJSONReq(t, app, http.MethodPost, currentInstallManagementAPIV2Prefix+"api-keys/"+keyID+"/pause", `{}`)
	if pauseResp.Code != http.StatusOK {
		t.Fatalf("pause key = %d %s", pauseResp.Code, pauseResp.Body.String())
	}
	if hookCalls.Load() != before+1 {
		t.Fatalf("pause key did not trigger wakeup")
	}

	before = hookCalls.Load()
	createPool := doAdminJSONReq(t, app, http.MethodPost, poolsURL, `{"name":"Wakeup Pool","rules":[{"metric":"request","enforcement":"soft","action":"reject","durability":"none","limitValue":10,"window":{"kind":"lifetime"}}]}`)
	if createPool.Code != http.StatusCreated {
		t.Fatalf("create pool = %d %s", createPool.Code, createPool.Body.String())
	}
	var poolResp governancePoolMutationResponse
	if err := json.Unmarshal(createPool.Body.Bytes(), &poolResp); err != nil {
		t.Fatal(err)
	}
	if hookCalls.Load() != before+1 {
		t.Fatalf("create pool did not trigger wakeup")
	}

	before = hookCalls.Load()
	addMember := doAdminJSONReq(t, app, http.MethodPut, poolsURL+"/"+string(poolResp.Pool.ID)+"/members/"+keyID, `{}`)
	if addMember.Code != http.StatusOK && addMember.Code != http.StatusCreated {
		t.Fatalf("add pool member = %d %s", addMember.Code, addMember.Body.String())
	}
	if hookCalls.Load() != before+1 {
		t.Fatalf("add pool member did not trigger wakeup")
	}

	before = hookCalls.Load()
	rmMember := doAdminJSONReq(t, app, http.MethodDelete, poolsURL+"/"+string(poolResp.Pool.ID)+"/members/"+keyID, ``)
	if rmMember.Code != http.StatusOK {
		t.Fatalf("remove pool member = %d %s", rmMember.Code, rmMember.Body.String())
	}
	if hookCalls.Load() != before+1 {
		t.Fatalf("remove pool member did not trigger wakeup")
	}

	before = hookCalls.Load()
	updGlobal := doAdminJSONReq(t, app, http.MethodPut, globalURL, `{"globalTraffic":{"maxConcurrentRequests":128}}`)
	if updGlobal.Code != http.StatusOK {
		t.Fatalf("update global = %d %s", updGlobal.Code, updGlobal.Body.String())
	}
	if hookCalls.Load() != before+1 {
		t.Fatalf("update global did not trigger wakeup")
	}

	before = hookCalls.Load()
	bumpRestore := doAdminJSONReq(t, app, http.MethodPost, restoreURL, `{"minRestoreEpoch":2}`)
	if bumpRestore.Code != http.StatusOK {
		t.Fatalf("bump restore epoch = %d %s", bumpRestore.Code, bumpRestore.Body.String())
	}
	if hookCalls.Load() != before+1 {
		t.Fatalf("bump restore epoch did not trigger wakeup")
	}
}

func TestGovernanceRefreshNotifierCloseAndUpgradeInitErrorCleanup(t *testing.T) {
	t.Setenv("CPAMP_INGRESS_CONTROL_URL", "http://127.0.0.1:18999")
	t.Setenv("CPAMP_INGRESS_CONTROL_TOKEN", "cleanup-token")

	notifier := newGovernanceRefreshNotifier(context.Background(), nil)
	if notifier.onClose == nil {
		t.Fatal("expected default transport notifier to attach onClose cleanup hook")
	}
	notifier.Close()
	if !notifier.closed || notifier.ctx.Err() != context.Canceled {
		t.Fatalf("notifier after Close = (closed=%v, ctxErr=%v), want (true, context.Canceled)", notifier.closed, notifier.ctx.Err())
	}

	st, cfg, _ := seedCompletedManagedUpgradeStore(t, "/upg-cleanup-console", "/upg-cleanup-gw")
	cfg.DataKey = ""
	cfg.DataKeyPath = t.TempDir() // directory read fails inside resolveUpgradeProtector
	serverApp := httpapi.New(cfg, st, nil)
	var canonical *upgradeCanonicalServer
	err := attachCompletedUpgradeRouting(context.Background(), cfg, st, serverApp, nil, upgradeCanonicalDependencies{
		CanonicalOut: &canonical,
	})
	if err == nil {
		t.Fatal("expected attachCompletedUpgradeRouting to fail when DataKeyFile is unreadable")
	}
	if canonical == nil || canonical.governanceRefresh == nil {
		t.Fatalf("expected canonical governanceRefresh notifier to be populated before initCanonicalResources error")
	}
	if !canonical.governanceRefresh.closed || canonical.governanceRefresh.ctx.Err() != context.Canceled {
		t.Fatalf("canonical.governanceRefresh after initCanonicalResources error = (closed=%v, ctxErr=%v), want closed and canceled",
			canonical.governanceRefresh.closed, canonical.governanceRefresh.ctx.Err())
	}
}

func TestGovernanceRefreshWakeupEnsureManagedKeysAndNewManagedComplete(t *testing.T) {
	t.Run("NewManaged complete handler triggers governance refresh", func(t *testing.T) {
		h := newPrefixGateHarness(t)
		ctx := t.Context()

		for _, stage := range []string{"stage1", "stage2"} {
			cur := h.reload(t)
			strat := h.doJSON(t, http.MethodPost, bootstrap.FixedBootstrapAPIPath+"strategy", "Fresh "+h.session, struct {
				Identity         bootstrap.FreshIdentity `json:"identity"`
				ExpectedRevision uint64                  `json:"expectedRevision"`
				freshstrategy.Request
			}{
				Identity:         cur.Operation.Identity,
				ExpectedRevision: cur.Operation.Revision,
				Request:          h.strategyPayload(bootstrap.NewManaged),
			})
			if strat.Code != http.StatusOK {
				t.Fatalf("POST strategy(NewManaged %s) = %d %s", stage, strat.Code, strat.Body.String())
			}
		}
		afterStrat := h.reload(t)
		updated, err := h.app.store.Update(ctx, afterStrat.Operation.Identity, afterStrat.Operation.Revision, func(r *freshstore.Record) error {
			r.Operation.Routing.OperationID = r.Operation.Identity.OperationID
			r.Operation.Routing.Revision = 1
			r.Operation.Routing.Target = "/cpamp-admin"
			r.Operation.Routing.InferenceTarget = "/cpamp-api"
			r.Operation.Routing.Stage = bootstrap.PrefixCommitted
			r.Operation.Routing.Committed = true
			r.Operation.Routing.InferenceCommitted = true
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		h.driver.state = freshrouting.StateFor(updated.Operation)

		var wakeups atomic.Int32
		h.app.governanceRefreshNotify = func() {
			wakeups.Add(1)
		}
		comp := h.doJSON(t, http.MethodPost, "/cpamp-admin/api/v2/complete", "Bearer "+strategyTestAdmin, map[string]any{})
		if comp.Code != http.StatusOK {
			t.Fatalf("POST complete(NewManaged) = %d %s, want 200", comp.Code, comp.Body.String())
		}
		if wakeups.Load() != 1 {
			t.Fatalf("NewManaged complete governance refresh wakeups = %d, want 1", wakeups.Load())
		}
	})

	t.Run("ensureManagedKeysRegistered triggers governance refresh alongside projection wakeup", func(t *testing.T) {
		ctx := t.Context()
		dbPath := filepath.Join(t.TempDir(), "upgrade-managed-reg-wakeup.sqlite")
		db, err := sqlite.Open(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		if err := sqlite.Migrate(db); err != nil {
			t.Fatal(err)
		}
		protector, err := security.NewProtector([]byte("upgrade-managed-reg-wakeup-key32"))
		if err != nil {
			t.Fatal(err)
		}

		migratedSecret := "legacy-v1-wakeup-reg-alpha"
		dest := newManagedDestination(t, migratedSecret)
		destSrv := dest.serve(t)
		nowMS := time.Now().UnixMilli()
		seedUpgradeManagedImportDestination(
			t, db, protector, destSrv.URL, dest.management,
			"embedded-default", 7, 1, []string{migratedSecret}, nowMS,
		)
		recordCompletedUpgradeVerdict(t, db, model.UpgradeVerification{
			TargetMode:   model.UpgradeTargetManaged,
			Domains:      []string{model.UpgradeDomainSourceCopy, model.UpgradeDomainCPAConfig, model.UpgradeDomainIdentity},
			ObservedAtMS: nowMS + 1,
		})

		ws, closeFn, err := newUpgradeAPIKeysHandler(upgradeAPIKeysConfig{
			DB:        db,
			Protector: protector,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(closeFn)

		var projWakeups, govWakeups atomic.Int32
		ws.wakeProjection = func() {
			projWakeups.Add(1)
		}
		ws.notifyGovernanceRefresh = func() {
			govWakeups.Add(1)
		}

		rec, _, err := ws.loadManagedDestination(ctx)
		if err != nil {
			t.Fatalf("loadManagedDestination: %v", err)
		}
		if err := ws.ensureManagedKeysRegistered(ctx, rec, "embedded-default"); err != nil {
			t.Fatalf("ensureManagedKeysRegistered: %v", err)
		}
		if projWakeups.Load() != 1 || govWakeups.Load() != 1 {
			t.Fatalf("ensureManagedKeysRegistered wakeups = (proj=%d, gov=%d), want (1, 1)", projWakeups.Load(), govWakeups.Load())
		}
	})
}

func TestGovernanceControlHandlersSetCacheControlNoStore(t *testing.T) {
	cases := []struct {
		name   string
		method string
		invoke func(w http.ResponseWriter, r *http.Request)
	}{
		{
			name:   "global",
			method: http.MethodGet,
			invoke: func(w http.ResponseWriter, r *http.Request) {
				serveGovernanceGlobal(w, r, nil, false)
			},
		},
		{
			name:   "pools",
			method: http.MethodGet,
			invoke: func(w http.ResponseWriter, r *http.Request) {
				serveGovernancePools(w, r, nil, false, "")
			},
		},
		{
			name:   "policies",
			method: http.MethodGet,
			invoke: func(w http.ResponseWriter, r *http.Request) {
				serveGovernancePolicies(w, r, nil, false, "")
			},
		},
		{
			name:   "restore-epoch",
			method: http.MethodPost,
			invoke: func(w http.ResponseWriter, r *http.Request) {
				serveGovernanceRestoreEpoch(w, r, nil, false)
			},
		},
		{
			name:   "key-policy-binding",
			method: http.MethodPut,
			invoke: func(w http.ResponseWriter, r *http.Request) {
				serveClientKeyPolicyBinding(w, r, nil, false, "0123456789abcdef0123456789abcdef")
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(tc.method, "/governance", nil)
			tc.invoke(rec, req)
			if got := rec.Header().Get("Cache-Control"); got != "no-store" {
				t.Fatalf("%s Cache-Control = %q, want no-store", tc.name, got)
			}
		})
	}
}
