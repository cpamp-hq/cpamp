package worker

import (
	"context"
	"sync"
	"time"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/http/middleware"
)

type workerLifecycle struct {
	mu      sync.Mutex
	wg      sync.WaitGroup
	started bool
	stopped bool
}

func (l *workerLifecycle) goRun(ctx context.Context, fn func()) bool {
	if ctx == nil || ctx.Err() != nil {
		return false
	}
	l.mu.Lock()
	if l.stopped || l.started || ctx.Err() != nil {
		l.mu.Unlock()
		return false
	}
	l.started = true
	l.wg.Add(1)
	l.mu.Unlock()
	go func() {
		defer l.wg.Done()
		fn()
	}()
	return true
}

func (l *workerLifecycle) wait() {
	l.mu.Lock()
	l.stopped = true
	l.mu.Unlock()
	l.wg.Wait()
}

const defaultRollupContinuationDelay = 250 * time.Millisecond

func runRollupLoop(
	ctx context.Context,
	wake <-chan struct{},
	checkInterval time.Duration,
	continuationDelay time.Duration,
	catchUp func(context.Context) bool,
) {
	runRollupLoopWithInitialDelay(ctx, wake, 0, checkInterval, continuationDelay, catchUp)
}

func runRollupLoopWithInitialDelay(
	ctx context.Context,
	wake <-chan struct{},
	initialDelay time.Duration,
	checkInterval time.Duration,
	continuationDelay time.Duration,
	catchUp func(context.Context) bool,
) {
	if ctx == nil || ctx.Err() != nil {
		return
	}
	if checkInterval <= 0 {
		checkInterval = 30 * time.Second
	}
	if continuationDelay <= 0 {
		continuationDelay = defaultRollupContinuationDelay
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
		done, blocked := middleware.BeginBackgroundMutation()
		if blocked {
			if ctx.Err() == nil {
				continuationTimer = time.NewTimer(continuationDelay)
				continuation = continuationTimer.C
			}
			return
		}
		hasMore := func() bool {
			defer done()
			return catchUp(ctx)
		}()
		if !hasMore || ctx.Err() != nil {
			return
		}
		continuationTimer = time.NewTimer(continuationDelay)
		continuation = continuationTimer.C
	}
	var (
		delayTimer *time.Timer
		delayC     <-chan time.Time
		ticker     *time.Ticker
		tickC      <-chan time.Time
	)
	if initialDelay > 0 {
		delayTimer = time.NewTimer(initialDelay)
		delayC = delayTimer.C
	} else {
		ticker = time.NewTicker(checkInterval)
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
			ticker = time.NewTicker(checkInterval)
			tickC = ticker.C
			run()
		case <-wake:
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
