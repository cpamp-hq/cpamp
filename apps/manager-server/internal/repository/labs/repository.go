package labs

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// CurrentSchemaVersion is the persisted JSON record schema version for
	// labs.feature.<id>.v1 rows stored in the Manager SQLite settings table.
	CurrentSchemaVersion = 1

	// MaxConfigDepth caps JSON nesting inside feature config so valid configs
	// always leave generous headroom for both SQLite record envelopes and
	// Public API list/detail response wrappers.
	MaxConfigDepth = 64

	settingKeyPrefix = "labs.feature."
	settingKeySuffix = ".v1"
	maxFeatureIDLen  = 64
)

var (
	ErrInvalidFeatureID = errors.New("invalid lab feature id")
	ErrInvalidConfig    = errors.New("lab feature config must be a JSON object")
	ErrRevisionConflict = errors.New("lab feature revision conflict")
	ErrCorruptRecord    = errors.New("corrupt lab feature record")
	ErrRevisionOverflow = errors.New("lab feature revision overflow")
)

// RevisionConflictError reports a compare-and-swap revision mismatch.
type RevisionConflictError struct {
	FeatureID string
	Expected  uint64
	Actual    uint64
}

func (e *RevisionConflictError) Error() string {
	if e == nil {
		return ErrRevisionConflict.Error()
	}
	return fmt.Sprintf("lab feature %q revision conflict: expected %d, actual %d", e.FeatureID, e.Expected, e.Actual)
}

func (e *RevisionConflictError) Unwrap() error {
	return ErrRevisionConflict
}

// Record is the persisted per-feature state stored under labs.feature.<id>.v1.
type Record struct {
	SchemaVersion int             `json:"schema_version"`
	Revision      uint64          `json:"revision"`
	Enabled       bool            `json:"enabled"`
	Config        json.RawMessage `json:"config"`
	UpdatedAtMS   int64           `json:"updated_at_ms"`
}

// DefaultRecord returns the default unwritten state for a feature.
func DefaultRecord() Record {
	return Record{
		SchemaVersion: CurrentSchemaVersion,
		Revision:      0,
		Enabled:       false,
		Config:        json.RawMessage("{}"),
		UpdatedAtMS:   0,
	}
}

// ValidFeatureID reports whether id is a canonical compile-time feature slug.
// Allowed format: lowercase ASCII letters/digits, optional internal '-' or '_',
// starting with a letter or digit, up to 64 bytes.
func ValidFeatureID(id string) bool {
	if len(id) == 0 || len(id) > maxFeatureIDLen {
		return false
	}
	for i := range len(id) {
		c := id[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if i == 0 {
			if !isAlphaNum {
				return false
			}
			continue
		}
		if !isAlphaNum && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

// SettingKey returns the isolated settings table key for feature id.
func SettingKey(id string) (string, error) {
	if !ValidFeatureID(id) {
		return "", fmt.Errorf("%w: %q", ErrInvalidFeatureID, id)
	}
	return settingKeyPrefix + id + settingKeySuffix, nil
}

// NormalizeConfigJSON validates that raw is a valid UTF-8 JSON object within
// MaxConfigDepth without trailing tokens and returns a compact copy of its bytes
// without HTML-escaping characters.
func NormalizeConfigJSON(raw json.RawMessage) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || !utf8.Valid(trimmed) {
		return nil, ErrInvalidConfig
	}
	if trimmed[0] != '{' {
		return nil, ErrInvalidConfig
	}
	if err := validateJSONObjectDepth(trimmed, MaxConfigDepth); err != nil {
		return nil, ErrInvalidConfig
	}
	var compacted bytes.Buffer
	if err := json.Compact(&compacted, trimmed); err != nil {
		return nil, ErrInvalidConfig
	}
	return json.RawMessage(compacted.Bytes()), nil
}

func validateJSONObjectDepth(raw []byte, maxDepth int) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return ErrInvalidConfig
	}
	if err := walkJSONContainer(dec, '{', 1, maxDepth); err != nil {
		return err
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return ErrInvalidConfig
	}
	return nil
}

