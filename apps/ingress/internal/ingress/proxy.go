package ingress

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	proxyBufferSize  = 32 << 10
	robotsTagHeader  = "X-Robots-Tag"
	noIndexRobotsTag = "noindex, nofollow, noarchive, nosnippet"
)

func setNoIndexHeader(w http.ResponseWriter) {
	if w == nil {
		return
	}
	w.Header().Set(robotsTagHeader, noIndexRobotsTag)
}

// PreFreshPosture describes Manager's durable routing posture before Ingress
// holds a committed Fresh routing projection.
type PreFreshPosture uint8

const (
	// PreFreshPendingClosed is the fail-closed zero value: all non-Control
	// traffic stays 503 without redirecting browser navigations unless Manager
	// positively confirms pre-commit Bootstrap UI availability.
	PreFreshPendingClosed PreFreshPosture = iota
	// PreFreshBootstrap indicates Manager positively confirmed routing is not
	// committed and the fixed Bootstrap UI is actively serving.
	PreFreshBootstrap
	// PreFreshLegacyGateway preserves the explicit 204 legacy Manager
	// passthrough to the model Gateway.
	PreFreshLegacyGateway
)

type Handler struct {
	classifier       Classifier
	manager          http.Handler
	gateway          http.Handler
	fresh            *FreshRoutes
	legacyGateway    func(context.Context) bool
	preFreshPosture  func(context.Context) PreFreshPosture
	gatewayAdmission func(context.Context) bool
	admitter         *GatewayAdmitter
	policyStore      *PolicyStore
	wsTracker        *wsConnTracker
	reqTracker       *activeRequestTracker
	chat             *privateChat
}

func NewFreshHandler(fresh *FreshRoutes, managerURL, gatewayURL *url.URL, logger *log.Logger, legacyGateway func(context.Context) bool) *Handler {
	legacy := NewTransitionalClassifier()
	matcher := ControlMatcherFunc(func(p string) bool {
		if fresh != nil && fresh.Active() {
			return p == "/health" || fresh.Matches(p)
		}
		return legacy.Classify(p) == RouteManager
	})
	// retiredMatcher denies the transitional `/v0/management` namespace and its
	// boundary subpaths only while a Fresh routing projection is active
	// (`fresh != nil && fresh.Active()`). It is false while Fresh is inactive so
	// transitional routing retains the legacy Manager ownership for that
	// namespace; once Fresh is active, Ingress owns the public origin and the
	// retired namespace is never sent to the Manager or to the model Gateway.
	retired := ControlMatcherFunc(func(p string) bool {
		return fresh != nil && fresh.Active() && hasIngressBoundaryPrefix(p, "/v0/management")
	})
	h := NewHandler(NewOwnershipClassifier(matcher, retired), managerURL, gatewayURL, logger)
	h.fresh = fresh
	h.legacyGateway = legacyGateway
	return h
}

func NewHandler(classifier Classifier, managerURL, gatewayURL *url.URL, logger *log.Logger) *Handler {
	return &Handler{
		classifier: classifier,
		manager:    newReverseProxy(managerURL, logger, false),
		gateway:    newReverseProxy(gatewayURL, logger, true),
	}
}

// EnableFreshGatewayAdmission admits Fresh client Gateway traffic only while
// the private Manager answer for the live routing projection is positive. It is
// the only way a Fresh installation opens the model Gateway; without it every
// Fresh Gateway request stays 503.
func (h *Handler) EnableFreshGatewayAdmission(admitted func(context.Context) bool) {
	h.gatewayAdmission = admitted
}

// BindGatewayAdmitter binds a GatewayAdmitter to the Handler for Fresh Gateway
// admission enforcement and immediate revocation of active WebSocket and
// HTTP/SSE requests when admission is withdrawn.
func (h *Handler) BindGatewayAdmitter(admitter *GatewayAdmitter) {
	h.admitter = admitter
	if admitter == nil {
		h.EnableFreshGatewayAdmission(nil)
		return
	}
	if h.wsTracker == nil {
		h.wsTracker = newWSConnTracker()
	}
	if h.reqTracker == nil {
		h.reqTracker = newActiveRequestTracker()
	}
	h.EnableFreshGatewayAdmission(admitter.Admitted)
	admitter.SetRevocationHook(h.RevokeAllActive)
}

// RevokeAllActive closes all tracked WebSocket connections and cancels all
// tracked in-flight HTTP/SSE requests.
func (h *Handler) RevokeAllActive() {
	if h == nil {
		return
	}
	if h.wsTracker != nil {
		h.wsTracker.CloseAll()
	}
	if h.reqTracker != nil {
		h.reqTracker.CancelAll()
	}
}

// EnablePreFreshPosture supplies Manager's current private authority posture
// used whenever Ingress has not yet observed a committed Fresh projection.
func (h *Handler) EnablePreFreshPosture(posture func(context.Context) PreFreshPosture) {
	h.preFreshPosture = posture
}

