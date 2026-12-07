package upgrade

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/maintenancebundle"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/upgrade/copyinmarker"
)

const (
	// minWALHeadroomBytes enforces a conservative 64 MiB floor for SQLite WAL
	// and migration headroom when sourceBytes is small.
	minWALHeadroomBytes int64 = 64 * 1024 * 1024

	// overlayMergeAvailableToleranceBytes is the maximum raw available-space
	// delta (256 MiB) under which an overlayfs pool with matching total capacity
	// is conservatively merged with another pool as sharing one host filesystem.
	overlayMergeAvailableToleranceBytes int64 = 256 * 1024 * 1024

	// maxBackupManifestBytes bounds the size of a backup bundle manifest read
	// when checking whether a matching backup already exists for the source.
	maxBackupManifestBytes int64 = 16 << 20
)

type fsInfo struct {
	devID     uint64
	available int64
	total     int64
	fsType    string
	hasDevID  bool
}

type roleProbe struct {
	role string
	dir  string
	fs   fsInfo
}

type diskPool struct {
	roles            []string
	roleSet          map[string]bool
	devIDs           map[uint64]struct{}
	dirs             []string
	hasDevID         bool
	hasOverlay       bool
	mergedOverlay    bool
	available        int64
	total            int64
	reclaimableBytes int64
	requiredBytes    int64
	peakStage        string
}

type diskStage struct {
	name    string
	target  int64
	bundle  int64
	scratch int64
}

var (
	platformFSProbe        = probeFSInfo
	platformAvailableBytes = availableBytes
	filesystemIdentity     = copyinmarker.Identity
)

