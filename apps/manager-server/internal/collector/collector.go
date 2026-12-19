package collector

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/config"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/http/middleware"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/httpqueue"
	deadletterrepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/deadletter"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/resp"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/cpa"
	quotasnapshotsvc "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/quotasnapshot"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/sqliteutil"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/store"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/usage"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/usageidentity"
)

type Status struct {
	SourceContinuityRisk bool   `json:"sourceContinuityRisk"`
	PendingItems         int    `json:"pendingItems"`
	PendingBytes         int64  `json:"pendingBytes"`
	PendingSince         int64  `json:"pendingSince,omitempty"`
	PersistenceBlocked   bool   `json:"persistenceBlocked"`
	PostCommitUncertain  int64  `json:"postCommitUncertain"`
	Collector            string `json:"collector"`
	Upstream             string `json:"upstream"`
	Mode                 string `json:"mode"`
	Transport            string `json:"transport"`
	Queue                string `json:"queue"`
	LastConsumedAt       int64  `json:"lastConsumedAt"`
	LastInsertedAt       int64  `json:"lastInsertedAt"`
	StartedAt            int64  `json:"startedAt,omitempty"`
	LastSuccessfulPollAt int64  `json:"lastSuccessfulPollAt,omitempty"`
	TotalInserted        int64  `json:"totalInserted"`
	TotalSkipped         int64  `json:"totalSkipped"`
	DeadLetters          int64  `json:"deadLetters"`
	LastError            string `json:"lastError,omitempty"`
	PersistBusyRetries   int64  `json:"persistBusyRetries"`
	LastPersistError     string `json:"lastPersistError,omitempty"`
}

// DeadLetterReconciliation reports the outcome of an explicit non-destructive
// reconciliation check for a blocked uncertain dead-letter write.
type DeadLetterReconciliation struct {
	Reconciled   bool
	Retried      bool
	StillBlocked bool
}

type RuntimeConfig struct {
	CPAUpstreamURL          string
	ManagementKey           string
	CollectorMode           string
	Queue                   string
	PopSide                 string
	BatchSize               int
	PollInterval            time.Duration
	TLSSkipVerify           bool
	SourceScope             string
	RetentionBudgetMS       int64
	RetentionBudgetVerified bool
}

type UsageEventHandler interface {
	HandleUsageEvents(ctx context.Context, cfg RuntimeConfig, events []usage.Event)
}

type UsageEventHandlerFunc func(ctx context.Context, cfg RuntimeConfig, events []usage.Event)

func (f UsageEventHandlerFunc) HandleUsageEvents(ctx context.Context, cfg RuntimeConfig, events []usage.Event) {
	if f != nil {
		f(ctx, cfg, events)
	}
}

type UsageRuntimeConfigHandler interface {
	UpdateRuntimeConfig(ctx context.Context, cfg RuntimeConfig)
}

type UsageRuntimeConfigRejecter interface {
	RejectRuntimeConfig(cfg RuntimeConfig)
}

type usageRuntimeConfigBinder interface {
	BindRuntimeConfig(ctx context.Context, cfg RuntimeConfig)
}

type Manager struct {
	// Recovery metadata is scoped to the currently admitted run and only
	// influences coverage for an identical upstream transport/source.
	recoveredReceipt receiptRecovery
	// One transport run owns receipt admission at a time, including across Start.
	runGateOnce                sync.Once
	runGate                    chan struct{}
	pendingMu                  sync.Mutex
	pending                    *pendingUsageBatch
	hasPending                 atomic.Bool
	reconcileChOnce            sync.Once
	reconcileCh                chan deadLetterReconcileRequest
	deadLetterProbeTick        time.Duration
	waitingDeadLetterReconcile atomic.Bool
	deadLetterBlocked          atomic.Bool
	base                       config.Config
	store                      *store.Store
	snapshotResolver           *authSnapshotResolver
	quotaSnapshots             *quotasnapshotsvc.Service
	usageEventHandler          UsageEventHandler
	mu                         sync.Mutex
	cancel                     context.CancelFunc
	status                     Status
	runtimeCfg                 RuntimeConfig
	// authRejected reports that the CPA refused the management credential this
	// Collector is running with. The Collector stops itself first: resending a
	// refused credential is what turns a rotation into an IP ban.
	authRejected func(runID uint64)
	// running notifies a consumer on healthy Collector polls until it
	// acknowledges readiness for runID by returning true.
	running             func(ctx context.Context, runID uint64, cfg RuntimeConfig) bool
	runningAckRunID     uint64
	runningAckZero      bool
	runningAttemptRunID uint64
	runningLastAttempt  time.Time
	// starts counts how many runs this Manager has opened. It is the identity of
	// the running Collector: every Start supersedes the previous run, so a caller
	// that must not restart one can prove it did not by seeing this unchanged.
	starts                 uint64
	inFlight               map[uint64]chan struct{}
	runRetention           map[uint64]runRetentionState
	activePollMu           sync.Mutex
	activePollCond         *sync.Cond
	activePolls            int
	nowFn                  func() int64
	httpClient             *http.Client
	subscribePingInterval  time.Duration
	subscribePongTimeout   time.Duration
	preObserveSeqFn        func(ctx context.Context) (int64, bool)
	onObserved             func(ctx context.Context, ev ObservationEvent) error
	onUnreplayedDisconnect func(ctx context.Context, runID uint64, transport string)
	onFirstPollError       func(ctx context.Context, runID uint64, transport string, err error)
}

type runRetentionState struct {
	budgetMS int64
	verified bool
}

// ObservationEvent describes one Collector poll/subscribe observation or
// retained-queue heartbeat for atomic provenance persistence.
type ObservationEvent struct {
	RunID                   uint64
	Transport               string
	SourceID                string
	RetentionBudgetMS       int64
	RetentionBudgetVerified bool
	ObservedAtMS            int64
	RetainedQueue           bool
	InitialRunObserve       bool
	ForceGapAdvance         bool
	HadPollError            bool
	OutageMS                int64
	PreObserveSeq           int64
	PreObserveSeqSet        bool
}

func NewManager(base config.Config, store *store.Store) *Manager {
	return &Manager{
		base:             base,
		store:            store,
		snapshotResolver: newAuthSnapshotResolver(),
		quotaSnapshots:   quotasnapshotsvc.New(store),
		status: Status{
			Collector: "stopped",
			Mode:      collectorMode(base.CollectorMode),
			Queue:     base.Queue,
		},
		inFlight:     make(map[uint64]chan struct{}),
		runRetention: make(map[uint64]runRetentionState),
	}
}

const trialHoldCollectorPollInterval = 100 * time.Millisecond

// MaxRetainedQueueOutageMS bounds the FIFO queue outage duration across which
// CPA's 60s retained queue can recover without an unreplayed gap.
const (
	MaxRetainedQueueOutageMS         int64 = 45_000
	RetainedQueueHeartbeatIntervalMS int64 = 5_000
	defaultSubscribePingInterval           = 15 * time.Second
	defaultSubscribePongTimeout            = 10 * time.Second
)

var errPreObserveSeqUnavailable = errors.New("usage monitoring disable sequence unavailable")

// VerifiedRetentionBudgetMS computes the conservative retained-queue outage
// budget (75% of CPA retention, capped at 45s) when CPA config retention is
// verified. Unverified or non-positive values return 0 so callers fail closed.
func VerifiedRetentionBudgetMS(cfg cpa.UsageConfig) int64 {
	if !cfg.RetentionVerified || cfg.RedisUsageQueueRetentionSeconds <= 0 {
		return 0
	}
	if cfg.RedisUsageQueueRetentionSeconds >= 60 {
		return MaxRetainedQueueOutageMS
	}
	budget := (int64(cfg.RedisUsageQueueRetentionSeconds) * 1000 * 3) / 4
	if budget > MaxRetainedQueueOutageMS {
		return MaxRetainedQueueOutageMS
	}
	if budget <= 0 {
		return 0
	}
	return budget
}

// ComputeSourceID returns a deterministic, secret-free identifier for one
// upstream queue/channel source so switching CPA URL, transport, queue, or
// installation scope cannot inherit continuity from an earlier source.
func ComputeSourceID(transport string, cfg RuntimeConfig, fallbackQueue string) string {
	t := strings.ToLower(strings.TrimSpace(transport))
	endpoint := canonicalSourceEndpoint(cfg.CPAUpstreamURL)
	queue := ""
	popSide := ""
	if t == "resp" || t == "subscribe" {
		queue = strings.TrimSpace(valueOr(cfg.Queue, fallbackQueue))
	}
	if t == "resp" {
		popSide = strings.ToLower(strings.TrimSpace(cfg.PopSide))
	}
	h := sha256.New()
	_, _ = io.WriteString(h, t)
	_, _ = h.Write([]byte{0})
	_, _ = io.WriteString(h, endpoint)
	_, _ = h.Write([]byte{0})
	_, _ = io.WriteString(h, queue)
	_, _ = h.Write([]byte{0})
	_, _ = io.WriteString(h, popSide)
	_, _ = h.Write([]byte{0})
	_, _ = io.WriteString(h, strings.TrimSpace(cfg.SourceScope))
	return hex.EncodeToString(h.Sum(nil))
}

func canonicalSourceEndpoint(rawURL string) string {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return trimmed
	}
	u.User = nil
	u.Scheme = strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if (u.Scheme == "http" && port == "80") || (u.Scheme == "https" && port == "443") ||
		(u.Scheme == "redis" && port == "6379") || (u.Scheme == "rediss" && port == "6380") {
		port = ""
	}
	if port != "" {
		u.Host = net.JoinHostPort(host, port)
	} else {
		u.Host = host
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}

type pollRunObservationState struct {
	observed            bool
	hadPollError        bool
	unreplayedLoss      bool
	disconnectNotified  bool
	firstPollErrSent    bool
	healthyInAttempt    bool
	drainingInitial     bool
	drainPreSeq         int64
	drainPreSeqSet      bool
	firstPollFailedAtMS int64
	lastHealthyPollMS   int64
	lastHealthySeq      int64
	lastHealthySeqSet   bool
	lastPersistedAtMS   int64
}

func (s *pollRunObservationState) resetDrain() {
	s.drainingInitial = false
	s.drainPreSeq = 0
	s.drainPreSeqSet = false
}
func (m *Manager) ensurePollCondLocked() *sync.Cond {
	if m.activePollCond == nil {
		m.activePollCond = sync.NewCond(&m.activePollMu)
	}
	return m.activePollCond
}

func (m *Manager) beginPoll() (func(), bool) {
	m.activePollMu.Lock()
	if middleware.IsProcessTrialHoldActive() {
		m.activePollMu.Unlock()
		return nil, false
	}
	m.ensurePollCondLocked()
	m.activePolls++
	m.activePollMu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			m.activePollMu.Lock()
			m.activePolls--
			m.ensurePollCondLocked().Broadcast()
			m.activePollMu.Unlock()
		})
	}, true
}

// QuiesceForTrialHold waits until any in-flight CPA batch pop and SQLite event
// persistence has completed while the process-wide trial hold is active.
func (m *Manager) QuiesceForTrialHold(ctx context.Context) error {
	if m == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() {
		m.activePollMu.Lock()
		m.ensurePollCondLocked().Broadcast()
		m.activePollMu.Unlock()
	})
	defer stop()

	m.activePollMu.Lock()
	defer m.activePollMu.Unlock()
	cond := m.ensurePollCondLocked()
	for m.activePolls > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		cond.Wait()
	}
	if m.hasPendingUsage() || m.Status().PendingItems > 0 {
		return errors.New("collector has an unresolved usage receipt")
	}
	return ctx.Err()
}

func (m *Manager) hasPendingUsage() bool {
	if m == nil {
		return false
	}
	return m.hasPending.Load()
}

func (m *Manager) reconcileDeadLetterChan() chan deadLetterReconcileRequest {
	m.reconcileChOnce.Do(func() {
		m.reconcileCh = make(chan deadLetterReconcileRequest)
	})
	return m.reconcileCh
}

func (m *Manager) deadLetterProbeInterval() time.Duration {
	if m != nil && m.deadLetterProbeTick > 0 {
		return m.deadLetterProbeTick
	}
	return 5 * time.Second
}

