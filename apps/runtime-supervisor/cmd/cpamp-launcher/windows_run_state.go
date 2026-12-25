package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	windowsStopIntentFileName = "launcher.stop"
	windowsReadyFileName      = "launcher.ready"
	windowsDrainFileName      = "launcher.drain"
	windowsCPAAddressFileName = "cpa.address"
	windowsGenerationsDirName = "generations"
	windowsMaxGenerationIDLen = 128
	windowsDefaultPIDFileName = "cpamp.pid"

	windowsFileOpMaxAttempts = 5
	windowsFileOpRetryDelay  = 20 * time.Millisecond
)

var windowsChildPIDFileNames = map[string]string{
	"supervisor": "runtime-supervisor.pid",
	"manager":    "manager.pid",
	"ingress":    "ingress.pid",
}

var windowsKnownGenerationFiles = []string{
	"generation.json",
	windowsReadyFileName,
	windowsDrainFileName,
	"launcher.pid",
	"runtime-supervisor.pid",
	"manager.pid",
	"ingress.pid",
}

// windowsProcessIdentity carries the strongly verifiable process identity
// fields shared between Go launcher startup and PowerShell Get-PidRecordState.
type windowsProcessIdentity struct {
	PID          int
	StartTimeUtc string
	BinaryPath   string
	CommandLine  string
}

// windowsInstanceState represents stable instance-level state that outlives
// any individual launcher generation (JNL-12 / JE-08).
//
// Invariant: A generation starting or exiting must NEVER remove or overwrite
// StopIntentFile.
type windowsInstanceState struct {
	RunDir         string
	EntryPIDFile   string
	StopIntentFile string
	ReadyFile      string
	DrainFile      string
	CPAAddressFile string
	GenerationsDir string
}

func newWindowsInstanceState(runDir, entryPIDFile string) windowsInstanceState {
	cleanRunDir := filepath.Clean(strings.TrimSpace(runDir))
	cleanPIDFile := strings.TrimSpace(entryPIDFile)
	if cleanPIDFile == "" {
		cleanPIDFile = filepath.Join(cleanRunDir, windowsDefaultPIDFileName)
	} else {
		cleanPIDFile = filepath.Clean(cleanPIDFile)
	}
	return windowsInstanceState{
		RunDir:         cleanRunDir,
		EntryPIDFile:   cleanPIDFile,
		StopIntentFile: filepath.Join(cleanRunDir, windowsStopIntentFileName),
		ReadyFile:      filepath.Join(cleanRunDir, windowsReadyFileName),
		DrainFile:      filepath.Join(cleanRunDir, windowsDrainFileName),
		CPAAddressFile: filepath.Join(cleanRunDir, windowsCPAAddressFileName),
		GenerationsDir: filepath.Join(cleanRunDir, windowsGenerationsDirName),
	}
}

// HasStopIntent reports whether an instance-level stop intent marker exists.
// It inspects the marker without modifying or removing it.
func (s windowsInstanceState) HasStopIntent() bool {
	if s.StopIntentFile == "" {
		return false
	}
	_, err := os.Lstat(s.StopIntentFile)
	return err == nil
}

// ChildPIDFile returns the compatibility child PID path in RunDir for a
// managed component name ("supervisor", "manager", "ingress").
func (s windowsInstanceState) ChildPIDFile(component string) string {
	name, ok := windowsChildPIDFileNames[component]
	if !ok {
		return ""
	}
	return filepath.Join(s.RunDir, name)
}