// diskCheck probes target, bundle, and scratch volumes, groups roles sharing
// one underlying filesystem (including a conservative overlayfs heuristic), and
// verifies that every capacity pool can sustain the peak concurrent footprint
// across all upgrade stages. A probe that fails is always blocking: an
// unmeasured volume is never assumed to be large enough.
//
// The measured directory is never the working directory. An empty target falls
// back to the configured scratch directory, and then to the OS temporary
// directory; neither is the process cwd.
func diskCheck(sourceBytes int64, sourceRoot string, targetDir string, bundleDir string, options Options, snapshot *Snapshot, sourceHasNonEmptyWAL bool) (Check, bool) {
	trimmedTarget := strings.TrimSpace(targetDir)
	effectiveTarget, defaultedTarget := diskTarget(trimmedTarget, options.ScratchDir)
	effectiveScratch, _ := diskTarget("", options.ScratchDir)
	effectiveBundle := strings.TrimSpace(bundleDir)
	if effectiveBundle == "" {
		if trimmedTarget != "" {
			effectiveBundle = DefaultBundleDirectory(trimmedTarget)
		} else {
			effectiveBundle = DefaultBundleDirectory(effectiveTarget)
		}
	}

	targetReady := false
	if options.ReconcileTargetReady && trimmedTarget != "" {
		if info, err := os.Lstat(TargetDatabasePath(trimmedTarget)); err == nil && info.Mode().IsRegular() && info.Size() > 0 {
			targetReady = true
		}
	}

	sourceNeedsScratch := sourceHasNonEmptyWAL || (strings.TrimSpace(sourceRoot) != "" && dbNeedsSnapshotScratch(SourceDatabasePath(sourceRoot)))
	needsReconcileScratch := sourceNeedsScratch
	if targetReady {
		needsReconcileScratch = sourceNeedsScratch || dbNeedsSnapshotScratch(TargetDatabasePath(trimmedTarget))
	}

	backupExists := !targetReady && backupAlreadyExistsForSource(effectiveBundle, sourceRoot)
	stages, scratchRolePeak := diskStagesForUpgrade(sourceBytes, targetReady, backupExists, needsReconcileScratch)

	volumeSuffix := ""
	if defaultedTarget {
		volumeSuffix = "; targetVolume=scratch (no --target-dir given)"
	}

	probeFS := func(dir string) (fsInfo, error) {
		if options.AvailableBytes != nil {
			avail, err := options.AvailableBytes(dir)
			if err != nil {
				return fsInfo{}, err
			}
			info := fsInfo{available: avail}
			if id, idErr := filesystemIdentity(canonicalPath(dir)); idErr == nil && id.Device != 0 {
				info.devID = id.Device
				info.hasDevID = true
			}
			return info, nil
		}
		return platformFSProbe(dir)
	}

	// Probe all three roles regardless of targetReady so every volume in the
	// upgrade pipeline is measured and fail-closed on probe failure.
	roleDirs := []struct {
		role string
		dir  string
	}{
		{role: "target", dir: nearestExistingDir(effectiveTarget)},
		{role: "bundle", dir: nearestExistingDir(effectiveBundle)},
		{role: "scratch", dir: nearestExistingDir(effectiveScratch)},
	}
	probes := make([]roleProbe, 0, len(roleDirs))
	for _, entry := range roleDirs {
		info, err := probeFS(entry.dir)
		if err != nil {
			reqFallback := stagePeakForRole(stages, entry.role)
			return Check{
				Name: CheckDisk, Status: StatusBlocked, Code: CodeDiskProbeFailed,
				Detail: fmt.Sprintf("requiredBytes=%d scratchRequiredBytes=%d availableBytes=unavailable (%s): %s; sourceBytes=%d%s",
					reqFallback, scratchRolePeak, entry.role, rootCause(err), sourceBytes, volumeSuffix),
			}, true
		}
		probes = append(probes, roleProbe{role: entry.role, dir: entry.dir, fs: info})
	}

	pools := groupDiskPools(probes)

	// Credit back temporary snapshot bytes that Preflight currently holds inside
	// scratchDir (only on real/platform probes, matching OS statfs occupancy).
	if options.AvailableBytes == nil && snapshot != nil && snapshot.Dir() != "" {
		if reclaimable := snapshot.Bytes(); reclaimable > 0 {
			snapDir := nearestExistingDir(snapshot.Dir())
			if snapFS, snapErr := probeFS(snapDir); snapErr == nil {
				creditReclaimableSnapshotBytes(pools, snapDir, snapFS, reclaimable)
			}
		}
	}

	blocked := false
	var limiting *diskPool
	var maxDeficit int64 = -1
	var targetPool *diskPool

	for _, pool := range pools {
		for _, stage := range stages {
			need := poolStageBytes(pool, stage)
			if need > pool.requiredBytes || pool.peakStage == "" {
				pool.requiredBytes = need
				pool.peakStage = stage.name
			}
		}
		if pool.roleSet["target"] && targetPool == nil {
			targetPool = pool
		}
		effectiveAvail := addClampInt64(pool.available, pool.reclaimableBytes)
		if effectiveAvail < pool.requiredBytes {
			blocked = true
			deficit := pool.requiredBytes - effectiveAvail
			if deficit > maxDeficit {
				maxDeficit = deficit
				limiting = pool
			}
		}
	}

	summaryPool := limiting
	if summaryPool == nil {
		summaryPool = targetPool
	}
	if summaryPool == nil && len(pools) > 0 {
		summaryPool = pools[0]
	}

	summaryReq := int64(0)
	summaryAvail := int64(0)
	if summaryPool != nil {
		summaryReq = summaryPool.requiredBytes
		summaryAvail = addClampInt64(summaryPool.available, summaryPool.reclaimableBytes)
	}

	poolParts := make([]string, 0, len(pools))
	for _, pool := range pools {
		effectiveAvail := addClampInt64(pool.available, pool.reclaimableBytes)
		part := fmt.Sprintf("pool[%s] required=%d available=%d peakStage=%s",
			strings.Join(pool.roles, ","), pool.requiredBytes, effectiveAvail, pool.peakStage)
		if effectiveAvail < pool.requiredBytes {
			part += fmt.Sprintf(" short=%d", pool.requiredBytes-effectiveAvail)
		}
		if pool.mergedOverlay {
			part += " merged=overlay"
		}
		poolParts = append(poolParts, part)
	}

	detail := fmt.Sprintf("requiredBytes=%d availableBytes=%d; sourceBytes=%d scratchRequiredBytes=%d; pools: %s%s",
		summaryReq, summaryAvail, sourceBytes, scratchRolePeak, strings.Join(poolParts, ", "), volumeSuffix)
	if blocked {
		detail += "; free disk space or pass --scratch-dir on a separate volume"
		return Check{Name: CheckDisk, Status: StatusBlocked, Code: CodeDiskInsufficient, Detail: detail}, true
	}
	return Check{Name: CheckDisk, Status: StatusPass, Detail: detail}, false
}

