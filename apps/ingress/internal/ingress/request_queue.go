package ingress

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

const (
	MaxKeyQueueDepth       = 1024
	MaxGlobalQueueDepth    = 4096
	MaxQueueTimeoutMS      = 60_000
	maxTotalQueuedRequests = 4096

	queueScopeGlobal = "global"
)

func queueScopeIP(ip string) string {
	if ip == "" {
		ip = "unknown"
	}
	return "ip:" + ip
}

func queueScopeKey(keyID string) string {
	return "key:" + keyID
}

func queueScopeModel(keyID, model string) string {
	return "model:" + keyID + ":" + model
}

type queueWaitStatus uint8

const (
	queueWaitWoken queueWaitStatus = iota
	queueWaitRetryFast
	queueWaitFull
	queueWaitTimedOut
	queueWaitCanceled
)

type queueWaiter struct {
	ch       chan struct{}
	scope    string
	prev     *queueWaiter
	next     *queueWaiter
	enqueued bool
	woken    bool
}

type queueScopeList struct {
	head  *queueWaiter
	tail  *queueWaiter
	count int
}

func (l *queueScopeList) pushBack(w *queueWaiter) {
	w.prev = l.tail
	w.next = nil
	if l.tail != nil {
		l.tail.next = w
	} else {
		l.head = w
	}
	l.tail = w
	l.count++
	w.enqueued = true
}

func (l *queueScopeList) unlink(w *queueWaiter) {
	if w.prev != nil {
		w.prev.next = w.next
	} else {
		l.head = w.next
	}
	if w.next != nil {
		w.next.prev = w.prev
	} else {
		l.tail = w.prev
	}
	w.prev = nil
	w.next = nil
	l.count--
	w.enqueued = false
}

type queueSeqSnapshot struct {
	apply uint64
	scope uint64
}

const requestQueueSeqStripes = 64

// requestQueue manages bounded FIFO queues of requests waiting for concurrency
// slots. Its mutex mu is a strict leaf lock: never hold any shard, bucket, IP,
// or quota lock while waiting or locking mu, and never acquire any other lock
// while holding mu.
type requestQueue struct {
	mu           sync.Mutex
	scopes       map[string]*queueScopeList
	total        int
	queuedNow    atomic.Int64
	rejectedFull atomic.Uint64
	timedOut     atomic.Uint64
	canceled     atomic.Uint64
	applySeq     atomic.Uint64
	scopeSeqs    [requestQueueSeqStripes]atomic.Uint64
}

func newRequestQueue() *requestQueue {
	return &requestQueue{
		scopes: make(map[string]*queueScopeList),
	}
}

func queueScopeStripe(scopeKey string) uint64 {
	var h uint64 = 14695981039346656037
	for i := range len(scopeKey) {
		h ^= uint64(scopeKey[i])
		h *= 1099511628211
	}
	return h & (requestQueueSeqStripes - 1)
}

// captureSeq returns an atomic snapshot of release/apply sequence numbers for
// scopeKey before checking concurrency slots, preventing lost wakeups between
// slot release and queue enqueue without acquiring queue.mu.
func (q *requestQueue) captureSeq(scopeKey string) queueSeqSnapshot {
	if q == nil {
		return queueSeqSnapshot{}
	}
	return queueSeqSnapshot{
		apply: q.applySeq.Load(),
		scope: q.scopeSeqs[queueScopeStripe(scopeKey)].Load(),
	}
}

func (q *requestQueue) removeIfQueued(w *queueWaiter) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !w.enqueued {
		return false
	}
	if list := q.scopes[w.scope]; list != nil {
		list.unlink(w)
		if list.count == 0 {
			delete(q.scopes, w.scope)
		}
	} else {
		w.enqueued = false
	}
	if q.total > 0 {
		q.total--
	}
	q.queuedNow.Store(int64(q.total))
	return true
}