// ValidateWindowsGenerationID ensures generation IDs are safe single-segment
// ASCII identifiers suitable for directory names and metadata tags.
func ValidateWindowsGenerationID(genID string) error {
	trimmed := strings.TrimSpace(genID)
	if trimmed == "" || trimmed != genID {
		return errors.New("generation ID must be non-empty without surrounding whitespace")
	}
	if len(trimmed) > windowsMaxGenerationIDLen {
		return fmt.Errorf("generation ID exceeds %d characters", windowsMaxGenerationIDLen)
	}
	for i := range len(trimmed) {
		c := trimmed[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if !isAlphaNum && c != '-' && c != '_' {
			return fmt.Errorf("generation ID %q contains invalid character %q", trimmed, c)
		}
	}
	return nil
}

// NewWindowsGenerationID creates a unique generation identifier for one
// launcher incarnation.
func NewWindowsGenerationID(pid int) (string, error) {
	nonce, err := randomHexToken(8)
	if err != nil {
		return "", fmt.Errorf("generate windows launcher generation ID: %w", err)
	}
	return fmt.Sprintf("gen-%d-%s", pid, nonce), nil
}

type windowsGenerationMetadata struct {
	Generation   string `json:"generation"`
	PID          int    `json:"pid"`
	StartTimeUtc string `json:"startTimeUtc,omitempty"`
	BinaryPath   string `json:"binaryPath,omitempty"`
	StartedAtUTC string `json:"startedAtUtc"`
	DrainSeconds int    `json:"drainSeconds"`
	CPAAddress   string `json:"cpaAddress,omitempty"`
}

type windowsPIDRecord struct {
	PID          int    `json:"pid"`
	Generation   string `json:"generation,omitempty"`
	LauncherPID  int    `json:"launcherPid,omitempty"`
	Component    string `json:"component,omitempty"`
	StartTimeUtc string `json:"startTimeUtc,omitempty"`
	BinaryPath   string `json:"binaryPath,omitempty"`
	CommandLine  string `json:"commandLine,omitempty"`
}

// windowsGenerationState owns the per-generation runtime state (ready, drain,
// launcher PID, child PIDs, and exclusively-created generations/<id>/ dir) for
// one Windows launcher incarnation.
//
// Precondition: The production launcher acquires exclusive instance locks
// (launcher.lock, .cpamp-data.lock, .cpamp-dir.lock) before calling
// BeginStartup and holds them until after CleanupOnExit completes.
//
// Hard invariants (JE-08):
//   - Generation directory creation is strictly exclusive (os.Mkdir) and rejects
//     case-insensitive collisions and symlink/reparse ancestors.
//   - Exit cleanup removes ONLY known regular files inside a verified
//     generation directory (non-recursive os.Remove) and removes shared
//     compatibility files ONLY if proven to belong to this generation.
//   - Neither startup nor exit cleanup ever deletes instance StopIntentFile.
type windowsGenerationState struct {
	mu            sync.Mutex
	instance      windowsInstanceState
	generationID  string
	identity      windowsProcessIdentity
	generationDir string
	createdGenDir bool
	closing       bool
}

func newWindowsGenerationState(instance windowsInstanceState, generationID string, launcherPID int) (*windowsGenerationState, error) {
	return newWindowsGenerationStateWithIdentity(instance, generationID, windowsProcessIdentity{
		PID: launcherPID,
	})
}

func newWindowsGenerationStateWithIdentity(instance windowsInstanceState, generationID string, identity windowsProcessIdentity) (*windowsGenerationState, error) {
	if err := ValidateWindowsGenerationID(generationID); err != nil {
		return nil, err
	}
	if identity.PID <= 0 {
		return nil, fmt.Errorf("invalid launcher PID %d", identity.PID)
	}
	return &windowsGenerationState{
		instance:      instance,
		generationID:  generationID,
		identity:      identity,
		generationDir: filepath.Join(instance.GenerationsDir, generationID),
	}, nil
}

func (g *windowsGenerationState) GenerationID() string {
	return g.generationID
}

func (g *windowsGenerationState) GenerationDir() string {
	return g.generationDir
}

// BeginStartup initializes this generation's exclusively owned directory and
// writes strongly verifiable, generation-tagged startup state.
//
// It refuses to start (returning stopped=true, err=nil) if an instance-level
// stop intent already exists, and NEVER removes StopIntentFile.
func (g *windowsGenerationState) BeginStartup(cpaAddr string, drainSeconds int) (stopped bool, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.instance.HasStopIntent() {
		return true, nil
	}

	if err := ensureWindowsNonSymlinkDir(g.instance.RunDir); err != nil {
		return false, fmt.Errorf("validate windows run dir %s: %w", g.instance.RunDir, err)
	}
	if err := ensureWindowsNonSymlinkDir(g.instance.GenerationsDir); err != nil {
		return false, fmt.Errorf("validate windows generations root %s: %w", g.instance.GenerationsDir, err)
	}

	// Reject exact and case-insensitive (Windows NTFS) generation ID reuse
	// before attempting directory creation.
	entries, readErr := os.ReadDir(g.instance.GenerationsDir)
	if readErr != nil {
		return false, fmt.Errorf("inspect windows generations root %s: %w", g.instance.GenerationsDir, readErr)
	}
	for _, entry := range entries {
		if strings.EqualFold(entry.Name(), g.generationID) {
			return false, fmt.Errorf("generation directory %q collides with existing entry %q", g.generationID, entry.Name())
		}
	}

	if err := os.Mkdir(g.generationDir, 0o700); err != nil {
		return false, fmt.Errorf("create exclusive windows generation dir %s: %w", g.generationDir, err)
	}
	if err := applyPrivatePathACL(g.generationDir, true); err != nil {
		_ = os.Remove(g.generationDir)
		return false, fmt.Errorf("apply private ACL to generation dir %s: %w", g.generationDir, err)
	}
	g.createdGenDir = true

	rollbackStartup := func(cause error) (bool, error) {
		removeIfOwnedRegularFile(g.instance.DrainFile, func(raw []byte) bool {
			return isWindowsDrainOwnedBy(raw, g.generationID)
		})
		removeIfOwnedRegularFile(g.instance.EntryPIDFile, func(raw []byte) bool {
			return isWindowsEntryPIDOwnedBy(raw, g.generationID, g.identity)
		})
		for _, name := range windowsKnownGenerationFiles {
			_ = removeRegularFileIfPresent(filepath.Join(g.generationDir, name))
		}
		_ = os.Remove(g.generationDir)
		g.createdGenDir = false
		return false, cause
	}

	meta := windowsGenerationMetadata{
		Generation:   g.generationID,
		PID:          g.identity.PID,
		StartTimeUtc: g.identity.StartTimeUtc,
		BinaryPath:   g.identity.BinaryPath,
		StartedAtUTC: time.Now().UTC().Format(time.RFC3339Nano),
		DrainSeconds: drainSeconds,
		CPAAddress:   cpaAddr,
	}
	metaBytes, mErr := json.Marshal(meta)
	if mErr != nil {
		return rollbackStartup(fmt.Errorf("marshal generation metadata: %w", mErr))
	}
	if err := writeAtomicPrivateFileRetry(filepath.Join(g.generationDir, "generation.json"), append(metaBytes, '\n'), 0o600); err != nil {
		return rollbackStartup(fmt.Errorf("write generation.json: %w", err))
	}

	// Clear stale compatibility readiness/child markers under the caller's
	// exclusive instance lock before publishing this generation's records.
	// StopIntentFile is intentionally untouched.
	for _, stalePath := range []string{
		g.instance.ReadyFile,
		g.instance.ChildPIDFile("supervisor"),
		g.instance.ChildPIDFile("manager"),
		g.instance.ChildPIDFile("ingress"),
	} {
		_ = removeRegularFileIfPresent(stalePath)
	}

	if strings.TrimSpace(cpaAddr) != "" {
		if err := writeAtomicPrivateFileRetry(g.instance.CPAAddressFile, []byte(cpaAddr+"\n"), 0o600); err != nil {
			return rollbackStartup(fmt.Errorf("write cpa.address: %w", err))
		}
	}

	drainBody := fmt.Sprintf("%d\ngeneration=%s\npid=%d\n", drainSeconds, g.generationID, g.identity.PID)
	if err := writeAtomicPrivateFileRetry(filepath.Join(g.generationDir, windowsDrainFileName), []byte(drainBody), 0o600); err != nil {
		return rollbackStartup(fmt.Errorf("write generation launcher.drain: %w", err))
	}
	if err := writeAtomicPrivateFileRetry(g.instance.DrainFile, []byte(drainBody), 0o600); err != nil {
		return rollbackStartup(fmt.Errorf("write launcher.drain: %w", err))
	}

	pidPayload, pErr := json.Marshal(windowsPIDRecord{
		PID:          g.identity.PID,
		Generation:   g.generationID,
		StartTimeUtc: g.identity.StartTimeUtc,
		BinaryPath:   g.identity.BinaryPath,
		CommandLine:  g.identity.CommandLine,
	})
	if pErr != nil {
		return rollbackStartup(fmt.Errorf("marshal entry PID record: %w", pErr))
	}
	pidPayload = append(pidPayload, '\n')
	if err := writeAtomicPrivateFileRetry(filepath.Join(g.generationDir, "launcher.pid"), pidPayload, 0o600); err != nil {
		return rollbackStartup(fmt.Errorf("write generation launcher.pid: %w", err))
	}
	if err := writeAtomicPrivateFileRetry(g.instance.EntryPIDFile, pidPayload, 0o600); err != nil {
		return rollbackStartup(fmt.Errorf("write entry PID file %s: %w", g.instance.EntryPIDFile, err))
	}

	return false, nil
}

// WriteChildPID publishes a generation-owned child PID record in the isolated
// generation directory and (unless superseded by a newer generation) in the
// RunDir compatibility path.
func (g *windowsGenerationState) WriteChildPID(component string, childPID int) error {
	if childPID <= 0 {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closing || !g.createdGenDir {
		return nil
	}
	fileName, ok := windowsChildPIDFileNames[component]
	if !ok {
		return fmt.Errorf("unknown windows child component %q", component)
	}
	payload, err := json.Marshal(windowsPIDRecord{
		PID:         childPID,
		Generation:  g.generationID,
		LauncherPID: g.identity.PID,
		Component:   component,
	})
	if err != nil {
		return err
	}
	payload = append(payload, '\n')
	if err := writeAtomicPrivateFileRetry(filepath.Join(g.generationDir, fileName), payload, 0o600); err != nil {
		return err
	}
	compatPath := filepath.Join(g.instance.RunDir, fileName)
	if isWindowsPIDFileOwnedByOtherGeneration(compatPath, g.generationID) {
		return nil
	}
	return writeAtomicPrivateFileRetry(compatPath, payload, 0o600)
}

// ClearChildPID removes the isolated and compatibility child PID files ONLY
// when each still belongs to this generation and matches childPID.
func (g *windowsGenerationState) ClearChildPID(component string, childPID int) {
	if childPID <= 0 {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	fileName, ok := windowsChildPIDFileNames[component]
	if !ok {
		return
	}
	matchesThisChild := func(raw []byte) bool {
		genID, pid, hasPID := parseWindowsPIDFileOwner(raw)
		return genID == g.generationID && hasPID && pid == childPID
	}
	if g.createdGenDir {
		removeIfOwnedRegularFile(filepath.Join(g.generationDir, fileName), matchesThisChild)
	}
	removeIfOwnedRegularFile(filepath.Join(g.instance.RunDir, fileName), matchesThisChild)
}

// WriteReady publishes a generation-owned readiness marker in the isolated
// generation directory and (unless superseded by a newer generation) in
// RunDir/launcher.ready.
func (g *windowsGenerationState) WriteReady(supPID, mgrPID, ingPID int) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closing || !g.createdGenDir {
		return nil
	}
	readyBody := fmt.Sprintf(
		"generation=%s\npid=%d\nruntime_supervisor_pid=%d\nmanager_pid=%d\ningress_pid=%d\n",
		g.generationID,
		g.identity.PID,
		supPID,
		mgrPID,
		ingPID,
	)
	if err := writeAtomicPrivateFileRetry(filepath.Join(g.generationDir, windowsReadyFileName), []byte(readyBody), 0o600); err != nil {
		return err
	}
	if isWindowsReadyFileOwnedByOtherGeneration(g.instance.ReadyFile, g.generationID) {
		return nil
	}
	return writeAtomicPrivateFileRetry(g.instance.ReadyFile, []byte(readyBody), 0o600)
}

// ClearReady removes this generation's readiness file, and removes the shared
// RunDir/launcher.ready ONLY if it is still owned by this generation.
func (g *windowsGenerationState) ClearReady() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.clearReadyLocked()
}

func (g *windowsGenerationState) clearCompatReadyLocked() {
	removeIfOwnedRegularFile(g.instance.ReadyFile, func(raw []byte) bool {
		return isWindowsReadyOwnedBy(raw, g.generationID, g.identity.PID)
	})
}

func (g *windowsGenerationState) clearReadyLocked() {
	if g.createdGenDir && g.verifyOwnedGenerationDirLocked() {
		_ = removeRegularFileIfPresent(filepath.Join(g.generationDir, windowsReadyFileName))
	}
	g.clearCompatReadyLocked()
}

// MarkClosing transitions this generation into shutdown so late readiness or
// child PID callbacks cannot republish state, and clears readiness if owned.
func (g *windowsGenerationState) MarkClosing() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.closing = true
	g.clearReadyLocked()
}

