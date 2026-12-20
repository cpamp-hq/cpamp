package collector

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	usageadapter "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/adapters/sqlite/identityusage"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/application/quotaevaluation"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
	ports "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/ports/identityusage"
	sqliterepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/sqlite"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/store"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/usage"
)

func setupR1394IntegrationFixture(t *testing.T, mode string, initialClockMS int64) (*store.Store, *Manager, identity.APIKeyID, *atomic.Int64, *atomic.Int64, *atomic.Int64) {
	t.Helper()
	st := newTestStore(t)
	sqlDB := st.SQLDB()

	if _, err := sqlDB.Exec(`update gateway_usage_identity_projection_state set status = 'ready', last_processed_event_id = 0, binding_revision = 0 where state_name = 'canonical_identity_v1'`); err != nil {
		t.Fatalf("mark projection ready: %v", err)
	}
	kID, err := identity.NewAPIKeyID()
	if err != nil {
		t.Fatalf("new api key id: %v", err)
	}
	if _, err := sqlDB.Exec(`insert into gateway_api_key_identities (id, revision, lifecycle, created_at_ms, updated_at_ms) values (?, 1, 'active', ?, ?)`,
		string(kID), initialClockMS, initialClockMS); err != nil {
		t.Fatalf("seed gateway api key identity: %v", err)
	}

	var clockMS atomic.Int64
	clockMS.Store(initialClockMS)

	cfg := testConfig(t, mode)
	cfg.PollInterval = 15 * time.Millisecond
	manager := NewManager(cfg, st)
	manager.SetNowFunc(clockMS.Load)
	manager.SetPreObserveSeqFunc(func(ctx context.Context) (int64, bool) {
		var raw string
		qErr := sqlDB.QueryRowContext(ctx, `select value from settings where key = ?`, sqliterepo.FreshUsageMonitoringDisableSeqKey).Scan(&raw)
		if qErr != nil {
			if errors.Is(qErr, sql.ErrNoRows) {
				return 0, true
			}
			return 0, false
		}
		parsed, parseErr := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
		if parseErr != nil || parsed < 0 {
			return 0, false
		}
		return parsed, true
	})

	usageRepo := usageadapter.New(sqlDB)
	var observedCount atomic.Int64
	var disconnectCount atomic.Int64
	manager.SetObservationCallbacks(
		func(cbCtx context.Context, ev ObservationEvent) error {
			err := usageRepo.RecordObservedCollectionStart(context.WithoutCancel(cbCtx), ports.ObservedCollectionStart{
				ObservedAtMS:       ev.ObservedAtMS,
				RetainedQueue:      ev.RetainedQueue,
				Transport:          ev.Transport,
				SourceID:           ev.SourceID,
				TargetID:           ev.TargetID,
				Incarnation:        ev.Incarnation,
				RetentionBudgetMS:  ev.RetentionBudgetMS,
				ObservedDisableSeq: ev.PreObserveSeq,
				HasDisableSeq:      ev.PreObserveSeqSet,
				InitialRunObserve:  ev.InitialRunObserve,
				ForceGapAdvance:    ev.ForceGapAdvance,
				StillActive: func() bool {
					if ev.RunID == 0 {
						return true
					}
					if !ev.InitialRunObserve && !ev.ForceGapAdvance {
						return manager.StartCount() == ev.RunID
					}
					return manager.ActiveRun(ev.RunID)
				},
			})
			if err == nil {
				observedCount.Add(1)
			}
			return err
		},
		func(cbCtx context.Context, _ uint64, _ string) {
			_ = usageRepo.RecordUnreplayedGap(context.WithoutCancel(cbCtx), clockMS.Load())
			disconnectCount.Add(1)
		},
	)

	return st, manager, kID, &clockMS, &observedCount, &disconnectCount
}

func waitForCondition(t *testing.T, timeout time.Duration, condition func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", msg)
}

func readSQLLastObservedAtMS(t *testing.T, db *sql.DB) int64 {
	t.Helper()
	var raw string
	err := db.QueryRow(`select value from settings where key = ?`, sqliterepo.FreshUsageLastObservedAtMSKey).Scan(&raw)
	if err != nil {
		t.Fatalf("read %s: %v", sqliterepo.FreshUsageLastObservedAtMSKey, err)
	}
	v, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil {
		t.Fatalf("parse %s=%q: %v", sqliterepo.FreshUsageLastObservedAtMSKey, raw, err)
	}
	return v
}

func readSQLSettingInt64(t *testing.T, db *sql.DB, key string) int64 {
	t.Helper()
	var raw string
	err := db.QueryRow(`select value from settings where key = ?`, key).Scan(&raw)
	if err != nil {
		t.Fatalf("read %s: %v", key, err)
	}
	v, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil {
		t.Fatalf("parse %s=%q: %v", key, raw, err)
	}
	return v
}

func readSQLSettingString(t *testing.T, db *sql.DB, key string) string {
	t.Helper()
	var raw string
	err := db.QueryRow(`select value from settings where key = ?`, key).Scan(&raw)
	if err != nil {
		t.Fatalf("read %s: %v", key, err)
	}
	return strings.TrimSpace(raw)
}

func evaluateLiveWatermarkAndSoftQuota(
	t *testing.T,
	ctx context.Context,
	db *sql.DB,
	kID identity.APIKeyID,
	rule resourcepolicy.QuotaRule,
	nowMS int64,
	phase string,
	st Status,
	minMemberBornMS int64,
) (quotaevaluation.WatermarkEvaluation, quotaevaluation.SoftRuleEvaluation) {
	t.Helper()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatalf("begin read tx: %v", err)
	}
	defer tx.Rollback()

	snap := quotaevaluation.UsageFreshnessSnapshot{
		Present:              true,
		Phase:                phase,
		SourceContinuityRisk: st.SourceContinuityRisk,
		PendingItems:         st.PendingItems,
		PendingSince:         st.PendingSince,
		PersistenceBlocked:   st.PersistenceBlocked,
		PostCommitUncertain:  st.PostCommitUncertain,
		DeadLetters:          st.DeadLetters,
		StartedAt:            st.StartedAt,
		LastSuccessfulPollAt: st.LastSuccessfulPollAt,
		MaxFreshnessLagMS:    quotaevaluation.DefaultMaxFreshnessLagMS,
	}
	wm, err := quotaevaluation.EvaluateUsageWatermarkTx(ctx, tx, nowMS, snap)
	if err != nil {
		t.Fatalf("EvaluateUsageWatermarkTx: %v", err)
	}
	bornMS := max(minMemberBornMS, wm.CollectionStartedAtMS)
	res, err := quotaevaluation.EvaluateSoftRuleTx(ctx, tx, quotaevaluation.SoftRuleEvalInput{
		SubjectType:                            "key",
		SubjectID:                              string(kID),
		APIKeyIDs:                              []identity.APIKeyID{kID},
		AllMembersNativeAndBornAfterCollection: true,
		MinMemberCreatedAtMS:                   bornMS,
		Rule:                                   rule,
		NowMS:                                  nowMS,
		EvalWatermark:                          wm,
	})
	if err != nil {
		t.Fatalf("EvaluateSoftRuleTx: %v", err)
	}
	return wm, res
}

