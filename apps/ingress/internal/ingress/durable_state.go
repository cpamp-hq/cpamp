package ingress

import (
	"bytes"
	"cmp"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

const (
	durableQuotaStateSchemaVersion = 1
	durablePolicyMetaSchemaVersion = 1
	durableQuotaStateFileName      = "quota-state.json"
	durablePolicyMetaFileName      = "policy-meta.json"
	durableQuotaLockFileName       = "quota-state.lock"
	maxDurableQuotaStateBytes      = 16 << 20
	maxDurablePolicyMetaBytes      = 64 << 10
)

type durablePolicyMetaFile struct {
	SchemaVersion       int    `json:"schemaVersion"`
	InstallationID      string `json:"installationId"`
	Generation          string `json:"generation,omitempty"`
	RestoreEpoch        uint64 `json:"restoreEpoch"`
	LastAppliedRevision int64  `json:"lastAppliedRevision"`
	UpdatedAtMs         int64  `json:"updatedAtMs"`
}

type durableQuotaStateFile struct {
	SchemaVersion       int                         `json:"schemaVersion"`
	InstallationID      string                      `json:"installationId"`
	Generation          string                      `json:"generation,omitempty"`
	RestoreEpoch        uint64                      `json:"restoreEpoch"`
	LastAppliedRevision int64                       `json:"lastAppliedRevision"`
	UpdatedAtMs         int64                       `json:"updatedAtMs"`
	Entries             []durableQuotaCounterRecord `json:"entries"`
}

type durableQuotaCounterRecord struct {
	KeyID         string  `json:"keyId"`
	PolicyID      string  `json:"policyId"`
	RuleID        string  `json:"ruleId"`
	Kind          string  `json:"kind"`
	WindowStartMs int64   `json:"windowStartMs,omitempty"`
	WindowEndMs   int64   `json:"windowEndMs,omitempty"`
	Count         int64   `json:"count,omitempty"`
	DurationMs    int64   `json:"durationMs,omitempty"`
	Timestamps    []int64 `json:"timestamps,omitempty"`
}

type durableQuotaCounter struct {
	kind          string
	windowStartMs int64
	windowEndMs   int64
	count         int64
	durationMs    int64
	timestamps    []int64
}

type durableQuotaState struct {
	mu       sync.Mutex
	dir      string
	lockFile *os.File
	closed   bool

	metaFailed  bool
	metaUsable  bool
	initFailed  bool
	initErr     string
	rollbackErr string
	lastErr     string

	hasDurableMeta      bool
	metaPersisted       bool
	installationID      string
	generation          string
	restoreEpoch        uint64
	lastAppliedRevision int64
	updatedAtMs         int64
	entries             map[quotaCounterKey]*durableQuotaCounter
}

func openDurableQuotaState(dir string, nowMs int64) *durableQuotaState {
	cleanDir := filepath.Clean(strings.TrimSpace(dir))
	d := &durableQuotaState{
		dir:     cleanDir,
		entries: make(map[quotaCounterKey]*durableQuotaCounter),
	}
	if err := d.initLocked(nowMs); err != nil {
		d.initFailed = true
		d.initErr = err.Error()
		d.lastErr = err.Error()
	}
	d.metaUsable = d.lockFile != nil && !d.metaFailed
	return d
}

func (d *durableQuotaState) stateFilePath() string {
	return filepath.Join(d.dir, durableQuotaStateFileName)
}

func (d *durableQuotaState) metaFilePath() string {
	return filepath.Join(d.dir, durablePolicyMetaFileName)
}

func (d *durableQuotaState) lockFilePath() string {
	return filepath.Join(d.dir, durableQuotaLockFileName)
}

func (d *durableQuotaState) Close() error {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil
	}
	d.closed = true
	d.metaUsable = false
	f := d.lockFile
	d.lockFile = nil
	return releaseExclusiveLock(f)
}

func (d *durableQuotaState) latchRollbackError(err error) {
	if d == nil || err == nil {
		return
	}
	d.mu.Lock()
	d.rollbackErr = err.Error()
	d.mu.Unlock()
}

