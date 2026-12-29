package quotasnapshot_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
	quotasnapshot "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/quotasnapshot"
	sqliterepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/sqlite"
	quotasnapshotsvc "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/quotasnapshot"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/store"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/usageidentity"
	"modernc.org/sqlite"
)

const candidateObservationProbeName = "quota_candidate_lifecycle_probe"

var (
	candidateProbeOnce  sync.Once
	candidateProbeErr   error
	candidateProbeReads atomic.Int64
)

func registerCandidateObservationProbe(t *testing.T) {
	t.Helper()
	candidateProbeOnce.Do(func() {
		candidateProbeErr = sqlite.RegisterScalarFunction(candidateObservationProbeName, 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
			candidateProbeReads.Add(1)
			return args[0], nil
		})
	})
	if candidateProbeErr != nil {
		t.Fatalf("register lifecycle read probe: %v", candidateProbeErr)
	}
}

func explainCandidateQueryPlan(t *testing.T, db *sql.DB, query string, args ...any) []string {
	t.Helper()
	rows, err := db.QueryContext(context.Background(), "explain query plan "+query, args...)
	if err != nil {
		t.Fatalf("explain query plan: %v", err)
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatalf("scan explain query plan: %v", err)
		}
		lines = append(lines, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate explain query plan: %v", err)
	}
	return lines
}

func TestListCandidatesQueryPlanUsesCandidateIndex(t *testing.T) {
	_, db := seedCandidateHistory(t, 32)
	verify := func(t *testing.T, phase string) {
		t.Run(phase, func(t *testing.T) {
			query, args := quotasnapshot.BuildIndexedCandidatesQueryForTest("account-history", "codex", 2000)
			lines := explainCandidateQueryPlan(t, db, query, args...)
			joined := strings.Join(lines, "\n")
			if got := strings.Count(joined, quotasnapshot.CandidateIndexName); got < 5 {
				t.Fatalf("expected all 5 seeks on %s (got %d):\n%s", quotasnapshot.CandidateIndexName, got, joined)
			}
			if !strings.Contains(joined, "USING INDEX "+quotasnapshot.CandidateIndexName+" (account_key=? AND provider=? AND <expr>=? AND source=? AND <expr>=?)") {
				t.Fatalf("expected full partition-key seek on %s:\n%s", quotasnapshot.CandidateIndexName, joined)
			}
			if !strings.Contains(joined, "SEARCH s USING INTEGER PRIMARY KEY (rowid=?)") {
				t.Fatalf("expected outer payload hydration via primary key lookup:\n%s", joined)
			}
			for _, line := range lines {
				upper := strings.ToUpper(line)
				for _, forbidden := range []string{"SCAN ACCOUNT_QUOTA_SNAPSHOTS", "SCAN S", "SCAN CANDIDATE", "SCAN HEAD", "BLOOM FILTER"} {
					if strings.Contains(upper, forbidden) {
						t.Fatalf("unexpected table scan (%s) in indexed plan:\n%s", forbidden, joined)
					}
				}
			}
		})
	}
	verify(t, "before_analyze")
	if _, err := db.Exec(`analyze`); err != nil {
		t.Fatalf("analyze: %v", err)
	}
	verify(t, "after_analyze")
}

