package governance_test

import (
	"context"
	"errors"
	"testing"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/governance"
)

func TestStage5AListPolicyBindingsLifecycleProjection(t *testing.T) {
	ctx := context.Background()
	db, keys, gov, nowMS := openGovernanceTestEnv(t)

	createdKey, _, err := keys.CreateNamed(ctx, mustNewKeyID(t), "Lifecycle Key")
	if err != nil {
		t.Fatalf("CreateNamed: %v", err)
	}
	keyID := createdKey.Key.ID

	policy, err := gov.CreatePolicy(ctx, governance.CreatePolicyRequest{Name: "Lifecycle Policy", Rules: stage5aTestRules(t)})
	if err != nil {
		t.Fatalf("CreatePolicy: %v", err)
	}
	if _, err := gov.BindKeyPolicy(ctx, string(keyID), governance.BindKeyPolicyRequest{PolicyID: policy.ID}); err != nil {
		t.Fatalf("BindKeyPolicy: %v", err)
	}

	// Empty bindings view is a non-nil slice.
	emptyPolicy, err := gov.CreatePolicy(ctx, governance.CreatePolicyRequest{Name: "Empty Policy", Rules: stage5aTestRules(t)})
	if err != nil {
		t.Fatalf("CreatePolicy empty: %v", err)
	}
	emptyView, err := gov.ListPolicyBindings(ctx, string(emptyPolicy.ID))
	if err != nil {
		t.Fatalf("ListPolicyBindings empty: %v", err)
	}
	if emptyView.PolicyID != string(emptyPolicy.ID) || emptyView.Bindings == nil || len(emptyView.Bindings) != 0 {
		t.Fatalf("empty bindings view = %+v", emptyView)
	}

	// Active at current clock.
	view, err := gov.ListPolicyBindings(ctx, string(policy.ID))
	if err != nil {
		t.Fatalf("ListPolicyBindings: %v", err)
	}
	if len(view.Bindings) != 1 || view.Bindings[0].Lifecycle != "active" || view.Bindings[0].KeyName != "Lifecycle Key" ||
		view.Bindings[0].BindingRevision != 1 || !view.Bindings[0].Enabled {
		t.Fatalf("active binding view = %+v", view.Bindings)
	}

	// Paused overrides active and expiry.
	if _, err := keys.Pause(ctx, string(keyID)); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	pausedView, err := gov.ListPolicyBindings(ctx, string(policy.ID))
	if err != nil {
		t.Fatalf("ListPolicyBindings paused: %v", err)
	}
	if len(pausedView.Bindings) != 1 || pausedView.Bindings[0].Lifecycle != "paused" || !pausedView.Bindings[0].Paused {
		t.Fatalf("paused binding view = %+v", pausedView.Bindings)
	}

	// Expired (past expiry while resumed).
	if _, err := keys.Resume(ctx, string(keyID)); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if _, err := db.ExecContext(ctx, `update fresh_client_api_keys set expires_at_ms = ? where api_key_id = ?`, *nowMS+1000, string(keyID)); err != nil {
		t.Fatalf("set expiry: %v", err)
	}
	*nowMS += 10_000
	expiredView, err := gov.ListPolicyBindings(ctx, string(policy.ID))
	if err != nil {
		t.Fatalf("ListPolicyBindings expired: %v", err)
	}
	if len(expiredView.Bindings) != 1 || expiredView.Bindings[0].Lifecycle != "expired" {
		t.Fatalf("expired binding view = %+v", expiredView.Bindings)
	}

	// Revoked (superseded identity) overrides paused.
	if _, err := keys.Pause(ctx, string(keyID)); err != nil {
		t.Fatalf("Pause again: %v", err)
	}
	if _, err := db.ExecContext(ctx, `update gateway_api_key_identities set lifecycle = 'superseded' where id = ?`, string(keyID)); err != nil {
		t.Fatalf("supersede identity: %v", err)
	}
	revokedView, err := gov.ListPolicyBindings(ctx, string(policy.ID))
	if err != nil {
		t.Fatalf("ListPolicyBindings revoked: %v", err)
	}
	if len(revokedView.Bindings) != 1 || revokedView.Bindings[0].Lifecycle != "revoked" {
		t.Fatalf("revoked binding view = %+v", revokedView.Bindings)
	}

	// Invalid policy ID -> ErrInvalidInput; unknown -> ErrNotFound.
	if _, err := gov.ListPolicyBindings(ctx, "not-a-policy-id"); !errors.Is(err, governance.ErrInvalidInput) {
		t.Fatalf("invalid policy err = %v, want ErrInvalidInput", err)
	}
	unknownPolicy, _ := resourcepolicy.NewPolicyID()
	if _, err := gov.ListPolicyBindings(ctx, string(unknownPolicy)); !errors.Is(err, governance.ErrNotFound) {
		t.Fatalf("unknown policy err = %v, want ErrNotFound", err)
	}
}