func (d *durableQuotaState) needsScopeOrEpochTransition(snap PolicySnapshot) bool {
	if d == nil {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed || (d.initFailed && !d.metaUsable) {
		return false
	}
	if !d.hasDurableMeta || d.installationID == "" {
		return true
	}
	if d.installationID != snap.InstallationID || d.generation != snap.Generation {
		return true
	}
	return snap.RestoreEpoch > d.restoreEpoch
}

func (d *durableQuotaState) matchesScopeAndEpochLocked(installationID, generation string, restoreEpoch uint64) bool {
	return d != nil &&
		d.hasDurableMeta &&
		d.installationID == installationID &&
		d.generation == generation &&
		d.restoreEpoch == restoreEpoch
}
func (d *durableQuotaState) initLocked(nowMs int64) error {
	if d.dir == "" || d.dir == "." {
		d.metaFailed = true
		return errors.New("durable state directory path is empty")
	}
	info, err := os.Lstat(d.dir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			d.metaFailed = true
			return fmt.Errorf("inspect durable state directory %q: %w", d.dir, err)
		}
		if mkErr := os.MkdirAll(d.dir, 0o700); mkErr != nil {
			d.metaFailed = true
			return fmt.Errorf("create durable state directory %q: %w", d.dir, mkErr)
		}
		if chErr := os.Chmod(d.dir, 0o700); chErr != nil {
			d.metaFailed = true
			return fmt.Errorf("chmod durable state directory %q: %w", d.dir, chErr)
		}
	} else {
		if info.Mode()&os.ModeSymlink != 0 {
			d.metaFailed = true
			return fmt.Errorf("durable state directory %q must not be a symlink", d.dir)
		}
		if !info.IsDir() {
			d.metaFailed = true
			return fmt.Errorf("durable state path %q is not a directory", d.dir)
		}
	}
	if err := verifyDirNoFollow(d.dir); err != nil {
		d.metaFailed = true
		return err
	}

	lockFile, err := acquireExclusiveLockNoFollow(d.lockFilePath())
	if err != nil {
		d.metaFailed = true
		return err
	}
	d.lockFile = lockFile

	metaPath := d.metaFilePath()
	var parsedMeta durablePolicyMetaFile
	metaExists := false
	var metaErr error
	mf, err := openFileNoFollowRead(metaPath)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			metaExists = true
			metaErr = fmt.Errorf("open durable policy metadata %q: %w", metaPath, err)
		}
	} else {
		metaExists = true
		rawMeta, rErr := io.ReadAll(io.LimitReader(mf, maxDurablePolicyMetaBytes+1))
		_ = mf.Close()
		switch {
		case rErr != nil:
			metaErr = fmt.Errorf("read durable policy metadata %q: %w", metaPath, rErr)
		case len(rawMeta) > maxDurablePolicyMetaBytes:
			metaErr = fmt.Errorf("durable policy metadata %q exceeds maximum size %d bytes", metaPath, maxDurablePolicyMetaBytes)
		default:
			decodedMeta, dErr := decodeDurablePolicyMetaFile(rawMeta)
			if dErr != nil {
				metaErr = fmt.Errorf("parse durable policy metadata %q: %w", metaPath, dErr)
			} else {
				parsedMeta = decodedMeta
				d.hasDurableMeta = true
				d.metaPersisted = true
				d.installationID = decodedMeta.InstallationID
				d.generation = decodedMeta.Generation
				d.restoreEpoch = decodedMeta.RestoreEpoch
				d.lastAppliedRevision = decodedMeta.LastAppliedRevision
				d.updatedAtMs = decodedMeta.UpdatedAtMs
			}
		}
	}
	if metaErr != nil {
		d.metaFailed = true
	}

	statePath := d.stateFilePath()
	f, err := openFileNoFollowRead(statePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if metaErr != nil {
				return metaErr
			}
			if metaExists {
				return fmt.Errorf("durable quota state %q is missing while %q exists", statePath, metaPath)
			}
			return nil
		}
		return fmt.Errorf("open durable quota state %q: %w", statePath, err)
	}
	defer f.Close()

	raw, err := io.ReadAll(io.LimitReader(f, maxDurableQuotaStateBytes+1))
	if err != nil {
		return fmt.Errorf("read durable quota state %q: %w", statePath, err)
	}
	if len(raw) > maxDurableQuotaStateBytes {
		return fmt.Errorf("durable quota state %q exceeds maximum size %d bytes", statePath, maxDurableQuotaStateBytes)
	}
	parsed, err := decodeDurableQuotaStateFile(raw)
	if err != nil {
		return fmt.Errorf("parse durable quota state %q: %w", statePath, err)
	}

	stateInst := strings.TrimSpace(parsed.InstallationID)
	stateGen := strings.TrimSpace(parsed.Generation)
	if metaErr != nil {
		if !d.hasDurableMeta && stateInst != "" {
			d.hasDurableMeta = true
			d.installationID = stateInst
			d.generation = stateGen
			d.restoreEpoch = parsed.RestoreEpoch
			d.lastAppliedRevision = parsed.LastAppliedRevision
			d.updatedAtMs = parsed.UpdatedAtMs
		}
		return metaErr
	}
	if metaExists {
		if parsedMeta.InstallationID != stateInst || parsedMeta.Generation != stateGen || parsedMeta.RestoreEpoch != parsed.RestoreEpoch {
			if parsedMeta.InstallationID == stateInst && parsedMeta.Generation == stateGen && parsed.RestoreEpoch > d.restoreEpoch {
				d.restoreEpoch = parsed.RestoreEpoch
				d.lastAppliedRevision = parsed.LastAppliedRevision
				d.metaPersisted = false
			}
			return fmt.Errorf("durable policy metadata %q and quota state %q scope or epoch mismatch", metaPath, statePath)
		}
		if parsed.LastAppliedRevision > d.lastAppliedRevision {
			d.lastAppliedRevision = parsed.LastAppliedRevision
		}
		if parsed.UpdatedAtMs > d.updatedAtMs {
			d.updatedAtMs = parsed.UpdatedAtMs
		}
	} else {
		d.hasDurableMeta = stateInst != ""
		d.metaPersisted = false
		d.installationID = stateInst
		d.generation = stateGen
		d.restoreEpoch = parsed.RestoreEpoch
		d.lastAppliedRevision = parsed.LastAppliedRevision
		d.updatedAtMs = parsed.UpdatedAtMs
	}

	for _, rec := range parsed.Entries {
		ck := quotaCounterKey{keyID: rec.KeyID, policyID: rec.PolicyID, ruleID: rec.RuleID}
		if rec.Kind == QuotaWindowKindFixed {
			if nowMs > 0 && rec.WindowEndMs <= nowMs {
				continue
			}
			d.entries[ck] = &durableQuotaCounter{
				kind:          QuotaWindowKindFixed,
				windowStartMs: rec.WindowStartMs,
				windowEndMs:   rec.WindowEndMs,
				count:         rec.Count,
			}
			continue
		}
		ts := slices.Clone(rec.Timestamps)
		slices.Sort(ts)
		if nowMs > 0 {
			winStart := nowMs - rec.DurationMs + 1
			ts = pruneRollingTimestampsInPlace(ts, winStart)
			if len(ts) == 0 {
				continue
			}
		}
		d.entries[ck] = &durableQuotaCounter{
			kind:       QuotaWindowKindRolling,
			durationMs: rec.DurationMs,
			timestamps: ts,
		}
	}
	return nil
}