func TestListCandidatesBoundsHistoricalObservationReads(t *testing.T) {
	registerCandidateObservationProbe(t)
	st, db := seedCandidateHistory(t, 256)
	if _, err := db.Exec(`alter table account_quota_observations rename to candidate_test_observations`); err != nil {
		t.Fatalf("rename observations: %v", err)
	}
	if _, err := db.Exec(`create view account_quota_observations as
		select id, ` + candidateObservationProbeName + `(lifecycle_applied) as lifecycle_applied
		from candidate_test_observations`); err != nil {
		t.Fatalf("create observation read probe: %v", err)
	}

	if _, err := db.Exec(`drop index ` + quotasnapshot.CandidateIndexName); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	candidateProbeReads.Store(0)
	fallback, err := st.QuotaSnapshots.ListCandidates(ctx, "account-history", "codex", 2000)
	if err != nil || len(fallback) != 32 || candidateProbeReads.Load() < 1000 {
		t.Fatalf("fallback: %d candidates, %d observation reads, err=%v", len(fallback), candidateProbeReads.Load(), err)
	}
	candidateProbeReads.Store(0)
	if _, err := db.Exec(quotasnapshot.CandidateIndexSQL); err != nil {
		t.Fatal(err)
	}
	items, err := st.QuotaSnapshots.ListCandidates(ctx, "account-history", "codex", 2000)
	if err != nil {
		t.Fatalf("list candidates: %v", err)
	}
	const candidateCount = 2 * 2 * 8
	if len(items) != candidateCount {
		t.Fatalf("candidates = %d, want %d", len(items), candidateCount)
	}
	if got := candidateProbeReads.Load(); got < candidateCount || got > candidateCount*2 {
		t.Fatalf("historical observation reads = %d, want between %d and %d", got, candidateCount, candidateCount*2)
	}
	for _, item := range items {
		if item.ObservedAtMS < 249 {
			t.Fatalf("returned old evidence: window=%s source=%s observed=%d", item.ProviderWindowID, item.Source, item.ObservedAtMS)
		}
	}
}

func TestListCandidatesRanksBeforeReadingPayload(t *testing.T) {
	for _, withIndex := range []bool{false, true} {
		name := "fallback"
		if withIndex {
			name = "indexed"
		}
		t.Run(name, func(t *testing.T) {
			db, err := sqliterepo.Open(filepath.Join(t.TempDir(), "usage.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			db.SetMaxOpenConns(1)
			if withIndex {
				if err := sqliterepo.RunDerivedStartupMaintenance(context.Background(), db); err != nil {
					t.Fatalf("prepare indexes: %v", err)
				}
			}
			for i := range 10 {
				seedLegacySnapshot(t, db, "account", "codex", "weekly", "weekly", "api_query", fmt.Sprint(i), 1000)
			}
			if _, err := db.Exec(`alter table account_quota_snapshots rename column reset_credits_json to original_reset_credits_json`); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`create temp view account_quota_snapshots as
				select s.*, case when source_observation_id in ('0', '1')
					then json_extract('invalid', '$') else 'payload-' || source_observation_id end as reset_credits_json
				from main.account_quota_snapshots s`); err != nil {
				t.Fatal(err)
			}
			rows, err := quotasnapshot.New(db).ListCandidates(context.Background(), "account", "codex", 100)
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) != 8 {
				t.Fatalf("got %d candidates, want 8", len(rows))
			}
			for i, row := range rows {
				if want := fmt.Sprintf("payload-%d", 9-i); row.ResetCreditsJSON != want {
					t.Fatalf("candidate %d reset_credits_json = %q, want %q", i, row.ResetCreditsJSON, want)
				}
			}
		})
	}
}

