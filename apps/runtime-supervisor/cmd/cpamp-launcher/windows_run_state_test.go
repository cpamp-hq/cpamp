package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWindowsGenerationStateJE08OldExitPreservesNewGenerationRecords(t *testing.T) {
	runDir := filepath.Join(t.TempDir(), "run")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatalf("mkdir runDir: %v", err)
	}
	pidFile := filepath.Join(runDir, "cpamp.pid")
	inst := newWindowsInstanceState(runDir, pidFile)

	gen1, err := newWindowsGenerationState(inst, "gen-old-1001", 1001)
	if err != nil {
		t.Fatalf("newWindowsGenerationState(gen1): %v", err)
	}
	stopped, err := gen1.BeginStartup("127.0.0.1:8317", 24)
	if err != nil || stopped {
		t.Fatalf("gen1.BeginStartup = stopped=%v err=%v", stopped, err)
	}
	if err := gen1.WriteChildPID("supervisor", 1101); err != nil {
		t.Fatalf("gen1.WriteChildPID(supervisor): %v", err)
	}
	if err := gen1.WriteChildPID("manager", 1102); err != nil {
		t.Fatalf("gen1.WriteChildPID(manager): %v", err)
	}
	if err := gen1.WriteChildPID("ingress", 1103); err != nil {
		t.Fatalf("gen1.WriteChildPID(ingress): %v", err)
	}
	if err := gen1.WriteReady(1101, 1102, 1103); err != nil {
		t.Fatalf("gen1.WriteReady: %v", err)
	}

	// Simulate newer generation 2 taking over runtime records BEFORE generation 1 finishes exiting.
	gen2, err := newWindowsGenerationState(inst, "gen-new-2002", 2002)
	if err != nil {
		t.Fatalf("newWindowsGenerationState(gen2): %v", err)
	}
	stopped, err = gen2.BeginStartup("127.0.0.1:8317", 20)
	if err != nil || stopped {
		t.Fatalf("gen2.BeginStartup = stopped=%v err=%v", stopped, err)
	}
	if err := gen2.WriteChildPID("supervisor", 2101); err != nil {
		t.Fatalf("gen2.WriteChildPID(supervisor): %v", err)
	}
	if err := gen2.WriteChildPID("manager", 2102); err != nil {
		t.Fatalf("gen2.WriteChildPID(manager): %v", err)
	}
	if err := gen2.WriteChildPID("ingress", 2103); err != nil {
		t.Fatalf("gen2.WriteChildPID(ingress): %v", err)
	}
	if err := gen2.WriteReady(2101, 2102, 2103); err != nil {
		t.Fatalf("gen2.WriteReady: %v", err)
	}

	// Old generation runs its shutdown & exit cleanup paths: MarkClosing, ClearReady,
	// ClearChildPID, and CleanupOnExit MUST NOT remove any record belonging to gen2.
	gen1.MarkClosing()
	gen1.ClearReady()
	gen1.ClearChildPID("supervisor", 1101)
	gen1.ClearChildPID("manager", 1102)
	gen1.ClearChildPID("ingress", 1103)
	gen1.CleanupOnExit()

	// gen1's isolated generation dir must be removed, while gen2's remains intact.
	if _, err := os.Lstat(gen1.GenerationDir()); !os.IsNotExist(err) {
		t.Fatalf("expected gen1 dir %s removed, err=%v", gen1.GenerationDir(), err)
	}
	if _, err := os.Lstat(gen2.GenerationDir()); err != nil {
		t.Fatalf("expected gen2 dir %s preserved, err=%v", gen2.GenerationDir(), err)
	}

	// Verify gen2's launcher.ready is untouched.
	readyRaw, err := os.ReadFile(inst.ReadyFile)
	if err != nil {
		t.Fatalf("gen1 cleanup deleted gen2 launcher.ready: %v", err)
	}
	if !strings.Contains(string(readyRaw), "generation=gen-new-2002") || !strings.Contains(string(readyRaw), "pid=2002") {
		t.Fatalf("gen2 launcher.ready corrupted: %q", string(readyRaw))
	}

	// Verify gen2's launcher.drain is untouched.
	drainRaw, err := os.ReadFile(inst.DrainFile)
	if err != nil {
		t.Fatalf("gen1 cleanup deleted gen2 launcher.drain: %v", err)
	}
	if !strings.HasPrefix(string(drainRaw), "20\n") || !strings.Contains(string(drainRaw), "generation=gen-new-2002") {
		t.Fatalf("gen2 launcher.drain corrupted: %q", string(drainRaw))
	}

	// Verify gen2's cpamp.pid is untouched.
	pidRaw, err := os.ReadFile(inst.EntryPIDFile)
	if err != nil {
		t.Fatalf("gen1 cleanup deleted gen2 cpamp.pid: %v", err)
	}
	gotGen, gotPID, hasPID := parseWindowsPIDFileOwner(pidRaw)
	if gotGen != "gen-new-2002" || !hasPID || gotPID != 2002 {
		t.Fatalf("gen2 cpamp.pid owner = (%q, %d, %v), want (gen-new-2002, 2002, true)", gotGen, gotPID, hasPID)
	}

	// Verify gen2's child PID files are all untouched.
	for comp, wantPID := range map[string]int{
		"supervisor": 2101,
		"manager":    2102,
		"ingress":    2103,
	} {
		raw, err := os.ReadFile(inst.ChildPIDFile(comp))
		if err != nil {
			t.Fatalf("gen1 cleanup deleted gen2 %s pid file: %v", comp, err)
		}
		g, p, ok := parseWindowsPIDFileOwner(raw)
		if g != "gen-new-2002" || !ok || p != wantPID {
			t.Fatalf("gen2 %s pid file owner = (%q, %d, %v), want (gen-new-2002, %d, true)", comp, g, p, ok, wantPID)
		}
	}

	// Late write attempts from closed gen1 must be no-ops.
	if err := gen1.WriteReady(1101, 1102, 1103); err != nil {
		t.Fatalf("closed gen1.WriteReady error: %v", err)
	}
	if err := gen1.WriteChildPID("manager", 1102); err != nil {
		t.Fatalf("closed gen1.WriteChildPID error: %v", err)
	}
	readyAfterLate, _ := os.ReadFile(inst.ReadyFile)
	if !strings.Contains(string(readyAfterLate), "generation=gen-new-2002") {
		t.Fatalf("closed gen1 overwrote gen2 launcher.ready: %q", string(readyAfterLate))
	}
}