func decodeDurablePolicyMetaFile(raw []byte) (durablePolicyMetaFile, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var parsed durablePolicyMetaFile
	if err := dec.Decode(&parsed); err != nil {
		return durablePolicyMetaFile{}, err
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return durablePolicyMetaFile{}, errors.New("unexpected trailing data")
	}
	if parsed.SchemaVersion != durablePolicyMetaSchemaVersion {
		return durablePolicyMetaFile{}, fmt.Errorf("unsupported schemaVersion %d", parsed.SchemaVersion)
	}
	parsed.InstallationID = strings.TrimSpace(parsed.InstallationID)
	parsed.Generation = strings.TrimSpace(parsed.Generation)
	if parsed.InstallationID == "" {
		return durablePolicyMetaFile{}, errors.New("missing installationId")
	}
	if parsed.LastAppliedRevision < 0 {
		return durablePolicyMetaFile{}, fmt.Errorf("negative lastAppliedRevision %d", parsed.LastAppliedRevision)
	}
	if parsed.UpdatedAtMs < 0 {
		return durablePolicyMetaFile{}, fmt.Errorf("negative updatedAtMs %d", parsed.UpdatedAtMs)
	}
	return parsed, nil
}

func decodeDurableQuotaStateFile(raw []byte) (durableQuotaStateFile, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var parsed durableQuotaStateFile
	if err := dec.Decode(&parsed); err != nil {
		return durableQuotaStateFile{}, err
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return durableQuotaStateFile{}, errors.New("unexpected trailing data")
	}
	if parsed.SchemaVersion != durableQuotaStateSchemaVersion {
		return durableQuotaStateFile{}, fmt.Errorf("unsupported schemaVersion %d", parsed.SchemaVersion)
	}
	if parsed.LastAppliedRevision < 0 {
		return durableQuotaStateFile{}, fmt.Errorf("negative lastAppliedRevision %d", parsed.LastAppliedRevision)
	}
	if parsed.UpdatedAtMs < 0 {
		return durableQuotaStateFile{}, fmt.Errorf("negative updatedAtMs %d", parsed.UpdatedAtMs)
	}
	seen := make(map[quotaCounterKey]struct{}, len(parsed.Entries))
	for i, rec := range parsed.Entries {
		if strings.TrimSpace(rec.KeyID) == "" || rec.KeyID != strings.TrimSpace(rec.KeyID) {
			return durableQuotaStateFile{}, fmt.Errorf("entry[%d] has invalid keyId %q", i, rec.KeyID)
		}
		if strings.TrimSpace(rec.PolicyID) != rec.PolicyID || !isValidPolicyIDField(rec.PolicyID) {
			return durableQuotaStateFile{}, fmt.Errorf("entry[%d] has invalid policyId %q", i, rec.PolicyID)
		}
		if !isValidRuleID(rec.RuleID) {
			return durableQuotaStateFile{}, fmt.Errorf("entry[%d] has invalid ruleId %q", i, rec.RuleID)
		}
		ck := quotaCounterKey{keyID: rec.KeyID, policyID: rec.PolicyID, ruleID: rec.RuleID}
		if _, dup := seen[ck]; dup {
			return durableQuotaStateFile{}, fmt.Errorf("duplicate entry for (%q, %q, %q)", rec.KeyID, rec.PolicyID, rec.RuleID)
		}
		seen[ck] = struct{}{}
		switch rec.Kind {
		case QuotaWindowKindFixed:
			if rec.WindowStartMs <= 0 || rec.WindowEndMs <= rec.WindowStartMs || rec.Count < 0 {
				return durableQuotaStateFile{}, fmt.Errorf("entry[%d] fixed window invalid", i)
			}
			if len(rec.Timestamps) > 0 || rec.DurationMs != 0 {
				return durableQuotaStateFile{}, fmt.Errorf("entry[%d] fixed window has rolling fields", i)
			}
		case QuotaWindowKindRolling:
			if rec.DurationMs <= 0 || rec.DurationMs > MaxQuotaWindowDurationMs {
				return durableQuotaStateFile{}, fmt.Errorf("entry[%d] rolling durationMs %d out of range", i, rec.DurationMs)
			}
			if rec.Count != 0 || rec.WindowStartMs != 0 || rec.WindowEndMs != 0 {
				return durableQuotaStateFile{}, fmt.Errorf("entry[%d] rolling window has fixed fields", i)
			}
			for _, ts := range rec.Timestamps {
				if ts <= 0 {
					return durableQuotaStateFile{}, fmt.Errorf("entry[%d] rolling timestamp %d must be positive", i, ts)
				}
			}
		default:
			return durableQuotaStateFile{}, fmt.Errorf("entry[%d] unknown kind %q", i, rec.Kind)
		}
	}
	return parsed, nil
}