func (m *Manager) ensureReceiptCapacity(ctx context.Context) error {
	if !m.hasPendingUsage() {
		return nil
	}
	return m.resumePendingUsage(ctx)
}

func waitWhileTrialHoldActive(ctx context.Context) error {
	for middleware.IsProcessTrialHoldActive() {
		if err := ctx.Err(); err != nil {
			return err
		}
		timer := time.NewTimer(trialHoldCollectorPollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	return ctx.Err()
}

func (m *Manager) Start(ctx context.Context, cfg RuntimeConfig) {
	startedAt := m.nowMS()
	m.mu.Lock()
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
	m.runtimeCfg = cfg
	m.starts++
	runID := m.starts
	m.runningAckZero = false
	m.runningAttemptRunID = 0
	m.runningLastAttempt = time.Time{}
	handler := m.usageEventHandler
	m.status.Collector = "starting"
	m.status.Upstream = cfg.CPAUpstreamURL
	m.status.Mode = collectorMode(valueOr(cfg.CollectorMode, m.base.CollectorMode))
	m.status.Transport = ""
	m.status.Queue = valueOr(cfg.Queue, m.base.Queue)
	m.status.StartedAt = startedAt
	m.status.LastSuccessfulPollAt = 0
	m.status.LastError = ""
	runCtx, cancel := context.WithCancel(ctx)
	m.cancel = cancel
	if m.inFlight == nil {
		m.inFlight = make(map[uint64]chan struct{})
	}
	if m.runRetention == nil {
		m.runRetention = make(map[uint64]runRetentionState)
	}
	for id := range m.runRetention {
		if id+4 < runID {
			delete(m.runRetention, id)
		}
	}
	if cfg.RetentionBudgetVerified {
		budget := cfg.RetentionBudgetMS
		if budget < 0 {
			budget = 0
		}
		m.runRetention[runID] = runRetentionState{budgetMS: budget, verified: true}
	}
	runDone := make(chan struct{})
	m.inFlight[runID] = runDone
	var remaining atomic.Int32
	remaining.Store(1)
	runtimeHandler, hasRuntimeHandler := handler.(UsageRuntimeConfigHandler)
	if hasRuntimeHandler {
		remaining.Add(1)
	}
	m.mu.Unlock()

	finishPart := func() {
		if remaining.Add(-1) == 0 {
			m.mu.Lock()
			delete(m.inFlight, runID)
			m.mu.Unlock()
			close(runDone)
		}
	}
	if binder, ok := handler.(usageRuntimeConfigBinder); ok && runCtx.Err() == nil {
		binder.BindRuntimeConfig(runCtx, cfg)
	}
	if hasRuntimeHandler {
		go func() {
			defer finishPart()
			if runCtx.Err() != nil {
				return
			}
			runtimeHandler.UpdateRuntimeConfig(runCtx, cfg)
		}()
	}
	go func() {
		defer finishPart()
		m.run(runCtx, cancel, cfg, runID)
	}()
}

func (m *Manager) Stop() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
	m.status.Collector = "stopped"
}

// RejectRuntimeConfig notifies the registered usage event handler that cfg's
// management credential was refused so downstream automation workers immediately
// stop presenting that credential on background retries or cooldown ticks.
func (m *Manager) RejectRuntimeConfig(cfg RuntimeConfig) {
	if m == nil {
		return
	}
	m.mu.Lock()
	handler := m.usageEventHandler
	m.mu.Unlock()
	if rejecter, ok := handler.(UsageRuntimeConfigRejecter); ok {
		rejecter.RejectRuntimeConfig(cfg)
	}
}

// StopAndWait cancels the active run and blocks until every started Collector
// goroutine (including superseded runs and auth-rejection callbacks) has exited
// or ctx expires.
func (m *Manager) StopAndWait(ctx context.Context) error {
	if m == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	for {
		m.mu.Lock()
		if m.cancel != nil {
			m.cancel()
			m.cancel = nil
		}
		m.status.Collector = "stopped"
		if len(m.inFlight) == 0 {
			pending := m.hasPendingUsage() || m.status.PendingItems > 0
			m.mu.Unlock()
			if pending {
				return m.flushStoppedPendingUsage(ctx)
			}
			return nil
		}
		var waitCh chan struct{}
		for _, ch := range m.inFlight {
			waitCh = ch
			break
		}
		m.mu.Unlock()
		select {
		case <-waitCh:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// flushStoppedPendingUsage uses the caller's bounded shutdown context. A
// trial hold that already owns the write fence must fail closed, not permit a
// late recovery writer. The normal run is joined before this path is reached.
func (m *Manager) flushStoppedPendingUsage(ctx context.Context) error {
	flushCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if !m.acquireReceiptRun(flushCtx) {
		return errors.Join(errors.New("collector has an unresolved usage receipt"), flushCtx.Err())
	}
	defer m.releaseReceiptRun()
	m.mu.Lock()
	stopped := m.cancel == nil && len(m.inFlight) == 0
	m.mu.Unlock()
	if !stopped {
		return errors.New("collector restarted while stopping")
	}
	endPoll, ok := m.beginPoll()
	if !ok {
		return errors.New("collector has an unresolved usage receipt during trial hold")
	}
	defer endPoll()
	if err := m.resumePendingUsage(flushCtx); err != nil {
		return errors.Join(errors.New("collector has an unresolved usage receipt"), err)
	}
	return nil
}

// CancelRuntime cancels the active Collector run without waiting on goroutines
// and returns a wait closure that blocks until all currently in-flight runs
// (including auth-rejection callbacks) exit or ctx expires.
func (m *Manager) CancelRuntime() func(context.Context) error {
	return m.CancelRun(0)
}

// CancelRun cancels runID if it is the current run (or any active run when
// runID == 0) without waiting on goroutines, and returns a wait closure that
// blocks until that run (or all snapshotted in-flight runs when runID == 0)
// exits or ctx expires.
func (m *Manager) CancelRun(runID uint64) func(context.Context) error {
	if m == nil {
		return func(context.Context) error { return nil }
	}
	m.mu.Lock()
	if runID == 0 || m.starts == runID {
		if m.cancel != nil {
			m.cancel()
			m.cancel = nil
		}
		m.status.Collector = "stopped"
	}
	var waitChans []chan struct{}
	if runID != 0 {
		if ch := m.inFlight[runID]; ch != nil {
			waitChans = []chan struct{}{ch}
		}
	} else if len(m.inFlight) > 0 {
		waitChans = make([]chan struct{}, 0, len(m.inFlight))
		for _, ch := range m.inFlight {
			waitChans = append(waitChans, ch)
		}
	}
	m.mu.Unlock()
	return func(ctx context.Context) error {
		if ctx == nil {
			ctx = context.Background()
		}
		for _, ch := range waitChans {
			select {
			case <-ch:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	}
}

// ActiveRun reports whether runID (or any run when runID == 0) is currently active.
func (m *Manager) ActiveRun(runID uint64) bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cancel == nil || m.status.Collector == "stopped" {
		return false
	}
	return runID == 0 || m.starts == runID
}

// StartCount is the identity of the running Collector: one increment per Start.
// A caller that must not restart a live Collector proves it did not by comparing
// this before and after, which a phase string alone cannot show — a restart is
// observable as "starting" only for a moment.
func (m *Manager) StartCount() uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.starts
}

func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.status
}

// ActiveRuntimeConfig reports the configuration of the currently active
// Collector run, or false when the Collector is stopped.
func (m *Manager) ActiveRuntimeConfig() (RuntimeConfig, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cancel == nil || m.status.Collector == "stopped" {
		return RuntimeConfig{}, false
	}
	return m.runtimeCfg, true
}

// ActiveRunConfig reports the configuration of runID when runID is the
// currently active, non-stopped Collector run.
func (m *Manager) ActiveRunConfig(runID uint64) (RuntimeConfig, bool) {
	if m == nil || runID == 0 {
		return RuntimeConfig{}, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.starts != runID || m.cancel == nil || m.status.Collector == "stopped" {
		return RuntimeConfig{}, false
	}
	return m.runtimeCfg, true
}

func (m *Manager) SetUsageEventHandler(handler UsageEventHandler) {
	m.mu.Lock()
	m.usageEventHandler = handler
	cfg := m.runtimeCfg
	running := m.cancel != nil
	m.mu.Unlock()
	if running {
		if runtimeHandler, ok := handler.(UsageRuntimeConfigHandler); ok {
			runtimeHandler.UpdateRuntimeConfig(context.Background(), cfg)
		}
	}
}

func (m *Manager) setStatus(update func(*Status)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	update(&m.status)
}

// SetAuthRejectionHandler installs the report of a CPA refusal of this
// Collector's management credential. The Collector stops before it reports: a
// refused credential is terminal until the connection is rebound, and every
// further request is one more failed attempt against a CPA that bans an address
// after a handful of them.
func (m *Manager) SetAuthRejectionHandler(handler func()) {
	if handler == nil {
		m.SetAuthRejectionRunHandler(nil)
		return
	}
	m.SetAuthRejectionRunHandler(func(uint64) { handler() })
}

// SetAuthRejectionRunHandler installs a run-scoped credential refusal callback
// receiving the StartCount identity of the Collector run that hit the refusal.
func (m *Manager) SetAuthRejectionRunHandler(handler func(runID uint64)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.authRejected = handler
}

// SetRunningHandler installs a callback invoked once when a Collector run
// proves transport readiness and transitions into "running".
func (m *Manager) SetRunningHandler(handler func(ctx context.Context, cfg RuntimeConfig)) {
	if handler == nil {
		m.SetRunningRunHandler(nil)
		return
	}
	m.SetRunningRunHandler(func(ctx context.Context, _ uint64, cfg RuntimeConfig) bool {
		handler(ctx, cfg)
		return true
	})
}

// SetRunningRunHandler installs a run-scoped readiness callback invoked on
// healthy Collector polls until it acknowledges readiness for runID by
// returning true.
func (m *Manager) SetRunningRunHandler(handler func(ctx context.Context, runID uint64, cfg RuntimeConfig) bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.running = handler
	m.runningAckRunID = 0
	m.runningAckZero = false
	m.runningAttemptRunID = 0
	m.runningLastAttempt = time.Time{}
}

// SetNowFunc overrides the Manager millisecond clock for deterministic tests.
func (m *Manager) SetNowFunc(fn func() int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nowFn = fn
}

// SetSubscribeKeepalive overrides the subscribe idle PING interval and PONG
// response timeout (primarily for deterministic tests). Non-positive values
// keep the corresponding default.
func (m *Manager) SetSubscribeKeepalive(pingInterval, pongTimeout time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.subscribePingInterval = pingInterval
	m.subscribePongTimeout = pongTimeout
}

func (m *Manager) nowMS() int64 {
	m.mu.Lock()
	fn := m.nowFn
	m.mu.Unlock()
	if fn != nil {
		return fn()
	}
	return time.Now().UnixMilli()
}

// SetPreObserveSeqFunc installs a callback snapshotting the current durable
// disable sequence immediately before a poll or subscription attempt begins.
func (m *Manager) SetPreObserveSeqFunc(fn func(ctx context.Context) (int64, bool)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.preObserveSeqFn = fn
}

// SetObservationCallbacks installs run-scoped callbacks invoked when a
// Collector run establishes proven observation or heartbeat and when an
// unreplayed gap occurs (Pub/Sub disconnect, post-pop DB failure, or outage
// exceeding MaxRetainedQueueOutageMS).
func (m *Manager) SetObservationCallbacks(
	onObserved func(ctx context.Context, ev ObservationEvent) error,
	onUnreplayedDisconnect func(ctx context.Context, runID uint64, transport string),
) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.onObserved = onObserved
	m.onUnreplayedDisconnect = onUnreplayedDisconnect
}

// SetFirstPollErrorHandler installs a callback invoked once per run if its
// first poll fails before establishing observation.
func (m *Manager) SetFirstPollErrorHandler(fn func(ctx context.Context, runID uint64, transport string, err error)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.onFirstPollError = fn
}

// SetHTTPClient overrides the HTTP client used by HTTP usage-queue polling.
func (m *Manager) SetHTTPClient(client *http.Client) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.httpClient = client
}

// SetRunRetentionBudget binds the verified retained-queue outage budget for
// runID after CPA management config inspection finishes.
func (m *Manager) SetRunRetentionBudget(runID uint64, budgetMS int64) {
	if m == nil || runID == 0 {
		return
	}
	if budgetMS < 0 {
		budgetMS = 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.starts != runID {
		return
	}
	if m.runRetention == nil {
		m.runRetention = make(map[uint64]runRetentionState)
	}
	m.runRetention[runID] = runRetentionState{budgetMS: budgetMS, verified: true}
}

func (m *Manager) retentionBudget(runID uint64, cfg RuntimeConfig) (int64, bool) {
	m.mu.Lock()
	state, ok := m.runRetention[runID]
	m.mu.Unlock()
	if ok && state.verified {
		return state.budgetMS, true
	}
	if cfg.RetentionBudgetVerified {
		if cfg.RetentionBudgetMS < 0 {
			return 0, true
		}
		return cfg.RetentionBudgetMS, true
	}
	return 0, false
}

func (m *Manager) snapshotPreObserveSeq(ctx context.Context) (seq int64, ok bool, configured bool) {
	m.mu.Lock()
	fn := m.preObserveSeqFn
	m.mu.Unlock()
	if fn == nil {
		return 0, false, false
	}
	seq, ok = fn(ctx)
	return seq, ok, true
}

func (m *Manager) notifyObserved(ctx context.Context, ev ObservationEvent, allowStoppedFlush bool) (bool, error) {
	m.mu.Lock()
	sameRun := ev.RunID == 0 || m.starts == ev.RunID
	active := sameRun && ((ctx == nil || ctx.Err() == nil) && m.cancel != nil && m.status.Collector != "stopped" || allowStoppedFlush)
	fn := m.onObserved
	m.mu.Unlock()
	if !active {
		return false, nil
	}
	if fn == nil {
		return true, nil
	}
	if err := fn(ctx, ev); err != nil {
		return false, err
	}
	return true, nil
}

func (m *Manager) notifyUnreplayedDisconnect(ctx context.Context, runID uint64, transport string) {
	m.mu.Lock()
	sameRun := runID == 0 || m.starts == runID
	fn := m.onUnreplayedDisconnect
	m.mu.Unlock()
	if sameRun && fn != nil {
		fn(ctx, runID, transport)
	}
}

func (m *Manager) notifyFirstPollError(ctx context.Context, runID uint64, transport string, err error) {
	m.mu.Lock()
	active := (ctx == nil || ctx.Err() == nil) && m.cancel != nil && m.status.Collector != "stopped" && (runID == 0 || m.starts == runID)
	fn := m.onFirstPollError
	m.mu.Unlock()
	if active && fn != nil {
		fn(ctx, runID, transport, err)
	}
}

func (m *Manager) latchRetainedPollError(ctx context.Context, runID uint64, cfg RuntimeConfig, obs *pollRunObservationState, nowMS int64, postPopLoss bool) {
	obs.hadPollError = true
	if !obs.observed && obs.firstPollFailedAtMS == 0 {
		obs.firstPollFailedAtMS = nowMS
	}
	budgetMS, verified := m.retentionBudget(runID, cfg)
	effectiveBudget := budgetMS
	if !verified {
		effectiveBudget = MaxRetainedQueueOutageMS
	}
	exceededStartup := !obs.observed && obs.firstPollFailedAtMS > 0 && (effectiveBudget <= 0 || nowMS-obs.firstPollFailedAtMS > effectiveBudget)
	exceededHealthy := obs.observed && obs.lastHealthyPollMS > 0 && (effectiveBudget <= 0 || nowMS-obs.lastHealthyPollMS > effectiveBudget)
	if postPopLoss || exceededStartup || exceededHealthy {
		obs.unreplayedLoss = true
		m.setRunStatus(ctx, runID, func(status *Status) {
			status.SourceContinuityRisk = true
		})
	}
}

func (m *Manager) recordRetainedPollError(ctx context.Context, runID uint64, transport string, cfg RuntimeConfig, obs *pollRunObservationState, nowMS int64, postPopLoss bool) {
	m.latchRetainedPollError(ctx, runID, cfg, obs, nowMS, postPopLoss)
	if obs.unreplayedLoss && !obs.disconnectNotified {
		obs.disconnectNotified = true
		m.notifyUnreplayedDisconnect(context.WithoutCancel(ctx), runID, transport)
	}
}

func (m *Manager) recordUncertainPop(sourceID string, transport string, observedAtMS int64) {
	if m == nil || sourceID == "" {
		return
	}
	if observedAtMS <= 0 {
		observedAtMS = m.nowMS()
	}
	m.mu.Lock()
	prev := m.recoveredReceipt
	if prev.sourceID == sourceID && prev.receivedAtMS > 0 && prev.receivedAtMS < observedAtMS {
		observedAtMS = prev.receivedAtMS
	}
	m.recoveredReceipt = receiptRecovery{
		sourceID:     sourceID,
		transport:    transport,
		receivedAtMS: observedAtMS,
		uncertainPop: true,
	}
	m.mu.Unlock()
}

func (m *Manager) clearRecoveredReceipt(ctx context.Context, runID uint64, sourceID string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if (ctx != nil && ctx.Err() != nil) || m.cancel == nil || m.status.Collector == "stopped" || (runID != 0 && m.starts != runID) {
		return
	}
	if sourceID == "" || m.recoveredReceipt.sourceID == sourceID {
		m.recoveredReceipt = receiptRecovery{}
	}
}

func (m *Manager) recordRetainedPollSuccess(ctx context.Context, runID uint64, transport string, cfg RuntimeConfig, sourceID string, obs *pollRunObservationState, nowMS int64, preSeq int64, preSeqOK bool) {
	budgetMS, verified := m.retentionBudget(runID, cfg)
	effectiveBudget := budgetMS
	if !verified {
		effectiveBudget = MaxRetainedQueueOutageMS
	}
	var outageMS int64
	if obs.hadPollError && !obs.observed && obs.firstPollFailedAtMS > 0 && nowMS >= obs.firstPollFailedAtMS {
		outageMS = nowMS - obs.firstPollFailedAtMS
	}
	if obs.observed && obs.lastHealthyPollMS > 0 && nowMS > obs.lastHealthyPollMS {
		elapsed := nowMS - obs.lastHealthyPollMS
		if (obs.hadPollError || effectiveBudget <= 0 || elapsed > effectiveBudget) && elapsed > outageMS {
			outageMS = elapsed
		}
	}
	exceededStartup := !obs.observed && obs.hadPollError && obs.firstPollFailedAtMS > 0 && (effectiveBudget <= 0 || nowMS-obs.firstPollFailedAtMS > effectiveBudget)
	exceededHealthy := obs.observed && obs.lastHealthyPollMS > 0 && (effectiveBudget <= 0 || nowMS-obs.lastHealthyPollMS > effectiveBudget)
	if exceededStartup || exceededHealthy {
		obs.unreplayedLoss = true
		m.setRunStatus(ctx, runID, func(status *Status) {
			status.SourceContinuityRisk = true
		})
		if !obs.disconnectNotified {
			obs.disconnectNotified = true
			m.notifyUnreplayedDisconnect(context.WithoutCancel(ctx), runID, transport)
		}
	}
	needPersist := !obs.observed ||
		obs.unreplayedLoss ||
		obs.hadPollError ||
		obs.lastPersistedAtMS == 0 ||
		nowMS-obs.lastPersistedAtMS >= RetainedQueueHeartbeatIntervalMS
	if needPersist {
		ev := ObservationEvent{
			RunID:                   runID,
			Transport:               transport,
			SourceID:                sourceID,
			RetentionBudgetMS:       budgetMS,
			RetentionBudgetVerified: verified,
			ObservedAtMS:            nowMS,
			RetainedQueue:           true,
			InitialRunObserve:       !obs.observed,
			ForceGapAdvance:         obs.unreplayedLoss,
			HadPollError:            obs.hadPollError,
			OutageMS:                outageMS,
			PreObserveSeq:           preSeq,
			PreObserveSeqSet:        preSeqOK,
		}
		if delivered, err := m.notifyObserved(ctx, ev, false); delivered && err == nil {
			m.clearRecoveredReceipt(ctx, runID, sourceID)
			m.setRunStatus(ctx, runID, func(status *Status) { status.SourceContinuityRisk = false })
			obs.observed = true
			obs.hadPollError = false
			obs.unreplayedLoss = false
			obs.disconnectNotified = false
			obs.lastPersistedAtMS = nowMS
			obs.resetDrain()
		}
	} else {
		obs.hadPollError = false
		obs.resetDrain()
	}
	obs.lastHealthyPollMS = nowMS
	obs.lastHealthySeq = preSeq
	obs.lastHealthySeqSet = preSeqOK
	obs.healthyInAttempt = true
}

func (m *Manager) flushRetainedStop(ctx context.Context, runID uint64, transport string, cfg RuntimeConfig, sourceID string, obs *pollRunObservationState) {
	if !obs.observed || obs.hadPollError || obs.unreplayedLoss || obs.drainingInitial || obs.lastHealthyPollMS <= obs.lastPersistedAtMS {
		return
	}
	endPoll, ok := m.beginPoll()
	if !ok {
		return
	}
	defer endPoll()
	seq, seqOK := obs.lastHealthySeq, obs.lastHealthySeqSet
	if !seqOK {
		var configured bool
		seq, seqOK, configured = m.snapshotPreObserveSeq(context.WithoutCancel(ctx))
		if configured && !seqOK {
			return
		}
	}
	budgetMS, verified := m.retentionBudget(runID, cfg)
	_, _ = m.notifyObserved(context.WithoutCancel(ctx), ObservationEvent{
		RunID:                   runID,
		Transport:               transport,
		SourceID:                sourceID,
		RetentionBudgetMS:       budgetMS,
		RetentionBudgetVerified: verified,
		ObservedAtMS:            obs.lastHealthyPollMS,
		RetainedQueue:           true,
		InitialRunObserve:       false,
		ForceGapAdvance:         false,
		PreObserveSeq:           seq,
		PreObserveSeqSet:        seqOK,
	}, true)
}
func (m *Manager) setRunStatus(ctx context.Context, runID uint64, update func(*Status)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if (ctx != nil && ctx.Err() != nil) || (runID != 0 && m.starts != runID) {
		return
	}
	update(&m.status)
}

func (m *Manager) recordSuccessfulPollAt(ctx context.Context, runID uint64, pollAtMS int64) {
	if pollAtMS <= 0 {
		return
	}
	m.setRunStatus(ctx, runID, func(s *Status) {
		if s.StartedAt == 0 {
			s.StartedAt = pollAtMS
		}
		if pollAtMS > s.LastSuccessfulPollAt {
			s.LastSuccessfulPollAt = pollAtMS
		}
	})
}

func (m *Manager) needsRunningProof(runID uint64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cancel == nil || m.status.Collector == "stopped" || (runID != 0 && m.starts != runID) {
		return false
	}
	if m.running == nil {
		return false
	}
	if runID != 0 {
		return m.runningAckRunID != runID
	}
	return !m.runningAckZero
}

func (m *Manager) markRunning(ctx context.Context, runID uint64, cfg RuntimeConfig, transport string) {
	m.markRunningPoll(ctx, runID, cfg, transport, true)
}

func (m *Manager) markRunningPoll(ctx context.Context, runID uint64, cfg RuntimeConfig, transport string, cadenceElapsed bool) {
	startedAt := m.nowMS()
	m.mu.Lock()
	if (ctx != nil && ctx.Err() != nil) || m.cancel == nil || m.status.Collector == "stopped" || (runID != 0 && m.starts != runID) {
		m.mu.Unlock()
		return
	}
	notify := m.running
	acked := notify == nil || (runID != 0 && m.runningAckRunID == runID) || (runID == 0 && m.runningAckZero)
	now := time.Now()
	if !acked && !cadenceElapsed && m.runningAttemptRunID == runID && !m.runningLastAttempt.IsZero() &&
		now.Sub(m.runningLastAttempt) < m.pollInterval(cfg) {
		m.status.Collector = "running"
		m.status.Transport = transport
		if m.status.StartedAt == 0 {
			m.status.StartedAt = startedAt
		}
		m.status.LastError = ""
		m.mu.Unlock()
		return
	}
	if acked {
		m.status.Collector = "running"
		m.status.Transport = transport
		if m.status.StartedAt == 0 {
			m.status.StartedAt = startedAt
		}
		m.status.LastError = ""
		m.mu.Unlock()
		return
	}
	m.runningAttemptRunID = runID
	m.runningLastAttempt = now
	m.mu.Unlock()

	proven := notify(ctx, runID, cfg)

	m.mu.Lock()
	defer m.mu.Unlock()
	if (ctx != nil && ctx.Err() != nil) || m.cancel == nil || m.status.Collector == "stopped" || (runID != 0 && m.starts != runID) {
		return
	}
	if proven {
		if runID != 0 {
			m.runningAckRunID = runID
		} else {
			m.runningAckZero = true
		}
	}
	m.status.Collector = "running"
	m.status.Transport = transport
	if m.status.StartedAt == 0 {
		m.status.StartedAt = startedAt
	}
	m.status.LastError = ""
}

// refuseAuth stops one run and reports the refusal. It acts only on the run that
// met it: the cancel func is that run's own, and a run whose context is already
// cancelled or whose StartCount was superseded by a restart must neither stop
// the new Collector nor record a blocker for a credential the new run does not
// use.
//
// The refusal itself is recorded as LastError, because a stop with no reason is
// the worst answer: the legacy Collector installs no handler, so without this it
// would stop silently and its status page would report a stopped Collector with an
// empty cause. An earlier error is kept if there is one — the refusal is added to
// the record, not used to erase why the Collector was already failing.
func (m *Manager) refuseAuth(ctx context.Context, cancel context.CancelFunc, err error) {
	m.refuseAuthRun(ctx, cancel, 0, err)
}

func (m *Manager) refuseAuthRun(ctx context.Context, cancel context.CancelFunc, runID uint64, err error) {
	if ctx != nil && ctx.Err() != nil {
		return
	}
	m.mu.Lock()
	if (ctx != nil && ctx.Err() != nil) || (runID != 0 && m.starts != runID) {
		m.mu.Unlock()
		return
	}
	m.status.Collector = "stopped"
	if message := authRefusalMessage(err); message != "" {
		if m.status.LastError == "" {
			m.status.LastError = message
		} else {
			m.status.LastError += "; " + message
		}
	}
	rejectedCfg := m.runtimeCfg
	handler := m.usageEventHandler
	report := m.authRejected
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if rejecter, ok := handler.(UsageRuntimeConfigRejecter); ok {
		rejecter.RejectRuntimeConfig(rejectedCfg)
	}
	if report != nil {
		report(runID)
	}
}

// authRefusals are CPA's own replies to a management authentication it refused:
// the messages its RESP protocol writes for an invalid or missing key, a banned
// address, disabled remote management, and the NOAUTH it answers a command with.
// The list is deliberately closed. CPA answers other frames too — its home mode
// greets every RESP connection with `ERR redis usage output disabled in home
// mode` before any command — and treating those as a refused credential would
// stop a Collector that used to fall back to the HTTP queue instead.
var authRefusals = []string{
	"NOAUTH Authentication required.",
	"ERR invalid management key",
	"ERR missing management key",
	"ERR remote management key not set",
	"ERR remote management disabled",
	"ERR IP banned due to too many failed attempts",
}

// authRefusalMessage is the refusal as it is recorded for an operator. It is CPA's
// own text when there is one, so the status page says what the CPA said rather than
// paraphrasing it, and it never carries a credential: CPA's auth frames quote none.
func authRefusalMessage(err error) string {
	var reply *resp.ErrorReply
	if errors.As(err, &reply) {
		if message := strings.TrimSpace(reply.Message); message != "" {
			return "management credential refused: " + message
		}
	}
	if errors.Is(err, httpqueue.ErrRejected) {
		return "management credential refused: the CPA rejected the request"
	}
	return ""
}

// isAuthRefusal reports a management credential the CPA itself refused. Only the
// replies above and an HTTP 401/403 from the usage queue qualify: the server
// answered and refused this credential. Any other error frame, and any plain
// transport error, is not an answer about the credential and stays retryable.
func isAuthRefusal(err error) bool {
	var reply *resp.ErrorReply
	if errors.As(err, &reply) {
		message := strings.TrimSpace(reply.Message)
		for _, refusal := range authRefusals {
			if strings.HasPrefix(message, refusal) {
				return true
			}
		}
		return false
	}
	return errors.Is(err, httpqueue.ErrRejected)
}

func (m *Manager) run(ctx context.Context, cancel context.CancelFunc, cfg RuntimeConfig, runID uint64) {
	if !m.acquireReceiptRun(ctx) {
		return
	}
	defer m.releaseReceiptRun()
	if m.hasPendingUsage() || m.Status().PendingItems > 0 {
		for {
			endPoll, ok := m.beginPoll()
			if !ok {
				if err := waitWhileTrialHoldActive(ctx); err != nil {
					return
				}
				continue
			}
			err := m.resumePendingUsage(ctx)
			endPoll()
			if err != nil {
				return
			}
			break
		}
	}
	if ctx.Err() != nil {
		return
	}
	mode := collectorMode(valueOr(cfg.CollectorMode, m.base.CollectorMode))

	if mode == "subscribe" {
		m.runSubscribe(ctx, cancel, cfg, mode, runID)
		return
	}
	if mode == "auto" && m.runSubscribe(ctx, cancel, cfg, mode, runID) {
		return
	}
	if mode == "http" {
		m.runHTTP(ctx, cancel, cfg, mode, runID)
		return
	}
	if mode == "auto" && m.runHTTP(ctx, cancel, cfg, mode, runID) {
		return
	}
	m.runRESP(ctx, cancel, cfg, runID)
}

func (m *Manager) runSubscribe(ctx context.Context, cancel context.CancelFunc, cfg RuntimeConfig, mode string, runID uint64) bool {
	channel := valueOr(cfg.Queue, m.base.Queue)
	backoff := time.Second
	subscribed := false
	subObservedOnce := false
	subLost := m.recoveredSameSource(ComputeSourceID("subscribe", cfg, channel))

	fallback := func() bool {
		switchAt := m.nowMS()
		m.setRunStatus(ctx, runID, func(status *Status) {
			status.Collector = "starting"
			status.Transport = "http"
			status.StartedAt = switchAt
			status.LastSuccessfulPollAt = 0
			status.LastError = ""
		})
		return false
	}

	for {
		if ctx.Err() != nil {
			return true
		}
		if middleware.IsProcessTrialHoldActive() {
			if waitWhileTrialHoldActive(ctx) != nil {
				return true
			}
			continue
		}
		client, err := resp.DialContext(ctx, cfg.CPAUpstreamURL, cfg.TLSSkipVerify)
		if err != nil {
			if mode == "auto" && !subscribed {
				return fallback()
			}
			if !subscribed {
				m.notifyFirstPollError(ctx, runID, "subscribe", err)
			}
			m.markRunError(ctx, runID, "connect", err)
			sleep(ctx, backoff)
			backoff = nextBackoff(backoff)
			continue
		}
		stopClose := context.AfterFunc(ctx, func() { _ = client.Close() })
		if err := client.Auth(cfg.ManagementKey); err != nil {
			stopClose()
			_ = client.Close()
			// A reply can land after a restart superseded this run. It says
			// nothing about the Collector now running — and that one uses another
			// credential — so the run ends here without stopping or reporting.
			if ctx.Err() != nil {
				return true
			}
			if isAuthRefusal(err) {
				// The CPA answered and refused this management credential. That
				// is terminal: another attempt is one more failed authentication
				// against a CPA that bans the address after a handful of them.
				m.refuseAuthRun(ctx, cancel, runID, err)
				return true
			}
			if mode == "auto" && !subscribed {
				return fallback()
			}
			if !subscribed {
				m.notifyFirstPollError(ctx, runID, "subscribe", err)
			}
			m.markRunError(ctx, runID, "auth", err)
			sleep(ctx, backoff)
			backoff = nextBackoff(backoff)
			continue
		}
		preSeq, preSeqOK, preSeqConfigured := m.snapshotPreObserveSeq(ctx)
		if preSeqConfigured && !preSeqOK {
			stopClose()
			_ = client.Close()
			if !subscribed {
				m.notifyFirstPollError(ctx, runID, "subscribe", errPreObserveSeqUnavailable)
			}
			m.markRunError(ctx, runID, "pre-observe", errPreObserveSeqUnavailable)
			sleep(ctx, backoff)
			backoff = nextBackoff(backoff)
			continue
		}
		if err := client.Subscribe(channel); err != nil {
			stopClose()
			_ = client.Close()
			if mode == "auto" && !subscribed {
				return fallback()
			}
			if !subscribed {
				m.notifyFirstPollError(ctx, runID, "subscribe", err)
			}
			m.markRunError(ctx, runID, "subscribe", err)
			sleep(ctx, backoff)
			backoff = nextBackoff(backoff)
			continue
		}
		subscribed = true
		backoff = time.Second
		subReadyAtMS := m.nowMS()
		subSourceID := ComputeSourceID("subscribe", cfg, channel)
		endObsPoll, ok := m.beginPoll()
		if !ok {
			stopClose()
			_ = client.Close()
			if !subObservedOnce {
				subLost = true
			}
			continue
		}
		m.markRunning(ctx, runID, cfg, "subscribe")
		if delivered, obsErr := m.notifyObserved(ctx, ObservationEvent{
			RunID:             runID,
			Transport:         "subscribe",
			SourceID:          subSourceID,
			ObservedAtMS:      subReadyAtMS,
			RetainedQueue:     false,
			InitialRunObserve: !subObservedOnce || subLost,
			ForceGapAdvance:   subLost,
			PreObserveSeq:     preSeq,
			PreObserveSeqSet:  preSeqOK,
		}, false); delivered && obsErr == nil {
			subObservedOnce = true
			subLost = false
			m.recordSuccessfulPollAt(ctx, runID, subReadyAtMS)
			m.clearRecoveredReceipt(ctx, runID, subSourceID)
			m.setRunStatus(ctx, runID, func(status *Status) {
				status.SourceContinuityRisk = false
			})
		} else {
			subLost = true
			m.setRunStatus(ctx, runID, func(status *Status) {
				status.SourceContinuityRisk = true
			})
		}
		endObsPoll()
		allowLivenessProof := subObservedOnce && !subLost
		err = m.consumeSubscribe(ctx, cfg, client, runID, allowLivenessProof)
		stopClose()
		_ = client.Close()
		subLost = true
		m.setRunStatus(ctx, runID, func(status *Status) {
			status.SourceContinuityRisk = true
		})
		if endDiscPoll, ok := m.beginPoll(); ok {
			m.notifyUnreplayedDisconnect(context.WithoutCancel(ctx), runID, "subscribe")
			endDiscPoll()
		}
		if ctx.Err() != nil {
			return true
		}
		if err != nil {
			m.markRunError(ctx, runID, "subscribe", err)
			sleep(ctx, backoff)
			backoff = nextBackoff(backoff)
		}
	}
}

func (m *Manager) consumeSubscribe(ctx context.Context, cfg RuntimeConfig, client *resp.Client, runID uint64, allowLivenessProof bool) error {
	m.mu.Lock()
	pingInterval := m.subscribePingInterval
	pongTimeout := m.subscribePongTimeout
	m.mu.Unlock()
	if pingInterval <= 0 {
		pingInterval = defaultSubscribePingInterval
	}
	if pongTimeout <= 0 {
		pongTimeout = defaultSubscribePongTimeout
	}

	stopDeadline := context.AfterFunc(ctx, func() {
		_ = client.SetReadDeadline(time.Now())
		_ = client.Close()
	})
	defer stopDeadline()

	consumeDone := make(chan struct{})
	defer close(consumeDone)
	if holdCh := middleware.TrialHoldActivatedChan(); holdCh != nil {
		go func() {
			select {
			case <-holdCh:
				_ = client.SetReadDeadline(time.Now())
				_ = client.Close()
			case <-consumeDone:
			case <-ctx.Done():
			}
		}()
	}

	subSourceID := ComputeSourceID("subscribe", cfg, m.base.Queue)
	lastServerActivity := time.Now()
	awaitingPong := false
	var pongDeadline time.Time
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if middleware.IsProcessTrialHoldActive() {
			return nil
		}
		now := time.Now()
		var targetDeadline time.Time
		if awaitingPong {
			targetDeadline = pongDeadline
		} else {
			targetDeadline = lastServerActivity.Add(pingInterval)
		}
		window := targetDeadline.Sub(now)
		if window < time.Millisecond {
			window = time.Millisecond
		}
		if m.needsRunningProof(runID) {
			if poll := m.pollInterval(cfg); poll < window {
				window = poll
			}
		}
		if err := client.SetReadDeadline(now.Add(window)); err != nil {
			return err
		}
		endPoll, ok := m.beginPoll()
		if !ok {
			return nil
		}
		if err := m.ensureReceiptCapacity(ctx); err != nil {
			endPoll()
			return err
		}
		frame, err := client.ReadSubscribeFrame()
		if err != nil {
			endPoll()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if middleware.IsProcessTrialHoldActive() {
				return nil
			}
			var ne net.Error
			if !client.Poisoned() && !resp.IsStreamPoisoned(err) && errors.As(err, &ne) && ne.Timeout() {
				now = time.Now()
				if awaitingPong {
					if !now.Before(pongDeadline) {
						return errors.New("subscribe ping timeout waiting for PONG")
					}
					if m.needsRunningProof(runID) {
						m.markRunningPoll(ctx, runID, cfg, "subscribe", true)
					}
					continue
				}
				if !now.Before(lastServerActivity.Add(pingInterval)) {
					if perr := client.SendSubscribePing(); perr != nil {
						return perr
					}
					awaitingPong = true
					pongDeadline = time.Now().Add(pongTimeout)
				}
				if m.needsRunningProof(runID) {
					m.markRunningPoll(ctx, runID, cfg, "subscribe", true)
				}
				continue
			}
			return err
		}
		lastServerActivity = time.Now()
		awaitingPong = false
		pongDeadline = time.Time{}
		if m.needsRunningProof(runID) {
			m.markRunningPoll(ctx, runID, cfg, "subscribe", false)
		}
		if frame.IsPong || strings.TrimSpace(frame.Payload) == "" {
			endPoll()
			if allowLivenessProof {
				m.recordSuccessfulPollAt(ctx, runID, m.nowMS())
			}
			continue
		}
		onBusy := func() {
			m.setRunStatus(ctx, runID, func(status *Status) {
				status.SourceContinuityRisk = true
			})
		}
		err = m.processItemsForRun(ctx, cfg, []string{frame.Payload}, subSourceID, "subscribe", onBusy)
		endPoll()
		if err != nil {
			return err
		}
		if allowLivenessProof {
			m.recordSuccessfulPollAt(ctx, runID, m.nowMS())
		}
	}
}

func (m *Manager) runHTTP(ctx context.Context, cancel context.CancelFunc, cfg RuntimeConfig, mode string, runID uint64) bool {
	client := httpqueue.New(cfg.CPAUpstreamURL, cfg.ManagementKey)
	m.mu.Lock()
	if m.httpClient != nil {
		client.HTTPClient = m.httpClient
	}
	m.mu.Unlock()
	sourceID := ComputeSourceID("http", cfg, "")
	backoff := time.Second
	obs := m.recoveredPollObservation(ctx, runID, cfg, sourceID)

	for {
		if ctx.Err() != nil {
			m.flushRetainedStop(ctx, runID, "http", cfg, sourceID, obs)
			return true
		}
		obs.healthyInAttempt = false
		err := m.consumeHTTP(ctx, cfg, client, sourceID, runID, obs)
		if ctx.Err() != nil {
			m.flushRetainedStop(ctx, runID, "http", cfg, sourceID, obs)
			return true
		}
		if obs.healthyInAttempt {
			backoff = time.Second
		}
		if errors.Is(err, httpqueue.ErrUnsupported) && mode == "auto" {
			switchAt := m.nowMS()
			m.setRunStatus(ctx, runID, func(status *Status) {
				status.Collector = "starting"
				status.Transport = "resp"
				status.StartedAt = switchAt
				status.LastSuccessfulPollAt = 0
				status.LastError = ""
			})
			return false
		}
		if ctx.Err() == nil && isAuthRefusal(err) {
			// The CPA answered and refused the management credential. That is
			// terminal until the connection is rebound, and every retry would be
			// another failed authentication against a CPA that bans the address.
			m.refuseAuthRun(ctx, cancel, runID, err)
			return true
		}
		if err != nil {
			m.markRunError(ctx, runID, "http", err)
			sleep(ctx, backoff)
			backoff = nextBackoff(backoff)
		}
	}
}

func (m *Manager) runRESP(ctx context.Context, cancel context.CancelFunc, cfg RuntimeConfig, runID uint64) {
	queue := valueOr(cfg.Queue, m.base.Queue)
	popSide := valueOr(cfg.PopSide, m.base.PopSide)
	sourceID := ComputeSourceID("resp", cfg, queue)
	backoff := time.Second
	obs := m.recoveredPollObservation(ctx, runID, cfg, sourceID)

	for {
		if ctx.Err() != nil {
			m.flushRetainedStop(ctx, runID, "resp", cfg, sourceID, obs)
			return
		}
		if middleware.IsProcessTrialHoldActive() {
			if waitWhileTrialHoldActive(ctx) != nil {
				m.flushRetainedStop(ctx, runID, "resp", cfg, sourceID, obs)
				return
			}
			continue
		}
		client, err := resp.DialContext(ctx, cfg.CPAUpstreamURL, cfg.TLSSkipVerify)
		if err != nil {
			if ctx.Err() != nil {
				m.flushRetainedStop(ctx, runID, "resp", cfg, sourceID, obs)
				return
			}
			obs.resetDrain()
			if endErrPoll, ok := m.beginPoll(); ok {
				m.recordRetainedPollError(ctx, runID, "resp", cfg, obs, m.nowMS(), false)
				if !obs.observed && !obs.firstPollErrSent {
					obs.firstPollErrSent = true
					m.notifyFirstPollError(ctx, runID, "resp", err)
				}
				endErrPoll()
			} else {
				m.latchRetainedPollError(ctx, runID, cfg, obs, m.nowMS(), false)
				if waitWhileTrialHoldActive(ctx) != nil {
					m.flushRetainedStop(ctx, runID, "resp", cfg, sourceID, obs)
					return
				}
				continue
			}
			m.markRunError(ctx, runID, "connect", err)
			sleep(ctx, backoff)
			backoff = nextBackoff(backoff)
			continue
		}
		stopClose := context.AfterFunc(ctx, func() { _ = client.Close() })
		if err := client.Auth(cfg.ManagementKey); err != nil {
			stopClose()
			_ = client.Close()
			// A superseded run's late reply is not about the Collector running
			// now: the run ends without stopping it or recording its blocker.
			if ctx.Err() != nil {
				m.flushRetainedStop(ctx, runID, "resp", cfg, sourceID, obs)
				return
			}
			if isAuthRefusal(err) {
				m.refuseAuthRun(ctx, cancel, runID, err)
				return
			}
			obs.resetDrain()
			if endErrPoll, ok := m.beginPoll(); ok {
				m.recordRetainedPollError(ctx, runID, "resp", cfg, obs, m.nowMS(), false)
				if !obs.observed && !obs.firstPollErrSent {
					obs.firstPollErrSent = true
					m.notifyFirstPollError(ctx, runID, "resp", err)
				}
				endErrPoll()
			} else {
				m.latchRetainedPollError(ctx, runID, cfg, obs, m.nowMS(), false)
				if waitWhileTrialHoldActive(ctx) != nil {
					m.flushRetainedStop(ctx, runID, "resp", cfg, sourceID, obs)
					return
				}
				continue
			}
			m.markRunError(ctx, runID, "auth", err)
			sleep(ctx, backoff)
			backoff = nextBackoff(backoff)
			continue
		}
		backoff = time.Second
		err = m.consumeRESP(ctx, cfg, client, queue, popSide, sourceID, runID, obs)
		stopClose()
		_ = client.Close()
		if ctx.Err() != nil {
			m.flushRetainedStop(ctx, runID, "resp", cfg, sourceID, obs)
			return
		}
		if err != nil {
			obs.hadPollError = true
			m.markRunError(ctx, runID, "consume", err)
			sleep(ctx, backoff)
			backoff = nextBackoff(backoff)
		}
	}
}

func (m *Manager) consumeHTTP(ctx context.Context, cfg RuntimeConfig, client *httpqueue.Client, sourceID string, runID uint64, obs *pollRunObservationState) error {
	ticker := time.NewTicker(m.pollInterval(cfg))
	defer ticker.Stop()

	batchSize := m.batchSize(cfg)
	cadenceElapsed := true
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		endPoll, ok := m.beginPoll()
		if !ok {
			if err := waitWhileTrialHoldActive(ctx); err != nil {
				return err
			}
			cadenceElapsed = true
			continue
		}
		if err := m.ensureReceiptCapacity(ctx); err != nil {
			endPoll()
			return err
		}
		popStartedAtMS := m.nowMS()
		preSeq, preSeqOK, preSeqConfigured := m.snapshotPreObserveSeq(ctx)
		if preSeqConfigured && !preSeqOK {
			obs.resetDrain()
			m.recordRetainedPollError(ctx, runID, "http", cfg, obs, popStartedAtMS, false)
			if !obs.observed && !obs.firstPollErrSent {
				obs.firstPollErrSent = true
				m.notifyFirstPollError(ctx, runID, "http", errPreObserveSeqUnavailable)
			}
			endPoll()
			return errPreObserveSeqUnavailable
		}
		items, err := client.Pop(ctx, batchSize)
		if err != nil {
			uncertainPop := httpqueue.IsUncertainPop(err)
			// Preserve complete entries from a partial consuming response
			// without treating that response as a successful drain.
			if uncertainPop {
				m.recordUncertainPop(sourceID, "http", popStartedAtMS)
			}
			if len(items) > 0 {
				err = errors.Join(err, m.processItemsForRunWithOutcome(ctx, cfg, items, sourceID, "http", uncertainPop, nil))
			}
			obs.resetDrain()
			if !errors.Is(err, httpqueue.ErrUnsupported) {
				m.recordRetainedPollError(ctx, runID, "http", cfg, obs, popStartedAtMS, uncertainPop)
				if !obs.observed && !obs.firstPollErrSent {
					obs.firstPollErrSent = true
					m.notifyFirstPollError(ctx, runID, "http", err)
				}
			}
			endPoll()
			return err
		}
		m.markRunningPoll(ctx, runID, cfg, "http", cadenceElapsed)
		persistenceRetried := false
		if err := m.processItemsForRun(ctx, cfg, items, sourceID, "http", func() {
			persistenceRetried = true
			m.markPersistenceStall(ctx, runID, cfg, obs, popStartedAtMS)
		}); err != nil {
			obs.resetDrain()
			m.markPersistenceStall(ctx, runID, cfg, obs, popStartedAtMS)
			m.recordRetainedPollError(ctx, runID, "http", cfg, obs, m.nowMS(), len(items) > 0 && !m.hasPendingUsage())
			endPoll()
			return err
		}
		if persistenceRetried {
			// The receipt is now committed, but the queue could have aged or
			// accumulated new messages during the local write outage. Require
			// a fresh drain observation rather than treating the old partial
			// response as proof of current coverage.
			m.noteRetainedPersistenceRecovery(ctx, runID, "http", cfg, obs, popStartedAtMS)
			endPoll()
			cadenceElapsed = false
			continue
		}
		needsDrainObserve := !obs.observed || obs.unreplayedLoss || obs.hadPollError
		if needsDrainObserve {
			if !obs.drainingInitial || (preSeqConfigured && obs.drainPreSeqSet && preSeq != obs.drainPreSeq) {
				obs.drainingInitial = true
				obs.drainPreSeq = preSeq
				obs.drainPreSeqSet = preSeqOK
			}
			if len(items) >= batchSize {
				endPoll()
				cadenceElapsed = false
				continue
			}
		} else {
			obs.resetDrain()
		}
		m.recordRetainedPollSuccess(ctx, runID, "http", cfg, sourceID, obs, popStartedAtMS, preSeq, preSeqOK)
		if obs.observed && !obs.unreplayedLoss && !obs.hadPollError {
			m.recordSuccessfulPollAt(ctx, runID, popStartedAtMS)
		}
		endPoll()
		if len(items) == 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-ticker.C:
				cadenceElapsed = true
				continue
			}
		}
		cadenceElapsed = false
	}
}