func TestListCandidatesIndexedAndFallbackAgreeOnAllContracts(t *testing.T) {
	ctx := context.Background()
	_, db := seedCandidateHistory(t, 20)

	for i := range 9 {
		seedLegacySnapshot(t, db, "account-history", "codex", "legacy-models", "model_quota", "custom_legacy_source", fmt.Sprintf("legacy-%d", i), int64(20+i))
		if _, err := db.Exec(`update account_quota_snapshots set
			model_scope_kind = 'models', model_scope_key = 'shared', model_ids_json = ?
			where id = (select max(id) from account_quota_snapshots)`, fmt.Sprintf(`["model-%d"]`, i)); err != nil {
			t.Fatalf("set legacy model identity: %v", err)
		}
	}
	for _, statement := range []string{
		`update account_quota_windows set availability = case provider_window_id
			when 'window-0' then 'pending_absent' else 'inactive' end`,
		`update account_quota_snapshots set observed_at_ms = 16 where observed_at_ms = 15`,
		`update account_quota_observations set lifecycle_applied = 0 where id = (select max(id) from account_quota_observations)`,
		`update account_quota_snapshots set logical_window_id = null where observation_id = (select max(id) - 1 from account_quota_observations)`,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("prepare lifecycle edge cases: %v", err)
		}
	}
	seedLegacySnapshot(t, db, "orphan:codex-account:workspace", "codex", "legacy-orphan", "five_hour", "inspection", "orphan", 30)
	// In 1.14 Claude still has one rank per window/source, even when the
	// shared index separates boundary evidence from progress-only rows.
	if _, err := db.Exec(`with recursive clocks(ms) as (
		values (1) union all select ms + 1 from clocks where ms < 16
	) insert into account_quota_snapshots (
		account_key, provider, provider_window_id, window_kind, window_mode,
		model_scope_kind, source, observed_at_ms, boundary_accuracy, cycle_end_ms, used_percent, created_at_ms
	) select 'claude-legacy', 'claude', 'five-hour', 'five_hour', 'fixed',
		'all', 'api_query', ms, 'exact', case when ms <= 8 then 1000 end, 0, ms from clocks`); err != nil {
		t.Fatal(err)
	}

	type queryCase struct {
		account, provider string
		limit             int
	}
	queries := []queryCase{
		{"account-history", "codex", 1},
		{"account-history", "codex", 9},
		{"account-history", "codex", 2000},
		{" account-history ", " codex ", 0},
		{"orphan:codex-account:workspace", "codex", 2000},
		{"account-history", "xai", 2000},
		{"missing-account", "codex", 2000},
		{"claude-legacy", "claude", 2000},
	}

	indexedRepo := quotasnapshot.New(db)
	indexedResults := make([][]model.AccountQuotaSnapshot, len(queries))
	for i, q := range queries {
		items, err := indexedRepo.ListCandidates(ctx, q.account, q.provider, q.limit)
		if err != nil {
			t.Fatalf("indexed query %+v: %v", q, err)
		}
		if q.account == "claude-legacy" {
			if len(items) != 8 {
				t.Fatalf("1.14 Claude candidates = %d, want 8", len(items))
			}
			for rank, item := range items {
				if item.ObservedAtMS != int64(16-rank) {
					t.Fatalf("1.14 Claude rank %d observed_at_ms = %d", rank, item.ObservedAtMS)
				}
			}
		}
		indexedResults[i] = items
	}

	if _, err := db.Exec(`drop index ` + quotasnapshot.CandidateIndexName); err != nil {
		t.Fatalf("drop candidate index: %v", err)
	}
	fallbackRepo := quotasnapshot.New(db)
	for i, q := range queries {
		items, err := fallbackRepo.ListCandidates(ctx, q.account, q.provider, q.limit)
		if err != nil {
			t.Fatalf("fallback query %+v: %v", q, err)
		}
		if !reflect.DeepEqual(items, indexedResults[i]) {
			t.Fatalf("indexed and fallback candidates differ for %+v:\nindexed=%+v\nfallback=%+v", q, indexedResults[i], items)
		}
	}
}