func TestR1394HTTPSourceSwitchRequiresNewRunPollProof(t *testing.T) {
	const tRun1 = int64(1_760_000_000_000)
	st, manager, kID, clockMS, observedCount, _ := setupR1394IntegrationFixture(t, "http", tRun1)
	sqlDB := st.SQLDB()

	rID, err := resourcepolicy.NewRuleID()
	if err != nil {
		t.Fatalf("new rule id: %v", err)
	}
	dur := int64(60_000)
	rule := resourcepolicy.QuotaRule{
		ID: rID, Metric: resourcepolicy.MetricRequest, LimitValue: 10,
		Window:      resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowRolling, DurationMS: &dur},
		Enforcement: resourcepolicy.EnforcementSoft, Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityNone,
	}

	sourceA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v0/management/usage-queue" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `[]`)
	}))

	sourceBHit := make(chan struct{}, 4)
	sourceBGate := make(chan struct{})
	var unblockOnce sync.Once
	unblockSourceB := func() {
		unblockOnce.Do(func() { close(sourceBGate) })
	}
	sourceB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v0/management/usage-queue" {
			http.NotFound(w, r)
			return
		}
		select {
		case sourceBHit <- struct{}{}:
		default:
		}
		select {
		case <-sourceBGate:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `[]`)
	}))

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		unblockSourceB()
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer stopCancel()
		if stopErr := manager.StopAndWait(stopCtx); stopErr != nil {
			t.Errorf("StopAndWait: %v", stopErr)
		}
		sourceB.Close()
		sourceA.Close()
	})

	// 1. Run 1 polls healthy HTTP Source A and persists fresh SQLite timestamp within maxLag.
	manager.Start(ctx, RuntimeConfig{
		CPAUpstreamURL:          sourceA.URL,
		ManagementKey:           "management-key",
		CollectorMode:           "http",
		PollInterval:            15 * time.Millisecond,
		RetentionBudgetMS:       60_000,
		RetentionBudgetVerified: true,
	})

	waitForCondition(t, 3*time.Second, func() bool {
		cur := manager.Status()
		return cur.Collector == "running" && cur.LastSuccessfulPollAt == tRun1 && observedCount.Load() >= 1
	}, "Source A first successful poll and SQLite observation")

	if gotSQL := readSQLLastObservedAtMS(t, sqlDB); gotSQL != tRun1 {
		t.Fatalf("SQLite %s = %d, want %d", sqliterepo.FreshUsageLastObservedAtMSKey, gotSQL, tRun1)
	}
	wmRun1, resRun1 := evaluateLiveWatermarkAndSoftQuota(t, ctx, sqlDB, kID, rule, tRun1+5_000, manager.Status().Collector, manager.Status(), tRun1)
	if wmRun1.Watermark.State != quotaevaluation.WatermarkStateCurrent || resRun1.Blocked {
		t.Fatalf("Source A healthy evaluation = wm:%+v res:%+v, want current & unblocked", wmRun1.Watermark, resRun1)
	}

	// 2. Switch collector to stalled HTTP Source B while Run 1's SQLite proof is still within maxLag.
	const tRun2Start = tRun1 + 10_000
	clockMS.Store(tRun2Start)
	obsBeforeSwitch := observedCount.Load()
	manager.Start(ctx, RuntimeConfig{
		CPAUpstreamURL:          sourceB.URL,
		ManagementKey:           "management-key",
		CollectorMode:           "http",
		PollInterval:            15 * time.Millisecond,
		RetentionBudgetMS:       60_000,
		RetentionBudgetVerified: true,
	})

	select {
	case <-sourceBHit:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Source B poll request")
	}

	stStalled := manager.Status()
	if stStalled.StartedAt != tRun2Start || stStalled.LastSuccessfulPollAt != 0 {
		t.Fatalf("stalled Source B status = %+v, want StartedAt=%d LastSuccessfulPollAt=0", stStalled, tRun2Start)
	}
	if gotSQL := readSQLLastObservedAtMS(t, sqlDB); gotSQL != tRun1 {
		t.Fatalf("SQLite %s changed while Source B stalled: got %d, want %d", sqliterepo.FreshUsageLastObservedAtMSKey, gotSQL, tRun1)
	}

	const tDuringStall = tRun1 + 15_000
	wmLiveStall, resLiveStall := evaluateLiveWatermarkAndSoftQuota(t, ctx, sqlDB, kID, rule, tDuringStall, stStalled.Collector, stStalled, tRun1)
	if wmLiveStall.Watermark.State == quotaevaluation.WatermarkStateCurrent || !resLiveStall.Blocked || resLiveStall.State != quotaevaluation.SoftHoldStateCoverageBlocked {
		t.Fatalf("stalled Source B live phase = wm:%+v res:%+v, want non-current & coverage_blocked", wmLiveStall.Watermark, resLiveStall)
	}

	// Even if Phase were evaluated as "running" before Source B's first poll finishes,
	// Run 1's fresh SQLite timestamp must NOT yield current.
	wmForcedRun, resForcedRun := evaluateLiveWatermarkAndSoftQuota(t, ctx, sqlDB, kID, rule, tDuringStall, "running", stStalled, tRun1)
	if wmForcedRun.Watermark.State != quotaevaluation.WatermarkStateWarming || wmForcedRun.Watermark.Reason != "collector_awaiting_first_poll" ||
		!resForcedRun.Blocked || resForcedRun.State != quotaevaluation.SoftHoldStateCoverageBlocked {
		t.Fatalf("stalled Source B forced running = wm:%+v res:%+v, want warming(collector_awaiting_first_poll)+coverage_blocked", wmForcedRun.Watermark, resForcedRun)
	}

	// 3. Unblock Source B -> real poll completes with LastSuccessfulPollAt >= StartedAt -> current.
	clockMS.Store(tRun1 + 20_000)
	unblockSourceB()

	waitForCondition(t, 3*time.Second, func() bool {
		cur := manager.Status()
		return cur.Collector == "running" && cur.LastSuccessfulPollAt >= tRun2Start && observedCount.Load() > obsBeforeSwitch
	}, "Source B recovery poll")

	wmRecov, resRecov := evaluateLiveWatermarkAndSoftQuota(t, ctx, sqlDB, kID, rule, tRun1+25_000, manager.Status().Collector, manager.Status(), tRun1)
	if wmRecov.Watermark.State != quotaevaluation.WatermarkStateCurrent || resRecov.Blocked {
		t.Fatalf("Source B recovered = wm:%+v res:%+v, want current & unblocked", wmRecov.Watermark, resRecov)
	}
}