func (d *durableQuotaState) diagnostics() (configured, healthy bool, errStr string, restoreEpoch uint64) {
	if d == nil {
		return false, false, "", 0
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return true, false, "durable quota state is closed", d.restoreEpoch
	}
	if d.initFailed {
		return true, false, d.initErr, d.restoreEpoch
	}
	if d.rollbackErr != "" {
		return true, false, d.rollbackErr, d.restoreEpoch
	}
	if d.lastErr != "" {
		return true, false, d.lastErr, d.restoreEpoch
	}
	return true, true, "", d.restoreEpoch
}

func (d *durableQuotaState) usableLocked() error {
	if d == nil {
		return errors.New("durable quota state is not configured")
	}
	if d.closed {
		return errors.New("durable quota state is closed")
	}
	if d.initFailed {
		return errors.New(d.initErr)
	}
	if d.rollbackErr != "" {
		return errors.New(d.rollbackErr)
	}
	if err := verifyDirNoFollow(d.dir); err != nil {
		d.lastErr = err.Error()
		return err
	}
	if err := verifyRegularFileNotSymlink(d.metaFilePath()); err != nil {
		d.lastErr = err.Error()
		return err
	}
	if err := verifyRegularFileNotSymlink(d.stateFilePath()); err != nil {
		d.lastErr = err.Error()
		return err
	}
	return nil
}

