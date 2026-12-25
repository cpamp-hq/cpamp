package labs

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"math"
	"time"
	"unicode/utf8"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/security"
)

const (
	ProxyDirectoryKey      = "labs.proxy_directory.v1"
	proxyDirectorySchema   = 1
	MaxProxyDirectoryItems = 200
	maxProxyDirectoryBytes = 2 << 20
	maxProxyEnvelopeBytes  = 3072
)

var errProxyDirectoryStorage = errors.New("proxy directory storage unavailable")

// ProxyRecord is the storage representation only. Never serialize it in an API response.
type ProxyRecord struct {
	ID                 string   `json:"id"`
	Name               string   `json:"name"`
	Scheme             string   `json:"scheme"`
	Host               string   `json:"host"`
	Port               uint16   `json:"port"`
	CredentialEnvelope string   `json:"credential_envelope,omitempty"`
	Enabled            bool     `json:"enabled"`
	Tags               []string `json:"tags"`
	Note               string   `json:"note"`
	FallbackGroup      string   `json:"fallback_group"`
	UpdatedAtMS        int64    `json:"updated_at_ms"`
}

// ProxyDirectory persists its own bounded collection under a single settings key.
type ProxyDirectory struct {
	db  *sql.DB
	now func() time.Time
}

func NewProxyDirectory(db *sql.DB) *ProxyDirectory {
	return &ProxyDirectory{db: db, now: time.Now}
}

type ProxyDirectoryRecord struct {
	SchemaVersion int           `json:"schema_version"`
	Revision      uint64        `json:"revision"`
	Items         []ProxyRecord `json:"items"`
}

func ValidProxyItemID(id string) bool {
	if len(id) != 32 {
		return false
	}
	for i := range len(id) {
		if c := id[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func (r *ProxyDirectory) Get(ctx context.Context) (ProxyDirectoryRecord, error) {
	record, _, err := r.load(ctx)
	return record, err
}

func (r *ProxyDirectory) load(ctx context.Context) (ProxyDirectoryRecord, []byte, error) {
	if r == nil || r.db == nil {
		return ProxyDirectoryRecord{}, nil, errProxyDirectoryStorage
	}
	var raw []byte
	err := r.db.QueryRowContext(ctx, `select case when length(cast(value as blob)) <= ? then value end from settings where key = ?`, maxProxyDirectoryBytes, ProxyDirectoryKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return ProxyDirectoryRecord{SchemaVersion: proxyDirectorySchema, Items: []ProxyRecord{}}, nil, nil
	}
	if err != nil {
		return ProxyDirectoryRecord{}, nil, errProxyDirectoryStorage
	}
	record, err := decodeProxyDirectory(raw)
	return record, raw, err
}

func decodeProxyDirectory(raw []byte) (ProxyDirectoryRecord, error) {
	var record ProxyDirectoryRecord
	if len(raw) == 0 || len(raw) > maxProxyDirectoryBytes || !utf8.Valid(raw) {
		return record, errProxyDirectoryStorage
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&record) != nil || !errors.Is(decoder.Decode(new(any)), io.EOF) ||
		record.SchemaVersion != proxyDirectorySchema || record.Revision == 0 || !validProxyItems(record.Items, false) {
		return ProxyDirectoryRecord{}, errProxyDirectoryStorage
	}
	return record, nil
}

func validProxyItems(items []ProxyRecord, writing bool) bool {
	if items == nil || len(items) > MaxProxyDirectoryItems {
		return false
	}
	seen := make(map[string]struct{}, len(items))
	for _, item := range items {
		if !ValidProxyItemID(item.ID) || item.UpdatedAtMS < 0 || len(item.CredentialEnvelope) > maxProxyEnvelopeBytes {
			return false
		}
		// On read keep unusable credentials opaque so an explicit clear or delete
		// can recover the entry. Never persist a non-envelope credential value.
		if writing && item.CredentialEnvelope != "" && !security.IsValidProtectedEnvelope(item.CredentialEnvelope) {
			return false
		}
		if _, dup := seen[item.ID]; dup {
			return false
		}
		seen[item.ID] = struct{}{}
	}
	return true
}

// Update checks the claimed revision, then atomically compares the original
// settings value when writing. A single guarded statement avoids upgrading a
// SQLite read transaction to a writer and works across repository instances.
func (r *ProxyDirectory) Update(ctx context.Context, expected uint64, mutate func([]ProxyRecord) ([]ProxyRecord, error)) (ProxyDirectoryRecord, error) {
	current, raw, err := r.load(ctx)
	if err != nil {
		return ProxyDirectoryRecord{}, err
	}
	if current.Revision != expected {
		return ProxyDirectoryRecord{}, proxyRevisionConflict(expected, current.Revision)
	}
	if expected == math.MaxUint64 {
		return ProxyDirectoryRecord{}, ErrRevisionOverflow
	}
	items, err := mutate(current.Items)
	if err != nil {
		return ProxyDirectoryRecord{}, err
	}
	if !validProxyItems(items, true) {
		return ProxyDirectoryRecord{}, errProxyDirectoryStorage
	}
	next := ProxyDirectoryRecord{SchemaVersion: proxyDirectorySchema, Revision: expected + 1, Items: items}
	encoded, err := json.Marshal(next)
	if err != nil || len(encoded) > maxProxyDirectoryBytes {
		return ProxyDirectoryRecord{}, errProxyDirectoryStorage
	}
	var result sql.Result
	if raw == nil {
		result, err = r.db.ExecContext(ctx, `insert into settings(key, value, updated_at_ms) values(?, ?, ?) on conflict(key) do nothing`, ProxyDirectoryKey, string(encoded), r.now().UnixMilli())
	} else {
		result, err = r.db.ExecContext(ctx, `update settings set value = ?, updated_at_ms = ? where key = ? and value = ?`, string(encoded), r.now().UnixMilli(), ProxyDirectoryKey, string(raw))
	}
	if err != nil {
		return ProxyDirectoryRecord{}, errProxyDirectoryStorage
	}
	count, err := result.RowsAffected()
	if err != nil {
		return ProxyDirectoryRecord{}, errProxyDirectoryStorage
	}
	if count != 1 {
		latest, _, err := r.load(ctx)
		if err != nil {
			return ProxyDirectoryRecord{}, err
		}
		return ProxyDirectoryRecord{}, proxyRevisionConflict(expected, latest.Revision)
	}
	return next, nil
}

func proxyRevisionConflict(expected, actual uint64) error {
	return &RevisionConflictError{FeatureID: "proxy_directory", Expected: expected, Actual: actual}
}
