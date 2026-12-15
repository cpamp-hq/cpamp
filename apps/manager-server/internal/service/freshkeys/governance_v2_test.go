package freshkeys_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
	repo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/freshkeys"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/sqlite"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/security"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/freshkeys"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/governance"
)

func TestPolicySnapshotCarriesBoundTrafficAndGlobalTrafficContract(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "snap_v2.sqlite"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := sqlite.Migrate(db); err != nil {
		t.Fatalf("sqlite.Migrate: %v", err)
	}
	protector, err := security.NewProtector([]byte("snapshot-v2-test-data-key-32byte"))
	if err != nil {
		t.Fatalf("security.NewProtector: %v", err)
	}

	nowMS := int64(1_700_000_000_000)
	keySvc := freshkeys.New(repo.New(db), protector, freshkeys.WithClock(func() int64 { return nowMS }))
	govSvc := governance.New(db, governance.WithClock(func() int64 { return nowMS }))

	reqID, _ := identity.NewAPIKeyID()
	created, _, err := keySvc.CreateNamed(ctx, string(reqID), "Traffic Key")
	if err != nil {
		t.Fatalf("CreateNamed: %v", err)
	}

	snapBefore, err := keySvc.BuildPolicySnapshot(ctx, "inst-v2", "gen-v2")
	if err != nil {
		t.Fatalf("BuildPolicySnapshot before bind: %v", err)
	}
	rawBefore, _ := json.Marshal(snapBefore)
	var topBefore map[string]any
	if err := json.Unmarshal(rawBefore, &topBefore); err != nil {
		t.Fatalf("unmarshal before: %v", err)
	}
	if _, hasGlobal := topBefore["globalTraffic"]; hasGlobal {
		t.Fatalf("all-zero globalTraffic must be omitted: %s", string(rawBefore))
	}
	if snapBefore.Keys[0].Traffic != nil {
		t.Fatalf("unbound key must omit traffic: %+v", snapBefore.Keys[0])
	}

	// Create policy with TrafficSpec and bind it -> snapshot revision increments and carries traffic.
	nowMS += 1000
	policy, err := govSvc.CreatePolicy(ctx, governance.CreatePolicyRequest{
		Name: "Edge Limits",
		Traffic: &governance.TrafficInput{
			RPM:                 60,
			Burst:               10,
			MaxConcurrent:       4,
			MaxRequestBodyBytes: 1_048_576,
		},
	})
	if err != nil {
		t.Fatalf("CreatePolicy: %v", err)
	}
	nowMS += 1000
	if _, err := govSvc.BindKeyPolicy(ctx, string(created.Key.ID), governance.BindKeyPolicyRequest{PolicyID: policy.ID}); err != nil {
		t.Fatalf("BindKeyPolicy: %v", err)
	}

	snapAfterBind, err := keySvc.BuildPolicySnapshot(ctx, "inst-v2", "gen-v2")
	if err != nil {
		t.Fatalf("BuildPolicySnapshot after bind: %v", err)
	}
	if snapAfterBind.Revision <= snapBefore.Revision {
		t.Fatalf("revision did not advance: before=%d after=%d", snapBefore.Revision, snapAfterBind.Revision)
	}
	if len(snapAfterBind.Keys) != 1 || snapAfterBind.Keys[0].Traffic == nil {
		t.Fatalf("expected traffic on bound key: %+v", snapAfterBind.Keys)
	}
	tr := snapAfterBind.Keys[0].Traffic
	if tr.PolicyID != string(policy.ID) || tr.PolicyRevision != 1 || tr.RPM != 60 || tr.Burst != 10 || tr.MaxConcurrent != 4 || tr.MaxRequestBodyBytes != 1_048_576 ||
		tr.RPMRuleID != string(policy.Traffic.RPMRuleID) || tr.ConcurrencyRuleID != string(policy.Traffic.ConcurrencyRuleID) || tr.BodySizeRuleID != string(policy.Traffic.BodySizeRuleID) {
		t.Fatalf("traffic snapshot mismatch: %+v", tr)
	}

	// Enable GlobalTrafficLimits -> appears in snapshot JSON with exact shared contract field names.
	if err := keySvc.SetGlobalTrafficLimits(freshkeys.GlobalTrafficLimits{
		MaxConcurrentRequests: 256,
		MaxRequestBodyBytes:   16 << 20,
		InvalidKeyRPM:         30,
		InvalidKeyBurst:       5,
	}); err != nil {
		t.Fatalf("SetGlobalTrafficLimits: %v", err)
	}
	snapWithGlobal, err := keySvc.BuildPolicySnapshot(ctx, "inst-v2", "gen-v2")
	if err != nil {
		t.Fatalf("BuildPolicySnapshot with global traffic: %v", err)
	}
	rawGlobal, err := json.Marshal(snapWithGlobal)
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	var strictCheck freshkeys.PolicySnapshot
	dec := json.NewDecoder(bytes.NewReader(rawGlobal))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&strictCheck); err != nil {
		t.Fatalf("strict decode shared contract failed: %v (%s)", err, string(rawGlobal))
	}
	if strictCheck.GlobalTraffic == nil || strictCheck.GlobalTraffic.MaxConcurrentRequests != 256 ||
		strictCheck.GlobalTraffic.MaxRequestBodyBytes != 16<<20 ||
		strictCheck.GlobalTraffic.InvalidKeyRPM != 30 || strictCheck.GlobalTraffic.InvalidKeyBurst != 5 {
		t.Fatalf("globalTraffic mismatch: %+v", strictCheck.GlobalTraffic)
	}

	// Disable policy -> revision advances and traffic is omitted again.
	nowMS += 1000
	if _, err := govSvc.SetPolicyState(ctx, string(policy.ID), governance.SetPolicyStateRequest{
		ExpectedRevision: policy.Revision,
		State:            resourcepolicy.StateDisabled,
	}); err != nil {
		t.Fatalf("SetPolicyState(disabled): %v", err)
	}
	snapDisabled, err := keySvc.BuildPolicySnapshot(ctx, "inst-v2", "gen-v2")
	if err != nil {
		t.Fatalf("BuildPolicySnapshot after disable: %v", err)
	}
	if snapDisabled.Revision <= snapAfterBind.Revision {
		t.Fatalf("revision did not advance on state disable: %d <= %d", snapDisabled.Revision, snapAfterBind.Revision)
	}
	if snapDisabled.Keys[0].Traffic != nil {
		t.Fatalf("disabled policy must not emit traffic: %+v", snapDisabled.Keys[0].Traffic)
	}
}