// EnablePolicyStore attaches a governance PolicyStore to the inference proxy
// path and wires WebSocket connection revocation on policy snapshot updates.
func (h *Handler) EnablePolicyStore(store *PolicyStore) {
	h.policyStore = store
	if store == nil {
		return
	}
	if h.wsTracker == nil {
		h.wsTracker = newWSConnTracker()
	}
	if h.reqTracker == nil {
		h.reqTracker = newActiveRequestTracker()
	}
	store.SetRevocationHook(h.wsTracker.CloseByDigests)
	store.SetConnRevocationHook(h.wsTracker.CloseIneligible)
	store.setHTTPRequestMetaRevocationHook(h.reqTracker.CancelIneligible)
	store.SetExpirySweepHook(func() {
		if h.admitter != nil && !h.admitter.IsCurrentlyAdmitted() {
			h.RevokeAllActive()
		}
		h.wsTracker.CloseIneligible(store.IsTrackedWSConnActive)
		h.reqTracker.CancelIneligible(store.isTrackedHTTPRequestActiveWithMeta)
	})
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	stripInternalIdentityHeaders(r.Header)
	route := h.classifier.ClassifyRequest(r)
	switch route {
	case RouteManager:
		w.Header().Set("X-CPAMP-Route-Owner", "manager")
		if h.handleLegacyEntry(w, r) {
			return
		}
		h.manager.ServeHTTP(newNoInformationalResponseWriter(w), r)
	case RouteDeny:
		// Retired/ambiguous Control ownership is denied at the transport edge;
		// do not forward Manager/Admin-looking credentials to either upstream.
		setNoIndexHeader(w)
		w.Header().Set("Cache-Control", "no-store")
		http.NotFound(w, r)
	default:
		w.Header().Set("X-CPAMP-Route-Owner", "gateway")
		if h.handleLegacyEntry(w, r) {
			return
		}
		freshActive := false
		var state FreshRouteState
		if h.fresh != nil {
			freshActive = h.fresh.Active()
			if freshActive {
				state = h.fresh.State()
			}
		}
		if h.chat != nil && (!freshActive || state.InferenceTarget == "") {
			h.chat.ServeHTTP(w, r)
			return
		}
		if freshActive {
			if h.fresh.MatchesInferenceCandidate(r) {
				stripped, ok := StripInferenceRequest(r, state.InferenceTarget)
				if !ok {
					setNoIndexHeader(w)
					w.Header().Del("X-CPAMP-Route-Owner")
					w.Header().Set("Cache-Control", "no-store")
					http.NotFound(w, r)
					return
				}
				if h.chat != nil {
					h.chat.ServeHTTP(w, stripped)
					return
				}
				if !state.Committed || !state.InferenceCommitted || h.gatewayAdmission == nil || !h.gatewayAdmission(r.Context()) {
					setNoIndexHeader(w)
					http.Error(w, "gateway pending configuration", http.StatusServiceUnavailable)
					return
				}
				h.serveGateway(w, stripped, true)
				return
			}
			// Unprefixed requests never fall back to the model Gateway when Fresh or
			// upgraded-v2 routing projection is active.
			if !state.Committed {
				if isPreCommitBrowserNavigation(r) && h.resolvePreFreshPosture(r.Context()) == PreFreshBootstrap {
					redirectToBootstrapUI(w, r)
					return
				}
				setNoIndexHeader(w)
				http.Error(w, "gateway pending configuration", http.StatusServiceUnavailable)
				return
			}
			if state.InferenceCommitted || state.InferenceTarget != "" {
				setNoIndexHeader(w)
				w.Header().Set("Cache-Control", "no-store")
				http.NotFound(w, r)
				return
			}
			// Committed control route without an inference prefix (External mode or
			// pre-upgrade v2 awaiting one-time inference prefix completion): keep
			// Gateway strictly closed without forwarding.
			setNoIndexHeader(w)
			http.Error(w, "gateway pending configuration", http.StatusServiceUnavailable)
			return
		}
		// Only a positive legacy-mode reply from the private Manager authority
		// preserves the separate pre-Fresh passthrough contract. A handler
		// without Fresh routing keeps its plain classifier-to-Gateway behavior.
		if h.fresh != nil {
			switch h.resolvePreFreshPosture(r.Context()) {
			case PreFreshLegacyGateway:
				h.serveGateway(w, r, false)
				return
			case PreFreshBootstrap:
				if isPreCommitBrowserNavigation(r) {
					redirectToBootstrapUI(w, r)
					return
				}
			}
			setNoIndexHeader(w)
			http.Error(w, "gateway pending configuration", http.StatusServiceUnavailable)
			return
		}
		h.serveGateway(w, r, true)
	}
}