func TestR1394SubscribeRestartAndKeepaliveFailClosedUntilRecovery(t *testing.T) {
	const tRun1 = int64(1_760_000_000_000)
	st, manager, kID, clockMS, observedCount, disconnectCount := setupR1394IntegrationFixture(t, "http", tRun1)
	manager.SetSubscribeKeepalive(25*time.Millisecond, 300*time.Millisecond)
	manager.SetRuntimeIncarnationFunc(func(context.Context) (string, bool) { return "cpa-incarnation-1", true })
	sqlDB := st.SQLDB()

	rID, err := resourcepolicy.NewRuleID()
	if err != nil {
		t.Fatalf("new rule id: %v", err)
	}
	dur := int64(60_000)
	rule := resourcepolicy.QuotaRule{
		ID: rID, Metric: resourcepolicy.MetricRequest, LimitValue: 10,
		Window:      resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowRolling, DurationMS: &dur},
		Enforcement: resourcepolicy.EnforcementSoft, Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityNone,
	}

	httpSource := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v0/management/usage-queue" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `[]`)
	}))

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	stopCh := make(chan struct{})
	var stopOnce sync.Once
	closeStop := func() { stopOnce.Do(func() { close(stopCh) }) }

	subReqSeen := make(chan struct{}, 4)
	subscribeGate := make(chan struct{})
	var subGateOnce sync.Once
	unblockSubscribe := func() { subGateOnce.Do(func() { close(subscribeGate) }) }

	pingIgnoredSeen := make(chan struct{}, 4)
	allowConn2 := make(chan struct{})
	var conn2GateOnce sync.Once
	unblockConn2 := func() { conn2GateOnce.Do(func() { close(allowConn2) }) }

	var subSeq atomic.Int32
	var conn2PongCount atomic.Int32
	var serverWG sync.WaitGroup

	serverWG.Add(1)
	go func() {
		defer serverWG.Done()
		for {
			c, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			serverWG.Add(1)
			go func(conn net.Conn) {
				defer serverWG.Done()
				defer func() { _ = conn.Close() }()

				connDone := make(chan struct{})
				defer close(connDone)
				go func() {
					select {
					case <-stopCh:
						_ = conn.Close()
					case <-connDone:
					}
				}()

				reader := bufio.NewReader(conn)
				var subID int32
				for {
					parts, parseErr := parseRESPCommand(reader)
					if parseErr != nil || len(parts) == 0 {
						return
					}
					switch strings.ToUpper(parts[0]) {
					case "AUTH":
						if _, wErr := io.WriteString(conn, "+OK\r\n"); wErr != nil {
							return
						}
					case "LPOP", "RPOP":
						if _, wErr := io.WriteString(conn, "*-1\r\n"); wErr != nil {
							return
						}
					case "SUBSCRIBE":
						subID = subSeq.Add(1)
						ch := ""
						if len(parts) > 1 {
							ch = parts[1]
						}
						if subID == 1 {
							select {
							case subReqSeen <- struct{}{}:
							default:
							}
							select {
							case <-subscribeGate:
							case <-stopCh:
								return
							}
						} else {
							select {
							case <-allowConn2:
							case <-stopCh:
								return
							}
						}
						if _, wErr := io.WriteString(conn, "*3\r\n$9\r\nsubscribe\r\n$"+strconv.Itoa(len(ch))+"\r\n"+ch+"\r\n:1\r\n"); wErr != nil {
							return
						}
					case "PING":
						if subID == 1 {
							select {
							case pingIgnoredSeen <- struct{}{}:
							default:
							}
							continue
						}
						if _, wErr := io.WriteString(conn, "+PONG\r\n"); wErr != nil {
							return
						}
						conn2PongCount.Add(1)
					}
				}
			}(c)
		}
	}()

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		closeStop()
		_ = ln.Close()
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer stopCancel()
		if stopErr := manager.StopAndWait(stopCtx); stopErr != nil {
			t.Errorf("StopAndWait: %v", stopErr)
		}
		serverWG.Wait()
		httpSource.Close()
	})

	// 1. Run 1 leaves fresh SQLite fresh_usage_last_observed_at_ms within maxLag.
	manager.Start(ctx, RuntimeConfig{
		CPAUpstreamURL:          httpSource.URL,
		ManagementKey:           "management-key",
		CollectorMode:           "http",
		PollInterval:            15 * time.Millisecond,
		RetentionBudgetMS:       60_000,
		RetentionBudgetVerified: true,
	})
	waitForCondition(t, 3*time.Second, func() bool {
		cur := manager.Status()
		return cur.Collector == "running" && cur.LastSuccessfulPollAt == tRun1 && observedCount.Load() >= 1
	}, "Run 1 HTTP poll and SQLite observation")

	// 2. Restart/switch collector to RESP subscribe whose server accepts TCP/AUTH and stalls before SUBSCRIBE confirmation.
	const tSubStart = tRun1 + 10_000
	clockMS.Store(tSubStart)
	obsBeforeSub := observedCount.Load()
	manager.Start(ctx, RuntimeConfig{
		CPAUpstreamURL:          "http://" + ln.Addr().String(),
		ManagementKey:           "management-key",
		CollectorMode:           "subscribe",
		Queue:                   "usage",
		PollInterval:            15 * time.Millisecond,
		RetentionBudgetMS:       60_000,
		RetentionBudgetVerified: true,
	})

	select {
	case <-subReqSeen:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for SUBSCRIBE command")
	}

	stPreSub := manager.Status()
	if stPreSub.StartedAt != tSubStart || stPreSub.LastSuccessfulPollAt != 0 {
		t.Fatalf("pre-SUBSCRIBE status = %+v, want StartedAt=%d LastSuccessfulPollAt=0", stPreSub, tSubStart)
	}
	if gotSQL := readSQLLastObservedAtMS(t, sqlDB); gotSQL != tRun1 {
		t.Fatalf("SQLite %s = %d before SUBSCRIBE, want %d", sqliterepo.FreshUsageLastObservedAtMSKey, gotSQL, tRun1)
	}

	// Before real SUBSCRIBE confirmation, SQLite proof from Run 1 within maxLag must NEVER produce current.
	const tPreSubCheck = tRun1 + 15_000
	wmPreLive, resPreLive := evaluateLiveWatermarkAndSoftQuota(t, ctx, sqlDB, kID, rule, tPreSubCheck, stPreSub.Collector, stPreSub, tRun1)
	if wmPreLive.Watermark.State == quotaevaluation.WatermarkStateCurrent || !resPreLive.Blocked || resPreLive.State != quotaevaluation.SoftHoldStateCoverageBlocked {
		t.Fatalf("pre-SUBSCRIBE live phase = wm:%+v res:%+v, want non-current & coverage_blocked", wmPreLive.Watermark, resPreLive)
	}
	wmPreRunning, resPreRunning := evaluateLiveWatermarkAndSoftQuota(t, ctx, sqlDB, kID, rule, tPreSubCheck, "running", stPreSub, tRun1)
	if wmPreRunning.Watermark.State != quotaevaluation.WatermarkStateWarming || wmPreRunning.Watermark.Reason != "collector_awaiting_first_poll" ||
		!resPreRunning.Blocked || resPreRunning.State != quotaevaluation.SoftHoldStateCoverageBlocked {
		t.Fatalf("pre-SUBSCRIBE forced running = wm:%+v res:%+v, want warming(collector_awaiting_first_poll)+coverage_blocked", wmPreRunning.Watermark, resPreRunning)
	}

	// 3. Confirm SUBSCRIBE on conn 1 -> collector becomes running and current.
	const tSubReady = tRun1 + 20_000
	clockMS.Store(tSubReady)
	unblockSubscribe()

	waitForCondition(t, 3*time.Second, func() bool {
		cur := manager.Status()
		return cur.Collector == "running" && cur.Transport == "subscribe" &&
			cur.LastSuccessfulPollAt == tSubReady && observedCount.Load() > obsBeforeSub
	}, "conn 1 SUBSCRIBE confirmation")

	wmSubOK, resSubOK := evaluateLiveWatermarkAndSoftQuota(t, ctx, sqlDB, kID, rule, tSubReady+5_000, manager.Status().Collector, manager.Status(), tRun1)
	if wmSubOK.Watermark.State != quotaevaluation.WatermarkStateCurrent || resSubOK.Blocked {
		t.Fatalf("subscribed conn 1 = wm:%+v res:%+v, want current & unblocked", wmSubOK.Watermark, resSubOK)
	}

	// 4. Server stops replying to PING -> LastSuccessfulPollAt stops advancing, transitions to error/disconnected past pongTimeout.
	select {
	case <-pingIgnoredSeen:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for conn 1 PING")
	}
	const tStallEval = tSubReady + 70_000 // > DefaultMaxFreshnessLagMS (60s)
	clockMS.Store(tStallEval)

	stAwaitingPong := manager.Status()
	if stAwaitingPong.LastSuccessfulPollAt != tSubReady {
		t.Fatalf("LastSuccessfulPollAt advanced on ignored PING: got %d, want %d", stAwaitingPong.LastSuccessfulPollAt, tSubReady)
	}
	if stAwaitingPong.Collector == "running" {
		wmLag, resLag := evaluateLiveWatermarkAndSoftQuota(t, ctx, sqlDB, kID, rule, tStallEval, "running", stAwaitingPong, tRun1)
		if wmLag.Watermark.State != quotaevaluation.WatermarkStateLagging || wmLag.Watermark.Reason != "collector_poll_stale" ||
			!resLag.Blocked || resLag.State != quotaevaluation.SoftHoldStateCoverageBlocked {
			t.Fatalf("ignored PING while running = wm:%+v res:%+v, want lagging(collector_poll_stale)+coverage_blocked", wmLag.Watermark, resLag)
		}
	}

	waitForCondition(t, 3*time.Second, func() bool {
		return manager.Status().Collector == "error" && disconnectCount.Load() >= 1
	}, "pongTimeout transition to error/disconnect")

	stError := manager.Status()
	if stError.LastSuccessfulPollAt != tSubReady {
		t.Fatalf("LastSuccessfulPollAt changed after pongTimeout: got %d, want %d", stError.LastSuccessfulPollAt, tSubReady)
	}
	// Even at a timestamp where SQLite fresh_usage_last_observed_at_ms (tSubReady) is within maxLag,
	// collector error state fails closed as disconnected + coverage_blocked.
	wmDisc, resDisc := evaluateLiveWatermarkAndSoftQuota(t, ctx, sqlDB, kID, rule, tSubReady+5_000, stError.Collector, stError, tRun1)
	if wmDisc.Watermark.State != quotaevaluation.WatermarkStateDisconnected || wmDisc.Watermark.Reason != "collector_error" ||
		!resDisc.Blocked || resDisc.State != quotaevaluation.SoftHoldStateCoverageBlocked {
		t.Fatalf("post-pongTimeout disconnected = wm:%+v res:%+v, want disconnected(collector_error)+coverage_blocked", wmDisc.Watermark, resDisc)
	}
	// Even if Phase were forced "running" while SQLite fresh_usage_last_observed_at_ms is within maxLag,
	// post-timeout disconnect state must still fail closed (gap/lagging -> coverage_blocked), never current.
	wmForcedAfterDisc, resForcedAfterDisc := evaluateLiveWatermarkAndSoftQuota(t, ctx, sqlDB, kID, rule, tSubReady+5_000, "running", stError, tRun1)
	if wmForcedAfterDisc.Watermark.State != quotaevaluation.WatermarkStateGap || wmForcedAfterDisc.Watermark.Reason != "unreplayed_usage_gap" ||
		!resForcedAfterDisc.Blocked || resForcedAfterDisc.State != quotaevaluation.SoftHoldStateCoverageBlocked {
		t.Fatalf("post-disconnect under running phase = wm:%+v res:%+v, want gap(unreplayed_usage_gap)+coverage_blocked", wmForcedAfterDisc.Watermark, resForcedAfterDisc)
	}

	// 5. Release conn 2 so SUBSCRIBE and real PONG replies recover collector -> watermark returns to current.
	const tRecoverSub = tRun1 + 100_000
	obsBeforeRecover := observedCount.Load()
	clockMS.Store(tRecoverSub)
	unblockConn2()

	waitForCondition(t, 5*time.Second, func() bool {
		cur := manager.Status()
		return cur.Collector == "running" && cur.Transport == "subscribe" &&
			cur.LastSuccessfulPollAt >= tRecoverSub && observedCount.Load() > obsBeforeRecover
	}, "conn 2 SUBSCRIBE recovery")

	const tRecoverPong = tRun1 + 110_000
	clockMS.Store(tRecoverPong)
	waitForCondition(t, 3*time.Second, func() bool {
		return conn2PongCount.Load() >= 1 && manager.Status().LastSuccessfulPollAt == tRecoverPong
	}, "conn 2 PONG advancing LastSuccessfulPollAt")

	// Within the same run after an unclean PONG-timeout disconnect, GA-01 latches
	// SourceContinuityRisk=true even as conn 2 PONG advances LastSuccessfulPollAt.
	stSameRun := manager.Status()
	if !stSameRun.SourceContinuityRisk {
		t.Fatalf("expected same-run SourceContinuityRisk=true after unclean PONG-timeout reconnect, got %+v", stSameRun)
	}
	wmSameRun, resSameRun := evaluateLiveWatermarkAndSoftQuota(t, ctx, sqlDB, kID, rule, tRecoverPong+5_000, stSameRun.Collector, stSameRun, tRun1)
	if wmSameRun.Watermark.State != quotaevaluation.WatermarkStateGap ||
		(wmSameRun.Watermark.Reason != "unreplayed_usage_gap" && wmSameRun.Watermark.Reason != "source_continuity_risk") ||
		!resSameRun.Blocked || resSameRun.State != quotaevaluation.SoftHoldStateCoverageBlocked {
		t.Fatalf("same-run post-timeout reconnect = wm:%+v res:%+v, want gap+coverage_blocked", wmSameRun.Watermark, resSameRun)
	}

	// Cleanly stopping the recovered run and starting a fresh subscribe run on the same
	// runtime incarnation resets the run latch and restores current once the gap is sealed.
	if err := manager.StopAndWait(ctx); err != nil {
		t.Fatalf("StopAndWait before clean run: %v", err)
	}
	const tCleanRun = tRecoverPong + 5_000
	clockMS.Store(tCleanRun)
	obsBeforeClean := observedCount.Load()
	manager.Start(ctx, RuntimeConfig{
		CPAUpstreamURL:          "http://" + ln.Addr().String(),
		ManagementKey:           "management-key",
		CollectorMode:           "subscribe",
		Queue:                   "usage",
		PollInterval:            15 * time.Millisecond,
		RetentionBudgetMS:       60_000,
		RetentionBudgetVerified: true,
	})
	waitForCondition(t, 5*time.Second, func() bool {
		cur := manager.Status()
		return cur.Collector == "running" && cur.Transport == "subscribe" &&
			cur.LastSuccessfulPollAt >= tCleanRun && !cur.SourceContinuityRisk && observedCount.Load() > obsBeforeClean
	}, "clean subscribe run recovery")

	wmRecov, resRecov := evaluateLiveWatermarkAndSoftQuota(t, ctx, sqlDB, kID, rule, tCleanRun+5_000, manager.Status().Collector, manager.Status(), tRun1)
	if wmRecov.Watermark.State != quotaevaluation.WatermarkStateCurrent || resRecov.Blocked {
		t.Fatalf("recovered subscribe with clean run = wm:%+v res:%+v, want current & unblocked", wmRecov.Watermark, resRecov)
	}
}