// checkAndSyncSnapshot enforces FC-02 anti-rollback against durable metadata
// and atomically persists epoch transitions or revision advancements.
func (d *durableQuotaState) checkAndSyncSnapshot(snap PolicySnapshot, nowMs int64) (epochReset bool, isRollback bool, err error) {
	if d == nil {
		return false, false, nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return false, false, errors.New("durable quota state is closed")
	}

	sameScope := d.hasDurableMeta &&
		d.installationID != "" &&
		d.installationID == snap.InstallationID &&
		d.generation == snap.Generation

	if sameScope {
		if snap.RestoreEpoch < d.restoreEpoch {
			err := fmt.Errorf(
				"policy snapshot restoreEpoch %d regressed below durable restoreEpoch %d",
				snap.RestoreEpoch, d.restoreEpoch,
			)
			d.rollbackErr = err.Error()
			return false, true, err
		}
		if snap.RestoreEpoch == d.restoreEpoch && snap.Revision < d.lastAppliedRevision {
			err := fmt.Errorf(
				"policy snapshot revision %d regressed below durable revision %d (restoreEpoch=%d)",
				snap.Revision, d.lastAppliedRevision, d.restoreEpoch,
			)
			d.rollbackErr = err.Error()
			return false, true, err
		}
	}

	if d.initFailed {
		if !d.metaUsable {
			// Preserve startup lock/dir/meta failure without overwriting disk.
			// Requests hitting crash_durable rules continue to fail closed with 503.
			return false, false, nil
		}
		if sameScope {
			if snap.RestoreEpoch == d.restoreEpoch && snap.Revision == d.lastAppliedRevision {
				if !d.metaPersisted {
					if err := d.persistMetaOnlyLocked(d.installationID, d.generation, d.restoreEpoch, d.lastAppliedRevision, nowMs); err != nil {
						d.lastErr = err.Error()
						return false, false, fmt.Errorf("persist durable policy metadata: %w", err)
					}
				}
				if d.rollbackErr != "" {
					if err := verifyDirNoFollow(d.dir); err != nil {
						d.lastErr = err.Error()
						return false, false, err
					}
					if err := verifyRegularFileNotSymlink(d.metaFilePath()); err != nil {
						d.lastErr = err.Error()
						return false, false, err
					}
					d.rollbackErr = ""
				}
				return false, false, nil
			}
			prevRestoreEpoch := d.restoreEpoch
			if err := d.persistMetaOnlyLocked(snap.InstallationID, snap.Generation, snap.RestoreEpoch, snap.Revision, nowMs); err != nil {
				d.lastErr = err.Error()
				return false, false, fmt.Errorf("persist durable policy metadata: %w", err)
			}
			d.hasDurableMeta = true
			d.metaPersisted = true
			d.installationID = snap.InstallationID
			d.generation = snap.Generation
			d.restoreEpoch = snap.RestoreEpoch
			d.lastAppliedRevision = snap.Revision
			d.updatedAtMs = nowMs
			d.rollbackErr = ""
			d.lastErr = ""
			return snap.RestoreEpoch > prevRestoreEpoch, false, nil
		}

		scopeChanged := d.hasDurableMeta && d.installationID != ""
		if err := d.persistMetaOnlyLocked(snap.InstallationID, snap.Generation, snap.RestoreEpoch, snap.Revision, nowMs); err != nil {
			d.lastErr = err.Error()
			return false, false, fmt.Errorf("persist initial durable policy metadata: %w", err)
		}
		d.hasDurableMeta = true
		d.metaPersisted = true
		d.installationID = snap.InstallationID
		d.generation = snap.Generation
		d.restoreEpoch = snap.RestoreEpoch
		d.lastAppliedRevision = snap.Revision
		d.updatedAtMs = nowMs
		d.rollbackErr = ""
		d.lastErr = ""
		return scopeChanged, false, nil
	}

	if sameScope {
		if snap.RestoreEpoch > d.restoreEpoch {
			// Explicit restore transition: reset old epoch counters and persist new epoch.
			nextEntries := make(map[quotaCounterKey]*durableQuotaCounter)
			if err := d.persistLocked(snap.InstallationID, snap.Generation, snap.RestoreEpoch, snap.Revision, nowMs, nextEntries, true); err != nil {
				d.lastErr = err.Error()
				return false, false, fmt.Errorf("persist restoreEpoch transition: %w", err)
			}
			d.restoreEpoch = snap.RestoreEpoch
			d.lastAppliedRevision = snap.Revision
			d.updatedAtMs = nowMs
			d.entries = nextEntries
			d.rollbackErr = ""
			d.lastErr = ""
			return true, false, nil
		}
		if snap.Revision == d.lastAppliedRevision {
			if !d.metaPersisted {
				if err := d.persistMetaOnlyLocked(d.installationID, d.generation, d.restoreEpoch, d.lastAppliedRevision, nowMs); err != nil {
					d.lastErr = err.Error()
					return false, false, fmt.Errorf("persist durable policy metadata: %w", err)
				}
			}
			if d.rollbackErr != "" {
				if err := verifyDirNoFollow(d.dir); err != nil {
					d.lastErr = err.Error()
					return false, false, err
				}
				if err := verifyRegularFileNotSymlink(d.metaFilePath()); err != nil {
					d.lastErr = err.Error()
					return false, false, err
				}
				if err := verifyRegularFileNotSymlink(d.stateFilePath()); err != nil {
					d.lastErr = err.Error()
					return false, false, err
				}
				d.rollbackErr = ""
			}
			return false, false, nil
		}
		// Monotonic revision advance within the same epoch: preserve active counters and persist revision.
		pruned := pruneDurableEntriesCopy(d.entries, nowMs)
		if err := d.persistLocked(d.installationID, d.generation, d.restoreEpoch, snap.Revision, nowMs, pruned, true); err != nil {
			d.lastErr = err.Error()
			return false, false, fmt.Errorf("persist durable snapshot revision: %w", err)
		}
		d.lastAppliedRevision = snap.Revision
		d.updatedAtMs = nowMs
		d.entries = pruned
		d.rollbackErr = ""
		d.lastErr = ""
		return false, false, nil
	}

	// First initialization or verified new (installationId, generation) scope.
	scopeChanged := d.hasDurableMeta && d.installationID != ""
	nextEntries := make(map[quotaCounterKey]*durableQuotaCounter)
	if err := d.persistLocked(snap.InstallationID, snap.Generation, snap.RestoreEpoch, snap.Revision, nowMs, nextEntries, true); err != nil {
		d.lastErr = err.Error()
		return false, false, fmt.Errorf("persist initial durable scope: %w", err)
	}
	d.hasDurableMeta = true
	d.installationID = snap.InstallationID
	d.generation = snap.Generation
	d.restoreEpoch = snap.RestoreEpoch
	d.lastAppliedRevision = snap.Revision
	d.updatedAtMs = nowMs
	d.entries = nextEntries
	d.rollbackErr = ""
	d.lastErr = ""
	return scopeChanged, false, nil
}

