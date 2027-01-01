package monitoring

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"hash"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
	usageeventrepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/usageevent"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/pricing"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/store"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/usage"
)

type sessionTotals struct {
	requests, failed, tokens, priced, cacheHit, cacheInput int64
	cost                                                   float64
}

func (t *sessionTotals) add(b sessionTotals) {
	t.requests += b.requests
	t.failed += b.failed
	t.tokens += b.tokens
	t.priced += b.priced
	t.cacheHit += b.cacheHit
	t.cacheInput += b.cacheInput
	t.cost += b.cost
}

func (t sessionTotals) metrics() SessionMetrics {
	m := SessionMetrics{Requests: t.requests, FailedRequests: t.failed, TotalTokens: t.tokens, PricedRequests: t.priced}
	if t.priced > 0 {
		m.CostUSD = &t.cost
	}
	if t.cacheInput > 0 {
		rate := usage.CacheHitRateFromTotals(t.cacheHit, t.cacheInput)
		m.CacheHitRate = &rate
	}
	return m
}

type sessionEvidence struct {
	node                                                      *sessionNode
	timestamp                                                 int64
	model, provider, rawProvider, credential, category        string
	rawProviderOversized                                      bool
	authFile, authIndex, authLabel, account                   string
	metrics                                                   sessionTotals
}
type sessionCredentialMeta struct {
	provider  string
	authFile  string
	authIndex string
	authLabel string
	account   string
}
type sessionInput struct {
	truncated  bool
	incomplete bool
	retained   int64
	untrusted  int64
	events     []sessionEvidence
	requestIDs map[string]struct{}
	eventBytes int
	graph      sessionGraph
}

func newSessionInput(truncated, incomplete bool) *sessionInput {
	return &sessionInput{
		truncated:  truncated,
		incomplete: incomplete,
		requestIDs: make(map[string]struct{}),
		graph:      sessionGraph{nodes: make(map[usageeventrepo.SessionIdentity]*sessionNode)},
	}
}

func (in *sessionInput) addEvent(event usageeventrepo.SessionEvent, prices map[string]store.ModelPrice, pricesAvailable bool) error {
	in.retained++
	if reqID := strings.ToLower(strings.TrimSpace(event.RequestID)); len(reqID) >= 1 && len(reqID) <= maxSessionDisplayBytes {
		if _, seen := in.requestIDs[reqID]; !seen {
			in.requestIDs[reqID] = struct{}{}
			in.eventBytes += len(reqID) + 32
		}
	}
	if event.Identity.KeyDigest == "" {
		in.untrusted++
		return nil
	}
	node, err := in.graph.node(event.Identity)
	if err != nil {
		return err
	}
	category := usage.NormalizeClientCategory(event.ClientCategory)
	if category == "" {
		category = "unknown"
	}
	metric := sessionTotals{requests: 1, tokens: event.TotalTokens, cacheHit: event.CacheHitTokens, cacheInput: event.CacheHitInput}
	if event.Failed {
		metric.failed = 1
	}
	if pricesAvailable {
		cost, matched := sessionEventCost(event, prices)
		if matched && !math.IsNaN(cost) && !math.IsInf(cost, 0) {
			metric.priced = 1
			metric.cost = cost
		}
	}
	// Project bounded display-safe candidates; secret/digest/session-ID checks
	// run once per distinct value inside sessionDisplayProjection.
	modelName := sessionDisplayCandidate(event.AnalyticsModel)
	provider := sessionDisplayCandidate(event.Provider)
	rawProvider := sessionDisplayCandidate(event.RawProvider)
	rawProviderOversized := event.RawProviderOversized ||
		(strings.TrimSpace(event.RawProvider) != "" && rawProvider == "") ||
		(strings.TrimSpace(event.Provider) != "" && provider == "")
	rawAuthFile := event.AuthFile
	if rawAuthFile == "" && strings.HasPrefix(event.Credential, "file:") {
		rawAuthFile = strings.TrimPrefix(event.Credential, "file:")
	}
	rawAuthIndex := event.AuthIndex
	if rawAuthIndex == "" && strings.HasPrefix(event.Credential, "index:") {
		rawAuthIndex = strings.TrimPrefix(event.Credential, "index:")
	}
	authFile := sessionDisplayCandidate(rawAuthFile)
	authIndex := sessionDisplayCandidate(rawAuthIndex)
	authLabel := sessionDisplayCandidate(event.AuthLabel)
	account := sessionDisplayCandidate(event.Account)
	credential := sessionEvidenceCredentialKey(event.Credential, event.RawProvider, event.Provider, rawAuthFile, rawAuthIndex, authLabel, account)
	in.eventBytes += 256 + len(modelName) + len(provider) + len(rawProvider) + len(credential) + len(category) +
		len(authFile) + len(authIndex) + len(authLabel) + len(account)
	if in.eventBytes+in.graph.bytes > maxSessionInputBytes {
		return ErrSessionQueryBudget
	}
	in.events = append(in.events, sessionEvidence{
		node: node, timestamp: event.TimestampMS, model: modelName, provider: provider,
		rawProvider: rawProvider, rawProviderOversized: rawProviderOversized,
		credential: credential, category: category,
		authFile: authFile, authIndex: authIndex, authLabel: authLabel, account: account,
		metrics: metric,
	})
	return nil
}