func TestR1394AutoHTTPToRESPFallbackResetsLivenessUntilRESPPoll(t *testing.T) {
	const tRun1 = int64(1_760_000_000_000)
	st, manager, kID, clockMS, observedCount, _ := setupR1394IntegrationFixture(t, "auto", tRun1)
	manager.SetHTTPClient(&http.Client{Transport: &http.Transport{DisableKeepAlives: true}})
	sqlDB := st.SQLDB()

	rID, err := resourcepolicy.NewRuleID()
	if err != nil {
		t.Fatalf("new rule id: %v", err)
	}
	dur := int64(60_000)
	rule := resourcepolicy.QuotaRule{
		ID: rID, Metric: resourcepolicy.MetricRequest, LimitValue: 10,
		Window:      resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowRolling, DurationMS: &dur},
		Enforcement: resourcepolicy.EnforcementSoft, Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityNone,
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	stopCh := make(chan struct{})
	var stopOnce sync.Once
	closeStop := func() { stopOnce.Do(func() { close(stopCh) }) }

	httpPoll2Hit := make(chan struct{}, 4)
	httpPoll2Gate := make(chan struct{})
	var httpGateOnce sync.Once
	unblockHTTPPoll2 := func() { httpGateOnce.Do(func() { close(httpPoll2Gate) }) }

	respPopHit := make(chan struct{}, 4)
	respPopGate := make(chan struct{})
	var respGateOnce sync.Once
	unblockRESPPop := func() { respGateOnce.Do(func() { close(respPopGate) }) }

	var httpPollCount atomic.Int32
	var respPopCount atomic.Int32
	var serverWG sync.WaitGroup

	serverWG.Add(1)
	go func() {
		defer serverWG.Done()
		for {
			c, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			serverWG.Add(1)
			go func(conn net.Conn) {
				defer serverWG.Done()
				defer func() { _ = conn.Close() }()

				connDone := make(chan struct{})
				defer close(connDone)
				go func() {
					select {
					case <-stopCh:
						_ = conn.Close()
					case <-connDone:
					}
				}()

				reader := bufio.NewReader(conn)
				for {
					first, peekErr := reader.Peek(1)
					if peekErr != nil {
						return
					}
					if first[0] != '*' {
						req, reqErr := http.ReadRequest(reader)
						if reqErr != nil {
							return
						}
						_ = req.Body.Close()
						if req.URL.Path != "/v0/management/usage-queue" {
							_, _ = io.WriteString(conn, "HTTP/1.1 404 Not Found\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
							return
						}
						switch httpPollCount.Add(1) {
						case 1:
							_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 2\r\nConnection: close\r\n\r\n[]")
						case 2:
							select {
							case httpPoll2Hit <- struct{}{}:
							default:
							}
							select {
							case <-httpPoll2Gate:
							case <-stopCh:
								return
							}
							_, _ = io.WriteString(conn, "HTTP/1.1 404 Not Found\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
						default:
							_, _ = io.WriteString(conn, "HTTP/1.1 404 Not Found\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
						}
						return
					}

					parts, parseErr := parseRESPCommand(reader)
					if parseErr != nil || len(parts) == 0 {
						return
					}
					switch strings.ToUpper(parts[0]) {
					case "AUTH":
						if _, wErr := io.WriteString(conn, "+OK\r\n"); wErr != nil {
							return
						}
					case "SUBSCRIBE":
						if _, wErr := io.WriteString(conn, "-ERR unknown command 'SUBSCRIBE'\r\n"); wErr != nil {
							return
						}
					case "RPOP", "LPOP":
						if respPopCount.Add(1) == 1 {
							select {
							case respPopHit <- struct{}{}:
							default:
							}
							select {
							case <-respPopGate:
							case <-stopCh:
								return
							}
						}
						if _, wErr := io.WriteString(conn, "*0\r\n"); wErr != nil {
							return
						}
					default:
						if _, wErr := io.WriteString(conn, "-ERR unsupported\r\n"); wErr != nil {
							return
						}
					}
				}
			}(c)
		}
	}()

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		closeStop()
		_ = ln.Close()
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer stopCancel()
		if stopErr := manager.StopAndWait(stopCtx); stopErr != nil {
			t.Errorf("StopAndWait: %v", stopErr)
		}
		serverWG.Wait()
	})

	// 1. Run in mode="auto": SUBSCRIBE fails -> falls back to HTTP, Poll 1 succeeds and establishes current watermark.
	manager.Start(ctx, RuntimeConfig{
		CPAUpstreamURL:          "http://" + ln.Addr().String(),
		ManagementKey:           "management-key",
		CollectorMode:           "auto",
		Queue:                   "usage",
		PopSide:                 "right",
		PollInterval:            15 * time.Millisecond,
		RetentionBudgetMS:       60_000,
		RetentionBudgetVerified: true,
	})

	waitForCondition(t, 3*time.Second, func() bool {
		cur := manager.Status()
		return cur.Collector == "running" && cur.Transport == "http" && cur.LastSuccessfulPollAt == tRun1 && observedCount.Load() >= 1
	}, "HTTP Poll 1 in auto mode")

	select {
	case <-httpPoll2Hit:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for HTTP Poll 2 to enter server")
	}

	if gotSQL := readSQLLastObservedAtMS(t, sqlDB); gotSQL != tRun1 {
		t.Fatalf("SQLite %s = %d, want %d", sqliterepo.FreshUsageLastObservedAtMSKey, gotSQL, tRun1)
	}
	wmHTTP, resHTTP := evaluateLiveWatermarkAndSoftQuota(t, ctx, sqlDB, kID, rule, tRun1+5_000, manager.Status().Collector, manager.Status(), tRun1)
	if wmHTTP.Watermark.State != quotaevaluation.WatermarkStateCurrent || resHTTP.Blocked {
		t.Fatalf("HTTP Poll 1 healthy evaluation = wm:%+v res:%+v, want current & unblocked", wmHTTP.Watermark, resHTTP)
	}

	// 2. HTTP Poll 2 returns 404 (httpqueue.ErrUnsupported) -> auto fallback to RESP whose first RPOP blocks.
	const tFallbackSwitch = tRun1 + 10_000
	obsBeforeFallback := observedCount.Load()
	clockMS.Store(tFallbackSwitch)
	unblockHTTPPoll2()

	select {
	case <-respPopHit:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for fallback RESP RPOP")
	}

	stFallback := manager.Status()
	if stFallback.Transport != "resp" || stFallback.StartedAt != tFallbackSwitch || stFallback.LastSuccessfulPollAt != 0 {
		t.Fatalf("RESP fallback status = %+v, want Transport=resp StartedAt=%d LastSuccessfulPollAt=0", stFallback, tFallbackSwitch)
	}
	if observedCount.Load() != obsBeforeFallback {
		t.Fatalf("observedCount advanced before RESP poll completed: got %d, want %d", observedCount.Load(), obsBeforeFallback)
	}

	// Even though HTTP succeeded moments earlier within maxLag, fallback to RESP must stay non-current (coverage_blocked).
	const tDuringFallback = tRun1 + 15_000
	wmFallbackLive, resFallbackLive := evaluateLiveWatermarkAndSoftQuota(t, ctx, sqlDB, kID, rule, tDuringFallback, stFallback.Collector, stFallback, tRun1)
	if wmFallbackLive.Watermark.State == quotaevaluation.WatermarkStateCurrent || !resFallbackLive.Blocked || resFallbackLive.State != quotaevaluation.SoftHoldStateCoverageBlocked {
		t.Fatalf("RESP fallback live phase = wm:%+v res:%+v, want non-current & coverage_blocked", wmFallbackLive.Watermark, resFallbackLive)
	}
	wmFallbackForced, resFallbackForced := evaluateLiveWatermarkAndSoftQuota(t, ctx, sqlDB, kID, rule, tDuringFallback, "running", stFallback, tRun1)
	if wmFallbackForced.Watermark.State != quotaevaluation.WatermarkStateWarming || wmFallbackForced.Watermark.Reason != "collector_awaiting_first_poll" ||
		!resFallbackForced.Blocked || resFallbackForced.State != quotaevaluation.SoftHoldStateCoverageBlocked {
		t.Fatalf("RESP fallback forced running = wm:%+v res:%+v, want warming(collector_awaiting_first_poll)+coverage_blocked", wmFallbackForced.Watermark, resFallbackForced)
	}

	// 3. Unblock RESP RPOP -> RESP completes clean batch -> LastSuccessfulPollAt >= StartedAt and watermark transitions to current.
	const tRESPRecover = tRun1 + 20_000
	clockMS.Store(tRESPRecover)
	unblockRESPPop()

	waitForCondition(t, 3*time.Second, func() bool {
		cur := manager.Status()
		return cur.Collector == "running" && cur.Transport == "resp" &&
			cur.StartedAt == tFallbackSwitch &&
			cur.LastSuccessfulPollAt >= cur.StartedAt &&
			cur.LastSuccessfulPollAt >= tRESPRecover &&
			observedCount.Load() > obsBeforeFallback
	}, "RESP first clean poll and liveness recovery")

	wmRecov, resRecov := evaluateLiveWatermarkAndSoftQuota(t, ctx, sqlDB, kID, rule, tRESPRecover+5_000, manager.Status().Collector, manager.Status(), tRun1)
	if wmRecov.Watermark.State != quotaevaluation.WatermarkStateCurrent || resRecov.Blocked {
		t.Fatalf("RESP recovered = wm:%+v res:%+v, want current & unblocked", wmRecov.Watermark, resRecov)
	}
}

func TestR1394SourceSwitchBacklogDrainDefersLivenessUntilDrainedAndObserved(t *testing.T) {
	const tRun1 = int64(1_760_000_000_000)
	st, manager, kID, clockMS, observedCount, _ := setupR1394IntegrationFixture(t, "http", tRun1)
	sqlDB := st.SQLDB()

	var syncMu sync.Mutex
	var syncErr error
	manager.SetUsageEventHandler(UsageEventHandlerFunc(func(cbCtx context.Context, _ RuntimeConfig, _ []usage.Event) {
		if _, execErr := sqlDB.ExecContext(context.WithoutCancel(cbCtx), `update gateway_usage_identity_projection_state
			set status = 'ready',
				last_processed_event_id = (select coalesce(max(id), 0) from usage_events),
				target_event_id = (select coalesce(max(id), 0) from usage_events)
			where state_name = 'canonical_identity_v1'`); execErr != nil {
			syncMu.Lock()
			if syncErr == nil {
				syncErr = execErr
			}
			syncMu.Unlock()
		}
	}))

	rID, err := resourcepolicy.NewRuleID()
	if err != nil {
		t.Fatalf("new rule id: %v", err)
	}
	dur := int64(60_000)
	rule := resourcepolicy.QuotaRule{
		ID: rID, Metric: resourcepolicy.MetricRequest, LimitValue: 10,
		Window:      resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowRolling, DurationMS: &dur},
		Enforcement: resourcepolicy.EnforcementSoft, Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityNone,
	}

	sourceA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v0/management/usage-queue" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `[]`)
	}))

	var sourceBPoll atomic.Int32
	poll2Hit := make(chan struct{}, 4)
	poll2Gate := make(chan struct{})
	var poll2Once sync.Once
	unblockPoll2 := func() { poll2Once.Do(func() { close(poll2Gate) }) }

	sourceB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v0/management/usage-queue" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch sourceBPoll.Add(1) {
		case 1:
			_, _ = io.WriteString(w, `[{"timestamp":"2026-11-27T00:00:01Z","model":"gpt-test","endpoint":"POST /v1/chat/completions","api_key":"k1","input_tokens":1,"output_tokens":1,"total_tokens":2},{"timestamp":"2026-11-27T00:00:02Z","model":"gpt-test","endpoint":"POST /v1/chat/completions","api_key":"k2","input_tokens":1,"output_tokens":1,"total_tokens":2}]`)
		case 2:
			select {
			case poll2Hit <- struct{}{}:
			default:
			}
			select {
			case <-poll2Gate:
			case <-r.Context().Done():
				return
			}
			_, _ = io.WriteString(w, `[]`)
		default:
			_, _ = io.WriteString(w, `[]`)
		}
	}))

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		unblockPoll2()
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer stopCancel()
		if stopErr := manager.StopAndWait(stopCtx); stopErr != nil {
			t.Errorf("StopAndWait: %v", stopErr)
		}
		sourceB.Close()
		sourceA.Close()
	})

	// 1. Run 1 polls healthy Source A and records Source A provenance in SQLite.
	cfgA := RuntimeConfig{
		CPAUpstreamURL:          sourceA.URL,
		ManagementKey:           "management-key",
		CollectorMode:           "http",
		BatchSize:               2,
		PollInterval:            15 * time.Millisecond,
		RetentionBudgetMS:       60_000,
		RetentionBudgetVerified: true,
	}
	manager.Start(ctx, cfgA)

	waitForCondition(t, 3*time.Second, func() bool {
		cur := manager.Status()
		return cur.Collector == "running" && cur.LastSuccessfulPollAt == tRun1 && observedCount.Load() >= 1
	}, "Source A initial poll and observation")

	sourceIDA := ComputeSourceID("http", cfgA, "")
	if gotStart := readSQLSettingInt64(t, sqlDB, sqliterepo.FreshUsageCollectionStartedAtMSKey); gotStart != tRun1 {
		t.Fatalf("SQLite %s = %d, want %d", sqliterepo.FreshUsageCollectionStartedAtMSKey, gotStart, tRun1)
	}
	if gotSource := readSQLSettingString(t, sqlDB, sqliterepo.FreshUsageLastSourceIDKey); gotSource != sourceIDA {
		t.Fatalf("SQLite %s = %q, want %q", sqliterepo.FreshUsageLastSourceIDKey, gotSource, sourceIDA)
	}
	wmRun1, resRun1 := evaluateLiveWatermarkAndSoftQuota(t, ctx, sqlDB, kID, rule, tRun1+5_000, manager.Status().Collector, manager.Status(), tRun1)
	if wmRun1.Watermark.State != quotaevaluation.WatermarkStateCurrent || resRun1.Blocked {
		t.Fatalf("Source A evaluation = wm:%+v res:%+v, want current & unblocked", wmRun1.Watermark, resRun1)
	}

	// 2. Switch Start() to Source B with BatchSize=2. Poll 1 returns 2 items (>= batchSize -> backlog drain),
	//    so Poll 2 begins before Source B is observed. Collector is "running" after Poll 1 commits,
	//    yet LastSuccessfulPollAt must stay 0 until the backlog drains (< batchSize) and notifyObserved commits.
	const tRun2Start = tRun1 + 10_000
	clockMS.Store(tRun2Start)
	obsBeforeSwitch := observedCount.Load()
	cfgB := RuntimeConfig{
		CPAUpstreamURL:          sourceB.URL,
		ManagementKey:           "management-key",
		CollectorMode:           "http",
		BatchSize:               2,
		PollInterval:            15 * time.Millisecond,
		RetentionBudgetMS:       60_000,
		RetentionBudgetVerified: true,
	}
	manager.Start(ctx, cfgB)

	select {
	case <-poll2Hit:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Source B Poll 2 during initial backlog drain")
	}

	syncMu.Lock()
	gotSyncErr := syncErr
	syncMu.Unlock()
	if gotSyncErr != nil {
		t.Fatalf("projection sync callback failed: %v", gotSyncErr)
	}

	stDrain := manager.Status()
	if stDrain.Collector != "running" || stDrain.TotalInserted != 2 || stDrain.StartedAt != tRun2Start || stDrain.LastSuccessfulPollAt != 0 {
		t.Fatalf("Source B mid-drain status = %+v, want Collector=running TotalInserted=2 StartedAt=%d LastSuccessfulPollAt=0", stDrain, tRun2Start)
	}
	if observedCount.Load() != obsBeforeSwitch {
		t.Fatalf("observedCount incremented before Source B drained: got %d, want %d", observedCount.Load(), obsBeforeSwitch)
	}
	if gotStart := readSQLSettingInt64(t, sqlDB, sqliterepo.FreshUsageCollectionStartedAtMSKey); gotStart != tRun1 {
		t.Fatalf("SQLite %s advanced before Source B drained: got %d, want %d", sqliterepo.FreshUsageCollectionStartedAtMSKey, gotStart, tRun1)
	}
	if gotSource := readSQLSettingString(t, sqlDB, sqliterepo.FreshUsageLastSourceIDKey); gotSource != sourceIDA {
		t.Fatalf("SQLite %s changed before Source B drained: got %q, want %q", sqliterepo.FreshUsageLastSourceIDKey, gotSource, sourceIDA)
	}

	const tDuringDrain = tRun1 + 15_000
	wmDrain, resDrain := evaluateLiveWatermarkAndSoftQuota(t, ctx, sqlDB, kID, rule, tDuringDrain, stDrain.Collector, stDrain, tRun1)
	if wmDrain.Watermark.State != quotaevaluation.WatermarkStateWarming ||
		wmDrain.Watermark.Reason != "collector_awaiting_first_poll" ||
		!resDrain.Blocked || resDrain.State != quotaevaluation.SoftHoldStateCoverageBlocked {
		t.Fatalf("Source B mid-drain evaluation = wm:%+v res:%+v, want warming(collector_awaiting_first_poll)+coverage_blocked", wmDrain.Watermark, resDrain)
	}

	// 3. Unblock Poll 2 (returns 0 items < batchSize) -> notifyObserved commits Source B -> LastSuccessfulPollAt >= StartedAt -> current.
	unblockPoll2()

	waitForCondition(t, 3*time.Second, func() bool {
		cur := manager.Status()
		return cur.Collector == "running" &&
			cur.StartedAt == tRun2Start &&
			cur.LastSuccessfulPollAt >= cur.StartedAt &&
			observedCount.Load() > obsBeforeSwitch
	}, "Source B backlog drain completion and observation")

	sourceIDB := ComputeSourceID("http", cfgB, "")
	if gotStart := readSQLSettingInt64(t, sqlDB, sqliterepo.FreshUsageCollectionStartedAtMSKey); gotStart != tRun2Start {
		t.Fatalf("SQLite %s = %d after Source B drained, want %d", sqliterepo.FreshUsageCollectionStartedAtMSKey, gotStart, tRun2Start)
	}
	if gotSource := readSQLSettingString(t, sqlDB, sqliterepo.FreshUsageLastSourceIDKey); gotSource != sourceIDB {
		t.Fatalf("SQLite %s = %q after Source B drained, want %q", sqliterepo.FreshUsageLastSourceIDKey, gotSource, sourceIDB)
	}

	wmRecov, resRecov := evaluateLiveWatermarkAndSoftQuota(t, ctx, sqlDB, kID, rule, tRun2Start+5_000, manager.Status().Collector, manager.Status(), tRun1)
	if wmRecov.Watermark.State != quotaevaluation.WatermarkStateCurrent || resRecov.Blocked {
		t.Fatalf("Source B post-drain evaluation = wm:%+v res:%+v, want current & unblocked", wmRecov.Watermark, resRecov)
	}
}

