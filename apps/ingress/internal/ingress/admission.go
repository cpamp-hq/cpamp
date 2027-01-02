package ingress

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// DefaultGatewayAdmissionTTL bounds how long one positive private Manager
	// answer may be reused before Ingress re-reads it. Every Ingress process
	// starts with no confirmation, so a restart always reconfirms.
	DefaultGatewayAdmissionTTL = 15 * time.Second
	// DefaultGatewayAdmissionDeniedTTL bounds how long one negative answer is
	// reused. It keeps a Gateway-closed installation from turning client
	// retries into a stream of authenticated Destination reads while still
	// recovering quickly once the installation becomes admissible.
	DefaultGatewayAdmissionDeniedTTL = time.Second
	// DefaultGatewayAdmissionQueryTimeout bounds one Manager admission read. It
	// runs detached from the triggering client request so one client leaving or
	// timing out can never truncate a read that other queued clients depend on.
	DefaultGatewayAdmissionQueryTimeout = 2 * time.Second
)

// TransientAdmissionError wraps an authority query error that represents a
// transient transport, timeout, or upstream 5xx failure. Only transient errors
// allow GatewayAdmitter to preserve an unexpired positive admission snapshot.
type TransientAdmissionError struct {
	Err error
}

func (e *TransientAdmissionError) Error() string {
	if e == nil || e.Err == nil {
		return "transient admission error"
	}
	return e.Err.Error()
}