const (
	maxSessionDisplayBytes  = 192
	sessionDisplayPrefix    = 8
	maxSessionDisplayProbes = 8_000_000
)

func sessionDisplayCandidate(value string) string {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > maxSessionDisplayBytes {
		return ""
	}
	// Clone detaches trimmed substrings from larger backing allocations so memory
	// counters accurately reflect retained string storage.
	return strings.Clone(value)
}

func sessionEvidenceCredentialKey(credential, rawProvider, provider, authFile, authIndex, authLabel, account string) string {
	if strings.HasPrefix(credential, "cred:") && len(credential) <= 64 {
		return strings.Clone(credential)
	}
	provID := strings.TrimSpace(provider)
	if provID == "" {
		provID = strings.TrimSpace(rawProvider)
	}
	fileID := strings.TrimSpace(authFile)
	indexID := strings.TrimSpace(authIndex)
	legacyCred := strings.TrimSpace(credential)
	if fileID == "" && indexID == "" && legacyCred == "" && authLabel == "" && account == "" {
		return ""
	}
	h := sha256.New()
	writePart := func(tag, value string) {
		var n [4]byte
		binary.LittleEndian.PutUint32(n[:], uint32(len(value)))
		_, _ = h.Write([]byte(tag))
		_, _ = h.Write(n[:])
		_, _ = h.Write([]byte(value))
	}
	writePart("p", provID)
	if fileID != "" || indexID != "" {
		writePart("f", fileID)
		writePart("i", indexID)
	} else if legacyCred != "" {
		writePart("c", legacyCred)
	} else {
		writePart("l", authLabel)
		writePart("a", account)
	}
	var sum [sha256.Size]byte
	return "cred:" + base64.RawURLEncoding.EncodeToString(h.Sum(sum[:0]))
}

func containsRawRequestMarker(value string) bool {
	const marker = "raw-request-"
	if len(value) < len(marker) {
		return false
	}
	for i := 0; i <= len(value)-len(marker); i++ {
		if strings.EqualFold(value[i:i+len(marker)], marker) {
			return true
		}
	}
	return false
}

func sessionDisplaySafe(value string) bool {
	if usage.ContainsCredential(value) || containsRawRequestMarker(value) {
		return false
	}
	// Key digests are not display dimensions, even when embedded or belonging
	// to a Key outside the selected part of the graph.
	hexRun := 0
	for i := range len(value) {
		b := value[i]
		if b >= '0' && b <= '9' || b >= 'a' && b <= 'f' || b >= 'A' && b <= 'F' {
			hexRun++
			if hexRun == 64 {
				return false
			}
		} else {
			hexRun = 0
		}
	}
	return true
}
// sessionRedactionMatcher stores keyed HMAC digests of lowercase session IDs
// (never raw session ID strings) so full-retention detail preserves every
// redaction made by its originating window snapshot without retaining raw IDs.
type sessionRedactionMatcher struct {
	key           [32]byte
	ids           map[[16]byte]struct{}
	prefixLengths map[[16]byte][]int
	shortLengths  [sessionDisplayPrefix]bool
	bytes         int
}

func newSessionRedactionMatcher(graph *sessionGraph, requestIDs map[string]struct{}, key [32]byte) *sessionRedactionMatcher {
	m := &sessionRedactionMatcher{
		key:           key,
		ids:           make(map[[16]byte]struct{}),
		prefixLengths: make(map[[16]byte][]int),
	}
	mac := hmac.New(sha256.New, m.key[:])
	var sum [sha256.Size]byte
	var idBytes [maxSessionDisplayBytes]byte
	addSensitive := func(raw string, allowShortSubstring bool) {
		id := strings.ToLower(strings.TrimSpace(raw))
		if len(id) == 0 || len(id) > maxSessionDisplayBytes {
			return
		}
		b := idBytes[:copy(idBytes[:], id)]
		digest := sessionRedactionDigest(mac, b, &sum)
		if _, seen := m.ids[digest]; seen {
			return
		}
		m.ids[digest] = struct{}{}
		m.bytes += 48
		if len(id) >= sessionDisplayPrefix {
			prefix := sessionRedactionDigest(mac, b[:sessionDisplayPrefix], &sum)
			if !slices.Contains(m.prefixLengths[prefix], len(id)) {
				m.prefixLengths[prefix] = append(m.prefixLengths[prefix], len(id))
				m.bytes += 16
			}
		} else if allowShortSubstring {
			m.shortLengths[len(id)] = true
		}
	}
	for identity := range graph.nodes {
		addSensitive(identity.SessionID, true)
	}
	for reqID := range requestIDs {
		addSensitive(reqID, len(reqID) >= 4)
	}
	for _, lengths := range m.prefixLengths {
		slices.Sort(lengths)
	}
	return m
}