func (m *Manager) consumeRESP(ctx context.Context, cfg RuntimeConfig, client *resp.Client, queue string, popSide string, sourceID string, runID uint64, obs *pollRunObservationState) error {
	ticker := time.NewTicker(m.pollInterval(cfg))
	defer ticker.Stop()

	batchSize := m.batchSize(cfg)
	cadenceElapsed := true
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		endPoll, ok := m.beginPoll()
		if !ok {
			if err := waitWhileTrialHoldActive(ctx); err != nil {
				return err
			}
			cadenceElapsed = true
			continue
		}
		if err := m.ensureReceiptCapacity(ctx); err != nil {
			endPoll()
			return err
		}
		popStartedAtMS := m.nowMS()
		preSeq, preSeqOK, preSeqConfigured := m.snapshotPreObserveSeq(ctx)
		if preSeqConfigured && !preSeqOK {
			obs.resetDrain()
			m.recordRetainedPollError(ctx, runID, "resp", cfg, obs, popStartedAtMS, false)
			if !obs.observed && !obs.firstPollErrSent {
				obs.firstPollErrSent = true
				m.notifyFirstPollError(ctx, runID, "resp", errPreObserveSeqUnavailable)
			}
			endPoll()
			return errPreObserveSeqUnavailable
		}
		items, err := client.Pop(queue, popSide, batchSize)
		if err != nil {
			uncertainPop := resp.IsUncertainPop(err)
			// Preserve complete RESP entries without treating a partial
			// consuming response as a successful drain.
			if uncertainPop {
				m.recordUncertainPop(sourceID, "resp", popStartedAtMS)
			}
			if len(items) > 0 {
				err = errors.Join(err, m.processItemsForRunWithOutcome(ctx, cfg, items, sourceID, "resp", uncertainPop, nil))
			}
			obs.resetDrain()
			m.recordRetainedPollError(ctx, runID, "resp", cfg, obs, popStartedAtMS, uncertainPop)
			if !obs.observed && !obs.firstPollErrSent {
				obs.firstPollErrSent = true
				m.notifyFirstPollError(ctx, runID, "resp", err)
			}
			endPoll()
			return err
		}
		m.markRunningPoll(ctx, runID, cfg, "resp", cadenceElapsed)
		persistenceRetried := false
		if err := m.processItemsForRun(ctx, cfg, items, sourceID, "resp", func() {
			persistenceRetried = true
			m.markPersistenceStall(ctx, runID, cfg, obs, popStartedAtMS)
		}); err != nil {
			obs.resetDrain()
			m.markPersistenceStall(ctx, runID, cfg, obs, popStartedAtMS)
			m.recordRetainedPollError(ctx, runID, "resp", cfg, obs, m.nowMS(), len(items) > 0 && !m.hasPendingUsage())
			endPoll()
			return err
		}
		if persistenceRetried {
			// The receipt is now committed, but the queue could have aged or
			// accumulated new messages during the local write outage. Require
			// a fresh drain observation rather than treating the old partial
			// response as proof of current coverage.
			m.noteRetainedPersistenceRecovery(ctx, runID, "resp", cfg, obs, popStartedAtMS)
			endPoll()
			cadenceElapsed = false
			continue
		}
		needsDrainObserve := !obs.observed || obs.unreplayedLoss || obs.hadPollError
		if needsDrainObserve {
			if !obs.drainingInitial || (preSeqConfigured && obs.drainPreSeqSet && preSeq != obs.drainPreSeq) {
				obs.drainingInitial = true
				obs.drainPreSeq = preSeq
				obs.drainPreSeqSet = preSeqOK
			}
			if len(items) >= batchSize {
				endPoll()
				cadenceElapsed = false
				continue
			}
		} else {
			obs.resetDrain()
		}
		m.recordRetainedPollSuccess(ctx, runID, "resp", cfg, sourceID, obs, popStartedAtMS, preSeq, preSeqOK)
		if obs.observed && !obs.unreplayedLoss && !obs.hadPollError {
			m.recordSuccessfulPollAt(ctx, runID, popStartedAtMS)
		}
		endPoll()
		if len(items) == 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-ticker.C:
				cadenceElapsed = true
				continue
			}
		}
		cadenceElapsed = false
	}
}

