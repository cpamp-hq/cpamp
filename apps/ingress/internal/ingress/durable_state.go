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
	"sync/atomic"
	"unicode/utf8"
)

const (
	durableQuotaStateSchemaVersion  = 1
	durablePolicyMetaSchemaVersion  = 1
	durableQuotaStateFileName       = "quota-state.json"
	durablePolicyMetaFileName       = "policy-meta.json"
	durableQuotaLockFileName        = "quota-state.lock"
	maxDurableQuotaStateBytes       = 16 << 20
	maxDurablePolicyMetaBytes       = 64 << 10
	maxPersistedRollbackReasonBytes = 512
)

var (
	errDurableQuotaCapacityExceeded = errors.New("durable quota state exceeds maximum capacity")
	errDurablePostRenameSync        = errors.New("durable quota state directory sync after rename failed")
)

type durablePolicyMetaFile struct {
	SchemaVersion        int    `json:"schemaVersion"`
	InstallationID       string `json:"installationId"`
	Generation           string `json:"generation,omitempty"`
	RestoreEpoch         uint64 `json:"restoreEpoch"`
	LastAppliedRevision  int64  `json:"lastAppliedRevision"`
	UpdatedAtMs          int64  `json:"updatedAtMs"`
	ClockHighWaterMs     int64  `json:"clockHighWaterMs,omitempty"`
	RollbackLatchedEpoch uint64 `json:"rollbackLatchedEpoch,omitempty"`
	RollbackReason       string `json:"rollbackReason,omitempty"`
}

type durableQuotaStateFile struct {
	SchemaVersion       int                         `json:"schemaVersion"`
	InstallationID      string                      `json:"installationId"`
	Generation          string                      `json:"generation,omitempty"`
	RestoreEpoch        uint64                      `json:"restoreEpoch"`
	LastAppliedRevision int64                       `json:"lastAppliedRevision"`
	UpdatedAtMs         int64                       `json:"updatedAtMs"`
	ClockHighWaterMs    int64                       `json:"clockHighWaterMs,omitempty"`
	Entries             []durableQuotaCounterRecord `json:"entries"`
}

type durableQuotaCounterRecord struct {
	ScopeType        string  `json:"scopeType,omitempty"`
	ScopeID          string  `json:"scopeId,omitempty"`
	KeyID            string  `json:"keyId,omitempty"`
	PolicyID         string  `json:"policyId"`
	RuleID           string  `json:"ruleId"`
	Kind             string  `json:"kind"`
	WindowStartMs    int64   `json:"windowStartMs,omitempty"`
	WindowEndMs      int64   `json:"windowEndMs,omitempty"`
	Count            int64   `json:"count,omitempty"`
	DurationMs       int64   `json:"durationMs,omitempty"`
	Timestamps       []int64 `json:"timestamps,omitempty"`
	FirstUseAnchorMs int64   `json:"firstUseAnchorMs,omitempty"`
	WindowHash       uint64  `json:"wh,omitempty"`
}

type durableQuotaCounter struct {
	kind             string
	windowStartMs    int64
	windowEndMs      int64
	count            int64
	durationMs       int64
	timestamps       []int64
	firstUseAnchorMs int64
	windowHash       uint64
}

type durableDiagnostics struct {
	configured            bool
	healthy               bool
	errStr                string
	restoreEpoch          uint64
	initFailed            bool
	metaFailed            bool
	pendingEpochReset     bool
	pendingRevisionSync   bool
	rollbackLatched       bool
	rollbackLatchedEpoch  uint64
	ledgerCorrupt         bool
	persistUncertain      bool
	lastError             string
	stateBytes            int64
	stateMaxBytes         int64
	entryCount            int
	capacityExceededCount uint64
}

type durableDirIdentity struct {
	valid bool
	// Unix device/inode identity
	dev uint64
	ino uint64
	// Windows volume serial and 64-bit file index
	volSerial     uint32
	fileIndexHigh uint32
	fileIndexLow  uint32
}

func (id durableDirIdentity) isZero() bool {
	return !id.valid &&
		id.dev == 0 &&
		id.ino == 0 &&
		id.volSerial == 0 &&
		id.fileIndexHigh == 0 &&
		id.fileIndexLow == 0
}

func (id durableDirIdentity) matches(other durableDirIdentity) bool {
	if !id.valid || !other.valid {
		return false
	}
	return id.dev == other.dev &&
		id.ino == other.ino &&
		id.volSerial == other.volSerial &&
		id.fileIndexHigh == other.fileIndexHigh &&
		id.fileIndexLow == other.fileIndexLow
}

func verifyDirIdentityMatches(dir string, expected durableDirIdentity) error {
	actual, err := verifyDirNoFollowIdentity(dir)
	if err != nil {
		return err
	}
	if expected.isZero() {
		return fmt.Errorf("durable state directory %q has uninitialized expected identity", dir)
	}
	if !actual.matches(expected) {
		return fmt.Errorf("durable state directory %q identity changed since initialization", dir)
	}
	return nil
}

// durableQuotaState manages crash-durable quota counters and FC-02 anti-rollback
// metadata across two atomically replaced files (policy-meta.json and quota-state.json).
//
// Operator recovery contracts:
//  1. pendingRevisionSync (partial same-epoch meta/state commit): recovers via
//     same-epoch snapshot synchronization without an epoch bump, catching
//     quota-state.json up while preserving all intact counters.
//  2. persistUncertain (e.g., atomic state replacement succeeded while
//     syncDirectory failed): conservatively fails closed on crash_durable rules
//     (non-quota and runtime_local paths may resume once the snapshot publishes);
//     operators should inspect and verify ledger integrity first—advancing
//     restoreEpoch resets the durable ledger and is not lossless recovery.
//  3. FC-02 rollbackLatchedEpoch / rollbackReason: unlocked ONLY by explicit
//     restoreEpoch advancement or a verified new (installationId, generation)
//     scope; same-epoch snapshots never clear the rollback latch.
//  4. ledgerCorrupt vs metaFailed: corrupt quota-state.json (ledgerCorrupt)
//     requires administrator-authorized restoreEpoch advancement to rebuild;
//     corrupt policy-meta.json or directory/lock errors (metaFailed) never
//     auto-clear and require manual inspection, remediation, and restart.
//  5. Rollback latch persistence failure (persistMetaOnlyLocked fails before
//     process exit): fails closed immediately in-process and retries latch
//     persistence on subsequent same-epoch refreshes; if the process terminates
//     before storage heals, physical storage limits prevent guaranteeing the
//     latch survives restart, requiring operator remediation and restoreEpoch handling.
type durableQuotaState struct {
	mu       sync.Mutex
	dir      string
	dirID    durableDirIdentity
	lockFile *os.File
	closed   bool

	metaFailed             bool
	metaUsable             bool
	pendingEpochReset      bool
	pendingRevisionSync    bool
	pendingRevisionBarrier atomic.Bool
	pendingRevisionErr     string
	ledgerCorrupt          bool
	persistUncertain       bool
	initFailed             bool
	initErr                string
	rollbackLatchedEpoch   uint64
	rollbackErr            string
	lastErr                string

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
	clockHighWaterMs    int64
	entries             map[quotaCounterKey]*durableQuotaCounter
	// Injectable persistence hooks for crash/fault tests (invoked under d.mu).
	beforeMetaRename                 func() error
	afterMetaRenameBeforeStateRename func() error
	beforeStateRename                func() error
	afterStateRenameBeforeDirSync    func() error
	syncDirFn                        func(dir string) error
}