func walkJSONContainer(dec *json.Decoder, openDelim rune, depth, maxDepth int) error {
	if depth > maxDepth {
		return ErrInvalidConfig
	}
	closeDelim := '}'
	if openDelim == '[' {
		closeDelim = ']'
	}
	for dec.More() {
		if openDelim == '{' {
			keyTok, err := dec.Token()
			if err != nil {
				return err
			}
			if _, ok := keyTok.(string); !ok {
				return ErrInvalidConfig
			}
		}
		valTok, err := dec.Token()
		if err != nil {
			return err
		}
		if d, ok := valTok.(json.Delim); ok {
			switch d {
			case '{', '[':
				if err := walkJSONContainer(dec, rune(d), depth+1, maxDepth); err != nil {
					return err
				}
			default:
				return ErrInvalidConfig
			}
		}
	}
	endTok, err := dec.Token()
	if err != nil || endTok != json.Delim(closeDelim) {
		return ErrInvalidConfig
	}
	return nil
}

// Repository persists Labs feature flags and configs using narrow CAS writes.
type Repository interface {
	Get(ctx context.Context, id string) (Record, bool, error)
	ListByIDs(ctx context.Context, ids []string) (map[string]Record, error)
	SetEnabled(ctx context.Context, id string, enabled bool, expectedRevision uint64, defaultConfig ...json.RawMessage) (Record, error)
	SetConfig(ctx context.Context, id string, config json.RawMessage, expectedRevision uint64) (Record, error)
}

type sqliteRepository struct {
	db  *sql.DB
	now func() time.Time
}

// New constructs a SQLite-backed Labs repository sharing the existing settings table.
func New(db *sql.DB) Repository {
	return &sqliteRepository{
		db:  db,
		now: time.Now,
	}
}

func (r *sqliteRepository) Get(ctx context.Context, id string) (Record, bool, error) {
	if r == nil || r.db == nil {
		return DefaultRecord(), false, errors.New("labs repository database is unavailable")
	}
	key, err := SettingKey(id)
	if err != nil {
		return DefaultRecord(), false, err
	}
	var raw string
	err = r.db.QueryRowContext(ctx, `select value from settings where key = ?`, key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return DefaultRecord(), false, nil
	}
	if err != nil {
		return DefaultRecord(), false, err
	}
	rec, _, err := parseStoredRecord([]byte(raw))
	if err != nil {
		return DefaultRecord(), false, fmt.Errorf("%w: %s: %v", ErrCorruptRecord, key, err)
	}
	return rec, true, nil
}

