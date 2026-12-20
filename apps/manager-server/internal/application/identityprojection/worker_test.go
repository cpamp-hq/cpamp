package identityprojection

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	ports "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/ports/identityprojection"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/usage"
)

type mockRepo struct {
	catchUpCount    int32
	recordFailCount int32
	pending         bool
	catchUpErr      error
	recordFailErr   error
	mu              sync.Mutex
	catchUpFn       func(ctx context.Context, limit int, nowMS int64) (ports.CatchUpResult, error)
	onCatchUp       func(time.Time)
}

func (m *mockRepo) CatchUp(ctx context.Context, limit int, nowMS int64) (ports.CatchUpResult, error) {
	atomic.AddInt32(&m.catchUpCount, 1)
	m.mu.Lock()
	fn := m.catchUpFn
	onCatchUp := m.onCatchUp
	pending := m.pending
	catchUpErr := m.catchUpErr
	m.mu.Unlock()
	if onCatchUp != nil {
		onCatchUp(time.Now())
	}
	if fn != nil {
		return fn(ctx, limit, nowMS)
	}
	if catchUpErr != nil {
		return ports.CatchUpResult{}, catchUpErr
	}
	return ports.CatchUpResult{
		Processed:            limit,
		LastProcessedEventID: int64(limit),
		TargetEventID:        int64(limit),
		Pending:              pending,
	}, nil
}

func (m *mockRepo) RecordFailure(ctx context.Context, err error, nowMS int64) error {
	atomic.AddInt32(&m.recordFailCount, 1)
	return m.recordFailErr
}

func (m *mockRepo) GetState(ctx context.Context) (ports.State, error) {
	return ports.State{}, nil
}

func (m *mockRepo) GetProjectionByEventID(ctx context.Context, eventID int64) (*ports.UsageIdentityProjection, error) {
	return nil, nil
}

func (m *mockRepo) GetProjectionByEventHash(ctx context.Context, eventHash string) (*ports.UsageIdentityProjection, error) {
	return nil, nil
}

func (m *mockRepo) Reset(ctx context.Context) error {
	return nil
}

func TestWorkerLifecycle(t *testing.T) {
	repo := &mockRepo{pending: false}
	worker := NewWorker(repo)
	worker.SetBatchLimits(10, 2)
	worker.checkInterval = 50 * time.Millisecond
	worker.continuationDelay = 10 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	worker.Start(ctx)

	// Wait for worker to catch up initially
	time.Sleep(30 * time.Millisecond)
	count1 := atomic.LoadInt32(&repo.catchUpCount)
	if count1 == 0 {
		t.Fatal("expected at least 1 catch-up call on start")
	}

	// Trigger via HandleUsageEvents
	worker.HandleUsageEvents(ctx, []usage.Event{{EventHash: "h1"}})
	time.Sleep(30 * time.Millisecond)
	count2 := atomic.LoadInt32(&repo.catchUpCount)
	if count2 <= count1 {
		t.Fatalf("expected catch-up count to increase after HandleUsageEvents, was %d now %d", count1, count2)
	}

	// Cancel context and verify shutdown
	cancel()
	time.Sleep(20 * time.Millisecond)
}

func TestWorkerBusyBackoffAndSkipsRecordFailure(t *testing.T) {
	busyErr := errors.New("database is locked (SQLITE_BUSY)")
	nonBusyErr := errors.New("unexpected schema error")

	var mu sync.Mutex
	nextErr := busyErr
	nextResult := ports.CatchUpResult{}
	repo := &mockRepo{
		catchUpFn: func(context.Context, int, int64) (ports.CatchUpResult, error) {
			mu.Lock()
			defer mu.Unlock()
			return nextResult, nextErr
		},
	}

	w := NewWorker(repo)
	ctx := context.Background()

	for attempt := 1; attempt <= defaultMaxConsecutiveBusyContinues; attempt++ {
		if !w.catchUp(ctx) {
			t.Fatalf("busy attempt %d unexpectedly backed off early (streak=%d)", attempt, w.busyStreak)
		}
		if w.busyStreak != attempt {
			t.Fatalf("busy attempt %d streak = %d, want %d", attempt, w.busyStreak, attempt)
		}
	}
	if w.catchUp(ctx) {
		t.Fatalf("busy attempt %d should back off until next check interval", defaultMaxConsecutiveBusyContinues+1)
	}
	if w.busyStreak != defaultMaxConsecutiveBusyContinues+1 {
		t.Fatalf("backed-off busyStreak = %d, want %d", w.busyStreak, defaultMaxConsecutiveBusyContinues+1)
	}
	if got := atomic.LoadInt32(&repo.recordFailCount); got != 0 {
		t.Fatalf("SQLITE_BUSY called RecordFailure %d times, want 0", got)
	}

	// Progress resets busyStreak.
	mu.Lock()
	nextErr = nil
	nextResult = ports.CatchUpResult{Processed: 5, Pending: true}
	mu.Unlock()
	w.SetBatchLimits(10, 1)
	if !w.catchUp(ctx) {
		t.Fatal("pending progress catchUp returned false, want true")
	}
	if w.busyStreak != 0 {
		t.Fatalf("busyStreak after progress = %d, want 0", w.busyStreak)
	}

	// Idle completion after busy streak also resets busyStreak.
	w.busyStreak = 2
	mu.Lock()
	nextErr = nil
	nextResult = ports.CatchUpResult{Processed: 0, Pending: false}
	mu.Unlock()
	if w.catchUp(ctx) {
		t.Fatal("idle catchUp returned true, want false")
	}
	if w.busyStreak != 0 {
		t.Fatalf("busyStreak after idle completion = %d, want 0", w.busyStreak)
	}

	// Non-BUSY error still invokes RecordFailure.
	mu.Lock()
	nextErr = nonBusyErr
	nextResult = ports.CatchUpResult{}
	mu.Unlock()
	if w.catchUp(ctx) {
		t.Fatal("non-BUSY error returned true, want false")
	}
	if got := atomic.LoadInt32(&repo.recordFailCount); got != 1 {
		t.Fatalf("non-BUSY error called RecordFailure %d times, want 1", got)
	}
}

