//go:build !windows

package ingress

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"
)

type fakeUnixFileInfo struct {
	os.FileInfo
	uid uint32
}

func (f fakeUnixFileInfo) Sys() any {
	return &syscall.Stat_t{Uid: f.uid}
}

func makeUnixDurableDirSnap(secret string, limit int64, now time.Time) PolicySnapshot {
	return PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-durable-dir-unix",
		Generation:     "gen-durable-dir-unix",
		Revision:       1,
		RestoreEpoch:   1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{
			{
				KeyID:     "key-durable-dir",
				KeyDigest: HashAPIKey(secret),
				Lifecycle: KeyLifecycleActive,
				RequestQuota: &KeyRequestQuotaSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					Rules: []KeyRequestQuotaRule{
						{
							RuleID:      testRuleID1,
							Enforcement: QuotaEnforcementHard,
							Durability:  QuotaDurabilityCrashDurable,
							Limit:       limit,
							Window: QuotaWindowSpec{
								Kind:       QuotaWindowKindFixed,
								DurationMs: 60_000,
								AnchorMs:   now.UnixMilli(),
							},
						},
					},
				},
			},
		},
	}
}

func TestDurableStateDirectoryAncestorSymlinkPermissionAndOwnerEnforcement(t *testing.T) {
	t.Parallel()
	now := time.UnixMilli(1_700_000_000_000)

	assertFailClosed503 := func(t *testing.T, dir, secret string) {
		t.Helper()
		store := NewPolicyStore(
			nil,
			WithDurableStateDir(dir),
			WithPolicyClock(func() time.Time { return now }),
			WithPolicyFailClosedOnUnknown(true),
		)
		defer func() { _ = store.Close() }()
		if diag := store.Diagnostics(); diag.DurableStateHealthy || !diag.DurableMetaFailed || !diag.DurableInitFailed {
			t.Fatalf("expected fail-closed diagnostics for %q, got %+v", dir, diag)
		}
		if err := store.Apply(makeUnixDurableDirSnap(secret, 5, now)); err != nil {
			t.Fatalf("store.Apply(%q): %v", dir, err)
		}
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req.Header.Set("Authorization", "Bearer "+secret)
		if dec := store.EvaluateRequest(req); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable || dec.ErrorCode != "durable_quota_state_unavailable" {
			t.Fatalf("EvaluateRequest(%q) = %+v, want 503 durable_quota_state_unavailable", dir, dec)
		}
	}

	t.Run("symlinked parent directory with non-existent leaf fails closed and does not create target", func(t *testing.T) {
		base := t.TempDir()
		realParent := filepath.Join(base, "real-parent")
		if err := os.Mkdir(realParent, 0o700); err != nil {
			t.Fatalf("mkdir realParent: %v", err)
		}
		linkParent := filepath.Join(base, "link-parent")
		if err := os.Symlink(realParent, linkParent); err != nil {
			t.Fatalf("symlink linkParent: %v", err)
		}

		leafThroughLink := filepath.Join(linkParent, "ingress-state")
		assertFailClosed503(t, leafThroughLink, "sk-unix-symlink-new-leaf")

		if _, err := os.Lstat(filepath.Join(realParent, "ingress-state")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("target directory must not be created through symlinked ancestor, lstat err = %v", err)
		}
	})

	t.Run("symlinked parent directory with pre-existing 0700 leaf fails closed", func(t *testing.T) {
		base := t.TempDir()
		realParent := filepath.Join(base, "real-parent")
		realLeaf := filepath.Join(realParent, "ingress-state")
		if err := os.MkdirAll(realLeaf, 0o700); err != nil {
			t.Fatalf("mkdir realLeaf: %v", err)
		}
		if err := os.Chmod(realLeaf, 0o700); err != nil {
			t.Fatalf("chmod realLeaf: %v", err)
		}
		linkParent := filepath.Join(base, "link-parent")
		if err := os.Symlink(realParent, linkParent); err != nil {
			t.Fatalf("symlink linkParent: %v", err)
		}

		assertFailClosed503(t, filepath.Join(linkParent, "ingress-state"), "sk-unix-symlink-existing-leaf")

		entries, err := os.ReadDir(realLeaf)
		if err != nil {
			t.Fatalf("readdir realLeaf: %v", err)
		}
		if len(entries) != 0 {
			t.Fatalf("expected realLeaf untouched when accessed via symlinked ancestor, got %d entries", len(entries))
		}
	})

	t.Run("deeper symlinked grandparent and broken symlinked parent fail closed", func(t *testing.T) {
		base := t.TempDir()
		realGrand := filepath.Join(base, "real-grand")
		realSub := filepath.Join(realGrand, "sub")
		if err := os.MkdirAll(realSub, 0o700); err != nil {
			t.Fatalf("mkdir realSub: %v", err)
		}
		linkGrand := filepath.Join(base, "link-grand")
		if err := os.Symlink(realGrand, linkGrand); err != nil {
			t.Fatalf("symlink linkGrand: %v", err)
		}
		assertFailClosed503(t, filepath.Join(linkGrand, "sub", "ingress-state"), "sk-unix-symlink-grand")
		if _, err := os.Lstat(filepath.Join(realSub, "ingress-state")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("target directory must not be created through symlinked grandparent, lstat err = %v", err)
		}

		brokenLink := filepath.Join(base, "broken-parent")
		if err := os.Symlink(filepath.Join(base, "missing-target"), brokenLink); err != nil {
			t.Fatalf("symlink brokenLink: %v", err)
		}
		assertFailClosed503(t, filepath.Join(brokenLink, "ingress-state"), "sk-unix-symlink-broken")
	})

	t.Run("existing directory with 0755 or 0750 permissions fails closed", func(t *testing.T) {
		for _, mode := range []os.FileMode{0o755, 0o750} {
			dir := filepath.Join(t.TempDir(), "permissive-state")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatalf("mkdir: %v", err)
			}
			if err := os.Chmod(dir, mode); err != nil {
				t.Fatalf("chmod %#o: %v", mode, err)
			}
			assertFailClosed503(t, dir, "sk-unix-permissive")
		}
	})

	t.Run("empty dot and filesystem root paths fail closed", func(t *testing.T) {
		for _, badDir := range []string{"", "   ", ".", "./", "/"} {
			ds := openDurableQuotaState(badDir, now.UnixMilli())
			_ = ds.Close()
			if !ds.initFailed || !ds.metaFailed {
				t.Fatalf("openDurableQuotaState(%q): initFailed=%v metaFailed=%v, want both true", badDir, ds.initFailed, ds.metaFailed)
			}
		}
	})

	t.Run("allowed unix ancestor symlink policy enforces exact OS-scoped allowlist and readlink target", func(t *testing.T) {
		rootInfo := fakeUnixFileInfo{uid: 0}
		nonRootInfo := fakeUnixFileInfo{uid: 501}

		darwinLinks := map[string]string{
			"/var":         "private/var",
			"/tmp":         "private/tmp",
			"/etc":         "private/etc",
			"/custom-link": "/private/var",
			"/var/run":     "/run",
			"/var/lock":    "/run/lock",
		}
		darwinReadlink := func(p string) (string, error) {
			if target, ok := darwinLinks[p]; ok {
				return target, nil
			}
			return "", os.ErrNotExist
		}
		if !isAllowedUnixAncestorSymlinkForOS("darwin", "/var", "/var/folders/ab/ingress-state", rootInfo, darwinReadlink) {
			t.Fatal("expected root-owned darwin /var -> private/var to be allowed")
		}
		if !isAllowedUnixAncestorSymlinkForOS("darwin", "/tmp", "/tmp/cpamp/ingress-state", rootInfo, darwinReadlink) {
			t.Fatal("expected root-owned darwin /tmp -> private/tmp to be allowed")
		}
		if !isAllowedUnixAncestorSymlinkForOS("darwin", "/etc", "/etc/cpamp/ingress-state", rootInfo, darwinReadlink) {
			t.Fatal("expected root-owned darwin /etc -> private/etc to be allowed")
		}
		if !isAllowedUnixAncestorSymlinkForOS("darwin", "/tmp", "/tmp/cpamp/ingress-state", rootInfo, func(string) (string, error) { return "/private/tmp", nil }) {
			t.Fatal("expected root-owned darwin /tmp -> /private/tmp to be allowed")
		}
		if isAllowedUnixAncestorSymlinkForOS("darwin", "/custom-link", "/custom-link/ingress-state", rootInfo, darwinReadlink) {
			t.Fatal("non-allowlisted top-level symlink /custom-link must be rejected on darwin")
		}
		if isAllowedUnixAncestorSymlinkForOS("darwin", "/var/run", "/var/run/cpamp/ingress-state", rootInfo, darwinReadlink) {
			t.Fatal("/var/run symlink must be rejected on darwin")
		}
		if isAllowedUnixAncestorSymlinkForOS("darwin", "/var/lock", "/var/lock/cpamp/ingress-state", rootInfo, darwinReadlink) {
			t.Fatal("/var/lock symlink must be rejected on darwin")
		}
		if isAllowedUnixAncestorSymlinkForOS("darwin", "/tmp", "/tmp/cpamp/ingress-state", rootInfo, func(string) (string, error) { return "/evil", nil }) {
			t.Fatal("mismatched readlink target /tmp -> /evil must be rejected on darwin")
		}
		if isAllowedUnixAncestorSymlinkForOS("darwin", "/var", "/var/folders/ab/ingress-state", nonRootInfo, darwinReadlink) {
			t.Fatal("non-root-owned darwin top-level symlink must be rejected")
		}

		linuxLinks := map[string]string{
			"/var/run":     "../run",
			"/var/lock":    "/run/lock",
			"/custom-link": "/tmp",
			"/var":         "private/var",
			"/tmp":         "private/tmp",
			"/etc":         "private/etc",
		}
		linuxReadlink := func(p string) (string, error) {
			if target, ok := linuxLinks[p]; ok {
				return target, nil
			}
			return "", os.ErrNotExist
		}
		if !isAllowedUnixAncestorSymlinkForOS("linux", "/var/run", "/var/run/cpamp/ingress-state", rootInfo, linuxReadlink) {
			t.Fatal("expected root-owned linux /var/run -> ../run to be allowed")
		}
		if !isAllowedUnixAncestorSymlinkForOS("linux", "/var/run", "/var/run/cpamp/ingress-state", rootInfo, func(string) (string, error) { return "/run", nil }) {
			t.Fatal("expected root-owned linux /var/run -> /run to be allowed")
		}
		if !isAllowedUnixAncestorSymlinkForOS("linux", "/var/lock", "/var/lock/cpamp/ingress-state", rootInfo, linuxReadlink) {
			t.Fatal("expected root-owned linux /var/lock -> /run/lock to be allowed")
		}
		if !isAllowedUnixAncestorSymlinkForOS("linux", "/var/lock", "/var/lock/cpamp/ingress-state", rootInfo, func(string) (string, error) { return "../run/lock", nil }) {
			t.Fatal("expected root-owned linux /var/lock -> ../run/lock to be allowed")
		}
		if isAllowedUnixAncestorSymlinkForOS("linux", "/custom-link", "/custom-link/ingress-state", rootInfo, linuxReadlink) {
			t.Fatal("non-allowlisted top-level symlink /custom-link must be rejected on linux")
		}
		if isAllowedUnixAncestorSymlinkForOS("linux", "/var", "/var/cpamp/ingress-state", rootInfo, linuxReadlink) {
			t.Fatal("/var symlink must be rejected on linux")
		}
		if isAllowedUnixAncestorSymlinkForOS("linux", "/tmp", "/tmp/cpamp/ingress-state", rootInfo, linuxReadlink) {
			t.Fatal("/tmp symlink must be rejected on linux")
		}
		if isAllowedUnixAncestorSymlinkForOS("linux", "/etc", "/etc/cpamp/ingress-state", rootInfo, linuxReadlink) {
			t.Fatal("/etc symlink must be rejected on linux")
		}
		if isAllowedUnixAncestorSymlinkForOS("linux", "/var/run", "/var/run/cpamp/ingress-state", rootInfo, func(string) (string, error) { return "/evil", nil }) {
			t.Fatal("mismatched readlink target /var/run -> /evil must be rejected on linux")
		}
		if isAllowedUnixAncestorSymlinkForOS("linux", "/var/run", "/var/run/cpamp/ingress-state", nonRootInfo, linuxReadlink) {
			t.Fatal("non-root-owned linux /var/run symlink must be rejected")
		}

		if isAllowedUnixAncestorSymlink("/custom-link", "/custom-link/ingress-state", rootInfo) {
			t.Fatal("non-allowlisted /custom-link must be rejected on live host OS")
		}
		if isAllowedUnixAncestorSymlink("/var", "/var", rootInfo) {
			t.Fatal("target directory itself must never be allowed as symlink")
		}
		if isAllowedUnixAncestorSymlink("/var/run", "/var/run", rootInfo) {
			t.Fatal("target /var/run itself must never be allowed as symlink")
		}
		if isAllowedUnixAncestorSymlink("/tmp/TestXYZ/link-parent", "/tmp/TestXYZ/link-parent/ingress-state", rootInfo) {
			t.Fatal("nested symlink must be rejected even when owned by uid 0")
		}
		if runtime.GOOS == "darwin" {
			for _, p := range []string{"/var", "/tmp", "/etc"} {
				if info, err := os.Lstat(p); err == nil && info.Mode()&os.ModeSymlink != 0 {
					if !isAllowedUnixAncestorSymlink(p, filepath.Join(p, "cpamp", "ingress-state"), info) {
						t.Fatalf("expected live darwin OS symlink %q to be allowed", p)
					}
				}
			}
		}
	})

	t.Run("valid non-symlink directory inside t.TempDir succeeds cleanly", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "ingress-state")
		secret := "sk-unix-valid-dir"
		store := NewPolicyStore(
			nil,
			WithDurableStateDir(dir),
			WithPolicyClock(func() time.Time { return now }),
			WithPolicyFailClosedOnUnknown(true),
		)
		defer func() { _ = store.Close() }()
		if diag := store.Diagnostics(); !diag.DurableStateHealthy || diag.DurableMetaFailed || diag.DurableInitFailed {
			t.Fatalf("expected healthy durable state in %q, got %+v", dir, diag)
		}
		if err := store.Apply(makeUnixDurableDirSnap(secret, 2, now)); err != nil {
			t.Fatalf("store.Apply: %v", err)
		}
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req.Header.Set("Authorization", "Bearer "+secret)
		if dec := store.EvaluateRequest(req); !dec.Allowed {
			t.Fatalf("expected allowed request in valid state dir, got %+v", dec)
		}
	})

	t.Run("createPrivateDirNoFollow creates nested ancestors atomically and fails closed on pre-existing leaf", func(t *testing.T) {
		base := t.TempDir()
		nested := filepath.Join(base, "missing-a", "missing-b", "leaf")
		if err := createPrivateDirNoFollow(nested); err != nil {
			t.Fatalf("createPrivateDirNoFollow(%q): %v", nested, err)
		}
		info, err := os.Lstat(nested)
		if err != nil {
			t.Fatalf("lstat created leaf: %v", err)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() || info.Mode().Perm() != 0o700 {
			t.Fatalf("created leaf mode = %v, want non-symlink dir 0700", info.Mode())
		}

		existing := filepath.Join(base, "preexisting-permissive")
		if err := os.Mkdir(existing, 0o755); err != nil {
			t.Fatalf("mkdir existing: %v", err)
		}
		if err := os.Chmod(existing, 0o755); err != nil {
			t.Fatalf("chmod existing: %v", err)
		}
		err = createPrivateDirNoFollow(existing)
		if !errors.Is(err, os.ErrExist) {
			t.Fatalf("createPrivateDirNoFollow on pre-existing dir = %v, want os.ErrExist", err)
		}
		afterInfo, err := os.Lstat(existing)
		if err != nil {
			t.Fatalf("lstat existing after fail: %v", err)
		}
		if afterInfo.Mode().Perm() != 0o755 {
			t.Fatalf("pre-existing dir permissions mutated to %#o, want unchanged 0755", afterInfo.Mode().Perm())
		}
	})
}

