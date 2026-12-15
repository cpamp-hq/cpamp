package freshkeyapply

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
	repo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/freshkeys"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/sqlite"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/security"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/cpa"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/freshkeys"
)

func newExternalGovernanceHarness(t *testing.T, keys ...string) (*externalHarness, *sql.DB) {
	t.Helper()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "manager.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err = sqlite.Migrate(db); err != nil {
		t.Fatal(err)
	}
	r := repo.New(db)
	protector, err := security.NewProtector([]byte("isolated-external-governance-test-key"))
	if err != nil {
		t.Fatal(err)
	}
	h := &externalHarness{cpa: newFakeExternalCPA(t, keys...), keys: freshkeys.New(r, protector)}
	h.service = NewExternal(r, h.keys, h.cpa.source())
	h.service.externalProbe = supportedExternalVersion
	return h, db
}

func seedExternalGovernanceRows(t *testing.T, db *sql.DB, keyID, policyName string) {
	t.Helper()
	nowMS := time.Now().UnixMilli()
	policyID, err := resourcepolicy.NewPolicyID()
	if err != nil {
		t.Fatalf("NewPolicyID: %v", err)
	}
	poolID, err := resourcepolicy.NewPoolID()
	if err != nil {
		t.Fatalf("NewPoolID: %v", err)
	}
	for _, stmt := range []struct {
		query string
		args  []any
	}{
		{`insert into gateway_quota_policies (id, revision, state, enforcement, action, name, created_at_ms, updated_at_ms) values (?, 1, 'active', 'observed', 'notify', ?, ?, ?)`,
			[]any{string(policyID), policyName, nowMS, nowMS}},
		{`insert into gateway_api_key_policy_bindings (api_key_id, policy_id, revision, enabled, created_at_ms, updated_at_ms) values (?, ?, 1, 1, ?, ?)`,
			[]any{keyID, string(policyID), nowMS, nowMS}},
		{`insert into gateway_shared_quota_pools (id, name, revision, state, created_at_ms, updated_at_ms) values (?, 'External Pool', 1, 'active', ?, ?)`,
			[]any{string(poolID), nowMS, nowMS}},
		{`insert into gateway_shared_quota_pool_memberships (pool_id, api_key_id, created_at_ms) values (?, ?, ?)`,
			[]any{string(poolID), keyID, nowMS}},
	} {
		if _, err := db.ExecContext(t.Context(), stmt.query, stmt.args...); err != nil {
			t.Fatalf("seed governance row (%s): %v", stmt.query, err)
		}
	}
}

func assertNoGovernanceSummaries(t *testing.T, label string, keys []freshkeys.Key) {
	t.Helper()
	for _, k := range keys {
		if k.PolicyID != "" || k.PolicyName != "" || k.PoolCount != 0 || k.GovernanceSummaryState != "" {
			t.Fatalf("%s: key %s leaked governance summary: %+v", label, k.ID, k)
		}
	}
}

func assertKeyWithoutGovernanceSummary(t *testing.T, label string, key freshkeys.Key) {
	t.Helper()
	if key.PolicyID != "" || key.PolicyName != "" || key.PoolCount != 0 || key.GovernanceSummaryState != "" {
		t.Fatalf("%s: key %s leaked governance summary: %+v", label, key.ID, key)
	}
}

func pendingAddOperation(t *testing.T, r *repo.Repository, keyID, opID string) {
	t.Helper()
	err := r.BeginOperation(t.Context(), repo.Operation{
		ID:          opID,
		TargetID:    keyID,
		Mode:        "add",
		RunID:       "external:test",
		Generation:  "1",
		Revision:    1,
		Outcome:     repo.OutcomePending,
		Steps:       []repo.KeyStep{{Name: "add", State: "unattempted"}},
		CreatedAtMS: time.Now().UnixMilli(),
	})
	if err != nil {
		t.Fatalf("BeginOperation: %v", err)
	}
}