type deadLetterReconcileRequest struct {
	ctx         context.Context
	allowReplay bool
	resp        chan deadLetterReconcileResult
}

type deadLetterReconcileResult struct {
	outcome DeadLetterReconciliation
	err     error
}

type pendingDeadLetter struct {
	payload string
	err     error
}

// The Manager retains a single received batch until its local persistence stages
// complete. Transport cancellation ends the processor, not ownership. A later
// run resumes it before issuing any new consuming command. This is in-memory,
// not a crash-durable inbox.
type receiptRecovery struct {
	sourceID     string
	transport    string
	receivedAtMS int64
	uncertainPop bool
}

type pendingUsageBatch struct {
	recovery                receiptRecovery
	cfg                     RuntimeConfig
	events                  []usage.Event
	deadLetters             []pendingDeadLetter
	deadLetterNext          int
	deadLetterUncertain     bool
	deadLetterAttemptedAtMS int64
	deadLetterBeforeID      int64
	deadLetterBeforeIDSet   bool
	usageCommitted          bool
	usageUncertain          bool
	inserted                []usage.Event
	handoff                 bool
	quotaComplete           bool
	effectsUncertain        bool
}

func (m *Manager) acquireReceiptRun(ctx context.Context) bool {
	m.runGateOnce.Do(func() { m.runGate = make(chan struct{}, 1) })
	select {
	case m.runGate <- struct{}{}:
		if ctx.Err() != nil {
			m.releaseReceiptRun()
			return false
		}
		return true
	case <-ctx.Done():
		return false
	}
}

