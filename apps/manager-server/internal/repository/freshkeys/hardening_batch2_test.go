package freshkeys_test

import (
	"strings"
	"testing"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/freshkeys"
)

func TestStageAdoptedRecoveryAndBeginOperationCommittedBumpPolicyRevision(t *testing.T) {
	ctx := t.Context()
	db, repo, protector := openRepoTestDB(t)

	keyID := identity.APIKeyID(strings.Repeat("a", 32))
	reqID := strings.Repeat("1", 32)
	secret := model.WorkspaceClientKeyPrefix + strings.Repeat("d", 64)
	hash := testDigest(secret)
	enc, err := protector.ProtectString(secret)
	if err != nil {
		t.Fatal(err)
	}
	created, err := repo.Create(ctx, freshkeys.Record{
		RequestID: reqID,
		Identity: identity.APIKeyIdentity{
			ID:          keyID,
			Revision:    1,
			Lifecycle:   identity.LifecycleActive,
			CreatedAtMS: 1000,
			UpdatedAtMS: 1000,
		},
		Ciphertext:   enc,
		Hash:         hash,
		Preview:      model.MaskedClientKey(secret),
		Name:         "Missing Recovery Key",
		NameRevision: 1,
		Origin:       freshkeys.OriginWorkspace,
	}, "managed-runtime-1")
	if err != nil || !created {
		t.Fatalf("create key = %v, %v", created, err)
	}

	// Mark identity as missing to exercise StageAdopted missing-identity recovery path.
	if _, err := db.ExecContext(ctx, `update gateway_api_key_identities set lifecycle = 'missing', revision = 2, updated_at_ms = 2000 where id = ?`, string(keyID)); err != nil {
		t.Fatal(err)
	}

	revBeforeAdopt, err := repo.PolicyRevision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.StageAdopted(ctx, []freshkeys.Record{{
		RequestID: strings.Repeat("2", 32),
		Identity: identity.APIKeyIdentity{
			ID:          identity.APIKeyID(strings.Repeat("b", 32)),
			Revision:    1,
			Lifecycle:   identity.LifecycleActive,
			CreatedAtMS: 3000,
			UpdatedAtMS: 3000,
		},
		Ciphertext:   enc,
		Hash:         hash,
		Preview:      model.MaskedClientKey(secret),
		Name:         "Recovered",
		NameRevision: 1,
		Origin:       freshkeys.OriginAdopted,
	}}, "managed-runtime-1"); err != nil {
		t.Fatalf("StageAdopted missing recovery: %v", err)
	}
	revAfterAdopt, err := repo.PolicyRevision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if revAfterAdopt <= revBeforeAdopt {
		t.Fatalf("StageAdopted recovering LifecycleMissing did not bump PolicyRevision: before=%d after=%d", revBeforeAdopt, revAfterAdopt)
	}

	// Now commit a revoke directly through BeginOperation(OutcomeCommitted) and verify PolicyRevision increments.
	opID := strings.Repeat("3", 32)
	if err := repo.BeginOperation(ctx, freshkeys.Operation{
		ID:            opID,
		Revision:      1,
		Mode:          "revoke",
		TargetID:      string(keyID),
		RunID:         "run-batch2",
		Generation:    "gen-batch2",
		Outcome:       freshkeys.OutcomeCommitted,
		Steps:         []freshkeys.KeyStep{{Name: "revoke", State: "observed"}},
		CreatedAtMS:   4000,
		CompletedAtMS: 4000,
	}); err != nil {
		t.Fatalf("BeginOperation(OutcomeCommitted): %v", err)
	}
	revAfterBegin, err := repo.PolicyRevision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if revAfterBegin <= revAfterAdopt {
		t.Fatalf("BeginOperation(OutcomeCommitted) did not bump PolicyRevision: before=%d after=%d", revAfterAdopt, revAfterBegin)
	}
}

func TestBindFreshKeySourcesTxMissingRecoveryBumpsPolicyRevision(t *testing.T) {
	ctx := t.Context()
	db, repo, protector := openRepoTestDB(t)

	keyID := identity.APIKeyID(strings.Repeat("c", 32))
	reqID := strings.Repeat("4", 32)
	secret := model.WorkspaceClientKeyPrefix + strings.Repeat("f", 64)
	hash := testDigest(secret)
	enc, err := protector.ProtectString(secret)
	if err != nil {
		t.Fatal(err)
	}
	created, err := repo.Create(ctx, freshkeys.Record{
		RequestID: reqID,
		Identity: identity.APIKeyIdentity{
			ID:          keyID,
			Revision:    1,
			Lifecycle:   identity.LifecycleActive,
			CreatedAtMS: 1000,
			UpdatedAtMS: 1000,
		},
		Ciphertext:   enc,
		Hash:         hash,
		Preview:      model.MaskedClientKey(secret),
		Name:         "Bind Missing Recovery Key",
		NameRevision: 1,
		Origin:       freshkeys.OriginWorkspace,
	}, "legacy-runtime")
	if err != nil || !created {
		t.Fatalf("create key = %v, %v", created, err)
	}

	if _, err := db.ExecContext(ctx, `update gateway_api_key_identities set lifecycle = 'missing', revision = 2, updated_at_ms = 2000 where id = ?`, string(keyID)); err != nil {
		t.Fatal(err)
	}

	revBefore, err := repo.PolicyRevision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	bound, err := repo.BindFreshKeySourcesTx(ctx, tx, "managed-runtime-1", 3000)
	if err != nil || bound != 1 {
		_ = tx.Rollback()
		t.Fatalf("BindFreshKeySourcesTx = %d, %v, want 1", bound, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	revAfter, err := repo.PolicyRevision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if revAfter <= revBefore {
		t.Fatalf("BindFreshKeySourcesTx recovering LifecycleMissing did not bump PolicyRevision: before=%d after=%d", revBefore, revAfter)
	}
	rec, err := repo.ByID(ctx, keyID)
	if err != nil || rec == nil || rec.Identity.Lifecycle != identity.LifecycleActive {
		t.Fatalf("recovered key = %+v (%v), want active", rec, err)
	}
}