func (h *Handler) serveGateway(w http.ResponseWriter, r *http.Request, governed bool) {
	var wsWriter *wsTrackingResponseWriter
	if governed && (h.policyStore != nil || h.admitter != nil) {
		var decision PolicyDecision
		if h.policyStore != nil {
			decision = h.policyStore.EvaluateRequest(r)
			if !decision.Allowed {
				if decision.StatusCode == http.StatusRequestEntityTooLarge {
					w.Header().Set("Connection", "close")
				}
				writePolicyError(w, decision)
				return
			}
			if decision.Release != nil {
				defer func() {
					if wsWriter == nil || !wsWriter.wasHijacked() {
						decision.Release()
					}
				}()
			}
			if decision.validatedKey != "" {
				r = withValidatedClientKey(r, decision.validatedKey)
			}
			if decision.BodyLimit > 0 {
				var bodyBudgetRelease func()
				var ok bool
				r, bodyBudgetRelease, ok = h.applyRequestBodyLimit(w, r, decision)
				if bodyBudgetRelease != nil {
					defer bodyBudgetRelease()
				}
				if !ok {
					return
				}
			}
			if decision.modelListFilter != nil {
				r = r.WithContext(context.WithValue(r.Context(), modelListFilterContextKey{}, decision.modelListFilter))
				r.Header.Del("Accept-Encoding")
			}
			if decision.KeyID != "" {
				r.Header.Set(HeaderClientKeyID, decision.KeyID)
				r.Header.Set(HeaderPolicyRevision, strconv.FormatInt(decision.Revision, 10))
			}
		}
		var clientIP, reqPath, proto string
		var specialUngoverned, isCatalogList bool
		if r != nil {
			var trustedProxies []netip.Prefix
			if h.policyStore != nil {
				trustedProxies = h.policyStore.trustedProxies
			}
			clientIP = ResolveClientIP(r, trustedProxies)
			if r.URL != nil {
				reqPath = r.URL.Path
			}
			proto = ClassifyRequestProtocol(r)
			specialUngoverned = isSafeSpecialUngovernedRequest(r)
			isCatalogList = r.Method == http.MethodGet && !isTrueWebSocketUpgrade(r) && isSafeModelACLPath(r) && isModelCatalogListPath(reqPath)
		}
		var modelAccessACL *compiledModelAccess
		if decision.modelListFilter != nil {
			modelAccessACL = decision.modelListFilter.acl
		}
		if h.wsTracker != nil && isTrueWebSocketUpgrade(r) {
			wsWriter = &wsTrackingResponseWriter{
				ResponseWriter:    w,
				tracker:           h.wsTracker,
				policyStore:       h.policyStore,
				admitter:          h.admitter,
				keyDigest:         decision.KeyDigest,
				requireKnown:      decision.KeyID != "",
				clientIP:          clientIP,
				protocol:          proto,
				reqPath:           reqPath,
				specialUngoverned: specialUngoverned,
				onClose:           decision.Release,
			}
			w = wsWriter
		}
		if h.reqTracker != nil {
			reqCtx, cancelReq := context.WithCancel(r.Context())
			defer cancelReq()
			r = r.WithContext(reqCtx)
			tracked := &activeTrackedRequest{
				cancel:            cancelReq,
				keyDigest:         decision.KeyDigest,
				requireKnown:      decision.KeyID != "",
				clientIP:          clientIP,
				protocol:          proto,
				reqPath:           reqPath,
				requestedModel:    decision.RequestedModel,
				specialUngoverned: specialUngoverned,
				isCatalogList:     isCatalogList,
				modelAccessACL:    modelAccessACL,
			}
			h.reqTracker.track(tracked)
			defer h.reqTracker.untrack(tracked)
			// Race-free post-track fence: re-check live admission and policy state
			// after tracking so a concurrent revocation or admission withdrawal
			// cannot slip past before forwarding upstream.
			if h.admitter != nil && !h.admitter.IsCurrentlyAdmitted() {
				cancelReq()
				setNoIndexHeader(w)
				http.Error(w, "gateway pending configuration", http.StatusServiceUnavailable)
				return
			}
			if h.policyStore != nil && !h.policyStore.isTrackedHTTPRequestActiveWithMeta(
				clientIP,
				proto,
				reqPath,
				decision.RequestedModel,
				specialUngoverned,
				isCatalogList,
				modelAccessACL,
				decision.KeyDigest,
				decision.KeyID != "",
			) {
				cancelReq()
				if h.policyStore.hasRollbackFault() {
					writePolicyError(w, PolicyDecision{
						Allowed:    false,
						StatusCode: http.StatusServiceUnavailable,
						ErrorCode:  "durable_quota_state_unavailable",
						Message:    "durable quota state unavailable due to rollback detection",
						KeyID:      decision.KeyID,
						KeyDigest:  decision.KeyDigest,
						Revision:   decision.Revision,
					})
				} else {
					writePolicyError(w, PolicyDecision{
						Allowed:    false,
						StatusCode: http.StatusForbidden,
						ErrorCode:  "policy_revoked_in_flight",
						Message:    "request is no longer eligible under active governance policy",
						KeyID:      decision.KeyID,
						KeyDigest:  decision.KeyDigest,
						Revision:   decision.Revision,
					})
				}
				return
			}
		}
	}
	h.gateway.ServeHTTP(w, r)
}

type wsConnTracker struct {
	mu    sync.Mutex
	conns map[string]map[*wsTrackedConn]struct{}
}

func newWSConnTracker() *wsConnTracker {
	return &wsConnTracker{
		conns: make(map[string]map[*wsTrackedConn]struct{}),
	}
}

func (t *wsConnTracker) track(keyDigest string, requireKnown bool, conn net.Conn) net.Conn {
	if t == nil || keyDigest == "" || conn == nil {
		return conn
	}
	return t.trackWithMeta(keyDigest, requireKnown, "", "", "", false, nil, conn)
}

func (t *wsConnTracker) trackWithMeta(
	keyDigest string,
	requireKnown bool,
	clientIP string,
	protocol string,
	reqPath string,
	specialUngoverned bool,
	onClose func(),
	conn net.Conn,
) net.Conn {
	if t == nil || conn == nil {
		return conn
	}
	tracked := &wsTrackedConn{
		Conn:              conn,
		tracker:           t,
		keyDigest:         keyDigest,
		requireKnown:      requireKnown,
		clientIP:          clientIP,
		protocol:          protocol,
		reqPath:           reqPath,
		specialUngoverned: specialUngoverned,
		onClose:           onClose,
	}
	t.mu.Lock()
	set := t.conns[keyDigest]
	if set == nil {
		set = make(map[*wsTrackedConn]struct{})
		t.conns[keyDigest] = set
	}
	set[tracked] = struct{}{}
	t.mu.Unlock()
	return tracked
}

func (t *wsConnTracker) untrack(keyDigest string, conn *wsTrackedConn) {
	if t == nil || conn == nil {
		return
	}
	t.mu.Lock()
	if set := t.conns[keyDigest]; set != nil {
		delete(set, conn)
		if len(set) == 0 {
			delete(t.conns, keyDigest)
		}
	}
	t.mu.Unlock()
}