func (e *TransientAdmissionError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// MarkTransientAdmissionError wraps err as a TransientAdmissionError.
func MarkTransientAdmissionError(err error) error {
	if err == nil {
		return nil
	}
	return &TransientAdmissionError{Err: err}
}

// IsTransientAdmissionError reports whether err is or wraps a TransientAdmissionError.
func IsTransientAdmissionError(err error) bool {
	if err == nil {
		return false
	}
	var target *TransientAdmissionError
	return errors.As(err, &target)
}

// GatewayAdmission is the private Manager answer for one Fresh installation
// generation. It is a boolean posture, never a credential: it carries no key,
// management secret or destination address.
type GatewayAdmission struct {
	InstallationID string `json:"installationId"`
	Generation     string `json:"generation"`
	Admitted       bool   `json:"admitted"`
}

// FreshAuthority is the private Manager routing-authority reply. It repeats the
// one durable routing projection and adds the ephemeral admission posture. A
// Manager that does not send gatewayAdmission is an older Manager and never
// admits Gateway traffic.
type FreshAuthority struct {
	FreshRouteState
	GatewayAdmission *GatewayAdmission `json:"gatewayAdmission"`
}

// AdmittedFor accepts the Manager answer only when it repeats the live routing
// projection exactly, that projection is committed, and the admission is
// present and bound to the same installation and generation. Any absence,
// unknown shape or mismatch fails closed.
func (f FreshAuthority) AdmittedFor(state FreshRouteState) (GatewayAdmission, bool) {
	if f.FreshRouteState != state || !f.Committed || f.GatewayAdmission == nil {
		return GatewayAdmission{}, false
	}
	admission := *f.GatewayAdmission
	if !admission.Admitted || admission.InstallationID != state.InstallationID || admission.Generation != state.Generation {
		return GatewayAdmission{}, false
	}
	return admission, true
}

// admissionSnapshot is an immutable cached admission decision stored in an
// atomic.Pointer for lock-free hot-path reads.
type admissionSnapshot struct {
	state     FreshRouteState
	confirmed *GatewayAdmission
	expires   time.Time
	denied    time.Time
}

// GatewayAdmitter is the only Ingress-side authority for Fresh Gateway
// traffic. A positive Manager answer is cached for at most ttl and is still
// re-bound to the live routing projection on every request, so a changed
// projection withdraws admission immediately. Hot-path reads use an atomic
// snapshot without acquiring any lock; cold starts and expired entries
// serialize on refreshMu to perform a single synchronous Manager query while
// concurrent readers with a valid snapshot remain lock-free, and Start runs
// periodic background refreshes to keep the snapshot warm.
type GatewayAdmitter struct {
	routes       *FreshRoutes
	query        func(context.Context) (FreshAuthority, error)
	ttl          time.Duration
	deniedTTL    time.Duration
	queryTimeout time.Duration
	now          func() time.Time

	cache           atomic.Pointer[admissionSnapshot]
	refreshMu       sync.Mutex
	hookMu          sync.RWMutex
	onRevoke        func()
	bgStarted       atomic.Bool
	refreshFailures atomic.Uint64
}

// RefreshFailures returns the cumulative count of failed Manager admission
// refresh attempts (transport errors, timeouts, or rejected/mismatched replies).
func (a *GatewayAdmitter) RefreshFailures() uint64 {
	if a == nil {
		return 0
	}
	return a.refreshFailures.Load()
}

// SetRevocationHook registers a callback invoked outside refreshMu whenever
// Gateway admission publishes a denied snapshot so active WebSocket and
// HTTP/SSE traffic can be terminated immediately.
func (a *GatewayAdmitter) SetRevocationHook(fn func()) {
	if a == nil {
		return
	}
	a.hookMu.Lock()
	a.onRevoke = fn
	a.hookMu.Unlock()
}

func (a *GatewayAdmitter) invokeRevocationHook() {
	if a == nil {
		return
	}
	a.hookMu.RLock()
	fn := a.onRevoke
	a.hookMu.RUnlock()
	if fn != nil {
		fn()
	}
}

// IsCurrentlyAdmitted reports whether the cached admission snapshot is
// currently positive and bound to the live committed Fresh routing projection
// without triggering a Manager refresh or taking refreshMu.
func (a *GatewayAdmitter) IsCurrentlyAdmitted() bool {
	if a == nil || a.routes == nil || a.ttl <= 0 {
		return false
	}
	state := a.routes.State()
	if state.InstallationID == "" || state.Generation == "" || !state.Committed {
		return false
	}
	snap := a.cache.Load()
	if snap == nil || snap.state != state || snap.confirmed == nil {
		return false
	}
	if snap.confirmed.InstallationID != state.InstallationID || snap.confirmed.Generation != state.Generation {
		return false
	}
	return a.now().Before(snap.expires)
}

func NewGatewayAdmitter(routes *FreshRoutes, query func(context.Context) (FreshAuthority, error), ttl time.Duration) *GatewayAdmitter {
	return &GatewayAdmitter{
		routes:       routes,
		query:        query,
		ttl:          ttl,
		deniedTTL:    DefaultGatewayAdmissionDeniedTTL,
		queryTimeout: DefaultGatewayAdmissionQueryTimeout,
		now:          time.Now,
	}
}

// Start launches a single background refresh loop that keeps the cached
// admission snapshot warm before TTL expiry. It stops when ctx is cancelled.
func (a *GatewayAdmitter) Start(ctx context.Context) {
	if a == nil || a.routes == nil || a.query == nil || a.ttl <= 0 {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return
	}
	if !a.bgStarted.CompareAndSwap(false, true) {
		return
	}
	interval := a.ttl / 2
	if interval < 200*time.Millisecond {
		interval = 200 * time.Millisecond
	}
	sweepInterval := min(time.Second, a.ttl/2)
	if sweepInterval < 10*time.Millisecond {
		sweepInterval = 10 * time.Millisecond
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if ctx.Err() != nil {
					return
				}
				a.refreshWithContext(ctx, true)
			}
		}
	}()
	go func() {
		sweepTicker := time.NewTicker(sweepInterval)
		defer sweepTicker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-sweepTicker.C:
				if ctx.Err() != nil {
					return
				}
				if !a.IsCurrentlyAdmitted() {
					a.invokeRevocationHook()
				}
			}
		}
	}()
}

// Refresh performs one serialized Manager admission query for the current
// committed routing projection and atomically publishes the resulting snapshot.
func (a *GatewayAdmitter) Refresh(ctx context.Context) bool {
	return a.refreshWithContext(ctx, false)
}

