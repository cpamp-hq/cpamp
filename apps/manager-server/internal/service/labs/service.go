package labs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	labsrepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/labs"
)

// Lifecycle declares the maturity stage of a compile-time registered Lab feature.
type Lifecycle string

const (
	LifecycleExperimental Lifecycle = "experimental"
	LifecycleBeta         Lifecycle = "beta"
	LifecycleStable       Lifecycle = "stable"
	LifecycleDeprecated   Lifecycle = "deprecated"
)

// IsValid reports whether l is a recognized feature lifecycle value.
func (l Lifecycle) IsValid() bool {
	switch l {
	case LifecycleExperimental, LifecycleBeta, LifecycleStable, LifecycleDeprecated:
		return true
	default:
		return false
	}
}

// Kind declares the product surface shape of a Lab feature.
type Kind string

const (
	KindPage       Kind = "page"
	KindEmbedded   Kind = "embedded"
	KindBackground Kind = "background"
	KindComposite  Kind = "composite"
)

// IsValid reports whether k is a recognized feature kind value.
func (k Kind) IsValid() bool {
	switch k {
	case KindPage, KindEmbedded, KindBackground, KindComposite:
		return true
	default:
		return false
	}
}

// RuntimeState is an optional field reserved for background Lab features.
type RuntimeState string

const (
	RuntimeStateStopped  RuntimeState = "stopped"
	RuntimeStateRunning  RuntimeState = "running"
	RuntimeStateDegraded RuntimeState = "degraded"
	RuntimeStateUnknown  RuntimeState = "unknown"
)

const (
	CodeFeatureDisabled = "lab_feature_disabled"
)

var (
	ErrUnknownFeature   = errors.New("unknown lab feature")
	ErrInvalidConfig    = errors.New("invalid lab feature config")
	ErrRevisionConflict = labsrepo.ErrRevisionConflict
	ErrFeatureDisabled  = errors.New("lab feature is not effective")
)

// RevisionConflictError aliases the repository CAS mismatch error so callers
// can inspect Expected/Actual revisions without importing repository directly.
type RevisionConflictError = labsrepo.RevisionConflictError

// ConfigValidationError describes a rejected feature configuration payload.
type ConfigValidationError struct {
	FeatureID string
	Message   string
	Err       error
}