func (r *sqliteRepository) ListByIDs(ctx context.Context, ids []string) (map[string]Record, error) {
	result := make(map[string]Record, len(ids))
	if len(ids) == 0 {
		return result, nil
	}
	if r == nil || r.db == nil {
		return nil, errors.New("labs repository database is unavailable")
	}
	keyToID := make(map[string]string, len(ids))
	placeholders := make([]string, 0, len(ids))
	args := make([]any, 0, len(ids))
	for _, id := range ids {
		key, err := SettingKey(id)
		if err != nil {
			return nil, err
		}
		if _, dup := keyToID[key]; dup {
			continue
		}
		keyToID[key] = id
		placeholders = append(placeholders, "?")
		args = append(args, key)
	}
	query := `select key, value from settings where key in (` + strings.Join(placeholders, ",") + `)`
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var key, raw string
		if err := rows.Scan(&key, &raw); err != nil {
			return nil, err
		}
		id, ok := keyToID[key]
		if !ok {
			continue
		}
		rec, _, err := parseStoredRecord([]byte(raw))
		if err != nil {
			return nil, fmt.Errorf("%w: %s: %v", ErrCorruptRecord, key, err)
		}
		result[id] = rec
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

func (r *sqliteRepository) SetEnabled(
	ctx context.Context,
	id string,
	enabled bool,
	expectedRevision uint64,
	defaultConfig ...json.RawMessage,
) (Record, error) {
	if r == nil || r.db == nil {
		return Record{}, errors.New("labs repository database is unavailable")
	}
	key, err := SettingKey(id)
	if err != nil {
		return Record{}, err
	}
	var initialCfg json.RawMessage
	if len(defaultConfig) > 0 && len(bytes.TrimSpace(defaultConfig[0])) > 0 {
		normalized, normErr := NormalizeConfigJSON(defaultConfig[0])
		if normErr != nil {
			return Record{}, normErr
		}
		initialCfg = normalized
	} else {
		initialCfg = json.RawMessage("{}")
	}

	return r.updateCAS(ctx, id, key, expectedRevision, func(current Record, found bool, members *orderedMembers) (Record, error) {
		next := current
		next.SchemaVersion = CurrentSchemaVersion
		next.Enabled = enabled
		if !found {
			next.Config = cloneRaw(initialCfg)
			members.set("config", cloneRaw(initialCfg))
		}
		// When the row already exists, members["config"] and next.Config are
		// untouched so existing and unknown config bytes survive verbatim.
		return next, nil
	})
}

func (r *sqliteRepository) SetConfig(
	ctx context.Context,
	id string,
	config json.RawMessage,
	expectedRevision uint64,
) (Record, error) {
	if r == nil || r.db == nil {
		return Record{}, errors.New("labs repository database is unavailable")
	}
	key, err := SettingKey(id)
	if err != nil {
		return Record{}, err
	}
	normalized, err := NormalizeConfigJSON(config)
	if err != nil {
		return Record{}, err
	}

	return r.updateCAS(ctx, id, key, expectedRevision, func(current Record, _ bool, members *orderedMembers) (Record, error) {
		next := current
		next.SchemaVersion = CurrentSchemaVersion
		next.Config = cloneRaw(normalized)
		members.set("config", cloneRaw(normalized))
		return next, nil
	})
}

func (r *sqliteRepository) updateCAS(
	ctx context.Context,
	id string,
	key string,
	expectedRevision uint64,
	mutate func(current Record, found bool, members *orderedMembers) (Record, error),
) (Record, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return Record{}, err
	}
	defer func() { _ = tx.Rollback() }()

	var raw string
	var current Record
	var members orderedMembers
	found := false

	err = tx.QueryRowContext(ctx, `select value from settings where key = ?`, key).Scan(&raw)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		current = DefaultRecord()
	case err != nil:
		return Record{}, err
	default:
		found = true
		parsed, parsedMembers, parseErr := parseStoredRecord([]byte(raw))
		if parseErr != nil {
			return Record{}, fmt.Errorf("%w: %s: %v", ErrCorruptRecord, key, parseErr)
		}
		current = parsed
		members = parsedMembers
	}

	if current.Revision != expectedRevision {
		return Record{}, &RevisionConflictError{
			FeatureID: id,
			Expected:  expectedRevision,
			Actual:    current.Revision,
		}
	}
	if current.Revision == math.MaxUint64 {
		return Record{}, ErrRevisionOverflow
	}

	next, err := mutate(current, found, &members)
	if err != nil {
		return Record{}, err
	}

	next.SchemaVersion = CurrentSchemaVersion
	next.Revision = current.Revision + 1

	nowFn := r.now
	if nowFn == nil {
		nowFn = time.Now
	}
	updatedAtMS := nowFn().UnixMilli()
	if found && updatedAtMS <= current.UpdatedAtMS {
		if current.UpdatedAtMS == math.MaxInt64 {
			return Record{}, errors.New("lab feature timestamp overflow")
		}
		updatedAtMS = current.UpdatedAtMS + 1
	}
	next.UpdatedAtMS = updatedAtMS

	encoded, err := encodeRecordPreservingUnknownFields(&members, next)
	if err != nil {
		return Record{}, err
	}

	// Pre-commit readback verification using the exact same parser used on Get
	// guarantees a committed row can never become unreadable as ErrCorruptRecord.
	verified, _, verifyErr := parseStoredRecord(encoded)
	if verifyErr != nil {
		return Record{}, fmt.Errorf("lab feature record pre-commit verification failed: %w", verifyErr)
	}

	if !found {
		res, execErr := tx.ExecContext(
			ctx,
			`insert into settings(key, value, updated_at_ms) values(?, ?, ?) on conflict(key) do nothing`,
			key,
			string(encoded),
			next.UpdatedAtMS,
		)
		if execErr != nil {
			return Record{}, execErr
		}
		affected, affErr := res.RowsAffected()
		if affErr != nil {
			return Record{}, affErr
		}
		if affected != 1 {
			return Record{}, r.classifyCASNoEffect(ctx, tx, id, key, expectedRevision)
		}
	} else {
		res, execErr := tx.ExecContext(
			ctx,
			`update settings set value = ?, updated_at_ms = ? where key = ? and value = ?`,
			string(encoded),
			next.UpdatedAtMS,
			key,
			raw,
		)
		if execErr != nil {
			return Record{}, execErr
		}
		affected, affErr := res.RowsAffected()
		if affErr != nil {
			return Record{}, affErr
		}
		if affected != 1 {
			return Record{}, r.classifyCASNoEffect(ctx, tx, id, key, expectedRevision)
		}
	}

	if err := tx.Commit(); err != nil {
		return Record{}, err
	}
	return verified, nil
}