func diskStagesForUpgrade(sourceBytes int64, targetReady bool, backupExists bool, needsReconcileScratch bool) ([]diskStage, int64) {
	if targetReady {
		// Reconcile-only mode: target and backup are already materialized; reserve
		// small verdict/WAL headroom on target and 1x scratch only when either store
		// requires a scratch snapshot (non-empty WAL or zero-byte main DB).
		targetHeadroom := ceilFifth(sourceBytes)
		reconcileScratch := int64(0)
		if needsReconcileScratch {
			reconcileScratch = sourceBytes
		}
		return []diskStage{
			{
				name:    "reconcile",
				target:  targetHeadroom,
				bundle:  0,
				scratch: reconcileScratch,
			},
		}, reconcileScratch
	}
	margin := walHeadroomBytes(sourceBytes)
	backupDelta := sourceBytes
	if backupExists {
		backupDelta = 0
	}
	reconcileScratch := int64(0)
	if needsReconcileScratch {
		reconcileScratch = sourceBytes
	}
	dbWithMargin := addClampInt64(sourceBytes, margin)
	stages := []diskStage{
		{
			name:    "backup_create_validate",
			target:  0,
			bundle:  backupDelta,
			scratch: dbWithMargin,
		},
		{
			name:    "restore_pre_validate",
			target:  0,
			bundle:  backupDelta,
			scratch: dbWithMargin,
		},
		{
			name:    "target_materialize_migrate",
			target:  dbWithMargin,
			bundle:  backupDelta,
			scratch: 0,
		},
		{
			name:    "reconcile",
			target:  dbWithMargin,
			bundle:  backupDelta,
			scratch: reconcileScratch,
		},
	}
	return stages, dbWithMargin
}

func stagePeakForRole(stages []diskStage, role string) int64 {
	var peak int64
	for _, s := range stages {
		var need int64
		switch role {
		case "target":
			need = s.target
		case "bundle":
			need = s.bundle
		case "scratch":
			need = s.scratch
		}
		if need > peak {
			peak = need
		}
	}
	return peak
}

func poolStageBytes(pool *diskPool, stage diskStage) int64 {
	var total int64
	if pool.roleSet["target"] {
		total = addClampInt64(total, stage.target)
	}
	if pool.roleSet["bundle"] {
		total = addClampInt64(total, stage.bundle)
	}
	if pool.roleSet["scratch"] {
		total = addClampInt64(total, stage.scratch)
	}
	return total
}

func groupDiskPools(probes []roleProbe) []*diskPool {
	pools := make([]*diskPool, 0, len(probes))
	for _, probe := range probes {
		var matched *diskPool
		canonDir := canonicalPath(probe.dir)
		for _, pool := range pools {
			if probe.fs.hasDevID && pool.hasDevID {
				if _, ok := pool.devIDs[probe.fs.devID]; ok {
					matched = pool
					break
				}
			} else if !probe.fs.hasDevID && !pool.hasDevID {
				for _, d := range pool.dirs {
					if d == canonDir {
						matched = pool
						break
					}
				}
				if matched != nil {
					break
				}
			}
		}
		if matched == nil {
			pool := &diskPool{
				roles:      []string{probe.role},
				roleSet:    map[string]bool{probe.role: true},
				devIDs:     map[uint64]struct{}{},
				dirs:       []string{canonDir},
				hasDevID:   probe.fs.hasDevID,
				hasOverlay: isOverlayFSType(probe.fs.fsType),
				available:  probe.fs.available,
				total:      probe.fs.total,
			}
			if probe.fs.hasDevID {
				pool.devIDs[probe.fs.devID] = struct{}{}
			}
			pools = append(pools, pool)
			continue
		}
		addRoleToPool(matched, probe.role, canonDir, probe.fs)
	}

	// Conservatively merge any overlay pool with another pool sharing matching
	// total capacity and available space within tolerance (<= 256 MiB or <= 1%).
	for {
		merged := false
		for i := 0; i < len(pools) && !merged; i++ {
			for j := i + 1; j < len(pools); j++ {
				if shouldMergeOverlayPools(pools[i], pools[j]) {
					mergePools(pools[i], pools[j])
					pools = append(pools[:j], pools[j+1:]...)
					merged = true
					break
				}
			}
		}
		if !merged {
			break
		}
	}
	return pools
}