func (m *Manager) releaseReceiptRun() {
	<-m.runGate
}

func (m *Manager) processItems(ctx context.Context, cfg RuntimeConfig, items []string) error {
	return m.processItemsForRun(ctx, cfg, items, "", "", nil)
}

func (m *Manager) processItemsForRun(ctx context.Context, cfg RuntimeConfig, items []string, sourceID string, transport string, onBusy func()) error {
	return m.processItemsForRunWithOutcome(ctx, cfg, items, sourceID, transport, false, onBusy)
}

func (m *Manager) processItemsForRunWithOutcome(ctx context.Context, cfg RuntimeConfig, items []string, sourceID string, transport string, uncertainPop bool, onBusy func()) error {
	if len(items) == 0 {
		return nil
	}
	m.pendingMu.Lock()
	defer m.pendingMu.Unlock()
	// Production runs hold runGate across POP and processing; reaching this
	// branch would violate admission ownership. Never overwrite an old receipt.
	if m.pending != nil {
		return errors.New("collector receipt already pending")
	}
	batch := &pendingUsageBatch{
		cfg:      cfg,
		events:   make([]usage.Event, 0, len(items)),
		recovery: receiptRecovery{sourceID: sourceID, transport: transport, receivedAtMS: m.nowMS(), uncertainPop: uncertainPop},
	}
	m.pending = batch
	m.hasPending.Store(true)
	var bytes int64
	for _, item := range items {
		bytes += int64(len(item))
	}
	m.setStatus(func(status *Status) {
		now := time.Now().UnixMilli()
		status.LastConsumedAt = now
		status.PendingItems = len(items)
		status.PendingBytes = bytes
		status.PendingSince = now
	})
	for _, item := range items {
		payload := strings.TrimSpace(item)
		if payload == "" {
			continue
		}
		if control := classifyUsageControlPayload(payload); control != usageControlNone {
			if control == usageControlRefresh && m.snapshotResolver != nil {
				m.snapshotResolver.clear()
			}
			continue
		}
		event, err := usage.NormalizeRaw([]byte(payload))
		if err != nil {
			batch.deadLetters = append(batch.deadLetters, pendingDeadLetter{payload: item, err: err})
			continue
		}
		batch.events = append(batch.events, event)
	}
	// Enrich once, with the receipt's own configuration, never with a
	// replacement source during replay. If cancelled, preserve raw identity.
	if ctx.Err() == nil {
		m.enrichAccountSnapshots(ctx, cfg, batch.events)
	}
	return m.persistPendingUsage(ctx, onBusy)
}