func TestWindowsGenerationStateJE08NeverDeletesInstanceStopIntent(t *testing.T) {
	runDir := filepath.Join(t.TempDir(), "run")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatalf("mkdir runDir: %v", err)
	}
	inst := newWindowsInstanceState(runDir, filepath.Join(runDir, "cpamp.pid"))

	// 1. Active generation observes stop intent, cleans up ONLY its own files,
	//    and MUST leave instance-level launcher.stop intact.
	gen1, err := newWindowsGenerationState(inst, "gen-active-3001", 3001)
	if err != nil {
		t.Fatalf("newWindowsGenerationState: %v", err)
	}
	stopped, err := gen1.BeginStartup("127.0.0.1:8317", 24)
	if err != nil || stopped {
		t.Fatalf("BeginStartup = stopped=%v err=%v", stopped, err)
	}
	if err := gen1.WriteChildPID("supervisor", 3101); err != nil {
		t.Fatalf("WriteChildPID: %v", err)
	}
	if err := gen1.WriteReady(3101, 3102, 3103); err != nil {
		t.Fatalf("WriteReady: %v", err)
	}

	if err := os.WriteFile(inst.StopIntentFile, []byte("stop\n"), 0o600); err != nil {
		t.Fatalf("write launcher.stop: %v", err)
	}
	if !inst.HasStopIntent() {
		t.Fatalf("expected HasStopIntent() == true")
	}

	gen1.MarkClosing()
	gen1.CleanupOnExit()

	// Stop intent MUST survive generation exit cleanup.
	stopBytes, err := os.ReadFile(inst.StopIntentFile)
	if err != nil {
		t.Fatalf("generation exit cleanup deleted instance launcher.stop: %v", err)
	}
	if strings.TrimSpace(string(stopBytes)) != "stop" {
		t.Fatalf("launcher.stop content altered: %q", string(stopBytes))
	}

	// Generation's own records MUST be cleaned up.
	for _, ownedPath := range []string{
		inst.ReadyFile,
		inst.DrainFile,
		inst.EntryPIDFile,
		inst.ChildPIDFile("supervisor"),
		gen1.GenerationDir(),
	} {
		if _, err := os.Lstat(ownedPath); !os.IsNotExist(err) {
			t.Fatalf("expected gen1-owned path %s removed on exit, err=%v", ownedPath, err)
		}
	}

	// 2. A subsequent generation starting while launcher.stop is already present
	//    must observe stop intent immediately and MUST NOT delete launcher.stop.
	gen2, err := newWindowsGenerationState(inst, "gen-next-3002", 3002)
	if err != nil {
		t.Fatalf("newWindowsGenerationState(gen2): %v", err)
	}
	stoppedBeforeStart, err := gen2.BeginStartup("127.0.0.1:8317", 24)
	if err != nil {
		t.Fatalf("gen2.BeginStartup err: %v", err)
	}
	if !stoppedBeforeStart {
		t.Fatalf("expected gen2.BeginStartup to observe pre-existing stop intent")
	}
	if !inst.HasStopIntent() {
		t.Fatalf("gen2.BeginStartup deleted pre-existing launcher.stop")
	}
	if _, err := os.Lstat(inst.EntryPIDFile); !os.IsNotExist(err) {
		t.Fatalf("gen2 should not have written cpamp.pid when stop intent already present")
	}
}