func (t *wsConnTracker) CloseByDigests(digests []string) {
	if t == nil || len(digests) == 0 {
		return
	}
	var toClose []net.Conn
	t.mu.Lock()
	for _, digest := range digests {
		if set := t.conns[digest]; set != nil {
			for conn := range set {
				toClose = append(toClose, conn)
			}
			delete(t.conns, digest)
		}
	}
	t.mu.Unlock()
	for _, conn := range toClose {
		_ = conn.Close()
	}
}

func (t *wsConnTracker) CloseInactive(isActive func(digest string, requireKnown bool) bool) {
	if t == nil || isActive == nil {
		return
	}
	t.CloseIneligible(func(_, _, _ string, _ bool, digest string, requireKnown bool) bool {
		return isActive(digest, requireKnown)
	})
}

func (t *wsConnTracker) CloseIneligible(isActive func(clientIP, protocol, reqPath string, specialUngoverned bool, digest string, requireKnown bool) bool) {
	if t == nil || isActive == nil {
		return
	}
	t.mu.Lock()
	snapshot := make([]*wsTrackedConn, 0, len(t.conns))
	for _, set := range t.conns {
		for conn := range set {
			snapshot = append(snapshot, conn)
		}
	}
	t.mu.Unlock()
	var toClose []*wsTrackedConn
	for _, conn := range snapshot {
		if !isActive(conn.clientIP, conn.protocol, conn.reqPath, conn.specialUngoverned, conn.keyDigest, conn.requireKnown) {
			toClose = append(toClose, conn)
		}
	}
	if len(toClose) == 0 {
		return
	}
	t.mu.Lock()
	for _, conn := range toClose {
		if set := t.conns[conn.keyDigest]; set != nil {
			delete(set, conn)
			if len(set) == 0 {
				delete(t.conns, conn.keyDigest)
			}
		}
	}
	t.mu.Unlock()
	for _, conn := range toClose {
		_ = conn.Close()
	}
}

func (t *wsConnTracker) CloseAll() {
	if t == nil {
		return
	}
	var toClose []net.Conn
	t.mu.Lock()
	for _, set := range t.conns {
		for conn := range set {
			toClose = append(toClose, conn)
		}
	}
	clear(t.conns)
	t.mu.Unlock()
	for _, conn := range toClose {
		_ = conn.Close()
	}
}

type activeTrackedRequest struct {
	cancel            context.CancelFunc
	keyDigest         string
	requireKnown      bool
	clientIP          string
	protocol          string
	reqPath           string
	requestedModel    string
	specialUngoverned bool
	isCatalogList     bool
	modelAccessACL    *compiledModelAccess
}

type activeRequestTracker struct {
	mu   sync.Mutex
	reqs map[*activeTrackedRequest]struct{}
}

func newActiveRequestTracker() *activeRequestTracker {
	return &activeRequestTracker{
		reqs: make(map[*activeTrackedRequest]struct{}),
	}
}

func (t *activeRequestTracker) track(req *activeTrackedRequest) {
	if t == nil || req == nil {
		return
	}
	t.mu.Lock()
	t.reqs[req] = struct{}{}
	t.mu.Unlock()
}

func (t *activeRequestTracker) untrack(req *activeTrackedRequest) {
	if t == nil || req == nil {
		return
	}
	t.mu.Lock()
	delete(t.reqs, req)
	t.mu.Unlock()
}

func (t *activeRequestTracker) CancelIneligible(
	isActive func(clientIP, protocol, reqPath, requestedModel string, specialUngoverned, isCatalogList bool, boundACL *compiledModelAccess, digest string, requireKnown bool) bool,
) {
	if t == nil || isActive == nil {
		return
	}
	t.mu.Lock()
	snapshot := make([]*activeTrackedRequest, 0, len(t.reqs))
	for req := range t.reqs {
		snapshot = append(snapshot, req)
	}
	t.mu.Unlock()
	var toCancel []*activeTrackedRequest
	for _, req := range snapshot {
		if !isActive(req.clientIP, req.protocol, req.reqPath, req.requestedModel, req.specialUngoverned, req.isCatalogList, req.modelAccessACL, req.keyDigest, req.requireKnown) {
			toCancel = append(toCancel, req)
		}
	}
	if len(toCancel) == 0 {
		return
	}
	t.mu.Lock()
	for _, req := range toCancel {
		delete(t.reqs, req)
	}
	t.mu.Unlock()
	for _, req := range toCancel {
		if req.cancel != nil {
			req.cancel()
		}
	}
}

func (t *activeRequestTracker) CancelAll() {
	if t == nil {
		return
	}
	t.mu.Lock()
	toCancel := make([]*activeTrackedRequest, 0, len(t.reqs))
	for req := range t.reqs {
		toCancel = append(toCancel, req)
	}
	clear(t.reqs)
	t.mu.Unlock()
	for _, req := range toCancel {
		if req.cancel != nil {
			req.cancel()
		}
	}
}

type wsTrackingResponseWriter struct {
	http.ResponseWriter
	tracker           *wsConnTracker
	policyStore       *PolicyStore
	admitter          *GatewayAdmitter
	keyDigest         string
	requireKnown      bool
	clientIP          string
	protocol          string
	reqPath           string
	specialUngoverned bool
	onClose           func()
	hijacked          atomic.Bool
}

func (w *wsTrackingResponseWriter) wasHijacked() bool {
	return w != nil && w.hijacked.Load()
}

