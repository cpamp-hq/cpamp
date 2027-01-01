package usageevent

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	sqliterepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/sqlite"
)

func TestSessionAncestorEdgesVisitOnlySameKeyClosure(t *testing.T) {
	for _, indexed := range []bool{false, true} {
		t.Run(fmt.Sprintf("indexed=%t", indexed), func(t *testing.T) {
			db := newSessionAncestorFixture(t)
			if indexed {
				if err := sqliterepo.RunDerivedStartupMaintenance(t.Context(), db); err != nil {
					t.Fatal(err)
				}
			}
			key, otherKey := strings.Repeat("a", 64), strings.Repeat("b", 64)
			leaf := SessionIdentity{key, "Leaf"}
			branch := SessionIdentity{key, " Branch "}
			peer := SessionIdentity{key, "Peer"}
			other := SessionIdentity{otherKey, "Other"}
			unsafe := SessionIdentity{key, "Unsafe"}
			const watermark = int64(14)
			for _, row := range []struct {
				id, timestamp int64
				digest, child string
				parent        any
			}{
				{1, 100, "\u2003" + strings.ToUpper(key) + "\t", leaf.SessionID, branch.SessionID},
				{2, 100, key, leaf.SessionID, peer.SessionID},
				{3, 1, key, branch.SessionID, leaf.SessionID}, // old edge closing a cycle
				{4, 200, key, branch.SessionID, "missing"},    // conflicting declaration after activity
				{5, 2, key, peer.SessionID, "\u2003\t"},       // blank is a root declaration
				{6, 3, otherKey, other.SessionID, nil},
				{7, 3, key, unsafe.SessionID, strings.Repeat("p", maxSessionIDBytes+1)},
				{8, 3, key, "Branch", "wrong-spacing"},
				{9, 3, key, "leaf", "wrong-case"},
				{10, 3, otherKey, leaf.SessionID, "wrong-key"},
				{11, 3, otherKey, "missing", "wrong-key-parent"},
				{12, 3, key, other.SessionID, "wrong-tuple"},
				{13, 3, key + "\x00", leaf.SessionID, "invalid-digest"},
				{14, 3, key, "Leaf\x00suffix", "wrong-session"},
				{15, 1, key, leaf.SessionID, "above-watermark"},
			} {
				insertSessionAncestorFixtureRow(t, db, row.id, row.timestamp, row.digest, row.child, row.parent)
			}
			tx := beginSessionAncestorFixture(t, db)
			// Duplicate seeds and enough distinct seeds to cross a tuple batch.
			seeds := []SessionIdentity{leaf, leaf, unsafe}
			for i := range sessionAncestorBatchSize {
				seeds = append(seeds, SessionIdentity{key, fmt.Sprintf("absent-%d", i)})
			}
			seeds = append(seeds, other)
			want := map[SessionEdge]bool{
				{Identity: leaf, ParentID: branch.SessionID}: true,
				{Identity: leaf, ParentID: peer.SessionID}:   true,
				{Identity: branch, ParentID: leaf.SessionID}: true,
				{Identity: branch, ParentID: "missing"}:      true,
				{Identity: peer}:                             true,
				{Identity: other}:                            true,
				{Identity: unsafe, InvalidParent: true}:      true,
			}
			err := StreamSessionAncestorEdgesTx(t.Context(), tx, watermark, seeds, func(edge SessionEdge) error {
				if !want[edge] {
					t.Fatalf("unexpected or repeated declaration: %+v", edge)
				}
				delete(want, edge)
				return nil
			})
			if err != nil || len(want) != 0 {
				t.Fatalf("closure error = %v; missing declarations = %v", err, want)
			}
		})
	}
}

