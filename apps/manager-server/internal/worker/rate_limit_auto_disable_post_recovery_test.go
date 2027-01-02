package worker

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	collectorpkg "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/collector"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/http/middleware"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/store"
)

func setupCodexRecoveryFixture(t *testing.T) (*store.Store, *httptest.Server, *RateLimitAutoDisableWorker, time.Time) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "usage.sqlite"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	var disabled atomic.Bool
	disabled.Store(true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v8/management/credentials" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"id":         "codex-rt-1",
				"name":       "codex-recover.json",
				"auth_index": "auth-idx-1",
				"provider":   "codex",
				"account":    "user@example.com",
				"account_id": "acct-ws-1",
				"disabled":   disabled.Load(),
			}})
		case r.URL.Path == "/v8/management/credentials/status" && r.Method == http.MethodPatch:
			disabled.Store(false)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)

	now := time.Now().UTC()
	ctx := context.Background()
	evidence, _ := json.Marshal(codexCooldownIdentityEvidence{
		Workspace: "acct-ws-1",
		Member:    "user@example.com",
	})
	if _, err := st.UpsertQuotaCooldown(ctx, store.QuotaCooldownUpsert{
		AuthFileName:     "codex-recover.json",
		AuthIndex:        "auth-idx-1",
		Provider:         "codex",
		AccountSnapshot:  "user@example.com",
		ReasonCode:       quotaReasonCodexUsageLimit,
		WindowKind:       "five_hour",
		Owner:            model.QuotaCooldownOwnerUsage429,
		PreDisabledState: false,
		RecoverAtMS:      now.Add(-time.Minute).UnixMilli(),
		DisabledAtMS:     now.Add(-5 * time.Hour).UnixMilli(),
		EvidenceJSON:     string(evidence),
	}); err != nil {
		t.Fatalf("UpsertQuotaCooldown: %v", err)
	}

	worker := NewRateLimitAutoDisableWorker(st, collectorpkg.RuntimeConfig{
		CPAUpstreamURL: server.URL,
		ManagementKey:  "mgmt",
	})
	return st, server, worker, now
}

