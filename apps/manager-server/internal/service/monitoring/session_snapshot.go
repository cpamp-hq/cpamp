package monitoring

import (
	"crypto/rand"
	"encoding/base64"
	"maps"
	"slices"
	"sync"
	"time"
	"weak"

	usageeventrepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/usageevent"
)
const (
	sessionSectionTree        = "tree"
	sessionSectionTimeline    = "timeline"
	sessionSectionComposition = "composition"
	sessionSectionRequests    = "requests"
	sessionSectionList        = "list"

	sessionScopeWindow        = "window"
	sessionScopeFullRetention = "full_retention"

	sessionSnapshotTTL      = 5 * time.Minute
	maxSessionSnapshots     = 8
	maxSessionSnapshotBytes = 64 << 20
	maxSessionCacheBytes    = 128 << 20
	maxSessionCacheEvents   = 200_000
	sessionTokenLength      = 24 // 18 random bytes, unpadded base64url
)

var (
	sessionSnapshots        = sessionSnapshotCache{snapshots: make(map[string]*sessionSnapshot)}
	sessionBuildSlots       = make(chan struct{}, 2)
	sessionReconcileMu      sync.Mutex
	sessionReconcileSecrets = make(map[weak.Pointer[Service]][32]byte)
)

type sessionRootDetail struct {
	nodes       []AnalyticsSessionNode
	timeline    []AnalyticsSessionTimelineRow
	bucketMS    int64
	composition []AnalyticsSessionCompositionRow
	requests    []AnalyticsSessionRequestRow
}

type sessionFullRootEntry struct {
	row      AnalyticsSessionRow
	detail   sessionRootDetail
	window   AnalyticsSessionWindow
	coverage AnalyticsSessionCoverage
	bytes    int
	events   int
}

type sessionGeneration struct {
	retentionGen int64
	pricingGen   int64
}

type sessionFullLookup struct {
	snapshotID   string
	rootIndex    int
	rootIdentity usageeventrepo.SessionIdentity
	watermark    int64
	generation   sessionGeneration
	windowToMS   int64
	loc          *time.Location
	rowRef       string
	reconcileKey string
	label        string
	redactions   *sessionRedactionMatcher
}

type sessionCursorPosition struct {
	section   string
	scopeMode string
	root      int
	offset    int
}

type sessionSnapshot struct {
	id             string
	result         AnalyticsSessionsResponse
	roots          map[string]int
	rootIdentities []usageeventrepo.SessionIdentity
	details        []sessionRootDetail
	fullRetention  map[int]*sessionFullRootEntry
	redactions     *sessionRedactionMatcher
	watermark      int64
	generation     sessionGeneration
	loc            *time.Location
	bytes          int
	events         int
	// All fields below are protected by the process cache mutex. Service owns
	// one manager database scope; equal IDs/tickets cannot cross that boundary.
	owner     *Service
	listLimit int
	expiresAt time.Time
	timer     *time.Timer
	cursors   map[string]sessionCursorPosition
	tickets   map[sessionCursorPosition]string
}

type sessionSnapshotCache struct {
	mu        sync.Mutex
	snapshots map[string]*sessionSnapshot
	bytes     int
	events    int
}

func newSessionToken() string {
	var random [18]byte
	rand.Read(random[:])
	return base64.RawURLEncoding.EncodeToString(random[:])
}

// The secret outlives individual snapshots without extending the service's
// lifetime. A new service, even on the same store, gets a separate scope.
func sessionReconcileSecret(owner *Service) [32]byte {
	sessionReconcileMu.Lock()
	defer sessionReconcileMu.Unlock()
	key := weak.Make(owner)
	if secret, ok := sessionReconcileSecrets[key]; ok {
		return secret
	}
	for existing := range sessionReconcileSecrets {
		if existing.Value() == nil {
			delete(sessionReconcileSecrets, existing)
		}
	}
	var secret [32]byte
	rand.Read(secret[:])
	sessionReconcileSecrets[key] = secret
	return secret
}

func splitSessionToken(token string) (string, bool) {
	if len(token) != 2*sessionTokenLength+1 || token[sessionTokenLength] != '.' {
		return "", false
	}
	return token[:sessionTokenLength], true
}