func addRoleToPool(pool *diskPool, role string, canonDir string, fs fsInfo) {
	if !pool.roleSet[role] {
		pool.roleSet[role] = true
		pool.roles = append(pool.roles, role)
	}
	pool.dirs = append(pool.dirs, canonDir)
	if fs.hasDevID {
		pool.hasDevID = true
		pool.devIDs[fs.devID] = struct{}{}
	}
	if isOverlayFSType(fs.fsType) {
		pool.hasOverlay = true
	}
	if fs.available < pool.available {
		pool.available = fs.available
	}
	if pool.total <= 0 || (fs.total > 0 && fs.total < pool.total) {
		pool.total = fs.total
	}
}

func mergePools(dst, src *diskPool) {
	for _, role := range src.roles {
		if !dst.roleSet[role] {
			dst.roleSet[role] = true
			dst.roles = append(dst.roles, role)
		}
	}
	dst.dirs = append(dst.dirs, src.dirs...)
	for devID := range src.devIDs {
		dst.devIDs[devID] = struct{}{}
		dst.hasDevID = true
	}
	if src.hasOverlay {
		dst.hasOverlay = true
	}
	dst.mergedOverlay = true
	if src.available < dst.available {
		dst.available = src.available
	}
	if dst.total <= 0 || (src.total > 0 && src.total < dst.total) {
		dst.total = src.total
	}
}

func shouldMergeOverlayPools(a, b *diskPool) bool {
	if !(a.hasOverlay || b.hasOverlay) {
		return false
	}
	return overlayCapacityMatches(a.total, a.available, b.total, b.available)
}

func overlayCapacityMatches(totalA, availA, totalB, availB int64) bool {
	if totalA <= 0 || totalB <= 0 || totalA != totalB {
		return false
	}
	delta := availA - availB
	if delta < 0 {
		delta = -delta
	}
	if delta <= overlayMergeAvailableToleranceBytes {
		return true
	}
	return delta <= totalA/100
}

func isOverlayFSType(fsType string) bool {
	return strings.EqualFold(strings.TrimSpace(fsType), "overlay")
}

func creditReclaimableSnapshotBytes(pools []*diskPool, snapDir string, snapFS fsInfo, reclaimable int64) {
	if reclaimable <= 0 {
		return
	}
	// Exact device ID match first.
	if snapFS.hasDevID {
		for _, pool := range pools {
			if _, ok := pool.devIDs[snapFS.devID]; ok {
				pool.reclaimableBytes = addClampInt64(pool.reclaimableBytes, reclaimable)
				return
			}
		}
	}
	// Overlay heuristic match when snapshot resides on an overlay sharing the same backing volume.
	snapOverlay := isOverlayFSType(snapFS.fsType)
	for _, pool := range pools {
		if (snapOverlay || pool.hasOverlay) && overlayCapacityMatches(pool.total, pool.available, snapFS.total, snapFS.available) {
			pool.reclaimableBytes = addClampInt64(pool.reclaimableBytes, reclaimable)
			return
		}
	}
	// Fallback when device IDs are unavailable: compare canonical directory.
	if !snapFS.hasDevID {
		canonParent := canonicalPath(filepath.Dir(snapDir))
		canonSnap := canonicalPath(snapDir)
		for _, pool := range pools {
			for _, d := range pool.dirs {
				if d == canonSnap || d == canonParent {
					pool.reclaimableBytes = addClampInt64(pool.reclaimableBytes, reclaimable)
					return
				}
			}
		}
	}
}