func TestStage5AGovernanceStatusProjectsLiveState(t *testing.T) {
	ctx := context.Background()
	_, _, gov, _ := openGovernanceTestEnv(t)

	if _, err := gov.CreatePolicy(ctx, governance.CreatePolicyRequest{Name: "Status Policy", Rules: stage5aTestRules(t)}); err != nil {
		t.Fatalf("CreatePolicy: %v", err)
	}

	// Embedded supported status reads live revision/restoreEpoch/watermark.
	embedded, err := gov.GovernanceStatus(ctx, "new_managed", true, true, "", 0)
	if err != nil {
		t.Fatalf("GovernanceStatus embedded: %v", err)
	}
	if !embedded.Supported || !embedded.EnforcementEnabled || embedded.Mode != "new_managed" || embedded.Reason != "" {
		t.Fatalf("embedded status = %+v", embedded)
	}
	if embedded.Revision < 1 || embedded.RestoreEpoch < 1 || embedded.EvaluatedAtMS <= 0 || embedded.UsageWatermark == nil {
		t.Fatalf("embedded status live fields missing: %+v", embedded)
	}

	// Disabled enforcement reports supported=true enforcementEnabled=false.
	disabled, err := gov.GovernanceStatus(ctx, "new_managed", true, false, governance.GovernanceStatusReasonEnforcementDisabled, 0)
	if err != nil {
		t.Fatalf("GovernanceStatus disabled: %v", err)
	}
	if !disabled.Supported || disabled.EnforcementEnabled || disabled.Reason != governance.GovernanceStatusReasonEnforcementDisabled {
		t.Fatalf("disabled status = %+v", disabled)
	}

	// External / incomplete / unavailable report no live state and no watermark.
	for _, tc := range []struct {
		name               string
		mode, reason       string
		supported, enabled bool
	}{
		{"external", "connect_external", governance.GovernanceStatusReasonExternalUnsupported, false, false},
		{"incomplete", "new_managed", governance.GovernanceStatusReasonInstallIncomplete, false, false},
		{"unavailable", "new_managed", governance.GovernanceStatusReasonUnavailable, false, false},
	} {
		view, err := gov.GovernanceStatus(ctx, tc.mode, tc.supported, tc.enabled, tc.reason, 0)
		if err != nil {
			t.Fatalf("GovernanceStatus %s: %v", tc.name, err)
		}
		if view.Supported || view.EnforcementEnabled || view.Mode != tc.mode || view.Reason != tc.reason ||
			view.Revision != 0 || view.RestoreEpoch != 0 || view.UsageWatermark != nil {
			t.Fatalf("GovernanceStatus %s = %+v", tc.name, view)
		}
	}
}

func stage5aTestRules(t *testing.T) []governance.QuotaRuleInput {
	t.Helper()
	dur := int64(3_600_000)
	return []governance.QuotaRuleInput{
		{Metric: resourcepolicy.MetricRequest, LimitValue: 100, Window: governance.WindowInput{Kind: resourcepolicy.WindowRolling, DurationMS: &dur}},
	}
}

func mustNewKeyID(t *testing.T) string {
	t.Helper()
	id, err := identity.NewAPIKeyID()
	if err != nil {
		t.Fatalf("NewAPIKeyID: %v", err)
	}
	return string(id)
}