func (r *sqliteRepository) classifyCASNoEffect(
	ctx context.Context,
	tx *sql.Tx,
	id string,
	key string,
	expectedRevision uint64,
) error {
	var latestRaw string
	scanErr := tx.QueryRowContext(ctx, `select value from settings where key = ?`, key).Scan(&latestRaw)
	if errors.Is(scanErr, sql.ErrNoRows) {
		if expectedRevision != 0 {
			return &RevisionConflictError{
				FeatureID: id,
				Expected:  expectedRevision,
				Actual:    0,
			}
		}
		return errors.New("labs cas write did not apply")
	}
	if scanErr != nil {
		return scanErr
	}
	latest, _, parseErr := parseStoredRecord([]byte(latestRaw))
	if parseErr != nil {
		return fmt.Errorf("%w: %s: %v", ErrCorruptRecord, key, parseErr)
	}
	if latest.Revision != expectedRevision {
		return &RevisionConflictError{
			FeatureID: id,
			Expected:  expectedRevision,
			Actual:    latest.Revision,
		}
	}
	return errors.New("labs cas write did not apply")
}

type rawMember struct {
	key string
	val json.RawMessage
}

type orderedMembers struct {
	items []rawMember
}

func (m *orderedMembers) set(key string, val json.RawMessage) {
	for i := range m.items {
		if m.items[i].key == key {
			m.items[i].val = val
			return
		}
	}
	m.items = append(m.items, rawMember{key: key, val: val})
}

func (m *orderedMembers) get(key string) (json.RawMessage, bool) {
	for i := range m.items {
		if m.items[i].key == key {
			return m.items[i].val, true
		}
	}
	return nil, false
}