func (e *ConfigValidationError) Error() string {
	if e == nil {
		return ErrInvalidConfig.Error()
	}
	if e.Message != "" {
		return e.Message
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	return ErrInvalidConfig.Error()
}

func (e *ConfigValidationError) Unwrap() error {
	return ErrInvalidConfig
}

// FeatureDisabledError is returned by RequireEffective when a registered
// feature is currently not effective (disabled, unsupported, or unconfigured).
type FeatureDisabledError struct {
	FeatureID  string
	Enabled    bool
	Supported  bool
	Configured bool
	Reason     string
}

func (e *FeatureDisabledError) Error() string {
	if e == nil {
		return ErrFeatureDisabled.Error()
	}
	if e.Reason != "" {
		return fmt.Sprintf("lab feature %q is not effective: %s", e.FeatureID, e.Reason)
	}
	if !e.Enabled {
		return fmt.Sprintf("lab feature %q is disabled", e.FeatureID)
	}
	return fmt.Sprintf("lab feature %q is not effective", e.FeatureID)
}

func (e *FeatureDisabledError) Unwrap() error {
	return ErrFeatureDisabled
}

// Code returns the canonical wire error code for non-effective Lab features.
func (e *FeatureDisabledError) Code() string {
	return CodeFeatureDisabled
}

// SupportResult is returned by FeatureDefinition.CheckSupport.
type SupportResult struct {
	Supported    bool
	Reason       string
	RuntimeState RuntimeState
}

// ConfigCheckResult is returned by FeatureDefinition.CheckConfigured.
type ConfigCheckResult struct {
	Configured bool
	Reason     string
}

// FeatureDefinition describes one compile-time registered Lab feature.
type FeatureDefinition struct {
	ID              string
	Lifecycle       Lifecycle
	Kind            Kind
	DefaultConfig   json.RawMessage
	ValidateConfig  func(ctx context.Context, config json.RawMessage) error
	CheckSupport    func(ctx context.Context) (SupportResult, error)
	CheckConfigured func(ctx context.Context, config json.RawMessage) (ConfigCheckResult, error)
}

// FeatureState is the authoritative backend DTO for a Lab feature.
type FeatureState struct {
	ID           string          `json:"id"`
	Lifecycle    Lifecycle       `json:"lifecycle"`
	Kind         Kind            `json:"kind"`
	Supported    bool            `json:"supported"`
	Enabled      bool            `json:"enabled"`
	Configured   bool            `json:"configured"`
	Effective    bool            `json:"effective"`
	Revision     uint64          `json:"revision"`
	Config       json.RawMessage `json:"config"`
	Reason       string          `json:"reason"`
	UpdatedAtMS  int64           `json:"updated_at_ms"`
	RuntimeState RuntimeState    `json:"runtime_state,omitempty"`
}

// Registry is an immutable compile-time allowlist of Lab feature definitions.
type Registry struct {
	ordered []FeatureDefinition
	byID    map[string]FeatureDefinition
}

// NewRegistry validates and freezes a compile-time allowlist of Lab features.
func NewRegistry(defs ...FeatureDefinition) (*Registry, error) {
	reg := &Registry{
		ordered: make([]FeatureDefinition, 0, len(defs)),
		byID:    make(map[string]FeatureDefinition, len(defs)),
	}
	for _, def := range defs {
		if !labsrepo.ValidFeatureID(def.ID) {
			return nil, fmt.Errorf("invalid lab feature id %q", def.ID)
		}
		if _, dup := reg.byID[def.ID]; dup {
			return nil, fmt.Errorf("duplicate lab feature id %q", def.ID)
		}
		if !def.Lifecycle.IsValid() {
			return nil, fmt.Errorf("invalid lifecycle %q for lab feature %q", def.Lifecycle, def.ID)
		}
		if !def.Kind.IsValid() {
			return nil, fmt.Errorf("invalid kind %q for lab feature %q", def.Kind, def.ID)
		}
		if len(bytes.TrimSpace(def.DefaultConfig)) == 0 {
			def.DefaultConfig = json.RawMessage("{}")
		} else {
			norm, err := labsrepo.NormalizeConfigJSON(def.DefaultConfig)
			if err != nil {
				return nil, fmt.Errorf("invalid default config for lab feature %q: %w", def.ID, err)
			}
			def.DefaultConfig = cloneRaw(norm)
		}
		reg.ordered = append(reg.ordered, def)
		reg.byID[def.ID] = def
	}
	return reg, nil
}

// DefaultRegistry returns the production compile-time Labs registry.
// Product experiments, including the proxy directory, are opt-in by default.
func DefaultRegistry() *Registry {
	reg, err := NewRegistry(proxyDirectoryDefinition())
	if err != nil {
		panic(err)
	}
	return reg
}

// Lookup returns the registered FeatureDefinition for id, if present.
func (r *Registry) Lookup(id string) (FeatureDefinition, bool) {
	if r == nil {
		return FeatureDefinition{}, false
	}
	def, ok := r.byID[id]
	if !ok {
		return FeatureDefinition{}, false
	}
	def.DefaultConfig = cloneRaw(def.DefaultConfig)
	return def, true
}

// List returns a copy of all registered definitions in deterministic order.
func (r *Registry) List() []FeatureDefinition {
	if r == nil || len(r.ordered) == 0 {
		return []FeatureDefinition{}
	}
	out := make([]FeatureDefinition, len(r.ordered))
	for i, def := range r.ordered {
		def.DefaultConfig = cloneRaw(def.DefaultConfig)
		out[i] = def
	}
	return out
}

// Service owns Labs feature authorization, orthogonal state evaluation, and
// CAS-protected settings mutations.
type Service struct {
	repo     labsrepo.Repository
	registry *Registry
}

// New constructs a Labs domain service backed by repo and registry.
// If registry is nil, DefaultRegistry() is used.
func New(repo labsrepo.Repository, registry *Registry) *Service {
	if registry == nil {
		registry = DefaultRegistry()
	}
	return &Service{
		repo:     repo,
		registry: registry,
	}
}

// HasFeature reports whether id is present in the static allowlist.
func (s *Service) HasFeature(id string) bool {
	if s == nil || s.registry == nil {
		return false
	}
	_, ok := s.registry.byID[id]
	return ok
}

// List returns the authoritative state of every registered Lab feature.
func (s *Service) List(ctx context.Context) ([]FeatureState, error) {
	if s == nil || s.registry == nil {
		return []FeatureState{}, nil
	}
	defs := s.registry.List()
	if len(defs) == 0 {
		return []FeatureState{}, nil
	}
	if s.repo == nil {
		return nil, errors.New("labs repository is unavailable")
	}
	ids := make([]string, len(defs))
	for i, def := range defs {
		ids[i] = def.ID
	}
	records, err := s.repo.ListByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	states := make([]FeatureState, 0, len(defs))
	for _, def := range defs {
		rec, found := records[def.ID]
		if !found {
			rec = labsrepo.DefaultRecord()
		}
		state, evalErr := s.evaluate(ctx, def, rec, found, false)
		if evalErr != nil {
			return nil, evalErr
		}
		states = append(states, state)
	}
	return states, nil
}

// Get returns the authoritative state of one registered Lab feature.
func (s *Service) Get(ctx context.Context, id string) (FeatureState, error) {
	def, ok := s.lookup(id)
	if !ok {
		return FeatureState{}, fmt.Errorf("%w: %q", ErrUnknownFeature, id)
	}
	if s.repo == nil {
		return FeatureState{}, errors.New("labs repository is unavailable")
	}
	rec, found, err := s.repo.Get(ctx, def.ID)
	if err != nil {
		return FeatureState{}, err
	}
	return s.evaluate(ctx, def, rec, found, false)
}

// SetEnabled updates the persistent enabled intent for id using revision CAS
// without altering any existing or unknown config fields.
//
// Once the CAS write commits, probe errors from CheckSupport or CheckConfigured
// do not discard the committed revision: the returned FeatureState carries the
// committed revision/intent/config with effective=false and an explicit reason.
func (s *Service) SetEnabled(
	ctx context.Context,
	id string,
	enabled bool,
	expectedRevision uint64,
) (FeatureState, error) {
	def, ok := s.lookup(id)
	if !ok {
		return FeatureState{}, fmt.Errorf("%w: %q", ErrUnknownFeature, id)
	}
	if s.repo == nil {
		return FeatureState{}, errors.New("labs repository is unavailable")
	}
	rec, err := s.repo.SetEnabled(ctx, def.ID, enabled, expectedRevision, def.DefaultConfig)
	if err != nil {
		return FeatureState{}, err
	}
	return s.evaluatePostCommit(ctx, def, rec), nil
}

// SetConfig validates and updates the feature config for id using revision CAS
// without altering the persistent enabled intent.
//
// Once the CAS write commits, probe errors from CheckSupport or CheckConfigured
// do not discard the committed revision: the returned FeatureState carries the
// committed revision/intent/config with effective=false and an explicit reason.
func (s *Service) SetConfig(
	ctx context.Context,
	id string,
	config json.RawMessage,
	expectedRevision uint64,
) (FeatureState, error) {
	def, ok := s.lookup(id)
	if !ok {
		return FeatureState{}, fmt.Errorf("%w: %q", ErrUnknownFeature, id)
	}
	normalized, err := labsrepo.NormalizeConfigJSON(config)
	if err != nil {
		return FeatureState{}, &ConfigValidationError{
			FeatureID: def.ID,
			Message:   "config must be a JSON object within allowed nesting depth",
			Err:       err,
		}
	}
	if def.ValidateConfig != nil {
		if valErr := def.ValidateConfig(ctx, cloneRaw(normalized)); valErr != nil {
			return FeatureState{}, &ConfigValidationError{
				FeatureID: def.ID,
				Message:   valErr.Error(),
				Err:       valErr,
			}
		}
	}
	if s.repo == nil {
		return FeatureState{}, errors.New("labs repository is unavailable")
	}
	rec, err := s.repo.SetConfig(ctx, def.ID, normalized, expectedRevision)
	if err != nil {
		return FeatureState{}, err
	}
	return s.evaluatePostCommit(ctx, def, rec), nil
}

// RequireEffective verifies that featureID is known and currently effective.
// Downstream feature sub-routes call this gate to fail closed with
// ErrFeatureDisabled (HTTP 409 lab_feature_disabled) whenever the feature is
// disabled, unsupported, or unconfigured, or propagate probe/storage errors
// (HTTP 503) so sub-routes never run on undetermined state.
func (s *Service) RequireEffective(ctx context.Context, featureID string) (FeatureState, error) {
	def, ok := s.lookup(featureID)
	if !ok {
		return FeatureState{}, fmt.Errorf("%w: %q", ErrUnknownFeature, featureID)
	}
	if s.repo == nil {
		return FeatureState{}, errors.New("labs repository is unavailable")
	}
	rec, found, err := s.repo.Get(ctx, def.ID)
	if err != nil {
		return FeatureState{}, err
	}
	state, err := s.evaluate(ctx, def, rec, found, true)
	if err != nil {
		return FeatureState{}, err
	}
	if !state.Effective {
		return FeatureState{}, &FeatureDisabledError{
			FeatureID:  state.ID,
			Enabled:    state.Enabled,
			Supported:  state.Supported,
			Configured: state.Configured,
			Reason:     state.Reason,
		}
	}
	return state, nil
}

func (s *Service) lookup(id string) (FeatureDefinition, bool) {
	if s == nil || s.registry == nil {
		return FeatureDefinition{}, false
	}
	return s.registry.Lookup(id)
}

func (s *Service) evaluatePostCommit(
	ctx context.Context,
	def FeatureDefinition,
	rec labsrepo.Record,
) FeatureState {
	state, _ := s.evaluate(ctx, def, rec, true, false)
	return state
}

// evaluate computes orthogonal FeatureState.
// When strictProbes is true (used by RequireEffective), any CheckSupport or
// CheckConfigured error fails closed by returning the error.
// When strictProbes is false (used by post-commit mutations and read views),
// a probe failure degrades that feature fail-closed to effective=false with an
// explicit unavailability reason while preserving the committed revision/intent.
func (s *Service) evaluate(
	ctx context.Context,
	def FeatureDefinition,
	rec labsrepo.Record,
	found bool,
	strictProbes bool,
) (FeatureState, error) {
	cfg := cloneRaw(def.DefaultConfig)
	if found {
		cfg = cloneRaw(rec.Config)
	}
	if len(bytes.TrimSpace(cfg)) == 0 {
		cfg = json.RawMessage("{}")
	}

	supported := true
	supportReason := ""
	var runtimeState RuntimeState
	if def.CheckSupport != nil {
		res, err := def.CheckSupport(ctx)
		if err != nil {
			if strictProbes {
				return FeatureState{}, err
			}
			supported = false
			supportReason = "feature support status unavailable"
			if def.Kind == KindBackground {
				runtimeState = RuntimeStateUnknown
			}
		} else {
			supported = res.Supported
			supportReason = res.Reason
			runtimeState = res.RuntimeState
		}
	}

	configured := true
	configReason := ""
	if def.CheckConfigured != nil {
		res, err := def.CheckConfigured(ctx, cloneRaw(cfg))
		if err != nil {
			if strictProbes {
				return FeatureState{}, err
			}
			configured = false
			configReason = "feature configuration status unavailable"
			if def.Kind == KindBackground {
				runtimeState = RuntimeStateUnknown
			}
		} else {
			configured = res.Configured
			configReason = res.Reason
		}
	}

	effective := rec.Enabled && supported && configured
	reason := ""
	switch {
	case !supported:
		if supportReason != "" {
			reason = supportReason
		} else {
			reason = "feature is not supported in this deployment"
		}
	case !configured:
		if configReason != "" {
			reason = configReason
		} else {
			reason = "feature configuration is incomplete"
		}
	case supportReason != "":
		reason = supportReason
	}

	// The directory has no feature config. Do not echo unexpected data from
	// this setting, even when a modified record makes the feature ineffective.
	if def.ID == ProxyDirectoryFeatureID {
		cfg = json.RawMessage("{}")
	}

	return FeatureState{
		ID:           def.ID,
		Lifecycle:    def.Lifecycle,
		Kind:         def.Kind,
		Supported:    supported,
		Enabled:      rec.Enabled,
		Configured:   configured,
		Effective:    effective,
		Revision:     rec.Revision,
		Config:       cfg,
		Reason:       reason,
		UpdatedAtMS:  rec.UpdatedAtMS,
		RuntimeState: runtimeState,
	}, nil
}

func cloneRaw(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	cp := make([]byte, len(raw))
	copy(cp, raw)
	return json.RawMessage(cp)
}
