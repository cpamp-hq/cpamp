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
var (
	errDurableQuotaCapacityExceeded = errors.New("durable quota state exceeds maximum capacity")
	errDurablePostRenameSync        = errors.New("durable quota state directory sync after rename failed")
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
	WindowHash    uint64  `json:"wh,omitempty"`
}

type durableQuotaCounter struct {
	kind          string
	windowStartMs int64
	windowEndMs   int64
	count         int64
	durationMs    int64
	timestamps    []int64
	windowHash    uint64
}

type durableDiagnostics struct {
	configured            bool
	healthy               bool
	errStr                string
	restoreEpoch          uint64
	initFailed            bool
	metaFailed            bool
	pendingEpochReset     bool
	ledgerCorrupt         bool
	persistUncertain      bool
	lastError             string
	stateBytes            int64
	stateMaxBytes         int64
	entryCount            int
	capacityExceededCount uint64
}

type durableQuotaState struct {
	mu       sync.Mutex
	dir      string
	lockFile *os.File
	closed   bool

	metaFailed        bool
	metaUsable        bool
	pendingEpochReset bool
	ledgerCorrupt     bool
	persistUncertain  bool
	initFailed        bool
	initErr           string
	rollbackErr       string
	lastErr           string

	stateBytes            int64
	entryCount            int
	capacityExceededCount uint64

	hasDurableMeta      bool
	metaPersisted       bool
	installationID      string
	generation          string
	restoreEpoch        uint64
	lastAppliedRevision int64
	updatedAtMs         int64
	entries             map[quotaCounterKey]*durableQuotaCounter

	// Injectable persistence hooks for crash/fault tests (invoked under d.mu).
	beforeMetaRename                 func() error
	afterMetaRenameBeforeStateRename func() error
	beforeStateRename                func() error
	afterStateRenameBeforeDirSync    func() error
	syncDirFn                        func(dir string) error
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
	d.lastErr = err.Error()
	d.mu.Unlock()
}

func (d *durableQuotaState) hasRollbackError() bool {
	if d == nil {
		return false
	}
	d.mu.Lock()
	res := d.rollbackErr != ""
	d.mu.Unlock()
	return res
}

func (d *durableQuotaState) rollbackErrorString() string {
	if d == nil {
		return ""
	}
	d.mu.Lock()
	res := d.rollbackErr
	d.mu.Unlock()
	return res
}

func (d *durableQuotaState) setTestHooks(
	beforeMetaRename func() error,
	afterMetaRenameBeforeStateRename func() error,
	beforeStateRename func() error,
	afterStateRenameBeforeDirSync func() error,
	syncDirFn func(dir string) error,
) {
	if d == nil {
		return
	}
	d.mu.Lock()
	d.beforeMetaRename = beforeMetaRename
	d.afterMetaRenameBeforeStateRename = afterMetaRenameBeforeStateRename
	d.beforeStateRename = beforeStateRename
	d.afterStateRenameBeforeDirSync = afterStateRenameBeforeDirSync
	d.syncDirFn = syncDirFn
	d.mu.Unlock()
}

func (d *durableQuotaState) syncDirectory(dir string) error {
	if d != nil && d.syncDirFn != nil {
		return d.syncDirFn(dir)
	}
	return syncDirectoryNoFollow(dir)
}