func (m *Manager) recordRecoveredReceipt(recovery receiptRecovery) {
	if m == nil || recovery.sourceID == "" {
		return
	}
	m.mu.Lock()
	prev := m.recoveredReceipt
	if prev.sourceID != "" && prev.sourceID == recovery.sourceID {
		if prev.uncertainPop {
			recovery.uncertainPop = true
		}
		if prev.receivedAtMS > 0 && (recovery.receivedAtMS <= 0 || prev.receivedAtMS < recovery.receivedAtMS) {
			recovery.receivedAtMS = prev.receivedAtMS
		}
	}
	m.recoveredReceipt = recovery
	m.mu.Unlock()
}

func (m *Manager) resumePendingUsage(ctx context.Context) error {
	m.pendingMu.Lock()
	defer m.pendingMu.Unlock()
	if m.pending == nil {
		return nil
	}
	m.pending.handoff = true
	recovery := m.pending.recovery
	if err := m.persistPendingUsage(ctx, nil); err != nil {
		return err
	}
	m.recordRecoveredReceipt(recovery)
	return nil
}

// persistPendingUsage runs with pendingMu held, never with the status mutex held.
// Definite BUSY/LOCKED failures may be retried without changing event identity.
// Other usage errors keep ownership and retry slowly through the existing
// identity ledger. Dead letter pre-commit failures can also retry; an
// ambiguous commit must stop automatic replay instead of duplicating an item.
func (m *Manager) persistPendingUsage(ctx context.Context, onBusy func()) error {
	return m.persistPendingUsageLocked(ctx, onBusy, true)
}

