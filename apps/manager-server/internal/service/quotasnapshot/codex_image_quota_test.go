package quotasnapshot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"
	"time"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/codexquota"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
	sqliterepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/sqlite"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/store"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/usage"
)

func codexWorkspaceAccount(file, authIndex, member, workspace string) AccountTarget {
	return AccountTarget{
		AuthFileSnapshot:      file,
		AuthProviderSnapshot:  "codex",
		AuthIndex:             authIndex,
		AccountSnapshot:       member,
		AuthAccountIDSnapshot: workspace,
	}
}

func testEventHash(label string) string {
	sum := sha256.Sum256([]byte(label))
	return hex.EncodeToString(sum[:])
}

func makeCodexHeaderEvent(
	hash string,
	tsMS int64,
	account AccountTarget,
	modelName, path string,
	quota *usage.HeaderQuotaMetadata,
) usage.Event {
	meta := &usage.ResponseHeaderMetadata{Quota: quota}
	rawMeta, _ := json.Marshal(meta)
	return usage.Event{
		EventHash:             testEventHash(hash),
		TimestampMS:           tsMS,
		Provider:              "codex",
		Model:                 modelName,
		AnalyticsModel:        modelName,
		RequestedModel:        modelName,
		ResolvedModel:         modelName,
		Path:                  path,
		AuthFileSnapshot:      account.AuthFileSnapshot,
		AuthProviderSnapshot:  account.AuthProviderSnapshot,
		AuthIndex:             account.AuthIndex,
		AccountSnapshot:       account.AccountSnapshot,
		AuthAccountIDSnapshot: account.AuthAccountIDSnapshot,
		ResponseMetadata:      meta,
		ResponseMetadataJSON:  string(rawMeta),
	}
}

func findWindowByID(windows []Window, providerWindowID string) *Window {
	for index := range windows {
		if windows[index].ProviderWindowID == providerWindowID {
			return &windows[index]
		}
	}
	return nil
}

