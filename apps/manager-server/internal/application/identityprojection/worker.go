package identityprojection

import (
	"context"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/http/middleware"
	ports "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/ports/identityprojection"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/sqliteutil"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/usage"
)

const (
	DefaultWorkerBatchLimit            = 500
	DefaultWorkerMaxBatches            = 10
	DefaultWorkerCheckInterval         = 30 * time.Second
	DefaultWorkerContinuationDelay     = 250 * time.Millisecond
	defaultMaxConsecutiveBusyContinues = 3
)

// Worker is a listener-first background worker that asynchronously catches up
// and maintains the canonical identity shadow projection.
type Worker struct {
	repo              ports.Repository
	wake              chan struct{}
	running           int32
	batchLimit        int
	maxBatches        int
	checkInterval     time.Duration
	continuationDelay time.Duration
	mu                sync.Mutex
	phaseOffset       time.Duration
	busyStreak        int
	wg                sync.WaitGroup
}

// NewWorker creates a new shadow projection worker.
func NewWorker(repo ports.Repository) *Worker {
	return &Worker{
		repo:              repo,
		wake:              make(chan struct{}, 1),
		batchLimit:        DefaultWorkerBatchLimit,
		maxBatches:        DefaultWorkerMaxBatches,
		checkInterval:     DefaultWorkerCheckInterval,
		continuationDelay: DefaultWorkerContinuationDelay,
	}
}

// SetBatchLimits allows overriding batch limits (useful for focused testing).
func (w *Worker) SetBatchLimits(batchLimit, maxBatches int) {
	if batchLimit > 0 {
		w.batchLimit = batchLimit
	}
	if maxBatches > 0 {
		w.maxBatches = maxBatches
	}
}

// SetPeriodicPhaseOffset configures the phase offset before the recurring
// periodic check ticker starts. Start still triggers an immediate initial
// catch-up pass so fresh/adopt projection state settles without startup lag,
// while steady-state 30s periodic ticks remain staggered across workers.
func (w *Worker) SetPeriodicPhaseOffset(d time.Duration) {
	if w == nil {
		return
	}
	if d < 0 {
		d = 0
	}
	w.mu.Lock()
	w.phaseOffset = d
	w.mu.Unlock()
}

// Start launches the background catch-up loop.
func (w *Worker) Start(ctx context.Context) {
	if w == nil || w.repo == nil {
		return
	}
	w.mu.Lock()
	phaseOffset := w.phaseOffset
	w.mu.Unlock()
	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		w.loop(ctx, phaseOffset)
	}()
	w.Wake()
}

// Wait blocks until any started background loop has exited.
func (w *Worker) Wait() {
	if w == nil {
		return
	}
	w.wg.Wait()
}

// Wake signals the worker to catch up immediately.
func (w *Worker) Wake() {
	if w == nil {
		return
	}
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// HandleUsageEvents wakes the worker when new events arrive.
func (w *Worker) HandleUsageEvents(ctx context.Context, events []usage.Event) {
	if w == nil || len(events) == 0 || ctx.Err() != nil {
		return
	}
	w.Wake()
}

func (w *Worker) loop(ctx context.Context, phaseOffset time.Duration) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return
	}

	var continuationTimer *time.Timer
	var continuation <-chan time.Time

	stopContinuation := func() {
		if continuationTimer == nil {
			return
		}
		if !continuationTimer.Stop() {
			select {
			case <-continuationTimer.C:
			default:
			}
		}
		continuationTimer = nil
		continuation = nil
	}
	defer stopContinuation()

	run := func() {
		if ctx.Err() != nil {
			return
		}
		stopContinuation()
		if !w.catchUp(ctx) || ctx.Err() != nil {
			return
		}
		continuationTimer = time.NewTimer(w.continuationDelay)
		continuation = continuationTimer.C
	}

	var (
		delayTimer *time.Timer
		delayC     <-chan time.Time
		ticker     *time.Ticker
		tickC      <-chan time.Time
	)
	if phaseOffset > 0 {
		delayTimer = time.NewTimer(phaseOffset)
		delayC = delayTimer.C
	} else {
		ticker = time.NewTicker(w.checkInterval)
		tickC = ticker.C
	}
	defer func() {
		if delayTimer != nil {
			if !delayTimer.Stop() {
				select {
				case <-delayTimer.C:
				default:
				}
			}
		}
		if ticker != nil {
			ticker.Stop()
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return
		case <-delayC:
			delayTimer = nil
			delayC = nil
			if ctx.Err() != nil {
				return
			}
			ticker = time.NewTicker(w.checkInterval)
			tickC = ticker.C
			run()
		case <-w.wake:
			run()
		case <-tickC:
			run()
		case <-continuation:
			continuationTimer = nil
			continuation = nil
			run()
		}
	}
}

func (w *Worker) catchUp(ctx context.Context) bool {
	if !atomic.CompareAndSwapInt32(&w.running, 0, 1) {
		return false
	}
	defer atomic.StoreInt32(&w.running, 0)

	pending := false
	for range w.maxBatches {
		if ctx.Err() != nil {
			return false
		}
		done, blocked := middleware.BeginBackgroundMutation()
		if blocked {
			return true
		}
		stopLoop, morePending := func() (bool, bool) {
			defer done()
			nowMS := time.Now().UnixMilli()
			result, err := w.repo.CatchUp(ctx, w.batchLimit, nowMS)
			if err != nil {
				if sqliteutil.IsBusyError(err) {
					w.busyStreak++
					if w.busyStreak <= defaultMaxConsecutiveBusyContinues {
						log.Printf("[canonical-projection] catch-up deferred on sqlite busy (consecutive=%d): %v", w.busyStreak, err)
						return true, true
					}
					log.Printf("[canonical-projection] catch-up stalled on sqlite busy (consecutive=%d), backing off until next check interval: %v", w.busyStreak, err)
					return true, false
				}
				log.Printf("[canonical-projection] catch-up error: %v", err)
				if recErr := w.repo.RecordFailure(ctx, err, nowMS); recErr != nil && ctx.Err() == nil {
					log.Printf("[canonical-projection] record failure error: %v", recErr)
				}
				return true, false
			}
			if result.Processed > 0 || !result.Pending {
				w.busyStreak = 0
			}
			if !result.Pending {
				return true, false
			}
			return false, true
		}()
		if stopLoop {
			return morePending
		}
		pending = morePending
	}
	return pending
}