func TestR139801FirstTimeBindCASRejectsConcurrentBind(t *testing.T) {
	ctx := context.Background()
	_, keys, gov, _ := openGovernanceTestEnv(t)

	pol1, err := gov.CreatePolicy(ctx, governance.CreatePolicyRequest{Name: "Concurrent Policy 1", Rules: stage5aTestRules(t)})
	if err != nil {
		t.Fatalf("CreatePolicy pol1: %v", err)
	}
	pol2, err := gov.CreatePolicy(ctx, governance.CreatePolicyRequest{Name: "Concurrent Policy 2", Rules: stage5aTestRules(t)})
	if err != nil {
		t.Fatalf("CreatePolicy pol2: %v", err)
	}

	raceKey, _, err := keys.CreateNamed(ctx, mustNewKeyID(t), "Race Unbound Key")
	if err != nil {
		t.Fatalf("CreateNamed raceKey: %v", err)
	}
	cleanKey, _, err := keys.CreateNamed(ctx, mustNewKeyID(t), "Clean Unbound Key")
	if err != nil {
		t.Fatalf("CreateNamed cleanKey: %v", err)
	}
	staleKey, _, err := keys.CreateNamed(ctx, mustNewKeyID(t), "Stale Unbound Key")
	if err != nil {
		t.Fatalf("CreateNamed staleKey: %v", err)
	}

	revZero := resourcepolicy.Revision(0)
	revOne := resourcepolicy.Revision(1)

	// An unbound key must reject expectedBindingRevision=1 with ErrRevisionConflict.
	if _, err := gov.BindKeyPolicy(ctx, string(staleKey.Key.ID), governance.BindKeyPolicyRequest{
		PolicyID:                pol1.ID,
		ExpectedBindingRevision: &revOne,
	}); !errors.Is(err, governance.ErrRevisionConflict) {
		t.Fatalf("expectedBindingRevision=1 on unbound key err = %v, want ErrRevisionConflict", err)
	}
	if eff, err := gov.GetKeyEffectivePolicy(ctx, staleKey.Key.ID, 1_700_000_000_000); err != nil || eff.Binding != nil || eff.Policy != nil {
		t.Fatalf("staleKey must remain unbound after CAS rejection: eff=%+v err=%v", eff, err)
	}

	// A genuinely unbound key with expectedBindingRevision=0 succeeds at revision 1.
	cleanBinding, err := gov.BindKeyPolicy(ctx, string(cleanKey.Key.ID), governance.BindKeyPolicyRequest{
		PolicyID:                pol1.ID,
		ExpectedBindingRevision: &revZero,
	})
	if err != nil {
		t.Fatalf("first-time bind with expectedBindingRevision=0 on cleanKey: %v", err)
	}
	if cleanBinding.Revision != 1 || cleanBinding.PolicyID != pol1.ID {
		t.Fatalf("cleanBinding = %+v, want revision=1 policyId=%s", cleanBinding, pol1.ID)
	}

	// Concurrent first-time bind race on raceKey:
	// Admin A observes unbound -> expectedBindingRevision=0.
	// Admin B binds Policy 1 first with expectedBindingRevision=0 -> succeeds (revision=1).
	// Admin A submits Policy 2 with expectedBindingRevision=0 -> MUST fail with ErrRevisionConflict.
	winner, err := gov.BindKeyPolicy(ctx, string(raceKey.Key.ID), governance.BindKeyPolicyRequest{
		PolicyID:                pol1.ID,
		ExpectedBindingRevision: &revZero,
	})
	if err != nil {
		t.Fatalf("Admin B first-time bind: %v", err)
	}
	if winner.Revision != 1 || winner.PolicyID != pol1.ID {
		t.Fatalf("winner binding = %+v, want revision=1 policyId=%s", winner, pol1.ID)
	}

	if _, err := gov.BindKeyPolicy(ctx, string(raceKey.Key.ID), governance.BindKeyPolicyRequest{
		PolicyID:                pol2.ID,
		ExpectedBindingRevision: &revZero,
	}); !errors.Is(err, governance.ErrRevisionConflict) {
		t.Fatalf("Admin A stale first-time bind err = %v, want ErrRevisionConflict", err)
	}

	eff, err := gov.GetKeyEffectivePolicy(ctx, raceKey.Key.ID, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("GetKeyEffectivePolicy raceKey: %v", err)
	}
	if eff.Binding == nil || eff.Policy == nil || eff.Binding.PolicyID != pol1.ID || eff.Binding.Revision != 1 {
		t.Fatalf("raceKey effective policy = %+v, want policyId=%s bindingRevision=1", eff, pol1.ID)
	}
}