func TestCodexImageQuotaSnapshotIsolationLifecycleAndCompat(t *testing.T) {
	ctx := context.Background()
	nowMS := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC).UnixMilli()
	service, dbPath := newQuotaSnapshotTestServiceWithPath(t, nowMS)

	acctA := codexWorkspaceAccount("codex-a.json", "auth-a", "alice@example.com", "ws-shared-1")
	acctB := codexWorkspaceAccount("codex-b.json", "auth-b", "bob@example.com", "ws-shared-1")
	pureImgAcct := codexWorkspaceAccount("codex-img.json", "auth-img", "img@example.com", "ws-img-1")

	textReset5h := nowMS + int64(3*time.Hour/time.Millisecond)
	textReset7d := nowMS + int64(5*24*time.Hour/time.Millisecond)
	imgReset24h := nowMS + int64(20*time.Hour/time.Millisecond)
	imgReset24hNext := nowMS + int64(44*time.Hour/time.Millisecond)

	// 1) Pure text 5h + Weekly on acctA, pure image 24h on pureImgAcct.
	textEvent := makeCodexHeaderEvent("evt-text-1", nowMS-10_000, acctA, "gpt-5.4", "/v1/responses", &usage.HeaderQuotaMetadata{
		PlanType:    "team",
		ActiveLimit: "premium",
		Primary:     &usage.HeaderQuotaWindow{UsedPercent: new(float64(25)), ResetAtMS: textReset5h, WindowMinutes: new(float64(300))},
		Secondary:   &usage.HeaderQuotaWindow{UsedPercent: new(float64(40)), ResetAtMS: textReset7d, WindowMinutes: new(float64(10080))},
	})
	pureImgEvent := makeCodexHeaderEvent("evt-pure-img-1", nowMS-9_000, pureImgAcct, "gpt-5.4", "/v1/responses", &usage.HeaderQuotaMetadata{
		PlanType:    "team",
		ActiveLimit: "imagegen_premium",
		Primary:     &usage.HeaderQuotaWindow{UsedPercent: new(float64(60)), ResetAtMS: imgReset24h, WindowMinutes: new(float64(1440))},
	})
	if err := service.WriteUsageEvents(ctx, []usage.Event{textEvent, pureImgEvent}); err != nil {
		t.Fatalf("write initial events: %v", err)
	}

	// 2) Newer explicit imagegen_premium Responses event on acctA (same model gpt-5.4) must NOT overwrite text 5h/weekly.
	imgEventA := makeCodexHeaderEvent("evt-img-a-1", nowMS-5_000, acctA, "gpt-5.4", "/v1/responses", &usage.HeaderQuotaMetadata{
		PlanType:    "team",
		ActiveLimit: "imagegen_premium",
		Primary:     &usage.HeaderQuotaWindow{UsedPercent: new(float64(100)), ResetAtMS: imgReset24h, WindowMinutes: new(float64(1440))},
	})
	// 3) Conflicting and malformed ActiveLimit events on acctA must be refused (neither text nor image polluted).
	conflictEventA := makeCodexHeaderEvent("evt-conflict-a", nowMS-4_000, acctA, "gpt-5.4", "/v1/responses", &usage.HeaderQuotaMetadata{
		PlanType:            "team",
		ActiveLimitConflict: true,
		Primary:             &usage.HeaderQuotaWindow{UsedPercent: new(float64(99)), ResetAtMS: textReset5h, WindowMinutes: new(float64(300))},
	})
	malformedEventA := makeCodexHeaderEvent("evt-malformed-a", nowMS-3_500, acctA, "gpt-5.4", "/v1/responses", &usage.HeaderQuotaMetadata{
		PlanType:    "team",
		ActiveLimit: "imagegen_premium\n",
		Primary:     &usage.HeaderQuotaWindow{UsedPercent: new(float64(98)), ResetAtMS: imgReset24h, WindowMinutes: new(float64(1440))},
	})
	// 4) Explicit premium historical image request stays in main text pool.
	histPremiumImgA := makeCodexHeaderEvent("evt-premium-img-a", nowMS-3_000, acctA, "gpt-image-2", "/v1/images/edits", &usage.HeaderQuotaMetadata{
		PlanType:    "team",
		ActiveLimit: "premium",
		Primary:     &usage.HeaderQuotaWindow{UsedPercent: new(float64(30)), ResetAtMS: textReset5h, WindowMinutes: new(float64(300))},
		Secondary:   &usage.HeaderQuotaWindow{UsedPercent: new(float64(42)), ResetAtMS: textReset7d, WindowMinutes: new(float64(10080))},
	})
	// 5) Out-of-order older image event and duplicate event must not regress image window.
	olderImgEventA := makeCodexHeaderEvent("evt-img-a-older", nowMS-20_000, acctA, "gpt-5.4", "/v1/responses", &usage.HeaderQuotaMetadata{
		PlanType:    "team",
		ActiveLimit: "imagegen_premium",
		Primary:     &usage.HeaderQuotaWindow{UsedPercent: new(float64(10)), ResetAtMS: imgReset24h, WindowMinutes: new(float64(1440))},
	})
	// 6) Different member in same workspace (acctB) gets only text; must stay isolated from acctA's image pool.
	textEventB := makeCodexHeaderEvent("evt-text-b-1", nowMS-2_500, acctB, "gpt-5.4", "/v1/responses", &usage.HeaderQuotaMetadata{
		PlanType:    "team",
		ActiveLimit: "premium",
		Primary:     &usage.HeaderQuotaWindow{UsedPercent: new(float64(15)), ResetAtMS: textReset5h, WindowMinutes: new(float64(300))},
	})
	if err := service.WriteUsageEvents(ctx, []usage.Event{
		imgEventA, imgEventA, conflictEventA, malformedEventA, histPremiumImgA, olderImgEventA, textEventB,
	}); err != nil {
		t.Fatalf("write mixed events: %v", err)
	}

	// 7) Complete text refresh on codex:rate-limits (api_query) MUST NOT delete/deactivate codex:imagegen!
	for i := range 3 {
		obsAt := nowMS - 2_000 + int64(i*500)
		fiveStart := textReset5h - int64(5*time.Hour/time.Millisecond)
		weekStart := textReset7d - int64(7*24*time.Hour/time.Millisecond)
		dur5h := int64(18000)
		dur7d := int64(604800)
		if _, err := service.Write(ctx, WriteRequest{
			Entries: []WriteEntry{{
				Provider: "codex",
				Account:  acctA,
				Observation: &ObservationInput{
					Source:              "api_query",
					SourceObservationID: "api-poll-" + string(rune('a'+i)),
					ObservedAtMS:        obsAt,
					InventoryScopeKey:   codexquota.MainInventoryScopeKey,
					InventoryMode:       "complete",
				},
				Windows: []WindowInput{
					{
						ProviderWindowID: "five-hour", WindowKind: "five_hour", WindowMode: "fixed",
						ModelScopeKind: "family", ModelScopeKey: codexquota.MainScopeKey,
						Source: "api_query", ObservedAtMS: obsAt, BoundaryAccuracy: "exact",
						CycleStartMS: &fiveStart, CycleEndMS: &textReset5h, DurationSeconds: &dur5h,
						UsedPercent: new(float64(32)), PlanType: "team",
					},
					{
						ProviderWindowID: "weekly", WindowKind: "weekly", WindowMode: "fixed",
						ModelScopeKind: "family", ModelScopeKey: codexquota.MainScopeKey,
						Source: "api_query", ObservedAtMS: obsAt, BoundaryAccuracy: "exact",
						CycleStartMS: &weekStart, CycleEndMS: &textReset7d, DurationSeconds: &dur7d,
						UsedPercent: new(float64(44)), PlanType: "team",
					},
				},
			}},
		}); err != nil {
			t.Fatalf("complete text refresh %d: %v", i, err)
		}
	}

	// Verify response_header on codex:imagegen cannot be upgraded to complete mode.
	dur24h := int64(86400)
	imgStartNext := imgReset24hNext - int64(24*time.Hour/time.Millisecond)
	if _, err := service.Write(ctx, WriteRequest{
		Entries: []WriteEntry{{
			Provider: "codex",
			Account:  acctA,
			Observation: &ObservationInput{
				Source:              "response_header",
				SourceObservationID: "img-header-try-complete",
				ObservedAtMS:        nowMS - 100,
				InventoryScopeKey:   codexquota.ImageInventoryScopeKey,
				InventoryMode:       "complete", // must be coerced to partial
			},
			Windows: []WindowInput{{
				ProviderWindowID: "imagegen-premium-0-window-1d-0", WindowKind: "daily", WindowMode: "fixed",
				ModelScopeKind: "family", ModelScopeKey: codexquota.ImageScopeKey,
				Source: "response_header", ObservedAtMS: nowMS - 100, BoundaryAccuracy: "exact",
				CycleStartMS: &imgStartNext, CycleEndMS: &imgReset24hNext, DurationSeconds: &dur24h,
				UsedPercent: new(float64(50)), PlanType: "team",
			}},
		}},
	}); err != nil {
		t.Fatalf("write image header attempt complete: %v", err)
	}

	// Query all three accounts.
	resp, err := service.Query(ctx, QueryRequest{
		Accounts: []QueryAccount{
			{RowKey: "a", Provider: "codex", Account: acctA},
			{RowKey: "b", Provider: "codex", Account: acctB},
			{RowKey: "pure-img", Provider: "codex", Account: pureImgAcct},
		},
	})
	if err != nil {
		t.Fatalf("query snapshots: %v", err)
	}
	if len(resp.Items) != 3 {
		t.Fatalf("accounts count = %d, want 3", len(resp.Items))
	}

	// acctA: 5h (32%), weekly (44%), AND imagegen-premium-0-window-1d-0 (50%, reset at imgReset24hNext != text resets).
	aWindows := resp.Items[0].Windows
	w5h := findWindowByID(aWindows, "five-hour")
	w7d := findWindowByID(aWindows, "weekly")
	wImg := findWindowByID(aWindows, "imagegen-premium-0-window-1d-0")
	if w5h == nil || w5h.UsedPercent == nil || *w5h.UsedPercent != 32 {
		t.Fatalf("acctA five-hour = %+v, want 32%%", w5h)
	}
	if w7d == nil || w7d.UsedPercent == nil || *w7d.UsedPercent != 44 {
		t.Fatalf("acctA weekly = %+v, want 44%%", w7d)
	}
	if wImg == nil || wImg.UsedPercent == nil || *wImg.UsedPercent != 50 || wImg.ModelScopeKey != codexquota.ImageScopeKey || wImg.Availability != "active" {
		t.Fatalf("acctA image window = %+v, want active 50%% imagegen_premium", wImg)
	}
	if wImg.CycleEndMS == nil || *wImg.CycleEndMS != imgReset24hNext {
		t.Fatalf("acctA image reset = %v, want %d (independent of text reset %d)", wImg.CycleEndMS, imgReset24hNext, textReset5h)
	}

	// acctB (same workspace, different member): must NOT have image window.
	if wImgB := findWindowByID(resp.Items[1].Windows, "imagegen-premium-0-window-1d-0"); wImgB != nil {
		t.Fatalf("same-workspace member B leaked image window: %+v", wImgB)
	}

	// pureImgAcct: only image window.
	pWindows := resp.Items[2].Windows
	if len(pWindows) != 1 || pWindows[0].ProviderWindowID != "imagegen-premium-0-window-1d-0" || pWindows[0].ModelScopeKey != codexquota.ImageScopeKey {
		t.Fatalf("pure image account windows = %+v", pWindows)
	}

	// Verify observation inventory_mode for codex:imagegen response_header was coerced to partial in SQLite.
	sqlDB, err := sqliterepo.Open(dbPath)
	if err != nil {
		t.Fatalf("reopen sqlite: %v", err)
	}
	defer sqlDB.Close()
	var mode string
	if err := sqlDB.QueryRow(`select inventory_mode from account_quota_observations where source_observation_id = 'img-header-try-complete'`).Scan(&mode); err != nil {
		t.Fatalf("query observation mode: %v", err)
	}
	if mode != "partial" {
		t.Fatalf("codex:imagegen response_header inventory_mode = %q, want partial", mode)
	}
}