func (d *durableQuotaState) needsScopeOrEpochTransition(snap PolicySnapshot) bool {
	if d == nil {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed || d.metaFailed || !d.metaUsable {
		return false
	}
	if d.pendingEpochReset || d.ledgerCorrupt || d.persistUncertain {
		return true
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
				d.ledgerCorrupt = true
				return fmt.Errorf("durable quota state %q is missing while %q exists", statePath, metaPath)
			}
			// Fresh state directory with neither file present.
			return nil
		}
		if metaErr != nil {
			return metaErr
		}
		if verifyErr := verifyRegularFileNotSymlink(statePath); verifyErr != nil {
			d.metaFailed = true
			return verifyErr
		}
		d.ledgerCorrupt = true
		return fmt.Errorf("open durable quota state %q: %w", statePath, err)
	}
	defer f.Close()

	raw, err := io.ReadAll(io.LimitReader(f, maxDurableQuotaStateBytes+1))
	if err != nil {
		if metaErr != nil {
			return metaErr
		}
		d.ledgerCorrupt = true
		return fmt.Errorf("read durable quota state %q: %w", statePath, err)
	}
	d.stateBytes = int64(len(raw))
	if len(raw) > maxDurableQuotaStateBytes {
		if metaErr != nil {
			return metaErr
		}
		d.ledgerCorrupt = true
		return fmt.Errorf("durable quota state %q exceeds maximum size %d bytes", statePath, maxDurableQuotaStateBytes)
	}
	parsed, err := decodeDurableQuotaStateFile(raw)
	if err != nil {
		if metaErr != nil {
			return metaErr
		}
		d.ledgerCorrupt = true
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
		if parsedMeta.InstallationID != stateInst || parsedMeta.Generation != stateGen {
			d.ledgerCorrupt = true
			return fmt.Errorf("durable policy metadata %q and quota state %q scope mismatch", metaPath, statePath)
		}
		if parsedMeta.RestoreEpoch > parsed.RestoreEpoch {
			// Interrupted epoch transition: policy-meta.json advanced ahead of quota-state.json.
			// Fail closed (503) at startup and complete the reset only after receiving a verified snapshot.
			d.pendingEpochReset = true
			return fmt.Errorf(
				"durable epoch transition interrupted: policy metadata restoreEpoch %d exceeds quota state restoreEpoch %d",
				parsedMeta.RestoreEpoch, parsed.RestoreEpoch,
			)
		}
		if parsedMeta.RestoreEpoch < parsed.RestoreEpoch {
			// Inverted epoch: metadata regressed behind ledger epoch. Preserve the higher epoch as
			// anti-rollback high-water mark and fail closed as ledgerCorrupt until explicit recovery.
			d.restoreEpoch = parsed.RestoreEpoch
			d.lastAppliedRevision = parsed.LastAppliedRevision
			if parsed.UpdatedAtMs > d.updatedAtMs {
				d.updatedAtMs = parsed.UpdatedAtMs
			}
			d.metaPersisted = false
			d.ledgerCorrupt = true
			return fmt.Errorf(
				"durable policy metadata %q restoreEpoch %d regressed below quota state %q restoreEpoch %d",
				metaPath, parsedMeta.RestoreEpoch, statePath, parsed.RestoreEpoch,
			)
		}
		// State 1: Healthy same-epoch revision catch-up (max(meta.Rev, state.Rev), intact ledger preserved).
		if parsed.LastAppliedRevision > d.lastAppliedRevision {
			d.lastAppliedRevision = parsed.LastAppliedRevision
			d.metaPersisted = false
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
				windowHash:    rec.WindowHash,
			}
			continue
		}
		ts := slices.Clone(rec.Timestamps)
		slices.Sort(ts)
		if nowMs > 0 && len(ts) > 0 {
			effectiveNowMs := max(nowMs, ts[len(ts)-1])
			winStart := effectiveNowMs - rec.DurationMs + 1
			ts = pruneRollingTimestampsInPlace(ts, winStart)
		}
		if len(ts) == 0 {
			continue
		}
		d.entries[ck] = &durableQuotaCounter{
			kind:       QuotaWindowKindRolling,
			durationMs: rec.DurationMs,
			timestamps: ts,
			windowHash: rec.WindowHash,
		}
	}
	d.entryCount = len(d.entries)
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