func (m *Manager) persistPendingUsageLocked(ctx context.Context, onBusy func(), allowWaitBlocked bool) error {
	batch := m.pending
	if batch == nil {
		return nil
	}
	defer func() {
		if m.pending != nil && ctx.Err() != nil {
			blocked := m.pending.deadLetterUncertain
			m.setStatus(func(status *Status) {
				if blocked {
					status.PersistenceBlocked = true
				}
				status.LastPersistError = "usage receipt retained after collector cancellation"
				if status.PersistenceBlocked {
					status.LastPersistError = "usage receipt blocked; persistence outcome requires reconciliation"
				}
			})
			log.Printf("collector: stopped with an unresolved in-memory usage receipt")
		}
	}()
	if !batch.usageCommitted {
		writeUsage := func() error {
			result, err := m.store.InsertEvents(ctx, batch.events)
			if err != nil {
				if !sqliteutil.IsBusyError(err) {
					batch.usageUncertain = true
				}
				return err
			}
			batch.usageCommitted = true
			batch.inserted = insertedEvents(batch.events, result.InsertedEventHashes)
			m.setStatus(func(status *Status) {
				if result.Inserted > 0 || result.Skipped > 0 {
					status.LastInsertedAt = time.Now().UnixMilli()
					status.TotalInserted += int64(result.Inserted)
					status.TotalSkipped += int64(result.Skipped)
				}
				// A skipped hash after an ambiguous write proves the raw fact,
				// not whether post-commit actions ran. Never replay those
				// actions blindly or present them as reconciled.
				if batch.usageUncertain && result.Skipped > 0 {
					status.PostCommitUncertain += int64(result.Skipped)
				}
			})
			return nil
		}
		var err error
		if allowWaitBlocked {
			err = m.retryPendingWrite(ctx, onBusy, writeUsage, true)
		} else {
			err = writeUsage()
		}
		if err != nil {
			return err
		}
	}
	for batch.deadLetterNext < len(batch.deadLetters) {
		item := batch.deadLetters[batch.deadLetterNext]
		if batch.deadLetterUncertain {
			exists, err := m.probeDeadLetterCommitted(ctx, batch, item)
			if err == nil && exists {
				m.advanceReconciledDeadLetter(batch)
				continue
			}
			if !allowWaitBlocked {
				m.setStatus(func(status *Status) {
					status.PersistenceBlocked = true
					status.LastPersistError = "dead letter write outcome uncertain; automatic replay blocked"
				})
				if err != nil {
					return err
				}
				return deadletterrepo.ErrCommitUncertain
			}
			if onBusy != nil {
				onBusy()
			}
			m.waitingDeadLetterReconcile.Store(true)
			m.setStatus(func(status *Status) {
				status.PersistenceBlocked = true
				status.LastPersistError = "dead letter write outcome uncertain; automatic replay blocked"
			})
			reconciled, waitErr := m.waitForDeadLetterReconciliation(ctx, batch, item)
			if waitErr != nil {
				return waitErr
			}
			if reconciled {
				continue
			}
		}
		writeDeadLetter := func() error {
			if idRec, ok := any(m.store).(deadLetterIDReconciler); ok {
				maxID, maxErr := idRec.DeadLetterMaxID(ctx)
				if maxErr != nil {
					return maxErr
				}
				batch.deadLetterBeforeID = maxID
				batch.deadLetterBeforeIDSet = true
			}
			batch.deadLetterAttemptedAtMS = time.Now().UnixMilli()
			err := m.store.AddDeadLetter(ctx, item.payload, item.err)
			if err == nil {
				batch.deadLetterNext++
				batch.deadLetterBeforeIDSet = false
				batch.deadLetterBeforeID = 0
				m.setStatus(func(status *Status) { status.DeadLetters++ })
			} else if errors.Is(err, deadletterrepo.ErrCommitUncertain) {
				batch.deadLetterUncertain = true
				m.deadLetterBlocked.Store(true)
			}
			return err
		}
		var err error
		if allowWaitBlocked {
			err = m.retryPendingWrite(ctx, onBusy, writeDeadLetter, true)
		} else {
			err = writeDeadLetter()
		}
		if errors.Is(err, deadletterrepo.ErrCommitUncertain) {
			continue
		}
		if err != nil {
			return err
		}
	}
	if len(batch.inserted) > 0 {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// Usage quota evidence is keyed by the event-derived observation hash
		// and the repository skips an already committed observation. Preserve
		// the stage on cancellation and retry only definite SQLite contention;
		// never reinsert usage_events merely to recover quota evidence.
		if !batch.quotaComplete {
			writeQuota := func() error {
				err := m.quotaSnapshots.WriteUsageEvents(ctx, batch.inserted)
				if err == nil {
					batch.quotaComplete = true
					return nil
				}
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if sqliteutil.IsBusyError(err) {
					return err
				}
				// Non-contention evidence errors require reconciliation. Do
				// not block all new raw facts on an invalid derived record.
				batch.effectsUncertain = true
				batch.quotaComplete = true
				log.Printf("collector: usage committed but quota evidence requires reconciliation")
				return nil
			}
			var err error
			if allowWaitBlocked {
				err = m.retryPendingWrite(ctx, onBusy, writeQuota, false)
			} else {
				err = writeQuota()
			}
			if err != nil {
				return err
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !batch.handoff {
			m.handleUsageEvents(ctx, batch.cfg, batch.inserted)
			if ctx.Err() != nil {
				batch.effectsUncertain = true
			}
		} else {
			// Old-source external automation cannot be replayed safely using
			// a replacement run. Retain an explicit reconciliation debt.
			batch.effectsUncertain = true
			log.Printf("collector: usage committed; automation not replayed across cancelled run")
		}
		if batch.effectsUncertain {
			m.setStatus(func(status *Status) {
				status.PostCommitUncertain += int64(len(batch.inserted))
			})
		}
	}
	m.pending = nil
	m.hasPending.Store(false)
	m.deadLetterBlocked.Store(false)
	m.setStatus(func(status *Status) {
		status.PendingItems = 0
		status.PendingBytes = 0
		status.PendingSince = 0
		status.PersistenceBlocked = false
		status.LastPersistError = ""
	})
	return nil
}

type deadLetterIDReconciler interface {
	DeadLetterMaxID(ctx context.Context) (int64, error)
	DeadLetterExistsAfterID(ctx context.Context, afterID int64, payload string, parseErr error) (bool, error)
}

type deadLetterSinceReconciler interface {
	DeadLetterExistsSince(ctx context.Context, payload string, parseErr error, sinceMS int64) (bool, error)
}

func (m *Manager) probeDeadLetterCommitted(ctx context.Context, batch *pendingUsageBatch, item pendingDeadLetter) (bool, error) {
	if m == nil || m.store == nil || batch == nil {
		return false, nil
	}
	if batch.deadLetterBeforeIDSet {
		if reconciler, ok := any(m.store).(deadLetterIDReconciler); ok {
			return reconciler.DeadLetterExistsAfterID(ctx, batch.deadLetterBeforeID, item.payload, item.err)
		}
	}
	if batch.deadLetterAttemptedAtMS > 0 {
		if reconciler, ok := any(m.store).(deadLetterSinceReconciler); ok {
			return reconciler.DeadLetterExistsSince(ctx, item.payload, item.err, batch.deadLetterAttemptedAtMS)
		}
	}
	return false, nil
}

func (m *Manager) advanceReconciledDeadLetter(batch *pendingUsageBatch) {
	batch.deadLetterUncertain = false
	m.deadLetterBlocked.Store(false)
	batch.deadLetterBeforeIDSet = false
	batch.deadLetterBeforeID = 0
	batch.deadLetterNext++
	m.setStatus(func(status *Status) {
		status.DeadLetters++
		status.PersistenceBlocked = false
		status.LastPersistError = ""
	})
}

func (m *Manager) waitForDeadLetterReconciliation(ctx context.Context, batch *pendingUsageBatch, item pendingDeadLetter) (bool, error) {
	m.waitingDeadLetterReconcile.Store(true)
	defer m.waitingDeadLetterReconcile.Store(false)
	probeTicker := time.NewTicker(m.deadLetterProbeInterval())
	defer probeTicker.Stop()
	reconcileCh := m.reconcileDeadLetterChan()
	for {
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-probeTicker.C:
			exists, err := m.probeDeadLetterCommitted(ctx, batch, item)
			if err == nil && exists {
				m.advanceReconciledDeadLetter(batch)
				return true, nil
			}
		case req := <-reconcileCh:
			probeCtx := req.ctx
			if probeCtx == nil {
				probeCtx = ctx
			}
			exists, err := m.probeDeadLetterCommitted(probeCtx, batch, item)
			if err != nil {
				req.resp <- deadLetterReconcileResult{
					outcome: DeadLetterReconciliation{StillBlocked: true},
					err:     err,
				}
				continue
			}
			if exists {
				m.advanceReconciledDeadLetter(batch)
				req.resp <- deadLetterReconcileResult{
					outcome: DeadLetterReconciliation{Reconciled: true},
				}
				return true, nil
			}
			if req.allowReplay {
				batch.deadLetterUncertain = false
				m.deadLetterBlocked.Store(false)
				m.setStatus(func(status *Status) {
					status.PersistenceBlocked = false
					status.LastPersistError = ""
				})
				req.resp <- deadLetterReconcileResult{
					outcome: DeadLetterReconciliation{Retried: true},
				}
				return false, nil
			}
			req.resp <- deadLetterReconcileResult{
				outcome: DeadLetterReconciliation{StillBlocked: true},
			}
		}
	}
}

// ReconcileBlockedDeadLetter probes a blocked uncertain dead-letter commit and,
// when verified absent and allowReplay is true, explicitly unblocks a single
// non-destructive retry without dropping items or fabricating success counts.
func (m *Manager) ReconcileBlockedDeadLetter(ctx context.Context, allowReplay bool) (DeadLetterReconciliation, error) {
	if m == nil {
		return DeadLetterReconciliation{}, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	req := deadLetterReconcileRequest{
		ctx:         ctx,
		allowReplay: allowReplay,
		resp:        make(chan deadLetterReconcileResult, 1),
	}
	reconcileCh := m.reconcileDeadLetterChan()
	for {
		if m.waitingDeadLetterReconcile.Load() {
			select {
			case reconcileCh <- req:
				select {
				case res := <-req.resp:
					return res.outcome, res.err
				case <-ctx.Done():
					return DeadLetterReconciliation{StillBlocked: true}, ctx.Err()
				}
			default:
			}
		}
		if m.pendingMu.TryLock() {
			outcome, err := m.reconcileBlockedDeadLetterLocked(ctx, allowReplay)
			m.pendingMu.Unlock()
			return outcome, err
		}
		if !m.waitingDeadLetterReconcile.Load() && !m.deadLetterBlocked.Load() {
			return DeadLetterReconciliation{}, nil
		}
		timer := time.NewTimer(10 * time.Millisecond)
		select {
		case reconcileCh <- req:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			select {
			case res := <-req.resp:
				return res.outcome, res.err
			case <-ctx.Done():
				return DeadLetterReconciliation{StillBlocked: true}, ctx.Err()
			}
		case <-timer.C:
		case <-ctx.Done():
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			return DeadLetterReconciliation{StillBlocked: true}, ctx.Err()
		}
	}
}

func (m *Manager) reconcileBlockedDeadLetterLocked(ctx context.Context, allowReplay bool) (DeadLetterReconciliation, error) {
	defer func() {
		m.deadLetterBlocked.Store(m.pending != nil && m.pending.deadLetterUncertain)
	}()
	batch := m.pending
	if batch == nil || !batch.deadLetterUncertain || batch.deadLetterNext >= len(batch.deadLetters) {
		return DeadLetterReconciliation{}, nil
	}
	item := batch.deadLetters[batch.deadLetterNext]
	exists, err := m.probeDeadLetterCommitted(ctx, batch, item)
	if err != nil {
		return DeadLetterReconciliation{StillBlocked: true}, err
	}
	if exists {
		m.advanceReconciledDeadLetter(batch)
		batch.handoff = true
		recovery := batch.recovery
		needsWrite := !batch.usageCommitted ||
			batch.deadLetterNext < len(batch.deadLetters) ||
			(len(batch.inserted) > 0 && !batch.quotaComplete)
		if needsWrite {
			endPoll, ok := m.beginPoll()
			if !ok {
				return DeadLetterReconciliation{Reconciled: true}, errors.New("collector trial hold is active")
			}
			defer endPoll()
		}
		if err := m.persistPendingUsageLocked(ctx, nil, false); err != nil {
			return DeadLetterReconciliation{
				Reconciled:   true,
				StillBlocked: batch.deadLetterUncertain,
			}, err
		}
		m.recordRecoveredReceipt(recovery)
		return DeadLetterReconciliation{Reconciled: true}, nil
	}
	if allowReplay {
		if err := ctx.Err(); err != nil {
			return DeadLetterReconciliation{StillBlocked: true}, err
		}
		endPoll, ok := m.beginPoll()
		if !ok {
			return DeadLetterReconciliation{StillBlocked: true}, errors.New("collector trial hold is active")
		}
		defer endPoll()
		batch.deadLetterUncertain = false
		batch.handoff = true
		recovery := batch.recovery
		m.setStatus(func(status *Status) {
			status.PersistenceBlocked = false
			status.LastPersistError = ""
		})
		if err := m.persistPendingUsageLocked(ctx, nil, false); err != nil {
			return DeadLetterReconciliation{
				Retried:      true,
				StillBlocked: batch.deadLetterUncertain,
			}, err
		}
		m.recordRecoveredReceipt(recovery)
		return DeadLetterReconciliation{Retried: true}, nil
	}
	return DeadLetterReconciliation{StillBlocked: true}, nil
}

func (m *Manager) retryPendingWrite(ctx context.Context, onBusy func(), write func() error, retryUnknown bool) error {
	const maxDelay = 5 * time.Second
	delay := 250 * time.Millisecond
	var lastLog time.Time
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := write()
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, deadletterrepo.ErrCommitUncertain) {
			log.Printf("collector: dead letter commit outcome uncertain; receipt retained")
			return err
		}
		busy := sqliteutil.IsBusyError(err)
		if onBusy != nil {
			onBusy()
		}
		if !busy {
			m.setStatus(func(status *Status) {
				status.PersistenceBlocked = true
				status.LastPersistError = "usage persistence outcome uncertain; receipt retained"
			})
			if !retryUnknown {
				log.Printf("collector: persistence stage outcome uncertain; automatic replay blocked")
				<-ctx.Done()
				return ctx.Err()
			}
			// Valid usage has an identity ledger; dead letter failures here
			// occurred before commit. Keep ownership and probe slowly.
			if time.Since(lastLog) >= 30*time.Second {
				log.Printf("collector: usage persistence blocked; retaining receipt")
				lastLog = time.Now()
			}
			sleep(ctx, 30*time.Second)
			continue
		}
		m.setStatus(func(status *Status) {
			status.PersistBusyRetries++
			status.LastPersistError = "SQLite usage write contention; retrying retained batch"
		})
		if time.Since(lastLog) >= 30*time.Second {
			log.Printf("collector: SQLite usage write contention; retaining received batch")
			lastLog = time.Now()
		}
		sleep(ctx, delay/2+time.Duration(rand.Int64N(int64(delay/2)+1)))
		delay = min(delay*2, maxDelay)
	}
}