func TestCodexLegacyDailySnapshotRecoveryAndExpiration(t *testing.T) {
	ctx := context.Background()
	nowMS := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC).UnixMilli()
	service, dbPath := newQuotaSnapshotTestServiceWithPath(t, nowMS)

	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	acctProven := codexWorkspaceAccount("legacy-proven.json", "auth-p", "proven@example.com", "ws-leg")
	acctUnproven := codexWorkspaceAccount("legacy-unproven.json", "auth-u", "unproven@example.com", "ws-leg")
	acctConflict := codexWorkspaceAccount("legacy-conflict.json", "auth-c", "conflict@example.com", "ws-leg")
	acctExpired := codexWorkspaceAccount("legacy-expired.json", "auth-e", "expired@example.com", "ws-leg")

	obsAt := nowMS - 1_000
	futureEnd := nowMS + int64(12*time.Hour/time.Millisecond)
	pastEnd := nowMS - int64(2*time.Hour/time.Millisecond)
	dur24h := int64(86400)

	// Persist original usage_events backing legacy rows:
	// - acctProven has explicit imagegen_premium
	// - acctUnproven has explicit premium (NOT imagegen_premium)
	// - acctConflict has active_limit_conflict: true
	// - acctExpired has explicit imagegen_premium but its snapshot window already expired
	events := []usage.Event{
		makeCodexHeaderEvent("hash-proven", obsAt, acctProven, "gpt-5.4", "/v1/responses", &usage.HeaderQuotaMetadata{
			PlanType: "team", ActiveLimit: "imagegen_premium",
		}),
		makeCodexHeaderEvent("hash-unproven", obsAt, acctUnproven, "gpt-5.4", "/v1/responses", &usage.HeaderQuotaMetadata{
			PlanType: "team", ActiveLimit: "premium",
		}),
		makeCodexHeaderEvent("hash-conflict", obsAt, acctConflict, "gpt-5.4", "/v1/responses", &usage.HeaderQuotaMetadata{
			PlanType: "team", ActiveLimitConflict: true,
		}),
		makeCodexHeaderEvent("hash-expired", obsAt-int64(26*time.Hour/time.Millisecond), acctExpired, "gpt-5.4", "/v1/responses", &usage.HeaderQuotaMetadata{
			PlanType: "team", ActiveLimit: "imagegen_premium",
		}),
	}
	if _, err := st.InsertEvents(ctx, events); err != nil {
		t.Fatalf("insert usage events: %v", err)
	}

	// Write legacy window-1d-0 snapshots under codex_main (simulating pre-fix persisted rows).
	writeLegacyDaily := func(acct AccountTarget, obsID string, observedAt, endMS int64) {
		t.Helper()
		startMS := endMS - dur24h*1000
		if _, err := service.Write(ctx, WriteRequest{
			Entries: []WriteEntry{{
				Provider: "codex",
				Account:  acct,
				Observation: &ObservationInput{
					Source:              "response_header",
					SourceObservationID: obsID,
					ObservedAtMS:        observedAt,
					InventoryScopeKey:   codexquota.MainInventoryScopeKey,
					InventoryMode:       "partial",
				},
				Windows: []WindowInput{{
					ProviderWindowID: "window-1d-0", WindowKind: "daily", WindowMode: "fixed",
					ModelScopeKind: "family", ModelScopeKey: codexquota.MainScopeKey,
					Source: "response_header", SourceObservationID: obsID, ObservedAtMS: observedAt,
					BoundaryAccuracy: "exact", CycleStartMS: &startMS, CycleEndMS: &endMS,
					DurationSeconds: &dur24h, UsedPercent: new(float64(75)), PlanType: "team",
				}},
			}},
		}); err != nil {
			t.Fatalf("write legacy snapshot %s: %v", obsID, err)
		}
	}

	writeLegacyDaily(acctProven, testEventHash("hash-proven"), obsAt, futureEnd)
	writeLegacyDaily(acctUnproven, testEventHash("hash-unproven"), obsAt, futureEnd)
	writeLegacyDaily(acctConflict, testEventHash("hash-conflict"), obsAt, futureEnd)
	writeLegacyDaily(acctExpired, testEventHash("hash-expired"), obsAt-int64(26*time.Hour/time.Millisecond), pastEnd)

	resp, err := service.Query(ctx, QueryRequest{
		Accounts: []QueryAccount{
			{RowKey: "proven", Provider: "codex", Account: acctProven},
			{RowKey: "unproven", Provider: "codex", Account: acctUnproven},
			{RowKey: "conflict", Provider: "codex", Account: acctConflict},
			{RowKey: "expired", Provider: "codex", Account: acctExpired},
		},
	})
	if err != nil {
		t.Fatalf("query legacy snapshots: %v", err)
	}

	// Proven -> recovered to imagegen-premium-0-window-1d-0 / family:imagegen_premium, fresh (Stale=false).
	if w := findWindowByID(resp.Items[0].Windows, "imagegen-premium-0-window-1d-0"); w == nil || w.ModelScopeKey != codexquota.ImageScopeKey || w.Stale {
		t.Fatalf("proven legacy snapshot = %+v, want recovered fresh imagegen window", resp.Items[0].Windows)
	}
	// Unproven (premium) -> NOT recovered to imagegen.
	if w := findWindowByID(resp.Items[1].Windows, "imagegen-premium-0-window-1d-0"); w != nil {
		t.Fatalf("unproven legacy snapshot must not recover as imagegen: %+v", w)
	}
	// Conflict -> NOT recovered to imagegen.
	if w := findWindowByID(resp.Items[2].Windows, "imagegen-premium-0-window-1d-0"); w != nil {
		t.Fatalf("conflicted legacy snapshot must not recover as imagegen: %+v", w)
	}
	// Expired -> keeps Stale=true (never resurrected as active/fresh).
	if w := findWindowByID(resp.Items[3].Windows, "imagegen-premium-0-window-1d-0"); w == nil || !w.Stale || w.Availability == "active" {
		t.Fatalf("expired legacy snapshot must stay stale and non-active: %+v", resp.Items[3].Windows)
	}
}