func backupAlreadyExistsForSource(bundleDir string, sourceRoot string) bool {
	bundleDir = strings.TrimSpace(bundleDir)
	sourceRoot = strings.TrimSpace(sourceRoot)
	if bundleDir == "" || sourceRoot == "" {
		return false
	}
	dirInfo, err := os.Lstat(bundleDir)
	if err != nil || !dirInfo.IsDir() || dirInfo.Mode()&os.ModeSymlink != 0 {
		return false
	}
	manifestPath := filepath.Join(bundleDir, "manifest.json")
	raw, manifestInfo, err := readRegularFileNoFollow(manifestPath, maxBackupManifestBytes)
	if err != nil || manifestInfo.Size() <= 0 || len(raw) == 0 {
		return false
	}
	var manifest maintenancebundle.Manifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return false
	}
	if manifest.Version != maintenancebundle.Version ||
		manifest.Fence != maintenancebundle.CooperatingFence ||
		strings.TrimSpace(manifest.SourceRevision) == "" {
		return false
	}
	dbEntry, ok := manifest.Entries["database"]
	if !ok || !dbEntry.Present {
		return false
	}
	bundleDBInfo, err := os.Lstat(filepath.Join(bundleDir, "database"))
	if err != nil || !bundleDBInfo.Mode().IsRegular() || bundleDBInfo.Size() != dbEntry.Size {
		return false
	}
	sourceDBPath := SourceDatabasePath(sourceRoot)
	sourceDBInfo, err := os.Lstat(sourceDBPath)
	if err != nil || !sourceDBInfo.Mode().IsRegular() || sourceDBInfo.Size() != dbEntry.Size {
		return false
	}
	walEntry := manifest.Entries["database-wal"]
	if srcWAL, walErr := os.Lstat(sourceDBPath + "-wal"); walErr == nil {
		if !walEntry.Present || !srcWAL.Mode().IsRegular() || srcWAL.Size() != walEntry.Size {
			return false
		}
		bundleWAL, bErr := os.Lstat(filepath.Join(bundleDir, "database-wal"))
		if bErr != nil || !bundleWAL.Mode().IsRegular() || bundleWAL.Size() != walEntry.Size {
			return false
		}
	} else if os.IsNotExist(walErr) {
		if walEntry.Present {
			return false
		}
	} else {
		return false
	}
	return true
}

func hasNonEmptyWALFile(databasePath string) bool {
	if strings.TrimSpace(databasePath) == "" {
		return false
	}
	info, err := os.Lstat(databasePath + "-wal")
	return err == nil && info.Mode().IsRegular() && info.Size() > 0
}

func dbNeedsSnapshotScratch(databasePath string) bool {
	if strings.TrimSpace(databasePath) == "" {
		return false
	}
	if hasNonEmptyWALFile(databasePath) {
		return true
	}
	info, err := os.Lstat(databasePath)
	return err == nil && info.Mode().IsRegular() && info.Size() == 0
}

func walHeadroomBytes(sourceBytes int64) int64 {
	twentyPct := ceilFifth(sourceBytes)
	if twentyPct < minWALHeadroomBytes {
		return minWALHeadroomBytes
	}
	return twentyPct
}

func ceilFifth(n int64) int64 {
	if n <= 0 {
		return 0
	}
	q := n / 5
	if n%5 != 0 {
		q++
	}
	return q
}

func addClampInt64(a, b int64) int64 {
	if a <= 0 {
		return b
	}
	if b <= 0 {
		return a
	}
	if a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

func mulClampInt64(a, b uint64) int64 {
	if a == 0 || b == 0 {
		return 0
	}
	if a > uint64(math.MaxInt64)/b {
		return math.MaxInt64
	}
	return int64(a * b)
}

// diskTarget resolves which directory the probe measures. It never returns the
// working directory: an unset target is the scratch volume, and an unset
// scratch volume is the OS temporary directory the snapshot would use.
func diskTarget(targetDir string, scratchDir string) (string, bool) {
	if trimmed := strings.TrimSpace(targetDir); trimmed != "" {
		return trimmed, false
	}
	if trimmed := strings.TrimSpace(scratchDir); trimmed != "" {
		return trimmed, true
	}
	return os.TempDir(), true
}

// nearestExistingDir resolves the directory whose volume the probe should
// measure. A volume that has not been created yet still belongs to an existing
// parent volume, and probing a path that does not exist would report a false
// failure.
func nearestExistingDir(dir string) string {
	current := dir
	if current == "" {
		current = os.TempDir()
	}
	if absolute, err := filepath.Abs(current); err == nil {
		current = absolute
	}
	for {
		if info, err := os.Stat(current); err == nil && info.IsDir() {
			return current
		}
		parent := filepath.Dir(current)
		if parent == current {
			return current
		}
		current = parent
	}
}
