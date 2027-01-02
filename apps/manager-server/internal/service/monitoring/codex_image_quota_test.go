package monitoring

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"math"
	"path/filepath"
	"testing"
	"time"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/codexquota"
	sqliterepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/sqlite"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/usagemonitoring"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/store"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/usage"
)

func TestAccountWindowUsageCodexImageLedgerConservationRawAndProjected(t *testing.T) {
	for _, withProjection := range []bool{false, true} {
		mode := "raw"
		if withProjection {
			mode = "projected"
		}
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			dbPath := filepath.Join(t.TempDir(), "usage.sqlite")
			sqlDB, err := sqliterepo.Open(dbPath)
			if err != nil {
				t.Fatalf("open sqlite: %v", err)
			}
			defer sqlDB.Close()
			st := store.New(sqlDB)

			// Set deterministic model prices ($1 / 1M input, $2 / 1M output) for hand-verifiable cost math.
			prices := make(map[string]store.ModelPrice)
			for _, modelName := range []string{"gpt-5.4", "gpt-image-2", "gpt-image-1", "image-alias", codexquota.SparkModelID, "claude-sonnet-4-6"} {
				prices[modelName] = store.ModelPrice{
					Prompt:     1.0,
					Completion: 2.0,
					Cache:      0.5,
				}
			}
			if err := st.SaveModelPrices(ctx, prices); err != nil {
				t.Fatalf("save prices: %v", err)
			}

			base := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC).UnixMilli()
			mkEvent := func(hash string, offsetMS int64, provider, file, idx, member, workspace, modelName, path, metaJSON string, inTok, outTok int64, failed bool) usage.Event {
				sum := sha256.Sum256([]byte(hash))
				return usage.Event{
					EventHash:             hex.EncodeToString(sum[:]),
					TimestampMS:           base + offsetMS,
					Provider:              provider,
					Model:                 modelName,
					AnalyticsModel:        modelName,
					RequestedModel:        modelName,
					ResolvedModel:         modelName,
					Path:                  path,
					AuthFileSnapshot:      file,
					AuthProviderSnapshot:  provider,
					AuthIndex:             idx,
					AccountSnapshot:       member,
					AuthAccountIDSnapshot: workspace,
					ResponseMetadataJSON:  metaJSON,
					InputTokens:           inTok,
					OutputTokens:          outTok,
					TotalTokens:           inTok + outTok,
					Failed:                failed,
				}
			}

			// Account A (ws-1, alice): 9 events covering every pool & ambiguity class.
			// Hand-calculated ledger:
			//  Main (3 req, 3 ok, 0 fail):
			//    1. gpt-5.4, /v1/responses, explicit premium: 100k in + 50k out = 150k tok, $0.20
			//    2. gpt-image-2, /v1/images/edits, explicit premium (historical image in text pool!): 20k in + 10k out = 30k tok, $0.04
			//    3. gpt-5.4, /v1/responses, missing active_limit (normal text): 50k in + 25k out = 75k tok, $0.10
			//    => Main total: 3 req, 255k tok, $0.34
			//  Image (2 req, 1 ok, 1 fail):
			//    4. gpt-5.4, /v1/responses, explicit imagegen_premium: 40k in + 10k out = 50k tok, $0.06
			//    5. gpt-5.4, /v1/responses, explicit imagegen_premium (429 failed): 0 in + 0 out = 0 tok, $0.00
			//    => Image total: 2 req (1 ok, 1 fail), 50k tok, $0.06
			//  Spark (1 req, 1 ok):
			//    6. gpt-5.3-codex-spark, /v1/responses, codex_bengalfox: 70k in + 30k out = 100k tok, $0.13
			//    => Spark total: 1 req, 100k tok, $0.13
			//  Unattributed (4 req: conflict, malformed non-string, unknown future_pool, missing-active-limit image path):
			//    7. gpt-5.4, active_limit_conflict=true: 30k in + 0 out = 30k tok, $0.03
			//    8. gpt-5.4, non-string active_limit=123 (malformed): 100k in + 0 out = 100k tok, $0.10
			//    9. gpt-5.4, unknown active_limit="future_pool": 80k in + 20k out = 100k tok, $0.12
			//   10. image-alias, /v1/images/edits, missing active_limit: 50k in + 50k out = 100k tok, $0.15
			//    => Unattributed total: 4 req, 330k tok, $0.40
			//  Account A All total: 10 req (9 ok, 1 fail), 735k tok, $0.93
			//  Conservation check: Main(3)+Image(2)+Spark(1)+Unattributed(4) == 10; 255k+50k+100k+330k == 735k; $0.34+$0.06+$0.13+$0.40 == $0.93!
			//
			// Account B (ws-1, bob — SAME workspace, different member): 1 imagegen_premium event (must NOT leak to A!).
			// Account C (ws-clean, carol — clean text+image+spark, ZERO unattributed -> ScopeMatchStatus=="complete").
			// Account D (claude — non-Codex provider regression).
			events := []usage.Event{
				mkEvent("a-1", 1_000, "codex", "a.json", "idx-a", "alice@example.com", "ws-1", "gpt-5.4", "/v1/responses", `{"quota":{"active_limit":"premium"}}`, 100_000, 50_000, false),
				mkEvent("a-2", 2_000, "codex", "a.json", "idx-a", "alice@example.com", "ws-1", "gpt-image-2", "/v1/images/edits", `{"quota":{"active_limit":"premium"}}`, 20_000, 10_000, false),
				mkEvent("a-3", 3_000, "codex", "a.json", "idx-a", "alice@example.com", "ws-1", "gpt-5.4", "/v1/responses", `{}`, 50_000, 25_000, false),
				mkEvent("a-4", 4_000, "codex", "a.json", "idx-a", "alice@example.com", "ws-1", "gpt-5.4", "/v1/responses", `{"quota":{"active_limit":"imagegen_premium"}}`, 40_000, 10_000, false),
				mkEvent("a-5", 5_000, "codex", "a.json", "idx-a", "alice@example.com", "ws-1", "gpt-5.4", "/v1/responses", `{"quota":{"active_limit":"imagegen_premium"}}`, 0, 0, true),
				mkEvent("a-6", 6_000, "codex", "a.json", "idx-a", "alice@example.com", "ws-1", codexquota.SparkModelID, "/v1/responses", `{"quota":{"active_limit":"codex_bengalfox"}}`, 70_000, 30_000, false),
				mkEvent("a-7", 7_000, "codex", "a.json", "idx-a", "alice@example.com", "ws-1", "gpt-5.4", "/v1/responses", `{"quota":{"active_limit_conflict":true}}`, 30_000, 0, false),
				mkEvent("a-8", 8_000, "codex", "a.json", "idx-a", "alice@example.com", "ws-1", "gpt-5.4", "/v1/responses", `{"quota":{"active_limit":123}}`, 100_000, 0, false),
				mkEvent("a-9", 9_000, "codex", "a.json", "idx-a", "alice@example.com", "ws-1", "gpt-5.4", "/v1/responses", `{"quota":{"active_limit":"future_pool"}}`, 80_000, 20_000, false),
				mkEvent("a-10", 10_000, "codex", "a.json", "idx-a", "alice@example.com", "ws-1", "image-alias", "/v1/images/edits", `{}`, 50_000, 50_000, false),
				// Same workspace, different member bob
				mkEvent("b-1", 11_000, "codex", "b.json", "idx-b", "bob@example.com", "ws-1", "gpt-5.4", "/v1/responses", `{"quota":{"active_limit":"imagegen_premium"}}`, 99_000, 1_000, false),
				// Clean account carol (zero unattributed)
				mkEvent("c-1", 12_000, "codex", "c.json", "idx-c", "carol@example.com", "ws-clean", "gpt-5.4", "/v1/responses", `{"quota":{"active_limit":"premium"}}`, 100_000, 0, false),
				mkEvent("c-2", 13_000, "codex", "c.json", "idx-c", "carol@example.com", "ws-clean", "gpt-5.4", "/v1/responses", `{"quota":{"active_limit":"imagegen_premium"}}`, 150_000, 0, false),
				mkEvent("c-3", 14_000, "codex", "c.json", "idx-c", "carol@example.com", "ws-clean", codexquota.SparkModelID, "/v1/responses", `{"quota":{"active_limit":"codex_bengalfox"}}`, 50_000, 0, false),
				// Non-Codex Claude account
				mkEvent("d-1", 15_000, "claude", "d.json", "idx-d", "dana@example.com", "", "claude-sonnet-4-6", "/v1/messages", `{}`, 60_000, 40_000, false),
			}
			if _, err := st.InsertEvents(ctx, events); err != nil {
				t.Fatalf("insert events: %v", err)
			}

			svc := New(st)
			if withProjection {
				for {
					res, err := st.CatchUpUsageMonitoringProjection(ctx, 1000, base+120_000)
					if err != nil {
						t.Fatalf("catch up projection: %v", err)
					}
					if !res.Pending || res.Processed == 0 {
						break
					}
				}
				for {
					res, err := st.CatchUpUsageMonitoringStats(ctx, 1000, base+120_000)
					if err != nil {
						t.Fatalf("catch up stats: %v", err)
					}
					if !res.Pending || res.Processed == 0 {
						break
					}
				}
			} else {
				svc.monitoringReader = nil
			}
			fromMS := base
			toMS := base + 60_000
			acctA := func(key string, scope AccountWindowModelScope) AccountWindowUsageTarget {
				return AccountWindowUsageTarget{
					RequestKey:            key,
					RowKey:                "row-a",
					ProviderWindowID:      key,
					Period:                "current",
					FromMS:                fromMS,
					ToMS:                  toMS,
					AuthFileSnapshot:      "a.json",
					AuthProviderSnapshot:  "codex",
					AuthIndex:             "idx-a",
					AccountSnapshot:       "alice@example.com",
					AuthAccountIDSnapshot: "ws-1",
					ModelScope:            scope,
					ModelScopeProvided:    true,
					ModelScopeCompleteSet: true,
				}
			}
			acctC := func(key string, scope AccountWindowModelScope) AccountWindowUsageTarget {
				return AccountWindowUsageTarget{
					RequestKey:            key,
					RowKey:                "row-c",
					ProviderWindowID:      key,
					Period:                "current",
					FromMS:                fromMS,
					ToMS:                  toMS,
					AuthFileSnapshot:      "c.json",
					AuthProviderSnapshot:  "codex",
					AuthIndex:             "idx-c",
					AccountSnapshot:       "carol@example.com",
					AuthAccountIDSnapshot: "ws-clean",
					ModelScope:            scope,
					ModelScopeProvided:    true,
					ModelScopeCompleteSet: true,
				}
			}

			resp, err := svc.AccountWindowUsage(ctx, AccountWindowUsageRequest{
				Windows: []AccountWindowUsageTarget{
					acctA("a-all", AccountWindowModelScope{Kind: "all", Complete: true}),
					acctA("a-main", AccountWindowModelScope{Kind: "family", Key: codexquota.MainScopeKey, Complete: true}),
					acctA("a-image", AccountWindowModelScope{Kind: "family", Key: codexquota.ImageScopeKey, Complete: true}),
					acctA("a-spark", AccountWindowModelScope{Kind: "models", Models: []string{codexquota.SparkModelID}, Complete: true}),
					acctC("c-main", AccountWindowModelScope{Kind: "family", Key: codexquota.MainScopeKey, Complete: true}),
					acctC("c-image", AccountWindowModelScope{Kind: "family", Key: codexquota.ImageScopeKey, Complete: true}),
					{
						RequestKey:            "d-claude",
						RowKey:                "row-d",
						ProviderWindowID:      "five-hour",
						Period:                "current",
						FromMS:                fromMS,
						ToMS:                  toMS,
						AuthFileSnapshot:      "d.json",
						AuthProviderSnapshot:  "claude",
						AuthIndex:             "idx-d",
						AccountSnapshot:       "dana@example.com",
						ModelScope:            AccountWindowModelScope{Kind: "all", Complete: true},
						ModelScopeProvided:    true,
						ModelScopeCompleteSet: true,
					},
				},
			})
			if err != nil {
				t.Fatalf("AccountWindowUsage(%s): %v", mode, err)
			}

			byKey := make(map[string]AccountWindowUsageItem, len(resp.Items))
			for _, item := range resp.Items {
				byKey[item.RequestKey] = item
			}

			allA := byKey["a-all"]
			mainA := byKey["a-main"]
			imgA := byKey["a-image"]
			sparkA := byKey["a-spark"]

			if allA.TotalRequests != 10 || allA.SuccessCalls != 9 || allA.FailureCalls != 1 || allA.TotalTokens != 735_000 {
				t.Fatalf("[%s] a-all = %+v, want 10 req (9 ok, 1 fail), 735000 tok", mode, allA)
			}
			if mainA.TotalRequests != 3 || mainA.TotalTokens != 255_000 || mainA.UnmatchedRequests != 4 || mainA.ScopeMatchStatus != "partial" {
				t.Fatalf("[%s] a-main = %+v, want 3 req, 255000 tok, 4 unmatched, partial", mode, mainA)
			}
			if imgA.TotalRequests != 2 || imgA.SuccessCalls != 1 || imgA.FailureCalls != 1 || imgA.TotalTokens != 50_000 || imgA.UnmatchedRequests != 4 || imgA.ScopeMatchStatus != "partial" {
				t.Fatalf("[%s] a-image = %+v, want 2 req (1 ok, 1 fail), 50000 tok, 4 unmatched, partial", mode, imgA)
			}
			if sparkA.TotalRequests != 1 || sparkA.TotalTokens != 100_000 || sparkA.UnmatchedRequests != 0 || sparkA.ScopeMatchStatus != "complete" {
				t.Fatalf("[%s] a-spark = %+v, want 1 req, 100000 tok, 0 unmatched, complete", mode, sparkA)
			}

			// Exact hand-verifiable cost conservation.
			assertNear := func(label string, got, want float64) {
				t.Helper()
				if math.Abs(got-want) > 1e-6 {
					t.Fatalf("[%s] %s cost = %.6f, want %.6f", mode, label, got, want)
				}
			}
			assertNear("a-all", allA.TotalCost, 0.93)
			assertNear("a-main", mainA.TotalCost, 0.34)
			assertNear("a-image", imgA.TotalCost, 0.06)
			assertNear("a-spark", sparkA.TotalCost, 0.13)
			unattributedRequests := allA.TotalRequests - mainA.TotalRequests - imgA.TotalRequests - sparkA.TotalRequests
			if unattributedRequests != 4 || unattributedRequests != mainA.UnmatchedRequests || unattributedRequests != imgA.UnmatchedRequests {
				t.Fatalf("[%s] ledger conservation failed: all=%d main=%d img=%d spark=%d unmatched=%d/%d",
					mode, allA.TotalRequests, mainA.TotalRequests, imgA.TotalRequests, sparkA.TotalRequests, mainA.UnmatchedRequests, imgA.UnmatchedRequests)
			}

			// Clean account C has ScopeMatchStatus == "complete" (safe for text forecast) and exact split.
			cMain := byKey["c-main"]
			cImg := byKey["c-image"]
			if cMain.TotalRequests != 1 || cMain.TotalTokens != 100_000 || cMain.UnmatchedRequests != 0 || cMain.ScopeMatchStatus != "complete" {
				t.Fatalf("[%s] c-main = %+v, want 1 req, 100000 tok, complete", mode, cMain)
			}
			if cImg.TotalRequests != 1 || cImg.TotalTokens != 150_000 || cImg.UnmatchedRequests != 0 || cImg.ScopeMatchStatus != "complete" {
				t.Fatalf("[%s] c-image = %+v, want 1 req, 150000 tok, complete", mode, cImg)
			}

			// Non-Codex Claude regression.
			dClaude := byKey["d-claude"]
			if dClaude.TotalRequests != 1 || dClaude.TotalTokens != 100_000 {
				t.Fatalf("[%s] d-claude = %+v, want 1 req, 100000 tok", mode, dClaude)
			}

			// Insert an older image header + newer text header for the same credential to prove
			// HeaderSnapshots preserves BOTH pools in raw and projected modes.
			if _, err := st.InsertEvents(ctx, []usage.Event{
				mkEvent("e-img", 1_000, "codex", "e.json", "idx-e", "erin@example.com", "ws-e", "gpt-5.4", "/v1/responses", `{"quota":{"active_limit":"imagegen_premium","primary":{"used_percent":70,"window_minutes":1440}}}`, 10_000, 0, false),
				mkEvent("e-txt", 5_000, "codex", "e.json", "idx-e", "erin@example.com", "ws-e", "gpt-5.4", "/v1/responses", `{"quota":{"active_limit":"premium","primary":{"used_percent":15,"window_minutes":300}}}`, 10_000, 0, false),
			}); err != nil {
				t.Fatalf("[%s] insert header-pool events: %v", mode, err)
			}
			var monRepo usagemonitoring.Repository
			var metaCov int64
			if withProjection {
				monRepo = usagemonitoring.New(sqlDB)
				if _, err := st.CatchUpUsageMonitoringProjection(ctx, 1000, base+30_000); err != nil {
					t.Fatalf("catch up projection (headers): %v", err)
				}
				if _, err := monRepo.CatchUpMetadata(ctx, 1000, base+30_000); err != nil {
					t.Fatalf("catch up metadata rollup: %v", err)
				}
				if err := sqlDB.QueryRowContext(ctx, `select coverage_event_id from usage_monitoring_rollup_state where rollup_name = ?`, usagemonitoring.MetadataRollupName).Scan(&metaCov); err != nil || metaCov <= 0 {
					t.Fatalf("metadata coverage_event_id = %d (err=%v), want > 0", metaCov, err)
				}
			}
			headerRows, err := svc.HeaderSnapshots(ctx, HeaderSnapshotsRequest{Days: 30, Limit: 50})
			if err != nil {
				t.Fatalf("[%s] HeaderSnapshots: %v", mode, err)
			}
			var sawMainHeader, sawImageHeader bool
			for _, row := range headerRows.Items {
				if row.AuthFileSnapshot != "e.json" || row.ResponseMetadata == nil || row.ResponseMetadata.Quota == nil {
					continue
				}
				switch row.ResponseMetadata.Quota.ActiveLimit {
				case "premium":
					sawMainHeader = true
				case "imagegen_premium":
					sawImageHeader = true
				}
			}
			if !sawMainHeader || !sawImageHeader {
				t.Fatalf("[%s] HeaderSnapshots lost one Codex pool (main=%v, image=%v)", mode, sawMainHeader, sawImageHeader)
			}

			// Pre-upgrade compatibility: simulate an existing DB whose metadata rollup already
			// moved CoverageEventID past both events and only retained the single-slot text row.
			if withProjection {
				if _, err := sqlDB.ExecContext(ctx, `delete from usage_monitoring_header_latest_v1 where snapshot_key like '%|pool:imagegen'`); err != nil {
					t.Fatalf("simulate pre-upgrade single-slot rollup: %v", err)
				}
				if _, err := sqlDB.ExecContext(ctx, `delete from usage_monitoring_rollup_state where rollup_name = 'codex_image_header_pool_compat'`); err != nil {
					t.Fatalf("reset compat marker: %v", err)
				}
				var storedTextRows int
				if err := sqlDB.QueryRowContext(ctx, `select count(*) from usage_monitoring_header_latest_v1 where auth_file_snapshot = 'e.json'`).Scan(&storedTextRows); err != nil || storedTextRows != 1 {
					t.Fatalf("pre-upgrade stored text rows for e.json = %d (err=%v), want 1", storedTextRows, err)
				}
				compatRows, err := svc.HeaderSnapshots(ctx, HeaderSnapshotsRequest{Days: 30, Limit: 50})
				if err != nil {
					t.Fatalf("HeaderSnapshots(pre-upgrade compat): %v", err)
				}
				var compatMain, compatImage bool
				for _, row := range compatRows.Items {
					if row.AuthFileSnapshot != "e.json" || row.ResponseMetadata == nil || row.ResponseMetadata.Quota == nil {
						continue
					}
					switch row.ResponseMetadata.Quota.ActiveLimit {
					case "premium":
						compatMain = true
					case "imagegen_premium":
						compatImage = true
					}
				}
				if !compatMain || !compatImage {
					t.Fatalf("pre-upgrade rollup compat lost Codex image pool (main=%v, image=%v)", compatMain, compatImage)
				}
				// Next CatchUpMetadata performs one-time bounded backfill and marks compat ready so
				// subsequent reads skip the compat scan completely.
				if _, err := monRepo.CatchUpMetadata(ctx, 1000, base+31_000); err != nil {
					t.Fatalf("second CatchUpMetadata(compat backfill): %v", err)
				}
				var repopulatedImageRows int
				if err := sqlDB.QueryRowContext(ctx, `select count(*) from usage_monitoring_header_latest_v1 where auth_file_snapshot = 'e.json' and snapshot_key like '%|pool:imagegen'`).Scan(&repopulatedImageRows); err != nil || repopulatedImageRows != 1 {
					t.Fatalf("repopulated |pool:imagegen rows for e.json = %d (err=%v), want 1", repopulatedImageRows, err)
				}
				var compatReady string
				var compatCov int64
				if err := sqlDB.QueryRowContext(ctx, `select status, coverage_event_id from usage_monitoring_rollup_state where rollup_name = 'codex_image_header_pool_compat'`).Scan(&compatReady, &compatCov); err != nil || compatReady != "ready" || compatCov < metaCov {
					t.Fatalf("codex_image_header_pool_compat = (%q, %d) (err=%v), want ready & >= %d", compatReady, compatCov, err, metaCov)
				}

				// Upgrade -> Rollback -> Re-upgrade + >30d (60d) image header test:
				// Simulate an older binary consuming a 60d-old image header and a newer text header
				// under single-slot keys while advancing metadata.coverage_event_id WITHOUT updating
				// codex_image_header_pool_compat.coverage_event_id.
				sixtyDaysAgo := -int64(60 * 24 * 60 * 60 * 1000)
				if _, err := st.InsertEvents(ctx, []usage.Event{
					mkEvent("f-img-60d", sixtyDaysAgo, "codex", "f.json", "idx-f", "frank@example.com", "ws-f", "gpt-5.4", "/v1/responses", `{"quota":{"active_limit":"imagegen_premium","primary":{"used_percent":55,"window_minutes":1440}}}`, 10_000, 0, false),
					mkEvent("f-txt-now", 8_000, "codex", "f.json", "idx-f", "frank@example.com", "ws-f", "gpt-5.4", "/v1/responses", `{"quota":{"active_limit":"premium","primary":{"used_percent":10,"window_minutes":300}}}`, 10_000, 0, false),
				}); err != nil {
					t.Fatalf("insert rollback events: %v", err)
				}
				var maxEventID int64
				if err := sqlDB.QueryRowContext(ctx, `select max(id) from usage_events`).Scan(&maxEventID); err != nil {
					t.Fatalf("select max event id: %v", err)
				}
				// Advance metadata coverage as if old single-slot binary ran (no |pool:imagegen written, witness stays at old compatCov).
				if _, err := sqlDB.ExecContext(ctx, `update usage_monitoring_rollup_state set coverage_event_id = ?, target_event_id = ? where rollup_name = ?`, maxEventID, maxEventID, usagemonitoring.MetadataRollupName); err != nil {
					t.Fatalf("simulate rollback metadata advance: %v", err)
				}
				rollbackRows, err := svc.HeaderSnapshots(ctx, HeaderSnapshotsRequest{Days: 90, Limit: 50})
				if err != nil {
					t.Fatalf("HeaderSnapshots(post-rollback): %v", err)
				}
				var saw60dImage bool
				for _, row := range rollbackRows.Items {
					if row.AuthFileSnapshot == "f.json" && row.ResponseMetadata != nil && row.ResponseMetadata.Quota != nil && row.ResponseMetadata.Quota.ActiveLimit == "imagegen_premium" {
						saw60dImage = true
					}
				}
				if !saw60dImage {
					t.Fatalf("post-rollback HeaderSnapshots(90d) lost 60d-old imagegen_premium header")
				}
				// Re-upgraded CatchUpMetadata backfills the rollback gap in bounded read-first chunks
				// and preserves the 60d-old image header even beyond 30d!
				if _, err := monRepo.CatchUpMetadata(ctx, 1000, base+40_000); err != nil {
					t.Fatalf("post-rollback CatchUpMetadata: %v", err)
				}
				var fImageRows int
				if err := sqlDB.QueryRowContext(ctx, `select count(*) from usage_monitoring_header_latest_v1 where auth_file_snapshot = 'f.json' and snapshot_key like '%|pool:imagegen'`).Scan(&fImageRows); err != nil || fImageRows != 1 {
					t.Fatalf("post-rollback repopulated |pool:imagegen rows for f.json = %d (err=%v), want 1", fImageRows, err)
				}
				if err := sqlDB.QueryRowContext(ctx, `select coverage_event_id from usage_monitoring_rollup_state where rollup_name = 'codex_image_header_pool_compat'`).Scan(&compatCov); err != nil || compatCov != maxEventID {
					t.Fatalf("post-rollback witness coverage_event_id = %d (err=%v), want %d", compatCov, err, maxEventID)
				}

				// Reverse-order single-slot rollback test: older text t1 then newer image t2
				// under old single-slot writer leaves ONLY image in the base snapshot_key.
				// Both pre-catchup read AND post-catchup backfill MUST restore text t1 AND image t2!
				if _, err := st.InsertEvents(ctx, []usage.Event{
					mkEvent("g-txt-t1", 10_000, "codex", "g.json", "idx-g", "grace@example.com", "ws-g", "gpt-5.4", "/v1/responses", `{"quota":{"active_limit":"premium","primary":{"used_percent":22,"window_minutes":300}}}`, 10_000, 0, false),
					mkEvent("g-img-t2", 14_000, "codex", "g.json", "idx-g", "grace@example.com", "ws-g", "gpt-5.4", "/v1/responses", `{"quota":{"active_limit":"imagegen_premium","primary":{"used_percent":88,"window_minutes":1440}}}`, 10_000, 0, false),
				}); err != nil {
					t.Fatalf("insert reverse-order rollback events: %v", err)
				}
				var maxAfterG int64
				if err := sqlDB.QueryRowContext(ctx, `select max(id) from usage_events`).Scan(&maxAfterG); err != nil {
					t.Fatalf("select max event id after g: %v", err)
				}
				// Simulate old single-slot writer storing ONLY g-img-t2 under the base key (without |pool:imagegen)
				// while advancing metadata coverage past g without advancing the witness.
				if _, err := monRepo.CatchUpMetadata(ctx, 1000, base+50_000); err != nil {
					t.Fatalf("catch up g before simulating legacy single-slot overwrite: %v", err)
				}
				if _, err := sqlDB.ExecContext(ctx, `delete from usage_monitoring_header_latest_v1 where auth_file_snapshot = 'g.json' and snapshot_key not like '%|pool:imagegen'`); err != nil {
					t.Fatalf("drop g text slot: %v", err)
				}
				if _, err := sqlDB.ExecContext(ctx, `update usage_monitoring_header_latest_v1 set snapshot_key = replace(snapshot_key, '|pool:imagegen', '') where auth_file_snapshot = 'g.json' and snapshot_key like '%|pool:imagegen'`); err != nil {
					t.Fatalf("move g image row into legacy base slot: %v", err)
				}
				if _, err := sqlDB.ExecContext(ctx, `update usage_monitoring_rollup_state set coverage_event_id = ?, target_event_id = ? where rollup_name = 'codex_image_header_pool_compat'`, compatCov, compatCov); err != nil {
					t.Fatalf("rewind witness before g: %v", err)
				}
				if _, err := sqlDB.ExecContext(ctx, `update usage_monitoring_rollup_state set coverage_event_id = ?, target_event_id = ? where rollup_name = ?`, maxAfterG, maxAfterG, usagemonitoring.MetadataRollupName); err != nil {
					t.Fatalf("advance metadata past g: %v", err)
				}
				revRows, err := svc.HeaderSnapshots(ctx, HeaderSnapshotsRequest{Days: 30, Limit: 50})
				if err != nil {
					t.Fatalf("HeaderSnapshots(reverse rollback read): %v", err)
				}
				var revMain, revImg bool
				for _, row := range revRows.Items {
					if row.AuthFileSnapshot != "g.json" || row.ResponseMetadata == nil || row.ResponseMetadata.Quota == nil {
						continue
					}
					switch row.ResponseMetadata.Quota.ActiveLimit {
					case "premium":
						revMain = true
					case "imagegen_premium":
						revImg = true
					}
				}
				if !revMain || !revImg {
					t.Fatalf("reverse-order rollback read lost a pool (main=%v, image=%v)", revMain, revImg)
				}
				if _, err := monRepo.CatchUpMetadata(ctx, 1000, base+55_000); err != nil {
					t.Fatalf("reverse-order CatchUpMetadata: %v", err)
				}
				revAfterCatchup, err := svc.HeaderSnapshots(ctx, HeaderSnapshotsRequest{Days: 30, Limit: 50})
				if err != nil {
					t.Fatalf("HeaderSnapshots(reverse post-catchup): %v", err)
				}
				revMain, revImg = false, false
				for _, row := range revAfterCatchup.Items {
					if row.AuthFileSnapshot != "g.json" || row.ResponseMetadata == nil || row.ResponseMetadata.Quota == nil {
						continue
					}
					switch row.ResponseMetadata.Quota.ActiveLimit {
					case "premium":
						revMain = true
					case "imagegen_premium":
						revImg = true
					}
				}
				if !revMain || !revImg {
					t.Fatalf("reverse-order post-catchup lost a pool (main=%v, image=%v)", revMain, revImg)
				}

				// Archived/unrelated credential preservation test:
				// Seed an unrelated legacy base-key image row whose raw event was already pruned,
				// then trigger another credential's compat chunk and verify the archived row survives untouched!
				if _, err := sqlDB.ExecContext(ctx, `insert into usage_monitoring_header_latest_v1 (
					snapshot_key, event_id, event_hash, timestamp_ms,
					auth_file_snapshot, auth_index, account_snapshot, auth_label_snapshot,
					auth_provider_snapshot, auth_account_id_snapshot, auth_project_id_snapshot,
					source, source_hash, response_metadata_json,
					header_quota_plan_type, header_error_kind, header_error_code, header_trace_id, updated_at_ms
				) values (
					'codex|archived-legacy.json', 1, 'archived-img-1', ?,
					'archived-legacy.json', 'idx-archived', 'archived@example.com', '',
					'codex', 'ws-archived', '', '', '',
					'{"quota":{"active_limit":"imagegen_premium","primary":{"used_percent":95,"window_minutes":1440}}}',
					'team', '', '', '', ?
				)`, base, base+60_000); err != nil {
					t.Fatalf("seed archived unrelated legacy image row: %v", err)
				}
				if _, err := sqlDB.ExecContext(ctx, `update usage_monitoring_rollup_state set coverage_event_id = ?, target_event_id = ? where rollup_name = 'codex_image_header_pool_compat'`, compatCov, compatCov); err != nil {
					t.Fatalf("rewind witness for archived preservation check: %v", err)
				}
				if _, err := monRepo.CatchUpMetadata(ctx, 1000, base+61_000); err != nil {
					t.Fatalf("CatchUpMetadata(archived preservation): %v", err)
				}
				var archivedSurvived int
				if err := sqlDB.QueryRowContext(ctx, `select count(*) from usage_monitoring_header_latest_v1 where snapshot_key = 'codex|archived-legacy.json'`).Scan(&archivedSurvived); err != nil || archivedSurvived != 1 {
					t.Fatalf("unrelated archived legacy image row count = %d (err=%v), want 1 (must not be deleted)", archivedSurvived, err)
				}

				// Same-credential newer archived image + pre-witness text rollback test:
				// Seed a newer stored legacy base-slot image row (ts = base+90_000, raw pruned) for rev.json,
				// put witness BETWEEN revText (pre-witness) and revImg (post-witness),
				// verify foreground read BEFORE catch-up recovers pre-witness text,
				// AND verify catch-up losslessly re-keys the newer base-slot image into |pool:imagegen without regressing to revImg!
				var revTextID int64
				if err := sqlDB.QueryRowContext(ctx, `select id from usage_events where auth_file_snapshot = 'g.json' and response_metadata_json like '%"premium"%' order by id desc limit 1`).Scan(&revTextID); err != nil {
					t.Fatalf("lookup g-txt-t1 id: %v", err)
				}
				var revBaseKey string
				if err := sqlDB.QueryRowContext(ctx, `select snapshot_key from usage_monitoring_header_latest_v1 where auth_file_snapshot = 'g.json' and snapshot_key not like '%|pool:imagegen' limit 1`).Scan(&revBaseKey); err != nil {
					t.Fatalf("lookup g.json base snapshot_key: %v", err)
				}
				if _, err := sqlDB.ExecContext(ctx, `delete from usage_monitoring_header_latest_v1 where auth_file_snapshot = 'g.json' and snapshot_key like '%|pool:imagegen'`); err != nil {
					t.Fatalf("remove g.json |pool:imagegen: %v", err)
				}
				if _, err := sqlDB.ExecContext(ctx, `update usage_monitoring_header_latest_v1
					set event_id = 999999, event_hash = 'archived-newer-g-img', timestamp_ms = ?,
					    response_metadata_json = '{"quota":{"active_limit":"imagegen_premium","primary":{"used_percent":99,"window_minutes":1440}}}'
					where snapshot_key = ?`, base+90_000, revBaseKey); err != nil {
					t.Fatalf("seed same-key newer archived image in base slot: %v", err)
				}
				if _, err := sqlDB.ExecContext(ctx, `update usage_monitoring_rollup_state set coverage_event_id = ?, target_event_id = ? where rollup_name = 'codex_image_header_pool_compat'`, revTextID, revTextID); err != nil {
					t.Fatalf("set witness after g-txt-t1: %v", err)
				}
				// Foreground read BEFORE catch-up MUST recover pre-witness text t1!
				fgRows, err := svc.HeaderSnapshots(ctx, HeaderSnapshotsRequest{Days: 30, Limit: 50})
				if err != nil {
					t.Fatalf("HeaderSnapshots(pre-witness text rollback): %v", err)
				}
				var fgText, fgImg bool
				for _, row := range fgRows.Items {
					if row.AuthFileSnapshot != "g.json" || row.ResponseMetadata == nil || row.ResponseMetadata.Quota == nil {
						continue
					}
					switch row.ResponseMetadata.Quota.ActiveLimit {
					case "premium":
						fgText = true
					case "imagegen_premium":
						fgImg = true
					}
				}
				if !fgText || !fgImg {
					t.Fatalf("foreground pre-witness text rollback lost a pool (text=%v, image=%v)", fgText, fgImg)
				}
				// CatchUpMetadata MUST losslessly re-key the newer archived base-slot image (ts=base+90_000) into |pool:imagegen!
				if _, err := monRepo.CatchUpMetadata(ctx, 1000, base+95_000); err != nil {
					t.Fatalf("CatchUpMetadata(same-key archived re-key): %v", err)
				}
				var preservedTS int64
				if err := sqlDB.QueryRowContext(ctx, `select timestamp_ms from usage_monitoring_header_latest_v1 where snapshot_key = ?`, revBaseKey+"|pool:imagegen").Scan(&preservedTS); err != nil {
					t.Fatalf("lookup re-keyed |pool:imagegen row: %v", err)
				}
				if preservedTS != base+90_000 {
					t.Fatalf("same-key archived newer image regressed: timestamp_ms=%d, want %d", preservedTS, base+90_000)
				}

				// Source-backed credential (empty auth_file_snapshot) pre-witness text rollback test:
				// text t1 (pre-witness) overwritten by post-witness image t2 under old single-slot writer
				// MUST be recovered on BOTH foreground read AND CatchUpMetadata!
				srcTxt := mkEvent("src-txt-t1", 100_000, "codex", "", "idx-src", "", "ws-src", "gpt-5.4", "/v1/responses", `{"quota":{"active_limit":"premium","primary":{"used_percent":18,"window_minutes":300}}}`, 10_000, 0, false)
				srcTxt.Source = "codex-src-cred"
				srcTxt.SourceHash = "hash-src-cred"
				srcImg := mkEvent("src-img-t2", 104_000, "codex", "", "idx-src", "", "ws-src", "gpt-5.4", "/v1/responses", `{"quota":{"active_limit":"imagegen_premium","primary":{"used_percent":77,"window_minutes":1440}}}`, 10_000, 0, false)
				srcImg.Source = "codex-src-cred"
				srcImg.SourceHash = "hash-src-cred"
				if _, err := st.InsertEvents(ctx, []usage.Event{srcTxt, srcImg}); err != nil {
					t.Fatalf("insert source-backed rollback events: %v", err)
				}
				if _, err := monRepo.CatchUpMetadata(ctx, 1000, base+110_000); err != nil {
					t.Fatalf("catch up source-backed events: %v", err)
				}
				var srcTxtID, maxAfterSrc int64
				if err := sqlDB.QueryRowContext(ctx, `select id from usage_events where source = 'codex-src-cred' and response_metadata_json like '%"premium"%' order by id desc limit 1`).Scan(&srcTxtID); err != nil {
					t.Fatalf("lookup src-txt-t1 id: %v", err)
				}
				if err := sqlDB.QueryRowContext(ctx, `select max(id) from usage_events`).Scan(&maxAfterSrc); err != nil {
					t.Fatalf("select max event id after src: %v", err)
				}
				if _, err := sqlDB.ExecContext(ctx, `delete from usage_monitoring_header_latest_v1 where source = 'codex-src-cred' and snapshot_key not like '%|pool:imagegen'`); err != nil {
					t.Fatalf("drop source text slot: %v", err)
				}
				if _, err := sqlDB.ExecContext(ctx, `update usage_monitoring_header_latest_v1 set snapshot_key = replace(snapshot_key, '|pool:imagegen', '') where source = 'codex-src-cred' and snapshot_key like '%|pool:imagegen'`); err != nil {
					t.Fatalf("move source image into base slot: %v", err)
				}
				if _, err := sqlDB.ExecContext(ctx, `update usage_monitoring_rollup_state set coverage_event_id = ?, target_event_id = ? where rollup_name = 'codex_image_header_pool_compat'`, srcTxtID, srcTxtID); err != nil {
					t.Fatalf("set witness after src-txt-t1: %v", err)
				}
				if _, err := sqlDB.ExecContext(ctx, `update usage_monitoring_rollup_state set coverage_event_id = ?, target_event_id = ? where rollup_name = ?`, maxAfterSrc, maxAfterSrc, usagemonitoring.MetadataRollupName); err != nil {
					t.Fatalf("advance metadata past src: %v", err)
				}
				srcFgRows, err := svc.HeaderSnapshots(ctx, HeaderSnapshotsRequest{Days: 30, Limit: 50})
				if err != nil {
					t.Fatalf("HeaderSnapshots(source pre-witness rollback): %v", err)
				}
				var srcFgTxt, srcFgImg bool
				for _, row := range srcFgRows.Items {
					if row.Source != "codex-src-cred" || row.ResponseMetadata == nil || row.ResponseMetadata.Quota == nil {
						continue
					}
					switch row.ResponseMetadata.Quota.ActiveLimit {
					case "premium":
						srcFgTxt = true
					case "imagegen_premium":
						srcFgImg = true
					}
				}
				if !srcFgTxt || !srcFgImg {
					t.Fatalf("source-backed foreground rollback lost a pool (text=%v, image=%v)", srcFgTxt, srcFgImg)
				}
				if _, err := monRepo.CatchUpMetadata(ctx, 1000, base+115_000); err != nil {
					t.Fatalf("CatchUpMetadata(source-backed rollback): %v", err)
				}
				srcPostRows, err := svc.HeaderSnapshots(ctx, HeaderSnapshotsRequest{Days: 30, Limit: 50})
				if err != nil {
					t.Fatalf("HeaderSnapshots(source post-catchup): %v", err)
				}
				var srcPostTxt, srcPostImg bool
				for _, row := range srcPostRows.Items {
					if row.Source != "codex-src-cred" || row.ResponseMetadata == nil || row.ResponseMetadata.Quota == nil {
						continue
					}
					switch row.ResponseMetadata.Quota.ActiveLimit {
					case "premium":
						srcPostTxt = true
					case "imagegen_premium":
						srcPostImg = true
					}
				}
				if !srcPostTxt || !srcPostImg {
					t.Fatalf("source-backed post-catchup lost a pool (text=%v, image=%v)", srcPostTxt, srcPostImg)
				}
			}
		})
	}
}