func (d *durableQuotaState) diagnostics() durableDiagnostics {
	if d == nil {
		return durableDiagnostics{}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	diag := durableDiagnostics{
		configured:            true,
		restoreEpoch:          d.restoreEpoch,
		initFailed:            d.initFailed,
		metaFailed:            d.metaFailed,
		pendingEpochReset:     d.pendingEpochReset,
		ledgerCorrupt:         d.ledgerCorrupt,
		persistUncertain:      d.persistUncertain,
		stateBytes:            d.stateBytes,
		stateMaxBytes:         maxDurableQuotaStateBytes,
		entryCount:            d.entryCount,
		capacityExceededCount: d.capacityExceededCount,
	}
	switch {
	case d.closed:
		diag.errStr = "durable quota state is closed"
		diag.lastError = diag.errStr
		return diag
	case d.initFailed:
		diag.errStr = d.initErr
		if diag.errStr == "" {
			diag.errStr = d.lastErr
		}
		diag.lastError = d.lastErr
		if diag.lastError == "" {
			diag.lastError = diag.errStr
		}
		return diag
	case d.rollbackErr != "":
		diag.errStr = d.rollbackErr
		diag.lastError = d.lastErr
		if diag.lastError == "" {
			diag.lastError = diag.errStr
		}
		return diag
	case d.lastErr != "":
		diag.errStr = d.lastErr
		diag.lastError = d.lastErr
		return diag
	}
	diag.healthy = true
	return diag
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
// and executes the deterministic two-file commit and recovery state machine.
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
			d.lastErr = err.Error()
			return false, true, err
		}
		if snap.RestoreEpoch == d.restoreEpoch && snap.Revision < d.lastAppliedRevision {
			err := fmt.Errorf(
				"policy snapshot revision %d regressed below durable revision %d (restoreEpoch=%d)",
				snap.Revision, d.lastAppliedRevision, d.restoreEpoch,
			)
			d.rollbackErr = err.Error()
			d.lastErr = err.Error()
			return false, true, err
		}
	}

	// State 4: Metadata / Lock / Directory failure must NEVER clear on restoreEpoch bump;
	// administrator must repair filesystem/lock and restart.
	if d.metaFailed || !d.metaUsable {
		return false, false, nil
	}

	// State 2 & State 3: Controlled recovery from initFailed states.
	if d.initFailed {
		if d.pendingEpochReset {
			// Interrupted epoch transition: recover when receiving a verified snapshot
			// with same scope and snap.RestoreEpoch >= d.restoreEpoch (or verified new scope).
			scopeChanged := !sameScope && d.hasDurableMeta && d.installationID != ""
			epochAdvanced := !sameScope || snap.RestoreEpoch > d.restoreEpoch
			emptyEntries := make(map[quotaCounterKey]*durableQuotaCounter)
			writeMeta := epochAdvanced || snap.Revision > d.lastAppliedRevision || !d.metaPersisted
			stateReplaced, pErr := d.persistLocked(
				snap.InstallationID, snap.Generation, snap.RestoreEpoch, snap.Revision,
				nowMs, emptyEntries, writeMeta,
			)
			if pErr != nil {
				if stateReplaced {
					d.hasDurableMeta = true
					d.installationID = snap.InstallationID
					d.generation = snap.Generation
					d.restoreEpoch = snap.RestoreEpoch
					d.lastAppliedRevision = snap.Revision
					d.updatedAtMs = nowMs
					d.entries = emptyEntries
					d.entryCount = 0
					d.pendingEpochReset = false
					d.persistUncertain = true
					d.initFailed = true
					d.initErr = pErr.Error()
					d.lastErr = pErr.Error()
					if epochAdvanced {
						d.rollbackErr = ""
					}
					return true, false, pErr
				}
				d.lastErr = pErr.Error()
				return false, false, fmt.Errorf("recover pending durable epoch transition: %w", pErr)
			}
			d.hasDurableMeta = true
			d.installationID = snap.InstallationID
			d.generation = snap.Generation
			d.restoreEpoch = snap.RestoreEpoch
			d.lastAppliedRevision = snap.Revision
			d.updatedAtMs = nowMs
			d.entries = emptyEntries
			d.entryCount = 0
			d.pendingEpochReset = false
			d.ledgerCorrupt = false
			d.persistUncertain = false
			d.initFailed = false
			d.initErr = ""
			// R1387-04: clear rollbackErr only on higher epoch or new scope.
			if epochAdvanced || scopeChanged {
				d.rollbackErr = ""
			}
			if d.rollbackErr != "" {
				d.lastErr = d.rollbackErr
			} else {
				d.lastErr = ""
			}
			return true, false, nil
		}

		// ledgerCorrupt or persistUncertain:
		if !sameScope && !d.hasDurableMeta {
			// Startup had corrupt/unreadable quota-state.json without policy-meta.json yet.
			// Record scope & anti-rollback HWM in policy-meta.json ONLY without wiping
			// quota-state.json or clearing ledgerCorrupt/initFailed.
			if err := d.persistMetaOnlyLocked(snap.InstallationID, snap.Generation, snap.RestoreEpoch, snap.Revision, nowMs); err != nil {
				if errors.Is(err, errDurablePostRenameSync) {
					d.hasDurableMeta = true
					d.metaPersisted = true
					d.installationID = snap.InstallationID
					d.generation = snap.Generation
					d.restoreEpoch = snap.RestoreEpoch
					d.lastAppliedRevision = snap.Revision
					d.updatedAtMs = nowMs
					d.persistUncertain = true
					d.initFailed = true
					d.initErr = err.Error()
				}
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
			return false, false, nil
		}

		if sameScope && snap.RestoreEpoch == d.restoreEpoch {
			// Same epoch under ledgerCorrupt/persistUncertain: advance policy-meta.json HWM
			// when Revision advances, WITHOUT wiping disk or clearing initFailed!
			if snap.Revision > d.lastAppliedRevision || !d.metaPersisted {
				if err := d.persistMetaOnlyLocked(d.installationID, d.generation, d.restoreEpoch, snap.Revision, nowMs); err != nil {
					if errors.Is(err, errDurablePostRenameSync) {
						d.lastAppliedRevision = snap.Revision
						d.updatedAtMs = nowMs
						d.persistUncertain = true
						d.initFailed = true
						d.initErr = err.Error()
					}
					d.lastErr = err.Error()
					return false, false, fmt.Errorf("persist durable policy metadata: %w", err)
				}
				d.lastAppliedRevision = snap.Revision
				d.updatedAtMs = nowMs
			}
			return false, false, nil
		}

		// Explicit Administrator Recovery Boundary: strictly higher restoreEpoch
		// (or verified new (installationId, generation) scope).
		emptyEntries := make(map[quotaCounterKey]*durableQuotaCounter)
		stateReplaced, pErr := d.persistLocked(
			snap.InstallationID, snap.Generation, snap.RestoreEpoch, snap.Revision,
			nowMs, emptyEntries, true,
		)
		if pErr != nil {
			if stateReplaced {
				d.hasDurableMeta = true
				d.installationID = snap.InstallationID
				d.generation = snap.Generation
				d.restoreEpoch = snap.RestoreEpoch
				d.lastAppliedRevision = snap.Revision
				d.updatedAtMs = nowMs
				d.entries = emptyEntries
				d.entryCount = 0
				d.ledgerCorrupt = false
				d.pendingEpochReset = false
				d.persistUncertain = true
				d.initFailed = true
				d.initErr = pErr.Error()
				d.lastErr = pErr.Error()
				d.rollbackErr = ""
				return true, false, pErr
			}
			d.lastErr = pErr.Error()
			return false, false, fmt.Errorf("recover durable quota ledger: %w", pErr)
		}
		d.hasDurableMeta = true
		d.metaPersisted = true
		d.installationID = snap.InstallationID
		d.generation = snap.Generation
		d.restoreEpoch = snap.RestoreEpoch
		d.lastAppliedRevision = snap.Revision
		d.updatedAtMs = nowMs
		d.entries = emptyEntries
		d.entryCount = 0
		d.ledgerCorrupt = false
		d.pendingEpochReset = false
		d.persistUncertain = false
		d.initFailed = false
		d.initErr = ""
		d.rollbackErr = ""
		d.lastErr = ""
		return true, false, nil
	}

	if sameScope {
		if snap.RestoreEpoch > d.restoreEpoch {
			// Explicit restore transition: reset old epoch counters and persist new epoch.
			nextEntries := make(map[quotaCounterKey]*durableQuotaCounter)
			stateReplaced, pErr := d.persistLocked(snap.InstallationID, snap.Generation, snap.RestoreEpoch, snap.Revision, nowMs, nextEntries, true)
			if pErr != nil {
				if stateReplaced {
					d.restoreEpoch = snap.RestoreEpoch
					d.lastAppliedRevision = snap.Revision
					d.updatedAtMs = nowMs
					d.entries = nextEntries
					d.entryCount = 0
					d.rollbackErr = ""
					d.persistUncertain = true
					d.initFailed = true
					d.initErr = pErr.Error()
					d.lastErr = pErr.Error()
					return true, false, pErr
				}
				d.lastErr = pErr.Error()
				return false, false, fmt.Errorf("persist restoreEpoch transition: %w", pErr)
			}
			d.restoreEpoch = snap.RestoreEpoch
			d.lastAppliedRevision = snap.Revision
			d.updatedAtMs = nowMs
			d.entries = nextEntries
			d.entryCount = 0
			d.rollbackErr = ""
			d.lastErr = ""
			return true, false, nil
		}
		if snap.Revision == d.lastAppliedRevision {
			if !d.metaPersisted {
				if err := d.persistMetaOnlyLocked(d.installationID, d.generation, d.restoreEpoch, d.lastAppliedRevision, nowMs); err != nil {
					if errors.Is(err, errDurablePostRenameSync) {
						d.persistUncertain = true
						d.initFailed = true
						d.initErr = err.Error()
					}
					d.lastErr = err.Error()
					return false, false, fmt.Errorf("persist durable policy metadata: %w", err)
				}
			}
			return false, false, nil
		}
		// Monotonic revision advance within the same epoch: preserve active counters and persist revision.
		pruned := pruneDurableEntriesCopy(d.entries, nowMs)
		stateReplaced, pErr := d.persistLocked(d.installationID, d.generation, d.restoreEpoch, snap.Revision, nowMs, pruned, true)
		if pErr != nil {
			if stateReplaced {
				d.lastAppliedRevision = snap.Revision
				d.updatedAtMs = nowMs
				d.entries = pruned
				d.entryCount = len(pruned)
				d.persistUncertain = true
				d.initFailed = true
				d.initErr = pErr.Error()
				d.lastErr = pErr.Error()
				return false, false, pErr
			}
			d.lastErr = pErr.Error()
			return false, false, fmt.Errorf("persist durable snapshot revision: %w", pErr)
		}
		d.lastAppliedRevision = snap.Revision
		d.updatedAtMs = nowMs
		d.entries = pruned
		d.entryCount = len(pruned)
		// R1387-04: NEVER clear d.rollbackErr on same-epoch revision advance.
		if d.rollbackErr == "" {
			d.lastErr = ""
		}
		return false, false, nil
	}

	// First initialization or verified new (installationId, generation) scope.
	scopeChanged := d.hasDurableMeta && d.installationID != ""
	nextEntries := make(map[quotaCounterKey]*durableQuotaCounter)
	stateReplaced, pErr := d.persistLocked(snap.InstallationID, snap.Generation, snap.RestoreEpoch, snap.Revision, nowMs, nextEntries, true)
	if pErr != nil {
		if stateReplaced {
			d.hasDurableMeta = true
			d.installationID = snap.InstallationID
			d.generation = snap.Generation
			d.restoreEpoch = snap.RestoreEpoch
			d.lastAppliedRevision = snap.Revision
			d.updatedAtMs = nowMs
			d.entries = nextEntries
			d.entryCount = 0
			d.rollbackErr = ""
			d.persistUncertain = true
			d.initFailed = true
			d.initErr = pErr.Error()
			d.lastErr = pErr.Error()
			return scopeChanged, false, pErr
		}
		d.lastErr = pErr.Error()
		return false, false, fmt.Errorf("persist initial durable scope: %w", pErr)
	}
	d.hasDurableMeta = true
	d.installationID = snap.InstallationID
	d.generation = snap.Generation
	d.restoreEpoch = snap.RestoreEpoch
	d.lastAppliedRevision = snap.Revision
	d.updatedAtMs = nowMs
	d.entries = nextEntries
	d.entryCount = 0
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
	evalNowMs int64,
	policyRevision int64,
) (used int64, violation *quotaViolation) {
	ck := quotaCounterKey{keyID: keyID, policyID: policyID, ruleID: cr.rule.RuleID}
	st := d.entries[ck]
	if cr.rule.Window.Kind == QuotaWindowKindRolling {
		var active []int64
		if st != nil && st.kind == QuotaWindowKindRolling && (st.windowHash == 0 || cr.windowHash == 0 || st.windowHash == cr.windowHash) {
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
				retryAfter:     quotaRetryAfterSecondsRolling(active, cr.rule.Limit, cr.rule.Window.DurationMs, evalNowMs),
			}
		}
		return used, nil
	}

	// Fixed / calendar window.
	if st != nil && st.kind == QuotaWindowKindFixed &&
		(st.windowHash == 0 || cr.windowHash == 0 || st.windowHash == cr.windowHash) &&
		st.windowStartMs == window.StartMs && st.windowEndMs == window.EndMs {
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
			retryAfter:     quotaRetryAfterSecondsFixed(window.EndMs, evalNowMs),
		}
	}
	return used, nil
}

