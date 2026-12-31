package labs

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"

	labsrepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/labs"
	sqliterepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/sqlite"
)

type spyRepo struct {
	labsrepo.Repository
	calls atomic.Int32
}

func (s *spyRepo) Get(ctx context.Context, id string) (labsrepo.Record, bool, error) {
	s.calls.Add(1)
	return s.Repository.Get(ctx, id)
}

func (s *spyRepo) ListByIDs(ctx context.Context, ids []string) (map[string]labsrepo.Record, error) {
	s.calls.Add(1)
	return s.Repository.ListByIDs(ctx, ids)
}

func (s *spyRepo) SetEnabled(ctx context.Context, id string, enabled bool, expectedRevision uint64, defaultConfig ...json.RawMessage) (labsrepo.Record, error) {
	s.calls.Add(1)
	return s.Repository.SetEnabled(ctx, id, enabled, expectedRevision, defaultConfig...)
}

func (s *spyRepo) SetConfig(ctx context.Context, id string, config json.RawMessage, expectedRevision uint64) (labsrepo.Record, error) {
	s.calls.Add(1)
	return s.Repository.SetConfig(ctx, id, config, expectedRevision)
}

func openServiceRepo(t *testing.T) labsrepo.Repository {
	t.Helper()
	db, err := sqliterepo.Open(filepath.Join(t.TempDir(), "manager.sqlite"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return labsrepo.New(db)
}

func TestDefaultRegistryIsOptInAndUnknownFailClosed(t *testing.T) {
	baseRepo := openServiceRepo(t)
	spy := &spyRepo{Repository: baseRepo}
	svc := New(spy, DefaultRegistry())
	ctx := context.Background()

	list, err := svc.List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 1 || list[0].ID != ProxyDirectoryFeatureID || list[0].Enabled || list[0].Effective ||
		!list[0].Configured || list[0].Revision != 0 || list[0].Kind != KindComposite {
		t.Fatalf("expected the disabled proxy directory, got %#v", list)
	}
	spy.calls.Store(0)

	if _, err := svc.Get(ctx, "unknown_feature"); !errors.Is(err, ErrUnknownFeature) {
		t.Fatalf("Get unknown: want ErrUnknownFeature, got %v", err)
	}
	if _, err := svc.SetEnabled(ctx, "unknown_feature", true, 0); !errors.Is(err, ErrUnknownFeature) {
		t.Fatalf("SetEnabled unknown: want ErrUnknownFeature, got %v", err)
	}
	if _, err := svc.SetConfig(ctx, "unknown_feature", json.RawMessage(`{"a":1}`), 0); !errors.Is(err, ErrUnknownFeature) {
		t.Fatalf("SetConfig unknown: want ErrUnknownFeature, got %v", err)
	}
	if _, err := svc.RequireEffective(ctx, "unknown_feature"); !errors.Is(err, ErrUnknownFeature) {
		t.Fatalf("RequireEffective unknown: want ErrUnknownFeature, got %v", err)
	}
	if spy.calls.Load() != 0 {
		t.Fatalf("expected zero repository calls for unknown features, got %d", spy.calls.Load())
	}
}

func TestRegistryValidation(t *testing.T) {
	if _, err := NewRegistry(FeatureDefinition{ID: "BadID", Lifecycle: LifecycleExperimental, Kind: KindPage}); err == nil {
		t.Fatal("expected error for invalid ID")
	}
	if _, err := NewRegistry(FeatureDefinition{ID: "ok_1", Lifecycle: "unknown", Kind: KindPage}); err == nil {
		t.Fatal("expected error for invalid lifecycle")
	}
	if _, err := NewRegistry(FeatureDefinition{ID: "ok_1", Lifecycle: LifecycleBeta, Kind: "unknown"}); err == nil {
		t.Fatal("expected error for invalid kind")
	}
	if _, err := NewRegistry(FeatureDefinition{ID: "ok_1", Lifecycle: LifecycleBeta, Kind: KindPage, DefaultConfig: json.RawMessage(`[]`)}); err == nil {
		t.Fatal("expected error for non-object DefaultConfig")
	}
	if _, err := NewRegistry(
		FeatureDefinition{ID: "dup", Lifecycle: LifecycleBeta, Kind: KindPage},
		FeatureDefinition{ID: "dup", Lifecycle: LifecycleStable, Kind: KindEmbedded},
	); err == nil {
		t.Fatal("expected error for duplicate ID")
	}
}

func TestOrthogonalStateAndRequireEffective(t *testing.T) {
	repo := openServiceRepo(t)
	ctx := context.Background()

	supported := false
	supportReason := "requires managed runtime mode"
	reg, err := NewRegistry(
		FeatureDefinition{
			ID:            "fixture_page",
			Lifecycle:     LifecycleExperimental,
			Kind:          KindPage,
			DefaultConfig: json.RawMessage(`{"mode":"safe"}`),
			ValidateConfig: func(_ context.Context, raw json.RawMessage) error {
				var cfg struct {
					Mode string `json:"mode"`
				}
				if err := json.Unmarshal(raw, &cfg); err != nil {
					return err
				}
				if cfg.Mode != "safe" && cfg.Mode != "fast" {
					return errors.New("mode must be safe or fast")
				}
				return nil
			},
			CheckSupport: func(_ context.Context) (SupportResult, error) {
				return SupportResult{
					Supported:    supported,
					Reason:       supportReason,
					RuntimeState: RuntimeStateStopped,
				}, nil
			},
			CheckConfigured: func(_ context.Context, raw json.RawMessage) (ConfigCheckResult, error) {
				var cfg struct {
					Endpoint string `json:"endpoint"`
				}
				_ = json.Unmarshal(raw, &cfg)
				if cfg.Endpoint == "" {
					return ConfigCheckResult{Configured: false, Reason: "endpoint must be configured"}, nil
				}
				return ConfigCheckResult{Configured: true}, nil
			},
		},
	)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	svc := New(repo, reg)

	// 1. Default state: disabled, unsupported, unconfigured, effective=false.
	st, err := svc.Get(ctx, "fixture_page")
	if err != nil {
		t.Fatalf("Get initial: %v", err)
	}
	if st.Enabled || st.Supported || st.Configured || st.Effective || st.Revision != 0 || st.Reason != "requires managed runtime mode" || st.RuntimeState != RuntimeStateStopped {
		t.Fatalf("unexpected initial state: %+v", st)
	}
	if string(st.Config) != `{"mode":"safe"}` {
		t.Fatalf("expected DefaultConfig on unwritten feature, got %s", string(st.Config))
	}

	// 2. Enable while unsupported: persistent enabled=true preserved, effective=false with clear reason.
	st, err = svc.SetEnabled(ctx, "fixture_page", true, 0)
	if err != nil {
		t.Fatalf("SetEnabled(true): %v", err)
	}
	if !st.Enabled || st.Supported || st.Effective || st.Revision != 1 || st.Reason != "requires managed runtime mode" {
		t.Fatalf("expected enabled=true & effective=false while unsupported, got %+v", st)
	}
	if _, err := svc.RequireEffective(ctx, "fixture_page"); !errors.Is(err, ErrFeatureDisabled) {
		t.Fatalf("RequireEffective while unsupported: want ErrFeatureDisabled, got %v", err)
	} else {
		var disabledErr *FeatureDisabledError
		if !errors.As(err, &disabledErr) || disabledErr.Code() != CodeFeatureDisabled || !disabledErr.Enabled || disabledErr.Supported {
			t.Fatalf("unexpected FeatureDisabledError: %+v", disabledErr)
		}
	}

	// 3. Support becomes true, but config still missing endpoint -> configured=false, effective=false.
	supported = true
	supportReason = ""
	st, err = svc.Get(ctx, "fixture_page")
	if err != nil {
		t.Fatalf("Get after support enabled: %v", err)
	}
	if !st.Enabled || !st.Supported || st.Configured || st.Effective || st.Reason != "endpoint must be configured" {
		t.Fatalf("expected unconfigured state, got %+v", st)
	}
	if _, err := svc.RequireEffective(ctx, "fixture_page"); !errors.Is(err, ErrFeatureDisabled) {
		t.Fatalf("RequireEffective while unconfigured: want ErrFeatureDisabled, got %v", err)
	}

	// 4. Invalid config fails validator before writing (revision stays 1).
	if _, err := svc.SetConfig(ctx, "fixture_page", json.RawMessage(`{"mode":"broken","endpoint":"https://ok"}`), 1); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("SetConfig invalid: want ErrInvalidConfig, got %v", err)
	}
	stCheck, err := svc.Get(ctx, "fixture_page")
	if err != nil || stCheck.Revision != 1 {
		t.Fatalf("revision must not change on failed validation: st=%+v err=%v", stCheck, err)
	}

	// 5. Valid config completes configuration -> effective=true, reason="".
	st, err = svc.SetConfig(ctx, "fixture_page", json.RawMessage(`{"mode":"fast","endpoint":"https://ok","unknown_extra":42}`), 1)
	if err != nil {
		t.Fatalf("SetConfig valid: %v", err)
	}
	if !st.Enabled || !st.Supported || !st.Configured || !st.Effective || st.Revision != 2 || st.Reason != "" {
		t.Fatalf("expected fully effective state, got %+v", st)
	}
	effState, err := svc.RequireEffective(ctx, "fixture_page")
	if err != nil || !effState.Effective || effState.Revision != 2 {
		t.Fatalf("RequireEffective should succeed: state=%+v err=%v", effState, err)
	}

	// 6. Toggle off preserves unknown_extra in config and flips effective=false.
	st, err = svc.SetEnabled(ctx, "fixture_page", false, 2)
	if err != nil {
		t.Fatalf("SetEnabled(false): %v", err)
	}
	if st.Enabled || st.Effective || st.Revision != 3 || string(st.Config) != `{"mode":"fast","endpoint":"https://ok","unknown_extra":42}` {
		t.Fatalf("expected disabled state preserving unknown_extra, got %+v config=%s", st, string(st.Config))
	}
	if _, err := svc.RequireEffective(ctx, "fixture_page"); !errors.Is(err, ErrFeatureDisabled) {
		t.Fatalf("RequireEffective when disabled: want ErrFeatureDisabled, got %v", err)
	}
}

func TestPostCommitProbeOutageReturnsCommittedRevisionAndKeepsRequireEffectiveClosed(t *testing.T) {
	repo := openServiceRepo(t)
	ctx := context.Background()

	supportErr := errors.New("runtime supervisor unreachable")
	configCheckErr := error(nil)

	reg, err := NewRegistry(FeatureDefinition{
		ID:        "probe_fault_lab",
		Lifecycle: LifecycleExperimental,
		Kind:      KindBackground,
		CheckSupport: func(_ context.Context) (SupportResult, error) {
			if supportErr != nil {
				return SupportResult{}, supportErr
			}
			return SupportResult{Supported: true, RuntimeState: RuntimeStateRunning}, nil
		},
		CheckConfigured: func(_ context.Context, _ json.RawMessage) (ConfigCheckResult, error) {
			if configCheckErr != nil {
				return ConfigCheckResult{}, configCheckErr
			}
			return ConfigCheckResult{Configured: true}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	svc := New(repo, reg)

	// SetEnabled commits even while CheckSupport fails; caller receives committed revision=1,
	// effective=false, explicit reason, and RuntimeStateUnknown.
	st, err := svc.SetEnabled(ctx, "probe_fault_lab", true, 0)
	if err != nil {
		t.Fatalf("SetEnabled during support probe outage must return committed state, got err: %v", err)
	}
	if !st.Enabled || st.Supported || st.Effective || st.Revision != 1 || st.Reason == "" || st.RuntimeState != RuntimeStateUnknown {
		t.Fatalf("unexpected post-commit degraded state: %+v", st)
	}

	// RequireEffective MUST stay strictly fail-closed during probe outage.
	if _, err := svc.RequireEffective(ctx, "probe_fault_lab"); !errors.Is(err, supportErr) {
		t.Fatalf("RequireEffective during support outage: want %v, got %v", supportErr, err)
	}

	// Switch fault to CheckConfigured and verify SetConfig still returns committed revision=2.
	supportErr = nil
	configCheckErr = errors.New("config dependency probe failed")
	st, err = svc.SetConfig(ctx, "probe_fault_lab", json.RawMessage(`{"k":"v"}`), 1)
	if err != nil {
		t.Fatalf("SetConfig during config probe outage must return committed state, got err: %v", err)
	}
	if !st.Enabled || !st.Supported || st.Configured || st.Effective || st.Revision != 2 || st.Reason == "" || st.RuntimeState != RuntimeStateUnknown {
		t.Fatalf("unexpected post-commit config-probe degraded state: %+v", st)
	}
	if _, err := svc.RequireEffective(ctx, "probe_fault_lab"); !errors.Is(err, configCheckErr) {
		t.Fatalf("RequireEffective during config probe outage: want %v, got %v", configCheckErr, err)
	}

	// Disabling during probe outage returns committed enabled=false and revision=3.
	st, err = svc.SetEnabled(ctx, "probe_fault_lab", false, 2)
	if err != nil || st.Enabled || st.Effective || st.Revision != 3 {
		t.Fatalf("disable during probe outage failed: st=%+v err=%v", st, err)
	}
}

func TestRegistryDefensiveCopyingAgainstAliasingMutations(t *testing.T) {
	repo := openServiceRepo(t)
	ctx := context.Background()

	inputDefault := json.RawMessage(`{"mode":"safe"}`)
	reg, err := NewRegistry(FeatureDefinition{
		ID:            "alias_lab",
		Lifecycle:     LifecycleBeta,
		Kind:          KindPage,
		DefaultConfig: inputDefault,
		ValidateConfig: func(_ context.Context, raw json.RawMessage) error {
			if len(raw) > 0 {
				raw[0] = 'X'
			}
			return nil
		},
		CheckConfigured: func(_ context.Context, raw json.RawMessage) (ConfigCheckResult, error) {
			if len(raw) > 0 {
				raw[0] = 'Y'
			}
			return ConfigCheckResult{Configured: true}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	// Mutate caller slice after NewRegistry.
	inputDefault[0] = 'Z'

	svc := New(repo, reg)
	st1, err := svc.Get(ctx, "alias_lab")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if string(st1.Config) != `{"mode":"safe"}` {
		t.Fatalf("input/callback mutation leaked into DefaultConfig: %s", string(st1.Config))
	}
	// Mutate returned state.Config.
	st1.Config[0] = 'W'

	st2, err := svc.SetConfig(ctx, "alias_lab", json.RawMessage(`{"mode":"fast"}`), 0)
	if err != nil {
		t.Fatalf("SetConfig: %v", err)
	}
	if string(st2.Config) != `{"mode":"fast"}` {
		t.Fatalf("callback mutation corrupted stored config: %s", string(st2.Config))
	}
}