func activeRollingSlice(ts []int64, windowStartMs int64) []int64 {
	first := 0
	for first < len(ts) && ts[first] < windowStartMs {
		first++
	}
	return ts[first:]
}

func (d *durableQuotaState) evaluateRuleLocked(
	keyID string,
	policyID string,
	cr compiledQuotaRule,
	window ResolvedQuotaWindow,
	nowMs int64,
	policyRevision int64,
) (used int64, violation *quotaViolation) {
	ck := quotaCounterKey{keyID: keyID, policyID: policyID, ruleID: cr.rule.RuleID}
	st := d.entries[ck]
	if cr.rule.Window.Kind == QuotaWindowKindRolling {
		var active []int64
		if st != nil && st.kind == QuotaWindowKindRolling {
			active = activeRollingSlice(st.timestamps, window.StartMs)
		}
		used = int64(len(active))
		if used >= cr.rule.Limit {
			return used, &quotaViolation{
				ruleID:         cr.rule.RuleID,
				policyRevision: policyRevision,
				durability:     cr.rule.Durability,
				limit:          cr.rule.Limit,
				used:           used,
				windowStartMs:  window.StartMs,
				windowEndMs:    window.EndMs,
				retryAfter:     quotaRetryAfterSecondsRolling(active, cr.rule.Limit, cr.rule.Window.DurationMs, nowMs),
			}
		}
		return used, nil
	}

	// Fixed window.
	if st != nil && st.kind == QuotaWindowKindFixed && st.windowStartMs == window.StartMs && st.windowEndMs == window.EndMs {
		used = st.count
	}
	if used >= cr.rule.Limit {
		return used, &quotaViolation{
			ruleID:         cr.rule.RuleID,
			policyRevision: policyRevision,
			durability:     cr.rule.Durability,
			limit:          cr.rule.Limit,
			used:           used,
			windowStartMs:  window.StartMs,
			windowEndMs:    window.EndMs,
			retryAfter:     quotaRetryAfterSecondsFixed(window.EndMs, nowMs),
		}
	}
	return used, nil
}