// noteRetainedPersistenceRecovery keeps the committed receipt separate from
// source continuity. The next successful drain must establish fresh coverage.
// This retains the existing conservative outage-budget and disconnect logic.
func (m *Manager) noteRetainedPersistenceRecovery(ctx context.Context, runID uint64, transport string, cfg RuntimeConfig, obs *pollRunObservationState, popStartedAtMS int64) {
	obs.resetDrain()
	m.markPersistenceStall(ctx, runID, cfg, obs, popStartedAtMS)
	m.recordRetainedPollError(ctx, runID, transport, cfg, obs, m.nowMS(), false)
	// An unverified retention budget cannot justify replay continuity even
	// if the old optimistic fallback window has not elapsed.
	if obs.unreplayedLoss && !obs.disconnectNotified {
		obs.disconnectNotified = true
		notifyCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		m.notifyUnreplayedDisconnect(notifyCtx, runID, transport)
	}
}

// Do not persist a gap callback while a local SQLite writer is blocked. Latch
// risk in the run's observation state and diagnostics immediately, and persist
// it on the recovery observation rather than declaring the receipt lost.
func (m *Manager) markPersistenceStall(ctx context.Context, runID uint64, cfg RuntimeConfig, obs *pollRunObservationState, startedAtMS int64) {
	obs.hadPollError = true
	if !obs.observed && obs.firstPollFailedAtMS == 0 {
		obs.firstPollFailedAtMS = startedAtMS
	}
	anchor := obs.firstPollFailedAtMS
	if obs.observed {
		anchor = obs.lastHealthyPollMS
	}
	if anchor <= 0 {
		anchor = startedAtMS
	}
	budget, verified := m.retentionBudget(runID, cfg)
	if !verified || budget <= 0 || m.nowMS()-anchor > budget {
		obs.unreplayedLoss = true
		m.setRunStatus(ctx, runID, func(status *Status) { status.SourceContinuityRisk = true })
	}
}

func (m *Manager) recoveredSameSource(sourceID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return sourceID != "" && m.recoveredReceipt.sourceID == sourceID
}

func (m *Manager) recoveredPollObservation(ctx context.Context, runID uint64, cfg RuntimeConfig, sourceID string) *pollRunObservationState {
	obs := &pollRunObservationState{}
	m.mu.Lock()
	recovery := m.recoveredReceipt
	m.mu.Unlock()
	if sourceID != "" && recovery.sourceID == sourceID {
		m.markPersistenceStall(ctx, runID, cfg, obs, recovery.receivedAtMS)
		// A recovered local prefix never proves the unknown remainder was
		// retained upstream, even inside a verified retention window.
		if recovery.uncertainPop {
			obs.unreplayedLoss = true
			m.setRunStatus(ctx, runID, func(status *Status) { status.SourceContinuityRisk = true })
		}
	}
	return obs
}

type usageControlPayload int

const (
	usageControlNone usageControlPayload = iota
	usageControlSupportRefresh
	usageControlRefresh
)

func classifyUsageControlPayload(payload string) usageControlPayload {
	var record map[string]bool
	if err := json.Unmarshal([]byte(payload), &record); err != nil {
		return usageControlNone
	}
	if len(record) != 1 {
		return usageControlNone
	}
	if record["refresh"] {
		return usageControlRefresh
	}
	if record["support_refresh"] {
		return usageControlSupportRefresh
	}
	return usageControlNone
}

func insertedEvents(events []usage.Event, insertedHashes []string) []usage.Event {
	if len(events) == 0 || len(insertedHashes) == 0 {
		return nil
	}
	remaining := make(map[string]int, len(insertedHashes))
	for _, hash := range insertedHashes {
		remaining[hash]++
	}
	inserted := make([]usage.Event, 0, len(insertedHashes))
	for _, event := range events {
		if remaining[event.EventHash] <= 0 {
			continue
		}
		inserted = append(inserted, event)
		remaining[event.EventHash]--
	}
	return inserted
}

func (m *Manager) handleUsageEvents(ctx context.Context, cfg RuntimeConfig, events []usage.Event) {
	m.mu.Lock()
	handler := m.usageEventHandler
	m.mu.Unlock()
	if handler == nil {
		return
	}
	handler.HandleUsageEvents(ctx, cfg, events)
}

func (m *Manager) enrichAccountSnapshots(ctx context.Context, cfg RuntimeConfig, events []usage.Event) {
	if len(events) == 0 || m.snapshotResolver == nil {
		return
	}
	authIndices := make(map[string]struct{})
	for i := range events {
		if events[i].AuthIndex == "" || !needsAccountSnapshotEnrichment(events[i]) {
			continue
		}
		authIndices[events[i].AuthIndex] = struct{}{}
	}
	if len(authIndices) == 0 {
		return
	}
	snapshots := m.snapshotResolver.lookup(ctx, cfg, authIndices)
	if len(snapshots) == 0 {
		return
	}
	for i := range events {
		if events[i].AuthIndex == "" || !needsAccountSnapshotEnrichment(events[i]) {
			continue
		}
		snapshot, ok := snapshots[events[i].AuthIndex]
		if !ok {
			continue
		}
		if (isCodexEvent(events[i]) || isCodexSnapshot(snapshot)) && !codexSnapshotCanEnrichEvent(events[i], snapshot) {
			// An auth-index lookup is only a credential locator. If the raw event
			// and the current auth-file response provide conflicting strong Codex
			// identity evidence, do not manufacture a workspace/member pair by
			// combining fields from the two observations.
			continue
		}
		updated := false
		accountSnapshotMissing := events[i].AccountSnapshot == ""
		if isCodexEvent(events[i]) {
			_, strongMember := usageidentity.NormalizeCodexMemberSnapshot(events[i].AccountSnapshot)
			accountSnapshotMissing = !strongMember
		}
		if accountSnapshotMissing && snapshot.Account != "" {
			events[i].AccountSnapshot = snapshot.Account
			updated = true
		}
		if events[i].AuthLabelSnapshot == "" && snapshot.Label != "" {
			events[i].AuthLabelSnapshot = snapshot.Label
			updated = true
		}
		if events[i].AuthFileSnapshot == "" && snapshot.FileName != "" {
			events[i].AuthFileSnapshot = snapshot.FileName
			updated = true
		}
		if events[i].AuthProviderSnapshot == "" && snapshot.Provider != "" {
			events[i].AuthProviderSnapshot = snapshot.Provider
			updated = true
		}
		if events[i].AuthAccountIDSnapshot == "" && snapshot.AccountID != "" {
			events[i].AuthAccountIDSnapshot = snapshot.AccountID
			updated = true
		}
		if events[i].AuthProjectIDSnapshot == "" && snapshot.ProjectID != "" {
			events[i].AuthProjectIDSnapshot = snapshot.ProjectID
			updated = true
		}
		if updated && events[i].AuthSnapshotAtMS == 0 {
			events[i].AuthSnapshotAtMS = snapshot.CapturedAtMS
		}
	}
}

func needsAccountSnapshotEnrichment(event usage.Event) bool {
	return accountSnapshotNeedsEnrichment(event) ||
		(isCodexEvent(event) && event.AuthAccountIDSnapshot == "") ||
		event.AuthProjectIDSnapshot == ""
}

func isCodexEvent(event usage.Event) bool {
	provider := strings.TrimSpace(event.AuthProviderSnapshot)
	if provider == "" {
		provider = strings.TrimSpace(event.Provider)
	}
	return strings.EqualFold(provider, "codex")
}

func isCodexSnapshot(snapshot authSnapshot) bool {
	return strings.EqualFold(strings.TrimSpace(snapshot.Provider), "codex")
}

func accountSnapshotNeedsEnrichment(event usage.Event) bool {
	if isCodexEvent(event) {
		_, ok := usageidentity.NormalizeCodexMemberSnapshot(event.AccountSnapshot)
		return !ok
	}
	return event.AccountSnapshot == ""
}

func codexSnapshotCanEnrichEvent(event usage.Event, snapshot authSnapshot) bool {
	if snapshot.AccountSnapshotInvalid || snapshot.AccountIDInvalid {
		return false
	}
	eventProvider := strings.TrimSpace(event.AuthProviderSnapshot)
	if eventProvider == "" {
		eventProvider = strings.TrimSpace(event.Provider)
	}
	snapshotProvider := strings.TrimSpace(snapshot.Provider)
	if eventProvider != "" && snapshotProvider != "" && !strings.EqualFold(eventProvider, snapshotProvider) {
		return false
	}
	eventMember, eventMemberOK := usageidentity.NormalizeCodexMemberSnapshot(event.AccountSnapshot)
	snapshotMember, snapshotMemberOK := usageidentity.NormalizeCodexMemberSnapshot(snapshot.Account)
	if eventMemberOK && snapshotMemberOK && eventMember != snapshotMember {
		return false
	}

	eventWorkspace, eventWorkspaceOK := usageidentity.NormalizeCodexWorkspaceSnapshot(event.AuthAccountIDSnapshot)
	snapshotWorkspace, snapshotWorkspaceOK := usageidentity.NormalizeCodexWorkspaceSnapshot(snapshot.AccountID)
	if eventWorkspaceOK && snapshotWorkspaceOK && eventWorkspace != snapshotWorkspace {
		return false
	}
	// An auth-index lookup may fill missing fields only when the two observations
	// retain enough evidence to prove that they describe the same member. Do not
	// combine a strong member from one side with a workspace-only observation from
	// the other side: that would manufacture e.g. workspace-B + member-A.
	if eventMemberOK && snapshotWorkspaceOK && !snapshotMemberOK && !eventWorkspaceOK {
		return false
	}
	if snapshotMemberOK && eventWorkspaceOK && !eventMemberOK && !snapshotWorkspaceOK {
		return false
	}
	return true
}

func (m *Manager) markError(stage string, err error) {
	m.markRunError(context.Background(), 0, stage, err)
}

func (m *Manager) markRunError(ctx context.Context, runID uint64, stage string, err error) {
	m.setRunStatus(ctx, runID, func(status *Status) {
		status.Collector = "error"
		status.LastError = stage + ": " + err.Error()
	})
}

func sleep(ctx context.Context, duration time.Duration) {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}

func nextBackoff(current time.Duration) time.Duration {
	next := current * 2
	if next > 30*time.Second {
		return 30 * time.Second
	}
	return next
}

func valueOr(value string, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func collectorMode(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "http", "resp", "subscribe":
		return strings.ToLower(strings.TrimSpace(value))
	default:
		return "auto"
	}
}

func (m *Manager) batchSize(cfg RuntimeConfig) int {
	if cfg.BatchSize > 0 {
		return cfg.BatchSize
	}
	if m.base.BatchSize <= 0 {
		return 100
	}
	return m.base.BatchSize
}

func (m *Manager) pollInterval(cfg RuntimeConfig) time.Duration {
	if cfg.PollInterval > 0 {
		return cfg.PollInterval
	}
	if m.base.PollInterval <= 0 {
		return 500 * time.Millisecond
	}
	return m.base.PollInterval
}