func TestSessionAncestorIndexDeferredAndSeeksByTupleAndWatermark(t *testing.T) {
	ctx := t.Context()
	db := newSessionAncestorFixture(t)
	key := strings.Repeat("a", 64)
	insertSessionAncestorFixtureRow(t, db, 1, 1, key, "retained", nil)
	if err := sqliterepo.RunDerivedStartupMaintenance(ctx, db); err != nil {
		t.Fatal(err)
	}
	var exists bool
	if err := db.QueryRowContext(ctx, `select exists(select 1 from sqlite_master where type = 'index' and name = ?)`, sessionAncestorIndex).Scan(&exists); err != nil || exists {
		t.Fatalf("index created at startup on non-empty usage_events: exists = %t, error = %v", exists, err)
	}
	plan, err := sqliterepo.ReadDerivedMaintenancePlan(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	eligible := false
	for _, name := range plan.OnlineIndexes {
		eligible = eligible || name == sessionAncestorIndex
	}
	if !eligible {
		t.Fatalf("session index not eligible for online preparation: %+v", plan)
	}
	if err := sqliterepo.PrepareSingleDerivedIndex(ctx, db, sessionAncestorIndex); err != nil {
		t.Fatal(err)
	}
	rows, err := db.QueryContext(ctx, "explain query plan "+sessionAncestorBatchQuery(2), key, "retained", key, "other", int64(1), 2)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var details []string
	var tupleSeek, tableScan bool
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		details = append(details, detail)
		tupleSeek = tupleSeek || (strings.Contains(detail, "SEARCH usage_events USING INDEX "+sessionAncestorIndex) &&
			strings.Contains(detail, "<expr>=? AND <expr>=? AND id<?"))
		tableScan = tableScan || strings.Contains(detail, "SCAN usage_events")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !tupleSeek || tableScan {
		t.Fatalf("want tuple and watermark seeks, got %v", details)
	}
}

func TestSessionAncestorBudgetChargesOnlySelectedDeclarations(t *testing.T) {
	db := newSessionAncestorFixture(t)
	if err := sqliterepo.RunDerivedStartupMaintenance(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	key := strings.Repeat("a", 64)
	insertSessionAncestorFixtureRow(t, db, 1, 10, key, "leaf", "parent")
	insertSessionAncestorFixtureRow(t, db, 2, 2, key, "parent", nil)
	insertSessionAncestorFixtureRow(t, db, 3, 2, key, "parent", nil) // repeated declaration still costs a row
	insertSessionAncestorFixtureRow(t, db, 4, 1, key, "unrelated", nil)
	insertSessionAncestorFixtureRow(t, db, 5, 1, strings.Repeat("b", 64), "parent", nil)
	insertSessionAncestorFixtureRow(t, db, 6, 1, key, "parent", nil) // above watermark
	tx := beginSessionAncestorFixture(t, db)
	for _, tc := range []struct {
		budget int
		want   error
	}{{3, nil}, {2, ErrSessionScanBudget}} {
		visited := 0
		err := streamSessionAncestorEdgesTx(t.Context(), tx, 5, []SessionIdentity{{key, "leaf"}}, tc.budget, func(SessionEdge) error {
			visited++
			return nil
		})
		if !errors.Is(err, tc.want) || visited != tc.budget {
			t.Fatalf("selected budget %d: visited %d, error = %v (want %v)", tc.budget, visited, err, tc.want)
		}
	}
}

func TestSessionAncestorFallbackRejectsOversizeSnapshotBeforeVisiting(t *testing.T) {
	ctx := t.Context()
	db := newSessionAncestorFixture(t)
	key := strings.Repeat("a", 64)
	// A sparse ID range must not be treated as the number of retained rows.
	const seedID = int64(1_000_000)
	insertSessionAncestorFixtureRow(t, db, seedID, 1, key, "seed", nil)
	if _, err := db.ExecContext(ctx, `with recursive ids(n) as (values(1) union all select n+1 from ids where n < ?)
		insert into usage_events (id, event_hash, timestamp_ms, timestamp, model, created_at_ms)
		select ? + n, 'unrelated-' || n, n, 'fixture', 'fixture', n from ids`, maxUnindexedSessionRows, seedID); err != nil {
		t.Fatal(err)
	}
	tx := beginSessionAncestorFixture(t, db)
	seeds := []SessionIdentity{{key, "seed"}}
	visits := 0
	visit := func(SessionEdge) error { visits++; return nil }
	if err := StreamSessionAncestorEdgesTx(ctx, tx, seedID+maxUnindexedSessionRows, seeds, visit); !errors.Is(err, ErrSessionAncestorIndexUnavailable) || visits != 0 {
		t.Fatalf("oversize snapshot: visited %d, error = %v", visits, err)
	}
	// Exactly the fallback cap under the watermark succeeds despite additional retained rows.
	if err := StreamSessionAncestorEdgesTx(ctx, tx, seedID+maxUnindexedSessionRows-1, seeds, visit); err != nil || visits != 1 {
		t.Fatalf("bounded snapshot: visited %d, error = %v", visits, err)
	}
	if err := StreamSessionAncestorEdgesTx(ctx, tx, seedID+maxUnindexedSessionRows, nil, visit); err != nil || visits != 1 {
		t.Fatalf("no seeds: visited %d, error = %v", visits, err)
	}
}

func TestStreamSessionEventsFallbackClassifiesBlankClientCategory(t *testing.T) {
	ctx := t.Context()
	db := newSessionAncestorFixture(t)
	key := strings.Repeat("a", 64)
	seed := []struct {
		id      int64
		session string
		cat     string
		ua      string
	}{
		{1, "s-omp", "", "omp/19.0.0 (darwin; x64)"},
		{2, "s-wb", "", "WorkBuddy/5.9.3 WorkBuddy/5.9.3 CLI/2.165.0"},
		{3, "s-codex", "", "codex-tui/0.166.0 (Mac OS 13.6.3; x86_64)"},
		{4, "s-cherry", "", "Mozilla/5.0 CherryStudio/1.9.2 Electron/41.2.1"},
		{5, "s-empty", "", ""},
		{6, "s-stored", "cursor", "omp/19.0.0"},
		{7, "s-invalid-stored", "noncanonical-legacy", "omp/19.0.0"},
	}
	for _, row := range seed {
		if _, err := db.ExecContext(ctx, `insert into usage_events
			(id, event_hash, timestamp_ms, timestamp, model, api_key_hash, session_id, client_category, user_agent, created_at_ms)
			values (?, ?, ?, 'fixture', 'fixture', ?, ?, ?, ?, ?)`,
			row.id, fmt.Sprintf("ua-fallback-%d", row.id), 1000+row.id, key, row.session, row.cat, row.ua, 1000+row.id); err != nil {
			t.Fatal(err)
		}
	}

	tx := beginSessionAncestorFixture(t, db)
	got := make(map[string]string)
	if err := StreamSessionEventsTx(ctx, tx, AnalyticsFilter{FromMS: 1000, ToMS: 2000, IncludeFailed: true}, 10, func(ev SessionEvent) error {
		got[ev.Identity.SessionID] = ev.ClientCategory
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"s-omp":            "omp",
		"s-wb":             "workbuddy",
		"s-codex":          "codex-cli",
		"s-cherry":         "cherry-studio",
		"s-empty":          "",
		"s-stored":         "cursor",
		"s-invalid-stored": "",
	}
	for sid, wantCat := range want {
		if got[sid] != wantCat {
			t.Fatalf("session %s client_category = %q, want %q", sid, got[sid], wantCat)
		}
	}

	var filteredOMP []string
	if err := StreamSessionEventsTx(ctx, tx, AnalyticsFilter{
		FromMS:           1000,
		ToMS:             2000,
		IncludeFailed:    true,
		ClientCategories: []string{"omp"},
	}, 10, func(ev SessionEvent) error {
		filteredOMP = append(filteredOMP, ev.Identity.SessionID)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(filteredOMP) != 1 || filteredOMP[0] != "s-omp" {
		t.Fatalf("ClientCategories=[omp] matched %v, want [s-omp]", filteredOMP)
	}

	var filteredUnknown []string
	if err := StreamSessionEventsTx(ctx, tx, AnalyticsFilter{
		FromMS:           1000,
		ToMS:             2000,
		IncludeFailed:    true,
		ClientCategories: []string{"unknown"},
	}, 10, func(ev SessionEvent) error {
		filteredUnknown = append(filteredUnknown, ev.Identity.SessionID)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(filteredUnknown) != 2 || filteredUnknown[0] != "s-empty" || filteredUnknown[1] != "s-invalid-stored" {
		t.Fatalf("ClientCategories=[unknown] matched %v, want [s-empty s-invalid-stored]", filteredUnknown)
	}
}

func newSessionAncestorFixture(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sqliterepo.Open(filepath.Join(t.TempDir(), "sessions.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func insertSessionAncestorFixtureRow(t *testing.T, db *sql.DB, id, timestamp int64, digest, session string, parent any) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), `insert into usage_events
		(id, event_hash, timestamp_ms, timestamp, model, api_key_hash, session_id, parent_session_id, created_at_ms)
		values (?, ?, ?, 'fixture', 'fixture', ?, ?, ?, ?)`, id, fmt.Sprintf("row-%d", id), timestamp, digest, session, parent, timestamp); err != nil {
		t.Fatal(err)
	}
}

func beginSessionAncestorFixture(t *testing.T, db *sql.DB) *sql.Tx {
	t.Helper()
	tx, err := db.BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	return tx
}

func TestStreamSessionTreeFullRetentionHydratesInChronologicalOrderAcrossChunks(t *testing.T) {
	for _, indexed := range []bool{false, true} {
		t.Run(fmt.Sprintf("indexed=%t", indexed), func(t *testing.T) {
			db := newSessionAncestorFixture(t)
			if indexed {
				if err := sqliterepo.RunDerivedStartupMaintenance(t.Context(), db); err != nil {
					t.Fatal(err)
				}
			}
			key := strings.Repeat("a", 64)
			otherKey := strings.Repeat("b", 64)
			root := SessionIdentity{KeyDigest: key, SessionID: "root"}

			type expectedRow struct {
				id   int64
				sess string
				ts   int64
			}
			want := make([]expectedRow, 0, 260)
			for id := int64(1); id <= 260; id++ {
				ts := 1000 + (260-id)/3
				sess := "root"
				var parent any
				if id > 1 {
					sess = fmt.Sprintf("child-%03d", id)
					parent = "root"
				}
				insertSessionAncestorFixtureRow(t, db, id, ts, key, sess, parent)
				want = append(want, expectedRow{id: id, sess: sess, ts: ts})
			}
			// Noise rows outside key / beyond watermark.
			insertSessionAncestorFixtureRow(t, db, 261, 500, otherKey, "root", nil)
			insertSessionAncestorFixtureRow(t, db, 262, 100, key, "child-after-watermark", "root")

			// Sort expected strictly by (timestamp_ms asc, id asc).
			for i := range want {
				for j := i + 1; j < len(want); j++ {
					if want[j].ts < want[i].ts || (want[j].ts == want[i].ts && want[j].id < want[i].id) {
						want[i], want[j] = want[j], want[i]
					}
				}
			}

			tx := beginSessionAncestorFixture(t, db)
			type gotRow struct {
				sess string
				ts   int64
			}
			got := make([]gotRow, 0, 260)
			err := StreamSessionTreeFullRetentionTx(
				t.Context(),
				tx,
				260,
				root,
				func(SessionEdge) error { return nil },
				func(ev SessionEvent) error {
					got = append(got, gotRow{sess: ev.Identity.SessionID, ts: ev.TimestampMS})
					return nil
				},
			)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(want) {
				t.Fatalf("hydrated %d rows, want %d", len(got), len(want))
			}
			for i := range want {
				if got[i].sess != want[i].sess || got[i].ts != want[i].ts {
					t.Fatalf("row %d = %+v, want {sess:%s ts:%d}", i, got[i], want[i].sess, want[i].ts)
				}
			}

			// Verify callback error across chunk boundary aborts immediately.
			stopErr := errors.New("stop-after-chunk-boundary")
			seen := 0
			err = StreamSessionTreeFullRetentionTx(
				t.Context(),
				tx,
				260,
				root,
				func(SessionEdge) error { return nil },
				func(SessionEvent) error {
					seen++
					if seen == 257 {
						return stopErr
					}
					return nil
				},
			)
			if !errors.Is(err, stopErr) || seen != 257 {
				t.Fatalf("abort err = %v (seen=%d), want stopErr at 257", err, seen)
			}
		})
	}
}