func TestR1394SubscribeFailedObserveDefersLivenessUntilObserved(t *testing.T) {
	const tRun1 = int64(1_760_000_000_000)
	st, manager, kID, clockMS, observedCount, _ := setupR1394IntegrationFixture(t, "http", tRun1)
	manager.SetSubscribeKeepalive(25*time.Millisecond, 300*time.Millisecond)
	manager.SetRuntimeIncarnationFunc(func(context.Context) (string, bool) { return "cpa-incarnation-1", true })
	sqlDB := st.SQLDB()
	usageRepo := usageadapter.New(sqlDB)

	var failSubObserve atomic.Bool
	var failedSubObsCount atomic.Int64
	manager.SetObservationCallbacks(
		func(cbCtx context.Context, ev ObservationEvent) error {
			if ev.Transport == "subscribe" && failSubObserve.Load() {
				failedSubObsCount.Add(1)
				return errors.New("injected subscribe observation failure")
			}
			err := usageRepo.RecordObservedCollectionStart(context.WithoutCancel(cbCtx), ports.ObservedCollectionStart{
				ObservedAtMS:       ev.ObservedAtMS,
				RetainedQueue:      ev.RetainedQueue,
				Transport:          ev.Transport,
				SourceID:           ev.SourceID,
				TargetID:           ev.TargetID,
				Incarnation:        ev.Incarnation,
				RetentionBudgetMS:  ev.RetentionBudgetMS,
				ObservedDisableSeq: ev.PreObserveSeq,
				HasDisableSeq:      ev.PreObserveSeqSet,
				InitialRunObserve:  ev.InitialRunObserve,
				ForceGapAdvance:    ev.ForceGapAdvance,
				StillActive: func() bool {
					if ev.RunID == 0 {
						return true
					}
					if !ev.InitialRunObserve && !ev.ForceGapAdvance {
						return manager.StartCount() == ev.RunID
					}
					return manager.ActiveRun(ev.RunID)
				},
			})
			if err == nil {
				observedCount.Add(1)
			}
			return err
		},
		func(cbCtx context.Context, _ uint64, _ string) {
			_ = usageRepo.RecordUnreplayedGap(context.WithoutCancel(cbCtx), clockMS.Load())
		},
	)

	rID, err := resourcepolicy.NewRuleID()
	if err != nil {
		t.Fatalf("new rule id: %v", err)
	}
	dur := int64(60_000)
	rule := resourcepolicy.QuotaRule{
		ID: rID, Metric: resourcepolicy.MetricRequest, LimitValue: 10,
		Window:      resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowRolling, DurationMS: &dur},
		Enforcement: resourcepolicy.EnforcementSoft, Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityNone,
	}

	httpSource := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v0/management/usage-queue" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `[]`)
	}))

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	stopCh := make(chan struct{})
	var stopOnce sync.Once
	closeStop := func() { stopOnce.Do(func() { close(stopCh) }) }

	dropConn1Gate := make(chan struct{})
	var dropConn1Once sync.Once
	dropConn1 := func() { dropConn1Once.Do(func() { close(dropConn1Gate) }) }

	var subSeq atomic.Int32
	var conn1PongCount atomic.Int32
	var serverWG sync.WaitGroup

	serverWG.Add(1)
	go func() {
		defer serverWG.Done()
		for {
			c, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			serverWG.Add(1)
			go func(conn net.Conn) {
				defer serverWG.Done()
				defer func() { _ = conn.Close() }()

				connDone := make(chan struct{})
				defer close(connDone)
				var isSub1 atomic.Bool
				go func() {
					select {
					case <-dropConn1Gate:
						if isSub1.Load() {
							_ = conn.Close()
						}
					case <-stopCh:
						_ = conn.Close()
					case <-connDone:
					}
				}()

				reader := bufio.NewReader(conn)
				var subID int32
				for {
					parts, parseErr := parseRESPCommand(reader)
					if parseErr != nil || len(parts) == 0 {
						return
					}
					switch strings.ToUpper(parts[0]) {
					case "AUTH":
						if _, wErr := io.WriteString(conn, "+OK\r\n"); wErr != nil {
							return
						}
					case "LPOP", "RPOP":
						if _, wErr := io.WriteString(conn, "*-1\r\n"); wErr != nil {
							return
						}
					case "SUBSCRIBE":
						subID = subSeq.Add(1)
						if subID == 1 {
							isSub1.Store(true)
						}
						ch := ""
						if len(parts) > 1 {
							ch = parts[1]
						}
						if _, wErr := io.WriteString(conn, "*3\r\n$9\r\nsubscribe\r\n$"+strconv.Itoa(len(ch))+"\r\n"+ch+"\r\n:1\r\n"); wErr != nil {
							return
						}
					case "PING":
						if _, wErr := io.WriteString(conn, "+PONG\r\n"); wErr != nil {
							return
						}
						if subID == 1 {
							conn1PongCount.Add(1)
						}
					}
				}
			}(c)
		}
	}()

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		closeStop()
		_ = ln.Close()
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer stopCancel()
		if stopErr := manager.StopAndWait(stopCtx); stopErr != nil {
			t.Errorf("StopAndWait: %v", stopErr)
		}
		serverWG.Wait()
		httpSource.Close()
	})

	// 1. Run 1 establishes healthy HTTP observation at tRun1.
	cfgA := RuntimeConfig{
		CPAUpstreamURL:          httpSource.URL,
		ManagementKey:           "management-key",
		CollectorMode:           "http",
		PollInterval:            15 * time.Millisecond,
		RetentionBudgetMS:       60_000,
		RetentionBudgetVerified: true,
	}
	manager.Start(ctx, cfgA)
	waitForCondition(t, 3*time.Second, func() bool {
		cur := manager.Status()
		return cur.Collector == "running" && cur.LastSuccessfulPollAt == tRun1 && observedCount.Load() >= 1
	}, "Run 1 HTTP poll and observation")

	// 2. Switch to subscribe with initial notifyObserved failing -> SUBSCRIBE + PONGs must NOT stamp LastSuccessfulPollAt.
	const tSubStart = tRun1 + 10_000
	obsBeforeSub := observedCount.Load()
	failSubObserve.Store(true)
	clockMS.Store(tSubStart)
	cfgSub := RuntimeConfig{
		CPAUpstreamURL:          "http://" + ln.Addr().String(),
		ManagementKey:           "management-key",
		CollectorMode:           "subscribe",
		Queue:                   "usage",
		PollInterval:            15 * time.Millisecond,
		RetentionBudgetMS:       60_000,
		RetentionBudgetVerified: true,
	}
	manager.Start(ctx, cfgSub)

	waitForCondition(t, 3*time.Second, func() bool {
		return failedSubObsCount.Load() >= 1 && conn1PongCount.Load() >= 1 && manager.Status().Collector == "running"
	}, "conn 1 SUBSCRIBE failed observe + PONG")

	stFailed := manager.Status()
	if stFailed.Transport != "subscribe" || stFailed.StartedAt != tSubStart || stFailed.LastSuccessfulPollAt != 0 {
		t.Fatalf("failed-observe subscribe status = %+v, want Transport=subscribe StartedAt=%d LastSuccessfulPollAt=0", stFailed, tSubStart)
	}
	if observedCount.Load() != obsBeforeSub {
		t.Fatalf("observedCount advanced on failed observe: got %d, want %d", observedCount.Load(), obsBeforeSub)
	}
	if gotStart := readSQLSettingInt64(t, sqlDB, sqliterepo.FreshUsageCollectionStartedAtMSKey); gotStart != tRun1 {
		t.Fatalf("SQLite %s changed on failed subscribe observe: got %d, want %d", sqliterepo.FreshUsageCollectionStartedAtMSKey, gotStart, tRun1)
	}

	if !stFailed.SourceContinuityRisk {
		t.Fatalf("failed-observe subscribe status = %+v, want SourceContinuityRisk=true", stFailed)
	}
	wmFailed, resFailed := evaluateLiveWatermarkAndSoftQuota(t, ctx, sqlDB, kID, rule, tSubStart+5_000, stFailed.Collector, stFailed, tRun1)
	if wmFailed.Watermark.State != quotaevaluation.WatermarkStateGap ||
		wmFailed.Watermark.Reason != "source_continuity_risk" ||
		!resFailed.Blocked || resFailed.State != quotaevaluation.SoftHoldStateCoverageBlocked {
		t.Fatalf("failed-observe subscribe evaluation = wm:%+v res:%+v, want gap(source_continuity_risk)+coverage_blocked", wmFailed.Watermark, resFailed)
	}

	// 3. Heal observation and force reconnect -> conn 2 SUBSCRIBE + notifyObserved commit -> current.
	const tSubRecover = tRun1 + 20_000
	clockMS.Store(tSubRecover)
	failSubObserve.Store(false)
	dropConn1()

	waitForCondition(t, 5*time.Second, func() bool {
		cur := manager.Status()
		return cur.Collector == "running" && cur.Transport == "subscribe" &&
			cur.LastSuccessfulPollAt >= tSubRecover && observedCount.Load() > obsBeforeSub
	}, "conn 2 SUBSCRIBE observation recovery")

	sourceIDSub := ComputeSourceID("subscribe", cfgSub, "usage")
	if gotStart := readSQLSettingInt64(t, sqlDB, sqliterepo.FreshUsageCollectionStartedAtMSKey); gotStart != tSubRecover {
		t.Fatalf("SQLite %s = %d after subscribe recovery, want %d", sqliterepo.FreshUsageCollectionStartedAtMSKey, gotStart, tSubRecover)
	}
	if gotSource := readSQLSettingString(t, sqlDB, sqliterepo.FreshUsageLastSourceIDKey); gotSource != sourceIDSub {
		t.Fatalf("SQLite %s = %q after subscribe recovery, want %q", sqliterepo.FreshUsageLastSourceIDKey, gotSource, sourceIDSub)
	}

	// Within the same run after initial failed observe, GA-01 latches SourceContinuityRisk=true.
	stSameRun := manager.Status()
	if !stSameRun.SourceContinuityRisk {
		t.Fatalf("expected same-run SourceContinuityRisk=true after failed observe, got %+v", stSameRun)
	}
	wmSameRun, resSameRun := evaluateLiveWatermarkAndSoftQuota(t, ctx, sqlDB, kID, rule, tSubRecover+5_000, stSameRun.Collector, stSameRun, tRun1)
	if wmSameRun.Watermark.State != quotaevaluation.WatermarkStateGap ||
		(wmSameRun.Watermark.Reason != "unreplayed_usage_gap" && wmSameRun.Watermark.Reason != "source_continuity_risk") ||
		!resSameRun.Blocked || resSameRun.State != quotaevaluation.SoftHoldStateCoverageBlocked {
		t.Fatalf("same-run post-failed-observe recovery = wm:%+v res:%+v, want gap+coverage_blocked", wmSameRun.Watermark, resSameRun)
	}

	// Cleanly stopping the recovered run and starting a fresh subscribe run on the same
	// runtime incarnation resets the run latch and restores current.
	if err := manager.StopAndWait(ctx); err != nil {
		t.Fatalf("StopAndWait before clean sub run: %v", err)
	}
	const tCleanSub = tSubRecover + 5_000
	clockMS.Store(tCleanSub)
	obsBeforeClean := observedCount.Load()
	manager.Start(ctx, cfgSub)
	waitForCondition(t, 5*time.Second, func() bool {
		cur := manager.Status()
		return cur.Collector == "running" && cur.Transport == "subscribe" &&
			cur.LastSuccessfulPollAt >= tCleanSub && !cur.SourceContinuityRisk && observedCount.Load() > obsBeforeClean
	}, "clean subscribe run after healed observation")

	wmRecov, resRecov := evaluateLiveWatermarkAndSoftQuota(t, ctx, sqlDB, kID, rule, tCleanSub+5_000, manager.Status().Collector, manager.Status(), tRun1)
	if wmRecov.Watermark.State != quotaevaluation.WatermarkStateCurrent || resRecov.Blocked {
		t.Fatalf("recovered subscribe evaluation = wm:%+v res:%+v, want current & unblocked", wmRecov.Watermark, resRecov)
	}
}