// CleanupOnExit removes ONLY state proven to belong to this generation:
//   - removes RunDir/launcher.ready, launcher.drain, child PID files, and
//     EntryPIDFile ONLY if each file is verified to belong to this generation;
//   - if this generation exclusively created generationDir and its
//     generation.json matches (generationID, PID), removes ONLY the known
//     generation files and calls non-recursive os.Remove on generationDir;
//   - NEVER removes RunDir/launcher.stop (instance stop intent) or any other
//     generation's directory/records.
func (g *windowsGenerationState) CleanupOnExit() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.closing = true

	g.clearCompatReadyLocked()

	for _, fileName := range windowsChildPIDFileNames {
		removeIfOwnedRegularFile(filepath.Join(g.instance.RunDir, fileName), func(raw []byte) bool {
			genID, _, _ := parseWindowsPIDFileOwner(raw)
			return genID == g.generationID
		})
	}

	removeIfOwnedRegularFile(g.instance.DrainFile, func(raw []byte) bool {
		return isWindowsDrainOwnedBy(raw, g.generationID)
	})

	removeIfOwnedRegularFile(g.instance.EntryPIDFile, func(raw []byte) bool {
		return isWindowsEntryPIDOwnedBy(raw, g.generationID, g.identity)
	})

	if g.createdGenDir && g.generationDir != "" && g.verifyOwnedGenerationDirLocked() {
		for _, name := range windowsKnownGenerationFiles {
			_ = removeRegularFileIfPresent(filepath.Join(g.generationDir, name))
		}
		_ = os.Remove(g.generationDir)
		g.createdGenDir = false
	}
}