// commitRulesLocked stages increments for all crash_durable rules in plans,
// atomically writes quota-state.json, and commits the updated map in memory
// only after durable disk persistence succeeds.
func (d *durableQuotaState) commitRulesLocked(keyID, policyID string, plans []quotaRulePlan, nowMs int64) error {
	nextEntries := pruneDurableEntriesCopy(d.entries, nowMs)
	for _, p := range plans {
		if p.compiled.rule.Durability != QuotaDurabilityCrashDurable {
			continue
		}
		ck := quotaCounterKey{keyID: keyID, policyID: policyID, ruleID: p.compiled.rule.RuleID}
		prev := d.entries[ck]
		if p.compiled.rule.Window.Kind == QuotaWindowKindRolling {
			var nextTS []int64
			if prev != nil && prev.kind == QuotaWindowKindRolling {
				active := activeRollingSlice(prev.timestamps, p.window.StartMs)
				nextTS = make([]int64, len(active)+1)
				copy(nextTS, active)
				nextTS[len(active)] = nowMs
				if n := len(nextTS); n >= 2 && nextTS[n-1] < nextTS[n-2] {
					slices.Sort(nextTS)
				}
			} else {
				nextTS = []int64{nowMs}
			}
			nextEntries[ck] = &durableQuotaCounter{
				kind:       QuotaWindowKindRolling,
				durationMs: p.compiled.rule.Window.DurationMs,
				timestamps: nextTS,
			}
			continue
		}

		nextCount := int64(1)
		if prev != nil && prev.kind == QuotaWindowKindFixed &&
			prev.windowStartMs == p.window.StartMs && prev.windowEndMs == p.window.EndMs {
			nextCount = prev.count + 1
		}
		nextEntries[ck] = &durableQuotaCounter{
			kind:          QuotaWindowKindFixed,
			windowStartMs: p.window.StartMs,
			windowEndMs:   p.window.EndMs,
			count:         nextCount,
		}
	}

	if err := d.persistLocked(d.installationID, d.generation, d.restoreEpoch, d.lastAppliedRevision, nowMs, nextEntries, false); err != nil {
		d.lastErr = err.Error()
		return err
	}
	d.entries = nextEntries
	d.updatedAtMs = nowMs
	d.lastErr = ""
	return nil
}

func pruneDurableEntriesCopy(src map[quotaCounterKey]*durableQuotaCounter, nowMs int64) map[quotaCounterKey]*durableQuotaCounter {
	out := make(map[quotaCounterKey]*durableQuotaCounter, len(src))
	for ck, c := range src {
		if c == nil {
			continue
		}
		if c.kind == QuotaWindowKindFixed {
			if nowMs > 0 && c.windowEndMs <= nowMs {
				continue
			}
			out[ck] = &durableQuotaCounter{
				kind:          QuotaWindowKindFixed,
				windowStartMs: c.windowStartMs,
				windowEndMs:   c.windowEndMs,
				count:         c.count,
			}
			continue
		}
		if c.kind == QuotaWindowKindRolling {
			var ts []int64
			if nowMs > 0 {
				ts = filterRollingTimestampsCopy(c.timestamps, nowMs-c.durationMs+1)
			} else {
				ts = slices.Clone(c.timestamps)
			}
			if len(ts) == 0 {
				continue
			}
			out[ck] = &durableQuotaCounter{
				kind:       QuotaWindowKindRolling,
				durationMs: c.durationMs,
				timestamps: ts,
			}
		}
	}
	return out
}

func (d *durableQuotaState) persistMetaOnlyLocked(
	installationID string,
	generation string,
	restoreEpoch uint64,
	lastAppliedRevision int64,
	updatedAtMs int64,
) error {
	if err := verifyDirNoFollow(d.dir); err != nil {
		return err
	}
	metaPath := d.metaFilePath()
	if err := verifyRegularFileNotSymlink(metaPath); err != nil {
		return err
	}
	encodedMeta, err := encodeDurablePolicyMeta(installationID, generation, restoreEpoch, lastAppliedRevision, updatedAtMs)
	if err != nil {
		return err
	}
	if err := writeAtomicFileNoFollow(d.dir, durablePolicyMetaFileName, metaPath, encodedMeta); err != nil {
		return err
	}
	d.metaPersisted = true
	if err := syncDirectoryNoFollow(d.dir); err != nil {
		return fmt.Errorf("sync durable state directory: %w", err)
	}
	return nil
}

func encodeDurablePolicyMeta(
	installationID string,
	generation string,
	restoreEpoch uint64,
	lastAppliedRevision int64,
	updatedAtMs int64,
) ([]byte, error) {
	meta := durablePolicyMetaFile{
		SchemaVersion:       durablePolicyMetaSchemaVersion,
		InstallationID:      installationID,
		Generation:          generation,
		RestoreEpoch:        restoreEpoch,
		LastAppliedRevision: lastAppliedRevision,
		UpdatedAtMs:         updatedAtMs,
	}
	encoded, err := json.Marshal(meta)
	if err != nil {
		return nil, fmt.Errorf("marshal durable policy metadata: %w", err)
	}
	encoded = append(encoded, '\n')
	if int64(len(encoded)) > maxDurablePolicyMetaBytes {
		return nil, fmt.Errorf("encoded durable policy metadata size %d exceeds maximum %d bytes", len(encoded), maxDurablePolicyMetaBytes)
	}
	return encoded, nil
}