func (a *GatewayAdmitter) refreshWithContext(ctx context.Context, cancelWithParent bool) bool {
	if a == nil || a.routes == nil || a.query == nil || a.ttl <= 0 {
		return false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if cancelWithParent && ctx.Err() != nil {
		return false
	}
	state := a.routes.State()
	if state.InstallationID == "" || state.Generation == "" || !state.Committed {
		a.invokeRevocationHook()
		return false
	}
	a.refreshMu.Lock()
	if cancelWithParent && ctx.Err() != nil {
		a.refreshMu.Unlock()
		return false
	}
	state = a.routes.State()
	if state.InstallationID == "" || state.Generation == "" || !state.Committed {
		a.refreshMu.Unlock()
		a.invokeRevocationHook()
		return false
	}
	admitted, publishedDenied := a.fetchAndStoreLocked(ctx, state, a.now(), cancelWithParent)
	a.refreshMu.Unlock()
	if publishedDenied {
		a.invokeRevocationHook()
	}
	return admitted
}

// Admitted reports whether Fresh client Gateway traffic may be forwarded. It is
// lock-free on the hot path, uncached for negatives beyond deniedTTL, and never
// admits without a current committed projection or a positive, consistently
// bound Manager answer.
func (a *GatewayAdmitter) Admitted(ctx context.Context) bool {
	if a == nil || a.routes == nil || a.query == nil || a.ttl <= 0 {
		return false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	state := a.routes.State()
	if state.InstallationID == "" || state.Generation == "" || !state.Committed {
		a.invokeRevocationHook()
		return false
	}
	if ctx.Err() != nil {
		return false
	}
	now := a.now()
	if snap := a.cache.Load(); snap != nil && snap.state == state {
		if snap.confirmed != nil && now.Before(snap.expires) &&
			snap.confirmed.InstallationID == state.InstallationID &&
			snap.confirmed.Generation == state.Generation {
			return true
		}
		if snap.confirmed == nil && now.Before(snap.denied) {
			return false
		}
	}
	a.refreshMu.Lock()
	// A caller that left while waiting must not start another detached read.
	if ctx.Err() != nil {
		a.refreshMu.Unlock()
		return false
	}
	state = a.routes.State()
	if state.InstallationID == "" || state.Generation == "" || !state.Committed {
		a.refreshMu.Unlock()
		a.invokeRevocationHook()
		return false
	}
	now = a.now()
	if snap := a.cache.Load(); snap != nil && snap.state == state {
		if snap.confirmed != nil && now.Before(snap.expires) &&
			snap.confirmed.InstallationID == state.InstallationID &&
			snap.confirmed.Generation == state.Generation {
			a.refreshMu.Unlock()
			return true
		}
		if snap.confirmed == nil && now.Before(snap.denied) {
			a.refreshMu.Unlock()
			return false
		}
	}
	admitted, publishedDenied := a.fetchAndStoreLocked(ctx, state, now, false)
	a.refreshMu.Unlock()
	if publishedDenied {
		a.invokeRevocationHook()
	}
	return admitted
}

func (a *GatewayAdmitter) fetchAndStoreLocked(ctx context.Context, state FreshRouteState, now time.Time, cancelWithParent bool) (admitted bool, publishedDenied bool) {
	if ctx == nil {
		ctx = context.Background()
	}
	parent := ctx
	if !cancelWithParent {
		// One refresh serves every queued client, so it must not inherit the
		// lifetime of whichever request happened to trigger it: a client that
		// disconnects or times out would otherwise fail the shared read and deny
		// all Gateway traffic for the next denial window.
		parent = context.WithoutCancel(ctx)
	}
	queryCtx, cancel := context.WithTimeout(parent, a.queryTimeout)
	reply, err := a.query(queryCtx)
	cancel()
	if cancelWithParent && ctx.Err() != nil {
		return false, false
	}
	afterNow := a.now()
	if err == nil {
		if admission, ok := reply.AdmittedFor(state); ok {
			a.cache.Store(&admissionSnapshot{
				state:     state,
				confirmed: &admission,
				expires:   afterNow.Add(a.ttl),
			})
			return true, false
		}
		// Explicit denial or installation/generation mismatch: immediately
		// publish a denied snapshot so revocation takes effect without delay.
		a.refreshFailures.Add(1)
		a.cache.Store(&admissionSnapshot{
			state:  state,
			denied: afterNow.Add(a.deniedTTL),
		})
		return false, true
	}
	// Only transient transport/timeout/5xx errors may preserve an existing
	// unexpired positive snapshot for the exact same routing state without
	// extending its expiry. All other errors (e.g. 204/404/4xx/protocol errors)
	// immediately publish a denied snapshot to revoke prior admission.
	a.refreshFailures.Add(1)
	if IsTransientAdmissionError(err) {
		if prev := a.cache.Load(); prev != nil && prev.state == state &&
			prev.confirmed != nil && afterNow.Before(prev.expires) &&
			prev.confirmed.InstallationID == state.InstallationID &&
			prev.confirmed.Generation == state.Generation {
			return true, false
		}
		if ctx != nil && ctx.Err() != nil {
			// The caller is already gone and the failure is transient, so leave
			// the next caller a fresh attempt instead of caching a denial while
			// still revoking any expired active streams.
			return false, true
		}
	}
	a.cache.Store(&admissionSnapshot{
		state:  state,
		denied: afterNow.Add(a.deniedTTL),
	})
	return false, true
}