func sessionRedactionDigest(mac hash.Hash, value []byte, scratch *[sha256.Size]byte) [16]byte {
	mac.Reset()
	_, _ = mac.Write(value)
	return [16]byte(mac.Sum(scratch[:0]))
}

func (m *sessionRedactionMatcher) matches(value string, remaining *int) (bool, error) {
	if m == nil || len(m.ids) == 0 {
		return false, nil
	}
	mac := hmac.New(sha256.New, m.key[:])
	b := []byte(value)
	var sum [sha256.Size]byte
	if _, exact := m.ids[sessionRedactionDigest(mac, b, &sum)]; exact {
		return true, nil
	}
	for length, present := range m.shortLengths {
		if !present {
			continue
		}
		for start := range len(b) - length + 1 {
			if *remaining == 0 {
				return false, ErrSessionQueryBudget
			}
			*remaining--
			if _, embedded := m.ids[sessionRedactionDigest(mac, b[start:start+length], &sum)]; embedded {
				return true, nil
			}
		}
	}
	for start := range len(b) - sessionDisplayPrefix + 1 {
		prefix := sessionRedactionDigest(mac, b[start:start+sessionDisplayPrefix], &sum)
		for _, length := range m.prefixLengths[prefix] {
			if start+length > len(b) {
				break
			}
			if *remaining == 0 {
				return false, ErrSessionQueryBudget
			}
			*remaining--
			if _, embedded := m.ids[sessionRedactionDigest(mac, b[start:start+length], &sum)]; embedded {
				return true, nil
			}
		}
	}
	return false, nil
}

// sessionDisplayProjection is built from the complete bounded graph, including
// edge-only and unresolved nodes. Never retain it in the snapshot cache.
type sessionDisplayProjection struct {
	ids          map[string]struct{}
	lengths      map[string][]int
	shortLengths [sessionDisplayPrefix]bool
	inherited    *sessionRedactionMatcher
	labels       map[string]string
	remaining    int
}

func newSessionDisplayProjection(graph *sessionGraph, requestIDs map[string]struct{}, inherited ...*sessionRedactionMatcher) *sessionDisplayProjection {
	p := &sessionDisplayProjection{
		ids: make(map[string]struct{}), lengths: make(map[string][]int),
		labels: make(map[string]string), remaining: maxSessionDisplayProbes,
	}
	if len(inherited) > 0 {
		p.inherited = inherited[0]
	}
	addSensitive := func(raw string, allowShortSubstring bool) {
		id := strings.ToLower(strings.TrimSpace(raw))
		if len(id) == 0 || len(id) > maxSessionDisplayBytes {
			return
		}
		if _, seen := p.ids[id]; seen {
			return
		}
		p.ids[id] = struct{}{}
		if len(id) >= sessionDisplayPrefix {
			prefix := id[:sessionDisplayPrefix]
			if !slices.Contains(p.lengths[prefix], len(id)) {
				p.lengths[prefix] = append(p.lengths[prefix], len(id))
			}
		} else if allowShortSubstring {
			p.shortLengths[len(id)] = true
		}
	}
	for identity := range graph.nodes {
		addSensitive(identity.SessionID, true)
	}
	for reqID := range requestIDs {
		addSensitive(reqID, len(reqID) >= 4)
	}
	for _, lengths := range p.lengths {
		slices.Sort(lengths)
	}
	return p
}

func (p *sessionDisplayProjection) label(candidate string) (string, error) {
	if candidate == "" {
		return "", nil
	}
	if label, seen := p.labels[candidate]; seen {
		return label, nil
	}
	value := strings.ToLower(candidate)
	if _, exact := p.ids[value]; exact || !sessionDisplaySafe(candidate) {
		p.labels[candidate] = ""
		return "", nil
	}
	for length, present := range p.shortLengths {
		if !present {
			continue
		}
		for start := range len(value) - length + 1 {
			if p.remaining == 0 {
				return "", ErrSessionQueryBudget
			}
			p.remaining--
			if _, embedded := p.ids[value[start:start+length]]; embedded {
				p.labels[candidate] = ""
				return "", nil
			}
		}
	}
	for start := range len(value) - sessionDisplayPrefix + 1 {
		for _, length := range p.lengths[value[start:start+sessionDisplayPrefix]] {
			if start+length > len(value) {
				break
			}
			if p.remaining == 0 {
				return "", ErrSessionQueryBudget
			}
			p.remaining--
			if _, embedded := p.ids[value[start:start+length]]; embedded {
				p.labels[candidate] = ""
				return "", nil
			}
		}
	}
	if p.inherited != nil {
		matched, err := p.inherited.matches(value, &p.remaining)
		if err != nil {
			return "", err
		}
		if matched {
			p.labels[candidate] = ""
			return "", nil
		}
	}
	p.labels[candidate] = candidate
	return candidate, nil
}

func (in *sessionInput) addEdge(edge usageeventrepo.SessionEdge) error {
	if err := in.graph.add(edge); err != nil {
		return err
	}
	if in.eventBytes+in.graph.bytes > maxSessionInputBytes {
		return ErrSessionQueryBudget
	}
	return nil
}