func TestWindowsGenerationStateLegacyEntryPIDCompatibility(t *testing.T) {
	runDir := filepath.Join(t.TempDir(), "run")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatalf("mkdir runDir: %v", err)
	}
	pidFile := filepath.Join(runDir, "cpamp.pid")
	inst := newWindowsInstanceState(runDir, pidFile)

	// Case A: older cpampctl.ps1 overwrote cpamp.pid with metadata JSON lacking "generation",
	// matching this exiting generation's PID -> should be cleaned up on exit.
	gen1, err := newWindowsGenerationState(inst, "gen-legacy-4001", 4001)
	if err != nil {
		t.Fatalf("newWindowsGenerationState: %v", err)
	}
	if _, err := gen1.BeginStartup("127.0.0.1:8317", 24); err != nil {
		t.Fatalf("BeginStartup: %v", err)
	}
	legacySelf, _ := json.Marshal(map[string]any{
		"pid":          4001,
		"startTimeUtc": "2026-12-24T00:00:00Z",
		"binaryPath":   `C:\cpamp\bin\cpamp-launcher.exe`,
	})
	if err := os.WriteFile(pidFile, legacySelf, 0o600); err != nil {
		t.Fatalf("write legacy self pid: %v", err)
	}
	gen1.CleanupOnExit()
	if _, err := os.Lstat(pidFile); !os.IsNotExist(err) {
		t.Fatalf("expected legacy cpamp.pid matching own live PID to be cleaned up, err=%v", err)
	}

	// Case B: older cpampctl.ps1 wrote metadata JSON for a DIFFERENT PID (new generation) ->
	// old generation exit MUST NOT delete it.
	genOld, err := newWindowsGenerationState(inst, "gen-legacy-4002", 4002)
	if err != nil {
		t.Fatalf("newWindowsGenerationState(genOld): %v", err)
	}
	if _, err := genOld.BeginStartup("127.0.0.1:8317", 24); err != nil {
		t.Fatalf("BeginStartup(genOld): %v", err)
	}
	legacyOther, _ := json.Marshal(map[string]any{
		"pid":          5005,
		"startTimeUtc": "2026-12-24T00:01:00Z",
		"binaryPath":   `C:\cpamp\bin\cpamp-launcher.exe`,
	})
	if err := os.WriteFile(pidFile, legacyOther, 0o600); err != nil {
		t.Fatalf("write legacy other pid: %v", err)
	}
	genOld.CleanupOnExit()
	if _, err := os.Lstat(pidFile); err != nil {
		t.Fatalf("old generation cleanup deleted newer generation's untagged cpamp.pid: %v", err)
	}
}