func openDurableQuotaState(dir string, nowMs int64) *durableQuotaState {
	trimmed := strings.TrimSpace(dir)
	cleanDir := ""
	if trimmed != "" {
		cleanDir = filepath.Clean(trimmed)
	}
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

func (d *durableQuotaState) latchRollbackError(err error, nowMs int64) {
	if d == nil || err == nil {
		return
	}
	d.mu.Lock()
	d.recordRollbackLocked(err, nowMs)
	d.mu.Unlock()
}

func (d *durableQuotaState) recordRollbackLocked(err error, nowMs int64) {
	if d == nil || err == nil {
		return
	}
	d.rollbackErr = err.Error()
	d.lastErr = err.Error()
	if d.hasDurableMeta && d.restoreEpoch > 0 && d.restoreEpoch > d.rollbackLatchedEpoch {
		d.rollbackLatchedEpoch = d.restoreEpoch
	}
	if d.closed || d.metaFailed || !d.metaUsable || !d.hasDurableMeta {
		return
	}
	effectiveNowMs := max(nowMs, d.clockHighWaterMs, d.updatedAtMs)
	if pErr := d.persistMetaOnlyLocked(
		d.installationID,
		d.generation,
		d.restoreEpoch,
		d.lastAppliedRevision,
		effectiveNowMs,
		effectiveNowMs,
		d.rollbackLatchedEpoch,
		d.rollbackErr,
	); pErr != nil {
		if errors.Is(pErr, errDurablePostRenameSync) {
			if effectiveNowMs > d.clockHighWaterMs {
				d.clockHighWaterMs = effectiveNowMs
			}
			if effectiveNowMs > d.updatedAtMs {
				d.updatedAtMs = effectiveNowMs
			}
			d.metaPersisted = false
			d.persistUncertain = true
			d.initFailed = true
			d.initErr = pErr.Error()
			d.lastErr = pErr.Error()
		} else {
			d.metaPersisted = false
			d.persistUncertain = true
			d.initFailed = true
			d.initErr = fmt.Sprintf("failed to persist rollback latch: %v", pErr)
			d.lastErr = d.initErr
		}
		return
	}
	if effectiveNowMs > d.clockHighWaterMs {
		d.clockHighWaterMs = effectiveNowMs
	}
	if effectiveNowMs > d.updatedAtMs {
		d.updatedAtMs = effectiveNowMs
	}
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

func (d *durableQuotaState) clockHighWater() int64 {
	if d == nil {
		return 0
	}
	d.mu.Lock()
	hwm := d.clockHighWaterMs
	d.mu.Unlock()
	return hwm
}

func (d *durableQuotaState) hasPendingRevisionBarrier() bool {
	return d != nil && d.pendingRevisionBarrier.Load()
}

func (d *durableQuotaState) isMetaActive() bool {
	if d == nil {
		return false
	}
	d.mu.Lock()
	active := !d.closed && !d.metaFailed && d.metaUsable
	d.mu.Unlock()
	return active
}

func (d *durableQuotaState) syncPendingRevisionBarrierAfterPublish(installationID, generation string, restoreEpoch uint64, snapshotRevision int64) {
	if d == nil {
		return
	}
	d.mu.Lock()
	if !d.pendingRevisionSync &&
		!d.pendingEpochReset &&
		d.hasDurableMeta &&
		d.installationID == installationID &&
		d.generation == generation &&
		d.restoreEpoch == restoreEpoch &&
		snapshotRevision >= d.lastAppliedRevision {
		d.pendingRevisionBarrier.Store(false)
	}
	d.mu.Unlock()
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

func (d *durableQuotaState) verifyPinnedDirLocked() error {
	if !d.dirID.isZero() {
		return verifyDirIdentityMatches(d.dir, d.dirID)
	}
	return verifyDirNoFollow(d.dir)
}

func (d *durableQuotaState) syncDirectory(dir string) error {
	if d != nil && d.syncDirFn != nil {
		return d.syncDirFn(dir)
	}
	if d != nil && !d.dirID.isZero() {
		if err := verifyDirIdentityMatches(dir, d.dirID); err != nil {
			return err
		}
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
	if d.pendingEpochReset || d.pendingRevisionSync || d.pendingRevisionBarrier.Load() || d.ledgerCorrupt || d.persistUncertain {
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

func (d *durableQuotaState) matchesActiveSnapshotLocked(installationID, generation string, restoreEpoch uint64, snapshotRevision int64) bool {
	return d != nil &&
		d.hasDurableMeta &&
		!d.pendingRevisionSync &&
		d.installationID == installationID &&
		d.generation == generation &&
		d.restoreEpoch == restoreEpoch &&
		snapshotRevision >= d.lastAppliedRevision
}

func maxEntryHWM(entries []durableQuotaCounterRecord) int64 {
	var hwm int64
	for _, rec := range entries {
		if rec.Kind == QuotaWindowKindFixed || rec.Kind == QuotaWindowKindFirstUse {
			if rec.WindowStartMs > hwm {
				hwm = rec.WindowStartMs
			}
			continue
		}
		for _, ts := range rec.Timestamps {
			if ts > hwm {
				hwm = ts
			}
		}
	}
	return hwm
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	res := s[:cut]
	for len(res) > 0 {
		r, size := utf8.DecodeLastRuneInString(res)
		if r != utf8.RuneError || size != 1 {
			break
		}
		res = res[:len(res)-1]
	}
	return res
}

func (d *durableQuotaState) initLocked(nowMs int64) error {
	if nowMs > 0 {
		d.clockHighWaterMs = nowMs
	}
	if d.dir == "" || d.dir == "." {
		d.metaFailed = true
		return errors.New("durable state directory path is empty")
	}
	clean := filepath.Clean(d.dir)
	if clean == "" || clean == "." {
		d.metaFailed = true
		return errors.New("durable state directory path is empty")
	}
	if filepath.Dir(clean) == clean {
		d.metaFailed = true
		return fmt.Errorf("durable state directory path %q must not be filesystem root", d.dir)
	}
	d.dir = clean
	if err := verifyAncestorDirsNoSymlink(d.dir); err != nil {
		d.metaFailed = true
		return err
	}
	info, err := os.Lstat(d.dir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			d.metaFailed = true
			return fmt.Errorf("inspect durable state directory %q: %w", d.dir, err)
		}
		if mkErr := createPrivateDirNoFollow(d.dir); mkErr != nil {
			d.metaFailed = true
			return mkErr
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
	dirID, err := verifyDirNoFollowIdentity(d.dir)
	if err != nil {
		d.metaFailed = true
		return err
	}
	d.dirID = dirID

	lockFile, err := acquireExclusiveLockNoFollow(d.lockFilePath())
	if err != nil {
		d.metaFailed = true
		return err
	}
	if err := verifyDirIdentityMatches(d.dir, d.dirID); err != nil {
		_ = releaseExclusiveLock(lockFile)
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
				if decodedMeta.ClockHighWaterMs > d.clockHighWaterMs {
					d.clockHighWaterMs = decodedMeta.ClockHighWaterMs
				}
				if decodedMeta.UpdatedAtMs > d.clockHighWaterMs {
					d.clockHighWaterMs = decodedMeta.UpdatedAtMs
				}
				if decodedMeta.RollbackLatchedEpoch > 0 && decodedMeta.RollbackLatchedEpoch == decodedMeta.RestoreEpoch {
					d.rollbackLatchedEpoch = decodedMeta.RollbackLatchedEpoch
					if strings.TrimSpace(decodedMeta.RollbackReason) != "" {
						d.rollbackErr = decodedMeta.RollbackReason
					} else {
						d.rollbackErr = fmt.Sprintf("durable rollback latch active for restoreEpoch %d", decodedMeta.RollbackLatchedEpoch)
					}
					d.lastErr = d.rollbackErr
				}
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
	entryHWM := maxEntryHWM(parsed.Entries)
	if metaErr != nil {
		if !d.hasDurableMeta && stateInst != "" {
			d.hasDurableMeta = true
			d.installationID = stateInst
			d.generation = stateGen
			d.restoreEpoch = parsed.RestoreEpoch
			d.lastAppliedRevision = parsed.LastAppliedRevision
			d.updatedAtMs = parsed.UpdatedAtMs
			d.clockHighWaterMs = max(d.clockHighWaterMs, parsed.ClockHighWaterMs, parsed.UpdatedAtMs, entryHWM)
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
			d.pendingRevisionBarrier.Store(true)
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
			d.clockHighWaterMs = max(d.clockHighWaterMs, parsed.ClockHighWaterMs, parsed.UpdatedAtMs, entryHWM)
			d.metaPersisted = false
			d.ledgerCorrupt = true
			return fmt.Errorf(
				"durable policy metadata %q restoreEpoch %d regressed below quota state %q restoreEpoch %d",
				metaPath, parsedMeta.RestoreEpoch, statePath, parsed.RestoreEpoch,
			)
		}
		// State 1: Healthy same-epoch revision catch-up (intact ledger preserved).
		// If metadata revision is ahead of quota state revision, latch the execution
		// barrier fail-closed until a verified snapshot catches quota-state.json up.
		if parsedMeta.LastAppliedRevision > parsed.LastAppliedRevision {
			d.pendingRevisionSync = true
			d.pendingRevisionBarrier.Store(true)
			d.pendingRevisionErr = fmt.Sprintf(
				"durable policy metadata revision %d ahead of quota state revision %d",
				parsedMeta.LastAppliedRevision, parsed.LastAppliedRevision,
			)
			if d.lastErr == "" {
				d.lastErr = d.pendingRevisionErr
			}
		}
		if parsed.LastAppliedRevision > d.lastAppliedRevision {
			d.lastAppliedRevision = parsed.LastAppliedRevision
			d.metaPersisted = false
		}
		if parsed.UpdatedAtMs > d.updatedAtMs {
			d.updatedAtMs = parsed.UpdatedAtMs
		}
		d.clockHighWaterMs = max(d.clockHighWaterMs, parsed.ClockHighWaterMs, parsed.UpdatedAtMs, entryHWM)
	} else {
		d.hasDurableMeta = stateInst != ""
		d.metaPersisted = false
		d.installationID = stateInst
		d.generation = stateGen
		d.restoreEpoch = parsed.RestoreEpoch
		d.lastAppliedRevision = parsed.LastAppliedRevision
		d.updatedAtMs = parsed.UpdatedAtMs
		d.clockHighWaterMs = max(d.clockHighWaterMs, parsed.ClockHighWaterMs, parsed.UpdatedAtMs, entryHWM)
	}

	var pruneNowMs int64
	if nowMs > 0 {
		pruneNowMs = max(nowMs, d.clockHighWaterMs)
	}
	for _, rec := range parsed.Entries {
		scopeType := rec.ScopeType
		if scopeType == "" {
			scopeType = QuotaScopeTypeKey
		}
		scopeID := rec.ScopeID
		if scopeType == QuotaScopeTypeKey && scopeID == "" {
			scopeID = rec.KeyID
		}
		ck := quotaCounterKey{scopeType: scopeType, scopeID: scopeID, policyID: rec.PolicyID, ruleID: rec.RuleID}
		switch rec.Kind {
		case QuotaWindowKindFixed:
			if pruneNowMs > 0 && rec.WindowEndMs <= pruneNowMs {
				continue
			}
			d.entries[ck] = &durableQuotaCounter{
				kind:          QuotaWindowKindFixed,
				windowStartMs: rec.WindowStartMs,
				windowEndMs:   rec.WindowEndMs,
				count:         rec.Count,
				windowHash:    rec.WindowHash,
			}
		case QuotaWindowKindLifetime:
			d.entries[ck] = &durableQuotaCounter{
				kind:       QuotaWindowKindLifetime,
				count:      rec.Count,
				windowHash: rec.WindowHash,
			}
		case QuotaWindowKindFirstUse:
			d.entries[ck] = &durableQuotaCounter{
				kind:             QuotaWindowKindFirstUse,
				windowStartMs:    rec.WindowStartMs,
				windowEndMs:      rec.WindowEndMs,
				count:            rec.Count,
				firstUseAnchorMs: rec.FirstUseAnchorMs,
				windowHash:       rec.WindowHash,
			}
		default:
			ts := slices.Clone(rec.Timestamps)
			slices.Sort(ts)
			if pruneNowMs > 0 && len(ts) > 0 {
				effectiveNowMs := max(pruneNowMs, ts[len(ts)-1])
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
	if parsed.ClockHighWaterMs < 0 {
		return durablePolicyMetaFile{}, fmt.Errorf("negative clockHighWaterMs %d", parsed.ClockHighWaterMs)
	}
	if parsed.RollbackLatchedEpoch > 0 && parsed.RollbackLatchedEpoch > parsed.RestoreEpoch {
		return durablePolicyMetaFile{}, fmt.Errorf("rollbackLatchedEpoch %d exceeds restoreEpoch %d", parsed.RollbackLatchedEpoch, parsed.RestoreEpoch)
	}
	if parsed.RollbackLatchedEpoch == 0 && parsed.RollbackReason != "" {
		return durablePolicyMetaFile{}, errors.New("rollbackReason present without rollbackLatchedEpoch")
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
	if parsed.ClockHighWaterMs < 0 {
		return durableQuotaStateFile{}, fmt.Errorf("negative clockHighWaterMs %d", parsed.ClockHighWaterMs)
	}
	seen := make(map[quotaCounterKey]struct{}, len(parsed.Entries))
	for i, rec := range parsed.Entries {
		scopeType := strings.TrimSpace(rec.ScopeType)
		if rec.ScopeType != scopeType {
			return durableQuotaStateFile{}, fmt.Errorf("entry[%d] has surrounding whitespace in scopeType %q", i, rec.ScopeType)
		}
		if scopeType == "" {
			scopeType = QuotaScopeTypeKey
		}
		var scopeID string
		switch scopeType {
		case QuotaScopeTypeKey:
			if strings.TrimSpace(rec.ScopeID) != rec.ScopeID || strings.TrimSpace(rec.KeyID) != rec.KeyID {
				return durableQuotaStateFile{}, fmt.Errorf("entry[%d] has surrounding whitespace in scopeId/keyId", i)
			}
			scopeID = rec.ScopeID
			if scopeID == "" {
				scopeID = rec.KeyID
			}
			if scopeID == "" {
				return durableQuotaStateFile{}, fmt.Errorf("entry[%d] has empty keyId/scopeId", i)
			}
			if !isValidPolicyIDField(scopeID) {
				return durableQuotaStateFile{}, fmt.Errorf("entry[%d] has invalid keyId/scopeId %q", i, scopeID)
			}
			if rec.KeyID != "" && rec.KeyID != scopeID {
				return durableQuotaStateFile{}, fmt.Errorf("entry[%d] keyId %q does not match scopeId %q", i, rec.KeyID, scopeID)
			}
		case QuotaScopeTypePool:
			if rec.KeyID != "" {
				return durableQuotaStateFile{}, fmt.Errorf("entry[%d] pool counter must not set keyId", i)
			}
			if !isValidRuleID(rec.ScopeID) {
				return durableQuotaStateFile{}, fmt.Errorf("entry[%d] has invalid pool scopeId %q", i, rec.ScopeID)
			}
			scopeID = rec.ScopeID
		default:
			return durableQuotaStateFile{}, fmt.Errorf("entry[%d] has unsupported scopeType %q", i, rec.ScopeType)
		}
		if strings.TrimSpace(rec.PolicyID) != rec.PolicyID || !isValidPolicyIDField(rec.PolicyID) {
			return durableQuotaStateFile{}, fmt.Errorf("entry[%d] has invalid policyId %q", i, rec.PolicyID)
		}
		if !isValidRuleID(rec.RuleID) {
			return durableQuotaStateFile{}, fmt.Errorf("entry[%d] has invalid ruleId %q", i, rec.RuleID)
		}
		ck := quotaCounterKey{scopeType: scopeType, scopeID: scopeID, policyID: rec.PolicyID, ruleID: rec.RuleID}
		if _, dup := seen[ck]; dup {
			return durableQuotaStateFile{}, fmt.Errorf("duplicate entry for (%q, %q, %q, %q)", scopeType, scopeID, rec.PolicyID, rec.RuleID)
		}
		seen[ck] = struct{}{}
		switch rec.Kind {
		case QuotaWindowKindFixed:
			if rec.WindowStartMs <= 0 || rec.WindowEndMs <= rec.WindowStartMs || rec.Count < 0 {
				return durableQuotaStateFile{}, fmt.Errorf("entry[%d] fixed window invalid", i)
			}
			if len(rec.Timestamps) > 0 || rec.DurationMs != 0 || rec.FirstUseAnchorMs != 0 {
				return durableQuotaStateFile{}, fmt.Errorf("entry[%d] fixed window has incompatible fields", i)
			}
		case QuotaWindowKindLifetime:
			if rec.WindowStartMs != 0 || rec.WindowEndMs != 0 || rec.Count < 0 {
				return durableQuotaStateFile{}, fmt.Errorf("entry[%d] lifetime window invalid", i)
			}
			if len(rec.Timestamps) > 0 || rec.DurationMs != 0 || rec.FirstUseAnchorMs != 0 {
				return durableQuotaStateFile{}, fmt.Errorf("entry[%d] lifetime window has incompatible fields", i)
			}
		case QuotaWindowKindFirstUse:
			if rec.FirstUseAnchorMs <= 0 || rec.WindowStartMs <= 0 || rec.WindowEndMs <= rec.WindowStartMs || rec.Count < 0 {
				return durableQuotaStateFile{}, fmt.Errorf("entry[%d] first_use window invalid", i)
			}
			if len(rec.Timestamps) > 0 || rec.DurationMs != 0 {
				return durableQuotaStateFile{}, fmt.Errorf("entry[%d] first_use window has rolling fields", i)
			}
		case QuotaWindowKindRolling:
			if rec.DurationMs <= 0 || rec.DurationMs > MaxQuotaWindowDurationMs {
				return durableQuotaStateFile{}, fmt.Errorf("entry[%d] rolling durationMs %d out of range", i, rec.DurationMs)
			}
			if rec.Count != 0 || rec.WindowStartMs != 0 || rec.WindowEndMs != 0 || rec.FirstUseAnchorMs != 0 {
				return durableQuotaStateFile{}, fmt.Errorf("entry[%d] rolling window has fixed/first_use fields", i)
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
		pendingRevisionSync:   d.pendingRevisionSync,
		rollbackLatched:       d.rollbackErr != "" || d.rollbackLatchedEpoch > 0,
		rollbackLatchedEpoch:  d.rollbackLatchedEpoch,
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
	case d.pendingRevisionSync:
		diag.errStr = d.pendingRevisionErr
		if diag.errStr == "" {
			diag.errStr = d.lastErr
		}
		if diag.errStr == "" {
			diag.errStr = "durable quota state revision sync pending"
		}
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
	if d.initFailed || d.metaFailed || d.pendingEpochReset || d.ledgerCorrupt || d.persistUncertain {
		if d.initErr != "" {
			return errors.New(d.initErr)
		}
		return errors.New("durable quota state is uncertain after persistence error")
	}
	if d.rollbackErr != "" {
		return errors.New(d.rollbackErr)
	}
	if err := d.verifyPinnedDirLocked(); err != nil {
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

func (d *durableQuotaState) isUnsafeForRetainPruneLocked() bool {
	if d == nil {
		return false
	}
	return d.initFailed ||
		d.pendingRevisionSync ||
		d.pendingEpochReset ||
		d.ledgerCorrupt ||
		d.persistUncertain ||
		d.metaFailed ||
		!d.metaUsable ||
		d.rollbackLatchedEpoch > 0 ||
		d.rollbackErr != ""
}

// checkAndSyncSnapshot enforces FC-02 anti-rollback against durable metadata
// and executes the deterministic two-file commit and recovery state machine.
func (d *durableQuotaState) checkAndSyncSnapshot(snap PolicySnapshot, nowMs int64) (runtimeReset bool, clockReset bool, isRollback bool, err error) {
	runtimeReset, clockReset, isRollback, _, err = d.checkAndSyncSnapshotWithRetain(snap, nowMs, nil, nil, nil)
	return runtimeReset, clockReset, isRollback, err
}

func (d *durableQuotaState) checkAndSyncSnapshotWithRetain(
	snap PolicySnapshot,
	nowMs int64,
	keepDurable map[quotaCounterKey]uint64,
	keepRuntime map[quotaCounterKey]uint64,
	retain *durableRetainIndex,
) (runtimeReset bool, clockReset bool, isRollback bool, allowRetainPrune bool, err error) {
	if d == nil {
		return false, false, false, true, nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return false, false, false, false, errors.New("durable quota state is closed")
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
			d.recordRollbackLocked(err, nowMs)
			return false, false, true, false, err
		}
		if snap.RestoreEpoch == d.restoreEpoch && snap.Revision < d.lastAppliedRevision {
			err := fmt.Errorf(
				"policy snapshot revision %d regressed below durable revision %d (restoreEpoch=%d)",
				snap.Revision, d.lastAppliedRevision, d.restoreEpoch,
			)
			d.recordRollbackLocked(err, nowMs)
			return false, false, true, false, err
		}
	}

	// State 4: Metadata / Lock / Directory failure must NEVER clear on restoreEpoch bump;
	// administrator must repair filesystem/lock and restart.
	if d.metaFailed || !d.metaUsable {
		return false, false, false, false, nil
	}
	// State 2 & State 3: Controlled recovery from initFailed states.
	if d.initFailed {
		if d.pendingEpochReset {
			// Interrupted epoch transition: recover when receiving a verified snapshot
			// with same scope and snap.RestoreEpoch >= d.restoreEpoch (or verified new scope).
			scopeChanged := !sameScope && d.hasDurableMeta && d.installationID != ""
			epochAdvanced := !sameScope || snap.RestoreEpoch > d.restoreEpoch
			doClockReset := epochAdvanced || scopeChanged
			emptyEntries := make(map[quotaCounterKey]*durableQuotaCounter)
			writeMeta := epochAdvanced || snap.Revision > d.lastAppliedRevision || !d.metaPersisted
			effectiveNowMs := nowMs
			nextLatchedEpoch := uint64(0)
			nextRollbackReason := ""
			if !epochAdvanced && !scopeChanged {
				effectiveNowMs = max(nowMs, d.clockHighWaterMs, d.updatedAtMs)
				nextLatchedEpoch = d.rollbackLatchedEpoch
				nextRollbackReason = d.rollbackErr
			}
			stateReplaced, pErr := d.persistLocked(
				snap.InstallationID, snap.Generation, snap.RestoreEpoch, snap.Revision,
				effectiveNowMs, effectiveNowMs, emptyEntries, writeMeta, nextLatchedEpoch, nextRollbackReason,
			)
			if pErr != nil {
				if stateReplaced {
					d.hasDurableMeta = true
					d.installationID = snap.InstallationID
					d.generation = snap.Generation
					d.restoreEpoch = snap.RestoreEpoch
					d.lastAppliedRevision = snap.Revision
					d.updatedAtMs = effectiveNowMs
					d.clockHighWaterMs = effectiveNowMs
					d.entries = emptyEntries
					d.entryCount = 0
					d.pendingEpochReset = false
					d.pendingRevisionSync = false
					d.pendingRevisionBarrier.Store(true)
					d.pendingRevisionErr = ""
					d.persistUncertain = true
					d.initFailed = true
					d.initErr = pErr.Error()
					d.lastErr = pErr.Error()
					if epochAdvanced || scopeChanged {
						d.rollbackErr = ""
						d.rollbackLatchedEpoch = 0
					}
					return true, doClockReset, false, false, pErr
				}
				d.lastErr = pErr.Error()
				return false, false, false, false, fmt.Errorf("recover pending durable epoch transition: %w", pErr)
			}
			d.hasDurableMeta = true
			d.installationID = snap.InstallationID
			d.generation = snap.Generation
			d.restoreEpoch = snap.RestoreEpoch
			d.lastAppliedRevision = snap.Revision
			d.updatedAtMs = effectiveNowMs
			d.clockHighWaterMs = effectiveNowMs
			d.entries = emptyEntries
			d.entryCount = 0
			d.pendingEpochReset = false
			d.pendingRevisionSync = false
			d.pendingRevisionErr = ""
			d.ledgerCorrupt = false
			d.persistUncertain = false
			d.initFailed = false
			d.initErr = ""
			// R1387-04 / R1387-07: clear rollback latch only on higher epoch or new scope.
			if epochAdvanced || scopeChanged {
				d.rollbackErr = ""
				d.rollbackLatchedEpoch = 0
			}
			if d.rollbackErr != "" {
				d.lastErr = d.rollbackErr
			} else {
				d.lastErr = ""
			}
			return true, doClockReset, false, !d.isUnsafeForRetainPruneLocked(), nil
		}

		// ledgerCorrupt or persistUncertain:
		if !sameScope && !d.hasDurableMeta {
			// Startup had corrupt/unreadable quota-state.json without policy-meta.json yet.
			// Record scope & anti-rollback HWM in policy-meta.json ONLY without wiping
			// quota-state.json or clearing ledgerCorrupt/initFailed.
			effectiveNowMs := max(nowMs, d.clockHighWaterMs, d.updatedAtMs)
			if err := d.persistMetaOnlyLocked(
				snap.InstallationID, snap.Generation, snap.RestoreEpoch, snap.Revision,
				effectiveNowMs, effectiveNowMs, d.rollbackLatchedEpoch, d.rollbackErr,
			); err != nil {
				if errors.Is(err, errDurablePostRenameSync) {
					d.hasDurableMeta = true
					d.metaPersisted = false
					d.installationID = snap.InstallationID
					d.generation = snap.Generation
					d.restoreEpoch = snap.RestoreEpoch
					d.lastAppliedRevision = snap.Revision
					d.updatedAtMs = effectiveNowMs
					d.clockHighWaterMs = effectiveNowMs
					d.pendingRevisionBarrier.Store(true)
					d.persistUncertain = true
					d.initFailed = true
					d.initErr = err.Error()
				}
				d.lastErr = err.Error()
				return false, false, false, false, fmt.Errorf("persist initial durable policy metadata: %w", err)
			}
			d.hasDurableMeta = true
			d.metaPersisted = true
			d.installationID = snap.InstallationID
			d.generation = snap.Generation
			d.restoreEpoch = snap.RestoreEpoch
			d.lastAppliedRevision = snap.Revision
			d.updatedAtMs = effectiveNowMs
			d.clockHighWaterMs = effectiveNowMs
			return false, false, false, false, nil
		}

		if sameScope && snap.RestoreEpoch == d.restoreEpoch {
			effectiveNowMs := max(nowMs, d.clockHighWaterMs, d.updatedAtMs)
			if d.pendingRevisionSync && !d.ledgerCorrupt {
				// R1387-11: Decouple same-epoch revision sync from FC-02 rollback / initFailed latch.
				// Catch up quota-state.json while preserving intact counters and keeping
				// initFailed / persistUncertain / rollback latch strictly intact.
				pruned := pruneDurableEntriesCopyWithRetain(d.entries, effectiveNowMs, nil, nil, nil)
				writeMeta := snap.Revision > d.lastAppliedRevision || !d.metaPersisted
				stateReplaced, pErr := d.persistLocked(
					d.installationID, d.generation, d.restoreEpoch, snap.Revision,
					effectiveNowMs, effectiveNowMs, pruned, writeMeta, d.rollbackLatchedEpoch, d.rollbackErr,
				)
				if pErr != nil {
					if stateReplaced {
						d.lastAppliedRevision = snap.Revision
						d.updatedAtMs = effectiveNowMs
						d.clockHighWaterMs = effectiveNowMs
						d.entries = pruned
						d.entryCount = len(pruned)
						d.pendingRevisionSync = false
						d.pendingRevisionErr = ""
						d.pendingRevisionBarrier.Store(true)
						d.persistUncertain = true
						d.initFailed = true
						d.initErr = pErr.Error()
					}
					d.lastErr = pErr.Error()
					return false, false, false, false, fmt.Errorf("sync durable quota revision under initFailed: %w", pErr)
				}
				d.lastAppliedRevision = snap.Revision
				d.updatedAtMs = effectiveNowMs
				d.clockHighWaterMs = effectiveNowMs
				d.entries = pruned
				d.entryCount = len(pruned)
				d.pendingRevisionSync = false
				d.pendingRevisionErr = ""
				if d.rollbackErr != "" {
					d.lastErr = d.rollbackErr
				} else {
					d.lastErr = d.initErr
				}
				return false, false, false, false, nil
			}
			// Same epoch under ledgerCorrupt/persistUncertain: advance policy-meta.json HWM
			// when Revision advances (or retry meta persistence), WITHOUT wiping disk or clearing initFailed!
			if snap.Revision > d.lastAppliedRevision || !d.metaPersisted {
				if err := d.persistMetaOnlyLocked(
					d.installationID, d.generation, d.restoreEpoch, snap.Revision,
					effectiveNowMs, effectiveNowMs, d.rollbackLatchedEpoch, d.rollbackErr,
				); err != nil {
					if errors.Is(err, errDurablePostRenameSync) {
						if snap.Revision > d.lastAppliedRevision {
							d.pendingRevisionBarrier.Store(true)
						}
						d.lastAppliedRevision = snap.Revision
						d.updatedAtMs = effectiveNowMs
						d.clockHighWaterMs = effectiveNowMs
						d.metaPersisted = false
						d.persistUncertain = true
						d.initFailed = true
						d.initErr = err.Error()
					}
					d.lastErr = err.Error()
					return false, false, false, false, fmt.Errorf("persist durable policy metadata: %w", err)
				}
				d.lastAppliedRevision = snap.Revision
				d.updatedAtMs = effectiveNowMs
				d.clockHighWaterMs = effectiveNowMs
			}
			return false, false, false, false, nil
		}

		// Explicit Administrator Recovery Boundary: strictly higher restoreEpoch
		// (or verified new (installationId, generation) scope).
		emptyEntries := make(map[quotaCounterKey]*durableQuotaCounter)
		stateReplaced, pErr := d.persistLocked(
			snap.InstallationID, snap.Generation, snap.RestoreEpoch, snap.Revision,
			nowMs, nowMs, emptyEntries, true, 0, "",
		)
		if pErr != nil {
			if stateReplaced {
				d.hasDurableMeta = true
				d.installationID = snap.InstallationID
				d.generation = snap.Generation
				d.restoreEpoch = snap.RestoreEpoch
				d.lastAppliedRevision = snap.Revision
				d.updatedAtMs = nowMs
				d.clockHighWaterMs = nowMs
				d.entries = emptyEntries
				d.entryCount = 0
				d.ledgerCorrupt = false
				d.pendingEpochReset = false
				d.pendingRevisionSync = false
				d.pendingRevisionBarrier.Store(true)
				d.pendingRevisionErr = ""
				d.persistUncertain = true
				d.initFailed = true
				d.initErr = pErr.Error()
				d.lastErr = pErr.Error()
				d.rollbackErr = ""
				d.rollbackLatchedEpoch = 0
				return true, true, false, false, pErr
			}
			d.lastErr = pErr.Error()
			return false, false, false, false, fmt.Errorf("recover durable quota ledger: %w", pErr)
		}
		d.hasDurableMeta = true
		d.metaPersisted = true
		d.installationID = snap.InstallationID
		d.generation = snap.Generation
		d.restoreEpoch = snap.RestoreEpoch
		d.lastAppliedRevision = snap.Revision
		d.updatedAtMs = nowMs
		d.clockHighWaterMs = nowMs
		d.entries = emptyEntries
		d.entryCount = 0
		d.ledgerCorrupt = false
		d.pendingEpochReset = false
		d.pendingRevisionSync = false
		d.pendingRevisionErr = ""
		d.persistUncertain = false
		d.initFailed = false
		d.initErr = ""
		d.rollbackErr = ""
		d.rollbackLatchedEpoch = 0
		d.lastErr = ""
		return true, true, false, !d.isUnsafeForRetainPruneLocked(), nil
	}
	if sameScope {
		if snap.RestoreEpoch > d.restoreEpoch {
			// Explicit restore transition: reset old epoch counters, clock high-water mark,
			// and rollback latch, and persist the new epoch.
			nextEntries := make(map[quotaCounterKey]*durableQuotaCounter)
			stateReplaced, pErr := d.persistLocked(
				snap.InstallationID, snap.Generation, snap.RestoreEpoch, snap.Revision,
				nowMs, nowMs, nextEntries, true, 0, "",
			)
			if pErr != nil {
				if stateReplaced {
					d.restoreEpoch = snap.RestoreEpoch
					d.lastAppliedRevision = snap.Revision
					d.updatedAtMs = nowMs
					d.clockHighWaterMs = nowMs
					d.entries = nextEntries
					d.entryCount = 0
					d.pendingRevisionSync = false
					d.pendingRevisionBarrier.Store(true)
					d.pendingRevisionErr = ""
					d.rollbackErr = ""
					d.rollbackLatchedEpoch = 0
					d.persistUncertain = true
					d.initFailed = true
					d.initErr = pErr.Error()
					d.lastErr = pErr.Error()
					return true, true, false, false, pErr
				}
				d.lastErr = pErr.Error()
				return false, false, false, false, fmt.Errorf("persist restoreEpoch transition: %w", pErr)
			}
			d.restoreEpoch = snap.RestoreEpoch
			d.lastAppliedRevision = snap.Revision
			d.updatedAtMs = nowMs
			d.clockHighWaterMs = nowMs
			d.entries = nextEntries
			d.entryCount = 0
			d.pendingRevisionSync = false
			d.pendingRevisionErr = ""
			d.rollbackErr = ""
			d.rollbackLatchedEpoch = 0
			d.lastErr = ""
			return true, true, false, !d.isUnsafeForRetainPruneLocked(), nil
		}
		canRetain := !d.isUnsafeForRetainPruneLocked()
		effectiveNowMs := max(nowMs, d.clockHighWaterMs, d.updatedAtMs)
		var (
			pruned           map[quotaCounterKey]*durableQuotaCounter
			needPrunePersist bool
		)
		if canRetain && retain != nil {
			pruned = pruneDurableEntriesCopyWithRetain(d.entries, effectiveNowMs, keepDurable, keepRuntime, retain)
			needPrunePersist = len(pruned) < len(d.entries)
		}
		if snap.Revision == d.lastAppliedRevision && !d.pendingRevisionSync && !needPrunePersist {
			if !d.metaPersisted {
				if err := d.persistMetaOnlyLocked(
					d.installationID, d.generation, d.restoreEpoch, d.lastAppliedRevision,
					effectiveNowMs, effectiveNowMs, d.rollbackLatchedEpoch, d.rollbackErr,
				); err != nil {
					if errors.Is(err, errDurablePostRenameSync) {
						d.updatedAtMs = effectiveNowMs
						d.clockHighWaterMs = effectiveNowMs
						d.metaPersisted = false
						d.persistUncertain = true
						d.initFailed = true
						d.initErr = err.Error()
					}
					d.lastErr = err.Error()
					return false, false, false, false, fmt.Errorf("persist durable policy metadata: %w", err)
				}
				d.updatedAtMs = effectiveNowMs
			}
			if effectiveNowMs > d.clockHighWaterMs {
				d.clockHighWaterMs = effectiveNowMs
			}
			return false, false, false, canRetain, nil
		}
		// Monotonic revision advance (or catching up pendingRevisionSync) within the same epoch:
		// preserve active counters and persist revision + monotonic clockHighWaterMs.
		if pruned == nil {
			if canRetain && retain != nil {
				pruned = pruneDurableEntriesCopyWithRetain(d.entries, effectiveNowMs, keepDurable, keepRuntime, retain)
			} else {
				pruned = pruneDurableEntriesCopyWithRetain(d.entries, effectiveNowMs, nil, nil, nil)
			}
		}
		writeMeta := snap.Revision > d.lastAppliedRevision || !d.metaPersisted
		stateReplaced, pErr := d.persistLocked(
			d.installationID, d.generation, d.restoreEpoch, snap.Revision,
			effectiveNowMs, effectiveNowMs, pruned, writeMeta, d.rollbackLatchedEpoch, d.rollbackErr,
		)
		if pErr != nil {
			if stateReplaced {
				d.lastAppliedRevision = snap.Revision
				d.updatedAtMs = effectiveNowMs
				d.clockHighWaterMs = effectiveNowMs
				d.entries = pruned
				d.entryCount = len(pruned)
				d.pendingRevisionSync = false
				d.pendingRevisionBarrier.Store(true)
				d.pendingRevisionErr = ""
				d.persistUncertain = true
				d.initFailed = true
				d.initErr = pErr.Error()
				d.lastErr = pErr.Error()
				return false, false, false, false, pErr
			}
			d.lastErr = pErr.Error()
			return false, false, false, false, fmt.Errorf("persist durable snapshot revision: %w", pErr)
		}
		d.lastAppliedRevision = snap.Revision
		d.updatedAtMs = effectiveNowMs
		d.clockHighWaterMs = effectiveNowMs
		d.entries = pruned
		d.entryCount = len(pruned)
		d.pendingRevisionSync = false
		d.pendingRevisionErr = ""
		// R1387-04 / R1387-07: NEVER clear d.rollbackErr on same-epoch revision advance.
		if d.rollbackErr == "" {
			d.lastErr = ""
		} else {
			d.lastErr = d.rollbackErr
		}
		return false, false, false, canRetain, nil
	}

	// First initialization or verified new (installationId, generation) scope.
	scopeChanged := d.hasDurableMeta && d.installationID != ""
	nextEntries := make(map[quotaCounterKey]*durableQuotaCounter)
	stateReplaced, pErr := d.persistLocked(
		snap.InstallationID, snap.Generation, snap.RestoreEpoch, snap.Revision,
		nowMs, nowMs, nextEntries, true, 0, "",
	)
	if pErr != nil {
		if stateReplaced {
			d.hasDurableMeta = true
			d.installationID = snap.InstallationID
			d.generation = snap.Generation
			d.restoreEpoch = snap.RestoreEpoch
			d.lastAppliedRevision = snap.Revision
			d.updatedAtMs = nowMs
			d.clockHighWaterMs = nowMs
			d.entries = nextEntries
			d.entryCount = 0
			d.pendingRevisionSync = false
			d.pendingRevisionBarrier.Store(true)
			d.pendingRevisionErr = ""
			d.rollbackErr = ""
			d.rollbackLatchedEpoch = 0
			d.persistUncertain = true
			d.initFailed = true
			d.initErr = pErr.Error()
			d.lastErr = pErr.Error()
			return scopeChanged, scopeChanged, false, false, pErr
		}
		d.lastErr = pErr.Error()
		return false, false, false, false, fmt.Errorf("persist initial durable scope: %w", pErr)
	}
	d.hasDurableMeta = true
	d.installationID = snap.InstallationID
	d.generation = snap.Generation
	d.restoreEpoch = snap.RestoreEpoch
	d.lastAppliedRevision = snap.Revision
	d.updatedAtMs = nowMs
	d.clockHighWaterMs = nowMs
	d.entries = nextEntries
	d.entryCount = 0
	d.pendingRevisionSync = false
	d.pendingRevisionErr = ""
	d.rollbackErr = ""
	d.rollbackLatchedEpoch = 0
	d.lastErr = ""
	return scopeChanged, scopeChanged, false, !d.isUnsafeForRetainPruneLocked(), nil
}

func activeRollingSlice(ts []int64, windowStartMs int64) []int64 {
	first := 0
	for first < len(ts) && ts[first] < windowStartMs {
		first++
	}
	return ts[first:]
}

func (d *durableQuotaState) evaluateRuleLocked(
	ck quotaCounterKey,
	cr compiledQuotaRule,
	window ResolvedQuotaWindow,
	evalNowMs int64,
	policyRevision int64,
	poolID string,
) (used int64, violation *quotaViolation) {
	st := d.entries[ck]
	switch cr.rule.Window.Kind {
	case QuotaWindowKindRolling:
		var active []int64
		if st != nil && sameQuotaWindowSpec(st.kind, st.windowHash, cr) {
			window, evalNowMs = clampRollingHighWater(st.timestamps, cr, window, evalNowMs)
			active = activeRollingSlice(st.timestamps, window.StartMs)
		}
		used = int64(len(active))
		if used >= cr.rule.Limit {
			return used, &quotaViolation{
				poolID:         poolID,
				ruleID:         cr.rule.RuleID,
				policyRevision: policyRevision,
				durability:     cr.rule.Durability,
				limit:          cr.rule.Limit,
				used:           used,
				windowStartMs:  window.StartMs,
				windowEndMs:    window.EndMs,
				retryAfter:     quotaRetryAfterSecondsRolling(active, cr.rule.Limit, cr.rule.Window.DurationMs, evalNowMs),
				requestedModel: cr.rule.ModelSelector,
			}
		}
		return used, nil
	case QuotaWindowKindLifetime:
		if st != nil && sameQuotaWindowSpec(st.kind, st.windowHash, cr) {
			used = st.count
		}
		if used >= cr.rule.Limit {
			return used, &quotaViolation{
				poolID:         poolID,
				ruleID:         cr.rule.RuleID,
				policyRevision: policyRevision,
				durability:     cr.rule.Durability,
				limit:          cr.rule.Limit,
				used:           used,
				windowStartMs:  window.StartMs,
				windowEndMs:    window.EndMs,
				retryAfter:     0,
				requestedModel: cr.rule.ModelSelector,
			}
		}
		return used, nil
	case QuotaWindowKindFirstUse:
		if st != nil && sameQuotaWindowSpec(st.kind, st.windowHash, cr) {
			window, evalNowMs = clampFixedHighWaterWindow(st.windowStartMs, st.windowEndMs, st.firstUseAnchorMs, cr, window, evalNowMs)
			if st.windowStartMs == window.StartMs && st.windowEndMs == window.EndMs {
				used = st.count
			}
		}
		if used >= cr.rule.Limit {
			return used, &quotaViolation{
				poolID:         poolID,
				ruleID:         cr.rule.RuleID,
				policyRevision: policyRevision,
				durability:     cr.rule.Durability,
				limit:          cr.rule.Limit,
				used:           used,
				windowStartMs:  window.StartMs,
				windowEndMs:    window.EndMs,
				retryAfter:     quotaRetryAfterSecondsFixed(window.EndMs, evalNowMs),
				requestedModel: cr.rule.ModelSelector,
			}
		}
		return used, nil
	default:
		// Fixed / calendar window.
		if st != nil && sameQuotaWindowSpec(st.kind, st.windowHash, cr) {
			window, evalNowMs = clampFixedHighWaterWindow(st.windowStartMs, st.windowEndMs, 0, cr, window, evalNowMs)
			if st.windowStartMs == window.StartMs && st.windowEndMs == window.EndMs {
				used = st.count
			}
		}
		if used >= cr.rule.Limit {
			return used, &quotaViolation{
				poolID:         poolID,
				ruleID:         cr.rule.RuleID,
				policyRevision: policyRevision,
				durability:     cr.rule.Durability,
				limit:          cr.rule.Limit,
				used:           used,
				windowStartMs:  window.StartMs,
				windowEndMs:    window.EndMs,
				retryAfter:     quotaRetryAfterSecondsFixed(window.EndMs, evalNowMs),
				requestedModel: cr.rule.ModelSelector,
			}
		}
		return used, nil
	}
}

// commitPlansLocked stages increments for all crash_durable rules in plans (personal + pools),
// atomically writes quota-state.json, and commits the updated map in memory
// only after durable disk persistence succeeds (or matches disk on post-rename
// syncDirectory uncertainty).
func (d *durableQuotaState) commitPlansLocked(plans []quotaRulePlan, commitNowMs int64) error {
	persistNowMs := max(commitNowMs, d.clockHighWaterMs, d.updatedAtMs)
	for _, p := range plans {
		if p.compiled.rule.Durability == QuotaDurabilityCrashDurable && p.evalNowMs > persistNowMs {
			persistNowMs = p.evalNowMs
		}
	}
	nextEntries := pruneDurableEntriesCopyWithRetain(d.entries, persistNowMs, nil, nil, nil)
	for _, p := range plans {
		if p.compiled.rule.Durability != QuotaDurabilityCrashDurable {
			continue
		}
		ck := p.counterKey
		prev := d.entries[ck]
		sameSpec := prev != nil && sameQuotaWindowSpec(prev.kind, prev.windowHash, p.compiled)
		planNowMs := p.evalNowMs
		if planNowMs == 0 {
			planNowMs = commitNowMs
		}
		switch p.compiled.rule.Window.Kind {
		case QuotaWindowKindRolling:
			var nextTS []int64
			if sameSpec {
				win, effNowMs := clampRollingHighWater(prev.timestamps, p.compiled, p.window, planNowMs)
				active := activeRollingSlice(prev.timestamps, win.StartMs)
				nextTS = make([]int64, len(active)+1)
				copy(nextTS, active)
				nextTS[len(active)] = effNowMs
				if n := len(nextTS); n >= 2 && nextTS[n-1] < nextTS[n-2] {
					slices.Sort(nextTS)
				}
			} else {
				nextTS = []int64{planNowMs}
			}
			nextEntries[ck] = &durableQuotaCounter{
				kind:       QuotaWindowKindRolling,
				durationMs: p.compiled.rule.Window.DurationMs,
				timestamps: nextTS,
				windowHash: p.compiled.windowHash,
			}
		case QuotaWindowKindLifetime:
			nextCount := int64(1)
			if sameSpec {
				nextCount = prev.count + 1
			}
			nextEntries[ck] = &durableQuotaCounter{
				kind:       QuotaWindowKindLifetime,
				count:      nextCount,
				windowHash: p.compiled.windowHash,
			}
		case QuotaWindowKindFirstUse:
			win := p.window
			anchor := p.firstUseAnchor
			nextCount := int64(1)
			if sameSpec {
				if prev.windowStartMs > 0 && prev.firstUseAnchorMs > 0 {
					anchor = prev.firstUseAnchorMs
				}
				win, _ = clampFixedHighWaterWindow(prev.windowStartMs, prev.windowEndMs, anchor, p.compiled, win, planNowMs)
				if prev.windowStartMs == win.StartMs && prev.windowEndMs == win.EndMs {
					nextCount = prev.count + 1
				}
			}
			nextEntries[ck] = &durableQuotaCounter{
				kind:             QuotaWindowKindFirstUse,
				windowStartMs:    win.StartMs,
				windowEndMs:      win.EndMs,
				count:            nextCount,
				firstUseAnchorMs: anchor,
				windowHash:       p.compiled.windowHash,
			}
		default:
			win := p.window
			nextCount := int64(1)
			if sameSpec {
				win, _ = clampFixedHighWaterWindow(prev.windowStartMs, prev.windowEndMs, 0, p.compiled, win, planNowMs)
				if prev.windowStartMs == win.StartMs && prev.windowEndMs == win.EndMs {
					nextCount = prev.count + 1
				}
			}
			nextEntries[ck] = &durableQuotaCounter{
				kind:          QuotaWindowKindFixed,
				windowStartMs: win.StartMs,
				windowEndMs:   win.EndMs,
				count:         nextCount,
				windowHash:    p.compiled.windowHash,
			}
		}
	}

	stateReplaced, err := d.persistLocked(
		d.installationID, d.generation, d.restoreEpoch, d.lastAppliedRevision,
		persistNowMs, persistNowMs, nextEntries, false, d.rollbackLatchedEpoch, d.rollbackErr,
	)
	if err != nil {
		if stateReplaced {
			d.entries = nextEntries
			d.entryCount = len(nextEntries)
			d.updatedAtMs = persistNowMs
			d.clockHighWaterMs = persistNowMs
			d.persistUncertain = true
			d.initFailed = true
			d.initErr = err.Error()
		}
		d.lastErr = err.Error()
		return err
	}
	d.entries = nextEntries
	d.entryCount = len(nextEntries)
	d.updatedAtMs = persistNowMs
	d.clockHighWaterMs = persistNowMs
	d.lastErr = ""
	return nil
}

func pruneDurableEntriesCopy(src map[quotaCounterKey]*durableQuotaCounter, nowMs int64) map[quotaCounterKey]*durableQuotaCounter {
	return pruneDurableEntriesCopyWithRetain(src, nowMs, nil, nil, nil)
}

func pruneDurableEntriesCopyWithRetain(
	src map[quotaCounterKey]*durableQuotaCounter,
	nowMs int64,
	keepDurable map[quotaCounterKey]uint64,
	keepRuntime map[quotaCounterKey]uint64,
	retain *durableRetainIndex,
) map[quotaCounterKey]*durableQuotaCounter {
	out := make(map[quotaCounterKey]*durableQuotaCounter, len(src))
	for ck, c := range src {
		if c == nil {
			continue
		}
		if ck.scopeType == "" {
			ck.scopeType = QuotaScopeTypeKey
		}
		if retain != nil {
			if wantHash, activeDurable := keepDurable[ck]; activeDurable {
				if c.windowHash != 0 && wantHash != 0 && c.windowHash != wantHash {
					continue
				}
			} else if _, activeRuntime := keepRuntime[ck]; activeRuntime {
				continue
			} else if !retain.shouldRetain(ck) {
				continue
			}
		}
		switch c.kind {
		case QuotaWindowKindFixed:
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
		case QuotaWindowKindLifetime:
			out[ck] = &durableQuotaCounter{
				kind:       QuotaWindowKindLifetime,
				count:      c.count,
				windowHash: c.windowHash,
			}
		case QuotaWindowKindFirstUse:
			// Never drop first_use counters on window rollover; preserve immutable firstUseAnchorMs.
			out[ck] = &durableQuotaCounter{
				kind:             QuotaWindowKindFirstUse,
				windowStartMs:    c.windowStartMs,
				windowEndMs:      c.windowEndMs,
				count:            c.count,
				firstUseAnchorMs: c.firstUseAnchorMs,
				windowHash:       c.windowHash,
			}
		case QuotaWindowKindRolling:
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
	clockHighWaterMs int64,
	rollbackLatchedEpoch uint64,
	rollbackReason string,
) error {
	if err := d.verifyPinnedDirLocked(); err != nil {
		return err
	}
	metaPath := d.metaFilePath()
	if err := verifyRegularFileNotSymlink(metaPath); err != nil {
		return err
	}
	encodedMeta, err := encodeDurablePolicyMeta(
		installationID, generation, restoreEpoch, lastAppliedRevision,
		updatedAtMs, clockHighWaterMs, rollbackLatchedEpoch, rollbackReason,
	)
	if err != nil {
		return err
	}
	if err := writeAtomicFileNoFollow(d.dir, durablePolicyMetaFileName, metaPath, encodedMeta, d.dirID, d.beforeMetaRename); err != nil {
		return err
	}
	if err := d.syncDirectory(d.dir); err != nil {
		d.metaPersisted = false
		return fmt.Errorf("%w: sync durable state directory: %w", errDurablePostRenameSync, err)
	}
	d.metaPersisted = true
	return nil
}

func encodeDurablePolicyMeta(
	installationID string,
	generation string,
	restoreEpoch uint64,
	lastAppliedRevision int64,
	updatedAtMs int64,
	clockHighWaterMs int64,
	rollbackLatchedEpoch uint64,
	rollbackReason string,
) ([]byte, error) {
	if rollbackLatchedEpoch == 0 {
		rollbackReason = ""
	} else {
		rollbackReason = truncateUTF8Bytes(rollbackReason, maxPersistedRollbackReasonBytes)
	}
	meta := durablePolicyMetaFile{
		SchemaVersion:        durablePolicyMetaSchemaVersion,
		InstallationID:       installationID,
		Generation:           generation,
		RestoreEpoch:         restoreEpoch,
		LastAppliedRevision:  lastAppliedRevision,
		UpdatedAtMs:          updatedAtMs,
		ClockHighWaterMs:     clockHighWaterMs,
		RollbackLatchedEpoch: rollbackLatchedEpoch,
		RollbackReason:       rollbackReason,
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
	clockHighWaterMs int64,
	entries map[quotaCounterKey]*durableQuotaCounter,
	writeMeta bool,
	rollbackLatchedEpoch uint64,
	rollbackReason string,
) (stateReplaced bool, err error) {
	if err := d.verifyPinnedDirLocked(); err != nil {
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
		scopeType := ck.scopeType
		if scopeType == "" {
			scopeType = QuotaScopeTypeKey
		}
		rec := durableQuotaCounterRecord{
			ScopeType:  scopeType,
			ScopeID:    ck.scopeID,
			PolicyID:   ck.policyID,
			RuleID:     ck.ruleID,
			Kind:       c.kind,
			WindowHash: c.windowHash,
		}
		if scopeType == QuotaScopeTypeKey {
			rec.KeyID = ck.scopeID
		}
		switch c.kind {
		case QuotaWindowKindFixed:
			rec.WindowStartMs = c.windowStartMs
			rec.WindowEndMs = c.windowEndMs
			rec.Count = c.count
		case QuotaWindowKindLifetime:
			rec.Count = c.count
		case QuotaWindowKindFirstUse:
			rec.WindowStartMs = c.windowStartMs
			rec.WindowEndMs = c.windowEndMs
			rec.Count = c.count
			rec.FirstUseAnchorMs = c.firstUseAnchorMs
		default:
			rec.DurationMs = c.durationMs
			rec.Timestamps = c.timestamps
		}
		records = append(records, rec)
	}
	slices.SortFunc(records, func(a, b durableQuotaCounterRecord) int {
		if c := cmp.Compare(a.ScopeType, b.ScopeType); c != 0 {
			return c
		}
		if c := cmp.Compare(a.ScopeID, b.ScopeID); c != 0 {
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
		ClockHighWaterMs:    clockHighWaterMs,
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
		encodedMeta, err = encodeDurablePolicyMeta(
			installationID, generation, restoreEpoch, lastAppliedRevision,
			updatedAtMs, clockHighWaterMs, rollbackLatchedEpoch, rollbackReason,
		)
		if err != nil {
			return false, err
		}
	}

	metaRenamed := false
	if len(encodedMeta) > 0 {
		if err := writeAtomicFileNoFollow(d.dir, durablePolicyMetaFileName, metaPath, encodedMeta, d.dirID, d.beforeMetaRename); err != nil {
			return false, err
		}
		metaRenamed = true
		if d.afterMetaRenameBeforeStateRename != nil {
			if err := d.afterMetaRenameBeforeStateRename(); err != nil {
				d.metaPersisted = false
				d.recordPartialMetaRenameLocked(
					installationID, generation, restoreEpoch, lastAppliedRevision,
					updatedAtMs, clockHighWaterMs, rollbackLatchedEpoch, rollbackReason, err,
				)
				return false, err
			}
		}
	}

	if err := writeAtomicFileNoFollow(d.dir, durableQuotaStateFileName, statePath, encodedState, d.dirID, d.beforeStateRename); err != nil {
		if metaRenamed {
			d.metaPersisted = false
			d.recordPartialMetaRenameLocked(
				installationID, generation, restoreEpoch, lastAppliedRevision,
				updatedAtMs, clockHighWaterMs, rollbackLatchedEpoch, rollbackReason, err,
			)
		}
		return false, err
	}
	// Disk quota-state.json is now atomically replaced.
	d.stateBytes = int64(len(encodedState))
	d.entryCount = len(entries)

	if d.afterStateRenameBeforeDirSync != nil {
		if err := d.afterStateRenameBeforeDirSync(); err != nil {
			d.metaPersisted = false
			return true, fmt.Errorf("%w: %w", errDurablePostRenameSync, err)
		}
	}
	if err := d.syncDirectory(d.dir); err != nil {
		d.metaPersisted = false
		return true, fmt.Errorf("%w: sync durable state directory: %w", errDurablePostRenameSync, err)
	}
	if metaRenamed {
		d.metaPersisted = true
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
	clockHighWaterMs int64,
	rollbackLatchedEpoch uint64,
	rollbackReason string,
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
		d.clockHighWaterMs = clockHighWaterMs
		d.rollbackLatchedEpoch = rollbackLatchedEpoch
		d.rollbackErr = rollbackReason
		d.pendingRevisionSync = false
		d.pendingRevisionBarrier.Store(true)
		d.pendingRevisionErr = ""
		d.ledgerCorrupt = true
		d.initFailed = true
		d.initErr = cause.Error()
		d.lastErr = cause.Error()
	case restoreEpoch > d.restoreEpoch:
		d.restoreEpoch = restoreEpoch
		d.lastAppliedRevision = lastAppliedRevision
		d.updatedAtMs = updatedAtMs
		d.clockHighWaterMs = clockHighWaterMs
		d.rollbackLatchedEpoch = rollbackLatchedEpoch
		d.rollbackErr = rollbackReason
		d.pendingRevisionSync = false
		d.pendingRevisionBarrier.Store(true)
		d.pendingRevisionErr = ""
		d.pendingEpochReset = true
		d.initFailed = true
		d.initErr = cause.Error()
		d.lastErr = cause.Error()
	case restoreEpoch == d.restoreEpoch && lastAppliedRevision > d.lastAppliedRevision:
		d.lastAppliedRevision = lastAppliedRevision
		if updatedAtMs > d.updatedAtMs {
			d.updatedAtMs = updatedAtMs
		}
		if clockHighWaterMs > d.clockHighWaterMs {
			d.clockHighWaterMs = clockHighWaterMs
		}
		d.pendingRevisionSync = true
		d.pendingRevisionBarrier.Store(true)
		d.pendingRevisionErr = cause.Error()
		d.lastErr = cause.Error()
	default:
		if updatedAtMs > d.updatedAtMs {
			d.updatedAtMs = updatedAtMs
		}
		if clockHighWaterMs > d.clockHighWaterMs {
			d.clockHighWaterMs = clockHighWaterMs
		}
		if d.pendingRevisionSync {
			d.pendingRevisionErr = cause.Error()
		}
		d.lastErr = cause.Error()
	}
}

func writeAtomicFileNoFollow(dir, baseName, destPath string, encoded []byte, expectedID durableDirIdentity, beforeRename func() error) error {
	if !expectedID.isZero() {
		if err := verifyDirIdentityMatches(dir, expectedID); err != nil {
			return err
		}
	} else if err := verifyDirNoFollow(dir); err != nil {
		return err
	}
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

	if !expectedID.isZero() {
		if err := verifyDirIdentityMatches(dir, expectedID); err != nil {
			return err
		}
	} else if err := verifyDirNoFollow(dir); err != nil {
		return err
	}
	if err := verifyRegularFileNotSymlink(destPath); err != nil {
		return err
	}
	if beforeRename != nil {
		if err := beforeRename(); err != nil {
			return err
		}
		if !expectedID.isZero() {
			if err := verifyDirIdentityMatches(dir, expectedID); err != nil {
				return err
			}
		} else if err := verifyDirNoFollow(dir); err != nil {
			return err
		}
		if err := verifyRegularFileNotSymlink(destPath); err != nil {
			return err
		}
	}
	if err := renameFileAtomic(tmpPath, destPath); err != nil {
		return fmt.Errorf("rename durable state file: %w", err)
	}
	cleanupTmp = false
	return nil
}