// Match the raw analytics cube's billing/analytics/requested price precedence
// and pricing bands, without grouping unrelated requests before tier selection.
func sessionEventCost(event usageeventrepo.SessionEvent, prices map[string]store.ModelPrice) (float64, bool) {
	tokens := pricing.ModelTokens{
		PricingModel: event.BillingModel, ContextThresholdTokens: model.ModelPriceBaseContextThreshold,
		InputTokens: event.InputTokens, OutputTokens: event.OutputTokens, ReasoningTokens: event.Reasoning,
		CachedTokens: event.CachedTokens, CacheReadTokens: event.CacheRead, CacheCreationTokens: event.CacheCreation,
	}
	for _, name := range [...]string{event.BillingModel, event.AnalyticsModel, event.RequestedModel} {
		if price, ok := prices[name]; ok {
			tokens.PricingModel = name
			if tier, ok := model.SelectModelPriceContextTier(price, event.InputTokens); ok {
				tokens.ContextThresholdTokens = tier.ThresholdTokens
			}
			break
		}
	}
	if usage.IsLongContextInput(event.InputTokens) {
		tokens.LongInputTokens = tokens.InputTokens
		tokens.LongOutputTokens = tokens.OutputTokens
		tokens.LongCachedTokens = tokens.CachedTokens
		tokens.LongCacheReadTokens = tokens.CacheReadTokens
		tokens.LongCacheCreationTokens = tokens.CacheCreationTokens
	}
	cost, complete, matched := pricing.CostCoverageForModelCandidatesWithServiceTier([]string{event.BillingModel, event.AnalyticsModel}, event.ServiceTier, tokens, prices)
	if !matched || !complete {
		return 0, false
	}
	return cost, true
}

type sessionRootBuilder struct {
	root        *sessionNode
	first, last int64
	flags       sessionAnomalies
	nodes       []*sessionNode
	evidence    []sessionEvidence
	modelSet    map[string]struct{}
	categorySet map[string]struct{}
}

// Use the canonical graph identity, not rank, activity bounds, or a
// snapshot ticket. Byte lengths frame the fields even for arbitrary IDs.
func sessionReconcileKey(secret *[32]byte, id usageeventrepo.SessionIdentity) string {
	mac := hmac.New(sha256.New, secret[:])
	var length [8]byte
	for _, part := range [...]string{id.KeyDigest, id.SessionID} {
		binary.BigEndian.PutUint64(length[:], uint64(len(part)))
		_, _ = mac.Write(length[:])
		_, _ = mac.Write([]byte(part))
	}
	var sum [sha256.Size]byte
	return base64.RawURLEncoding.EncodeToString(mac.Sum(sum[:0]))
}

func (in *sessionInput) eventNodeAt(i int) *sessionNode { return in.events[i].node }

// newSessionRequestRefGenerator derives opaque per-request refs from a single
// build-local random 256-bit seed and monotonic counter, avoiding per-event
// crypto/rand syscalls while keeping refs unpredictable across builds.
func newSessionRequestRefGenerator() func() string {
	var seed [32]byte
	rand.Read(seed[:])
	mac := hmac.New(sha256.New, seed[:])
	var seq uint64
	var counter [8]byte
	var sum [sha256.Size]byte
	var ref [sessionTokenLength]byte
	return func() string {
		seq++
		binary.BigEndian.PutUint64(counter[:], seq)
		mac.Reset()
		_, _ = mac.Write(counter[:])
		digest := mac.Sum(sum[:0])
		base64.RawURLEncoding.Encode(ref[:], digest[:18])
		return string(ref[:])
	}
}