func TestValidateWindowsGenerationIDRejectsUnsafeValues(t *testing.T) {
	for _, bad := range []string{"", " ", "../escape", "gen/1", `gen\1`, "gen with spaces", "gen.dot", strings.Repeat("a", 129)} {
		if err := ValidateWindowsGenerationID(bad); err == nil {
			t.Fatalf("expected ValidateWindowsGenerationID(%q) to fail", bad)
		}
	}
	for _, good := range []string{"gen-1234-abcdef01", "G_1", "abc123"} {
		if err := ValidateWindowsGenerationID(good); err != nil {
			t.Fatalf("expected ValidateWindowsGenerationID(%q) to pass, got %v", good, err)
		}
	}
}

func TestWindowsGenerationStateExclusiveDirAndCollisionRejection(t *testing.T) {
	runDir := filepath.Join(t.TempDir(), "run")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatalf("mkdir runDir: %v", err)
	}
	inst := newWindowsInstanceState(runDir, filepath.Join(runDir, "cpamp.pid"))

	gen1, err := newWindowsGenerationStateWithIdentity(inst, "gen-CaseCheck-1", windowsProcessIdentity{
		PID:          6001,
		StartTimeUtc: "2026-12-24T01:02:03.1234567Z",
		BinaryPath:   `C:\cpamp\bin\cpamp-launcher.exe`,
		CommandLine:  `"C:\cpamp\bin\cpamp-launcher.exe" --mode=native`,
	})
	if err != nil {
		t.Fatalf("newWindowsGenerationStateWithIdentity: %v", err)
	}
	if stopped, err := gen1.BeginStartup("127.0.0.1:8317", 24); err != nil || stopped {
		t.Fatalf("gen1.BeginStartup = stopped=%v err=%v", stopped, err)
	}

	// Verify entry PID record contains strongly verifiable identity fields (P1-04).
	rawPID, err := os.ReadFile(inst.EntryPIDFile)
	if err != nil {
		t.Fatalf("read cpamp.pid: %v", err)
	}
	var pidRec windowsPIDRecord
	if err := json.Unmarshal(rawPID, &pidRec); err != nil {
		t.Fatalf("unmarshal cpamp.pid: %v", err)
	}
	if pidRec.PID != 6001 || pidRec.Generation != "gen-CaseCheck-1" ||
		pidRec.StartTimeUtc != "2026-12-24T01:02:03.1234567Z" ||
		pidRec.BinaryPath != `C:\cpamp\bin\cpamp-launcher.exe` ||
		pidRec.CommandLine == "" {
		t.Fatalf("entry PID record missing strong identity fields: %+v", pidRec)
	}

	// Case-insensitive collision must fail closed without adopting or deleting gen1's directory.
	genDup, err := newWindowsGenerationState(inst, "gen-casecheck-1", 6002)
	if err != nil {
		t.Fatalf("newWindowsGenerationState(dup): %v", err)
	}
	if _, err := genDup.BeginStartup("127.0.0.1:8317", 24); err == nil {
		t.Fatalf("expected case-insensitive generation directory collision to fail")
	}
	genDup.CleanupOnExit()
	if _, err := os.Lstat(gen1.GenerationDir()); err != nil {
		t.Fatalf("failed colliding generation removed gen1's directory: %v", err)
	}

	// Unexpected extra file inside generationDir prevents non-recursive removal from wiping unknown data.
	extraFile := filepath.Join(gen1.GenerationDir(), "unrelated.txt")
	if err := os.WriteFile(extraFile, []byte("keep\n"), 0o600); err != nil {
		t.Fatalf("write extra file: %v", err)
	}
	gen1.CleanupOnExit()
	if _, err := os.Lstat(extraFile); err != nil {
		t.Fatalf("non-recursive cleanup should not delete unknown files inside generation dir: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(gen1.GenerationDir(), "generation.json")); !os.IsNotExist(err) {
		t.Fatalf("expected known generation.json removed, err=%v", err)
	}
}