// wait enqueues the caller in FIFO order under scopeKey, enforcing scopeCap,
// globalCap (if > 0), and the hard safety cap maxTotalQueuedRequests.
// It blocks outside all locks until woken, timed out, or ctx is canceled.
func (q *requestQueue) wait(
	ctx context.Context,
	scopeKey string,
	scopeCap int,
	globalCap int,
	timeout time.Duration,
	observedSeq *queueSeqSnapshot,
) queueWaitStatus {
	if q == nil {
		return queueWaitFull
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		q.canceled.Add(1)
		return queueWaitCanceled
	}
	if timeout <= 0 {
		q.timedOut.Add(1)
		return queueWaitTimedOut
	}
	effGlobal := maxTotalQueuedRequests
	if globalCap > 0 && globalCap < effGlobal {
		effGlobal = globalCap
	}
	if scopeKey == "" || scopeCap <= 0 || effGlobal <= 0 {
		q.rejectedFull.Add(1)
		return queueWaitFull
	}

	w := &queueWaiter{
		ch:    make(chan struct{}),
		scope: scopeKey,
	}
	stripe := queueScopeStripe(scopeKey)
	q.mu.Lock()
	if q.total >= effGlobal {
		q.mu.Unlock()
		q.rejectedFull.Add(1)
		return queueWaitFull
	}
	list := q.scopes[scopeKey]
	if list != nil && list.count >= scopeCap {
		q.mu.Unlock()
		q.rejectedFull.Add(1)
		return queueWaitFull
	}
	// Fast-retry only when no FIFO waiters are already ahead of this request in
	// scopeKey and an intervening release/Apply bumped sequence counters.
	if observedSeq != nil && (list == nil || list.count == 0) &&
		(q.applySeq.Load() != observedSeq.apply || q.scopeSeqs[stripe].Load() != observedSeq.scope) {
		q.mu.Unlock()
		return queueWaitRetryFast
	}
	if list == nil {
		list = &queueScopeList{}
		q.scopes[scopeKey] = list
	}
	list.pushBack(w)
	q.total++
	q.queuedNow.Store(int64(q.total))
	q.mu.Unlock()

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case <-w.ch:
		if ctx.Err() != nil {
			q.canceled.Add(1)
			q.wakeScope(scopeKey)
			return queueWaitCanceled
		}
		return queueWaitWoken
	case <-ctx.Done():
		if q.removeIfQueued(w) {
			q.canceled.Add(1)
			return queueWaitCanceled
		}
		// Woken concurrently right as ctx canceled: pass wakeup baton to next waiter.
		q.canceled.Add(1)
		q.wakeScope(scopeKey)
		return queueWaitCanceled
	case <-timer.C:
		if q.removeIfQueued(w) {
			q.timedOut.Add(1)
			return queueWaitTimedOut
		}
		if ctx.Err() != nil {
			q.canceled.Add(1)
			q.wakeScope(scopeKey)
			return queueWaitCanceled
		}
		return queueWaitWoken
	}
}

// wakeScope pops and wakes the FIFO head waiter for scopeKey.
func (q *requestQueue) wakeScope(scopeKey string) {
	if q == nil || scopeKey == "" {
		return
	}
	stripe := queueScopeStripe(scopeKey)
	q.mu.Lock()
	q.scopeSeqs[stripe].Add(1)
	list := q.scopes[scopeKey]
	if list == nil || list.head == nil {
		q.mu.Unlock()
		return
	}
	w := list.head
	list.unlink(w)
	if list.count == 0 {
		delete(q.scopes, scopeKey)
	}
	if q.total > 0 {
		q.total--
	}
	q.queuedNow.Store(int64(q.total))
	w.woken = true
	close(w.ch)
	q.mu.Unlock()
}

// wakeAll pops and wakes every queued waiter across all scopes so requests
// immediately re-evaluate against a newly published policy snapshot.
func (q *requestQueue) wakeAll() {
	if q == nil {
		return
	}
	q.mu.Lock()
	q.applySeq.Add(1)
	if len(q.scopes) == 0 {
		q.mu.Unlock()
		return
	}
	for scope, list := range q.scopes {
		for list.head != nil {
			w := list.head
			list.unlink(w)
			w.woken = true
			close(w.ch)
		}
		delete(q.scopes, scope)
	}
	q.total = 0
	q.queuedNow.Store(0)
	q.mu.Unlock()
}