func (w *wsTrackingResponseWriter) Flush() {
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (w *wsTrackingResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("response writer does not support hijacking")
	}
	conn, rw, err := hijacker.Hijack()
	if err != nil {
		return nil, nil, err
	}
	tracked := w.tracker.trackWithMeta(
		w.keyDigest,
		w.requireKnown,
		w.clientIP,
		w.protocol,
		w.reqPath,
		w.specialUngoverned,
		w.onClose,
		conn,
	)
	if w.admitter != nil && !w.admitter.IsCurrentlyAdmitted() {
		_ = tracked.Close()
		return nil, nil, errors.New("gateway admission withdrawn")
	}
	if w.policyStore != nil && !w.policyStore.IsTrackedWSConnActive(
		w.clientIP,
		w.protocol,
		w.reqPath,
		w.specialUngoverned,
		w.keyDigest,
		w.requireKnown,
	) {
		_ = tracked.Close()
		return nil, nil, errors.New("client WebSocket connection is no longer active")
	}
	w.hijacked.Store(true)
	return tracked, rw, nil
}

func (w *wsTrackingResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

type wsTrackedConn struct {
	net.Conn
	tracker           *wsConnTracker
	keyDigest         string
	requireKnown      bool
	clientIP          string
	protocol          string
	reqPath           string
	specialUngoverned bool
	onClose           func()
	closeOnce         sync.Once
}

func (c *wsTrackedConn) Close() error {
	var err error
	c.closeOnce.Do(func() {
		c.tracker.untrack(c.keyDigest, c)
		err = c.Conn.Close()
		if c.onClose != nil {
			c.onClose()
		}
	})
	return err
}

func (h *Handler) resolvePreFreshPosture(ctx context.Context) PreFreshPosture {
	if h.preFreshPosture != nil {
		return h.preFreshPosture(ctx)
	}
	if h.legacyGateway != nil && h.legacyGateway(ctx) {
		return PreFreshLegacyGateway
	}
	return PreFreshPendingClosed
}

func redirectToBootstrapUI(w http.ResponseWriter, r *http.Request) {
	setNoIndexHeader(w)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Location", FixedBootstrapUIPath)
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusSeeOther)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusSeeOther)
	_, _ = io.WriteString(w, `<a href="`+FixedBootstrapUIPath+`">See Other</a>.`+"\n")
}