func TestGlobalTrafficLimitsValidationAndSchemaVersionType(t *testing.T) {
	// Compile-time verification that PolicySnapshot.SchemaVersion and
	// PolicySnapshotSchemaVersion match Ingress's int type.
	var schemaVersion int = freshkeys.PolicySnapshotSchemaVersion
	if schemaVersion != 2 {
		t.Fatalf("PolicySnapshotSchemaVersion = %d, want 2", schemaVersion)
	}

	ctx := context.Background()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "global_traffic_validate.sqlite"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := sqlite.Migrate(db); err != nil {
		t.Fatalf("sqlite.Migrate: %v", err)
	}
	protector, err := security.NewProtector([]byte("global-traffic-test-key-32bytes!"))
	if err != nil {
		t.Fatalf("security.NewProtector: %v", err)
	}

	validLimits := freshkeys.GlobalTrafficLimits{
		MaxConcurrentRequests: 128,
		MaxRequestBodyBytes:   freshkeys.MaxGlobalRequestBodyBytes, // exact 512 MiB ceiling
		InvalidKeyRPM:         60,
		InvalidKeyBurst:       10,
	}
	if err := validLimits.Validate(); err != nil {
		t.Fatalf("valid limits at 512 MiB ceiling rejected: %v", err)
	}
	if err := (freshkeys.GlobalTrafficLimits{}).Validate(); err != nil {
		t.Fatalf("zero limits rejected: %v", err)
	}

	invalidCases := []struct {
		name   string
		limits freshkeys.GlobalTrafficLimits
	}{
		{"negative maxConcurrentRequests", freshkeys.GlobalTrafficLimits{MaxConcurrentRequests: -1}},
		{"negative maxRequestBodyBytes", freshkeys.GlobalTrafficLimits{MaxRequestBodyBytes: -1}},
		{"oversized maxRequestBodyBytes", freshkeys.GlobalTrafficLimits{MaxRequestBodyBytes: freshkeys.MaxGlobalRequestBodyBytes + 1}},
		{"negative invalidKeyRpm", freshkeys.GlobalTrafficLimits{InvalidKeyRPM: -1}},
		{"negative invalidKeyBurst", freshkeys.GlobalTrafficLimits{InvalidKeyBurst: -1}},
		{"invalidKeyBurst without invalidKeyRpm", freshkeys.GlobalTrafficLimits{InvalidKeyBurst: 5}},
	}

	svc := freshkeys.New(repo.New(db), protector, freshkeys.WithGlobalTrafficLimits(validLimits))
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.limits.Validate(); !errors.Is(err, freshkeys.ErrRequest) {
				t.Fatalf("Validate() err = %v, want ErrRequest", err)
			}
			// SetGlobalTrafficLimits must reject and keep the previously valid limits intact.
			if err := svc.SetGlobalTrafficLimits(tc.limits); !errors.Is(err, freshkeys.ErrRequest) {
				t.Fatalf("SetGlobalTrafficLimits() err = %v, want ErrRequest", err)
			}
			snap, err := svc.BuildPolicySnapshot(ctx, "inst-valid", "gen-1")
			if err != nil {
				t.Fatalf("BuildPolicySnapshot after rejected SetGlobalTrafficLimits: %v", err)
			}
			var gotSchema int = snap.SchemaVersion
			if gotSchema != freshkeys.PolicySnapshotSchemaVersion {
				t.Fatalf("snap.SchemaVersion = %d, want %d", gotSchema, freshkeys.PolicySnapshotSchemaVersion)
			}
			if snap.GlobalTraffic == nil || *snap.GlobalTraffic != validLimits {
				t.Fatalf("valid limits were corrupted after rejected update: %+v", snap.GlobalTraffic)
			}

			// WithGlobalTrafficLimits with invalid limits must cause BuildPolicySnapshot to fail closed.
			badSvc := freshkeys.New(repo.New(db), protector, freshkeys.WithGlobalTrafficLimits(tc.limits))
			if _, err := badSvc.BuildPolicySnapshot(ctx, "inst-bad", "gen-1"); !errors.Is(err, freshkeys.ErrRequest) {
				t.Fatalf("BuildPolicySnapshot with invalid WithGlobalTrafficLimits err = %v, want ErrRequest", err)
			}
		})
	}
}
