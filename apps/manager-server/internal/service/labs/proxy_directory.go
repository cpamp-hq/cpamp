package labs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	labsrepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/labs"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/security"
)

const ProxyDirectoryFeatureID = "proxy_directory"

var (
	ErrInvalidProxyItem            = errors.New("invalid proxy item or credential change")
	ErrProxyDirectoryFull          = errors.New("proxy directory is full")
	ErrProxyItemNotFound           = errors.New("proxy directory item not found")
	ErrProxyItemDisabled           = errors.New("proxy directory item is disabled")
	ErrProxyCredentialsUnavailable = errors.New("proxy directory credentials unavailable")
	ErrProxyTestBusy               = errors.New("proxy directory tests are busy")
	errProxyConfigUnused           = errors.New("proxy directory does not use feature config")
)

func proxyDirectoryDefinition() FeatureDefinition {
	return FeatureDefinition{
		ID:        ProxyDirectoryFeatureID,
		Lifecycle: LifecycleExperimental,
		Kind:      KindComposite,
		ValidateConfig: func(_ context.Context, cfg json.RawMessage) error {
			if string(cfg) != "{}" {
				return errProxyConfigUnused
			}
			return nil
		},
		CheckConfigured: func(_ context.Context, cfg json.RawMessage) (ConfigCheckResult, error) {
			if string(cfg) != "{}" {
				return ConfigCheckResult{Reason: errProxyConfigUnused.Error()}, nil
			}
			return ConfigCheckResult{Configured: true}, nil
		},
	}
}

type ProxyItemInput struct {
	Name             string   `json:"name"`
	ProxyURL         string   `json:"proxy_url"`
	Enabled          bool     `json:"enabled"`
	Tags             []string `json:"tags"`
	Note             string   `json:"note"`
	FallbackGroup    string   `json:"fallback_group"`
	ClearCredentials bool     `json:"clear_credentials,omitempty"`
}

// ProxyItem is a redacted projection, deliberately independent of storage and input types.
type ProxyItem struct {
	ID               string   `json:"id"`
	Name             string   `json:"name"`
	DisplayURL       string   `json:"display_url"`
	Scheme           string   `json:"scheme"`
	Host             string   `json:"host"`
	Port             uint16   `json:"port"`
	HasCredentials   bool     `json:"has_credentials"`
	GlobalCompatible bool     `json:"global_compatible"`
	Enabled          bool     `json:"enabled"`
	Tags             []string `json:"tags"`
	Note             string   `json:"note"`
	FallbackGroup    string   `json:"fallback_group"`
	UpdatedAtMS      int64    `json:"updated_at_ms"`
}

type ProxyDirectoryView struct {
	Revision uint64      `json:"revision"`
	Items    []ProxyItem `json:"items"`
}

// ProxyDirectory manages directory contents. The canonical controller owns the
// effective feature and admin gates; directory operations also enforce item state.
type ProxyDirectory struct {
	repo      *labsrepo.ProxyDirectory
	protector *security.Protector
	newID     func() (string, error)
	now       func() time.Time
	probe     proxyProbe
}

func NewProxyDirectory(repo *labsrepo.ProxyDirectory, protector *security.Protector) *ProxyDirectory {
	return &ProxyDirectory{repo: repo, protector: protector, newID: newProxyItemID, now: time.Now, probe: newProxyProbe()}
}

func newProxyItemID() (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", errors.New("proxy directory item ID unavailable")
	}
	return hex.EncodeToString(id[:]), nil
}

func (s *ProxyDirectory) List(ctx context.Context) (ProxyDirectoryView, error) {
	return proxyDirectoryView(s.repo.Get(ctx))
}

func (s *ProxyDirectory) Create(ctx context.Context, expected uint64, in ProxyItemInput) (ProxyDirectoryView, error) {
	return s.update(ctx, expected, func(items []labsrepo.ProxyRecord) ([]labsrepo.ProxyRecord, error) {
		if len(items) >= labsrepo.MaxProxyDirectoryItems {
			return nil, ErrProxyDirectoryFull
		}
		id, err := s.newID()
		if err != nil {
			return nil, err
		}
		item, err := s.buildItem(id, in, nil)
		if err != nil {
			return nil, err
		}
		return append(items, item), nil
	})
}

func (s *ProxyDirectory) Replace(ctx context.Context, id string, expected uint64, in ProxyItemInput) (ProxyDirectoryView, error) {
	return s.update(ctx, expected, func(items []labsrepo.ProxyRecord) ([]labsrepo.ProxyRecord, error) {
		idx := proxyItemIndex(items, id)
		if idx == -1 {
			return nil, ErrProxyItemNotFound
		}
		item, err := s.buildItem(id, in, &items[idx])
		if err != nil {
			return nil, err
		}
		items[idx] = item
		return items, nil
	})
}

func (s *ProxyDirectory) Delete(ctx context.Context, id string, expected uint64) (ProxyDirectoryView, error) {
	return s.update(ctx, expected, func(items []labsrepo.ProxyRecord) ([]labsrepo.ProxyRecord, error) {
		idx := proxyItemIndex(items, id)
		if idx == -1 {
			return nil, ErrProxyItemNotFound
		}
		return append(items[:idx], items[idx+1:]...), nil
	})
}