func TestWindowsGenerationStateProtectsNewerGenerationFromStaleWritesAndPIDReuse(t *testing.T) {
	runDir := filepath.Join(t.TempDir(), "run")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatalf("mkdir runDir: %v", err)
	}
	inst := newWindowsInstanceState(runDir, filepath.Join(runDir, "cpamp.pid"))

	gen1, err := newWindowsGenerationStateWithIdentity(inst, "gen-overlap-1", windowsProcessIdentity{
		PID:          7001,
		StartTimeUtc: "2026-12-24T01:00:00.0000000Z",
		BinaryPath:   `C:\cpamp\bin\cpamp-launcher.exe`,
	})
	if err != nil {
		t.Fatalf("newWindowsGenerationStateWithIdentity(gen1): %v", err)
	}
	if _, err := gen1.BeginStartup("127.0.0.1:8317", 24); err != nil {
		t.Fatalf("gen1.BeginStartup: %v", err)
	}

	// Same-generation child restart: old child exit must NOT clear restarted child's PID in genDir or runDir.
	if err := gen1.WriteChildPID("manager", 7101); err != nil {
		t.Fatalf("WriteChildPID(7101): %v", err)
	}
	if err := gen1.WriteChildPID("manager", 7102); err != nil {
		t.Fatalf("WriteChildPID(7102): %v", err)
	}
	gen1.ClearChildPID("manager", 7101)
	for _, path := range []string{inst.ChildPIDFile("manager"), filepath.Join(gen1.GenerationDir(), "manager.pid")} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("stale ClearChildPID(7101) deleted active manager pid %s: %v", path, err)
		}
		_, pid, ok := parseWindowsPIDFileOwner(raw)
		if !ok || pid != 7102 {
			t.Fatalf("%s pid = (%d, %v), want (7102, true)", path, pid, ok)
		}
	}

	// Newer generation takes over compatibility files with same PID (PID reuse) but different StartTimeUtc & Generation.
	gen2, err := newWindowsGenerationStateWithIdentity(inst, "gen-overlap-2", windowsProcessIdentity{
		PID:          7001,
		StartTimeUtc: "2026-12-24T02:00:00.0000000Z",
		BinaryPath:   `C:\cpamp\bin\cpamp-launcher.exe`,
	})
	if err != nil {
		t.Fatalf("newWindowsGenerationStateWithIdentity(gen2): %v", err)
	}
	if _, err := gen2.BeginStartup("127.0.0.1:8317", 24); err != nil {
		t.Fatalf("gen2.BeginStartup: %v", err)
	}
	if err := gen2.WriteChildPID("manager", 7202); err != nil {
		t.Fatalf("gen2.WriteChildPID: %v", err)
	}
	if err := gen2.WriteReady(7201, 7202, 7203); err != nil {
		t.Fatalf("gen2.WriteReady: %v", err)
	}

	// Even before gen1 is marked closing, stale WriteReady/WriteChildPID from gen1 must NOT overwrite gen2's compat files.
	if err := gen1.WriteReady(7101, 7102, 7103); err != nil {
		t.Fatalf("gen1.WriteReady: %v", err)
	}
	if err := gen1.WriteChildPID("manager", 7199); err != nil {
		t.Fatalf("gen1.WriteChildPID: %v", err)
	}
	readyRaw, _ := os.ReadFile(inst.ReadyFile)
	if !strings.Contains(string(readyRaw), "generation=gen-overlap-2") {
		t.Fatalf("stale gen1.WriteReady overwrote gen2 launcher.ready: %q", string(readyRaw))
	}
	mgrRaw, _ := os.ReadFile(inst.ChildPIDFile("manager"))
	if g, p, ok := parseWindowsPIDFileOwner(mgrRaw); g != "gen-overlap-2" || !ok || p != 7202 {
		t.Fatalf("stale gen1.WriteChildPID overwrote gen2 manager.pid: (%q, %d, %v)", g, p, ok)
	}

	// Also verify legacy untagged entry PID with different StartTimeUtc is NOT deleted on PID reuse.
	reusedUntagged, _ := json.Marshal(map[string]any{
		"pid":          7001,
		"startTimeUtc": "2026-12-24T02:00:00.0000000Z",
		"binaryPath":   `C:\cpamp\bin\cpamp-launcher.exe`,
	})
	if err := os.WriteFile(inst.EntryPIDFile, reusedUntagged, 0o600); err != nil {
		t.Fatalf("write reusedUntagged: %v", err)
	}
	gen1.CleanupOnExit()
	if _, err := os.Lstat(inst.EntryPIDFile); err != nil {
		t.Fatalf("gen1 cleanup deleted PID-reused cpamp.pid with different StartTimeUtc: %v", err)
	}
}