func TestWorkerPeriodicPhaseOffset(t *testing.T) {
	t.Run("SetPeriodicPhaseOffset clamps negative values", func(t *testing.T) {
		w := NewWorker(&mockRepo{})
		w.SetPeriodicPhaseOffset(-5 * time.Second)
		if w.phaseOffset != 0 {
			t.Fatalf("phaseOffset = %v, want 0", w.phaseOffset)
		}
		var nilWorker *Worker
		nilWorker.SetPeriodicPhaseOffset(time.Second)
	})

	t.Run("runs initial catchUp immediately and anchors periodic ticker to phaseOffset", func(t *testing.T) {
		hitCh := make(chan time.Time, 8)
		repo := &mockRepo{
			onCatchUp: func(ts time.Time) {
				hitCh <- ts
			},
		}
		w := NewWorker(repo)
		w.checkInterval = 120 * time.Millisecond
		w.SetPeriodicPhaseOffset(350 * time.Millisecond)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		start := time.Now()
		w.Start(ctx)

		var hit1, hit2, hit3 time.Time
		select {
		case hit1 = <-hitCh:
			if elapsed := hit1.Sub(start); elapsed >= 150*time.Millisecond {
				t.Fatalf("initial catchUp took %v, want immediate startup execution", elapsed)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for immediate initial catchUp")
		}

		// Trigger an extra early Wake during phaseOffset; it should run promptly
		// without shifting the periodic ticker anchor away from phaseOffset.
		time.Sleep(40 * time.Millisecond)
		w.Wake()
		select {
		case earlyHit := <-hitCh:
			if elapsed := earlyHit.Sub(start); elapsed >= 220*time.Millisecond {
				t.Fatalf("early Wake took %v, want prompt execution before phaseOffset", elapsed)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for early Wake catchUp")
		}

		select {
		case hit2 = <-hitCh:
			if fromStart := hit2.Sub(start); fromStart < 290*time.Millisecond {
				t.Fatalf("phase-anchored catchUp ran after %v, want phaseOffset ~350ms preserved", fromStart)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for phaseOffset-anchored catchUp")
		}

		select {
		case hit3 = <-hitCh:
			if delta := hit3.Sub(hit2); delta < 80*time.Millisecond || delta > 500*time.Millisecond {
				t.Fatalf("periodic tick occurred %v after phaseOffset catchUp, want ~120ms checkInterval", delta)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for periodic tick anchored to phaseOffset")
		}

		cancel()
		w.Wait()
	})

	t.Run("cancels promptly during phaseOffset after initial catchUp", func(t *testing.T) {
		hitCh := make(chan struct{}, 2)
		repo := &mockRepo{
			onCatchUp: func(time.Time) {
				select {
				case hitCh <- struct{}{}:
				default:
				}
			},
		}
		w := NewWorker(repo)
		w.checkInterval = time.Hour
		w.SetPeriodicPhaseOffset(time.Hour)

		ctx, cancel := context.WithCancel(context.Background())
		w.Start(ctx)
		select {
		case <-hitCh:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for initial catchUp")
		}
		cancel()
		done := make(chan struct{})
		go func() {
			w.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("Wait blocked on phaseOffset after cancel")
		}
	})

	t.Run("SetPeriodicPhaseOffset synchronizes with Start under race detector", func(t *testing.T) {
		w := NewWorker(&mockRepo{})
		w.checkInterval = time.Hour
		ctx, cancel := context.WithCancel(context.Background())
		doneSet := make(chan struct{})
		go func() {
			defer close(doneSet)
			for range 50 {
				w.SetPeriodicPhaseOffset(time.Hour)
			}
		}()
		w.Start(ctx)
		<-doneSet
		cancel()
		w.Wait()
	})
}