func (s *ProxyDirectory) update(ctx context.Context, expected uint64, edit func([]labsrepo.ProxyRecord) ([]labsrepo.ProxyRecord, error)) (ProxyDirectoryView, error) {
	var view ProxyDirectoryView
	committed, err := s.repo.Update(ctx, expected, func(items []labsrepo.ProxyRecord) ([]labsrepo.ProxyRecord, error) {
		updated, err := edit(items)
		if err != nil {
			return nil, err
		}
		// Check projection before any write: an invalid stored item must not
		// turn a committed mutation into an apparent failed response.
		view, err = proxyDirectoryView(labsrepo.ProxyDirectoryRecord{Items: updated}, nil)
		return updated, err
	})
	if err != nil {
		return ProxyDirectoryView{}, err
	}
	view.Revision = committed.Revision
	return view, nil
}

func (s *ProxyDirectory) buildItem(id string, in ProxyItemInput, old *labsrepo.ProxyRecord) (labsrepo.ProxyRecord, error) {
	endpoint, user, err := parseProxyURL(in.ProxyURL)
	if err != nil || (user != nil && in.ClearCredentials) || !validProxyMetadata(in, user) {
		return labsrepo.ProxyRecord{}, ErrInvalidProxyItem
	}
	if in.Tags == nil {
		in.Tags = []string{}
	}
	item := labsrepo.ProxyRecord{
		ID: id, Name: in.Name, Scheme: endpoint.scheme, Host: endpoint.host, Port: endpoint.port,
		Enabled: in.Enabled, Tags: in.Tags, Note: in.Note, FallbackGroup: in.FallbackGroup, UpdatedAtMS: s.now().UnixMilli(),
	}
	if old != nil && old.CredentialEnvelope != "" && !in.ClearCredentials {
		// Retention requires exactly the same canonical endpoint. Explicit new
		// userinfo is allowed at a new endpoint, but is never copied from old.
		if user == nil && endpoint != endpointOf(*old) {
			return labsrepo.ProxyRecord{}, ErrInvalidProxyItem
		}
		previous, err := s.openCredentials(*old)
		if err != nil {
			return labsrepo.ProxyRecord{}, err
		}
		if !validProxyMetadata(in, previous) {
			return labsrepo.ProxyRecord{}, ErrInvalidProxyItem
		}
		if user == nil {
			item.CredentialEnvelope = old.CredentialEnvelope
		}
	}
	if user != nil {
		if s.protector == nil {
			return labsrepo.ProxyRecord{}, ErrProxyCredentialsUnavailable
		}
		sealed, err := s.protector.ProtectString(credentialPrefix(id) + endpoint.url(user))
		if err != nil || !security.IsValidProtectedEnvelope(sealed) {
			return labsrepo.ProxyRecord{}, ErrProxyCredentialsUnavailable
		}
		item.CredentialEnvelope = sealed
	}
	return item, nil
}

func (s *ProxyDirectory) Resolve(ctx context.Context, id string) (string, error) {
	item, err := s.activeItem(ctx, id)
	if err != nil {
		return "", err
	}
	user, err := s.openCredentials(item)
	if err != nil {
		return "", err
	}
	return endpointOf(item).url(user), nil
}

func (s *ProxyDirectory) activeItem(ctx context.Context, id string) (labsrepo.ProxyRecord, error) {
	record, err := s.repo.Get(ctx)
	if err != nil {
		return labsrepo.ProxyRecord{}, err
	}
	idx := proxyItemIndex(record.Items, id)
	if idx == -1 {
		return labsrepo.ProxyRecord{}, ErrProxyItemNotFound
	}
	item := record.Items[idx]
	if !item.Enabled {
		return labsrepo.ProxyRecord{}, ErrProxyItemDisabled
	}
	if !endpointOf(item).valid() {
		return labsrepo.ProxyRecord{}, errors.New("invalid stored proxy endpoint")
	}
	return item, nil
}

func proxyItemIndex(items []labsrepo.ProxyRecord, id string) int {
	for i := range items {
		if items[i].ID == id {
			return i
		}
	}
	return -1
}

func proxyDirectoryView(record labsrepo.ProxyDirectoryRecord, err error) (ProxyDirectoryView, error) {
	if err != nil {
		return ProxyDirectoryView{}, err
	}
	view := ProxyDirectoryView{Revision: record.Revision, Items: make([]ProxyItem, 0, len(record.Items))}
	for _, item := range record.Items {
		endpoint := endpointOf(item)
		if !endpoint.valid() || !validProxyMetadata(ProxyItemInput{
			Name: item.Name, Tags: item.Tags, Note: item.Note, FallbackGroup: item.FallbackGroup,
		}, nil) {
			return ProxyDirectoryView{}, errors.New("invalid stored proxy directory item")
		}
		tags := item.Tags
		if tags == nil {
			tags = []string{}
		}
		hasCredentials := item.CredentialEnvelope != ""
		view.Items = append(view.Items, ProxyItem{
			ID: item.ID, Name: item.Name, DisplayURL: endpoint.url(nil), Scheme: item.Scheme, Host: item.Host, Port: item.Port,
			HasCredentials: hasCredentials, GlobalCompatible: !hasCredentials, Enabled: item.Enabled,
			Tags: tags, Note: item.Note, FallbackGroup: item.FallbackGroup, UpdatedAtMS: item.UpdatedAtMS,
		})
	}
	return view, nil
}
