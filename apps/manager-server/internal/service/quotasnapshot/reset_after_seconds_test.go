package quotasnapshot_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/codexquota"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/codexinspection"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/quotasnapshot"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/store"
)

func openQuotaSnapshotTestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(t.TempDir() + "/quota-snapshot-test.sqlite")
	if err != nil {
		t.Fatalf("open sqlite store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestCodexAPIQueryResetAfterSecondsJSONPassthrough(t *testing.T) {
	ctx := context.Background()
	st := openQuotaSnapshotTestStore(t)

	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	svc := quotasnapshot.New(st)

	// Host clock is 120s behind OpenAI, so cycle_start_ms > observed_at_ms,
	// yet reset_after_seconds=17000 proves the 5h window started 1000s ago.
	observedAtMS := now.UnixMilli()
	cycleStartMS := observedAtMS + 120_000
	cycleEndMS := cycleStartMS + 18_000*1000
	rawReq := map[string]any{
		"entries": []map[string]any{
			{
				"row_key":  "codex-row-1",
				"provider": "codex",
				"account": map[string]any{
					"auth_file_snapshot":       "codex-skew.json",
					"auth_provider_snapshot":   "codex",
					"auth_index":               "idx-skew",
					"account_snapshot":         "skew@example.com",
					"auth_account_id_snapshot": "acct-skew",
				},
				"observation": map[string]any{
					"source":                "api_query",
					"source_observation_id": "api-skew-1",
					"observed_at_ms":        observedAtMS,
					"inventory_scope_key":   codexquota.MainInventoryScopeKey,
					"inventory_mode":        "complete",
				},
				"windows": []map[string]any{
					{
						"provider_window_id":  "five-hour",
						"window_kind":         "five_hour",
						"window_mode":         "fixed",
						"model_scope_kind":    "family",
						"model_scope_key":     "codex_main",
						"source":              "api_query",
						"observed_at_ms":      observedAtMS,
						"boundary_accuracy":   "exact",
						"cycle_start_ms":      cycleStartMS,
						"cycle_end_ms":        cycleEndMS,
						"duration_seconds":    18000,
						"reset_after_seconds": 17000,
						"used_percent":        0,
						"remaining_percent":   100,
					},
				},
			},
		},
	}
	encoded, err := json.Marshal(rawReq)
	if err != nil {
		t.Fatalf("marshal write req: %v", err)
	}
	var req quotasnapshot.WriteRequest
	if err := json.Unmarshal(encoded, &req); err != nil {
		t.Fatalf("unmarshal write req: %v", err)
	}
	if _, err := svc.Write(ctx, req); err != nil {
		t.Fatalf("Write() error = %v", err)
	}

	res, err := svc.Query(ctx, quotasnapshot.QueryRequest{
		Accounts: []quotasnapshot.QueryAccount{
			{
				RowKey:   "codex-row-1",
				Provider: "codex",
				Account:  req.Entries[0].Account,
			},
		},
	})
	if err != nil {
		t.Fatalf("Query() error = %v", err)
	}
	if len(res.Items) != 1 || len(res.Items[0].Windows) != 1 {
		t.Fatalf("unexpected query result: %+v", res)
	}
	win := res.Items[0].Windows[0]
	if win.CurrentCycle == nil || win.CurrentCycle.State != "active" {
		t.Fatalf("expected active confirmed cycle when reset_after_seconds=17000 despite clock skew, got %+v", win)
	}
	if win.BoundaryAccuracy != "exact" {
		t.Fatalf("BoundaryAccuracy = %q, want exact", win.BoundaryAccuracy)
	}

	// Negative reset_after_seconds must be rejected.
	neg := int64(-1)
	req.Entries[0].Windows[0].ResetAfterSeconds = &neg
	if _, err := svc.Write(ctx, req); err == nil {
		t.Fatal("expected error for negative reset_after_seconds")
	}
}

func TestWriteCodexAPIQueryQuotaClosesExpiredCycleAndPersistsFreshFullQuota(t *testing.T) {
	ctx := context.Background()
	st := openQuotaSnapshotTestStore(t)
	svc := quotasnapshot.New(st)

	tExhausted := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)
	oldEnd := tExhausted.Add(30 * time.Minute).UnixMilli()
	oldStart := oldEnd - 18_000*1000
	duration5h := int64(18_000)
	used100 := 100.0
	rem0 := 0.0
	account := quotasnapshot.AccountTarget{
		AuthFileSnapshot:      "codex-recover.json",
		AuthProviderSnapshot:  "codex",
		AuthIndex:             "idx-recover",
		AccountSnapshot:       "recover@example.com",
		AuthAccountIDSnapshot: "acct-recover",
		Source:                "codex-recover.json",
	}
	if _, err := svc.Write(ctx, quotasnapshot.WriteRequest{
		Entries: []quotasnapshot.WriteEntry{
			{
				Provider: "codex",
				Account:  account,
				Observation: &quotasnapshot.ObservationInput{
					Source:              "response_header",
					SourceObservationID: "hdr-exhausted-1",
					ObservedAtMS:        tExhausted.UnixMilli(),
					InventoryScopeKey:   codexquota.MainInventoryScopeKey,
					InventoryMode:       "partial",
				},
				Windows: []quotasnapshot.WindowInput{
					{
						ProviderWindowID: "five-hour",
						WindowKind:       "five_hour",
						WindowMode:       "fixed",
						ModelScopeKind:   "family",
						ModelScopeKey:    "codex_main",
						Source:           "response_header",
						ObservedAtMS:     tExhausted.UnixMilli(),
						BoundaryAccuracy: "derived",
						CycleStartMS:     &oldStart,
						CycleEndMS:       &oldEnd,
						DurationSeconds:  &duration5h,
						UsedPercent:      &used100,
						RemainingPercent: &rem0,
					},
				},
			},
		},
	}); err != nil {
		t.Fatalf("seed exhausted snapshot: %v", err)
	}

	// Simulate post-recovery FetchCodexUsagePayload (with json.Number values!).
	tRecovered := tExhausted.Add(35 * time.Minute)
	rawUsage := []byte(fmt.Sprintf(`{
		"plan_type": "pro",
		"rate_limit": {
			"allowed": true,
			"limit_reached": false,
			"primary_window": {
				"used_percent": 0,
				"limit_window_seconds": 18000,
				"reset_after_seconds": 18000,
				"reset_at": %d
			},
			"secondary_window": {
				"used_percent": 30,
				"limit_window_seconds": 604800,
				"reset_after_seconds": 500000,
				"reset_at": %d
			}
		}
	}`, tRecovered.Add(5*time.Hour).Unix(), tRecovered.Add(500_000*time.Second).Unix()))
	dec := json.NewDecoder(bytes.NewReader(rawUsage))
	dec.UseNumber()
	var payload map[string]any
	if err := dec.Decode(&payload); err != nil {
		t.Fatalf("decode rawUsage: %v", err)
	}
	planType, windows, inventoryObserved := codexinspection.ParseCodexUsagePayload(payload, "", tRecovered)
	if !inventoryObserved || len(windows) != 2 {
		t.Fatalf("ParseCodexUsagePayload() inventoryObserved=%t windows=%d, want true and 2", inventoryObserved, len(windows))
	}
	if err := svc.WriteCodexAPIQueryQuota(
		ctx,
		account,
		"cooldown-recovery:42",
		tRecovered.UnixMilli(),
		planType,
		inventoryObserved,
		windows,
	); err != nil {
		t.Fatalf("WriteCodexAPIQueryQuota() error = %v", err)
	}

	res, err := svc.Query(ctx, quotasnapshot.QueryRequest{
		Accounts: []quotasnapshot.QueryAccount{
			{
				RowKey:   "recover-row",
				Provider: "codex",
				Account:  account,
			},
		},
	})
	if err != nil {
		t.Fatalf("Query() error = %v", err)
	}
	if len(res.Items) != 1 || len(res.Items[0].Windows) != 2 {
		t.Fatalf("unexpected windows after recovery refresh: %+v", res)
	}
	byID := map[string]quotasnapshot.Window{}
	for _, w := range res.Items[0].Windows {
		byID[w.ProviderWindowID] = w
	}
	fiveHour := byID["five-hour"]
	if fiveHour.RemainingPercent == nil || *fiveHour.RemainingPercent != 100 {
		t.Fatalf("five-hour remaining_percent = %v (val=%v) window=%+v parsed=%+v", fiveHour.RemainingPercent, func() any {
			if fiveHour.RemainingPercent == nil {
				return nil
			}
			return *fiveHour.RemainingPercent
		}(), fiveHour, windows)
	}
	if fiveHour.Stale {
		t.Fatalf("five-hour should no longer be stale after post-recovery refresh: %+v", fiveHour)
	}
	if fiveHour.CurrentCycle != nil {
		t.Fatalf("idle 0%% five-hour should stay provisional without locking a sliding cycle, got %+v", fiveHour.CurrentCycle)
	}
	if fiveHour.PreviousCycle == nil || fiveHour.PreviousCycle.EndReason != "scheduled" {
		t.Fatalf("expected exhausted previous five-hour cycle closed as scheduled, got %+v", fiveHour.PreviousCycle)
	}
	weekly := byID["weekly"]
	if weekly.RemainingPercent == nil || *weekly.RemainingPercent != 70 {
		t.Fatalf("weekly remaining_percent = %v, want 70", weekly.RemainingPercent)
	}
}