func assembleSessionSnapshot(ctx context.Context, in *sessionInput, window AnalyticsSessionWindow, watermark int64, sort string, loc *time.Location, reconcileSecret [32]byte) (*sessionSnapshot, error) {
	order, err := in.graph.resolve(ctx, len(in.events), in.eventNodeAt)
	if err != nil {
		return nil, err
	}
	roots := make(map[*sessionNode]*sessionRootBuilder)
	anomalies := make(map[string]int64)
	if in.untrusted > 0 {
		anomalies["untrusted_session"] = in.untrusted
	}
	var rootMetrics, childMetrics sessionTotals
	display := newSessionDisplayProjection(&in.graph, in.requestIDs)
	for _, event := range in.events {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		node := event.node
		node.flags.count(anomalies)
		if node.root == nil {
			continue
		}
		event.model, err = display.label(event.model)
		if err != nil {
			return nil, err
		}
		if event.rawProviderOversized {
			event.provider = ""
		} else {
			if event.rawProvider != "" {
				safeRaw, rawErr := display.label(event.rawProvider)
				if rawErr != nil {
					return nil, rawErr
				}
				if safeRaw == "" {
					event.provider = ""
				}
			}
			if event.provider != "" {
				event.provider, err = display.label(event.provider)
				if err != nil {
					return nil, err
				}
			}
		}
		event.authFile, err = display.label(event.authFile)
		if err != nil {
			return nil, err
		}
		event.authIndex, err = display.label(event.authIndex)
		if err != nil {
			return nil, err
		}
		event.authLabel, err = display.label(event.authLabel)
		if err != nil {
			return nil, err
		}
		event.account, err = display.label(event.account)
		if err != nil {
			return nil, err
		}
		if node == node.root {
			rootMetrics.add(event.metrics)
		} else {
			childMetrics.add(event.metrics)
		}
		root := roots[node.root]
		if root == nil {
			root = &sessionRootBuilder{
				root: node.root, first: event.timestamp,
				modelSet: make(map[string]struct{}), categorySet: make(map[string]struct{}),
			}
			roots[node.root] = root
		}
		root.last = event.timestamp // window events arrive in ascending time/row-ID order
		if event.model != "" {
			root.modelSet[event.model] = struct{}{}
		}
		root.categorySet[event.category] = struct{}{}
		root.evidence = append(root.evidence, event)
		node.own.add(event.metrics)
	}
	// Count an event exactly once: inclusive totals follow the chosen tree,
	// never every incoming edge of an otherwise valid convergent DAG.
	// Resolve contributions in a deterministic sibling order as well, since
	// floating-point price addition is not associative.
	slices.SortFunc(order, func(a, b *sessionNode) int {
		if n := cmp.Compare(a.depth, b.depth); n != 0 {
			return n
		}
		return compareSessionIdentity(a.identity, b.identity)
	})
	for i := len(order) - 1; i >= 0; i-- {
		node := order[i]
		if node.root == nil {
			continue
		}
		node.inclusive.add(node.own)
		if node.inclusive.requests == 0 {
			continue
		}
		if node.parent != nil {
			node.parent.inclusive.add(node.inclusive)
		}
		root := roots[node.root]
		root.nodes = append(root.nodes, node)
		root.flags |= node.flags
	}
	ranked := make([]*sessionRootBuilder, 0, len(roots))
	for _, root := range roots {
		ranked = append(ranked, root)
	}
	slices.SortFunc(ranked, func(a, b *sessionRootBuilder) int {
		switch sort {
		case "requests":
			if n := cmp.Compare(b.root.inclusive.requests, a.root.inclusive.requests); n != 0 {
				return n
			}
		case "cost":
			if (a.root.inclusive.priced > 0) != (b.root.inclusive.priced > 0) {
				if a.root.inclusive.priced > 0 {
					return -1
				}
				return 1
			}
			if n := cmp.Compare(b.root.inclusive.cost, a.root.inclusive.cost); n != 0 {
				return n
			}
		}
		if n := cmp.Compare(b.last, a.last); n != 0 {
			return n
		}
		return compareSessionIdentity(a.root.identity, b.root.identity)
	})
	attributed := rootMetrics.requests + childMetrics.requests
	windowRedactions := newSessionRedactionMatcher(&in.graph, in.requestIDs, reconcileSecret)
	snapshot := &sessionSnapshot{
		id: newSessionToken(),
		result: AnalyticsSessionsResponse{
			Window: window,
			Coverage: AnalyticsSessionCoverage{
				RetainedRequests: in.retained, AttributedRequests: attributed, IsTruncatedByRetention: in.truncated,
				IsIncomplete: in.incomplete,
			},
			Summary: AnalyticsSessionSummary{
				ActiveRoots: len(ranked), UnattributedRequests: in.retained - attributed,
				RootMetrics: rootMetrics.metrics(), ChildMetrics: childMetrics.metrics(), Anomalies: anomalies,
			},
			Rows: make([]AnalyticsSessionRow, 0, len(ranked)), Total: len(ranked),
		},
		roots:          make(map[string]int, len(ranked)),
		rootIdentities: make([]usageeventrepo.SessionIdentity, 0, len(ranked)),
		details:        make([]sessionRootDetail, 0, len(ranked)),
		redactions:     windowRedactions,
		watermark:      watermark,
		loc:            loc,
		bytes:          1024 + windowRedactions.bytes,
		events:         int(attributed),
	}
	if len(ranked) == 0 {
		return snapshot, nil
	}
	nextRequestRef := newSessionRequestRefGenerator()
	for i, root := range ranked {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := snapshot.appendRoot(ctx, root, i, loc, sessionReconcileKey(&reconcileSecret, root.root.identity), nextRequestRef); err != nil {
			return nil, err
		}
	}
	return snapshot, nil
}

func orderSessionTreeDFS(root *sessionNode, nodes []*sessionNode) []*sessionNode {
	if len(nodes) <= 1 {
		return nodes
	}
	// The resolved tree has one parent per non-root node. Preserve sibling order.
	children := make(map[*sessionNode][]*sessionNode)
	for _, node := range nodes {
		if node.parent != nil {
			children[node.parent] = append(children[node.parent], node)
		}
	}
	ordered := nodes[:0]
	pending := []*sessionNode{root}
	for len(pending) > 0 {
		last := len(pending) - 1
		node := pending[last]
		pending = pending[:last]
		ordered = append(ordered, node)
		list := children[node]
		for i := len(list) - 1; i >= 0; i-- {
			pending = append(pending, list[i])
		}
	}
	return ordered
}