func seedCandidateHistory(t testing.TB, history int) (*store.Store, *sql.DB) {
	t.Helper()
	db, err := sqliterepo.Open(filepath.Join(t.TempDir(), "usage.sqlite"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	st := store.New(db)
	if err := st.RunDerivedStartupMaintenance(context.Background()); err != nil {
		t.Fatalf("prepare candidate indexes: %v", err)
	}
	writes := make([]model.AccountQuotaObservationWrite, 0, 4)
	for window := range 2 {
		for _, source := range []string{"response_header", "inspection"} {
			identity := fmt.Sprintf("initial-%d-%s", window, source)
			writes = append(writes, model.AccountQuotaObservationWrite{
				Observation: model.AccountQuotaObservation{
					ObservationHash: identity, AccountKey: "account-history", Provider: "codex",
					Source: source, SourceObservationID: identity, InventoryScopeKey: "codex:rate-limits",
					InventoryMode: "partial", ObservedAtMS: 1, WindowCount: 1, CreatedAtMS: 1,
				},
				Snapshots: []model.AccountQuotaSnapshot{{
					AccountKey: "account-history", Provider: "codex", ProviderWindowID: fmt.Sprintf("window-%d", window),
					WindowKind: "model_quota", WindowMode: "unknown", ModelScopeKind: "all",
					ScopeFingerprint: quotasnapshot.ScopeFingerprint("all", "", nil), ContentHash: identity,
					InventoryScopeKey: "codex:rate-limits", Source: source, SourceObservationID: identity,
					ObservedAtMS: 1, BoundaryAccuracy: "unknown", CreatedAtMS: 1,
				}},
			})
		}
	}
	if err := st.QuotaSnapshots.InsertObservationWrites(context.Background(), writes); err != nil {
		t.Fatalf("seed candidate history: %v", err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatalf("begin history seed: %v", err)
	}
	defer tx.Rollback()
	observation, err := tx.Prepare(`insert into account_quota_observations (
		observation_hash, account_key, provider, source, source_observation_id,
		inventory_scope_key, inventory_mode, observed_at_ms, window_count, lifecycle_applied, created_at_ms
	) select ?, account_key, provider, source, ?, inventory_scope_key, inventory_mode, ?, 1, 1, ?
	from account_quota_observations where id = ?`)
	if err != nil {
		t.Fatalf("prepare history observations: %v", err)
	}
	defer observation.Close()
	snapshot, err := tx.Prepare(`insert into account_quota_snapshots (
		observation_id, logical_window_id, activation_id, cycle_id, account_key, provider,
		provider_window_id, window_kind, window_mode, model_scope_kind, model_scope_key,
		model_ids_json, scope_fingerprint, content_hash, source, source_observation_id,
		observed_at_ms, boundary_accuracy, created_at_ms
	) select ?, logical_window_id, activation_id, cycle_id, account_key, provider,
		provider_window_id, window_kind, window_mode, model_scope_kind, model_scope_key,
		model_ids_json, scope_fingerprint, content_hash, source, ?, ?, boundary_accuracy, ?
	from account_quota_snapshots where id = ?`)
	if err != nil {
		t.Fatalf("prepare history snapshots: %v", err)
	}
	defer snapshot.Close()
	for timestamp := 2; timestamp <= history; timestamp++ {
		for baseID := 1; baseID <= 4; baseID++ {
			identity := fmt.Sprintf("history-%d-%d", timestamp, baseID)
			result, err := observation.Exec(identity, identity, timestamp, timestamp, baseID)
			if err != nil {
				t.Fatalf("seed history observation: %v", err)
			}
			id, err := result.LastInsertId()
			if err != nil {
				t.Fatalf("read history observation ID: %v", err)
			}
			if _, err := snapshot.Exec(id, identity, timestamp, timestamp, baseID); err != nil {
				t.Fatalf("seed history snapshot: %v", err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit history seed: %v", err)
	}
	return st, db
}

func seedCodexScaleFixture(b *testing.B, totalRows int, multiCycle bool) (*sql.DB, string) {
	b.Helper()
	dbPath := filepath.Join(b.TempDir(), "scale.sqlite")
	db, err := sqliterepo.Open(dbPath)
	if err != nil {
		b.Fatalf("open sqlite: %v", err)
	}
	b.Cleanup(func() { _ = db.Close() })
	st := store.New(db)
	if err := st.RunDerivedStartupMaintenance(context.Background()); err != nil {
		b.Fatalf("startup maintenance: %v", err)
	}

	const (
		provider = "codex"
		durSec   = int64(18000)
		durMS    = durSec * 1000
		baseMS   = int64(1790000000000)
	)
	accountKey, ok := usageidentity.AccountKey(usageidentity.Fields{AuthProviderSnapshot: provider, AuthIndex: "codex-bench"})
	if !ok {
		b.Fatal("missing fixture account key")
	}
	used0 := 1.0
	start0 := baseMS
	end0 := start0 + durMS
	durSecVal := durSec
	if err := st.QuotaSnapshots.InsertObservationWrites(context.Background(), []model.AccountQuotaObservationWrite{{
		Observation: model.AccountQuotaObservation{
			AccountKey: accountKey, Provider: provider, Source: "api_query",
			SourceObservationID: "api-0", ObservationHash: "api-0",
			InventoryMode: "complete", InventoryScopeKey: "codex:rate-limits",
			ObservedAtMS: start0 + 1, CreatedAtMS: start0 + 1, WindowCount: 1,
		},
		Snapshots: []model.AccountQuotaSnapshot{{
			AccountKey: accountKey, Provider: provider, ProviderWindowID: "five-hour",
			WindowKind: "five_hour", WindowMode: "fixed", ModelScopeKind: "all",
			ScopeFingerprint:  quotasnapshot.ScopeFingerprint("all", "", nil),
			InventoryScopeKey: "codex:rate-limits", ContentHash: "api-0",
			Source: "api_query", SourceObservationID: "api-0",
			ObservedAtMS: start0 + 1, CreatedAtMS: start0 + 1,
			BoundaryAccuracy: "exact", CycleStartMS: &start0, CycleEndMS: &end0,
			DurationSeconds: &durSecVal, UsedPercent: &used0,
		}},
	}}); err != nil {
		b.Fatalf("seed initial api_query: %v", err)
	}
	var windowID, activationID, activeCycleID int64
	if err := db.QueryRow(`select w.id, a.id, c.id from account_quota_windows w
		join account_quota_window_activations a on a.window_id = w.id
		join account_quota_cycles c on c.activation_id = a.id
		where w.account_key = ? and w.provider = ?`, accountKey, provider).Scan(&windowID, &activationID, &activeCycleID); err != nil {
		b.Fatalf("lookup seed lifecycle ids: %v", err)
	}

	tx, err := db.Begin()
	if err != nil {
		b.Fatalf("begin bulk seed: %v", err)
	}
	defer tx.Rollback()

	cycleIDs := []int64{activeCycleID}
	if multiCycle {
		const totalCycles = 100
		cycleIDs = make([]int64, totalCycles)
		for ci := range totalCycles - 1 {
			cStart := baseMS - int64(totalCycles-1-ci)*durMS
			cEnd := cStart + durMS
			res, err := tx.Exec(`insert into account_quota_cycles (
				activation_id, provider_cycle_key, state, scheduled_start_ms, scheduled_end_ms,
				actual_start_ms, actual_end_ms, duration_seconds, boundary_accuracy, end_reason,
				created_at_ms, updated_at_ms
			) values (?, ?, 'closed', ?, ?, ?, ?, ?, 'exact', 'scheduled', ?, ?)`,
				activationID, fmt.Sprintf("fixed:%d:%d", durSec, cEnd), cStart, cEnd, cStart, cEnd, durSec, cStart, cEnd)
			if err != nil {
				b.Fatalf("seed closed cycle %d: %v", ci, err)
			}
			cid, _ := res.LastInsertId()
			cycleIDs[ci] = cid
		}
		cycleIDs[totalCycles-1] = activeCycleID
	}

	obsStmt, err := tx.Prepare(`insert into account_quota_observations (
		observation_hash, account_key, provider, source, source_observation_id,
		inventory_scope_key, inventory_mode, observed_at_ms, window_count, lifecycle_applied, created_at_ms
	) values (?, ?, ?, 'response_header', ?, 'codex:rate-limits', 'partial', ?, 1, 1, ?)`)
	if err != nil {
		b.Fatalf("prepare obs: %v", err)
	}
	defer obsStmt.Close()
	snapStmt, err := tx.Prepare(`insert into account_quota_snapshots (
		observation_id, logical_window_id, activation_id, cycle_id, account_key, provider,
		provider_window_id, window_kind, window_mode, model_scope_kind, scope_fingerprint,
		content_hash, source, source_observation_id, observed_at_ms, boundary_accuracy,
		cycle_start_ms, cycle_end_ms, duration_seconds, used_percent, created_at_ms
	) values (?, ?, ?, ?, ?, ?, 'five-hour', 'five_hour', 'fixed', 'all', ?, ?, 'response_header', ?, ?, 'derived', ?, ?, ?, ?, ?)`)
	if err != nil {
		b.Fatalf("prepare snap: %v", err)
	}
	defer snapStmt.Close()

	fp := quotasnapshot.ScopeFingerprint("all", "", nil)
	headerRows := totalRows - 1
	for i := range headerRows {
		cycleIdx := 0
		if multiCycle {
			cycleIdx = (i * len(cycleIDs)) / headerRows
		}
		cid := cycleIDs[cycleIdx]
		cStart := baseMS
		if multiCycle {
			cStart = baseMS - int64(len(cycleIDs)-1-cycleIdx)*durMS
		}
		cEnd := cStart + durMS
		obsAt := cStart + int64(i%10000) + 10
		if multiCycle && cycleIdx == len(cycleIDs)-1 {
			obsAt = baseMS + int64(i%10000) + 10
		} else if !multiCycle {
			obsAt = baseMS + int64(i) + 10
		}
		tag := fmt.Sprintf("hdr-%d", i)
		res, err := obsStmt.Exec(tag, accountKey, provider, tag, obsAt, obsAt)
		if err != nil {
			b.Fatalf("insert obs %d: %v", i, err)
		}
		obsID, _ := res.LastInsertId()
		used := float64(i%95) + 1
		if _, err := snapStmt.Exec(obsID, windowID, activationID, cid, accountKey, provider, fp, tag, tag, obsAt, cStart, cEnd, durSec, used, obsAt); err != nil {
			b.Fatalf("insert snap %d: %v", i, err)
		}
	}
	if err := tx.Commit(); err != nil {
		b.Fatalf("commit bulk seed: %v", err)
	}
	return db, accountKey
}

func BenchmarkListCandidatesScale(b *testing.B) {
	ctx := context.Background()
	for _, dist := range []struct {
		name       string
		multiCycle bool
	}{
		{name: "single_cycle", multiCycle: false},
		{name: "multi_cycle", multiCycle: true},
	} {
		for _, n := range []int{1000, 32768, 271229} {
			b.Run(fmt.Sprintf("%s_%d", dist.name, n), func(b *testing.B) {
				db, accountKey := seedCodexScaleFixture(b, n, dist.multiCycle)
				if _, err := db.Exec(`analyze`); err != nil {
					b.Fatal(err)
				}

				b.Run("ListCandidates_indexed", func(b *testing.B) {
					repo := quotasnapshot.New(db)
					b.ReportAllocs()
					b.ResetTimer()
					for range b.N {
						items, err := repo.ListCandidates(ctx, accountKey, "codex", 2000)
						if err != nil || len(items) != 9 {
							b.Fatalf("indexed ListCandidates = (%d, %v), want 9", len(items), err)
						}
					}
				})

				serviceQuery := func(b *testing.B) {
					// A fresh store after dropping the index must not reuse the
					// previously cached successful index probe.
					svc := quotasnapshotsvc.New(store.New(db))
					req := quotasnapshotsvc.QueryRequest{
						NowMS: 1790000000000 + int64(n) + 1000,
						Accounts: []quotasnapshotsvc.QueryAccount{{
							RowKey:   "row-1",
							Provider: "codex",
							Account:  quotasnapshotsvc.AccountTarget{AuthIndex: "codex-bench"},
						}},
					}
					b.ReportAllocs()
					b.ResetTimer()
					for range b.N {
						resp, err := svc.Query(ctx, req)
						if err != nil || len(resp.Items) != 1 || len(resp.Items[0].Windows) != 1 {
							b.Fatalf("Service.Query = (%+v, %v)", resp, err)
						}
					}
				}
				b.Run("ServiceQuery_indexed", serviceQuery)
				b.Run("SnapshotInsert_indexed", func(b *testing.B) { benchmarkCandidateInsert(b, db) })

				before := candidateFreePages(b, db)
				if _, err := db.Exec(`drop index ` + quotasnapshot.CandidateIndexName); err != nil {
					b.Fatalf("drop candidate index: %v", err)
				}
				indexBytes := candidateFreePages(b, db) - before
				b.Run("index_size", func(b *testing.B) {
					b.ReportMetric(float64(indexBytes), "index-B")
					b.ReportMetric(0, "ns/op")
				})

				b.Run("ServiceQuery_fallback_id_only", serviceQuery)
				b.Run("SnapshotInsert_without_index", func(b *testing.B) { benchmarkCandidateInsert(b, db) })
				b.Run("ListCandidates_fallback_id_only", func(b *testing.B) {
					repo := quotasnapshot.New(db)
					b.ReportAllocs()
					b.ResetTimer()
					for range b.N {
						items, err := repo.ListCandidates(ctx, accountKey, "codex", 2000)
						if err != nil || len(items) != 9 {
							b.Fatalf("fallback ListCandidates = (%d, %v), want 9", len(items), err)
						}
					}
				})
			})
		}
	}
}

// Measure SQLite snapshot insertion only, not the rest of the collector path.
// Roll back each 512-row batch to compare writes against identical history.
func benchmarkCandidateInsert(b *testing.B, db *sql.DB) {
	b.ReportMetric(512, "rows/op")
	for range b.N {
		b.StopTimer()
		tx, err := db.Begin()
		if err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
		result, err := tx.Exec(`insert into account_quota_snapshots (
			observation_id, logical_window_id, activation_id, cycle_id, account_key, provider,
			provider_window_id, window_kind, window_mode, model_scope_kind, scope_fingerprint,
			content_hash, source, source_observation_id, observed_at_ms, boundary_accuracy,
			cycle_start_ms, cycle_end_ms, duration_seconds, used_percent, created_at_ms
		) select observation_id, logical_window_id, activation_id, cycle_id, account_key, provider,
			provider_window_id, window_kind, window_mode, model_scope_kind, scope_fingerprint,
			content_hash, source, 'new-' || source_observation_id, observed_at_ms + 1000000, boundary_accuracy,
			cycle_start_ms, cycle_end_ms, duration_seconds, used_percent, created_at_ms + 1000000
		from account_quota_snapshots order by id desc limit 512`)
		b.StopTimer()
		if rollbackErr := tx.Rollback(); rollbackErr != nil {
			b.Fatal(rollbackErr)
		}
		if err != nil {
			b.Fatal(err)
		}
		if n, err := result.RowsAffected(); n != 512 || err != nil {
			b.Fatalf("inserted %d of 512 snapshots: %v", n, err)
		}
	}
}

// Free pages include WAL changes and isolate the pages released by dropping
// only the candidate index, without rebuilding the comparison database.
func candidateFreePages(b *testing.B, db *sql.DB) int64 {
	b.Helper()
	var pages, size int64
	if err := db.QueryRow(`pragma freelist_count`).Scan(&pages); err != nil {
		b.Fatal(err)
	}
	if err := db.QueryRow(`pragma page_size`).Scan(&size); err != nil {
		b.Fatal(err)
	}
	return pages * size
}