func (g *windowsGenerationState) verifyOwnedGenerationDirLocked() bool {
	st, err := os.Lstat(g.generationDir)
	if err != nil || st.Mode()&fs.ModeSymlink != 0 || !st.IsDir() {
		return false
	}
	metaPath := filepath.Join(g.generationDir, "generation.json")
	mst, err := os.Lstat(metaPath)
	if err != nil || mst.Mode()&fs.ModeSymlink != 0 || !mst.Mode().IsRegular() {
		return false
	}
	raw, err := os.ReadFile(metaPath)
	if err != nil {
		return false
	}
	var meta windowsGenerationMetadata
	if err := json.Unmarshal(raw, &meta); err != nil {
		return false
	}
	return meta.Generation == g.generationID && meta.PID == g.identity.PID
}

func ensureWindowsNonSymlinkDir(dir string) error {
	clean := filepath.Clean(strings.TrimSpace(dir))
	if clean == "" || clean == "." {
		return fmt.Errorf("invalid directory path %q", dir)
	}
	st, err := os.Lstat(clean)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if err := os.MkdirAll(clean, 0o700); err != nil {
			return err
		}
		st, err = os.Lstat(clean)
		if err != nil {
			return err
		}
	}
	if st.Mode()&fs.ModeSymlink != 0 || !st.IsDir() {
		return fmt.Errorf("refusing symlink or non-directory path %s", clean)
	}
	return nil
}