func (s *sessionSnapshot) appendRoot(ctx context.Context, root *sessionRootBuilder, index int, loc *time.Location, reconcileKey string, nextRequestRef func() string) error {
	label := fmt.Sprintf("Session %d", index+1)
	row, detail, deltaBytes, err := buildSessionRootDetail(ctx, s.id, root, label, reconcileKey, "", s.result.Window, loc, s.bytes, nextRequestRef)
	if err != nil {
		return err
	}
	s.bytes += deltaBytes
	s.roots[row.Ref] = index
	s.rootIdentities = append(s.rootIdentities, root.root.identity)
	s.result.Rows = append(s.result.Rows, row)
	s.details = append(s.details, detail)
	return nil
}

func buildSessionRootDetail(
	ctx context.Context,
	snapshotID string,
	root *sessionRootBuilder,
	label string,
	reconcileKey string,
	fixedRootRef string,
	window AnalyticsSessionWindow,
	loc *time.Location,
	baseBytes int,
	nextRequestRef func() string,
) (AnalyticsSessionRow, sessionRootDetail, int, error) {
	// Order nodes deterministically in DFS pre-order so children stay grouped directly under their parent.
	slices.Reverse(root.nodes)
	root.nodes = orderSessionTreeDFS(root.root, root.nodes)
	for _, node := range root.nodes {
		if node == root.root && fixedRootRef != "" {
			node.ref = fixedRootRef
		} else {
			node.ref = snapshotID + "." + newSessionToken()
		}
	}
	row := AnalyticsSessionRow{
		Ref: root.root.ref, ReconcileKey: reconcileKey, Label: label, FirstMS: root.first, LastMS: root.last, ChildCount: len(root.nodes) - 1,
		ClientCategories: sessionSortedSet(root.categorySet), Models: sessionSortedSet(root.modelSet),
		Own: root.root.own.metrics(), Inclusive: root.root.inclusive.metrics(), Anomalies: root.flags.names(),
	}
	// Reserve for the retained DTOs, maps and every possible pagination
	// cursor before publishing. Labels and payloads are bounded independently.
	deltaBytes := 1024 + len(reconcileKey) + len(root.nodes)*576 + len(root.evidence)*640
	for _, modelName := range row.Models {
		deltaBytes += len(modelName) + 32
	}
	if baseBytes+deltaBytes > maxSessionSnapshotBytes {
		return AnalyticsSessionRow{}, sessionRootDetail{}, 0, ErrSessionQueryBudget
	}
	detail := sessionRootDetail{
		nodes:    make([]AnalyticsSessionNode, 0, len(root.nodes)),
		requests: make([]AnalyticsSessionRequestRow, len(root.evidence)),
	}
	nodeLabels := make(map[*sessionNode]string, len(root.nodes))
	for i, node := range root.nodes {
		view := AnalyticsSessionNode{
			Ref: node.ref, Label: label, Depth: node.depth,
			Own: node.own.metrics(), Inclusive: node.inclusive.metrics(), Anomalies: node.flags.names(),
		}
		if node.parent != nil {
			view.ParentRef = new(node.parent.ref)
			view.Label = fmt.Sprintf("Sub-session %d", i)
		}
		nodeLabels[node] = view.Label
		detail.nodes = append(detail.nodes, view)
	}
	type bucket struct{ from, to int64 }
	buckets := make(map[bucket]sessionTotals)
	models := make(map[string]sessionTotals)
	credentials := make(map[string]sessionTotals)
	credentialMeta := make(map[string]sessionCredentialMeta)
	bucketMS := sessionTimelineBucketSizeMS(root.last - root.first)
	detail.bucketMS = bucketMS
	// Retain only display-safe evidence. The graph, raw IDs/digests and
	// credential grouping keys are never stored in the page cache.
	for i, e := range root.evidence {
		if err := ctx.Err(); err != nil {
			return AnalyticsSessionRow{}, sessionRootDetail{}, 0, err
		}
		deltaBytes += len(e.model) + len(e.provider)
		from, to := sessionTimelineBucket(e.timestamp, bucketMS, window, loc)
		key := bucket{from, to}
		value := buckets[key]
		value.add(e.metrics)
		buckets[key] = value
		for _, group := range [...]struct {
			id string
			by map[string]sessionTotals
		}{{e.model, models}, {e.credential, credentials}} {
			value := group.by[group.id]
			value.add(e.metrics)
			group.by[group.id] = value
		}
		if e.credential != "" {
			meta := credentialMeta[e.credential]
			if meta.provider == "" && e.provider != "" {
				meta.provider = e.provider
			}
			if meta.authFile == "" && e.authFile != "" {
				meta.authFile = e.authFile
			}
			if meta.authIndex == "" && e.authIndex != "" {
				meta.authIndex = e.authIndex
			}
			if meta.authLabel == "" && e.authLabel != "" {
				meta.authLabel = e.authLabel
			}
			if meta.account == "" && e.account != "" {
				meta.account = e.account
			}
			credentialMeta[e.credential] = meta
		}
		eventMetrics := e.metrics.metrics()
		var nodeRef, nodeLabel string
		if e.node != nil {
			nodeRef = e.node.ref
			nodeLabel = nodeLabels[e.node]
		}
		detail.requests[len(root.evidence)-1-i] = AnalyticsSessionRequestRow{
			Ref: nextRequestRef(), TimestampMS: e.timestamp, Model: e.model, Provider: e.provider,
			NodeRef: nodeRef, NodeLabel: nodeLabel, IsRoot: e.node == root.root,
			Failed: e.metrics.failed != 0, TotalTokens: e.metrics.tokens,
			CostUSD: eventMetrics.CostUSD, CacheHitRate: eventMetrics.CacheHitRate,
		}
	}
	deltaBytes += 384 * (len(buckets) + len(models) + len(credentials))
	for _, meta := range credentialMeta {
		deltaBytes += len(meta.provider) + len(meta.authFile) + len(meta.authIndex) + len(meta.authLabel) + len(meta.account)
	}
	if baseBytes+deltaBytes > maxSessionSnapshotBytes {
		return AnalyticsSessionRow{}, sessionRootDetail{}, 0, ErrSessionQueryBudget
	}
	for key, totals := range buckets {
		detail.timeline = append(detail.timeline, AnalyticsSessionTimelineRow{FromMS: key.from, ToMS: key.to, Metrics: totals.metrics()})
	}
	slices.SortFunc(detail.timeline, func(a, b AnalyticsSessionTimelineRow) int {
		if n := cmp.Compare(a.FromMS, b.FromMS); n != 0 {
			return n
		}
		return cmp.Compare(a.ToMS, b.ToMS)
	})
	detail.composition = appendSessionComposition(detail.composition, "model", models, nil)
	detail.composition = appendSessionComposition(detail.composition, "credential", credentials, credentialMeta)
	return row, detail, deltaBytes, nil
}