func TestExternalObservedKeyListStripsGovernanceAcrossDegradedBranches(t *testing.T) {
	setup := func(t *testing.T) (*externalHarness, *sql.DB, freshkeys.Key) {
		t.Helper()
		h, db := newExternalGovernanceHarness(t)
		created, _, err := h.keys.CreateNamed(t.Context(), strings.Repeat("a", 32), "External Governed Key")
		if err != nil {
			t.Fatalf("CreateNamed: %v", err)
		}
		seedExternalGovernanceRows(t, db, string(created.Key.ID), "External Degraded Policy")
		detail, err := h.keys.Detail(t.Context(), string(created.Key.ID))
		if err != nil || detail.PolicyID == "" || detail.PolicyName == "" || detail.PoolCount != 1 {
			t.Fatalf("seeded key summary not visible: %+v (%v)", detail, err)
		}
		return h, db, detail
	}

	t.Run("healthy", func(t *testing.T) {
		h, _, detail := setup(t)
		// No secret on CPA, so this key is observed as not_applied but still
		// passes through the healthy projection branch.
		list, _, err := h.service.ObservedKeyList(t.Context(), 1)
		if err != nil {
			t.Fatalf("ObservedKeyList: %v", err)
		}
		if len(list) != 1 || list[0].ID != detail.ID {
			t.Fatalf("observed list = %+v", list)
		}
		assertNoGovernanceSummaries(t, "healthy external list", list)
	})

	t.Run("authority_unavailable", func(t *testing.T) {
		h, _, _ := setup(t)
		h.service.externalSource = func(context.Context) (ExternalInstall, error) {
			return ExternalInstall{}, ErrExternalUnavailable
		}
		list, unverified, err := h.service.ObservedKeyList(t.Context(), 1)
		if err != nil || !unverified || len(list) != 1 {
			t.Fatalf("degraded authority ObservedKeyList = (%+v, unverified=%t, err=%v)", list, unverified, err)
		}
		assertNoGovernanceSummaries(t, "authority degraded external list", list)
	})

	t.Run("snapshot_unavailable", func(t *testing.T) {
		h, _, _ := setup(t)
		originalWire := h.service.externalWire
		h.service.externalWire = func(endpoint string) externalWire {
			base := originalWire(endpoint)
			return &snapshotErrorExternalWire{
				externalWire: base,
				snapshot: func(context.Context, string) (cpa.ExternalKeySnapshot, error) {
					return cpa.ExternalKeySnapshot{}, cpa.ErrProofUnavailable
				},
			}
		}
		list, unverified, err := h.service.ObservedKeyList(t.Context(), 1)
		if err != nil || !unverified || len(list) != 1 {
			t.Fatalf("degraded snapshot ObservedKeyList = (%+v, unverified=%t, err=%v)", list, unverified, err)
		}
		assertNoGovernanceSummaries(t, "snapshot degraded external list", list)
	})

	t.Run("pending_reconciliation_failure", func(t *testing.T) {
		h, _, detail := setup(t)
		pendingAddOperation(t, h.service.repo, string(detail.ID), strings.Repeat("f", 32))
		h.service.externalSource = func(context.Context) (ExternalInstall, error) {
			return ExternalInstall{}, ErrExternalUnavailable
		}
		list, unverified, stamp, err := h.service.ObservedKeyListStamped(t.Context(), 1)
		if err != nil || !unverified || stamp.Valid() || len(list) != 1 {
			t.Fatalf("reconciliation failure ObservedKeyListStamped = (%+v, unverified=%t, err=%v)", list, unverified, err)
		}
		assertNoGovernanceSummaries(t, "reconciliation failure external list", list)
	})
}

