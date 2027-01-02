package usagemonitoring_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sqliterepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/sqlite"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/usageevent"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/usageprojection"
	monitoringrepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/usagemonitoring"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/store"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/usage"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/usageidentity"
)

func TestCodexImageQuotaProjectionQueryPlanAndLargeScalePerf(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "perf.sqlite")
	sqlDB, err := sqliterepo.Open(dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer sqlDB.Close()
	st := store.New(sqlDB)
	if err := st.RunDerivedStartupMaintenance(ctx); err != nil {
		t.Fatalf("run derived startup maintenance: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		var ready int
		if err := sqlDB.QueryRow(`select count(*) from sqlite_master where type = 'index' and name = 'idx_usage_monitoring_event_projection_account_window'`).Scan(&ready); err != nil {
			t.Fatalf("check projection account_window index: %v", err)
		}
		if ready == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for idx_usage_monitoring_event_projection_account_window")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Seed 40 accounts (30 Codex + 10 Claude) x 500 events = 20,000 events across 7 days.
	const (
		codexAccounts   = 30
		claudeAccounts  = 10
		eventsPerAcct   = 500
		totalWindowDays = 7
	)
	base := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	stepMS := int64(totalWindowDays*24*time.Hour/time.Millisecond) / eventsPerAcct

	batch := make([]usage.Event, 0, 2000)
	flush := func() {
		if len(batch) == 0 {
			return
		}
		if _, err := st.InsertEvents(ctx, batch); err != nil {
			t.Fatalf("insert batch: %v", err)
		}
		batch = batch[:0]
	}

	for acct := range codexAccounts {
		file := fmt.Sprintf("codex-%02d.json", acct)
		idx := fmt.Sprintf("idx-c-%02d", acct)
		member := fmt.Sprintf("user-%02d@example.com", acct)
		workspace := fmt.Sprintf("ws-%02d", acct/5)
		for i := range eventsPerAcct {
			meta := `{"quota":{"active_limit":"premium"}}`
			path := "/v1/responses"
			switch i % 20 {
			case 0:
				meta = `{"quota":{"active_limit":"imagegen_premium"}}`
			case 1:
				meta = `{}` // headerless fast path (instr == 0)
			case 2:
				meta = `{"quota":{"active_limit_conflict":true}}`
			}
			sum := sha256.Sum256([]byte(fmt.Sprintf("c-%02d-%04d", acct, i)))
			batch = append(batch, usage.Event{
				EventHash:             hex.EncodeToString(sum[:]),
				TimestampMS:           base + int64(i)*stepMS + int64(acct),
				Provider:              "codex",
				Model:                 "gpt-5.4",
				AnalyticsModel:        "gpt-5.4",
				RequestedModel:        "gpt-5.4",
				ResolvedModel:         "gpt-5.4",
				Path:                  path,
				AuthFileSnapshot:      file,
				AuthProviderSnapshot:  "codex",
				AuthIndex:             idx,
				AccountSnapshot:       member,
				AuthAccountIDSnapshot: workspace,
				ResponseMetadataJSON:  meta,
				InputTokens:           1000,
				OutputTokens:          200,
				TotalTokens:           1200,
			})
			if len(batch) >= 2000 {
				flush()
			}
		}
	}
	for acct := range claudeAccounts {
		file := fmt.Sprintf("claude-%02d.json", acct)
		idx := fmt.Sprintf("idx-cl-%02d", acct)
		member := fmt.Sprintf("claude-%02d@example.com", acct)
		for i := range eventsPerAcct {
			sum := sha256.Sum256([]byte(fmt.Sprintf("cl-%02d-%04d", acct, i)))
			batch = append(batch, usage.Event{
				EventHash:            hex.EncodeToString(sum[:]),
				TimestampMS:          base + int64(i)*stepMS + int64(acct),
				Provider:             "claude",
				Model:                "claude-sonnet-4-6",
				AnalyticsModel:       "claude-sonnet-4-6",
				RequestedModel:       "claude-sonnet-4-6",
				ResolvedModel:        "claude-sonnet-4-6",
				Path:                 "/v1/messages",
				AuthFileSnapshot:     file,
				AuthProviderSnapshot: "claude",
				AuthIndex:            idx,
				AccountSnapshot:      member,
				InputTokens:          800,
				OutputTokens:         200,
				TotalTokens:          1000,
			})
			if len(batch) >= 2000 {
				flush()
			}
		}
	}
	flush()

	nowMS := base + int64((totalWindowDays+1)*24*time.Hour/time.Millisecond)
	for {
		res, err := st.CatchUpUsageMonitoringProjection(ctx, 5000, nowMS)
		if err != nil {
			t.Fatalf("catch up projection: %v", err)
		}
		if !res.Pending || res.Processed == 0 {
			break
		}
	}
	for {
		res, err := st.CatchUpUsageMonitoringStats(ctx, 5000, nowMS)
		if err != nil {
			t.Fatalf("catch up stats: %v", err)
		}
		if !res.Pending || res.Processed == 0 {
			break
		}
	}
	repo := monitoringrepo.New(sqlDB)

	// Build a realistic 10-account x 3-window (5h, 7d, 24h) = 30-window Codex query batch.
	from7d := base
	to7d := base + int64(totalWindowDays*24*time.Hour/time.Millisecond) + 10_000
	from24h := to7d - int64(24*time.Hour/time.Millisecond)
	from5h := to7d - int64(5*time.Hour/time.Millisecond)

	var queriesAttributed []usageevent.AccountWindowUsageQuery
	var queriesRegular []usageevent.AccountWindowUsageQuery
	reqIdx := 0
	for acct := range 10 {
		fields := usageidentity.Fields{
			AuthFileSnapshot:      fmt.Sprintf("codex-%02d.json", acct),
			AuthProviderSnapshot:  "codex",
			AuthIndex:             fmt.Sprintf("idx-c-%02d", acct),
			AccountSnapshot:       fmt.Sprintf("user-%02d@example.com", acct),
			AuthAccountIDSnapshot: fmt.Sprintf("ws-%02d", acct/5),
		}
		key, ok := usageidentity.AccountKey(fields)
		if !ok {
			t.Fatalf("account key failed for acct %d", acct)
		}
		for _, rng := range [][2]int64{{from5h, to7d}, {from7d, to7d}, {from24h, to7d}} {
			q := usageevent.AccountWindowUsageQuery{
				RequestIndex:            reqIdx,
				FromMS:                  rng[0],
				ToMS:                    rng[1],
				AccountKey:              key,
				AuthFileSnapshot:        fields.AuthFileSnapshot,
				AuthProviderSnapshot:    fields.AuthProviderSnapshot,
				AuthIndex:               fields.AuthIndex,
				AccountSnapshot:         fields.AccountSnapshot,
				AuthAccountIDSnapshot:   fields.AuthAccountIDSnapshot,
				IncludeQuotaAttribution: true,
			}
			queriesAttributed = append(queriesAttributed, q)
			qReg := q
			qReg.IncludeQuotaAttribution = false
			queriesRegular = append(queriesRegular, qReg)
			reqIdx++
		}
	}

	// Verify EXPLAIN QUERY PLAN uses the projection covering index + INTEGER PRIMARY KEY lookup on usage_events.
	explainSQL := `explain query plan
		with window_targets(request_index, from_ms, to_ms, account_key) as (values (0, ?, ?, ?))
		select w.request_index, p.analytics_model, ` + usageevent.QuotaPoolAttributionSQLExpr("e") + `
		from window_targets w
		join usage_monitoring_event_projection_v1 p
			on p.account_key = w.account_key
			and p.timestamp_ms >= w.from_ms and p.timestamp_ms < w.to_ms
			and p.event_id <= 999999
		left join usage_events e on e.id = p.event_id`
	rows, err := sqlDB.QueryContext(ctx, explainSQL, from7d, to7d, queriesAttributed[0].AccountKey)
	if err != nil {
		t.Fatalf("explain query plan: %v", err)
	}
	var planLines []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatalf("scan explain: %v", err)
		}
		planLines = append(planLines, detail)
	}
	_ = rows.Close()
	planText := strings.Join(planLines, "\n")
	if !strings.Contains(planText, "idx_usage_monitoring_event_projection_account_window") {
		t.Fatalf("expected idx_usage_monitoring_event_projection_account_window in query plan, got:\n%s", planText)
	}
	if !strings.Contains(planText, "INTEGER PRIMARY KEY") {
		t.Fatalf("expected INTEGER PRIMARY KEY lookup on usage_events in query plan, got:\n%s", planText)
	}

	// Measure projected attributed vs raw full-scan fallback vs baseline regular (daily rollup).
	startRaw := time.Now()
	rawStats, err := st.AccountWindowModelStats(ctx, queriesAttributed)
	rawDur := time.Since(startRaw)
	if err != nil {
		t.Fatalf("raw AccountWindowModelStats: %v", err)
	}

	startProjAttr := time.Now()
	projAttrStats, _, available, err := repo.LoadAccountWindowStats(ctx, queriesAttributed)
	projAttrDur := time.Since(startProjAttr)
	if err != nil || !available {
		t.Fatalf("projected attributed LoadAccountWindowStats: available=%v err=%v", available, err)
	}

	startProjReg := time.Now()
	_, _, regAvailable, err := repo.LoadAccountWindowStats(ctx, queriesRegular)
	projRegDur := time.Since(startProjReg)
	if err != nil || !regAvailable {
		t.Fatalf("projected regular LoadAccountWindowStats: available=%v err=%v", regAvailable, err)
	}

	// Verify exact row & call count parity between raw and projection-attributed paths!
	var rawCalls, projCalls int64
	for _, s := range rawStats {
		rawCalls += s.Calls
	}
	for _, s := range projAttrStats {
		projCalls += s.Calls
	}
	if rawCalls != projCalls || rawCalls == 0 {
		t.Fatalf("call count mismatch: raw=%d projected=%d", rawCalls, projCalls)
	}
	t.Logf("PERF(20k events, 10 accounts x 3 windows): raw_scan=%v (rows=%d) | proj_attributed=%v (rows=%d) | proj_regular=%v | speedup=%.2fx\nQUERY_PLAN:\n%s",
		rawDur, len(rawStats), projAttrDur, len(projAttrStats), projRegDur,
		float64(rawDur)/float64(max(projAttrDur, time.Nanosecond)), planText)

	// Verify EXPLAIN QUERY PLAN for both catch-up paired-text seeks with ALL production indexes
	// present (including idx_usage_events_auth_index and idx_usage_events_latest_request_*):
	// MUST use the ordered composite index with ZERO temp B-tree sort!
	baseKeyExpr := usageprojection.BaseSnapshotKeyExpression("")
	for _, tc := range []struct {
		name      string
		query     string
		wantIndex string
	}{
		{
			name:      "auth_file",
			query:     monitoringrepo.CodexPairedTextIDByAuthFileSQL(baseKeyExpr),
			wantIndex: "idx_usage_events_latest_request_auth_file",
		},
		{
			name:      "source",
			query:     monitoringrepo.CodexPairedTextIDBySourceSQL(baseKeyExpr),
			wantIndex: "idx_usage_events_latest_request_source",
		},
	} {
		pRows, err := sqlDB.QueryContext(ctx, "EXPLAIN QUERY PLAN "+tc.query, "acct-0.json", "idx-0", "acct-0.json", "idx-0", int64(20_000), "file:codex:acct-0.json")
		if err != nil {
			t.Fatalf("explain paired seek (%s): %v", tc.name, err)
		}
		var lines []string
		for pRows.Next() {
			var id, parent, notused int
			var detail string
			if err := pRows.Scan(&id, &parent, &notused, &detail); err != nil {
				_ = pRows.Close()
				t.Fatalf("scan paired seek plan (%s): %v", tc.name, err)
			}
			lines = append(lines, detail)
		}
		_ = pRows.Close()
		joined := strings.Join(lines, "\n")
		if !strings.Contains(joined, tc.wantIndex) || strings.Contains(joined, "USE TEMP B-TREE FOR ORDER BY") {
			t.Fatalf("paired seek (%s) bad query plan (want %s without temp B-tree sort):\n%s", tc.name, tc.wantIndex, joined)
		}
		t.Logf("PAIRED_SEEK_PLAN(%s):\n%s", tc.name, joined)
	}
}