func TestRateLimitAutoDisableWorkerPostRecoveryQuotaRefresh(t *testing.T) {
	_, _, worker, now := setupCodexRecoveryFixture(t)
	ctx := context.Background()

	refreshedCh := make(chan PostRecoveryQuotaRefreshTarget, 1)
	worker.SetPostRecoveryQuotaRefresher(func(refreshCtx context.Context, target PostRecoveryQuotaRefreshTarget) {
		if _, hasDeadline := refreshCtx.Deadline(); !hasDeadline {
			t.Error("expected bounded timeout deadline on post-recovery refresh context")
		}
		if target.AdmitPersist == nil {
			t.Error("expected AdmitPersist fence callback")
		} else {
			done, ok := target.AdmitPersist()
			if !ok || done == nil {
				t.Error("expected AdmitPersist to admit active binding when no hold is engaged")
			} else {
				done()
			}
		}
		refreshedCh <- target
	})

	worker.enableDue(ctx, now)

	select {
	case got := <-refreshedCh:
		if got.FileName != "codex-recover.json" ||
			got.AuthIndex != "auth-idx-1" ||
			got.AccountID != "acct-ws-1" ||
			got.AccountSnapshot != "user@example.com" ||
			got.Provider != "codex" {
			t.Fatalf("unexpected post-recovery refresh target: %+v", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for post-recovery quota refresh callback")
	}

	worker.Wait()
}

func TestRateLimitAutoDisableWorkerPostRecoveryRefreshFencesTrialHoldDuringInFlightFetch(t *testing.T) {
	_, _, worker, now := setupCodexRecoveryFixture(t)
	ctx := context.Background()

	inFlight := make(chan struct{})
	releaseFetch := make(chan struct{})
	admittedCh := make(chan bool, 1)

	worker.SetPostRecoveryQuotaRefresher(func(_ context.Context, target PostRecoveryQuotaRefreshTarget) {
		close(inFlight)
		<-releaseFetch
		done, ok := target.AdmitPersist()
		if ok && done != nil {
			done()
		}
		admittedCh <- ok
	})

	worker.enableDue(ctx, now)
	<-inFlight

	// Engage trial hold while network fetch is blocked. Because the fetch does
	// NOT hold a BeginBackgroundMutation lease, WaitOtherInflightMutations must
	// drain immediately without blocking on network.
	middleware.EngageProcessTrialHold()
	defer middleware.ReleaseProcessTrialHold()

	waitCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	if err := middleware.WaitOtherInflightMutations(waitCtx); err != nil {
		t.Fatalf("WaitOtherInflightMutations blocked on in-flight network fetch: %v", err)
	}

	close(releaseFetch)
	select {
	case admitted := <-admittedCh:
		if admitted {
			t.Fatal("expected AdmitPersist to reject delayed write after trial hold engaged")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for delayed post-recovery callback")
	}

	worker.Wait()
}

func TestRateLimitAutoDisableWorkerPostRecoveryRefreshFencesRebindAndRejection(t *testing.T) {
	t.Run("rejects delayed persist after runtime rebind", func(t *testing.T) {
		_, _, worker, now := setupCodexRecoveryFixture(t)
		ctx := context.Background()

		inFlight := make(chan struct{})
		releaseFetch := make(chan struct{})
		admittedCh := make(chan bool, 1)

		worker.SetPostRecoveryQuotaRefresher(func(_ context.Context, target PostRecoveryQuotaRefreshTarget) {
			close(inFlight)
			<-releaseFetch
			done, ok := target.AdmitPersist()
			if ok && done != nil {
				done()
			}
			admittedCh <- ok
		})

		worker.enableDue(ctx, now)
		<-inFlight

		worker.UpdateRuntimeConfig(ctx, collectorpkg.RuntimeConfig{
			CPAUpstreamURL: "http://127.0.0.1:19999",
			ManagementKey:  "new-mgmt-key",
		})
		close(releaseFetch)

		select {
		case admitted := <-admittedCh:
			if admitted {
				t.Fatal("expected AdmitPersist to reject delayed write after runtime rebind")
			}
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for delayed callback")
		}
		worker.Wait()
	})

	t.Run("rejects delayed persist after credential rejection", func(t *testing.T) {
		_, server, worker, now := setupCodexRecoveryFixture(t)
		ctx := context.Background()

		inFlight := make(chan struct{})
		releaseFetch := make(chan struct{})
		admittedCh := make(chan bool, 1)

		worker.SetPostRecoveryQuotaRefresher(func(_ context.Context, target PostRecoveryQuotaRefreshTarget) {
			close(inFlight)
			<-releaseFetch
			done, ok := target.AdmitPersist()
			if ok && done != nil {
				done()
			}
			admittedCh <- ok
		})

		worker.enableDue(ctx, now)
		<-inFlight

		worker.RejectRuntimeConfig(collectorpkg.RuntimeConfig{
			CPAUpstreamURL: server.URL,
			ManagementKey:  "mgmt",
		})
		close(releaseFetch)

		select {
		case admitted := <-admittedCh:
			if admitted {
				t.Fatal("expected AdmitPersist to reject delayed write after credential rejection")
			}
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for delayed callback")
		}
		worker.Wait()
	})

	t.Run("Wait drains blocked in-flight refresh cleanly", func(t *testing.T) {
		_, _, worker, now := setupCodexRecoveryFixture(t)
		ctx := context.Background()

		inFlight := make(chan struct{})
		releaseFetch := make(chan struct{})
		var completed atomic.Bool

		worker.SetPostRecoveryQuotaRefresher(func(_ context.Context, _ PostRecoveryQuotaRefreshTarget) {
			close(inFlight)
			<-releaseFetch
			completed.Store(true)
		})

		worker.enableDue(ctx, now)
		<-inFlight

		waitDone := make(chan struct{})
		go func() {
			worker.Wait()
			close(waitDone)
		}()

		select {
		case <-waitDone:
			t.Fatal("Wait() returned before in-flight post-recovery refresh finished")
		case <-time.After(60 * time.Millisecond):
		}

		close(releaseFetch)
		select {
		case <-waitDone:
			if !completed.Load() {
				t.Fatal("Wait() returned before refresher completed")
			}
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for Wait() to drain post-recovery refresh")
		}
	})

	t.Run("holds runtime binding fence through local persistence commit", func(t *testing.T) {
		_, _, worker, now := setupCodexRecoveryFixture(t)
		ctx := context.Background()

		persistEntered := make(chan struct{})
		releasePersist := make(chan struct{})
		rebindDone := make(chan struct{})
		admitErrCh := make(chan string, 1)
		secondAdmitCh := make(chan bool, 1)

		worker.SetPostRecoveryQuotaRefresher(func(_ context.Context, target PostRecoveryQuotaRefreshTarget) {
			done, ok := target.AdmitPersist()
			if !ok || done == nil {
				admitErrCh <- "expected initial AdmitPersist to succeed"
				return
			}
			close(persistEntered)
			<-releasePersist
			done()

			// Synchronize explicitly on rebind completion before verifying that
			// subsequent admission on the superseded target is rejected.
			<-rebindDone
			done2, ok2 := target.AdmitPersist()
			if ok2 && done2 != nil {
				done2()
			}
			secondAdmitCh <- ok2
		})

		worker.enableDue(ctx, now)
		select {
		case <-persistEntered:
		case msg := <-admitErrCh:
			t.Fatal(msg)
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for initial AdmitPersist")
		}

		// Attempt to rebind while local persistence is blocked inside AdmitPersist.
		// Because AdmitPersist holds the runtime binding read lock through commit,
		// BindRuntimeConfig must wait until done() is invoked.
		go func() {
			worker.BindRuntimeConfig(ctx, collectorpkg.RuntimeConfig{
				CPAUpstreamURL: "http://127.0.0.1:19999",
				ManagementKey:  "new-mgmt-key",
			})
			close(rebindDone)
		}()

		select {
		case <-rebindDone:
			t.Fatal("BindRuntimeConfig completed while admitted local persistence was still in flight")
		case <-time.After(60 * time.Millisecond):
		}

		close(releasePersist)
		select {
		case <-rebindDone:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for BindRuntimeConfig after persistence finished")
		}

		select {
		case ok2 := <-secondAdmitCh:
			if ok2 {
				t.Fatal("expected AdmitPersist to reject commit after concurrent rebind")
			}
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for post-rebind AdmitPersist result")
		}
		worker.Wait()
	})
}