func (d *durableQuotaState) persistLocked(
	installationID string,
	generation string,
	restoreEpoch uint64,
	lastAppliedRevision int64,
	updatedAtMs int64,
	entries map[quotaCounterKey]*durableQuotaCounter,
	writeMeta bool,
) error {
	if err := verifyDirNoFollow(d.dir); err != nil {
		return err
	}
	statePath := d.stateFilePath()
	if err := verifyRegularFileNotSymlink(statePath); err != nil {
		return err
	}
	metaPath := d.metaFilePath()
	if err := verifyRegularFileNotSymlink(metaPath); err != nil {
		return err
	}

	records := make([]durableQuotaCounterRecord, 0, len(entries))
	for ck, c := range entries {
		if c == nil {
			continue
		}
		rec := durableQuotaCounterRecord{
			KeyID:    ck.keyID,
			PolicyID: ck.policyID,
			RuleID:   ck.ruleID,
			Kind:     c.kind,
		}
		if c.kind == QuotaWindowKindFixed {
			rec.WindowStartMs = c.windowStartMs
			rec.WindowEndMs = c.windowEndMs
			rec.Count = c.count
		} else {
			rec.DurationMs = c.durationMs
			rec.Timestamps = c.timestamps
		}
		records = append(records, rec)
	}
	slices.SortFunc(records, func(a, b durableQuotaCounterRecord) int {
		if c := cmp.Compare(a.KeyID, b.KeyID); c != 0 {
			return c
		}
		if c := cmp.Compare(a.PolicyID, b.PolicyID); c != 0 {
			return c
		}
		return cmp.Compare(a.RuleID, b.RuleID)
	})

	stateDoc := durableQuotaStateFile{
		SchemaVersion:       durableQuotaStateSchemaVersion,
		InstallationID:      installationID,
		Generation:          generation,
		RestoreEpoch:        restoreEpoch,
		LastAppliedRevision: lastAppliedRevision,
		UpdatedAtMs:         updatedAtMs,
		Entries:             records,
	}
	encodedState, err := json.Marshal(stateDoc)
	if err != nil {
		return fmt.Errorf("marshal durable quota state: %w", err)
	}
	encodedState = append(encodedState, '\n')
	if int64(len(encodedState)) > maxDurableQuotaStateBytes {
		return fmt.Errorf("encoded durable quota state size %d exceeds maximum %d bytes", len(encodedState), maxDurableQuotaStateBytes)
	}

	var encodedMeta []byte
	if writeMeta || !d.metaPersisted {
		encodedMeta, err = encodeDurablePolicyMeta(installationID, generation, restoreEpoch, lastAppliedRevision, updatedAtMs)
		if err != nil {
			return err
		}
	}

	if len(encodedMeta) > 0 {
		if err := writeAtomicFileNoFollow(d.dir, durablePolicyMetaFileName, metaPath, encodedMeta); err != nil {
			return err
		}
		d.metaPersisted = true
	}
	if err := writeAtomicFileNoFollow(d.dir, durableQuotaStateFileName, statePath, encodedState); err != nil {
		return err
	}
	if err := syncDirectoryNoFollow(d.dir); err != nil {
		return fmt.Errorf("sync durable state directory: %w", err)
	}
	return nil
}

func writeAtomicFileNoFollow(dir, baseName, destPath string, encoded []byte) error {
	var rnd [8]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return fmt.Errorf("generate temp suffix: %w", err)
	}
	tmpPath := filepath.Join(dir, fmt.Sprintf("%s.tmp.%s", baseName, hex.EncodeToString(rnd[:])))
	tmpFile, err := openTempFileNoFollow(tmpPath)
	if err != nil {
		return fmt.Errorf("create temp durable state file: %w", err)
	}
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmpFile.Write(encoded); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("write temp durable state file: %w", err)
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("sync temp durable state file: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("close temp durable state file: %w", err)
	}

	if err := verifyDirNoFollow(dir); err != nil {
		return err
	}
	if err := verifyRegularFileNotSymlink(destPath); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, destPath); err != nil {
		return fmt.Errorf("rename durable state file: %w", err)
	}
	cleanupTmp = false
	return nil
}