func (c *sessionSnapshotCache) publish(owner *Service, s *sessionSnapshot, limit, page int, selectedKey *string) (*AnalyticsSessionsResponse, error) {
	if s.bytes > maxSessionSnapshotBytes || s.events > maxSessionCacheEvents {
		return nil, ErrSessionQueryBudget
	}
	s.listLimit = limit
	if len(s.result.Rows) == 0 {
		s.result.GeneratedAtMS = time.Now().UnixMilli()
		return s.listPage(page), nil
	}
	// Reconcile only against the new filtered roots, independently of the
	// requested page. Neither the old snapshot nor its detail ref is needed.
	var selected *AnalyticsSessionRow
	if selectedKey != nil && *selectedKey != "" {
		for i := range s.result.Rows {
			if s.result.Rows[i].ReconcileKey == *selectedKey {
				selected = new(cloneSessionRow(s.result.Rows[i]))
				break
			}
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	for id, candidate := range c.snapshots {
		if !now.Before(candidate.expiresAt) {
			c.evict(id)
		}
	}
	for len(c.snapshots) >= maxSessionSnapshots || c.bytes+s.bytes > maxSessionCacheBytes || c.events+s.events > maxSessionCacheEvents {
		var oldest *sessionSnapshot
		for _, candidate := range c.snapshots {
			if oldest == nil || candidate.expiresAt.Before(oldest.expiresAt) {
				oldest = candidate
			}
		}
		c.evict(oldest.id)
	}
	s.owner = owner
	s.result.GeneratedAtMS = now.UnixMilli()
	s.expiresAt = now.Add(sessionSnapshotTTL)
	s.cursors = make(map[string]sessionCursorPosition)
	s.tickets = make(map[sessionCursorPosition]string)
	s.fullRetention = make(map[int]*sessionFullRootEntry)
	c.snapshots[s.id] = s
	c.bytes += s.bytes
	c.events += s.events
	// Do not wait for another user's request to release expired evidence.
	id := s.id
	s.timer = time.AfterFunc(sessionSnapshotTTL, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if candidate := c.snapshots[id]; candidate == s {
			c.evict(id)
		}
	})
	result := s.listPage(page)
	result.SelectedSession = selected
	return result, nil
}

func (c *sessionSnapshotCache) evict(id string) {
	s := c.snapshots[id]
	if s == nil {
		return
	}
	if s.timer != nil {
		s.timer.Stop()
	}
	delete(c.snapshots, id)
	c.bytes -= s.bytes
	c.events -= s.events
}

func (c *sessionSnapshotCache) authorizedSnapshot(owner *Service, token string) *sessionSnapshot {
	id, ok := splitSessionToken(token)
	if !ok {
		return nil
	}
	s := c.snapshots[id]
	if s == nil || s.owner != owner {
		return nil
	}
	if !time.Now().Before(s.expiresAt) {
		c.evict(id)
		return nil
	}
	return s
}

func (c *sessionSnapshotCache) listPage(owner *Service, cursor string, limit *int) (*AnalyticsSessionsResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.authorizedSnapshot(owner, cursor)
	if s == nil {
		return nil, ErrSessionExpired
	}
	position, found := s.cursors[cursor]
	if !found || position.section != sessionSectionList {
		return nil, ErrSessionExpired
	}
	// The same page boundaries must work in either direction. An omitted
	// limit inherits the snapshot size; changing it requires a new snapshot.
	if limit != nil && *limit != s.listLimit {
		return nil, ErrSessionRequest
	}
	return s.listPage(position.offset/s.listLimit + 1), nil
}

func (s *sessionSnapshot) listPage(page int) *AnalyticsSessionsResponse {
	// Clamp before computing an offset, even for the largest requested page.
	total, limit := len(s.result.Rows), s.listLimit
	page = min(page, max(1, (total+limit-1)/limit))
	offset := (page - 1) * limit
	result := s.result
	result.Page = page
	end := min(offset+limit, total)
	result.Rows = make([]AnalyticsSessionRow, 0, end-offset)
	for _, row := range s.result.Rows[offset:end] {
		result.Rows = append(result.Rows, cloneSessionRow(row))
	}
	copySessionSummary(&result.Summary)
	result.NextCursor = s.nextCursor(sessionSectionList, sessionScopeWindow, 0, end, total)
	if page > 1 {
		result.PreviousCursor = s.nextCursor(sessionSectionList, sessionScopeWindow, 0, offset-limit, total)
	}
	return &result
}

func (c *sessionSnapshotCache) detailPage(owner *Service, req AnalyticsSessionDetailRequest, scopeMode string, limit int) (*AnalyticsSessionDetailResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.authorizedSnapshot(owner, req.SessionRef)
	if s == nil {
		return nil, ErrSessionExpired
	}
	root, found := s.roots[req.SessionRef]
	if !found {
		return nil, ErrSessionExpired
	}
	offset, err := s.resolveDetailOffset(req.Cursor, req.Section, scopeMode, root)
	if err != nil {
		return nil, err
	}
	window := s.result.Window
	coverage := s.result.Coverage
	return s.buildDetailResponse(req.Section, scopeMode, root, offset, limit, s.result.Rows[root], s.details[root], &window, &coverage), nil
}

func (c *sessionSnapshotCache) evictSnapshot(owner *Service, snapshotID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if s := c.snapshots[snapshotID]; s != nil && s.owner == owner {
		c.evict(snapshotID)
	}
}

func (c *sessionSnapshotCache) lookupFull(owner *Service, req AnalyticsSessionDetailRequest) (sessionFullLookup, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.authorizedSnapshot(owner, req.SessionRef)
	if s == nil {
		return sessionFullLookup{}, false, ErrSessionExpired
	}
	root, found := s.roots[req.SessionRef]
	if !found || root < 0 || root >= len(s.rootIdentities) {
		return sessionFullLookup{}, false, ErrSessionExpired
	}
	if _, err := s.resolveDetailOffset(req.Cursor, req.Section, sessionScopeFullRetention, root); err != nil {
		return sessionFullLookup{}, false, err
	}
	row := s.result.Rows[root]
	lookup := sessionFullLookup{
		snapshotID:   s.id,
		rootIndex:    root,
		rootIdentity: s.rootIdentities[root],
		watermark:    s.watermark,
		generation:   s.generation,
		windowToMS:   s.result.Window.ToMS,
		loc:          s.loc,
		rowRef:       row.Ref,
		reconcileKey: row.ReconcileKey,
		label:        row.Label,
		redactions:   s.redactions,
	}
	return lookup, s.fullRetention[root] != nil, nil
}

func (c *sessionSnapshotCache) cachedFullPage(owner *Service, req AnalyticsSessionDetailRequest, root int, limit int) (*AnalyticsSessionDetailResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.authorizedSnapshot(owner, req.SessionRef)
	if s == nil {
		return nil, ErrSessionExpired
	}
	resolvedRoot, found := s.roots[req.SessionRef]
	if !found || resolvedRoot != root {
		return nil, ErrSessionExpired
	}
	offset, err := s.resolveDetailOffset(req.Cursor, req.Section, sessionScopeFullRetention, root)
	if err != nil {
		return nil, err
	}
	cached := s.fullRetention[root]
	if cached == nil {
		return nil, ErrSessionExpired
	}
	window := cached.window
	coverage := cached.coverage
	return s.buildDetailResponse(req.Section, sessionScopeFullRetention, root, offset, limit, cached.row, cached.detail, &window, &coverage), nil
}

func (c *sessionSnapshotCache) storeFullRetentionAndPage(
	owner *Service,
	req AnalyticsSessionDetailRequest,
	root int,
	entry *sessionFullRootEntry,
	limit int,
) (*AnalyticsSessionDetailResponse, error) {
	if entry.bytes > maxSessionSnapshotBytes || entry.events > maxSessionCacheEvents {
		return nil, ErrSessionQueryBudget
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.authorizedSnapshot(owner, req.SessionRef)
	if s == nil {
		return nil, ErrSessionExpired
	}
	resolvedRoot, found := s.roots[req.SessionRef]
	if !found || resolvedRoot != root {
		return nil, ErrSessionExpired
	}
	offset, err := s.resolveDetailOffset(req.Cursor, req.Section, sessionScopeFullRetention, root)
	if err != nil {
		return nil, err
	}
	if existing := s.fullRetention[root]; existing != nil {
		window := existing.window
		coverage := existing.coverage
		return s.buildDetailResponse(req.Section, sessionScopeFullRetention, root, offset, limit, existing.row, existing.detail, &window, &coverage), nil
	}
	if s.bytes+entry.bytes > maxSessionSnapshotBytes || s.events+entry.events > maxSessionCacheEvents {
		return nil, ErrSessionQueryBudget
	}
	for (c.bytes+entry.bytes > maxSessionCacheBytes || c.events+entry.events > maxSessionCacheEvents) && len(c.snapshots) > 1 {
		var oldest *sessionSnapshot
		for _, candidate := range c.snapshots {
			if candidate == s {
				continue
			}
			if oldest == nil || candidate.expiresAt.Before(oldest.expiresAt) {
				oldest = candidate
			}
		}
		if oldest == nil {
			break
		}
		c.evict(oldest.id)
	}
	if c.bytes+entry.bytes > maxSessionCacheBytes || c.events+entry.events > maxSessionCacheEvents {
		return nil, ErrSessionQueryBudget
	}
	s.fullRetention[root] = entry
	s.bytes += entry.bytes
	s.events += entry.events
	c.bytes += entry.bytes
	c.events += entry.events
	window := entry.window
	coverage := entry.coverage
	return s.buildDetailResponse(req.Section, sessionScopeFullRetention, root, offset, limit, entry.row, entry.detail, &window, &coverage), nil
}

func (s *sessionSnapshot) resolveDetailOffset(cursor *string, section, scopeMode string, root int) (int, error) {
	if cursor == nil {
		return 0, nil
	}
	if len(*cursor) != 2*sessionTokenLength+1 {
		return 0, ErrSessionExpired
	}
	position, found := s.cursors[*cursor]
	if !found || position.root != root || position.section != section || position.scopeMode != scopeMode {
		return 0, ErrSessionExpired
	}
	return position.offset, nil
}

func (s *sessionSnapshot) buildDetailResponse(
	section string,
	scopeMode string,
	root int,
	offset int,
	limit int,
	row AnalyticsSessionRow,
	detail sessionRootDetail,
	window *AnalyticsSessionWindow,
	coverage *AnalyticsSessionCoverage,
) *AnalyticsSessionDetailResponse {
	var windowCopy *AnalyticsSessionWindow
	if window != nil {
		w := *window
		windowCopy = &w
	}
	var coverageCopy *AnalyticsSessionCoverage
	if coverage != nil {
		cv := *coverage
		cv.RetentionStartMS = cloneSessionPointer(coverage.RetentionStartMS)
		coverageCopy = &cv
	}
	result := &AnalyticsSessionDetailResponse{
		Session: cloneSessionRow(row), Section: section, ScopeMode: scopeMode,
		Window: windowCopy, Coverage: coverageCopy,
		Nodes: []AnalyticsSessionNode{}, Timeline: []AnalyticsSessionTimelineRow{},
		Composition: []AnalyticsSessionCompositionRow{}, Requests: []AnalyticsSessionRequestRow{},
	}
	var end, total int
	switch section {
	case sessionSectionTree:
		total = len(detail.nodes)
		end = min(offset+limit, total)
		for _, node := range detail.nodes[offset:end] {
			node.ParentRef = cloneSessionPointer(node.ParentRef)
			node.Anomalies = slices.Clone(node.Anomalies)
			copySessionMetrics(&node.Own)
			copySessionMetrics(&node.Inclusive)
			result.Nodes = append(result.Nodes, node)
		}
	case sessionSectionTimeline:
		result.TimelineBucketMS = new(detail.bucketMS)
		total = len(detail.timeline)
		end = min(offset+limit, total)
		for _, point := range detail.timeline[offset:end] {
			copySessionMetrics(&point.Metrics)
			result.Timeline = append(result.Timeline, point)
		}
	case sessionSectionComposition:
		total = len(detail.composition)
		end = min(offset+limit, total)
		for _, item := range detail.composition[offset:end] {
			copySessionMetrics(&item.Metrics)
			result.Composition = append(result.Composition, item)
		}
	case sessionSectionRequests:
		total = len(detail.requests)
		end = min(offset+limit, total)
		for _, item := range detail.requests[offset:end] {
			item.CostUSD = cloneSessionPointer(item.CostUSD)
			item.CacheHitRate = cloneSessionPointer(item.CacheHitRate)
			result.Requests = append(result.Requests, item)
		}
	}
	result.Total = total
	result.NextCursor = s.nextCursor(section, scopeMode, root, end, total)
	return result
}

func (s *sessionSnapshot) nextCursor(section, scopeMode string, root, offset, total int) *string {
	if offset >= total {
		return nil
	}
	position := sessionCursorPosition{section: section, scopeMode: scopeMode, root: root, offset: offset}
	if existing := s.tickets[position]; existing != "" {
		return &existing
	}
	ticket := s.id + "." + newSessionToken()
	s.cursors[ticket] = position
	s.tickets[position] = ticket
	return &ticket
}

func cloneSessionRow(row AnalyticsSessionRow) AnalyticsSessionRow {
	row.ClientCategories = slices.Clone(row.ClientCategories)
	row.Models = slices.Clone(row.Models)
	row.Anomalies = slices.Clone(row.Anomalies)
	copySessionMetrics(&row.Own)
	copySessionMetrics(&row.Inclusive)
	return row
}

func copySessionSummary(summary *AnalyticsSessionSummary) {
	summary.Anomalies = maps.Clone(summary.Anomalies)
	copySessionMetrics(&summary.RootMetrics)
	copySessionMetrics(&summary.ChildMetrics)
}

func copySessionMetrics(metrics *SessionMetrics) {
	metrics.CostUSD = cloneSessionPointer(metrics.CostUSD)
	metrics.CacheHitRate = cloneSessionPointer(metrics.CacheHitRate)
}

func cloneSessionPointer[T any](value *T) *T {
	if value == nil {
		return nil
	}
	return new(*value)
}