func assembleFullRetentionRootEntry(
	ctx context.Context,
	in *sessionInput,
	lookup sessionFullLookup,
	retentionStartMS *int64,
) (*sessionFullRootEntry, error) {
	order, err := in.graph.resolve(ctx, len(in.events), in.eventNodeAt)
	if err != nil {
		return nil, err
	}
	display := newSessionDisplayProjection(&in.graph, in.requestIDs, lookup.redactions)
	var rootBuilder *sessionRootBuilder
	var attributed int64
	for _, event := range in.events {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		node := event.node
		if node == nil || node.root == nil || node.root.identity != lookup.rootIdentity {
			continue
		}
		event.model, err = display.label(event.model)
		if err != nil {
			return nil, err
		}
		if event.rawProviderOversized {
			event.provider = ""
		} else {
			if event.rawProvider != "" {
				safeRaw, rawErr := display.label(event.rawProvider)
				if rawErr != nil {
					return nil, rawErr
				}
				if safeRaw == "" {
					event.provider = ""
				}
			}
			if event.provider != "" {
				event.provider, err = display.label(event.provider)
				if err != nil {
					return nil, err
				}
			}
		}
		event.authFile, err = display.label(event.authFile)
		if err != nil {
			return nil, err
		}
		event.authIndex, err = display.label(event.authIndex)
		if err != nil {
			return nil, err
		}
		event.authLabel, err = display.label(event.authLabel)
		if err != nil {
			return nil, err
		}
		event.account, err = display.label(event.account)
		if err != nil {
			return nil, err
		}
		if rootBuilder == nil {
			rootBuilder = &sessionRootBuilder{
				root: node.root, first: event.timestamp,
				modelSet: make(map[string]struct{}), categorySet: make(map[string]struct{}),
			}
		}
		if event.timestamp < rootBuilder.first {
			rootBuilder.first = event.timestamp
		}
		if event.timestamp > rootBuilder.last {
			rootBuilder.last = event.timestamp
		}
		if event.model != "" {
			rootBuilder.modelSet[event.model] = struct{}{}
		}
		rootBuilder.categorySet[event.category] = struct{}{}
		rootBuilder.evidence = append(rootBuilder.evidence, event)
		node.own.add(event.metrics)
		attributed += event.metrics.requests
	}
	coverage := AnalyticsSessionCoverage{
		RetainedRequests:       attributed,
		AttributedRequests:     attributed,
		IsTruncatedByRetention: in.truncated,
		IsIncomplete:           in.incomplete,
		RetentionStartMS:       cloneSessionPointer(retentionStartMS),
	}
	if rootBuilder == nil {
		return &sessionFullRootEntry{
			row: AnalyticsSessionRow{
				Ref:              lookup.rowRef,
				ReconcileKey:     lookup.reconcileKey,
				Label:            lookup.label,
				ClientCategories: []string{},
				Models:           []string{},
				Anomalies:        []string{},
			},
			detail:   sessionRootDetail{},
			window:   AnalyticsSessionWindow{},
			coverage: coverage,
			bytes:    512,
			events:   0,
		}, nil
	}
	slices.SortFunc(order, func(a, b *sessionNode) int {
		if n := cmp.Compare(a.depth, b.depth); n != 0 {
			return n
		}
		return compareSessionIdentity(a.identity, b.identity)
	})
	for i := len(order) - 1; i >= 0; i-- {
		node := order[i]
		if node.root == nil || node.root.identity != lookup.rootIdentity {
			continue
		}
		node.inclusive.add(node.own)
		if node.inclusive.requests == 0 {
			continue
		}
		if node.parent != nil {
			node.parent.inclusive.add(node.inclusive)
		}
		rootBuilder.nodes = append(rootBuilder.nodes, node)
		rootBuilder.flags |= node.flags
	}
	bucketWindow := AnalyticsSessionWindow{
		FromMS: rootBuilder.first,
		ToMS:   max(rootBuilder.last+1, rootBuilder.first+1),
	}
	row, detail, deltaBytes, err := buildSessionRootDetail(
		ctx, lookup.snapshotID, rootBuilder, lookup.label, lookup.reconcileKey, lookup.rowRef, bucketWindow, lookup.loc, 0, newSessionRequestRefGenerator(),
	)
	if err != nil {
		return nil, err
	}
	return &sessionFullRootEntry{
		row:      row,
		detail:   detail,
		window:   bucketWindow,
		coverage: coverage,
		bytes:    deltaBytes,
		events:   int(attributed),
	}, nil
}

