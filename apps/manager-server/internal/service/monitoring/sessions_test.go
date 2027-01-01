package monitoring

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
	usageeventrepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/usageevent"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/store"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/usage"
)

const sessionFixtureMS = int64(1_772_510_400_000)

var (
	sessionFixtureKeyA = strings.Repeat("ab", 32)
	sessionFixtureKeyB = strings.Repeat("cd", 32)
)

type sessionFixtureEvent struct {
	id, key, session, parent, model, credential string
	at                                          int64
	failed, zeroTokens                          bool
}

func insertSessionFixtureEvent(t *testing.T, db *sql.DB, event sessionFixtureEvent) {
	t.Helper()
	if event.model == "" {
		event.model = "test-unpriced-model"
	}
	tokens, cacheTokens := int64(100), int64(20)
	if event.zeroTokens {
		tokens, cacheTokens = 0, 0
	}
	timestamp := sessionFixtureMS + event.at
	if _, err := db.ExecContext(t.Context(), `insert into usage_events (
		request_id,event_hash,timestamp_ms,timestamp,provider,model,api_key_hash,session_id,parent_session_id,
		auth_file_snapshot,auth_index,access_token_sha256,source_hash,source,client_category,failed,
		input_tokens,cached_tokens,total_tokens,created_at_ms
	) values (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		"raw-request-"+event.id, event.id, timestamp, time.UnixMilli(timestamp).Format(time.RFC3339Nano), "openai", event.model,
		event.key, event.session, event.parent, event.credential, "cred-index-1", sessionFixtureKeyA, sessionFixtureKeyA,
		"private-upstream-source", "codex", event.failed, tokens, cacheTokens, tokens, timestamp); err != nil {
		t.Fatalf("seed event %s: %v", event.id, err)
	}
}

func sessionFixtureRequest() AnalyticsSessionsRequest {
	return AnalyticsSessionsRequest{
		FromMS: new(sessionFixtureMS), ToMS: new(sessionFixtureMS + 10_000),
	}
}

func TestAnalyticsSessionsStrictLineageAndMetricScope(t *testing.T) {
	st, db := openMonitoringTestStoreWithSQL(t)
	if err := st.SaveModelPrices(t.Context(), map[string]store.ModelPrice{"test-priced-model": {Prompt: 10, Cache: 10}}); err != nil {
		t.Fatal(err)
	}
	const root, anchor, side, dag = "private-shared-root", "private-anchor", "private-side", "private-shared-dag"
	const other, cross = "private-other-root", "private-cross"
	const cycle1, cycle2 = "private-cycle-a", "private-cycle-b"
	for _, e := range []sessionFixtureEvent{
		{id: "root-a-outside", key: sessionFixtureKeyA, session: root, at: -2000},
		{id: "anchor-outside", key: sessionFixtureKeyA, session: anchor, parent: root, at: -1000},
		{id: "other-outside", key: sessionFixtureKeyA, session: other, at: -1000},
		{id: "side", key: sessionFixtureKeyA, session: side, parent: root, model: "test-priced-model", credential: "openai-first.json", at: 1000},
		{id: "dag-1", key: " " + strings.ToUpper(sessionFixtureKeyA) + " ", session: dag, parent: anchor, model: "test-priced-model", credential: "openai-second.json", at: 2000},
		{id: "dag-2", key: sessionFixtureKeyA, session: dag, parent: side, at: 3000, failed: true},
		{id: "dag-without-parent", key: sessionFixtureKeyA, session: dag, at: 3100},
		{id: "root-b", key: sessionFixtureKeyB, session: root, at: 3500, zeroTokens: true},
		{id: "dag-b", key: sessionFixtureKeyB, session: dag, parent: root, at: 3600},
		{id: "cross-key", key: sessionFixtureKeyB, session: "private-key-b-orphan", parent: anchor, at: 4000},
		{id: "cross-root-1", key: sessionFixtureKeyA, session: cross, parent: anchor, at: 5000},
		{id: "cross-root-2", key: sessionFixtureKeyA, session: cross, parent: other, at: 5100},
		{id: "cross-descendant", key: sessionFixtureKeyA, session: "private-cross-descendant", parent: cross, at: 5200},
		{id: "cycle-a", key: sessionFixtureKeyA, session: cycle1, parent: cycle2, at: 6000},
		{id: "cycle-b", key: sessionFixtureKeyA, session: cycle2, parent: cycle1, at: -500},
		{id: "cycle-descendant", key: sessionFixtureKeyA, session: "private-cycle-descendant", parent: cycle1, at: 6100},
		{id: "no-key", session: root, at: 7000},
		{id: "bad-key", key: "invalid-key", session: root, at: 7100},
		{id: "no-session", key: sessionFixtureKeyA, at: 7200},
	} {
		insertSessionFixtureEvent(t, db, e)
	}
	svc := New(st)
	req := sessionFixtureRequest()
	req.Sort = new("cost")
	got, err := svc.AnalyticsSessions(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if got.Total != 2 || len(got.Rows) != 2 || got.Coverage.RetainedRequests != 15 || got.Coverage.AttributedRequests != 6 || got.Coverage.IsTruncatedByRetention {
		t.Fatalf("incorrect list coverage: %+v", got)
	}
	wantAnomalies := map[string]int64{"cross_root": 3, "multiple_parents": 5, "cycle": 2, "missing_parent": 1, "untrusted_session": 3}
	if got.Summary.UnattributedRequests != 9 || got.Summary.ActiveRoots != 2 || !reflect.DeepEqual(got.Summary.Anomalies, wantAnomalies) {
		t.Fatalf("summary counts requests (not edges): got %+v", got.Summary)
	}
	if got.Summary.RootMetrics.Requests != 1 || got.Summary.RootMetrics.CostUSD != nil || got.Summary.RootMetrics.CacheHitRate != nil || got.Summary.ChildMetrics.Requests != 5 {
		t.Fatalf("root and child scope mismatch: %+v", got.Summary)
	}
	a, b := got.Rows[0], got.Rows[1]
	if a.FirstMS != sessionFixtureMS+1000 || a.LastMS != sessionFixtureMS+3100 || a.ChildCount != 3 || a.Own.Requests != 0 ||
		a.Inclusive.Requests != 4 || a.Inclusive.TotalTokens != 400 || a.Inclusive.FailedRequests != 1 || a.Inclusive.PricedRequests != 2 ||
		a.Inclusive.CostUSD == nil || math.Abs(*a.Inclusive.CostUSD-0.002) > 1e-9 ||
		a.Inclusive.CacheHitRate == nil || math.Abs(*a.Inclusive.CacheHitRate-0.2) > 1e-9 ||
		!reflect.DeepEqual(a.Anomalies, []string{"multiple_parents"}) ||
		b.Own.Requests != 1 || b.Inclusive.Requests != 2 || b.Inclusive.CostUSD != nil {
		t.Fatalf("invalid scope, masked rows, or partial pricing: A=%+v B=%+v", a, b)
	}
	tree := oneSessionSection(t, svc, a.Ref, "tree")
	if tree.Total != 4 || len(tree.Nodes) != 4 || tree.Nodes[0].ParentRef != nil || tree.Nodes[0].Ref != a.Ref ||
		tree.Nodes[1].Own.Requests != 0 || tree.Nodes[1].Inclusive.Requests != 3 ||
		tree.Nodes[2].ParentRef == nil || *tree.Nodes[2].ParentRef != tree.Nodes[1].Ref || tree.Nodes[2].Depth != 2 ||
		tree.Nodes[3].ParentRef == nil || *tree.Nodes[3].ParentRef != tree.Nodes[0].Ref || tree.Nodes[3].Depth != 1 || tree.Nodes[3].Inclusive.Requests != 1 {
		t.Fatalf("canonical DFS tree or edge-only ancestry: %+v", tree.Nodes)
	}
	if len(tree.Requests)+len(tree.Composition)+len(tree.Timeline) != 0 {
		t.Fatal("tree response includes extra detail surfaces")
	}
	evidence := oneSessionSection(t, svc, a.Ref, "requests")
	if evidence.Total != 4 || len(evidence.Requests) != 4 || evidence.Requests[0].TimestampMS != sessionFixtureMS+3100 ||
		evidence.Requests[1].CostUSD != nil || !evidence.Requests[1].Failed || evidence.Requests[0].Ref == evidence.Requests[1].Ref ||
		evidence.Requests[0].IsRoot || evidence.Requests[0].NodeRef != tree.Nodes[2].Ref || evidence.Requests[0].NodeLabel != tree.Nodes[2].Label ||
		evidence.Requests[0].CacheHitRate == nil || math.Abs(*evidence.Requests[0].CacheHitRate-0.2) > 1e-9 {
		t.Fatalf("request evidence not exactly scoped, ordered, or annotated: %+v", evidence.Requests)
	}
	composition := oneSessionSection(t, svc, a.Ref, "composition")
	compositionRequests := map[string]int64{}
	credentialLabels := map[string]string{}
	for _, item := range composition.Composition {
		compositionRequests[item.Dimension] += item.Metrics.Requests
		if item.Dimension == "credential" && item.Label != "—" && item.Provider == "openai-compatibility" {
			credentialLabels[item.Label] = item.CredentialID
		}
	}
	if composition.Total != 5 || compositionRequests["model"] != 4 || compositionRequests["credential"] != 4 || len(composition.Composition) != 5 || len(credentialLabels) != 3 {
		t.Fatalf("wrong composition or missing concrete credentials: %+v", composition.Composition)
	}
	if credentialLabels["openai-first.json"] != "openai-first.json" ||
		credentialLabels["openai-second.json"] != "openai-second.json" ||
		credentialLabels["cred-index-1"] != "cred-index-1" {
		t.Fatalf("unexpected concrete credential labels/ids: %+v", credentialLabels)
	}
	timeline := oneSessionSection(t, svc, a.Ref, "timeline")
	if timeline.Total != 1 || len(timeline.Timeline) != 1 || timeline.Timeline[0].FromMS != *req.FromMS || timeline.Timeline[0].ToMS != *req.ToMS || timeline.Timeline[0].Metrics.Requests != 4 {
		t.Fatalf("wrong scoped timeline: %+v", timeline.Timeline)
	}
	for _, payload := range []any{got, tree, evidence, composition, timeline} {
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		for _, raw := range []string{"private-", "raw-request-", sessionFixtureKeyA, sessionFixtureKeyB, "access_token_sha256"} {
			if strings.Contains(string(body), raw) {
				t.Fatalf("raw identity escaped in wire payload: %s", body)
			}
		}
	}
	// Filtering billing/model activity must not filter the retained parent graph.
	req.Filters = &Filters{Models: []string{"test-priced-model"}}
	filtered, err := svc.AnalyticsSessions(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(filtered.Rows) != 1 || filtered.Coverage.RetainedRequests != 2 || filtered.Coverage.AttributedRequests != 2 || filtered.Rows[0].Own.Requests != 0 || filtered.Rows[0].Inclusive.Requests != 2 {
		t.Fatalf("filter leaked history metrics or disconnected ancestors: %+v", filtered)
	}
}

func oneSessionSection(t *testing.T, svc *Service, ref, section string) *AnalyticsSessionDetailResponse {
	t.Helper()
	result, err := svc.AnalyticsSessionDetail(t.Context(), AnalyticsSessionDetailRequest{SessionRef: ref, Section: section})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestAnalyticsSessionsStablePaginationAndScopedTickets(t *testing.T) {
	st, db := openMonitoringTestStoreWithSQL(t)
	const rootA, rootB = "root-a", "root-b"
	for _, e := range []sessionFixtureEvent{
		{id: "a1", key: sessionFixtureKeyA, session: rootA, at: 1000},
		{id: "a2", key: sessionFixtureKeyA, session: rootA, at: 5000},
		{id: "b1", key: sessionFixtureKeyA, session: rootB, at: 2000},
	} {
		insertSessionFixtureEvent(t, db, e)
	}
	svc := New(st)
	req := sessionFixtureRequest()
	req.Limit = new(1)
	first, err := svc.AnalyticsSessions(t.Context(), req)
	if err != nil || first.Total != 2 || first.NextCursor == nil || first.Rows[0].Inclusive.Requests != 2 {
		t.Fatalf("page one: %+v, %v", first, err)
	}
	ref := first.Rows[0].Ref
	detailReq := AnalyticsSessionDetailRequest{SessionRef: ref, Section: "requests", Limit: req.Limit}
	detail, err := svc.AnalyticsSessionDetail(t.Context(), detailReq)
	if err != nil || detail.NextCursor == nil || len(detail.Requests) != 1 || detail.Requests[0].TimestampMS != sessionFixtureMS+5000 {
		t.Fatalf("detail page one: %+v, %v", detail, err)
	}
	// Later writes both change ranking and would change a historical link if a
	// continuation ever re-read live rows.
	insertSessionFixtureEvent(t, db, sessionFixtureEvent{id: "a3", key: sessionFixtureKeyA, session: rootA, parent: rootB, at: 9000})
	second, err := svc.AnalyticsSessions(t.Context(), AnalyticsSessionsRequest{Cursor: first.NextCursor})
	if err != nil || second.GeneratedAtMS != first.GeneratedAtMS || !reflect.DeepEqual(second.Summary, first.Summary) || second.Total != 2 ||
		len(second.Rows) != 1 || second.NextCursor != nil || second.Rows[0].FirstMS != sessionFixtureMS+2000 {
		t.Fatalf("page two changed after later insert: %+v, %v", second, err)
	}
	detailReq.Cursor = detail.NextCursor
	continued, err := svc.AnalyticsSessionDetail(t.Context(), detailReq)
	if err != nil || continued.NextCursor != nil || len(continued.Requests) != 1 || continued.Requests[0].TimestampMS != sessionFixtureMS+1000 {
		t.Fatalf("detail page two changed: %+v, %v", continued, err)
	}
	for _, bad := range []AnalyticsSessionDetailRequest{
		{SessionRef: ref, Section: "tree", Cursor: detail.NextCursor},
		{SessionRef: ref, Section: "requests", Cursor: first.NextCursor},
		{SessionRef: second.Rows[0].Ref, Section: "requests", Cursor: detail.NextCursor},
		{SessionRef: "nonexistent", Section: "tree"},
	} {
		if _, err := svc.AnalyticsSessionDetail(t.Context(), bad); !errors.Is(err, ErrSessionExpired) {
			t.Fatalf("invalid detail cursor/ref read yielded %v", err)
		}
	}
	if _, err := svc.AnalyticsSessions(t.Context(), AnalyticsSessionsRequest{Cursor: detail.NextCursor}); !errors.Is(err, ErrSessionExpired) {
		t.Fatalf("detail ticket accepted on the list: %v", err)
	}
	if _, err := New(st).AnalyticsSessionDetail(t.Context(), AnalyticsSessionDetailRequest{SessionRef: ref, Section: "tree"}); !errors.Is(err, ErrSessionExpired) {
		t.Fatalf("reference crossed manager service boundary: %v", err)
	}
	newPage, err := svc.AnalyticsSessions(t.Context(), req)
	if err != nil || newPage.Total != 1 || newPage.Rows[0].Inclusive.Requests != 4 || newPage.Rows[0].Ref == ref {
		t.Fatalf("new snapshot missed changed lineage: %+v, %v", newPage, err)
	}
}

func TestAnalyticsSessionsRefreshAfterSnapshotExpiry(t *testing.T) {
	st, db := openMonitoringTestStoreWithSQL(t)
	ctx := t.Context()
	const shared = "private-reused-session"
	for _, event := range []sessionFixtureEvent{
		{id: "latest", key: sessionFixtureKeyA, session: shared, at: 3000, model: "latest-model"},
		{id: "selection", key: sessionFixtureKeyB, session: shared, at: 2000},
		{id: "oldest", key: sessionFixtureKeyA, session: "private-oldest-session", at: 1000},
	} {
		insertSessionFixtureEvent(t, db, event)
	}
	svc := New(st)
	req := sessionFixtureRequest()
	req.Limit, req.Page = new(1), new(2)
	old, err := svc.AnalyticsSessions(ctx, req)
	if err != nil || old.Page != 2 || len(old.Rows) != 1 || old.PreviousCursor == nil || old.NextCursor == nil || old.SelectedSession != nil {
		t.Fatalf("initial page 2: %+v, %v", old, err)
	}
	selected := old.Rows[0]
	if selected.LastMS != sessionFixtureMS+2000 || selected.ReconcileKey == "" || selected.ReconcileKey == shared || selected.ReconcileKey == sessionFixtureKeyB || selected.ReconcileKey == selected.Ref {
		t.Fatalf("invalid initial selection: %+v", selected)
	}
	id, _ := splitSessionToken(selected.Ref)
	sessionSnapshots.mu.Lock()
	sessionSnapshots.snapshots[id].expiresAt = time.Now().Add(-time.Second)
	sessionSnapshots.mu.Unlock()
	if _, err := svc.AnalyticsSessions(ctx, AnalyticsSessionsRequest{Cursor: old.PreviousCursor}); !errors.Is(err, ErrSessionExpired) {
		t.Fatalf("old cursor still usable: %v", err)
	}
	for _, ref := range []string{selected.Ref, selected.ReconcileKey} {
		if _, err := svc.AnalyticsSessionDetail(t.Context(), AnalyticsSessionDetailRequest{SessionRef: ref, Section: "requests"}); !errors.Is(err, ErrSessionExpired) {
			t.Fatalf("old ref or reconcile key usable for detail: %v", err)
		}
	}
	insertSessionFixtureEvent(t, db, sessionFixtureEvent{id: "new-selection-event", key: sessionFixtureKeyB, session: shared, at: 4000})
	req.SelectedKey = &selected.ReconcileKey
	fresh, err := svc.AnalyticsSessions(ctx, req)
	if err != nil || fresh.Page != 2 || len(fresh.Rows) != 1 || fresh.PreviousCursor == nil || fresh.SelectedSession == nil {
		t.Fatalf("refreshed page 2: %+v, %v", fresh, err)
	}
	if fresh.Rows[0].LastMS != sessionFixtureMS+3000 || fresh.Rows[0].ReconcileKey == selected.ReconcileKey ||
		fresh.SelectedSession.ReconcileKey != selected.ReconcileKey || fresh.SelectedSession.Ref == selected.Ref || fresh.SelectedSession.Inclusive.Requests != 2 {
		t.Fatalf("refresh reconciled by rank or leaked across key digests: %+v", fresh)
	}
	if detail := oneSessionSection(t, svc, fresh.SelectedSession.Ref, "requests"); len(detail.Requests) != 2 || detail.Requests[0].TimestampMS != sessionFixtureMS+4000 {
		t.Fatalf("reconciled ref did not resolve to fresh evidence: %+v", detail)
	}
	other, err := New(st).AnalyticsSessions(ctx, req)
	if err != nil || other.SelectedSession != nil || other.Rows[0].ReconcileKey == fresh.Rows[0].ReconcileKey {
		t.Fatalf("reconcile key crossed service instances: %+v, %v", other, err)
	}
	req.Filters = &Filters{Models: []string{"latest-model"}}
	filtered, err := svc.AnalyticsSessions(ctx, req)
	if err != nil || filtered.Page != 1 || filtered.Total != 1 || filtered.PreviousCursor != nil || filtered.SelectedSession != nil {
		t.Fatalf("excluded selection was kept or page was not clamped: %+v, %v", filtered, err)
	}
}

func TestAnalyticsSessionsPageAfterSortChange(t *testing.T) {
	st, db := openMonitoringTestStoreWithSQL(t)
	ctx := t.Context()
	for _, event := range []sessionFixtureEvent{
		{id: "latest", key: sessionFixtureKeyA, session: "latest", at: 4000},
		{id: "middle", key: sessionFixtureKeyA, session: "middle", at: 3000},
		{id: "oldest-a", key: sessionFixtureKeyA, session: "oldest", at: 2000},
		{id: "oldest-b", key: sessionFixtureKeyA, session: "oldest", at: 1000},
	} {
		insertSessionFixtureEvent(t, db, event)
	}
	svc := New(st)
	req := sessionFixtureRequest()
	req.Limit, req.Page = new(1), new(math.MaxInt)
	recent, err := svc.AnalyticsSessions(ctx, req)
	if err != nil || recent.Page != 3 || len(recent.Rows) != 1 || recent.NextCursor != nil || recent.Rows[0].Inclusive.Requests != 2 {
		t.Fatalf("out-of-range page did not clamp to the final recent result: %+v, %v", recent, err)
	}
	req.Sort, req.Page, req.SelectedKey = new("requests"), new(recent.Page), &recent.Rows[0].ReconcileKey
	ranked, err := svc.AnalyticsSessions(ctx, req)
	if err != nil || ranked.Page != recent.Page || len(ranked.Rows) != 1 || ranked.Rows[0].LastMS != sessionFixtureMS+3000 || ranked.SelectedSession == nil ||
		ranked.SelectedSession.ReconcileKey != *req.SelectedKey || ranked.PreviousCursor == nil || ranked.NextCursor != nil {
		t.Fatalf("sort did not apply before slicing or changed the selection: %+v, %v", ranked, err)
	}
	previous, err := svc.AnalyticsSessions(ctx, AnalyticsSessionsRequest{Cursor: ranked.PreviousCursor})
	if err != nil || previous.Page != 2 || len(previous.Rows) != 1 || previous.Rows[0].LastMS != sessionFixtureMS+4000 ||
		previous.PreviousCursor == nil || previous.NextCursor == nil || previous.SelectedSession != nil {
		t.Fatalf("backward cursor did not return sorted page 2: %+v, %v", previous, err)
	}
	forward, err := svc.AnalyticsSessions(ctx, AnalyticsSessionsRequest{Cursor: previous.NextCursor, Limit: req.Limit})
	if err != nil || forward.Page != ranked.Page || len(forward.Rows) != 1 || forward.Rows[0].Ref != ranked.Rows[0].Ref {
		t.Fatalf("forward cursor did not return to the same sorted page: %+v, %v", forward, err)
	}
	for _, bad := range []AnalyticsSessionsRequest{
		{Cursor: ranked.PreviousCursor, Page: req.Page},
		{Cursor: ranked.PreviousCursor, SelectedKey: req.SelectedKey},
		{Cursor: ranked.PreviousCursor, Limit: new(2)},
		{FromMS: req.FromMS, ToMS: req.ToMS, Page: new(0)},
	} {
		if _, err := svc.AnalyticsSessions(ctx, bad); !errors.Is(err, ErrSessionRequest) {
			t.Fatalf("invalid pagination request accepted: %+v, %v", bad, err)
		}
	}
}

func TestAnalyticsSessionsArchiveGapAndEmptyPricing(t *testing.T) {
	st, db := openMonitoringTestStoreWithSQL(t)
	ctx := t.Context()
	parent := monitoringEvent("session-archive-parent", sessionFixtureMS+1000, "test-unpriced-model", "session-fixture", "fixture", false, 100, 0, 0, 0, 100, nil)
	parent.APIKeyHash = sessionFixtureKeyA
	parent.SessionID = "archived-parent"
	if _, err := st.InsertEvents(ctx, []usage.Event{parent}); err != nil {
		t.Fatalf("insert archive parent: %v", err)
	}
	insertSessionFixtureEvent(t, db, sessionFixtureEvent{id: "retained-child", key: sessionFixtureKeyA, session: "child", parent: "archived-parent", at: 5000})
	catchUpMonitoringArchiveDeleteReadiness(t, ctx, st)
	archiveMonitoringEventsThrough(t, ctx, st, sessionFixtureMS+3000)
	svc := New(st)
	got, err := svc.AnalyticsSessions(ctx, sessionFixtureRequest())
	if err != nil {
		t.Fatal(err)
	}
	if !got.Coverage.IsTruncatedByRetention || got.Coverage.RetainedRequests != 1 || got.Coverage.AttributedRequests != 0 || got.Summary.UnattributedRequests != 1 ||
		got.Summary.Anomalies["missing_parent"] != 1 || got.Total != 0 || got.Rows == nil || got.NextCursor != nil || got.Summary.RootMetrics.CostUSD != nil {
		t.Fatalf("archive gap invented ancestry or pricing: %+v", got)
	}
	req := sessionFixtureRequest()
	req.FromMS = new(sessionFixtureMS + 3000)
	req.Page = new(math.MaxInt)
	strict, err := svc.AnalyticsSessions(ctx, req)
	if err != nil || strict.Coverage.IsTruncatedByRetention || strict.Summary.Anomalies["missing_parent"] != 1 || strict.Page != 1 ||
		strict.Rows == nil || strict.PreviousCursor != nil || strict.NextCursor != nil || strict.SelectedSession != nil {
		t.Fatalf("deletion outside scope or incorrect empty page: %+v, %v", strict, err)
	}
}

func TestAnalyticsSessionsReportsIncompleteReconciledDay(t *testing.T) {
	st, db := openMonitoringTestStoreWithSQL(t)
	day := time.UnixMilli(sessionFixtureMS).UTC().Format(time.DateOnly)
	if _, err := db.ExecContext(t.Context(), `insert into usage_coverage_incomplete_days
		(day, reason, source, recorded_at_ms) values (?, 'reconcile_mismatch', 'upgrade_reconcile', 1)`, day); err != nil {
		t.Fatal(err)
	}
	svc := New(st)
	marked, err := svc.AnalyticsSessions(t.Context(), sessionFixtureRequest())
	if err != nil || !marked.Coverage.IsIncomplete || marked.Coverage.IsTruncatedByRetention {
		t.Fatalf("marked day must be incomplete without any known deletion: %+v, %v", marked, err)
	}
	start := sessionFixtureMS + (24 * time.Hour).Milliseconds()
	other, err := svc.AnalyticsSessions(t.Context(), AnalyticsSessionsRequest{FromMS: &start, ToMS: new(start + 1000)})
	if err != nil || other.Coverage.IsIncomplete || other.Coverage.IsTruncatedByRetention {
		t.Fatalf("next unmarked day must not inherit the coverage warning: %+v, %v", other, err)
	}
}

func TestAnalyticsSessionsCountsPersistedCacheReadOnce(t *testing.T) {
	st, db := openMonitoringTestStoreWithSQL(t)
	ctx := t.Context()
	openAI := monitoringEvent("session-cache-openai", sessionFixtureMS+1000, "gpt-5", "fixture", "fixture", false, 1000, 0, 0, 200, 1000, nil)
	openAI.SessionID = "cache-fixture-openai"
	claude := monitoringEvent("session-cache-claude", sessionFixtureMS+2000, "claude-sonnet", "fixture", "fixture", false, 700, 0, 0, 300, 1000, nil)
	claude.SessionID = "cache-fixture-claude"
	claude.CacheReadTokens, claude.CacheCreationTokens = 200, 100
	claude.Provider = "anthropic"
	if _, err := st.InsertEvents(ctx, []usage.Event{openAI, claude}); err != nil {
		t.Fatal(err)
	}
	legacy := sessionFixtureEvent{id: "session-cache-legacy", key: sessionFixtureKeyA, session: "cache-fixture-legacy", at: 3000}
	insertSessionFixtureEvent(t, db, legacy)
	if _, err := db.ExecContext(ctx, `update usage_events set normalized_cache_read_tokens = null where event_hash = ?`, legacy.id); err != nil {
		t.Fatal(err)
	}
	result, err := New(st).AnalyticsSessions(ctx, sessionFixtureRequest())
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Rows) != 3 {
		t.Fatalf("expected three independent sessions, got %d", len(result.Rows))
	}
	for _, row := range result.Rows {
		if row.Own.CacheHitRate == nil || *row.Own.CacheHitRate != 0.2 {
			t.Fatalf("session activity %d: cache hit rate = %v, want 0.2", row.LastMS, row.Own.CacheHitRate)
		}
	}
}

func TestSessionSnapshotCacheExpiryCapacityAndImmutability(t *testing.T) {
	cache := sessionSnapshotCache{snapshots: make(map[string]*sessionSnapshot)}
	t.Cleanup(func() {
		cache.mu.Lock()
		defer cache.mu.Unlock()
		for id := range cache.snapshots {
			cache.evict(id)
		}
	})
	owner := &Service{}
	newSnapshot := func() *sessionSnapshot {
		s := &sessionSnapshot{id: newSessionToken(), bytes: 1024, events: 2}
		s.result.Rows = []AnalyticsSessionRow{{Ref: s.id + "." + newSessionToken(), Models: []string{"model-a"}}, {Models: []string{"model-b"}}}
		s.roots = map[string]int{s.result.Rows[0].Ref: 0}
		s.details = make([]sessionRootDetail, 2)
		return s
	}
	original := newSnapshot()
	first, err := cache.publish(owner, original, 1, 1, nil)
	if err != nil || first.NextCursor == nil {
		t.Fatalf("publish: %+v, %v", first, err)
	}
	first.Rows[0].Models[0] = "mutated"
	again, err := cache.detailPage(owner, AnalyticsSessionDetailRequest{SessionRef: first.Rows[0].Ref, Section: "tree"}, sessionScopeWindow, 1)
	if err != nil || again.Session.Models[0] != "model-a" {
		t.Fatalf("snapshot was changed by its reader: %+v, %v", again, err)
	}
	cache.mu.Lock()
	original.expiresAt = time.Now().Add(-time.Millisecond)
	cache.mu.Unlock()
	if _, err := cache.listPage(owner, *first.NextCursor, nil); !errors.Is(err, ErrSessionExpired) {
		t.Fatalf("expired cursor result: %v", err)
	}
	first, err = cache.publish(owner, newSnapshot(), 1, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	for range maxSessionSnapshots {
		if _, err := cache.publish(owner, newSnapshot(), 1, 1, nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := cache.listPage(owner, *first.NextCursor, nil); !errors.Is(err, ErrSessionExpired) {
		t.Fatalf("evicted cursor result: %v", err)
	}
	oversize := newSnapshot()
	oversize.bytes = maxSessionSnapshotBytes + 1
	if _, err := cache.publish(owner, oversize, 1, 1, nil); !errors.Is(err, ErrSessionQueryBudget) {
		t.Fatalf("oversized snapshot did not fail closed: %v", err)
	}
}

func TestAnalyticsSessionsPageDefaultsAndSorts(t *testing.T) {
	st, db := openMonitoringTestStoreWithSQL(t)
	ctx := context.Background()
	if err := st.SaveModelPrices(ctx, map[string]store.ModelPrice{"explicit-zero-price": {PromptConfigured: true, CacheConfigured: true}}); err != nil {
		t.Fatal(err)
	}
	for i := range 26 {
		id := fmt.Sprintf("root-%02d", i)
		insertSessionFixtureEvent(t, db, sessionFixtureEvent{id: id, key: sessionFixtureKeyA, session: id, at: int64(i + 1)})
	}
	insertSessionFixtureEvent(t, db, sessionFixtureEvent{id: "zero-pricing", key: sessionFixtureKeyA, session: "root-00", at: 11, model: "explicit-zero-price"})
	svc := New(st)
	req := sessionFixtureRequest()
	recent, err := svc.AnalyticsSessions(ctx, req)
	if err != nil || len(recent.Rows) != defaultSessionPage || recent.NextCursor == nil || recent.Rows[0].LastMS != sessionFixtureMS+26 {
		t.Fatalf("default page/recent ranking: %+v, %v", recent, err)
	}
	for _, sort := range []string{"requests", "cost"} {
		req.Sort = new(sort)
		ranked, err := svc.AnalyticsSessions(ctx, req)
		if err != nil || ranked.Rows[0].Inclusive.Requests != 2 || ranked.Rows[0].Inclusive.PricedRequests != 1 || ranked.Rows[0].Inclusive.CostUSD == nil || *ranked.Rows[0].Inclusive.CostUSD != 0 {
			t.Fatalf("%s ranking or priced zero: %+v, %v", sort, ranked, err)
		}
	}
}

func TestSessionTimelineKeepsBothHoursInDSTFold(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	first := time.Date(2026, time.November, 1, 5, 30, 0, 0, time.UTC).UnixMilli()
	second := first + cubeHourMS
	window := AnalyticsSessionWindow{FromMS: first - cubeHourMS, ToMS: second + cubeHourMS}
	firstFrom, firstTo := sessionTimelineBucket(first, cubeHourMS, window, loc)
	secondFrom, secondTo := sessionTimelineBucket(second, cubeHourMS, window, loc)
	if firstTo != secondFrom || firstFrom >= first || first >= firstTo || secondFrom >= second || second >= secondTo {
		t.Fatalf("folded civil hour was merged or clipped: %d-%d and %d-%d", firstFrom, firstTo, secondFrom, secondTo)
	}
}

func TestSessionTimelineAdaptiveGranularityBySessionSpan(t *testing.T) {
	st, db := openMonitoringTestStoreWithSQL(t)
	ctx := t.Context()
	sevenDayWindow := AnalyticsSessionsRequest{
		FromMS: new(sessionFixtureMS),
		ToMS:   new(sessionFixtureMS + 7*24*cubeHourMS),
	}
	// Short 55s session inside a 7-day window should use 10s buckets (multiple buckets, not 1 day bucket).
	for _, offset := range []int64{2_000, 15_000, 35_000, 57_000} {
		insertSessionFixtureEvent(t, db, sessionFixtureEvent{
			id: fmt.Sprintf("short-%d", offset), key: sessionFixtureKeyA, session: "short-sess", at: offset,
		})
	}
	// 20-hour session inside a 7-day window should use 1-hour buckets (not 2 day buckets).
	for _, hr := range []int64{1, 5, 14, 21} {
		insertSessionFixtureEvent(t, db, sessionFixtureEvent{
			id: fmt.Sprintf("med-%d", hr), key: sessionFixtureKeyA, session: "med-sess", at: hr * cubeHourMS,
		})
	}
	// 4-day session should use civil day buckets.
	for _, day := range []int64{1, 5} {
		insertSessionFixtureEvent(t, db, sessionFixtureEvent{
			id: fmt.Sprintf("long-%d", day), key: sessionFixtureKeyA, session: "long-sess", at: day * 24 * cubeHourMS,
		})
	}
	svc := New(st)
	list, err := svc.AnalyticsSessions(ctx, sevenDayWindow)
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Rows) != 3 {
		t.Fatalf("rows = %d, want 3", len(list.Rows))
	}
	// Rows are sorted by recent: long-sess (day 5), med-sess (hr 21), short-sess (57s).
	longTL := oneSessionSection(t, svc, list.Rows[0].Ref, "timeline")
	medTL := oneSessionSection(t, svc, list.Rows[1].Ref, "timeline")
	shortTL := oneSessionSection(t, svc, list.Rows[2].Ref, "timeline")

	if len(shortTL.Timeline) != 4 || shortTL.Timeline[0].ToMS-shortTL.Timeline[0].FromMS != 10_000 {
		t.Fatalf("short 55s session expected 4 x 10s buckets, got %+v", shortTL.Timeline)
	}
	if len(medTL.Timeline) != 4 || medTL.Timeline[0].ToMS-medTL.Timeline[0].FromMS != cubeHourMS {
		t.Fatalf("20h session expected 4 x 1h buckets, got %+v", medTL.Timeline)
	}
	if len(longTL.Timeline) != 2 || longTL.Timeline[0].ToMS-longTL.Timeline[0].FromMS != 24*cubeHourMS {
		t.Fatalf("4d session expected 2 x 1d buckets, got %+v", longTL.Timeline)
	}
}

func TestAnalyticsSessionsClassifiesBlankClientCategoryReadOnly(t *testing.T) {
	st, db := openMonitoringTestStoreWithSQL(t)
	ctx := t.Context()
	rawUA := "omp/19.0.0 (private-device-token-do-not-expose)"
	ts := sessionFixtureMS + 1000
	if _, err := db.ExecContext(ctx, `insert into usage_events (
		request_id,event_hash,timestamp_ms,timestamp,provider,model,api_key_hash,session_id,parent_session_id,
		auth_file_snapshot,auth_index,access_token_sha256,source_hash,source,client_category,user_agent,failed,
		input_tokens,cached_tokens,total_tokens,created_at_ms
	) values (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		"req-omp-1", "hash-omp-1", ts, time.UnixMilli(ts).Format(time.RFC3339Nano), "openai", "gpt-5.2",
		sessionFixtureKeyA, "omp-session-root", "", "cred.json", "idx", sessionFixtureKeyA, sessionFixtureKeyA,
		"src", "", rawUA, false, 100, 50, 100, ts); err != nil {
		t.Fatal(err)
	}
	tsWB := sessionFixtureMS + 2000
	if _, err := db.ExecContext(ctx, `insert into usage_events (
		request_id,event_hash,timestamp_ms,timestamp,provider,model,api_key_hash,session_id,parent_session_id,
		auth_file_snapshot,auth_index,access_token_sha256,source_hash,source,client_category,user_agent,failed,
		input_tokens,cached_tokens,total_tokens,created_at_ms
	) values (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		"req-wb-1", "hash-wb-1", tsWB, time.UnixMilli(tsWB).Format(time.RFC3339Nano), "openai", "gpt-5.2",
		sessionFixtureKeyA, "wb-session-root", "", "cred.json", "idx", sessionFixtureKeyA, sessionFixtureKeyA,
		"src", "", "WorkBuddy/5.9.3 WorkBuddy/5.9.3 CLI/2.165.0", false, 100, 50, 100, tsWB); err != nil {
		t.Fatal(err)
	}

	svc := New(st)
	got, err := svc.AnalyticsSessions(ctx, sessionFixtureRequest())
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(got.Rows))
	}
	// Default sort is recent: WorkBuddy (ts+2000) first, OMP (ts+1000) second.
	if !reflect.DeepEqual(got.Rows[0].ClientCategories, []string{"workbuddy"}) ||
		!reflect.DeepEqual(got.Rows[1].ClientCategories, []string{"omp"}) {
		t.Fatalf("unexpected fallback categories: row0=%v row1=%v", got.Rows[0].ClientCategories, got.Rows[1].ClientCategories)
	}
	payload, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(payload), "private-device-token") || strings.Contains(string(payload), "5.9.3") {
		t.Fatalf("raw user_agent leaked into response: %s", string(payload))
	}

	// Verify historical rows were NOT mutated in SQLite.
	var persisted string
	if err := db.QueryRowContext(ctx, `select coalesce(client_category, '') from usage_events where event_hash = 'hash-omp-1'`).Scan(&persisted); err != nil {
		t.Fatal(err)
	}
	if persisted != "" {
		t.Fatalf("expected read-only query without DB mutation, got stored client_category=%q", persisted)
	}
}

func TestSessionDetailProjectsSafeCredentialsAndRedactsSensitiveFields(t *testing.T) {
	st, db := openMonitoringTestStoreWithSQL(t)
	const leakedToken = "sk-proj-AbCdEf1234567890AbCdEf1234567890"
	githubPat := "github_pat_" + strings.Repeat("a", 45)
	cpampToken := "cpamp_" + strings.Repeat("b", 36)
	sessToken := "sess-" + strings.Repeat("c", 36)
	// Two oversized providers with identical 128-byte head, identical total length,
	// and identical 128-byte tail, differing only in the middle byte.
	overProvHead := strings.Repeat("p", 140)
	overProvTail := strings.Repeat("q", 140)
	oversizedProviderMidA := overProvHead + "A" + overProvTail
	oversizedProviderMidB := overProvHead + "B" + overProvTail
	// Two oversized auth files (> 512 bytes) with identical 128-byte head, identical total length,
	// and identical 128-byte tail, differing only in the middle byte.
	overFileHead := strings.Repeat("f", 280)
	overFileTail := strings.Repeat("g", 280)
	oversizedFileMidA := overFileHead + "1" + overFileTail
	oversizedFileMidB := overFileHead + "2" + overFileTail
	for i, spec := range []struct {
		id, provider, authProvider, file, index, label, account string
	}{
		{
			id: "cred-custom-provider", provider: "anyrouter-custom", authProvider: "anyrouter-custom",
			file: "workbuddy-01.json", index: "7831f11b5c08a441", label: "seakee [CN]", account: "seakee@example.test",
		},
		{
			id: "cred-secret-redacted", provider: leakedToken, authProvider: leakedToken,
			file: leakedToken + ".json", index: sessionFixtureKeyA,
			label: "Bearer " + leakedToken, account: "root-session-id-leak",
		},
		{
			id: "cred-underscore-provider", provider: githubPat, authProvider: "",
			file: "raw-request-leak-file.json", index: "raw-request-leak-index",
			label: "RAW-REQUEST-leak-label", account: "prefix-raw-request-leak-account",
		},
		{
			id: "cred-sess-token-and-session-id", provider: sessToken, authProvider: sessToken,
			file: sessToken + ".json", index: "prefix-root-session-id-leak-suffix",
			label: sessToken, account: "root-session-id-leak",
		},
		{
			id: "cred-underscore-auth-provider", provider: "codex", authProvider: cpampToken,
			file: "safe-file-with-cpamp-prov.json", index: "aa11bb22cc33dd44",
			label: "Safe Label Under Redacted Provider", account: "",
		},
		{
			id: "cred-same-file-idx-a", provider: "codex", authProvider: "codex",
			file: "shared.json", index: "1111222233334444", label: "Shared File A", account: "",
		},
		{
			id: "cred-same-file-idx-b", provider: "codex", authProvider: "codex",
			file: "shared.json", index: "5555666677778888", label: "Shared File B", account: "",
		},
		{
			id: "cred-blank-provider-a", provider: "", authProvider: "",
			file: "", index: "blank-prov-idx-a", label: "Blank Prov A", account: "",
		},
		{
			id: "cred-blank-provider-b", provider: "", authProvider: "",
			file: "", index: "blank-prov-idx-b", label: "Blank Prov B", account: "",
		},
		// Two events sharing exact oversizedProviderMidA + same auth_index must merge (2 requests),
		// while oversizedProviderMidB with identical head/len/tail + same auth_index stays separate (1 request).
		{
			id: "cred-oversized-provider-a-1", provider: oversizedProviderMidA, authProvider: oversizedProviderMidA,
			file: "", index: "same-over-prov-idx", label: "Over Prov Mid A", account: "",
		},
		{
			id: "cred-oversized-provider-a-2", provider: oversizedProviderMidA, authProvider: oversizedProviderMidA,
			file: "", index: "same-over-prov-idx", label: "Over Prov Mid A", account: "",
		},
		{
			id: "cred-oversized-provider-b", provider: oversizedProviderMidB, authProvider: oversizedProviderMidB,
			file: "", index: "same-over-prov-idx", label: "Over Prov Mid B", account: "",
		},
		// Two oversized auth_files (> 512 bytes) with identical head/len/tail and same provider/index must stay separate.
		{
			id: "cred-oversized-file-a", provider: "codex", authProvider: "codex",
			file: oversizedFileMidA, index: "same-over-file-idx", label: "Over File Mid A", account: "",
		},
		{
			id: "cred-oversized-file-b", provider: "codex", authProvider: "codex",
			file: oversizedFileMidB, index: "same-over-file-idx", label: "Over File Mid B", account: "",
		},
		{
			id: "cred-codex-index", provider: "codex", authProvider: "codex",
			file: "", index: "e37bdf478d1b4244", label: "", account: "",
		},
	} {
		insertSessionFixtureEvent(t, db, sessionFixtureEvent{id: spec.id, key: sessionFixtureKeyA, session: "root-session-id-leak", credential: spec.file, at: int64(i+1) * 500})
		if _, err := db.ExecContext(t.Context(),
			`update usage_events set provider = ?, auth_provider_snapshot = ?, auth_file_snapshot = ?, auth_index = ?, auth_label_snapshot = ?, account_snapshot = ? where event_hash = ?`,
			spec.provider, spec.authProvider, spec.file, spec.index, spec.label, spec.account, spec.id); err != nil {
			t.Fatal(err)
		}
	}
	svc := New(st)
	list, err := svc.AnalyticsSessions(t.Context(), sessionFixtureRequest())
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Rows) != 1 {
		t.Fatalf("want 1 session, got %d", len(list.Rows))
	}
	composition, err := svc.AnalyticsSessionDetail(t.Context(), AnalyticsSessionDetailRequest{SessionRef: list.Rows[0].Ref, Section: "composition", Limit: new(50)})
	if err != nil {
		t.Fatal(err)
	}
	requests, err := svc.AnalyticsSessionDetail(t.Context(), AnalyticsSessionDetailRequest{SessionRef: list.Rows[0].Ref, Section: "requests", Limit: new(50)})
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal([]any{composition, requests})
	if err != nil {
		t.Fatal(err)
	}
	body := string(payload)
	lowerBody := strings.ToLower(body)
	for _, forbidden := range []string{
		strings.ToLower(leakedToken),
		strings.ToLower(githubPat),
		strings.ReplaceAll(strings.ToLower(githubPat), "_", "-"),
		strings.ToLower(cpampToken),
		strings.ReplaceAll(strings.ToLower(cpampToken), "_", "-"),
		strings.ToLower(sessToken),
		"raw-request-",
		"root-session-id-leak",
		strings.ToLower(sessionFixtureKeyA),
		strings.Repeat("p", 40),
		strings.Repeat("f", 40),
	} {
		if strings.Contains(lowerBody, forbidden) {
			t.Fatalf("sensitive or oversized value %q escaped in session detail payload: %s", forbidden, body)
		}
	}

	var credRows []AnalyticsSessionCompositionRow
	for _, item := range composition.Composition {
		if item.Dimension == "credential" {
			credRows = append(credRows, item)
		}
	}
	// 15 events across 14 distinct credential identities (oversizedProviderMidA has 2 identical events).
	if len(credRows) != 14 {
		t.Fatalf("want 14 distinct credential composition rows, got %d (%+v)", len(credRows), credRows)
	}
	byLabel := map[string]AnalyticsSessionCompositionRow{}
	var fallbackRows int
	for _, item := range credRows {
		if item.Label == "—" {
			t.Fatalf("distinct credentials collapsed into empty fallback row: %+v", credRows)
		}
		if strings.HasPrefix(item.Label, "Credential ") {
			fallbackRows++
			continue
		}
		byLabel[item.Label] = item
	}
	if fallbackRows != 3 {
		t.Fatalf("want 3 fully redacted fallback Credential rows, got %d (%+v)", fallbackRows, credRows)
	}
	customRow, ok := byLabel["seakee [CN]"]
	if !ok || customRow.Provider != "anyrouter-custom" || customRow.CredentialID != "workbuddy-01.json" || customRow.AuthIndex != "7831f11b5c08a441" {
		t.Fatalf("custom provider concrete credential mismatch: %+v", credRows)
	}
	if row, ok := byLabel["Safe Label Under Redacted Provider"]; !ok || row.Provider != "" || row.AuthIndex != "aa11bb22cc33dd44" {
		t.Fatalf("redacted auth_provider_snapshot should clear provider while preserving safe metadata: %+v", row)
	}
	if row, ok := byLabel["Over Prov Mid A"]; !ok || row.Metrics.Requests != 2 || row.Provider != "" {
		t.Fatalf("identical oversized provider rows should merge into 2 requests with cleared provider, got %+v", row)
	}
	for _, label := range []string{
		"Shared File A", "Shared File B", "Blank Prov A", "Blank Prov B",
		"Over Prov Mid B", "Over File Mid A", "Over File Mid B",
	} {
		row, ok := byLabel[label]
		if !ok || row.Metrics.Requests != 1 {
			t.Fatalf("expected isolated credential row %q with 1 request, got %+v", label, credRows)
		}
	}
	if row, ok := byLabel["e37bdf478d1b4244"]; !ok || row.Provider != "codex" || row.CredentialID != "e37bdf478d1b4244" {
		t.Fatalf("codex index-only credential mismatch: %+v", credRows)
	}
}

func TestSessionDisplayCandidateBoundsAndDetachesBackingStorage(t *testing.T) {
	if got := sessionDisplayCandidate(strings.Repeat("a", maxSessionDisplayBytes+1)); got != "" {
		t.Fatalf("expected oversized candidate to be dropped, got len=%d", len(got))
	}
	padded := strings.Repeat(" ", 4096) + "codex" + strings.Repeat(" ", 4096)
	got := sessionDisplayCandidate(padded)
	if got != "codex" {
		t.Fatalf("got %q, want %q", got, "codex")
	}
	// Cloning must not retain a slice pointer inside padded's backing array.
	gotPtr := uintptr(unsafe.Pointer(unsafe.StringData(got)))
	basePtr := uintptr(unsafe.Pointer(unsafe.StringData(padded)))
	if gotPtr >= basePtr && gotPtr < basePtr+uintptr(len(padded)) {
		t.Fatalf("sessionDisplayCandidate retained backing array of padded string (%x within [%x, %x))", gotPtr, basePtr, basePtr+uintptr(len(padded)))
	}
}

func TestAnalyticsSessionsRejectsOverBudgetCredentialIdentityBytes(t *testing.T) {
	t.Run("single field over per-field identity cap", func(t *testing.T) {
		st, db := openMonitoringTestStoreWithSQL(t)
		insertSessionFixtureEvent(t, db, sessionFixtureEvent{id: "huge-field", key: sessionFixtureKeyA, session: "root-huge-field", at: 1000})
		huge := strings.Repeat("x", 70*1024)
		if _, err := db.ExecContext(t.Context(),
			`update usage_events set auth_file_snapshot = ?, auth_index = 'idx-1' where event_hash = 'huge-field'`, huge); err != nil {
			t.Fatal(err)
		}
		svc := New(st)
		if _, err := svc.AnalyticsSessions(t.Context(), sessionFixtureRequest()); !errors.Is(err, ErrSessionQueryBudget) {
			t.Fatalf("expected ErrSessionQueryBudget for >64KiB identity field, got %v", err)
		}
	})

	t.Run("aggregate oversized identity bytes over scan budget", func(t *testing.T) {
		st, db := openMonitoringTestStoreWithSQL(t)
		large := strings.Repeat("y", 60*1024)
		for i := range 80 {
			id := fmt.Sprintf("agg-%d", i)
			insertSessionFixtureEvent(t, db, sessionFixtureEvent{id: id, key: sessionFixtureKeyA, session: "root-agg-budget", at: int64(i+1) * 50})
			if _, err := db.ExecContext(t.Context(),
				`update usage_events set auth_file_snapshot = ?, auth_index = 'idx-1' where event_hash = ?`, large, id); err != nil {
				t.Fatal(err)
			}
		}
		svc := New(st)
		if _, err := svc.AnalyticsSessions(t.Context(), sessionFixtureRequest()); !errors.Is(err, ErrSessionQueryBudget) {
			t.Fatalf("expected ErrSessionQueryBudget for >4MiB aggregate oversized identities, got %v", err)
		}
	})
}

func TestAnalyticsSessionDetailFullRetentionScope(t *testing.T) {
	st, db := openMonitoringTestStoreWithSQL(t)
	ctx := t.Context()
	const (
		rootID       = "full-ret-root"
		childID      = "full-ret-child"
		grandchildID = "full-ret-grandchild"
	)
	// Window is [sessionFixtureMS, sessionFixtureMS+10_000].
	// Root runs BEFORE window; child runs INSIDE window; grandchild runs AFTER window;
	// another key uses identical session IDs and must never leak into key A's tree.
	for _, ev := range []sessionFixtureEvent{
		{id: "pre-root", key: sessionFixtureKeyA, session: rootID, at: -7_200_000, model: "claude-sonnet-4-5"},
		{id: "in-child", key: sessionFixtureKeyA, session: childID, parent: rootID, at: 2_000, model: "claude-sonnet-4-5"},
		{id: "post-grand", key: sessionFixtureKeyA, session: grandchildID, parent: childID, at: 7_200_000, model: "claude-opus-4-5"},
		{id: "other-key-root", key: sessionFixtureKeyB, session: rootID, at: 1_500, model: "gpt-5"},
		{id: "other-key-child", key: sessionFixtureKeyB, session: childID, parent: rootID, at: 2_500, model: "gpt-5"},
	} {
		insertSessionFixtureEvent(t, db, ev)
	}

	svc := New(st)
	req := sessionFixtureRequest()
	req.Filters = &Filters{APIKeyHashes: []string{sessionFixtureKeyA}}
	list, err := svc.AnalyticsSessions(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Rows) != 1 || list.Rows[0].Inclusive.Requests != 1 || list.Rows[0].Own.Requests != 0 {
		t.Fatalf("unexpected windowed list row: %+v", list.Rows)
	}
	ref := list.Rows[0].Ref

	// Event inserted after snapshot creation must remain excluded by snapshot watermark.
	insertSessionFixtureEvent(t, db, sessionFixtureEvent{
		id: "after-watermark", key: sessionFixtureKeyA, session: childID, parent: rootID, at: 9_000_000,
	})

	// Invalid scope_mode is rejected with 400 ErrSessionRequest.
	if _, err := svc.AnalyticsSessionDetail(ctx, AnalyticsSessionDetailRequest{
		SessionRef: ref, Section: "tree", ScopeMode: "all_time",
	}); !errors.Is(err, ErrSessionRequest) {
		t.Fatalf("invalid scope_mode error = %v, want ErrSessionRequest", err)
	}

	// Default window scope sees only the single in-window child event.
	winDetail, err := svc.AnalyticsSessionDetail(ctx, AnalyticsSessionDetailRequest{
		SessionRef: ref, Section: "requests", Limit: new(1),
	})
	if err != nil {
		t.Fatal(err)
	}
	if winDetail.ScopeMode != sessionScopeWindow || winDetail.Total != 1 || winDetail.Session.Inclusive.Requests != 1 {
		t.Fatalf("unexpected window detail: %+v", winDetail)
	}

	// Full-retention scope expands to all 3 retained events across root/child/grandchild
	// strictly under Key A and up to snapshot watermark (excluding after-watermark and Key B).
	fullTree, err := svc.AnalyticsSessionDetail(ctx, AnalyticsSessionDetailRequest{
		SessionRef: ref, Section: "tree", ScopeMode: sessionScopeFullRetention,
	})
	if err != nil {
		t.Fatal(err)
	}
	if fullTree.ScopeMode != sessionScopeFullRetention || fullTree.Total != 3 ||
		fullTree.Session.Inclusive.Requests != 3 || fullTree.Session.Own.Requests != 1 ||
		fullTree.Session.ChildCount != 2 || fullTree.Session.Inclusive.TotalTokens != 300 {
		t.Fatalf("unexpected full_retention tree: %+v", fullTree)
	}
	if fullTree.Window == nil || fullTree.Window.FromMS != sessionFixtureMS-7_200_000 || fullTree.Window.ToMS != sessionFixtureMS+7_200_000+1 {
		t.Fatalf("unexpected full_retention window: %+v", fullTree.Window)
	}
	if fullTree.Coverage == nil || fullTree.Coverage.RetainedRequests != 3 || fullTree.Coverage.IsTruncatedByRetention || fullTree.Coverage.RetentionStartMS == nil {
		t.Fatalf("unexpected full_retention coverage: %+v", fullTree.Coverage)
	}

	// Subsequent section + pagination served from lazy per-root cache with isolated cursors.
	fullReqs1, err := svc.AnalyticsSessionDetail(ctx, AnalyticsSessionDetailRequest{
		SessionRef: ref, Section: "requests", ScopeMode: sessionScopeFullRetention, Limit: new(2),
	})
	if err != nil || fullReqs1.Total != 3 || len(fullReqs1.Requests) != 2 || fullReqs1.NextCursor == nil {
		t.Fatalf("full_retention requests page 1: %+v, %v", fullReqs1, err)
	}
	if _, err := svc.AnalyticsSessionDetail(ctx, AnalyticsSessionDetailRequest{
		SessionRef: ref, Section: "requests", ScopeMode: sessionScopeWindow, Cursor: fullReqs1.NextCursor, Limit: new(2),
	}); !errors.Is(err, ErrSessionExpired) {
		t.Fatalf("full_retention cursor accepted in window scope: %v", err)
	}
	fullReqs2, err := svc.AnalyticsSessionDetail(ctx, AnalyticsSessionDetailRequest{
		SessionRef: ref, Section: "requests", ScopeMode: sessionScopeFullRetention, Cursor: fullReqs1.NextCursor, Limit: new(2),
	})
	if err != nil || len(fullReqs2.Requests) != 1 || fullReqs2.NextCursor != nil {
		t.Fatalf("full_retention requests page 2: %+v, %v", fullReqs2, err)
	}
}

func TestAnalyticsSessionDetailFullRetentionPreservesWindowRedactions(t *testing.T) {
	st, db := openMonitoringTestStoreWithSQL(t)
	ctx := t.Context()
	const (
		rootA = "redaction-root-alpha"
		rootB = "secret-other-root-98765"
	)
	// Two disconnected roots in the window; root A's model label embeds root B's ID.
	// Both window and full_retention detail must redact root B's ID consistently.
	for _, ev := range []sessionFixtureEvent{
		{id: "ra-1", key: sessionFixtureKeyA, session: rootA, at: 1_000, model: "model-" + rootB},
		{id: "rb-1", key: sessionFixtureKeyA, session: rootB, at: 2_000, model: "claude-sonnet-4-5"},
	} {
		insertSessionFixtureEvent(t, db, ev)
	}

	svc := New(st)
	list, err := svc.AnalyticsSessions(ctx, sessionFixtureRequest())
	if err != nil {
		t.Fatal(err)
	}
	var refA string
	for _, row := range list.Rows {
		if row.FirstMS == sessionFixtureMS+1_000 {
			refA = row.Ref
			break
		}
	}
	if refA == "" {
		t.Fatalf("root A not found in list: %+v", list.Rows)
	}

	winDetail, err := svc.AnalyticsSessionDetail(ctx, AnalyticsSessionDetailRequest{
		SessionRef: refA, Section: "requests", ScopeMode: sessionScopeWindow,
	})
	if err != nil {
		t.Fatal(err)
	}
	fullDetail, err := svc.AnalyticsSessionDetail(ctx, AnalyticsSessionDetailRequest{
		SessionRef: refA, Section: "requests", ScopeMode: sessionScopeFullRetention,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(winDetail.Requests) != 1 || winDetail.Requests[0].Model != "" {
		t.Fatalf("window detail leaked disconnected root ID: %+v", winDetail.Requests)
	}
	if len(fullDetail.Requests) != 1 || fullDetail.Requests[0].Model != "" {
		t.Fatalf("full_retention detail leaked disconnected root ID: %+v", fullDetail.Requests)
	}
}

func TestAnalyticsSessionsWindowSpanBoundary(t *testing.T) {
	st, db := openMonitoringTestStoreWithSQL(t)
	insertSessionFixtureEvent(t, db, sessionFixtureEvent{
		id: "span", key: sessionFixtureKeyA, session: "span-boundary-root", at: 1,
	})
	svc := New(st)
	from := sessionFixtureMS
	const capMS = int64(366 * 24 * time.Hour / time.Millisecond)
	to := from + capMS
	req := AnalyticsSessionsRequest{FromMS: &from, ToMS: &to}
	got, err := svc.AnalyticsSessions(t.Context(), req)
	if err != nil || got == nil || got.Total != 1 {
		t.Fatalf("366-day window: %+v, %v", got, err)
	}
	to++
	if got, err := svc.AnalyticsSessions(t.Context(), req); got != nil || !errors.Is(err, ErrSessionRequest) {
		t.Fatalf("366 days + 1 ms: %+v, %v", got, err)
	}
}

func TestSessionRedactionMatcherSharedAcrossConcurrentProjections(t *testing.T) {
	graph := &sessionGraph{nodes: map[usageeventrepo.SessionIdentity]*sessionNode{
		{KeyDigest: sessionFixtureKeyA, SessionID: "ab"}:            {},
		{KeyDigest: sessionFixtureKeyA, SessionID: "prefix00one"}:   {},
		{KeyDigest: sessionFixtureKeyA, SessionID: "prefix00two"}:   {},
		{KeyDigest: sessionFixtureKeyA, SessionID: "prefix00three"}: {},
	}}
	matcher := newSessionRedactionMatcher(graph, nil, [32]byte{1})
	cases := []struct {
		name      string
		value     string
		budget    int
		wantMatch bool
		wantErr   error
	}{
		{name: "exact_zero_budget", value: "prefix00two", budget: 0, wantMatch: true},
		{name: "short_budget_exhausted", value: "xxabzz", budget: 2, wantErr: ErrSessionQueryBudget},
		{name: "short_embedded", value: "xxabzz", budget: 3, wantMatch: true},
		{name: "prefix_embedded", value: "xxprefix00twozz", budget: 200, wantMatch: true},
		{name: "negative", value: "prefix00zzz", budget: 200, wantMatch: false},
		{name: "unicode_long_value", value: strings.ToLower(strings.Repeat("ⱥ", 80) + "prefix00two"), budget: 500, wantMatch: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rem := tc.budget
			matched, err := matcher.matches(tc.value, &rem)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("matches(%q) err = %v, want %v", tc.value, err, tc.wantErr)
			}
			if matched != tc.wantMatch {
				t.Fatalf("matches(%q) = %v, want %v", tc.value, matched, tc.wantMatch)
			}
		})
	}
}

func TestAnalyticsSessionRequestRefsStayOpaqueAndStableWithinScope(t *testing.T) {
	st, db := openMonitoringTestStoreWithSQL(t)
	ctx := t.Context()
	for _, ev := range []sessionFixtureEvent{
		{id: "r1-root", key: sessionFixtureKeyA, session: "secret-root-alpha-999", at: 1_000},
		{id: "r1-child", key: sessionFixtureKeyA, session: "secret-child-alpha-888", parent: "secret-root-alpha-999", at: 2_000},
		{id: "r1-child-tie", key: sessionFixtureKeyA, session: "secret-child-alpha-888", parent: "secret-root-alpha-999", at: 2_000},
		{id: "r2-root", key: sessionFixtureKeyA, session: "secret-root-beta-777", at: 3_000},
		{id: "r2-root-2", key: sessionFixtureKeyA, session: "secret-root-beta-777", at: 4_000},
	} {
		insertSessionFixtureEvent(t, db, ev)
	}
	svc := New(st)
	list1, err := svc.AnalyticsSessions(ctx, sessionFixtureRequest())
	if err != nil || len(list1.Rows) != 2 {
		t.Fatalf("list1 = %+v, err = %v", list1, err)
	}

	seenRefs := make(map[string]struct{})
	var firstRootWinRefs []string
	for idx, row := range list1.Rows {
		detailA, err := svc.AnalyticsSessionDetail(ctx, AnalyticsSessionDetailRequest{
			SessionRef: row.Ref, Section: "requests", ScopeMode: sessionScopeWindow,
		})
		if err != nil {
			t.Fatal(err)
		}
		detailB, err := svc.AnalyticsSessionDetail(ctx, AnalyticsSessionDetailRequest{
			SessionRef: row.Ref, Section: "requests", ScopeMode: sessionScopeWindow,
		})
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(detailA.Requests, detailB.Requests) {
			t.Fatalf("repeated reads diverged: %+v vs %+v", detailA.Requests, detailB.Requests)
		}
		payload, _ := json.Marshal(detailA)
		for _, forbidden := range []string{"secret-root-alpha-999", "secret-child-alpha-888", "secret-root-beta-777", sessionFixtureKeyA} {
			if strings.Contains(string(payload), forbidden) {
				t.Fatalf("payload leaked raw identifier %q", forbidden)
			}
		}
		for _, req := range detailA.Requests {
			if len(req.Ref) != sessionTokenLength {
				t.Fatalf("unexpected ref length %d (%q)", len(req.Ref), req.Ref)
			}
			decoded, decErr := base64.RawURLEncoding.DecodeString(req.Ref)
			if decErr != nil || len(decoded) != 18 {
				t.Fatalf("invalid opaque ref %q: len=%d err=%v", req.Ref, len(decoded), decErr)
			}
			if _, dup := seenRefs[req.Ref]; dup {
				t.Fatalf("duplicate request ref %q across snapshot", req.Ref)
			}
			seenRefs[req.Ref] = struct{}{}
			if idx == 0 {
				firstRootWinRefs = append(firstRootWinRefs, req.Ref)
			}
		}
	}

	fullDetail, err := svc.AnalyticsSessionDetail(ctx, AnalyticsSessionDetailRequest{
		SessionRef: list1.Rows[0].Ref, Section: "requests", ScopeMode: sessionScopeFullRetention,
	})
	if err != nil {
		t.Fatal(err)
	}
	for i, req := range fullDetail.Requests {
		if i < len(firstRootWinRefs) && req.Ref == firstRootWinRefs[i] {
			t.Fatalf("full_retention reused window request ref %q", req.Ref)
		}
	}

	list2, err := svc.AnalyticsSessions(ctx, sessionFixtureRequest())
	if err != nil {
		t.Fatal(err)
	}
	detail2, err := svc.AnalyticsSessionDetail(ctx, AnalyticsSessionDetailRequest{
		SessionRef: list2.Rows[0].Ref, Section: "requests", ScopeMode: sessionScopeWindow,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, req := range detail2.Requests {
		if _, reused := seenRefs[req.Ref]; reused {
			t.Fatalf("fresh snapshot reused request ref %q", req.Ref)
		}
	}
}

func TestBuildAnalyticsFilterRejectsCartesianLineageExplosion(t *testing.T) {
	st, _ := openMonitoringTestStoreWithSQL(t)
	ctx := t.Context()
	cred := lineageFixtureCredential{
		provider:  "codex",
		oldFile:   "old-0.json",
		oldIndex:  "old-idx-0",
		newFile:   "f-0.json",
		newIndex:  "idx-0",
		account:   "user@example.com",
		workspace: "ws-0",
	}
	seedMonitoringLink(t, st, cred.link(1000, 2000))

	svc := New(st)
	makeSlice := func(prefix string, n int) []string {
		out := make([]string, n)
		for i := range n {
			out[i] = fmt.Sprintf("%s-%d", prefix, i)
		}
		return out
	}

	// Exact boundary: 32 * 64 = 2048 targets is allowed.
	if _, _, err := svc.buildAnalyticsFilter(ctx, store.AnalyticsFilter{
		AuthFiles:   makeSlice("f", 32),
		AuthIndices: makeSlice("idx", 64),
	}); err != nil {
		t.Fatalf("expected 2048 lineage targets to succeed, got %v", err)
	}

	// Over boundary: 3 * 683 = 2049 targets must fail fast with ErrAnalyticsQueryLimitExceeded.
	if _, _, err := svc.buildAnalyticsFilter(ctx, store.AnalyticsFilter{
		AuthFiles:   makeSlice("f", 3),
		AuthIndices: makeSlice("idx", 683),
	}); !errors.Is(err, ErrAnalyticsQueryLimitExceeded) {
		t.Fatalf("expected ErrAnalyticsQueryLimitExceeded for 2049 lineage targets, got %v", err)
	}
}

func TestFullRetentionExpiresOnRetentionAndPriceMutationsAndRedactsRequestID(t *testing.T) {
	ctx := context.Background()
	st := newMonitoringTestStore(t)
	base := time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC).UnixMilli()
	if err := st.SaveModelPrices(ctx, map[string]store.ModelPrice{
		"gpt-5": {Prompt: 2, Completion: 8, PromptConfigured: true, CompletionConfigured: true},
	}); err != nil {
		t.Fatalf("SaveModelPrices: %v", err)
	}

	ev1 := monitoringEvent("sess-gen-1", base+1000, "gpt-5", "a1", "s1", false, 1000, 500, 0, 0, 1500, nil)
	ev1.APIKeyHash = sessionFixtureKeyA
	ev1.SessionID = "sess-root-gen"
	ev1.RequestID = "req42"
	ev1.Provider = "my-custom-provider"
	ev1.AuthProviderSnapshot = "my-custom-provider"
	ev1.AccountSnapshot = "acct-req42@example.test"

	longReqID := "req_long_" + strings.Repeat("x", 140)
	ev2 := monitoringEvent("sess-gen-2", base+2000, "gpt-5", "a1", "s1", false, 1000, 500, 0, 0, 1500, nil)
	ev2.APIKeyHash = sessionFixtureKeyA
	ev2.SessionID = "sess-root-gen"
	ev2.RequestID = longReqID
	ev2.Provider = "my-custom-provider"
	ev2.AuthProviderSnapshot = "my-custom-provider"
	ev2.AccountSnapshot = "acct-" + longReqID + "@example.com"

	if _, err := st.UsageEvents.InsertBatch(ctx, []model.UsageEvent{ev1, ev2}); err != nil {
		t.Fatalf("InsertBatch: %v", err)
	}

	svc := New(st)
	fromMS, toMS := base, base+3600_000
	listResp, err := svc.AnalyticsSessions(ctx, AnalyticsSessionsRequest{FromMS: &fromMS, ToMS: &toMS})
	if err != nil || len(listResp.Rows) != 1 {
		t.Fatalf("AnalyticsSessions failed: err=%v rows=%d", err, len(listResp.Rows))
	}
	ref := listResp.Rows[0].Ref

	// Verify both 5-byte ("req42") and 149-byte real request_ids are redacted from display labels
	// in BOTH window and full_retention scopes while custom provider remains intact.
	for _, scopeMode := range []string{sessionScopeWindow, sessionScopeFullRetention} {
		detailComp, err := svc.AnalyticsSessionDetail(ctx, AnalyticsSessionDetailRequest{
			SessionRef: ref,
			Section:    sessionSectionComposition,
			ScopeMode:  scopeMode,
		})
		if err != nil {
			t.Fatalf("%s composition detail: %v", scopeMode, err)
		}
		foundCustomProvider := false
		for _, row := range detailComp.Composition {
			if strings.Contains(row.Label, "req42") ||
				strings.Contains(row.Account, "req42") ||
				strings.Contains(row.Label, longReqID) ||
				strings.Contains(row.Account, longReqID) {
				t.Fatalf("%s scope leaked raw request_id into session composition row: %+v", scopeMode, row)
			}
			if row.Dimension == "credential" && row.Provider == "my-custom-provider" {
				foundCustomProvider = true
			}
		}
		if !foundCustomProvider {
			t.Fatalf("%s scope expected custom provider label to be preserved, got %+v", scopeMode, detailComp.Composition)
		}
	}

	// Updating model_prices must invalidate cached full_retention with ErrSessionExpired (409).
	if err := st.SaveModelPrices(ctx, map[string]store.ModelPrice{
		"gpt-5": {Prompt: 4, Completion: 12, PromptConfigured: true, CompletionConfigured: true},
	}); err != nil {
		t.Fatalf("SaveModelPrices update: %v", err)
	}
	if _, err := svc.AnalyticsSessionDetail(ctx, AnalyticsSessionDetailRequest{
		SessionRef: ref,
		Section:    sessionSectionTree,
		ScopeMode:  sessionScopeFullRetention,
	}); !errors.Is(err, ErrSessionExpired) {
		t.Fatalf("expected ErrSessionExpired after price mutation, got %v", err)
	}

	// Re-acquire snapshot, then delete an event row: full_retention must expire with ErrSessionExpired.
	listResp2, err := svc.AnalyticsSessions(ctx, AnalyticsSessionsRequest{FromMS: &fromMS, ToMS: &toMS})
	if err != nil || len(listResp2.Rows) != 1 {
		t.Fatalf("AnalyticsSessions #2 failed: err=%v", err)
	}
	delRes, err := st.SQLDB().ExecContext(ctx, `delete from usage_events where id = (select max(id) from usage_events)`)
	if err != nil {
		t.Fatalf("delete usage_event: %v", err)
	}
	if n, _ := delRes.RowsAffected(); n != 1 {
		t.Fatalf("expected 1 deleted usage_event row, got %d", n)
	}
	if _, err := svc.AnalyticsSessionDetail(ctx, AnalyticsSessionDetailRequest{
		SessionRef: listResp2.Rows[0].Ref,
		Section:    sessionSectionTree,
		ScopeMode:  sessionScopeFullRetention,
	}); !errors.Is(err, ErrSessionExpired) {
		t.Fatalf("expected ErrSessionExpired after retention delete, got %v", err)
	}
}

func TestCubeBucketMSHandlesSantiagoAndLordHoweDST(t *testing.T) {
	if santiago, err := time.LoadLocation("America/Santiago"); err == nil {
		// 2025-09-07 skips 00:00 -> 01:00 (-03:00 = 04:00Z).
		ts := time.Date(2025, 9, 7, 1, 30, 0, 0, santiago).UnixMilli()
		want := time.Date(2025, 9, 7, 1, 0, 0, 0, santiago).UnixMilli()
		if got := cubeBucketMS(ts, cubeGranularityDay, santiago); got != want {
			t.Fatalf("Santiago midnight spring-forward day bucket = %d, want %d", got, want)
		}
	}
	if lordHowe, err := time.LoadLocation("Australia/Lord_Howe"); err == nil {
		// Fall-back: 2025-04-05T15:15:00Z (01:45 +10:30) stays in [15:00Z, 15:30Z), separate from 14:00Z (+11:00).
		fbTS := time.Date(2025, 4, 5, 15, 15, 0, 0, time.UTC).UnixMilli()
		fbWant := time.Date(2025, 4, 5, 15, 0, 0, 0, time.UTC).UnixMilli()
		if got := cubeBucketMS(fbTS, cubeGranularityHour, lordHowe); got != fbWant {
			t.Fatalf("Lord Howe fall-back hour bucket = %s, want %s", time.UnixMilli(got).UTC(), time.UnixMilli(fbWant).UTC())
		}
		// Spring-forward: 2025-10-04T15:40:00Z (02:40 +11:00) starts at real 15:30Z, not phantom 15:00Z.
		sfTS := time.Date(2025, 10, 4, 15, 40, 0, 0, time.UTC).UnixMilli()
		sfWant := time.Date(2025, 10, 4, 15, 30, 0, 0, time.UTC).UnixMilli()
		if got := cubeBucketMS(sfTS, cubeGranularityHour, lordHowe); got != sfWant {
			t.Fatalf("Lord Howe spring-forward hour bucket = %s, want %s", time.UnixMilli(got).UTC(), time.UnixMilli(sfWant).UTC())
		}
	}
}