func isPreCommitBrowserNavigation(r *http.Request) bool {
	if r == nil || r.URL == nil {
		return false
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	if r.Header.Get("Upgrade") != "" {
		return false
	}
	if mode := strings.TrimSpace(r.Header.Get("Sec-Fetch-Mode")); mode != "" && !strings.EqualFold(mode, "navigate") {
		return false
	}
	if dest := strings.TrimSpace(r.Header.Get("Sec-Fetch-Dest")); dest != "" && !strings.EqualFold(dest, "document") {
		return false
	}
	if !acceptPrefersHTML(r.Header) {
		return false
	}
	return !gatewayDataPlaneCandidate(r)
}

func (h *Handler) handleLegacyEntry(w http.ResponseWriter, r *http.Request) bool {
	if h.fresh == nil || !isLegacyEntryCandidate(r) {
		return false
	}
	if h.fresh.Active() {
		state := h.fresh.State()
		w.Header().Set("Cache-Control", "no-store")
		if !state.Committed && isPreCommitEntryPath(r) && isPreCommitBrowserNavigation(r) {
			if h.resolvePreFreshPosture(r.Context()) == PreFreshBootstrap {
				redirectToBootstrapUI(w, r)
				return true
			}
			setNoIndexHeader(w)
			http.Error(w, "gateway pending configuration", http.StatusServiceUnavailable)
			return true
		}
		setNoIndexHeader(w)
		http.NotFound(w, r)
		return true
	}
	posture := h.resolvePreFreshPosture(r.Context())
	if posture == PreFreshLegacyGateway {
		return false
	}
	w.Header().Set("Cache-Control", "no-store")
	if isPreCommitEntryPath(r) && isPreCommitBrowserNavigation(r) {
		if posture == PreFreshBootstrap {
			redirectToBootstrapUI(w, r)
			return true
		}
		setNoIndexHeader(w)
		http.Error(w, "gateway pending configuration", http.StatusServiceUnavailable)
		return true
	}
	setNoIndexHeader(w)
	http.NotFound(w, r)
	return true
}

func isPreCommitEntryPath(r *http.Request) bool {
	if r == nil || r.URL == nil {
		return false
	}
	pathValue := r.URL.Path
	if pathValue == "" {
		pathValue = "/"
	}
	if pathValue != "/" && pathValue != "/management.html" {
		return false
	}
	escaped := r.URL.EscapedPath()
	if escaped == "" {
		escaped = "/"
	}
	if escaped != pathValue {
		return false
	}
	if r.RequestURI != "" {
		rawTarget := strings.SplitN(r.RequestURI, "?", 2)[0]
		if rawTarget != pathValue {
			return false
		}
	}
	return true
}

func isLegacyEntryCandidate(r *http.Request) bool {
	if r == nil || r.URL == nil {
		return false
	}
	pathValue := r.URL.Path
	if pathValue == "" {
		pathValue = "/"
	}
	for _, raw := range [4]string{pathValue, r.URL.RawPath, r.URL.EscapedPath(), r.RequestURI} {
		if raw == "" {
			continue
		}
		if index := strings.IndexByte(raw, '?'); index >= 0 {
			raw = raw[:index]
		}
		if raw == "" {
			continue
		}
		for _, candidate := range routeCandidates(raw) {
			if candidate == "/" || candidate == "/management.html" {
				return true
			}
		}
	}
	return false
}

func gatewayDataPlaneCandidate(r *http.Request) bool {
	pathValue := r.URL.Path
	if pathValue == "" {
		pathValue = "/"
	}
	for _, raw := range [4]string{pathValue, r.URL.RawPath, r.URL.EscapedPath(), r.RequestURI} {
		if raw == "" {
			continue
		}
		if index := strings.IndexByte(raw, '?'); index >= 0 {
			raw = raw[:index]
		}
		for _, candidate := range routeCandidates(raw) {
			for _, prefix := range [8]string{"/models", "/v0", "/v1", "/v1beta", "/v8", "/openai/v1", "/backend-api/codex", "/api/provider"} {
				if candidate == prefix || strings.HasPrefix(candidate, prefix+"/") {
					return true
				}
			}
		}
	}
	return false
}

func acceptPrefersHTML(header http.Header) bool {
	htmlQ := -1
	htmlPos := -1
	maxOtherQ := -1
	wildcardAllQ := -1
	wildcardAppQ := -1
	wildcardTextQ := -1
	jsonSeen, jsonQ := false, -1
	plainSeen, plainQ := false, -1
	sseSeen, sseQ := false, -1
	maxSpecificOtherQ := -1
	maxSpecificOtherPos := -1
	pos := 0

	for _, raw := range header.Values("Accept") {
		ok := forEachAcceptRange(raw, func(item string) {
			mediaType, params, err := mime.ParseMediaType(item)
			if err != nil {
				pos++
				return
			}
			q, valid := acceptWeight(params)
			if !valid {
				pos++
				return
			}
			switch mediaType {
			case "text/html", "application/xhtml+xml":
				if q > htmlQ {
					htmlQ = q
					htmlPos = pos
				}
			default:
				if q > maxOtherQ {
					maxOtherQ = q
				}
				switch mediaType {
				case "*/*":
					if q > wildcardAllQ {
						wildcardAllQ = q
					}
				case "application/*":
					if q > wildcardAppQ {
						wildcardAppQ = q
					}
				case "text/*":
					if q > wildcardTextQ {
						wildcardTextQ = q
					}
				case "application/json":
					jsonSeen = true
					if q > jsonQ {
						jsonQ = q
					}
				case "text/plain":
					plainSeen = true
					if q > plainQ {
						plainQ = q
					}
				case "text/event-stream":
					sseSeen = true
					if q > sseQ {
						sseQ = q
					}
				}
				if mediaType != "*/*" && !strings.HasSuffix(mediaType, "/*") {
					if q > maxSpecificOtherQ {
						maxSpecificOtherQ = q
						maxSpecificOtherPos = pos
					}
				}
			}
			pos++
		})
		if !ok {
			return false
		}
	}
	if htmlQ <= 0 || maxOtherQ > htmlQ {
		return false
	}
	if effectiveCompetingWeight(jsonSeen, jsonQ, wildcardAppQ, wildcardAllQ) >= htmlQ ||
		effectiveCompetingWeight(plainSeen, plainQ, wildcardTextQ, wildcardAllQ) >= htmlQ ||
		effectiveCompetingWeight(sseSeen, sseQ, wildcardTextQ, wildcardAllQ) >= htmlQ {
		return false
	}
	if maxSpecificOtherQ == htmlQ && maxSpecificOtherPos < htmlPos {
		return false
	}
	return true
}

func effectiveCompetingWeight(seen bool, explicitQ, typeWildcardQ, allWildcardQ int) int {
	if seen {
		return explicitQ
	}
	if typeWildcardQ >= 0 {
		return typeWildcardQ
	}
	return allWildcardQ
}

func forEachAcceptRange(raw string, fn func(string)) bool {
	start := 0
	inQuotes := false
	escaped := false
	for i := range len(raw) {
		c := raw[i]
		if escaped {
			escaped = false
			continue
		}
		if inQuotes {
			if c == '\\' {
				escaped = true
			} else if c == '"' {
				inQuotes = false
			}
			continue
		}
		switch c {
		case '"':
			inQuotes = true
		case ',':
			if item := strings.TrimSpace(raw[start:i]); item != "" {
				fn(item)
			}
			start = i + 1
		}
	}
	if inQuotes {
		return false
	}
	if item := strings.TrimSpace(raw[start:]); item != "" {
		fn(item)
	}
	return true
}

func acceptWeight(params map[string]string) (int, bool) {
	raw, ok := params["q"]
	if !ok {
		return 1000, true
	}
	if len(raw) == 0 || len(raw) > 5 {
		return 0, false
	}
	if raw == "1" || raw == "1." || raw == "1.0" || raw == "1.00" || raw == "1.000" {
		return 1000, true
	}
	if raw[0] != '0' {
		return 0, false
	}
	if len(raw) == 1 || raw == "0." {
		return 0, true
	}
	if raw[1] != '.' {
		return 0, false
	}
	q, scale := 0, 100
	for i := 2; i < len(raw); i++ {
		if raw[i] < '0' || raw[i] > '9' {
			return 0, false
		}
		q += int(raw[i]-'0') * scale
		scale /= 10
	}
	return q, true
}

func newReverseProxy(target *url.URL, logger *log.Logger, stripCookies bool) *httputil.ReverseProxy {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DialContext = (&net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}).DialContext
	transport.ForceAttemptHTTP2 = true
	transport.MaxIdleConns = 100
	transport.MaxIdleConnsPerHost = 100
	transport.IdleConnTimeout = 90 * time.Second
	transport.ExpectContinueTimeout = time.Second
	if stripCookies {
		transport.DisableCompression = true
	}

	proxy := &httputil.ReverseProxy{
		Rewrite: func(request *httputil.ProxyRequest) {
			outerPlainHTTP := request.In.TLS == nil && outerForwardingConsistentWithPlainHTTP(request.In.Header, request.In.Host)
			clearForwardingHeaders(request.Out.Header)
			if stripCookies {
				// Strip browser cookies on the Ingress -> CPA gateway leg across
				// ordinary, streaming, and protocol-upgrade requests while keeping
				// cookies intact on the Ingress -> Manager leg.
				request.Out.Header.Del("Cookie")
				request.Out.Header.Del("Cookie2")
				if modelListFilterFromContext(request.In.Context()) != nil {
					request.Out.Header.Del("Accept-Encoding")
				}
			} else {
				preserveManagerEntityHeaders(request.In.Header, request.Out.Header)
				// Manager routes never upgrade protocols or carry hop-by-hop
				// trailer/expect directives.
				for _, name := range []string{"Upgrade", "Connection", "Te", "Trailer", "Expect"} {
					deleteHeaderCaseInsensitive(request.Out.Header, name)
				}
				request.Out.Trailer = nil
			}
			request.SetURL(target)
			if stripCookies {
				if validatedKey := validatedClientKeyFromContext(request.In.Context()); validatedKey != "" {
					deleteHeaderCaseInsensitive(request.Out.Header, "Authorization")
					deleteHeaderCaseInsensitive(request.Out.Header, "X-Api-Key")
					deleteHeaderCaseInsensitive(request.Out.Header, "X-Goog-Api-Key")
					request.Out.Header.Set("Authorization", "Bearer "+validatedKey)
					if request.Out.URL != nil && request.Out.URL.RawQuery != "" {
						request.Out.URL.RawQuery = stripCredentialQueryParams(request.Out.URL.RawQuery)
					}
				}
			}
			request.Out.Host = request.In.Host
			request.SetXForwarded()
			if !stripCookies && !outerPlainHTTP {
				request.Out.Header.Set("X-Url-Scheme", "https")
			}
		},
		Transport:     transport,
		FlushInterval: -1,
		BufferPool:    &bufferPool{},
		ErrorLog:      logger,
		// Tier 2 streaming body limit guard: if boundedBodyReader already observed
		// MaxBytesError before upstream response headers are accepted/committed,
		// discard the upstream response so ErrorHandler returns 413
		// request_body_too_large. If upstream response headers are committed before
		// > limit bytes are read, that response is forwarded unchanged per the
		// documented Tier 2 response-header commit boundary.
		ModifyResponse: func(res *http.Response) error {
			if !stripCookies {
				if res == nil || res.StatusCode < http.StatusOK {
					return errors.New("upstream returned unexpected informational status")
				}
				deleteHeaderCaseInsensitive(res.Header, "X-CPAMP-Route-Owner")
				deleteHeaderCaseInsensitive(res.Header, robotsTagHeader)
				res.Header.Set(robotsTagHeader, noIndexRobotsTag)
				deleteHeaderCaseInsensitive(res.Header, "Trailer")
				res.Trailer = nil
				if res.Body != nil {
					res.Body = &trailerClearingBody{
						ReadCloser: res.Body,
						res:        res,
					}
				}
				return nil
			}
			if res != nil && res.Request != nil {
				if res.StatusCode == http.StatusSwitchingProtocols && !isTrueWebSocketUpgrade(res.Request) {
					if res.Body != nil {
						_ = res.Body.Close()
					}
					return errors.New("unexpected 101 switching protocols for non-upgrade request")
				}
				if state := requestBodyLimitStateFromContext(res.Request.Context()); state != nil && state.exceeded.Load() {
					if res.Body != nil {
						_ = res.Body.Close()
					}
					return &http.MaxBytesError{Limit: state.limit}
				}
				if filter := modelListFilterFromContext(res.Request.Context()); filter != nil && res.StatusCode == http.StatusOK {
					if err := filter.filterResponse(res); err != nil {
						if res.Body != nil {
							_ = res.Body.Close()
						}
						return err
					}
				}
			}
			if res != nil {
				deleteHeaderCaseInsensitive(res.Header, "X-CPAMP-Route-Owner")
				deleteHeaderCaseInsensitive(res.Header, robotsTagHeader)
				if res.StatusCode != http.StatusSwitchingProtocols {
					res.Header.Set(robotsTagHeader, noIndexRobotsTag)
				}
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, req *http.Request, err error) {
			if state := requestBodyLimitStateFromContext(req.Context()); state != nil && state.isExceeded(err) {
				state.recordRejectionOnce()
				w.Header().Set("Connection", "close")
				writePolicyError(w, state.decision)
				return
			}
			if errors.Is(err, errModelListFilterFailed) {
				logger.Printf("upstream model list filtering failed: %v", err)
				writePolicyError(w, PolicyDecision{
					StatusCode: http.StatusBadGateway,
					ErrorCode:  "model_list_filter_failed",
					Message:    "upstream model list response could not be safely filtered",
				})
				return
			}
			logger.Printf("upstream request failed: %v", err)
			setNoIndexHeader(w)
			http.Error(w, "upstream unavailable", http.StatusBadGateway)
		},
	}
	return proxy
}

func clearForwardingHeaders(header http.Header) {
	for name := range header {
		if strings.HasPrefix(strings.ToLower(name), "x-forwarded-") {
			header.Del(name)
		}
	}
	header.Del("Forwarded")
	header.Del("X-Real-IP")
	header.Del("X-Url-Scheme")
	header.Del("Front-End-Https")
}

type bufferPool struct {
	pool sync.Pool
}

func (p *bufferPool) Get() []byte {
	if value := p.pool.Get(); value != nil {
		return value.(*[proxyBufferSize]byte)[:]
	}
	return make([]byte, proxyBufferSize)
}

func (p *bufferPool) Put(buffer []byte) {
	if cap(buffer) < proxyBufferSize {
		return
	}
	p.pool.Put((*[proxyBufferSize]byte)(buffer[:proxyBufferSize]))
}

func deleteHeaderCaseInsensitive(header http.Header, name string) {
	if header == nil {
		return
	}
	header.Del(name)
	for k := range header {
		if strings.EqualFold(k, name) {
			delete(header, k)
		}
	}
}

func preserveManagerEntityHeaders(inHeader, outHeader http.Header) {
	if inHeader == nil || outHeader == nil {
		return
	}
	for _, canonical := range []string{"Content-Encoding", "Content-Type"} {
		var vals []string
		for k, v := range inHeader {
			if strings.EqualFold(k, canonical) {
				vals = append(vals, v...)
			}
		}
		deleteHeaderCaseInsensitive(outHeader, canonical)
		if len(vals) > 0 {
			outHeader[canonical] = vals
		}
	}
	if headerNominatedByConnection(inHeader, "Content-Encoding") {
		outHeader.Set("Content-Encoding", "connection-nominated")
	}
}

func headerNominatedByConnection(header http.Header, target string) bool {
	for k, vals := range header {
		if !strings.EqualFold(k, "Connection") {
			continue
		}
		for _, raw := range vals {
			for _, part := range strings.Split(raw, ",") {
				if strings.EqualFold(strings.TrimSpace(part), target) {
					return true
				}
			}
		}
	}
	return false
}

type trailerClearingBody struct {
	io.ReadCloser
	res *http.Response
}

func (b *trailerClearingBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && b.res != nil {
		b.res.Trailer = nil
	}
	return n, err
}

func (b *trailerClearingBody) Close() error {
	err := b.ReadCloser.Close()
	if b.res != nil {
		b.res.Trailer = nil
	}
	return err
}

type noInformationalResponseWriter struct {
	dst       http.ResponseWriter
	staged    http.Header
	committed bool
}

func newNoInformationalResponseWriter(dst http.ResponseWriter) *noInformationalResponseWriter {
	return &noInformationalResponseWriter{
		dst:    dst,
		staged: make(http.Header),
	}
}

func (w *noInformationalResponseWriter) Header() http.Header {
	if w.committed {
		return w.dst.Header()
	}
	return w.staged
}

func (w *noInformationalResponseWriter) WriteHeader(code int) {
	if w.committed {
		return
	}
	if code >= 100 && code < 200 {
		clear(w.staged)
		return
	}
	mergeStagedResponseHeaders(w.dst.Header(), w.staged)
	w.committed = true
	w.dst.WriteHeader(code)
}

func (w *noInformationalResponseWriter) Write(p []byte) (int, error) {
	if !w.committed {
		w.WriteHeader(http.StatusOK)
	}
	return w.dst.Write(p)
}

func (w *noInformationalResponseWriter) Flush() {
	if !w.committed {
		w.WriteHeader(http.StatusOK)
	}
	_ = http.NewResponseController(w.dst).Flush()
}

func (w *noInformationalResponseWriter) SetReadDeadline(deadline time.Time) error {
	return http.NewResponseController(w.dst).SetReadDeadline(deadline)
}

func (w *noInformationalResponseWriter) SetWriteDeadline(deadline time.Time) error {
	return http.NewResponseController(w.dst).SetWriteDeadline(deadline)
}

func (w *noInformationalResponseWriter) EnableFullDuplex() error {
	return http.NewResponseController(w.dst).EnableFullDuplex()
}

type validatedClientKeyContextKey struct{}

func withValidatedClientKey(r *http.Request, key string) *http.Request {
	if r == nil || key == "" {
		return r
	}
	return r.WithContext(context.WithValue(r.Context(), validatedClientKeyContextKey{}, key))
}

func validatedClientKeyFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(validatedClientKeyContextKey{}).(string)
	return v
}