func TestWindowsGenerationStateTamperedMetadataPreservesIsolatedFilesAndStartupRollbackCleansDrain(t *testing.T) {
	runDir := filepath.Join(t.TempDir(), "run")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatalf("mkdir runDir: %v", err)
	}
	inst := newWindowsInstanceState(runDir, filepath.Join(runDir, "cpamp.pid"))

	gen1, err := newWindowsGenerationState(inst, "gen-tamper-8001", 8001)
	if err != nil {
		t.Fatalf("newWindowsGenerationState: %v", err)
	}
	if _, err := gen1.BeginStartup("127.0.0.1:8317", 24); err != nil {
		t.Fatalf("BeginStartup: %v", err)
	}
	if err := gen1.WriteReady(8101, 8102, 8103); err != nil {
		t.Fatalf("WriteReady: %v", err)
	}

	// Replace generation.json with a different owner: CleanupOnExit and ClearReady
	// must preserve ALL files inside generationDir (including launcher.ready).
	otherMeta, _ := json.Marshal(windowsGenerationMetadata{
		Generation: "gen-other-9999",
		PID:        9999,
	})
	if err := os.WriteFile(filepath.Join(gen1.GenerationDir(), "generation.json"), otherMeta, 0o600); err != nil {
		t.Fatalf("overwrite generation.json: %v", err)
	}
	gen1.ClearReady()
	gen1.CleanupOnExit()
	for _, keep := range []string{"generation.json", "launcher.ready", "launcher.drain", "launcher.pid"} {
		if _, err := os.Lstat(filepath.Join(gen1.GenerationDir(), keep)); err != nil {
			t.Fatalf("CleanupOnExit deleted isolated file %s despite mismatched generation.json: %v", keep, err)
		}
	}

	// Partial startup failure (entry PID path is an existing directory) must roll back shared launcher.drain too.
	runDir2 := filepath.Join(t.TempDir(), "run2")
	if err := os.MkdirAll(runDir2, 0o700); err != nil {
		t.Fatalf("mkdir runDir2: %v", err)
	}
	badPIDDir := filepath.Join(runDir2, "cpamp.pid")
	if err := os.MkdirAll(badPIDDir, 0o700); err != nil {
		t.Fatalf("mkdir badPIDDir: %v", err)
	}
	inst2 := newWindowsInstanceState(runDir2, badPIDDir)
	genFail, err := newWindowsGenerationState(inst2, "gen-rollback-8002", 8002)
	if err != nil {
		t.Fatalf("newWindowsGenerationState(genFail): %v", err)
	}
	if _, err := genFail.BeginStartup("127.0.0.1:8317", 24); err == nil {
		t.Fatalf("expected BeginStartup to fail when EntryPIDFile is a directory")
	}
	if _, err := os.Lstat(inst2.DrainFile); !os.IsNotExist(err) {
		t.Fatalf("expected rollbackStartup to remove shared launcher.drain, err=%v", err)
	}
	if _, err := os.Lstat(genFail.GenerationDir()); !os.IsNotExist(err) {
		t.Fatalf("expected rollbackStartup to remove generationDir, err=%v", err)
	}
}