func TestCodexImageNon24hWindowAndNonCodexProviderRegression(t *testing.T) {
	ctx := context.Background()
	nowMS := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC).UnixMilli()
	service := newQuotaSnapshotTestService(t, nowMS)

	acct := codexWorkspaceAccount("codex-12h.json", "auth-12h", "custom@example.com", "ws-12h")
	reset12h := nowMS + int64(6*time.Hour/time.Millisecond)
	event12h := makeCodexHeaderEvent("evt-img-12h", nowMS-1_000, acct, "gpt-5.4", "/v1/responses", &usage.HeaderQuotaMetadata{
		PlanType:    "team",
		ActiveLimit: "imagegen_premium",
		Primary:     &usage.HeaderQuotaWindow{UsedPercent: new(float64(45)), ResetAtMS: reset12h, WindowMinutes: new(float64(720))},
	})
	// Missing active_limit with 24h window must NOT become imagegen_premium.
	acctMissing := codexWorkspaceAccount("codex-missing.json", "auth-miss", "miss@example.com", "ws-miss")
	eventMissing24h := makeCodexHeaderEvent("evt-missing-24h", nowMS-1_000, acctMissing, "gpt-image-1", "/v1/images/generations", &usage.HeaderQuotaMetadata{
		PlanType: "team",
		Primary:  &usage.HeaderQuotaWindow{UsedPercent: new(float64(55)), ResetAtMS: nowMS + int64(10*time.Hour/time.Millisecond), WindowMinutes: new(float64(1440))},
	})
	// Non-Codex Claude provider event remains untouched.
	claudeAcct := AccountTarget{AuthFileSnapshot: "claude.json", AuthProviderSnapshot: "claude", AuthIndex: "auth-cl", AccountSnapshot: "claude@example.com"}
	claudeReset := nowMS + int64(4*time.Hour/time.Millisecond)
	claudeEvent := usage.Event{
		EventHash:            testEventHash("evt-claude-1"),
		TimestampMS:          nowMS - 1_000,
		Provider:             "claude",
		AuthType:             "oauth",
		Model:                "claude-sonnet-4-6",
		AuthFileSnapshot:     claudeAcct.AuthFileSnapshot,
		AuthProviderSnapshot: claudeAcct.AuthProviderSnapshot,
		AuthIndex:            claudeAcct.AuthIndex,
		AccountSnapshot:      claudeAcct.AccountSnapshot,
		ResponseMetadata: &usage.ResponseHeaderMetadata{
			ClaudeQuota: &usage.ClaudeHeaderQuotaMetadata{
				FiveHour: &usage.ClaudeHeaderQuotaWindow{UsedPercent: new(float64(22)), ResetAtMS: claudeReset, Status: "allowed"},
			},
		},
	}

	if err := service.WriteUsageEvents(ctx, []usage.Event{event12h, eventMissing24h, claudeEvent}); err != nil {
		t.Fatalf("write events: %v", err)
	}

	resp, err := service.Query(ctx, QueryRequest{
		Accounts: []QueryAccount{
			{RowKey: "12h", Provider: "codex", Account: acct},
			{RowKey: "missing", Provider: "codex", Account: acctMissing},
			{RowKey: "claude", Provider: "claude", Account: claudeAcct},
		},
	})
	if err != nil {
		t.Fatalf("query: %v", err)
	}

	// Future 12h imagegen window preserves 43200s duration and non-daily window ID.
	if len(resp.Items[0].Windows) != 1 {
		t.Fatalf("12h image windows = %+v", resp.Items[0].Windows)
	}
	w12 := resp.Items[0].Windows[0]
	if w12.ProviderWindowID != "imagegen-premium-0-window-12h-0" || w12.DurationSeconds == nil || *w12.DurationSeconds != 43200 || w12.ModelScopeKey != codexquota.ImageScopeKey {
		t.Fatalf("12h image window = %+v, want imagegen-premium-0-window-12h-0 duration=43200", w12)
	}

	// Missing active_limit on image-shaped request must not write either imagegen_premium or main snapshot.
	if len(resp.Items[1].Windows) != 0 {
		t.Fatalf("unproven image-shaped request without active_limit must not write snapshots: %+v", resp.Items[1].Windows)
	}

	// Claude provider unaffected.
	if wCl := findWindowByID(resp.Items[2].Windows, "five-hour"); wCl == nil || wCl.UsedPercent == nil || *wCl.UsedPercent != 22 {
		t.Fatalf("claude window = %+v, want five-hour 22%%", resp.Items[2].Windows)
	}

	// Inspection-first image window must be owned by codex:imagegen, survive 2 complete text refreshes,
	// and accept subsequent response_header updates without becoming unattached.
	inspAcct := codexWorkspaceAccount("codex-insp.json", "auth-insp", "insp@example.com", "ws-insp")
	status200 := 200
	if err := service.WriteCodexInspectionResult(ctx, model.CodexInspectionResult{
		Provider:               "codex",
		FileName:               inspAcct.AuthFileSnapshot,
		AuthIndex:              inspAcct.AuthIndex,
		AccountSnapshot:        inspAcct.AccountSnapshot,
		AccountID:              inspAcct.AuthAccountIDSnapshot,
		PlanType:               "team",
		StatusCode:             &status200,
		QuotaInventoryObserved: true,
		CreatedAtMS:            nowMS - 10_000,
		QuotaWindows: []model.CodexInspectionQuotaWindow{
			{
				ID:                 "five-hour",
				UsedPercent:        new(float64(20)),
				ResetAtMS:          nowMS + int64(3*time.Hour/time.Millisecond),
				LimitWindowSeconds: new(float64(18000)),
				ResetAccuracy:      "exact",
			},
			{
				ID:                 "imagegen-premium-0-window-1d-0",
				UsedPercent:        new(float64(40)),
				ResetAtMS:          nowMS + int64(20*time.Hour/time.Millisecond),
				LimitWindowSeconds: new(float64(86400)),
				ResetAccuracy:      "exact",
			},
		},
	}); err != nil {
		t.Fatalf("WriteCodexInspectionResult(with image): %v", err)
	}
	for i := 1; i <= 2; i++ {
		if err := service.WriteCodexInspectionResult(ctx, model.CodexInspectionResult{
			Provider:               "codex",
			FileName:               inspAcct.AuthFileSnapshot,
			AuthIndex:              inspAcct.AuthIndex,
			AccountSnapshot:        inspAcct.AccountSnapshot,
			AccountID:              inspAcct.AuthAccountIDSnapshot,
			PlanType:               "team",
			StatusCode:             &status200,
			QuotaInventoryObserved: true,
			CreatedAtMS:            nowMS - int64((8-i*2)*1000),
			QuotaWindows: []model.CodexInspectionQuotaWindow{
				{
					ID:                 "five-hour",
					UsedPercent:        new(float64(25 + i)),
					ResetAtMS:          nowMS + int64(3*time.Hour/time.Millisecond),
					LimitWindowSeconds: new(float64(18000)),
					ResetAccuracy:      "exact",
				},
			},
		}); err != nil {
			t.Fatalf("WriteCodexInspectionResult(text-only #%d): %v", i, err)
		}
	}
	if err := service.WriteUsageEvents(ctx, []usage.Event{
		makeCodexHeaderEvent("evt-insp-img-upd", nowMS-2_000, inspAcct, "gpt-5.4", "/v1/responses", &usage.HeaderQuotaMetadata{
			PlanType:    "team",
			ActiveLimit: "imagegen_premium",
			Primary:     &usage.HeaderQuotaWindow{UsedPercent: new(float64(75)), ResetAtMS: nowMS + int64(20*time.Hour/time.Millisecond), WindowMinutes: new(float64(1440))},
		}),
	}); err != nil {
		t.Fatalf("write follow-up image header after inspection: %v", err)
	}
	inspResp, err := service.Query(ctx, QueryRequest{
		Accounts: []QueryAccount{{RowKey: "insp", Provider: "codex", Account: inspAcct}},
	})
	if err != nil {
		t.Fatalf("Query(insp): %v", err)
	}
	if w := findWindowByID(inspResp.Items[0].Windows, "imagegen-premium-0-window-1d-0"); w == nil || w.Availability != "active" || w.UsedPercent == nil || *w.UsedPercent != 75 {
		t.Fatalf("inspection-first image window after 2 text refreshes + header update = %+v, want active 75%%", inspResp.Items[0].Windows)
	}
}