func writeAtomicPrivateFileRetry(target string, data []byte, mode fs.FileMode) error {
	var lastErr error
	for attempt := range windowsFileOpMaxAttempts {
		if err := writeAtomicPrivateFile(target, data, mode); err == nil {
			return nil
		} else {
			lastErr = err
		}
		if attempt+1 < windowsFileOpMaxAttempts {
			time.Sleep(windowsFileOpRetryDelay)
		}
	}
	return lastErr
}

func removeFileRetry(path string) error {
	var lastErr error
	for attempt := range windowsFileOpMaxAttempts {
		err := os.Remove(path)
		if err == nil || errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		lastErr = err
		if attempt+1 < windowsFileOpMaxAttempts {
			time.Sleep(windowsFileOpRetryDelay)
		}
	}
	return lastErr
}

func removeRegularFileIfPresent(path string) error {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	st, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	if st.Mode()&fs.ModeSymlink != 0 || !st.Mode().IsRegular() {
		return fmt.Errorf("refusing to remove non-regular path %s", path)
	}
	return removeFileRetry(path)
}

func removeIfOwnedRegularFile(path string, owned func(raw []byte) bool) bool {
	if strings.TrimSpace(path) == "" || owned == nil {
		return false
	}
	st, err := os.Lstat(path)
	if err != nil {
		return false
	}
	if st.Mode()&fs.ModeSymlink != 0 || !st.Mode().IsRegular() {
		return false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	if !owned(raw) {
		return false
	}
	return removeFileRetry(path) == nil
}

func isWindowsReadyFileOwnedByOtherGeneration(path, myGenID string) bool {
	st, err := os.Lstat(path)
	if err != nil {
		return !errors.Is(err, fs.ErrNotExist)
	}
	if st.Mode()&fs.ModeSymlink != 0 || !st.Mode().IsRegular() {
		return true
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return true
	}
	genID, _, _ := parseWindowsKeyValueMeta(raw)
	return genID != "" && genID != myGenID
}

func isWindowsPIDFileOwnedByOtherGeneration(path, myGenID string) bool {
	st, err := os.Lstat(path)
	if err != nil {
		return !errors.Is(err, fs.ErrNotExist)
	}
	if st.Mode()&fs.ModeSymlink != 0 || !st.Mode().IsRegular() {
		return true
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return true
	}
	genID, _, _ := parseWindowsPIDFileOwner(raw)
	return genID != "" && genID != myGenID
}

func parseWindowsKeyValueMeta(raw []byte) (genID string, pid int, hasPID bool) {
	for _, line := range strings.Split(string(raw), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		k, v, ok := strings.Cut(trimmed, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		switch k {
		case "generation":
			genID = v
		case "pid":
			if parsed, err := strconv.Atoi(v); err == nil && parsed > 0 {
				pid = parsed
				hasPID = true
			}
		}
	}
	return genID, pid, hasPID
}

func isWindowsReadyOwnedBy(raw []byte, expectedGenID string, expectedPID int) bool {
	genID, pid, hasPID := parseWindowsKeyValueMeta(raw)
	if genID != "" {
		return genID == expectedGenID
	}
	return hasPID && pid == expectedPID
}

func isWindowsDrainOwnedBy(raw []byte, expectedGenID string) bool {
	genID, _, _ := parseWindowsKeyValueMeta(raw)
	return genID != "" && genID == expectedGenID
}

func parseWindowsPIDFileOwner(raw []byte) (genID string, pid int, hasPID bool) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return "", 0, false
	}
	if parsed, err := strconv.Atoi(trimmed); err == nil && parsed > 0 && isASCIIPositiveDigits(trimmed) {
		return "", parsed, true
	}
	var rec windowsPIDRecord
	if err := json.Unmarshal([]byte(trimmed), &rec); err == nil && rec.PID > 0 {
		return strings.TrimSpace(rec.Generation), rec.PID, true
	}
	return "", 0, false
}

func isWindowsEntryPIDOwnedBy(raw []byte, expectedGenID string, expected windowsProcessIdentity) bool {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return false
	}
	if parsed, err := strconv.Atoi(trimmed); err == nil && parsed > 0 && isASCIIPositiveDigits(trimmed) {
		return parsed == expected.PID
	}
	var rec windowsPIDRecord
	if err := json.Unmarshal([]byte(trimmed), &rec); err != nil || rec.PID <= 0 {
		return false
	}
	recGen := strings.TrimSpace(rec.Generation)
	if recGen != "" {
		if recGen != expectedGenID || rec.PID != expected.PID {
			return false
		}
	} else if rec.PID != expected.PID {
		return false
	}
	if expected.StartTimeUtc != "" && strings.TrimSpace(rec.StartTimeUtc) != "" && strings.TrimSpace(rec.StartTimeUtc) != expected.StartTimeUtc {
		return false
	}
	return true
}

func isASCIIPositiveDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