func parseStoredRecord(raw []byte) (Record, orderedMembers, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' || !utf8.Valid(trimmed) {
		return Record{}, orderedMembers{}, errors.New("stored value is not a JSON object")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return Record{}, orderedMembers{}, errors.New("stored value is not a JSON object")
	}

	var members orderedMembers
	seen := make(map[string]struct{}, 8)
	for dec.More() {
		keyTok, keyErr := dec.Token()
		key, ok := keyTok.(string)
		if keyErr != nil || !ok {
			return Record{}, orderedMembers{}, errors.New("invalid JSON object key")
		}
		if _, dup := seen[key]; dup {
			return Record{}, orderedMembers{}, fmt.Errorf("duplicate top-level key %q", key)
		}
		seen[key] = struct{}{}
		var val json.RawMessage
		if decErr := dec.Decode(&val); decErr != nil {
			return Record{}, orderedMembers{}, decErr
		}
		members.items = append(members.items, rawMember{key: key, val: cloneRaw(val)})
	}
	endTok, endErr := dec.Token()
	if endErr != nil || endTok != json.Delim('}') {
		return Record{}, orderedMembers{}, errors.New("unterminated JSON object")
	}
	if trailErr := dec.Decode(new(any)); !errors.Is(trailErr, io.EOF) {
		return Record{}, orderedMembers{}, errors.New("trailing data after JSON object")
	}

	var schemaVersion int
	svRaw, ok := members.get("schema_version")
	if !ok || isJSONNull(svRaw) || json.Unmarshal(svRaw, &schemaVersion) != nil || schemaVersion != CurrentSchemaVersion {
		return Record{}, orderedMembers{}, fmt.Errorf("unsupported schema_version")
	}

	var revision uint64
	revRaw, ok := members.get("revision")
	if !ok || isJSONNull(revRaw) || json.Unmarshal(revRaw, &revision) != nil {
		return Record{}, orderedMembers{}, errors.New("missing or invalid revision")
	}

	var enabled bool
	enRaw, ok := members.get("enabled")
	if !ok || isJSONNull(enRaw) || json.Unmarshal(enRaw, &enabled) != nil {
		return Record{}, orderedMembers{}, errors.New("missing or invalid enabled")
	}

	var updatedAtMS int64
	tsRaw, ok := members.get("updated_at_ms")
	if !ok || isJSONNull(tsRaw) || json.Unmarshal(tsRaw, &updatedAtMS) != nil {
		return Record{}, orderedMembers{}, errors.New("missing or invalid updated_at_ms")
	}

	cfgRaw, ok := members.get("config")
	if !ok {
		return Record{}, orderedMembers{}, errors.New("missing config")
	}
	if err := validateJSONObjectDepth(bytes.TrimSpace(cfgRaw), MaxConfigDepth); err != nil {
		return Record{}, orderedMembers{}, errors.New("invalid config object")
	}

	return Record{
		SchemaVersion: schemaVersion,
		Revision:      revision,
		Enabled:       enabled,
		Config:        cloneRaw(cfgRaw),
		UpdatedAtMS:   updatedAtMS,
	}, members, nil
}

// encodeRecordPreservingUnknownFields writes the JSON object directly so
// untouched raw values (config during SetEnabled and unknown top-level members)
// are emitted byte-for-byte without compaction or HTML-escaping.
func encodeRecordPreservingUnknownFields(members *orderedMembers, rec Record) ([]byte, error) {
	outMembers := orderedMembers{items: make([]rawMember, len(members.items))}
	for i, item := range members.items {
		outMembers.items[i] = rawMember{key: item.key, val: cloneRaw(item.val)}
	}

	outMembers.set("schema_version", json.RawMessage(strconv.Itoa(rec.SchemaVersion)))
	outMembers.set("revision", json.RawMessage(strconv.FormatUint(rec.Revision, 10)))
	outMembers.set("enabled", json.RawMessage(strconv.FormatBool(rec.Enabled)))
	if existingCfg, ok := outMembers.get("config"); !ok || len(bytes.TrimSpace(existingCfg)) == 0 {
		outMembers.set("config", json.RawMessage("{}"))
	}
	outMembers.set("updated_at_ms", json.RawMessage(strconv.FormatInt(rec.UpdatedAtMS, 10)))

	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, item := range outMembers.items {
		if i > 0 {
			buf.WriteByte(',')
		}
		keyBytes, err := marshalJSONStringNoEscapeHTML(item.key)
		if err != nil {
			return nil, err
		}
		buf.Write(keyBytes)
		buf.WriteByte(':')
		buf.Write(item.val)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

func marshalJSONStringNoEscapeHTML(s string) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

func cloneRaw(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	cp := make([]byte, len(raw))
	copy(cp, raw)
	return json.RawMessage(cp)
}

func isJSONNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}