// commitRulesLocked stages increments for all crash_durable rules in plans,
// atomically writes quota-state.json, and commits the updated map in memory
// only after durable disk persistence succeeds (or matches disk on post-rename
// syncDir uncertainty).
func (d *durableQuotaState) commitRulesLocked(keyID, policyID string, plans []quotaRulePlan, commitNowMs int64) error {
	nextEntries := pruneDurableEntriesCopy(d.entries, commitNowMs)
	for _, p := range plans {
		if p.compiled.rule.Durability != QuotaDurabilityCrashDurable {
			continue
		}
		ck := quotaCounterKey{keyID: keyID, policyID: policyID, ruleID: p.compiled.rule.RuleID}
		prev := d.entries[ck]
		if p.compiled.rule.Window.Kind == QuotaWindowKindRolling {
			var nextTS []int64
			if prev != nil && prev.kind == QuotaWindowKindRolling &&
				(prev.windowHash == 0 || p.compiled.windowHash == 0 || prev.windowHash == p.compiled.windowHash) {
				active := activeRollingSlice(prev.timestamps, p.window.StartMs)
				nextTS = make([]int64, len(active)+1)
				copy(nextTS, active)
				nextTS[len(active)] = p.evalNowMs
			} else {
				nextTS = []int64{p.evalNowMs}
			}
			nextEntries[ck] = &durableQuotaCounter{
				kind:       QuotaWindowKindRolling,
				durationMs: p.compiled.rule.Window.DurationMs,
				timestamps: nextTS,
				windowHash: p.compiled.windowHash,
			}
			continue
		}

		nextCount := int64(1)
		if prev != nil && prev.kind == QuotaWindowKindFixed &&
			(prev.windowHash == 0 || p.compiled.windowHash == 0 || prev.windowHash == p.compiled.windowHash) &&
			prev.windowStartMs == p.window.StartMs && prev.windowEndMs == p.window.EndMs {
			nextCount = prev.count + 1
		}
		nextEntries[ck] = &durableQuotaCounter{
			kind:          QuotaWindowKindFixed,
			windowStartMs: p.window.StartMs,
			windowEndMs:   p.window.EndMs,
			count:         nextCount,
			windowHash:    p.compiled.windowHash,
		}
	}

	stateReplaced, err := d.persistLocked(d.installationID, d.generation, d.restoreEpoch, d.lastAppliedRevision, commitNowMs, nextEntries, false)
	if err != nil {
		if stateReplaced {
			d.entries = nextEntries
			d.entryCount = len(nextEntries)
			d.updatedAtMs = commitNowMs
			d.persistUncertain = true
			d.initFailed = true
			d.initErr = err.Error()
		}
		d.lastErr = err.Error()
		return err
	}
	d.entries = nextEntries
	d.entryCount = len(nextEntries)
	d.updatedAtMs = commitNowMs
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
				windowHash:    c.windowHash,
			}
			continue
		}
		if c.kind == QuotaWindowKindRolling {
			var ts []int64
			if nowMs > 0 && len(c.timestamps) > 0 {
				effectiveNowMs := max(nowMs, c.timestamps[len(c.timestamps)-1])
				ts = filterRollingTimestampsCopy(c.timestamps, effectiveNowMs-c.durationMs+1)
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
				windowHash: c.windowHash,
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
	if err := writeAtomicFileNoFollow(d.dir, durablePolicyMetaFileName, metaPath, encodedMeta, d.beforeMetaRename); err != nil {
		return err
	}
	d.metaPersisted = true
	if err := d.syncDirectory(d.dir); err != nil {
		return fmt.Errorf("%w: sync durable state directory: %w", errDurablePostRenameSync, err)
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

// persistLocked executes the two-file commit protocol:
//  1. Validate directory and targets without following symlinks/reparse points.
//  2. Marshal and enforce the 16 MiB capacity budget before any disk write.
//  3. Atomically write and rename policy-meta.json (if needed).
//  4. Atomically write and rename quota-state.json (recording stateReplaced=true).
//  5. Sync the parent directory.
//
// stateReplaced reports whether quota-state.json on disk was already replaced
// by renameFileAtomic before a subsequent directory sync failure.
func (d *durableQuotaState) persistLocked(
	installationID string,
	generation string,
	restoreEpoch uint64,
	lastAppliedRevision int64,
	updatedAtMs int64,
	entries map[quotaCounterKey]*durableQuotaCounter,
	writeMeta bool,
) (stateReplaced bool, err error) {
	if err := verifyDirNoFollow(d.dir); err != nil {
		return false, err
	}
	statePath := d.stateFilePath()
	if err := verifyRegularFileNotSymlink(statePath); err != nil {
		return false, err
	}
	metaPath := d.metaFilePath()
	if err := verifyRegularFileNotSymlink(metaPath); err != nil {
		return false, err
	}

	records := make([]durableQuotaCounterRecord, 0, len(entries))
	for ck, c := range entries {
		if c == nil {
			continue
		}
		rec := durableQuotaCounterRecord{
			KeyID:      ck.keyID,
			PolicyID:   ck.policyID,
			RuleID:     ck.ruleID,
			Kind:       c.kind,
			WindowHash: c.windowHash,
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
		return false, fmt.Errorf("marshal durable quota state: %w", err)
	}
	encodedState = append(encodedState, '\n')
	if int64(len(encodedState)) > maxDurableQuotaStateBytes {
		d.capacityExceededCount++
		return false, fmt.Errorf("%w: encoded durable quota state size %d exceeds maximum %d bytes", errDurableQuotaCapacityExceeded, len(encodedState), maxDurableQuotaStateBytes)
	}

	var encodedMeta []byte
	if writeMeta || !d.metaPersisted {
		encodedMeta, err = encodeDurablePolicyMeta(installationID, generation, restoreEpoch, lastAppliedRevision, updatedAtMs)
		if err != nil {
			return false, err
		}
	}

	metaRenamed := false
	if len(encodedMeta) > 0 {
		if err := writeAtomicFileNoFollow(d.dir, durablePolicyMetaFileName, metaPath, encodedMeta, d.beforeMetaRename); err != nil {
			return false, err
		}
		d.metaPersisted = true
		metaRenamed = true
		if d.afterMetaRenameBeforeStateRename != nil {
			if err := d.afterMetaRenameBeforeStateRename(); err != nil {
				d.recordPartialMetaRenameLocked(installationID, generation, restoreEpoch, lastAppliedRevision, updatedAtMs, err)
				return false, err
			}
		}
	}

	if err := writeAtomicFileNoFollow(d.dir, durableQuotaStateFileName, statePath, encodedState, d.beforeStateRename); err != nil {
		if metaRenamed {
			d.recordPartialMetaRenameLocked(installationID, generation, restoreEpoch, lastAppliedRevision, updatedAtMs, err)
		}
		return false, err
	}

	// Disk quota-state.json is now atomically replaced.
	d.stateBytes = int64(len(encodedState))
	d.entryCount = len(entries)

	if d.afterStateRenameBeforeDirSync != nil {
		if err := d.afterStateRenameBeforeDirSync(); err != nil {
			return true, fmt.Errorf("%w: %w", errDurablePostRenameSync, err)
		}
	}
	if err := d.syncDirectory(d.dir); err != nil {
		return true, fmt.Errorf("%w: sync durable state directory: %w", errDurablePostRenameSync, err)
	}
	return true, nil
}

// recordPartialMetaRenameLocked keeps in-memory state honest with disk when
// policy-meta.json was already atomically replaced while quota-state.json was
// not yet replaced.
func (d *durableQuotaState) recordPartialMetaRenameLocked(
	installationID string,
	generation string,
	restoreEpoch uint64,
	lastAppliedRevision int64,
	updatedAtMs int64,
	cause error,
) {
	sameScope := d.hasDurableMeta && d.installationID == installationID && d.generation == generation
	switch {
	case !d.hasDurableMeta || !sameScope:
		d.hasDurableMeta = true
		d.installationID = installationID
		d.generation = generation
		d.restoreEpoch = restoreEpoch
		d.lastAppliedRevision = lastAppliedRevision
		d.updatedAtMs = updatedAtMs
		d.ledgerCorrupt = true
		d.initFailed = true
		d.initErr = cause.Error()
	case restoreEpoch > d.restoreEpoch:
		d.restoreEpoch = restoreEpoch
		d.lastAppliedRevision = lastAppliedRevision
		d.updatedAtMs = updatedAtMs
		d.pendingEpochReset = true
		d.initFailed = true
		d.initErr = cause.Error()
	case restoreEpoch == d.restoreEpoch && lastAppliedRevision > d.lastAppliedRevision:
		d.lastAppliedRevision = lastAppliedRevision
		d.updatedAtMs = updatedAtMs
	}
}

func writeAtomicFileNoFollow(dir, baseName, destPath string, encoded []byte, beforeRename func() error) error {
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
	if beforeRename != nil {
		if err := beforeRename(); err != nil {
			return err
		}
	}
	if err := renameFileAtomic(tmpPath, destPath); err != nil {
		return fmt.Errorf("rename durable state file: %w", err)
	}
	cleanupTmp = false
	return nil
}