func stripCredentialQueryParams(rawQuery string) string {
	if rawQuery == "" {
		return ""
	}
	parts := strings.Split(rawQuery, "&")
	kept := make([]string, 0, len(parts))
	for _, seg := range parts {
		if seg == "" {
			continue
		}
		k := seg
		if idx := strings.IndexByte(seg, '='); idx >= 0 {
			k = seg[:idx]
		}
		if k == "key" || k == "auth_token" {
			continue
		}
		if dec, err := url.QueryUnescape(k); err == nil && (dec == "key" || dec == "auth_token") {
			continue
		}
		kept = append(kept, seg)
	}
	return strings.Join(kept, "&")
}

func mergeStagedResponseHeaders(dst, staged http.Header) {
	if dst == nil || len(staged) == 0 {
		return
	}
	seenVary := make(map[string]struct{})
	for _, raw := range dst.Values("Vary") {
		for _, part := range strings.Split(raw, ",") {
			token := strings.ToLower(strings.TrimSpace(part))
			if token != "" {
				seenVary[token] = struct{}{}
			}
		}
	}
	for k, vals := range staged {
		if strings.EqualFold(k, "Vary") {
			for _, raw := range vals {
				var kept []string
				for _, part := range strings.Split(raw, ",") {
					trimmed := strings.TrimSpace(part)
					if trimmed == "" {
						continue
					}
					lower := strings.ToLower(trimmed)
					if _, exists := seenVary[lower]; exists {
						continue
					}
					seenVary[lower] = struct{}{}
					kept = append(kept, trimmed)
				}
				if len(kept) > 0 {
					dst.Add("Vary", strings.Join(kept, ", "))
				}
			}
			continue
		}
		dst[k] = append([]string(nil), vals...)
	}
}