func TestDurableStateDirectoryIdentityPinningAndFIFOSafety(t *testing.T) {
	t.Parallel()
	now := time.UnixMilli(1_700_000_000_000)

	t.Run("writeAtomicFileNoFollow rejects renamed and replaced directory before temp creation", func(t *testing.T) {
		base := t.TempDir()
		dir := filepath.Join(base, "state-dir")
		if err := createPrivateDirNoFollow(dir); err != nil {
			t.Fatalf("createPrivateDirNoFollow: %v", err)
		}
		dirID, err := verifyDirNoFollowIdentity(dir)
		if err != nil {
			t.Fatalf("verifyDirNoFollowIdentity: %v", err)
		}
		if dirID.isZero() || dirID.ino == 0 {
			t.Fatalf("expected valid non-zero Unix durableDirIdentity, got %+v", dirID)
		}

		dest := filepath.Join(dir, durableQuotaStateFileName)
		if err := writeAtomicFileNoFollow(dir, durableQuotaStateFileName, dest, []byte("v1\n"), dirID, nil); err != nil {
			t.Fatalf("initial writeAtomicFileNoFollow: %v", err)
		}

		moved := filepath.Join(base, "state-dir-moved")
		if err := os.Rename(dir, moved); err != nil {
			t.Fatalf("rename state dir: %v", err)
		}
		if err := createPrivateDirNoFollow(dir); err != nil {
			t.Fatalf("create replacement state dir: %v", err)
		}
		newID, err := verifyDirNoFollowIdentity(dir)
		if err != nil {
			t.Fatalf("verifyDirNoFollowIdentity replacement: %v", err)
		}
		if newID.matches(dirID) {
			t.Fatalf("expected replacement directory to have distinct inode identity, both=%+v", dirID)
		}

		err = writeAtomicFileNoFollow(dir, durableQuotaStateFileName, dest, []byte("v2\n"), dirID, nil)
		if err == nil {
			t.Fatal("expected writeAtomicFileNoFollow to reject directory identity mismatch")
		}

		if entries, readErr := os.ReadDir(dir); readErr != nil {
			t.Fatalf("ReadDir replacement: %v", readErr)
		} else if len(entries) != 0 {
			t.Fatalf("expected replacement dir untouched, got %d entries", len(entries))
		}
		gotMoved, readErr := os.ReadFile(filepath.Join(moved, durableQuotaStateFileName))
		if readErr != nil {
			t.Fatalf("read moved state file: %v", readErr)
		}
		if string(gotMoved) != "v1\n" {
			t.Fatalf("moved state file = %q, want %q", string(gotMoved), "v1\n")
		}
	})

	t.Run("writeAtomicFileNoFollow rejects directory swap immediately before rename", func(t *testing.T) {
		base := t.TempDir()
		dir := filepath.Join(base, "state-dir-mid")
		moved := filepath.Join(base, "state-dir-mid-moved")
		if err := createPrivateDirNoFollow(dir); err != nil {
			t.Fatalf("createPrivateDirNoFollow: %v", err)
		}
		dirID, err := verifyDirNoFollowIdentity(dir)
		if err != nil {
			t.Fatalf("verifyDirNoFollowIdentity: %v", err)
		}
		dest := filepath.Join(dir, durableQuotaStateFileName)
		if err := writeAtomicFileNoFollow(dir, durableQuotaStateFileName, dest, []byte("v1\n"), dirID, nil); err != nil {
			t.Fatalf("initial writeAtomicFileNoFollow: %v", err)
		}

		err = writeAtomicFileNoFollow(dir, durableQuotaStateFileName, dest, []byte("v2\n"), dirID, func() error {
			if rErr := os.Rename(dir, moved); rErr != nil {
				return rErr
			}
			return createPrivateDirNoFollow(dir)
		})
		if err == nil {
			t.Fatal("expected writeAtomicFileNoFollow to abort when directory identity changes before rename")
		}
		if entries, readErr := os.ReadDir(dir); readErr != nil {
			t.Fatalf("ReadDir replacement: %v", readErr)
		} else if len(entries) != 0 {
			t.Fatalf("expected replacement dir to contain no renamed or temp files, got %d entries", len(entries))
		}
		gotMoved, readErr := os.ReadFile(filepath.Join(moved, durableQuotaStateFileName))
		if readErr != nil {
			t.Fatalf("read moved state file: %v", readErr)
		}
		if string(gotMoved) != "v1\n" {
			t.Fatalf("moved state file = %q, want %q", string(gotMoved), "v1\n")
		}
	})

	t.Run("PolicyStore fails closed 503 and refuses writes after state directory replacement", func(t *testing.T) {
		base := t.TempDir()
		dir := filepath.Join(base, "store-state")
		moved := filepath.Join(base, "store-state-moved")
		secret := "sk-unix-dir-identity"

		store := NewPolicyStore(
			nil,
			WithDurableStateDir(dir),
			WithPolicyClock(func() time.Time { return now }),
			WithPolicyFailClosedOnUnknown(true),
		)
		defer func() { _ = store.Close() }()
		if diag := store.Diagnostics(); !diag.DurableStateHealthy {
			t.Fatalf("expected healthy store at startup, got %+v", diag)
		}
		if err := store.Apply(makeUnixDurableDirSnap(secret, 5, now)); err != nil {
			t.Fatalf("initial store.Apply: %v", err)
		}
		req1 := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req1.Header.Set("Authorization", "Bearer "+secret)
		if dec := store.EvaluateRequest(req1); !dec.Allowed {
			t.Fatalf("initial EvaluateRequest denied: %+v", dec)
		}

		if err := os.Rename(dir, moved); err != nil {
			t.Fatalf("rename store dir: %v", err)
		}
		if err := createPrivateDirNoFollow(dir); err != nil {
			t.Fatalf("create replacement store dir: %v", err)
		}

		req2 := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req2.Header.Set("Authorization", "Bearer "+secret)
		if dec := store.EvaluateRequest(req2); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable || dec.ErrorCode != "durable_quota_state_unavailable" {
			t.Fatalf("EvaluateRequest after dir replacement = %+v, want 503 durable_quota_state_unavailable", dec)
		}

		snap2 := makeUnixDurableDirSnap(secret, 5, now)
		snap2.Revision = 2
		if err := store.Apply(snap2); err == nil {
			t.Fatal("expected store.Apply(rev=2) to fail after state directory replacement")
		}
		if entries, readErr := os.ReadDir(dir); readErr != nil {
			t.Fatalf("ReadDir replacement store dir: %v", readErr)
		} else if len(entries) != 0 {
			t.Fatalf("expected replacement store dir empty after failed Apply, got %d entries", len(entries))
		}
	})

	t.Run("O_DIRECTORY prevents blocking when path is a FIFO", func(t *testing.T) {
		fifoPath := filepath.Join(t.TempDir(), "fifo-node")
		if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
			t.Fatalf("Mkfifo: %v", err)
		}
		done := make(chan error, 2)
		go func() {
			done <- verifyDirNoFollow(fifoPath)
		}()
		go func() {
			done <- syncDirectoryNoFollow(fifoPath)
		}()
		for range 2 {
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("expected non-directory error for FIFO path")
				}
			case <-time.After(2 * time.Second):
				t.Fatal("directory open blocked on FIFO path")
			}
		}
	})
}