func sessionSortedSet(set map[string]struct{}) []string {
	out := make([]string, 0, len(set))
	for value := range set {
		out = append(out, value)
	}
	slices.Sort(out)
	return out
}

func appendSessionComposition(out []AnalyticsSessionCompositionRow, dimension string, totals map[string]sessionTotals, metaByKey map[string]sessionCredentialMeta) []AnalyticsSessionCompositionRow {
	keys := make([]string, 0, len(totals))
	for key := range totals {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b string) int {
		if n := cmp.Compare(totals[b].requests, totals[a].requests); n != 0 {
			return n
		}
		return strings.Compare(a, b)
	})
	var credentialNumber int
	for _, key := range keys {
		row := AnalyticsSessionCompositionRow{
			Dimension: dimension,
			Label:     key,
			Metrics:   totals[key].metrics(),
		}
		switch {
		case key == "":
			row.Label = "—"
		case dimension == "credential":
			credentialNumber++
			var meta sessionCredentialMeta
			if metaByKey != nil {
				meta = metaByKey[key]
			}
			row.Provider = meta.provider
			row.AuthFile = meta.authFile
			row.AuthIndex = meta.authIndex
			row.AuthLabel = meta.authLabel
			row.Account = meta.account
			if meta.authFile != "" {
				row.CredentialID = meta.authFile
			} else if meta.authIndex != "" {
				row.CredentialID = meta.authIndex
			}
			switch {
			case meta.authLabel != "":
				row.Label = meta.authLabel
			case meta.account != "":
				row.Label = meta.account
			case meta.authFile != "":
				row.Label = meta.authFile
			case meta.authIndex != "":
				row.Label = meta.authIndex
			default:
				row.Label = fmt.Sprintf("Credential %d", credentialNumber)
			}
		}
		out = append(out, row)
	}
	return out
}

func sessionTimelineBucketSizeMS(spanMS int64) int64 {
	switch {
	case spanMS <= 2*60*1000:
		return 10 * 1000
	case spanMS <= 15*60*1000:
		return 60 * 1000
	case spanMS <= 2*cubeHourMS:
		return 5 * 60 * 1000
	case spanMS <= 12*cubeHourMS:
		return 30 * 60 * 1000
	case spanMS <= 72*cubeHourMS:
		return cubeHourMS
	default:
		return 0 // civil day
	}
}

func sessionTimelineBucket(timestamp, bucketMS int64, window AnalyticsSessionWindow, loc *time.Location) (int64, int64) {
	tm := time.UnixMilli(timestamp).In(loc)
	if bucketMS == 0 {
		from := cubeBucketMS(timestamp, cubeGranularityDay, loc)
		// Compute from the next civil date via noon + rhythmCivilDayStartMS to handle midnight DST gaps.
		nextNoon := time.Date(tm.Year(), tm.Month(), tm.Day()+1, 12, 0, 0, 0, loc)
		to := rhythmCivilDayStartMS(nextNoon.Year(), nextNoon.Month(), nextNoon.Day(), loc)
		return max(window.FromMS, from), min(window.ToMS, to)
	}
	_, offset := tm.Zone()
	localMS := timestamp + int64(offset)*1000
	from := timestamp - (localMS%bucketMS+bucketMS)%bucketMS
	to := from + bucketMS
	// Split offset transitions within a local bucket, including 30-minute DST.
	zoneFrom, zoneTo := tm.ZoneBounds()
	if !zoneFrom.IsZero() {
		from = max(from, zoneFrom.UnixMilli())
	}
	if !zoneTo.IsZero() {
		to = min(to, zoneTo.UnixMilli())
	}
	return max(window.FromMS, from), min(window.ToMS, to)
}