func TestExternalObserveKeyStripsGovernanceAcrossReturnBranches(t *testing.T) {
	setup := func(t *testing.T) (*externalHarness, freshkeys.Key) {
		t.Helper()
		h, db := newExternalGovernanceHarness(t)
		created, _, err := h.keys.CreateNamed(t.Context(), strings.Repeat("b", 32), "External Observed Key")
		if err != nil {
			t.Fatalf("CreateNamed: %v", err)
		}
		seedExternalGovernanceRows(t, db, string(created.Key.ID), "External Observe Policy")
		detail, err := h.keys.Detail(t.Context(), string(created.Key.ID))
		if err != nil || detail.PolicyID == "" {
			t.Fatalf("seeded key summary not visible: %+v (%v)", detail, err)
		}
		return h, detail
	}

	t.Run("target_moved_error", func(t *testing.T) {
		h, detail := setup(t)
		h.service.externalSource = func(context.Context) (ExternalInstall, error) {
			return ExternalInstall{}, cpa.ErrExternalTargetMoved
		}
		observed, err := h.service.ObserveKey(t.Context(), detail, 1)
		if !errors.Is(err, cpa.ErrExternalTargetMoved) {
			t.Fatalf("ObserveKey error = %v, want target moved", err)
		}
		assertKeyWithoutGovernanceSummary(t, "target moved ObserveKey", observed)
	})

	t.Run("degraded_snapshot", func(t *testing.T) {
		h, detail := setup(t)
		originalWire := h.service.externalWire
		h.service.externalWire = func(endpoint string) externalWire {
			base := originalWire(endpoint)
			return &snapshotErrorExternalWire{
				externalWire: base,
				snapshot: func(context.Context, string) (cpa.ExternalKeySnapshot, error) {
					return cpa.ExternalKeySnapshot{}, cpa.ErrProofUnavailable
				},
			}
		}
		observed, err := h.service.ObserveKey(t.Context(), detail, 1)
		if err != nil || observed.RuntimeState != "effect_unknown" {
			t.Fatalf("degraded ObserveKey = (%q, %v), want effect_unknown nil", observed.RuntimeState, err)
		}
		assertKeyWithoutGovernanceSummary(t, "degraded snapshot ObserveKey", observed)
	})

	t.Run("pending_operation", func(t *testing.T) {
		h, detail := setup(t)
		pendingAddOperation(t, h.service.repo, string(detail.ID), strings.Repeat("e", 32))
		h.service.externalSource = func(context.Context) (ExternalInstall, error) {
			return ExternalInstall{}, ErrExternalUnavailable
		}
		observed, err := h.service.ObserveKey(t.Context(), detail, 1)
		if err != nil {
			t.Fatalf("pending ObserveKey: %v", err)
		}
		assertKeyWithoutGovernanceSummary(t, "pending operation ObserveKey", observed)
	})

	t.Run("healthy", func(t *testing.T) {
		h, detail := setup(t)
		if err := h.keys.WithStagedSecret(t.Context(), string(detail.ID), func(secret string) error {
			h.cpa.mu.Lock()
			h.cpa.keys = append(h.cpa.keys, secret)
			h.cpa.authKeys = append(h.cpa.authKeys, secret)
			h.cpa.mu.Unlock()
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		observed, err := h.service.ObserveKey(t.Context(), detail, 1)
		if err != nil || observed.RuntimeState != "effective_observed" {
			t.Fatalf("healthy ObserveKey = (%q, %v), want effective_observed", observed.RuntimeState, err)
		}
		assertKeyWithoutGovernanceSummary(t, "healthy ObserveKey", observed)
	})
}

func TestExternalStripsGovernanceSummaryStateOnSchemaAndQueryErrors(t *testing.T) {
	cases := []struct {
		name          string
		breakSchema   func(t *testing.T, db *sql.DB)
		expectedState string
	}{
		{
			name: "schema_unavailable",
			breakSchema: func(t *testing.T, db *sql.DB) {
				t.Helper()
				if _, err := db.ExecContext(t.Context(), `drop table gateway_shared_quota_pool_memberships`); err != nil {
					t.Fatalf("drop governance table: %v", err)
				}
			},
			expectedState: freshkeys.GovernanceSummaryStateSchemaUnavailable,
		},
		{
			name: "query_unavailable",
			breakSchema: func(t *testing.T, db *sql.DB) {
				t.Helper()
				if _, err := db.ExecContext(t.Context(), `alter table gateway_quota_policies rename column name to broken_name`); err != nil {
					t.Fatalf("break governance query column: %v", err)
				}
			},
			expectedState: freshkeys.GovernanceSummaryStateUnavailable,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, db := newExternalGovernanceHarness(t)
			created, _, err := h.keys.CreateNamed(t.Context(), strings.Repeat("c", 32), "External Fault Key")
			if err != nil {
				t.Fatalf("CreateNamed: %v", err)
			}
			seedExternalGovernanceRows(t, db, string(created.Key.ID), "External Fault Policy")
			tc.breakSchema(t, db)

			// Confirm the underlying key service actually produces the non-empty summary state.
			detail, err := h.keys.Detail(t.Context(), string(created.Key.ID))
			if err != nil || detail.GovernanceSummaryState != tc.expectedState {
				t.Fatalf("underlying Detail = %+v (err=%v), want governanceSummaryState=%q", detail, err, tc.expectedState)
			}

			// Healthy External list must strip GovernanceSummaryState.
			list, _, err := h.service.ObservedKeyList(t.Context(), 1)
			if err != nil || len(list) != 1 {
				t.Fatalf("healthy ObservedKeyList = (%+v, %v)", list, err)
			}
			assertNoGovernanceSummaries(t, tc.name+" healthy external list", list)

			// Degraded / unverified External list must strip GovernanceSummaryState.
			h.service.externalSource = func(context.Context) (ExternalInstall, error) {
				return ExternalInstall{}, ErrExternalUnavailable
			}
			degradedList, unverified, _, err := h.service.ObservedKeyListStamped(t.Context(), 1)
			if err != nil || !unverified || len(degradedList) != 1 {
				t.Fatalf("degraded ObservedKeyListStamped = (%+v, unverified=%t, err=%v)", degradedList, unverified, err)
			}
			assertNoGovernanceSummaries(t, tc.name+" degraded external list", degradedList)

			// Single-key ObserveKey (target moved / degraded) must strip GovernanceSummaryState.
			h.service.externalSource = func(context.Context) (ExternalInstall, error) {
				return ExternalInstall{}, cpa.ErrExternalTargetMoved
			}
			observed, obsErr := h.service.ObserveKey(t.Context(), detail, 1)
			if !errors.Is(obsErr, cpa.ErrExternalTargetMoved) {
				t.Fatalf("ObserveKey err = %v, want ErrExternalTargetMoved", obsErr)
			}
			assertKeyWithoutGovernanceSummary(t, tc.name+" target moved ObserveKey", observed)
		})
	}
}
