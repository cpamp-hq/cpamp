//go:build unix

package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

const (
	testSeedYAML    = "port: 8317\nhost: 127.0.0.1\n"
	testPasswdEntry = "root:x:0:0:root:/root:/bin/sh\ncpamp-cpa:x:10001:10001:CPA:/nonexistent:/sbin/nologin\ncpamp-manager:x:10002:10002:Manager:/nonexistent:/sbin/nologin\ncpamp-ingress:x:10003:10003:Ingress:/nonexistent:/sbin/nologin\n"
	testGroupEntry  = "root:x:0:\ncpamp-cpa:x:10001:\ncpamp-manager:x:10002:\ncpamp-ingress:x:10003:\n"
)

type nodeMeta struct {
	uid  int
	gid  int
	perm fs.FileMode
}

type ownershipRecord struct {
	Path string
	UID  int
	GID  int
}

type modeRecord struct {
	Path string
	Perm fs.FileMode
}

type fakeSystem struct {
	root          string
	meta          map[string]nodeMeta
	randomBytes   [32]byte
	chownCalls    []ownershipRecord
	lchownCalls   []ownershipRecord
	chmodCalls    []modeRecord
	mkdirCalls    []modeRecord
	linkCalls     [][2]string
	mutations     int
	killCalls     []int
	keepAlivePIDs map[int]bool
	openPIDHook   func(pid int) (PIDHandle, error)
	selfPID       int
	procfsMagic   int64
	procMountID   int
	mountIDErr    error
	readFileErr   map[string]error
	readDirHook   func(string)
	dataMagic         int64
	ignoreChown       bool
	ignoreChmod       bool
	ignoreChmodSticky bool
	chownErrHook      func(cleaned string, uid, gid int) error
	chmodErrHook      func(cleaned string, perm fs.FileMode) error
	renameErr         error
	flockErr          error
	opHook        func(op, path string)
}

func (f *fakeSystem) runOpHook(op, cleaned string) {
	if f.opHook != nil {
		f.opHook(op, cleaned)
	}
}

// noteMutation records a volume-mutating operation so tests can assert that a
// refusal happened before any write, chown, chmod, link, or mkdir.
func (f *fakeSystem) noteMutation() {
	f.mutations++
}

func newFakeSystem(t *testing.T) *fakeSystem {
	t.Helper()
	root := t.TempDir()
	var rnd [32]byte
	for i := range len(rnd) {
		rnd[i] = byte(i + 1)
	}
	sys := &fakeSystem{
		root:        root,
		meta:        make(map[string]nodeMeta),
		randomBytes: rnd,
		selfPID:     1,
		procfsMagic: ProcSuperMagic,
		procMountID: 612,
	}
	sys.mustSeedFile(t, DefaultSeedConfigPath, []byte(testSeedYAML), 0, 0, 0o0644)
	sys.mustSeedFile(t, DefaultCPAArtifactManifestPath, []byte(`{"schemaVersion":1,"engine":"cpa","version":"8.0.55","artifactId":"sha256:e48c85c75a19adae186cbee590f6e6143fd8085417d8066b545e8533877175f7"}`), 0, 0, 0o0644)
	sys.mustSeedFile(t, DefaultPasswdPath, []byte(testPasswdEntry), 0, 0, 0o0644)
	sys.mustSeedFile(t, DefaultGroupPath, []byte(testGroupEntry), 0, 0, 0o0644)
	sys.mustSeedDir(t, DefaultProcPath, RootUID, RootGID, 0o0555)
	sys.mustSeedDir(t, DefaultProcPath+"/1", RootUID, RootGID, 0o0555)
	sys.mustSeedSymlink(t, "1", DefaultProcPath+"/self", RootUID, RootGID)
	sys.mustSeedFile(t, DefaultMountInfoPath, []byte("612 600 0:65 / /proc rw,nosuid,nodev,noexec,relatime - proc proc rw\n"), RootUID, RootGID, 0o0444)
	return sys
}

func (f *fakeSystem) cleanPath(virtualPath string) string {
	cleaned := filepath.Clean(virtualPath)
	if !strings.HasPrefix(cleaned, "/") {
		cleaned = "/" + cleaned
	}
	return cleaned
}

func (f *fakeSystem) hostPath(virtualPath string) string {
	cleaned := f.cleanPath(virtualPath)
	return filepath.Join(f.root, strings.TrimPrefix(cleaned, "/"))
}

func (f *fakeSystem) mustSeedDir(t *testing.T, virtualPath string, uid, gid int, perm fs.FileMode) {
	t.Helper()
	cleaned := f.cleanPath(virtualPath)
	if err := os.MkdirAll(f.hostPath(cleaned), 0o700); err != nil {
		t.Fatalf("seed mkdir %s: %v", cleaned, err)
	}
	f.meta[cleaned] = nodeMeta{
		uid:  uid,
		gid:  gid,
		perm: NormalizeUnixPerm(perm),
	}
}

func (f *fakeSystem) mustSeedFile(t *testing.T, virtualPath string, data []byte, uid, gid int, perm fs.FileMode) {
	t.Helper()
	cleaned := f.cleanPath(virtualPath)
	host := f.hostPath(cleaned)
	if err := os.MkdirAll(filepath.Dir(host), 0o700); err != nil {
		t.Fatalf("seed parent dir for %s: %v", cleaned, err)
	}
	if err := os.WriteFile(host, data, 0o600); err != nil {
		t.Fatalf("seed file %s: %v", cleaned, err)
	}
	f.meta[cleaned] = nodeMeta{
		uid:  uid,
		gid:  gid,
		perm: NormalizeUnixPerm(perm),
	}
}

func (f *fakeSystem) mustSeedSymlink(t *testing.T, target, linkPath string, uid, gid int) {
	t.Helper()
	cleaned := f.cleanPath(linkPath)
	host := f.hostPath(cleaned)
	if err := os.MkdirAll(filepath.Dir(host), 0o700); err != nil {
		t.Fatalf("seed symlink parent for %s: %v", cleaned, err)
	}
	_ = os.RemoveAll(host)
	if err := os.Symlink(target, host); err != nil {
		t.Fatalf("seed symlink %s -> %s: %v", cleaned, target, err)
	}
	f.meta[cleaned] = nodeMeta{
		uid:  uid,
		gid:  gid,
		perm: 0o0777,
	}
}

func (f *fakeSystem) Lstat(virtualPath string) (FileStat, error) {
	cleaned := f.cleanPath(virtualPath)
	f.runOpHook("lstat", cleaned)
	info, err := os.Lstat(f.hostPath(cleaned))
	if err != nil {
		return FileStat{}, err
	}
	m, ok := f.meta[cleaned]
	if !ok {
		m = nodeMeta{uid: 0, gid: 0, perm: NormalizeUnixPerm(info.Mode())}
	}
	mode := (info.Mode() & fs.ModeType) | (m.perm & 0o7777)
	if m.perm&0o1000 != 0 {
		mode |= fs.ModeSticky
	}
	if m.perm&0o2000 != 0 {
		mode |= fs.ModeSetgid
	}
	if m.perm&0o4000 != 0 {
		mode |= fs.ModeSetuid
	}
	return FileStat{
		Mode: mode,
		UID:  m.uid,
		GID:  m.gid,
		Size: info.Size(),
	}, nil
}

func (f *fakeSystem) ReadDir(virtualPath string) ([]fs.DirEntry, error) {
	cleaned := f.cleanPath(virtualPath)
	f.runOpHook("readdir", cleaned)
	if f.readDirHook != nil {
		f.readDirHook(cleaned)
	}
	return readDirNoFollow(f.hostPath(cleaned))
}

func (f *fakeSystem) ReadFile(virtualPath string) ([]byte, error) {
	cleaned := f.cleanPath(virtualPath)
	f.runOpHook("readfile", cleaned)
	if f.readFileErr != nil {
		if err, ok := f.readFileErr[cleaned]; ok && err != nil {
			return nil, err
		}
	}
	info, err := os.Lstat(f.hostPath(cleaned))
	if err != nil {
		return nil, err
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return nil, fs.ErrInvalid
	}
	return os.ReadFile(f.hostPath(cleaned))
}

func (f *fakeSystem) WriteFile(virtualPath string, data []byte, perm fs.FileMode) error {
	cleaned := f.cleanPath(virtualPath)
	f.runOpHook("writefile", cleaned)
	if err := os.WriteFile(f.hostPath(cleaned), data, 0o600); err != nil {
		return err
	}
	existing, ok := f.meta[cleaned]
	if !ok {
		existing = nodeMeta{uid: 0, gid: 0}
	}
	existing.perm = NormalizeUnixPerm(perm)
	f.meta[cleaned] = existing
	f.noteMutation()
	return nil
}

func (f *fakeSystem) Mkdir(virtualPath string, perm fs.FileMode) error {
	cleaned := f.cleanPath(virtualPath)
	f.runOpHook("mkdir", cleaned)
	if err := os.Mkdir(f.hostPath(cleaned), 0o700); err != nil {
		return err
	}
	f.noteMutation()
	normPerm := NormalizeUnixPerm(perm)
	f.meta[cleaned] = nodeMeta{
		uid:  0,
		gid:  0,
		perm: normPerm,
	}
	f.mkdirCalls = append(f.mkdirCalls, modeRecord{Path: cleaned, Perm: normPerm})
	return nil
}

func (f *fakeSystem) Chmod(virtualPath string, perm fs.FileMode) error {
	cleaned := f.cleanPath(virtualPath)
	f.runOpHook("chmod", cleaned)
	if f.chmodErrHook != nil {
		if err := f.chmodErrHook(cleaned, perm); err != nil {
			return err
		}
	}
	info, err := os.Lstat(f.hostPath(cleaned))
	if err != nil {
		return err
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("Gateway state path is not a real directory: %s", cleaned)
	}
	normPerm := NormalizeUnixPerm(perm)
	if !f.ignoreChmod {
		m := f.meta[cleaned]
		if f.ignoreChmodSticky {
			m.perm = normPerm &^ 0o1000
		} else {
			m.perm = normPerm
		}
		f.meta[cleaned] = m
	}
	f.chmodCalls = append(f.chmodCalls, modeRecord{Path: cleaned, Perm: normPerm})
	f.noteMutation()
	return nil
}

func (f *fakeSystem) Chown(virtualPath string, uid, gid int) error {
	cleaned := f.cleanPath(virtualPath)
	f.runOpHook("chown", cleaned)
	if f.chownErrHook != nil {
		if err := f.chownErrHook(cleaned, uid, gid); err != nil {
			return err
		}
	}
	if _, err := os.Lstat(f.hostPath(cleaned)); err != nil {
		return err
	}
	if !f.ignoreChown {
		m := f.meta[cleaned]
		m.uid = uid
		m.gid = gid
		f.meta[cleaned] = m
	}
	f.chownCalls = append(f.chownCalls, ownershipRecord{Path: cleaned, UID: uid, GID: gid})
	f.noteMutation()
	return nil
}

func (f *fakeSystem) Lchown(virtualPath string, uid, gid int) error {
	cleaned := f.cleanPath(virtualPath)
	f.runOpHook("lchown", cleaned)
	if _, err := os.Lstat(f.hostPath(cleaned)); err != nil {
		return err
	}
	if !f.ignoreChown {
		m := f.meta[cleaned]
		m.uid = uid
		m.gid = gid
		f.meta[cleaned] = m
	}
	f.lchownCalls = append(f.lchownCalls, ownershipRecord{Path: cleaned, UID: uid, GID: gid})
	f.noteMutation()
	return nil
}

func (f *fakeSystem) Link(oldname, newname string) error {
	cleanOld := f.cleanPath(oldname)
	cleanNew := f.cleanPath(newname)
	f.runOpHook("link", cleanNew)
	if err := os.Link(f.hostPath(cleanOld), f.hostPath(cleanNew)); err != nil {
		return err
	}
	f.meta[cleanNew] = f.meta[cleanOld]
	f.linkCalls = append(f.linkCalls, [2]string{cleanOld, cleanNew})
	f.noteMutation()
	return nil
}

func (f *fakeSystem) Symlink(oldname, newname string) error {
	cleanNew := f.cleanPath(newname)
	hostNew := f.hostPath(cleanNew)
	if err := os.MkdirAll(filepath.Dir(hostNew), 0o700); err != nil {
		return err
	}
	if err := os.Symlink(oldname, hostNew); err != nil {
		return err
	}
	f.meta[cleanNew] = nodeMeta{uid: 0, gid: 0, perm: 0o0777}
	f.noteMutation()
	return nil
}

func (f *fakeSystem) Readlink(virtualPath string) (string, error) {
	return os.Readlink(f.hostPath(f.cleanPath(virtualPath)))
}
func (f *fakeSystem) Remove(virtualPath string) error {
	cleaned := f.cleanPath(virtualPath)
	err := os.Remove(f.hostPath(cleaned))
	delete(f.meta, cleaned)
	f.noteMutation()
	return err
}

func (f *fakeSystem) ReadRandom(dst []byte) error {
	copy(dst, f.randomBytes[:])
	return nil
}

func (f *fakeSystem) Kill(pid int, sig syscall.Signal) error {
	f.killCalls = append(f.killCalls, pid)
	if f.keepAlivePIDs != nil && f.keepAlivePIDs[pid] {
		return nil
	}
	procDir := fmt.Sprintf("/proc/%d", pid)
	_ = os.RemoveAll(f.hostPath(procDir))
	delete(f.meta, procDir)
	delete(f.meta, procDir+"/status")
	return nil
}

func (f *fakeSystem) OpenPID(pid int) (PIDHandle, error) {
	if f.openPIDHook != nil {
		return f.openPIDHook(pid)
	}
	if _, err := os.Lstat(f.hostPath(fmt.Sprintf("/proc/%d/status", pid))); err != nil {
		return nil, syscall.ESRCH
	}
	return sysKillPIDHandle{}, nil
}

func (f *fakeSystem) Getpid() int {
	return f.selfPID
}

func (f *fakeSystem) StatfsType(virtualPath string) (int64, error) {
	cleaned := f.cleanPath(virtualPath)
	f.runOpHook("statfs", cleaned)
	if _, err := os.Lstat(f.hostPath(cleaned)); err != nil {
		return 0, err
	}
	if cleaned == DefaultProcPath {
		return f.procfsMagic, nil
	}
	if f.dataMagic != 0 {
		return f.dataMagic, nil
	}
	return 0xef53, nil
}

func (f *fakeSystem) MountID(virtualPath string) (int, error) {
	cleaned := f.cleanPath(virtualPath)
	f.runOpHook("mountid", cleaned)
	if f.mountIDErr != nil {
		return 0, f.mountIDErr
	}
	if _, err := os.Lstat(f.hostPath(cleaned)); err != nil {
		return 0, err
	}
	if cleaned == DefaultProcPath {
		return f.procMountID, nil
	}
	return 1, nil
}
func (f *fakeSystem) Rename(oldpath, newpath string) error {
	cleanOld := f.cleanPath(oldpath)
	cleanNew := f.cleanPath(newpath)
	f.runOpHook("rename", cleanNew)
	if f.renameErr != nil {
		return f.renameErr
	}
	if err := os.Rename(f.hostPath(cleanOld), f.hostPath(cleanNew)); err != nil {
		return err
	}
	if m, ok := f.meta[cleanOld]; ok {
		f.meta[cleanNew] = m
		delete(f.meta, cleanOld)
	}
	f.noteMutation()
	return nil
}

func (f *fakeSystem) FlockCheck(virtualPath string) error {
	cleaned := f.cleanPath(virtualPath)
	f.runOpHook("flock", cleaned)
	if f.flockErr != nil {
		return f.flockErr
	}
	return (osSystem{}).FlockCheck(f.hostPath(cleaned))
}
func (f *fakeSystem) assertNode(t *testing.T, virtualPath string, wantUID, wantGID int, wantPerm fs.FileMode, wantDir bool) {
	t.Helper()
	stat, err := f.Lstat(virtualPath)
	if err != nil {
		t.Fatalf("expected %s to exist: %v", virtualPath, err)
	}
	if stat.Mode.IsDir() != wantDir {
		t.Fatalf("%s IsDir=%v, want %v", virtualPath, stat.Mode.IsDir(), wantDir)
	}
	if stat.UID != wantUID || stat.GID != wantGID {
		t.Fatalf("%s owner=%d:%d, want %d:%d", virtualPath, stat.UID, stat.GID, wantUID, wantGID)
	}
	if stat.UnixPerm() != wantPerm {
		t.Fatalf("%s perm=%#04o, want %#04o", virtualPath, stat.UnixPerm(), wantPerm)
	}
}

func TestPrepareFreshVolumeCreatesExpectedLayout(t *testing.T) {
	sys := newFakeSystem(t)

	got, err := prepare(PrepareConfig{}, sys)
	if err != nil {
		t.Fatalf("prepare on fresh volume failed: %v", err)
	}

	wantToken := hex.EncodeToString(sys.randomBytes[:])
	if got.RuntimeToken != wantToken {
		t.Fatalf("RuntimeToken=%q, want %q", got.RuntimeToken, wantToken)
	}
	if got.RuntimeRoot != "/data/runtime" {
		t.Fatalf("RuntimeRoot=%q, want /data/runtime", got.RuntimeRoot)
	}
	if got.JournalPath != "/data/runtime/supervisor/operations.sqlite" {
		t.Fatalf("JournalPath=%q, want /data/runtime/supervisor/operations.sqlite", got.JournalPath)
	}
	if got.IngressStateDir != "/data/ingress-state" {
		t.Fatalf("IngressStateDir=%q, want /data/ingress-state", got.IngressStateDir)
	}

	// /data mode 01771 root:10002
	sys.assertNode(t, "/data", 0, 10002, 0o1771, true)
	// Runtime root 0:0 0711
	sys.assertNode(t, "/data/runtime", 0, 0, 0o0711, true)
	// Bootstrap marker 0:0 0444
	// /runtime symlink -> /data/runtime when /runtime is not a dedicated mount
	if linkTarget, linkErr := sys.Readlink("/runtime"); linkErr != nil || linkTarget != "/data/runtime" {
		t.Fatalf("/runtime symlink target=%q, err=%v, want /data/runtime", linkTarget, linkErr)
	}
	sys.assertNode(t, "/data/runtime/.cpamp-v8-bootstrap", 0, 0, 0o0444, false)
	// Supervisor dirs 0:10001 0710
	sys.assertNode(t, "/data/runtime/supervisor", 0, 10001, 0o0710, true)
	sys.assertNode(t, "/data/runtime/supervisor/artifacts", 0, 10001, 0o0710, true)
	sys.assertNode(t, "/data/runtime/supervisor/artifacts/cpa", 0, 10001, 0o0710, true)
	// Gateway dirs 10001:10001 0700
	sys.assertNode(t, "/data/runtime/gateway", 10001, 10001, 0o0700, true)
	sys.assertNode(t, "/data/runtime/gateway/auth", 10001, 10001, 0o0700, true)
	sys.assertNode(t, "/data/runtime/gateway/logs", 10001, 10001, 0o0700, true)
	sys.assertNode(t, "/data/runtime/gateway/plugins", 10001, 10001, 0o0700, true)
	// Gateway config 10001:10001 0600 matching seed
	sys.assertNode(t, "/data/runtime/gateway/config.yaml", 10001, 10001, 0o0600, false)
	cfgData, err := sys.ReadFile("/data/runtime/gateway/config.yaml")
	if err != nil || !bytes.Equal(cfgData, []byte(testSeedYAML)) {
		t.Fatalf("gateway/config.yaml content=%q, err=%v", string(cfgData), err)
	}
	// Token dir root:10002 0750, token file root:10002 0640
	sys.assertNode(t, "/data/runtime-secret", 0, 10002, 0o0750, true)
	// Ingress state directory 10003:10003 0700
	sys.assertNode(t, "/data/ingress-state", IngressUID, IngressGID, IngressStateDirMode, true)
	sys.assertNode(t, "/data/runtime-secret/token", 0, 10002, 0o0640, false)
	tokenData, err := sys.ReadFile("/data/runtime-secret/token")
	if err != nil || string(tokenData) != wantToken {
		t.Fatalf("token file content=%q, want %q (err=%v)", string(tokenData), wantToken, err)
	}

	markerData, err := sys.ReadFile("/data/runtime/.cpamp-v8-bootstrap")
	if err != nil {
		t.Fatalf("read marker: %v", err)
	}
	if strings.TrimRight(string(markerData), "\n") != got.BootstrapIdentity {
		t.Fatalf("marker=%q, want %q", string(markerData), got.BootstrapIdentity)
	}
}

func TestPrepareRestartIsIdempotentAndPreservesTokenAndManagerFiles(t *testing.T) {
	sys := newFakeSystem(t)

	// Existing Manager-owned files under /data must not be recursed into or re-chowned.
	sys.mustSeedDir(t, "/data", 0, 0, 0o0755)
	sys.mustSeedFile(t, "/data/manager-state.db", []byte("sqlite"), 10002, 10002, 0o0600)
	sys.mustSeedFile(t, "/data/manager-secret", []byte("key"), 10002, 10002, 0o0600)
	first, err := prepare(PrepareConfig{}, sys)
	if err != nil {
		t.Fatalf("first prepare failed: %v", err)
	}
	sys.mustSeedFile(t, "/data/ingress-state/quota-state.json", []byte(`{"schemaVersion":1}`), IngressUID, IngressGID, 0o0600)

	// Change random bytes before second run to prove existing token file is preserved.
	for i := range len(sys.randomBytes) {
		sys.randomBytes[i] = 0xff
	}

	second, err := prepare(PrepareConfig{}, sys)
	if err != nil {
		t.Fatalf("second prepare on existing layout failed: %v", err)
	}
	if second.RuntimeToken != first.RuntimeToken {
		t.Fatalf("token changed across restart: got %q, want %q", second.RuntimeToken, first.RuntimeToken)
	}

	// Verify /data was fixed to 0:10002 01771 while Manager files kept 10002:10002 0600.
	sys.assertNode(t, "/data", 0, 10002, 0o1771, true)
	sys.assertNode(t, "/data/manager-state.db", 10002, 10002, 0o0600, false)
	sys.assertNode(t, "/data/manager-secret", 10002, 10002, 0o0600, false)
	sys.assertNode(t, "/data/runtime-secret/token", 0, 10002, 0o0640, false)
	sys.assertNode(t, "/data/ingress-state", IngressUID, IngressGID, IngressStateDirMode, true)
	sys.assertNode(t, "/data/ingress-state/quota-state.json", IngressUID, IngressGID, 0o0600, false)
}

func TestPrepareExplicitTokenMismatchRefused(t *testing.T) {
	sys := newFakeSystem(t)

	firstToken := strings.Repeat("a", 64)
	if _, err := prepare(PrepareConfig{ExplicitRuntimeToken: firstToken}, sys); err != nil {
		t.Fatalf("initial prepare with explicit token failed: %v", err)
	}

	differentToken := strings.Repeat("b", 64)
	_, err := prepare(PrepareConfig{ExplicitRuntimeToken: differentToken}, sys)
	if err == nil || !strings.Contains(err.Error(), "explicit Runtime transport secret does not match existing secret source") {
		t.Fatalf("expected token mismatch refusal, got: %v", err)
	}
}

func TestPrepareShortOrWhitespaceTokenRefused(t *testing.T) {
	t.Run("short explicit token", func(t *testing.T) {
		sys := newFakeSystem(t)
		_, err := prepare(PrepareConfig{ExplicitRuntimeToken: "short-token-under-32-bytes"}, sys)
		if err == nil || !strings.Contains(err.Error(), "Runtime transport secret must contain at least 32 bytes") {
			t.Fatalf("expected short token error, got: %v", err)
		}
	})

	t.Run("whitespace in explicit token", func(t *testing.T) {
		sys := newFakeSystem(t)
		_, err := prepare(PrepareConfig{ExplicitRuntimeToken: "0123456789abcdef0123456789abcdef with space"}, sys)
		if err == nil || !strings.Contains(err.Error(), "Runtime transport secret must not contain whitespace") {
			t.Fatalf("expected whitespace token error, got: %v", err)
		}
	})

	t.Run("newline in persisted token file", func(t *testing.T) {
		sys := newFakeSystem(t)
		if _, err := prepare(PrepareConfig{}, sys); err != nil {
			t.Fatalf("initial prepare failed: %v", err)
		}
		sys.mustSeedFile(t, "/data/runtime-secret/token", []byte(strings.Repeat("c", 32)+"\n"), 0, 10002, 0o0640)
		_, err := prepare(PrepareConfig{}, sys)
		if err == nil || !strings.Contains(err.Error(), "Runtime transport secret must not contain whitespace") {
			t.Fatalf("expected persisted whitespace token error, got: %v", err)
		}
	})
}

func TestPrepareMarkerMismatchRefused(t *testing.T) {
	sys := newFakeSystem(t)
	if _, err := prepare(PrepareConfig{}, sys); err != nil {
		t.Fatalf("initial prepare failed: %v", err)
	}

	sys.mustSeedFile(t, "/data/runtime/.cpamp-v8-bootstrap", []byte("official-cpa-v8-bootstrap:deadbeef\n"), 0, 0, 0o0444)
	_, err := prepare(PrepareConfig{}, sys)
	if err == nil || !strings.Contains(err.Error(), "Default CPA v8 refuses existing or unknown Runtime data: different bootstrap identity") {
		t.Fatalf("expected different bootstrap identity refusal, got: %v", err)
	}
}

func TestPrepareNonemptyRuntimeRootWithoutMarkerRefused(t *testing.T) {
	sys := newFakeSystem(t)
	sys.mustSeedDir(t, "/data/runtime", 0, 0, 0o0711)
	sys.mustSeedDir(t, "/data/runtime/gateway", 10001, 10001, 0o0700)

	_, err := prepare(PrepareConfig{}, sys)
	if err == nil || !strings.Contains(err.Error(), "Default CPA v8 refuses existing or unknown Runtime data: nonempty volume without v8 bootstrap identity") {
		t.Fatalf("expected nonempty volume refusal, got: %v", err)
	}
}

func TestPreparePreservesHistoricalBootstrapSeedAcrossOfficialSeedChange(t *testing.T) {
	const marker = "/data/runtime/.cpamp-v8-bootstrap"
	const config = "/data/runtime/gateway/config.yaml"
	seed, err := os.ReadFile("../../../../docker/runtime/config.v8.default.seed.yaml")
	if err != nil {
		t.Fatal(err)
	}
	lineage, err := os.ReadFile("../../../../docker/runtime/seed-lineage.json")
	if err != nil {
		t.Fatal(err)
	}
	sys := newFakeSystem(t)
	sys.mustSeedFile(t, DefaultSeedConfigPath, seed, RootUID, RootGID, 0o644)
	if _, err := prepare(PrepareConfig{}, sys); err != nil {
		t.Fatal(err)
	}
	sys.mustSeedFile(t, DefaultSeedLineagePath, lineage, RootUID, RootGID, 0o444)
	sys.mustSeedFile(t, DefaultSeedConfigPath, []byte(testSeedYAML+"# new image seed\n"), RootUID, RootGID, 0o444)
	if _, err := prepare(PrepareConfig{}, sys); err != nil {
		t.Fatalf("expected unmodified historical bootstrap config to be accepted after seed upgrade, got: %v", err)
	}
	if actual, err := sys.ReadFile(config); err != nil || !bytes.Equal(actual, seed) {
		t.Fatalf("historical bootstrap config changed: %v", err)
	}
	if actual, err := sys.ReadFile(marker); err != nil || string(actual) != computeBootstrapIdentity(seed)+"\n" {
		t.Fatalf("bootstrap marker changed: %q, %v", actual, err)
	}

	tampered := append(bytes.Clone(seed), []byte("\n# unknown edit\n")...)
	sys.mustSeedFile(t, config, tampered, CPAUID, CPAGID, GatewayConfigMode)
	if _, err := prepare(PrepareConfig{}, sys); err == nil || !strings.Contains(err.Error(), "modified or incompatible bootstrap config") {
		t.Fatalf("expected tampered bootstrap config to be refused, got: %v", err)
	}
}

func TestPrepareAcceptsBootstrapSeedWithPersistedServerIDAndRefusesTampering(t *testing.T) {
	const config = "/data/runtime/gateway/config.yaml"
	seed, err := os.ReadFile("../../../../docker/runtime/config.v8.default.seed.yaml")
	if err != nil {
		t.Fatal(err)
	}
	sys := newFakeSystem(t)
	sys.mustSeedFile(t, DefaultSeedConfigPath, seed, RootUID, RootGID, 0o444)
	if _, err := prepare(PrepareConfig{}, sys); err != nil {
		t.Fatalf("initial prepare failed: %v", err)
	}

	// Simulate CPA v8.1+ startup persisting server.server-id into the bootstrap seed.
	persisted := []byte(`# Normal v2 bootstrap: official CPA v8, no client/provider credentials.
# CPA's empty-key behavior is permissive. Keep it loopback-only while the
# normal Compose Gateway remains Pending; this is not public admission.
config-version: 8
server:
  host: "127.0.0.1"
  port: 8317
  kv-store:
    sync-mode: "batch"
    ttl-refresh-threshold: 0.5
  server-id: e8e68d36-8bae-44fa-a198-6b19cdaa8741
management:
  allow-remote: false
  secret-key: ""
  disable-control-panel: true
  disable-auto-update-panel: true
access:
  api-keys: []
oauth:
  auth-dir: "/runtime/gateway/auth"
plugins:
  enabled: false
  dir: "/runtime/gateway/plugins"
observability:
  logs:
    logging-to-file: false
  usage:
    usage-statistics-enabled: false
`)
	sys.mustSeedFile(t, config, persisted, CPAUID, CPAGID, GatewayConfigMode)
	if _, err := prepare(PrepareConfig{}, sys); err != nil {
		t.Fatalf("expected CPA v8.1+ server-id bootstrap rewrite to be accepted, got: %v", err)
	}
	if actual, err := sys.ReadFile(config); err != nil || !bytes.Equal(actual, persisted) {
		t.Fatalf("prepare unexpectedly altered persisted bootstrap config: %v", err)
	}

	for _, tc := range []struct {
		name    string
		content []byte
	}{
		{
			name:    "appended unknown comment",
			content: append(bytes.Clone(persisted), []byte("\n# unknown edit\n")...),
		},
		{
			name:    "nil UUID rejected",
			content: bytes.Replace(persisted, []byte("e8e68d36-8bae-44fa-a198-6b19cdaa8741"), []byte("00000000-0000-0000-0000-000000000000"), 1),
		},
		{
			name:    "uppercase UUID rejected",
			content: bytes.Replace(persisted, []byte("e8e68d36-8bae-44fa-a198-6b19cdaa8741"), []byte("E8E68D36-8BAE-44FA-A198-6B19CDAA8741"), 1),
		},
		{
			name:    "modified listener host rejected",
			content: bytes.Replace(persisted, []byte(`host: "127.0.0.1"`), []byte(`host: "0.0.0.0"`), 1),
		},
		{
			name:    "added api key rejected",
			content: bytes.Replace(persisted, []byte("api-keys: []"), []byte("api-keys:\n    - sk-injected"), 1),
		},
		{
			name:    "trailing yaml document rejected",
			content: append(bytes.Clone(persisted), []byte("---\nextra: true\n")...),
		},
		{
			name:    "duplicate server-id rejected",
			content: bytes.Replace(persisted, []byte("  server-id: e8e68d36-8bae-44fa-a198-6b19cdaa8741\n"), []byte("  server-id: e8e68d36-8bae-44fa-a198-6b19cdaa8741\n  server-id: 11111111-1111-4111-8111-111111111111\n"), 1),
		},
		{
			name:    "quoted server-id rejected",
			content: bytes.Replace(persisted, []byte("  server-id: e8e68d36-8bae-44fa-a198-6b19cdaa8741\n"), []byte("  server-id: \"e8e68d36-8bae-44fa-a198-6b19cdaa8741\"\n"), 1),
		},
		{
			name:    "yaml anchor on server-id rejected",
			content: bytes.Replace(persisted, []byte("  server-id: e8e68d36-8bae-44fa-a198-6b19cdaa8741\n"), []byte("  server-id: &sid e8e68d36-8bae-44fa-a198-6b19cdaa8741\n"), 1),
		},
		{
			name:    "yaml merge key rejected",
			content: bytes.Replace(persisted, []byte("server:\n"), []byte("defaults: &d\n  port: 8317\nserver:\n  <<: *d\n"), 1),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sys.mustSeedFile(t, config, tc.content, CPAUID, CPAGID, GatewayConfigMode)
			if _, err := prepare(PrepareConfig{}, sys); err == nil || !strings.Contains(err.Error(), "modified or incompatible bootstrap config") {
				t.Fatalf("expected %s to be refused, got: %v", tc.name, err)
			}
		})
	}
}

func TestPrepareAcceptsHistoricalV81SeedWithPersistedServerIDAndRefusesTampering(t *testing.T) {
	const marker = "/data/runtime/.cpamp-v8-bootstrap"
	const config = "/data/runtime/gateway/config.yaml"

	// Exact prior official default seed (SHA-256 7d2f07c54bb904b6c6691d72a334dddcb6cdf7ad3bd8f346cd71281c1bd2e574).
	priorSeed := []byte(`# Normal v2 bootstrap: official CPA v8, no client/provider credentials.
# CPA's empty-key behavior is permissive. Keep it loopback-only while the
# normal Compose Gateway remains Pending; this is not public admission.
config-version: 8

server:
  host: "127.0.0.1"
  port: 8317

management:
  allow-remote: false
  secret-key: ""
  disable-control-panel: true
  disable-auto-update-panel: true

access:
  api-keys: []

oauth:
  auth-dir: "/runtime/gateway/auth"

plugins:
  enabled: false
  dir: "/runtime/gateway/plugins"

observability:
  logs:
    logging-to-file: false
  usage:
    usage-statistics-enabled: false
`)
	const priorIdentity = "official-cpa-v8-bootstrap:7d2f07c54bb904b6c6691d72a334dddcb6cdf7ad3bd8f346cd71281c1bd2e574"
	if got := computeBootstrapIdentity(priorSeed); got != priorIdentity {
		t.Fatalf("priorSeed identity = %s, want %s", got, priorIdentity)
	}

	// Exact CPA v8.1+ rewrite of priorSeed with persisted server.server-id.
	priorPersisted := []byte(`# Normal v2 bootstrap: official CPA v8, no client/provider credentials.
# CPA's empty-key behavior is permissive. Keep it loopback-only while the
# normal Compose Gateway remains Pending; this is not public admission.
config-version: 8
server:
  host: "127.0.0.1"
  port: 8317
  server-id: e8e68d36-8bae-44fa-a198-6b19cdaa8741
management:
  allow-remote: false
  secret-key: ""
  disable-control-panel: true
  disable-auto-update-panel: true
access:
  api-keys: []
oauth:
  auth-dir: "/runtime/gateway/auth"
plugins:
  enabled: false
  dir: "/runtime/gateway/plugins"
observability:
  logs:
    logging-to-file: false
  usage:
    usage-statistics-enabled: false
`)

	newSeed, err := os.ReadFile("../../../../docker/runtime/config.v8.default.seed.yaml")
	if err != nil {
		t.Fatal(err)
	}
	lineage, err := os.ReadFile("../../../../docker/runtime/seed-lineage.json")
	if err != nil {
		t.Fatal(err)
	}
	if computeBootstrapIdentity(newSeed) == priorIdentity {
		t.Fatalf("expected new packaged seed to differ from priorIdentity %s", priorIdentity)
	}

	sys := newFakeSystem(t)
	// Initialize volume with priorSeed (as older CPAMP release did), then
	// simulate CPA v8.1+ persisting server.server-id, then upgrade packaged
	// seed + seed-lineage.json to the new release.
	sys.mustSeedFile(t, DefaultSeedConfigPath, priorSeed, RootUID, RootGID, 0o444)
	if _, err := prepare(PrepareConfig{}, sys); err != nil {
		t.Fatalf("initial priorSeed prepare: %v", err)
	}
	sys.mustSeedFile(t, config, priorPersisted, CPAUID, CPAGID, GatewayConfigMode)
	sys.mustSeedFile(t, DefaultSeedConfigPath, newSeed, RootUID, RootGID, 0o444)
	sys.mustSeedFile(t, DefaultSeedLineagePath, lineage, RootUID, RootGID, 0o444)

	if _, err := prepare(PrepareConfig{}, sys); err != nil {
		t.Fatalf("expected historical v8.1+ volume with persisted server-id to pass upgrade startup, got: %v", err)
	}
	if actual, err := sys.ReadFile(config); err != nil || !bytes.Equal(actual, priorPersisted) {
		t.Fatalf("historical persisted config changed: %v", err)
	}
	if actual, err := sys.ReadFile(marker); err != nil || string(actual) != priorIdentity+"\n" {
		t.Fatalf("historical bootstrap marker changed: %q, %v", actual, err)
	}

	for _, tc := range []struct {
		name    string
		content []byte
	}{
		{
			name:    "modified host rejected",
			content: bytes.Replace(priorPersisted, []byte(`host: "127.0.0.1"`), []byte(`host: "0.0.0.0"`), 1),
		},
		{
			name:    "extra key rejected",
			content: append(bytes.Clone(priorPersisted), []byte("extra: true\n")...),
		},
		{
			name:    "invalid server-id uuid rejected",
			content: bytes.Replace(priorPersisted, []byte("e8e68d36-8bae-44fa-a198-6b19cdaa8741"), []byte("not-a-uuid"), 1),
		},
		{
			name:    "duplicate server-id rejected",
			content: bytes.Replace(priorPersisted, []byte("  server-id: e8e68d36-8bae-44fa-a198-6b19cdaa8741\n"), []byte("  server-id: e8e68d36-8bae-44fa-a198-6b19cdaa8741\n  server-id: 11111111-1111-4111-8111-111111111111\n"), 1),
		},
		{
			name:    "yaml anchor on server-id rejected",
			content: bytes.Replace(priorPersisted, []byte("  server-id: e8e68d36-8bae-44fa-a198-6b19cdaa8741\n"), []byte("  server-id: &sid e8e68d36-8bae-44fa-a198-6b19cdaa8741\n"), 1),
		},
		{
			name:    "trailing yaml document rejected",
			content: append(bytes.Clone(priorPersisted), []byte("---\nextra: true\n")...),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sys.mustSeedFile(t, config, tc.content, CPAUID, CPAGID, GatewayConfigMode)
			if _, err := prepare(PrepareConfig{}, sys); err == nil || !strings.Contains(err.Error(), "modified or incompatible bootstrap config") {
				t.Fatalf("expected %s to be refused, got: %v", tc.name, err)
			}
		})
	}
}

func TestPrepareRejectsUntrustedBootstrapConfig(t *testing.T) {
	for _, tc := range []struct {
		name     string
		content  []byte
		uid, gid int
		mode     fs.FileMode
	}{
		{"wrong owner", []byte(testSeedYAML), RootUID, CPAGID, GatewayConfigMode},
		{"wrong group", []byte(testSeedYAML), CPAUID, RootGID, GatewayConfigMode},
		{"wrong mode", []byte(testSeedYAML), CPAUID, CPAGID, 0o644},
		{"empty", nil, CPAUID, CPAGID, GatewayConfigMode},
		{"too large", make([]byte, 64<<10+1), CPAUID, CPAGID, GatewayConfigMode},
		{"setuid bit", []byte(testSeedYAML), CPAUID, CPAGID, fs.ModeSetuid | GatewayConfigMode},
		{"setgid bit", []byte(testSeedYAML), CPAUID, CPAGID, fs.ModeSetgid | GatewayConfigMode},
		{"sticky bit", []byte(testSeedYAML), CPAUID, CPAGID, fs.ModeSticky | GatewayConfigMode},
		{"unix 04600 setuid", []byte(testSeedYAML), CPAUID, CPAGID, 0o4600},
		{"unix 01600 sticky", []byte(testSeedYAML), CPAUID, CPAGID, 0o1600},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sys := newFakeSystem(t)
			if _, err := prepare(PrepareConfig{}, sys); err != nil {
				t.Fatal(err)
			}
			sys.mustSeedFile(t, "/data/runtime/gateway/config.yaml", tc.content, tc.uid, tc.gid, tc.mode)
			if _, err := prepare(PrepareConfig{}, sys); err == nil || !strings.Contains(err.Error(), "bootstrap config") {
				t.Fatalf("expected bootstrap config refusal, got %v", err)
			}
		})
	}
}

func TestPrepareSupervisorDirNotRootOwnedRefused(t *testing.T) {
	sys := newFakeSystem(t)
	if _, err := prepare(PrepareConfig{}, sys); err != nil {
		t.Fatalf("initial prepare failed: %v", err)
	}

	if err := sys.Chown("/data/runtime/supervisor", 10001, 10001); err != nil {
		t.Fatalf("chown supervisor dir: %v", err)
	}

	_, err := prepare(PrepareConfig{}, sys)
	if err == nil || !strings.Contains(err.Error(), "Supervisor persisted directory owner is not root: /data/runtime/supervisor (uid 10001)") {
		t.Fatalf("expected non-root supervisor dir refusal, got: %v", err)
	}
}

func TestPrepareSymlinkedGatewayDirRefused(t *testing.T) {
	t.Run("gateway root is symlink when marker present", func(t *testing.T) {
		sys := newFakeSystem(t)
		if _, err := prepare(PrepareConfig{}, sys); err != nil {
			t.Fatalf("initial prepare failed: %v", err)
		}
		sys.mustSeedDir(t, "/data/elsewhere", 10001, 10001, 0o0700)
		sys.mustSeedSymlink(t, "/data/elsewhere", "/data/runtime/gateway", 10001, 10001)

		_, err := prepare(PrepareConfig{}, sys)
		if err == nil || !strings.Contains(err.Error(), "Default CPA v8 refuses existing or unknown Runtime data: invalid Gateway directory") {
			t.Fatalf("expected invalid Gateway directory refusal, got: %v", err)
		}
	})

	t.Run("gateway subdir is symlink", func(t *testing.T) {
		sys := newFakeSystem(t)
		if _, err := prepare(PrepareConfig{}, sys); err != nil {
			t.Fatalf("initial prepare failed: %v", err)
		}
		sys.mustSeedDir(t, "/data/elsewhere", 10001, 10001, 0o0700)
		sys.mustSeedSymlink(t, "/data/elsewhere", "/data/runtime/gateway/auth", 10001, 10001)

		_, err := prepare(PrepareConfig{}, sys)
		if err == nil || !strings.Contains(err.Error(), "Gateway state path is not a real directory: /data/runtime/gateway/auth") {
			t.Fatalf("expected symlinked gateway subdir refusal, got: %v", err)
		}
	})
}

func TestSelectRuntimeRootAndMountPrecedence(t *testing.T) {
	mountinfoWithRuntime := []byte(strings.Join([]string{
		"36 35 0:32 / / rw,relatime - overlay overlay rw",
		"37 36 259:1 /volumes/data /data rw,relatime - ext4 /dev/nvme0n1p1 rw",
		"38 36 259:2 /volumes/runtime /runtime rw,relatime - ext4 /dev/nvme0n1p2 rw",
		"612 36 0:65 / /proc rw,nosuid,nodev,noexec,relatime - proc proc rw",
	}, "\n") + "\n")

	mountinfoWithoutRuntime := []byte(strings.Join([]string{
		"36 35 0:32 / / rw,relatime - overlay overlay rw",
		"37 36 259:1 /volumes/data /data rw,relatime - ext4 /dev/nvme0n1p1 rw",
		"38 36 259:2 /volumes/escaped /runtime\\134sub rw,relatime - ext4 /dev/nvme0n1p2 rw",
		"612 36 0:65 / /proc rw,nosuid,nodev,noexec,relatime - proc proc rw",
	}, "\n") + "\n")

	if got := unescapeMountInfoPath(`/runtime\134sub\040dir\011tab\012nl`); got != "/runtime\\sub dir\ttab\nnl" {
		t.Fatalf("unescapeMountInfoPath = %q, want %q", got, "/runtime\\sub dir\ttab\nnl")
	}

	if got := SelectRuntimeRoot(mountinfoWithRuntime); got != "/runtime" {
		t.Fatalf("SelectRuntimeRoot(with /runtime) = %q, want /runtime", got)
	}
	if got := SelectRuntimeRoot(mountinfoWithoutRuntime); got != "/data/runtime" {
		t.Fatalf("SelectRuntimeRoot(without /runtime) = %q, want /data/runtime", got)
	}

	t.Run("prepare uses /runtime when mounted", func(t *testing.T) {
		sys := newFakeSystem(t)
		sys.mustSeedFile(t, DefaultMountInfoPath, mountinfoWithRuntime, 0, 0, 0o0444)
		sys.mustSeedDir(t, "/runtime", 0, 0, 0o0755)

		prepared, err := prepare(PrepareConfig{}, sys)
		if err != nil {
			t.Fatalf("prepare with /runtime mount failed: %v", err)
		}
		if prepared.RuntimeRoot != "/runtime" {
			t.Fatalf("RuntimeRoot=%q, want /runtime", prepared.RuntimeRoot)
		}
		sys.assertNode(t, "/runtime", 0, 0, 0o0711, true)
		sys.assertNode(t, "/runtime/.cpamp-v8-bootstrap", 0, 0, 0o0444, false)
		sys.assertNode(t, "/data", 0, 10002, 0o1771, true)
		sys.assertNode(t, "/data/runtime-secret", 0, 10002, 0o0750, true)
		sys.assertNode(t, "/data/runtime-secret/token", 0, 10002, 0o0640, false)
		if prepared.IngressStateDir != "/data/ingress-state" {
			t.Fatalf("IngressStateDir=%q, want /data/ingress-state", prepared.IngressStateDir)
		}
		sys.assertNode(t, "/data/ingress-state", IngressUID, IngressGID, IngressStateDirMode, true)
	})

	t.Run("prepare uses /data/runtime when /runtime is not mounted", func(t *testing.T) {
		sys := newFakeSystem(t)
		sys.mustSeedFile(t, DefaultMountInfoPath, mountinfoWithoutRuntime, 0, 0, 0o0444)

		prepared, err := prepare(PrepareConfig{}, sys)
		if err != nil {
			t.Fatalf("prepare without /runtime mount failed: %v", err)
		}
		if prepared.RuntimeRoot != "/data/runtime" {
			t.Fatalf("RuntimeRoot=%q, want /data/runtime", prepared.RuntimeRoot)
		}
		sys.assertNode(t, "/data/runtime", 0, 0, 0o0711, true)
	})
}

func TestPrepareCPAIdentityAndSupervisorEnv(t *testing.T) {
	t.Run("non-decimal CPA UID refused", func(t *testing.T) {
		sys := newFakeSystem(t)
		_, err := prepare(PrepareConfig{CPAUIDEnv: "abc"}, sys)
		if err == nil || !strings.Contains(err.Error(), "Runtime CPA UID/GID must be positive decimal integers") {
			t.Fatalf("expected positive decimal integer error, got: %v", err)
		}
	})

	t.Run("zero CPA UID refused", func(t *testing.T) {
		sys := newFakeSystem(t)
		_, err := prepare(PrepareConfig{CPAUIDEnv: "0"}, sys)
		if err == nil || !strings.Contains(err.Error(), "Runtime CPA UID/GID must be positive decimal integers") {
			t.Fatalf("expected positive decimal integer error, got: %v", err)
		}
	})

	t.Run("passwd mismatch refused", func(t *testing.T) {
		sys := newFakeSystem(t)
		sys.mustSeedFile(t, DefaultPasswdPath, []byte("cpamp-cpa:x:20001:10001:CPA:/nonexistent:/sbin/nologin\n"), 0, 0, 0o0644)
		_, err := prepare(PrepareConfig{}, sys)
		if err == nil || !strings.Contains(err.Error(), "Runtime CPA UID/GID does not match the image-owned cpamp-cpa identity") {
			t.Fatalf("expected passwd identity mismatch error, got: %v", err)
		}
	})

	t.Run("SupervisorEnv contains required keys", func(t *testing.T) {
		sys := newFakeSystem(t)
		prepared, err := prepare(PrepareConfig{}, sys)
		if err != nil {
			t.Fatalf("prepare failed: %v", err)
		}
		env := strings.Join(prepared.SupervisorEnv(), "\n")
		for _, want := range []string{
			"CPAMP_RUNTIME_ADDR=127.0.0.1:9081",
			"CPAMP_RUNTIME_IDENTITY=embedded-default",
			"CPAMP_RUNTIME_TOKEN=" + prepared.RuntimeToken,
			"CPAMP_RUNTIME_JOURNAL_PATH=/data/runtime/supervisor/operations.sqlite",
			"CPAMP_CPA_EXECUTABLE=/usr/local/bin/cli-proxy-api",
			"CPAMP_CPA_ARTIFACT_MANIFEST=/usr/local/share/cpamp/runtime/cpa-artifact.json",
			"CPAMP_RUNTIME_CPA_ADDR=127.0.0.1:8317",
			"CPAMP_RUNTIME_CPA_LISTEN_LOOPBACK=1",
			"CPAMP_RUNTIME_CPA_UID=10001",
			"CPAMP_RUNTIME_CPA_GID=10001",
		} {
			if !strings.Contains(env, want) {
				t.Fatalf("SupervisorEnv missing %q in:\n%s", want, env)
			}
		}
	})
}

func TestPrepareArtifactManifestV8BootstrapSelection(t *testing.T) {
	t.Run("v8 manifest enforces bootstrap guard", func(t *testing.T) {
		sys := newFakeSystem(t)
		if _, err := prepare(PrepareConfig{}, sys); err != nil {
			t.Fatalf("initial v8 prepare failed: %v", err)
		}
		sys.assertNode(t, "/data/runtime/.cpamp-v8-bootstrap", 0, 0, 0o0444, false)
		sys.mustSeedFile(t, "/data/runtime/gateway/config.yaml", nil, CPAUID, CPAGID, GatewayConfigMode)
		if _, err := prepare(PrepareConfig{}, sys); err == nil || !strings.Contains(err.Error(), "invalid bootstrap config size") {
			t.Fatalf("expected v8 manifest to refuse empty config, got: %v", err)
		}
	})
	t.Run("v7 manifest (6.x) skips bootstrap guard and survives modified config across re-prepare", func(t *testing.T) {
		sys := newFakeSystem(t)
		sys.mustSeedFile(t, DefaultCPAArtifactManifestPath, []byte(`{"schemaVersion":1,"engine":"cpa","version":"6.9.15","artifactId":"sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}`), 0, 0, 0o0644)

		if _, err := prepare(PrepareConfig{}, sys); err != nil {
			t.Fatalf("initial v7 manifest prepare failed: %v", err)
		}
		if _, err := sys.Lstat("/data/runtime/.cpamp-v8-bootstrap"); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("expected no .cpamp-v8-bootstrap marker in v7 mode, got err=%v", err)
		}

		modifiedConfig := []byte(testSeedYAML + "# operator comment\n")
		sys.mustSeedFile(t, "/data/runtime/gateway/config.yaml", modifiedConfig, 10001, 10001, 0o0600)

		if _, err := prepare(PrepareConfig{}, sys); err != nil {
			t.Fatalf("v7 manifest restart after config edit should succeed, got: %v", err)
		}
		gotCfg, err := sys.ReadFile("/data/runtime/gateway/config.yaml")
		if err != nil || !bytes.Equal(gotCfg, modifiedConfig) {
			t.Fatalf("v7 config was overwritten or unreadable: %q (err=%v)", string(gotCfg), err)
		}
	})

	t.Run("malformed manifest refuses fail-closed", func(t *testing.T) {
		validID := "sha256:e48c85c75a19adae186cbee590f6e6143fd8085417d8066b545e8533877175f7"
		for _, tc := range []struct {
			name    string
			payload string
		}{
			{
				name:    "invalid JSON syntax",
				payload: `{not-valid-json`,
			},
			{
				name:    "empty version",
				payload: `{"schemaVersion":1,"engine":"cpa","version":"","artifactId":"` + validID + `"}`,
			},
			{
				name:    "invalid semver 7.invalid",
				payload: `{"schemaVersion":1,"engine":"cpa","version":"7.invalid","artifactId":"` + validID + `"}`,
			},
			{
				name:    "trailing garbage after valid object",
				payload: `{"schemaVersion":1,"engine":"cpa","version":"8.0.55","artifactId":"` + validID + `"} trailing`,
			},
			{
				name:    "invalid artifactId",
				payload: `{"schemaVersion":1,"engine":"cpa","version":"8.0.55","artifactId":"sha256:short"}`,
			},
		} {
			sys := newFakeSystem(t)
			sys.mustSeedFile(t, DefaultCPAArtifactManifestPath, []byte(tc.payload), 0, 0, 0o0644)
			if _, err := prepare(PrepareConfig{}, sys); err == nil {
				t.Fatalf("expected malformed manifest (%s) to fail closed, but prepare succeeded", tc.name)
			}
		}
	})
	t.Run("missing manifest refuses fail-closed", func(t *testing.T) {
		sys := newFakeSystem(t)
		if err := sys.Remove(DefaultCPAArtifactManifestPath); err != nil {
			t.Fatalf("remove manifest: %v", err)
		}
		if _, err := prepare(PrepareConfig{}, sys); err == nil || !strings.Contains(err.Error(), "failed to read CPA artifact manifest") {
			t.Fatalf("expected missing manifest error, got: %v", err)
		}
	})
}

func TestPrepareIgnoresManifestEnvOverrideForBootstrapDecision(t *testing.T) {
	sys := newFakeSystem(t)
	// The env override points at a valid 7.x manifest that would otherwise skip
	// the v8 guard.
	sys.mustSeedFile(t, "/data/forged/cpa-artifact.json", []byte(`{"schemaVersion":1,"engine":"cpa","version":"6.9.15","artifactId":"sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}`), 0, 0, 0o0644)
	// Unknown non-empty runtime root without a bootstrap marker.
	sys.mustSeedDir(t, "/data/runtime", 0, 0, 0o0711)
	sys.mustSeedDir(t, "/data/runtime/unknown", 0, 0, 0o0700)

	before := sys.mutations
	_, err := prepare(PrepareConfig{CPAArtifactManifestPath: "/data/forged/cpa-artifact.json"}, sys)
	if err == nil || !strings.Contains(err.Error(), "nonempty volume without v8 bootstrap identity") {
		t.Fatalf("expected v8 refusal despite forged 7.x manifest env, got: %v", err)
	}
	if sys.mutations != before {
		t.Fatalf("refusal mutated the volume %d times; want 0", sys.mutations-before)
	}
}

func TestPrepareRefusesNonLoopbackServiceAddresses(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  PrepareConfig
		want string
	}{
		{name: "supervisor wildcard addr", cfg: PrepareConfig{RuntimeAddr: "0.0.0.0:9081"}, want: "CPAMP_RUNTIME_ADDR must be the canonical loopback address 127.0.0.1:9081"},
		{name: "supervisor hostname addr", cfg: PrepareConfig{RuntimeAddr: "example.com:9081"}, want: "CPAMP_RUNTIME_ADDR must be the canonical loopback address 127.0.0.1:9081"},
		{name: "supervisor non-canonical port", cfg: PrepareConfig{RuntimeAddr: "127.0.0.1:9000"}, want: "CPAMP_RUNTIME_ADDR must be the canonical loopback address 127.0.0.1:9081"},
		{name: "supervisor ipv6 loopback", cfg: PrepareConfig{RuntimeAddr: "[::1]:9081"}, want: "CPAMP_RUNTIME_ADDR must be the canonical loopback address 127.0.0.1:9081"},
		{name: "supervisor alternate ipv4 loopback", cfg: PrepareConfig{RuntimeAddr: "127.0.0.2:9081"}, want: "CPAMP_RUNTIME_ADDR must be the canonical loopback address 127.0.0.1:9081"},
		{name: "supervisor localhost name", cfg: PrepareConfig{RuntimeAddr: "localhost:9081"}, want: "CPAMP_RUNTIME_ADDR must be the canonical loopback address 127.0.0.1:9081"},
		{name: "cpa wildcard addr", cfg: PrepareConfig{RuntimeCPAAddr: "0.0.0.0:8317"}, want: "CPAMP_RUNTIME_CPA_ADDR must be the canonical loopback address 127.0.0.1:8317"},
		{name: "cpa non-canonical port", cfg: PrepareConfig{RuntimeCPAAddr: "127.0.0.1:9000"}, want: "CPAMP_RUNTIME_CPA_ADDR must be the canonical loopback address 127.0.0.1:8317"},
		{name: "cpa ipv6 loopback", cfg: PrepareConfig{RuntimeCPAAddr: "[::1]:8317"}, want: "CPAMP_RUNTIME_CPA_ADDR must be the canonical loopback address 127.0.0.1:8317"},
		{name: "cpa alternate ipv4 loopback", cfg: PrepareConfig{RuntimeCPAAddr: "127.0.0.2:8317"}, want: "CPAMP_RUNTIME_CPA_ADDR must be the canonical loopback address 127.0.0.1:8317"},
		{name: "cpa localhost name", cfg: PrepareConfig{RuntimeCPAAddr: "localhost:8317"}, want: "CPAMP_RUNTIME_CPA_ADDR must be the canonical loopback address 127.0.0.1:8317"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sys := newFakeSystem(t)
			before := sys.mutations
			_, err := prepare(tc.cfg, sys)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected %q, got: %v", tc.want, err)
			}
			if sys.mutations != before {
				t.Fatalf("refusal mutated the volume %d times; want 0", sys.mutations-before)
			}
		})
	}

	t.Run("exact canonical values accepted", func(t *testing.T) {
		sys := newFakeSystem(t)
		got, err := prepare(PrepareConfig{
			RuntimeAddr:    DefaultRuntimeAddr,
			RuntimeCPAAddr: DefaultRuntimeCPAAddr,
		}, sys)
		if err != nil {
			t.Fatalf("expected canonical addresses to succeed, got: %v", err)
		}
		if got.RuntimeAddr != DefaultRuntimeAddr || got.RuntimeCPAAddr != DefaultRuntimeCPAAddr {
			t.Fatalf("got RuntimeAddr=%q RuntimeCPAAddr=%q", got.RuntimeAddr, got.RuntimeCPAAddr)
		}
	})
}

func TestPrepareStopsWhenCanceledDuringGatewayWalk(t *testing.T) {
	cases := []struct {
		name          string
		preCancel     bool
		triggerOp     string
		triggerPath   string
		wantZeroDirty bool
	}{
		{
			name:          "pre-canceled before prepare starts",
			preCancel:     true,
			wantZeroDirty: true,
		},
		{
			name:          "canceled after mountinfo read before seed/manifest check",
			triggerOp:     "readfile",
			triggerPath:   DefaultMountInfoPath,
			wantZeroDirty: true,
		},
		{
			name:          "canceled after checkV8Bootstrap before first volume mutation",
			triggerOp:     "lstat",
			triggerPath:   "/data/runtime/.cpamp-v8-bootstrap",
			wantZeroDirty: true,
		},
		{
			name:        "canceled mid-critical-section finishes marker+config before stopping at gateway walk",
			triggerOp:   "mkdir",
			triggerPath: "/data/runtime",
		},
		{
			name:        "canceled after gateway config link finishes marker before stopping at gateway walk",
			triggerOp:   "link",
			triggerPath: "/data/runtime/gateway/config.yaml",
		},
		{
			name:        "canceled at gateway root lchown before auth entry",
			triggerOp:   "lchown",
			triggerPath: "/data/runtime/gateway",
		},
		{
			name:        "canceled at gateway/auth lchown before config.yaml entry",
			triggerOp:   "lchown",
			triggerPath: "/data/runtime/gateway/auth",
		},
		{
			name:        "canceled at gateway/config.yaml lchown before logs entry",
			triggerOp:   "lchown",
			triggerPath: "/data/runtime/gateway/config.yaml",
		},
		{
			name:        "canceled at gateway/logs lchown before plugins entry",
			triggerOp:   "lchown",
			triggerPath: "/data/runtime/gateway/logs",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sys := newFakeSystem(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.preCancel {
				cancel()
			} else {
				sys.opHook = func(op, path string) {
					if op == tc.triggerOp && path == tc.triggerPath {
						cancel()
					}
				}
			}

			before := sys.mutations
			if _, err := prepareContext(ctx, PrepareConfig{}, sys); !errors.Is(err, context.Canceled) {
				t.Fatalf("expected context.Canceled, got: %v", err)
			}
			if tc.wantZeroDirty && sys.mutations != before {
				t.Fatalf("pre-mutation cancellation mutated volume %d times; want 0", sys.mutations-before)
			}

			sys.opHook = nil
			got, err := prepare(PrepareConfig{}, sys)
			if err != nil {
				t.Fatalf("second prepare after cancellation failed: %v", err)
			}
			sys.assertNode(t, "/data", 0, 10002, 0o1771, true)
			sys.assertNode(t, "/data/runtime", 0, 0, 0o0711, true)
			sys.assertNode(t, "/data/runtime/.cpamp-v8-bootstrap", 0, 0, 0o0444, false)
			sys.assertNode(t, "/data/runtime/supervisor", 0, 10001, 0o0710, true)
			sys.assertNode(t, "/data/runtime/gateway", 10001, 10001, 0o0700, true)
			sys.assertNode(t, "/data/runtime/gateway/auth", 10001, 10001, 0o0700, true)
			sys.assertNode(t, "/data/runtime/gateway/logs", 10001, 10001, 0o0700, true)
			sys.assertNode(t, "/data/runtime/gateway/plugins", 10001, 10001, 0o0700, true)
			sys.assertNode(t, "/data/runtime/gateway/config.yaml", 10001, 10001, 0o0600, false)
			sys.assertNode(t, "/data/runtime-secret/token", 0, 10002, 0o0640, false)
			sys.assertNode(t, "/data/ingress-state", IngressUID, IngressGID, IngressStateDirMode, true)
			if got.RuntimeToken == "" {
				t.Fatalf("expected non-empty RuntimeToken after second prepare")
			}
		})
	}
}

func TestShutdownBudgetFitsContainerGrace(t *testing.T) {
	fixed := ShutdownFixedBudget()
	wantFixed := IngressDrainGraceExtra +
		ManagerShutdownTimeout +
		SupervisorShutdownTimeout +
		ProcessGroupKillGrace +
		4*SIGKILLReapWait +
		3*ChildIODrainTimeout
	if fixed != wantFixed {
		t.Fatalf("fixed shutdown budget=%s, want %s", fixed, wantFixed)
	}
	if fixed != 45*time.Second {
		t.Fatalf("fixed shutdown budget=%s, want 45s", fixed)
	}
	if fixed > ShutdownFixedBudgetLimit {
		t.Fatalf("fixed shutdown budget %s exceeds limit %s", fixed, ShutdownFixedBudgetLimit)
	}
	drain := DefaultDrainTimeout
	if drain+fixed > drain+ShutdownFixedBudgetLimit {
		t.Fatalf("drain+fixed=%s exceeds drain+limit=%s", drain+fixed, drain+ShutdownFixedBudgetLimit)
	}
	if drain+ShutdownFixedBudgetLimit > 150*time.Second {
		t.Fatalf("default container grace must cover drain+limit (%s)", drain+ShutdownFixedBudgetLimit)
	}
}

func TestWalkGatewayDirFDRefusesMultiHardlinkedRegularFiles(t *testing.T) {
	base := t.TempDir()
	layout := ResolveRuntimeLayout(
		filepath.Join(base, "data"),
		filepath.Join(base, "data", "runtime"),
		filepath.Join(base, "data", "runtime-secret", "token"),
	)
	for _, dir := range layout.GatewayDirs() {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(layout.GatewayConfigPath, []byte(testSeedYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	uid := os.Getuid()
	gid := os.Getgid()
	if err := repairGatewayTreeNoFollowFD(context.Background(), layout, uid, gid); err != nil {
		t.Fatalf("single-link gateway repair unexpectedly failed: %v", err)
	}

	outsideTarget := filepath.Join(base, "outside-regular.json")
	if err := os.WriteFile(outsideTarget, []byte(`{"token":"secret"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	hardlinkedChild := filepath.Join(layout.GatewayAuthDir, "linked-credential.json")
	if err := os.Link(outsideTarget, hardlinkedChild); err != nil {
		t.Fatal(err)
	}

	err := repairGatewayTreeNoFollowFD(context.Background(), layout, uid, gid)
	if err == nil || !strings.Contains(err.Error(), "multiple hard links") {
		t.Fatalf("expected multi-hardlinked regular file refusal, got: %v", err)
	}

	if err := os.Remove(outsideTarget); err != nil {
		t.Fatal(err)
	}
	if err := repairGatewayTreeNoFollowFD(context.Background(), layout, uid, gid); err != nil {
		t.Fatalf("gateway repair after dropping extra hard link failed: %v", err)
	}
}

func TestWalkGatewayDirFDBindsDescriptorAndEnforcesTypeDeviceAndDepthBounds(t *testing.T) {
	newSeededLayout := func(t *testing.T) (string, RuntimeLayout) {
		t.Helper()
		base := t.TempDir()
		layout := ResolveRuntimeLayout(
			filepath.Join(base, "data"),
			filepath.Join(base, "data", "runtime"),
			filepath.Join(base, "data", "runtime-secret", "token"),
		)
		for _, dir := range layout.GatewayDirs() {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(layout.GatewayConfigPath, []byte(testSeedYAML), 0o600); err != nil {
			t.Fatal(err)
		}
		return base, layout
	}

	t.Run("binds_fstat_and_fchown_to_open_descriptor_up_to_depth_16", func(t *testing.T) {
		_, layout := newSeededLayout(t)
		// auth is depth 1; create d2..d15 (depth 2..15) and leaf.json at depth 16.
		deepDir := layout.GatewayAuthDir
		for d := 2; d <= maxGatewayWalkDepth-1; d++ {
			deepDir = filepath.Join(deepDir, "d"+strconv.Itoa(d))
		}
		if err := os.MkdirAll(deepDir, 0o750); err != nil {
			t.Fatal(err)
		}
		leafFile := filepath.Join(deepDir, "leaf.json")
		if err := os.WriteFile(leafFile, []byte(`{"ok":true}`), 0o600); err != nil {
			t.Fatal(err)
		}

		var rootSt unix.Stat_t
		if err := unix.Lstat(layout.GatewayDir, &rootSt); err != nil {
			t.Fatal(err)
		}
		var leafSt unix.Stat_t
		if err := unix.Lstat(leafFile, &leafSt); err != nil {
			t.Fatal(err)
		}

		visitedInodes := make(map[uint64]bool)
		err := repairGatewayTreeNoFollowFDWithChown(context.Background(), layout, os.Getuid(), os.Getgid(), func(fd, uid, gid int) error {
			if fd < 0 {
				t.Fatalf("expected valid open fd >= 0, got %d", fd)
			}
			var st unix.Stat_t
			if err := unix.Fstat(fd, &st); err != nil {
				t.Fatalf("fstat bound chown fd: %v", err)
			}
			if uint64(st.Dev) != uint64(rootSt.Dev) {
				t.Fatalf("fd device = %d, want %d", st.Dev, rootSt.Dev)
			}
			mode := st.Mode & unix.S_IFMT
			if mode != unix.S_IFDIR && (mode != unix.S_IFREG || uint64(st.Nlink) > 1) {
				t.Fatalf("unexpected mode/nlink on chown fd: mode=%#o nlink=%d", mode, st.Nlink)
			}
			visitedInodes[uint64(st.Ino)] = true
			return fchownGatewayEntryFD(fd, uid, gid)
		})
		if err != nil {
			t.Fatalf("repairGatewayTreeNoFollowFDWithChown at depth 16: %v", err)
		}
		if !visitedInodes[uint64(leafSt.Ino)] {
			t.Fatal("expected leaf.json at depth 16 to be visited via bound descriptor")
		}
	})

	t.Run("refuses_symlink_entry_inside_gateway_subdir_without_chown", func(t *testing.T) {
		base, layout := newSeededLayout(t)
		outsideFile := filepath.Join(base, "outside-secret.json")
		if err := os.WriteFile(outsideFile, []byte(`{"secret":1}`), 0o600); err != nil {
			t.Fatal(err)
		}
		var outsideSt unix.Stat_t
		if err := unix.Lstat(outsideFile, &outsideSt); err != nil {
			t.Fatal(err)
		}
		linkPath := filepath.Join(layout.GatewayAuthDir, "linked-secret.json")
		if err := os.Symlink(outsideFile, linkPath); err != nil {
			t.Fatal(err)
		}
		var linkSt unix.Stat_t
		if err := unix.Lstat(linkPath, &linkSt); err != nil {
			t.Fatal(err)
		}

		err := repairGatewayTreeNoFollowFDWithChown(context.Background(), layout, os.Getuid(), os.Getgid(), func(fd, uid, gid int) error {
			var st unix.Stat_t
			if err := unix.Fstat(fd, &st); err == nil {
				if uint64(st.Ino) == uint64(outsideSt.Ino) || uint64(st.Ino) == uint64(linkSt.Ino) {
					t.Fatalf("unexpected chown on symlink or target inode %d", uint64(st.Ino))
				}
			}
			return fchownGatewayEntryFD(fd, uid, gid)
		})
		if err == nil || !strings.Contains(err.Error(), "unsupported file type") {
			t.Fatalf("expected symlink refusal, got: %v", err)
		}
	})

	t.Run("refuses_special_fifo_entry_without_blocking_or_chown", func(t *testing.T) {
		_, layout := newSeededLayout(t)
		fifoPath := filepath.Join(layout.GatewayPluginsDir, "state.fifo")
		if err := unix.Mkfifo(fifoPath, 0o600); err != nil {
			t.Fatalf("mkfifo: %v", err)
		}
		var fifoSt unix.Stat_t
		if err := unix.Lstat(fifoPath, &fifoSt); err != nil {
			t.Fatal(err)
		}

		err := repairGatewayTreeNoFollowFDWithChown(context.Background(), layout, os.Getuid(), os.Getgid(), func(fd, uid, gid int) error {
			var st unix.Stat_t
			if err := unix.Fstat(fd, &st); err == nil && uint64(st.Ino) == uint64(fifoSt.Ino) {
				t.Fatalf("unexpected chown on FIFO inode %d", uint64(st.Ino))
			}
			return fchownGatewayEntryFD(fd, uid, gid)
		})
		if err == nil || !strings.Contains(err.Error(), "unsupported file type") {
			t.Fatalf("expected FIFO refusal, got: %v", err)
		}
	})

	t.Run("refuses_cross_device_entry_and_depth_above_16", func(t *testing.T) {
		_, layout := newSeededLayout(t)
		rootFD, rootDev, err := openRealDirFDWithDev(unix.AT_FDCWD, layout.GatewayDir, layout.GatewayDir)
		if err != nil {
			t.Fatal(err)
		}
		defer unix.Close(rootFD)

		crossErr := visitGatewayChildFD(
			context.Background(),
			rootFD,
			layout.GatewayDir,
			"config.yaml",
			rootDev^1,
			1,
			os.Getuid(),
			os.Getgid(),
			func(int, int, int) error {
				t.Fatal("unexpected chown on cross-device entry")
				return nil
			},
		)
		if crossErr == nil || !strings.Contains(crossErr.Error(), "crosses filesystem boundary") {
			t.Fatalf("expected cross-device refusal, got: %v", crossErr)
		}

		// plugins is depth 1; create d2..d17 so d17 exceeds maxGatewayWalkDepth (16).
		tooDeep := layout.GatewayPluginsDir
		for d := 2; d <= maxGatewayWalkDepth+1; d++ {
			tooDeep = filepath.Join(tooDeep, "d"+strconv.Itoa(d))
		}
		if err := os.MkdirAll(tooDeep, 0o750); err != nil {
			t.Fatal(err)
		}
		depthErr := repairGatewayTreeNoFollowFDWithChown(context.Background(), layout, os.Getuid(), os.Getgid(), fchownGatewayEntryFD)
		if depthErr == nil || !strings.Contains(depthErr.Error(), "exceeds maximum depth 16") {
			t.Fatalf("expected depth > 16 refusal, got: %v", depthErr)
		}
	})
}

func TestPrepareCustomPrefixAndStrictBootstrapValidation(t *testing.T) {
	officialSeed, err := os.ReadFile("../../../../docker/runtime/config.v8.default.seed.yaml")
	if err != nil {
		t.Fatal(err)
	}
	officialLineage, err := os.ReadFile("../../../../docker/runtime/seed-lineage.json")
	if err != nil {
		t.Fatal(err)
	}

	t.Run("custom prefix derives sibling seed-lineage.json and honors custom manifest", func(t *testing.T) {
		const (
			customRuntimeShare = "/opt/cpamp/share/cpamp/runtime"
			customSeedPath     = customRuntimeShare + "/config.seed.yaml"
			customLineagePath  = customRuntimeShare + "/seed-lineage.json"
			customManifestPath = customRuntimeShare + "/cpa-artifact.json"
		)
		sys := newFakeSystem(t)
		manifestBytes, err := sys.ReadFile(DefaultCPAArtifactManifestPath)
		if err != nil {
			t.Fatal(err)
		}
		// Remove Docker default paths so any hardcoded /usr/local/share lookup fails.
		if err := sys.Remove(DefaultSeedConfigPath); err != nil {
			t.Fatal(err)
		}
		if err := sys.Remove(DefaultCPAArtifactManifestPath); err != nil {
			t.Fatal(err)
		}

		sys.mustSeedFile(t, customSeedPath, officialSeed, RootUID, RootGID, 0o0644)
		sys.mustSeedFile(t, customManifestPath, manifestBytes, RootUID, RootGID, 0o0644)

		cfg := PrepareConfig{
			SeedConfigPath:          customSeedPath,
			CPAArtifactManifestPath: customManifestPath,
		}
		if _, err := prepare(cfg, sys); err != nil {
			t.Fatalf("initial custom-prefix prepare failed: %v", err)
		}

		// Seed lineage at the derived sibling path and update the seed config.
		sys.mustSeedFile(t, customLineagePath, officialLineage, RootUID, RootGID, 0o0644)
		sys.mustSeedFile(t, customSeedPath, []byte(testSeedYAML+"# updated custom prefix seed\n"), RootUID, RootGID, 0o0644)
		if _, err := prepare(cfg, sys); err != nil {
			t.Fatalf("custom-prefix prepare across official seed change failed: %v", err)
		}
		if got, err := sys.ReadFile("/data/runtime/gateway/config.yaml"); err != nil || !bytes.Equal(got, officialSeed) {
			t.Fatalf("historical bootstrap config was not preserved: %q, %v", got, err)
		}

		// Explicit SeedLineagePath overrides sibling derivation.
		if err := sys.Remove(customLineagePath); err != nil {
			t.Fatal(err)
		}
		const explicitLineagePath = "/opt/cpamp/etc/seed-lineage.json"
		sys.mustSeedFile(t, explicitLineagePath, officialLineage, RootUID, RootGID, 0o0644)
		cfgExplicit := cfg
		cfgExplicit.SeedLineagePath = explicitLineagePath
		if _, err := prepare(cfgExplicit, sys); err != nil {
			t.Fatalf("prepare with explicit SeedLineagePath failed: %v", err)
		}

		// Custom-prefix v6/v7 manifest is honored when DefaultCPAArtifactManifestPath is absent.
		sysV7 := newFakeSystem(t)
		if err := sysV7.Remove(DefaultSeedConfigPath); err != nil {
			t.Fatal(err)
		}
		if err := sysV7.Remove(DefaultCPAArtifactManifestPath); err != nil {
			t.Fatal(err)
		}
		sysV7.mustSeedFile(t, customSeedPath, []byte(testSeedYAML), RootUID, RootGID, 0o0644)
		sysV7.mustSeedFile(t, customManifestPath, []byte(`{"schemaVersion":1,"engine":"cpa","version":"6.9.15","artifactId":"sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}`), RootUID, RootGID, 0o0644)
		if _, err := prepare(cfg, sysV7); err != nil {
			t.Fatalf("custom-prefix v6 manifest prepare failed: %v", err)
		}
		if _, err := sysV7.Lstat("/data/runtime/.cpamp-v8-bootstrap"); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("expected no v8 bootstrap marker for custom-prefix v6 manifest, got err=%v", err)
		}

		// Env override CPAMP_CPA_ARTIFACT_MANIFEST still cannot disable v8 bootstrap enforcement.
		t.Setenv("CPAMP_CPA_ARTIFACT_MANIFEST", customManifestPath)
		sysEnv := newFakeSystem(t)
		sysEnv.mustSeedFile(t, customManifestPath, []byte(`{"schemaVersion":1,"engine":"cpa","version":"6.9.15","artifactId":"sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}`), RootUID, RootGID, 0o0644)
		sysEnv.mustSeedDir(t, "/data/runtime", 0, 0, 0o0711)
		sysEnv.mustSeedDir(t, "/data/runtime/unknown", 0, 0, 0o0700)
		if _, err := prepare(PrepareConfigFromEnv(), sysEnv); err == nil || !strings.Contains(err.Error(), "nonempty volume without v8 bootstrap identity") {
			t.Fatalf("expected PrepareConfigFromEnv to enforce DefaultCPAArtifactManifestPath, got: %v", err)
		}
	})

	t.Run("untrusted or malformed seed-lineage.json fails closed without mutation", func(t *testing.T) {
		cases := []struct {
			name  string
			setup func(*testing.T, *fakeSystem)
		}{
			{
				name: "corrupt JSON",
				setup: func(t *testing.T, sys *fakeSystem) {
					sys.mustSeedFile(t, DefaultSeedLineagePath, []byte("{corrupt"), RootUID, RootGID, 0o0644)
				},
			},
			{
				name: "unsupported schemaVersion",
				setup: func(t *testing.T, sys *fakeSystem) {
					sys.mustSeedFile(t, DefaultSeedLineagePath, []byte(`{"schemaVersion":2,"acceptedBootstrapIdentities":[]}`), RootUID, RootGID, 0o0644)
				},
			},
			{
				name: "trailing JSON content",
				setup: func(t *testing.T, sys *fakeSystem) {
					sys.mustSeedFile(t, DefaultSeedLineagePath, append(append([]byte(nil), officialLineage...), []byte(" {}")...), RootUID, RootGID, 0o0644)
				},
			},
			{
				name: "invalid identity digest",
				setup: func(t *testing.T, sys *fakeSystem) {
					sys.mustSeedFile(t, DefaultSeedLineagePath, []byte(`{"schemaVersion":1,"acceptedBootstrapIdentities":["official-cpa-v8-bootstrap:short"]}`), RootUID, RootGID, 0o0644)
				},
			},
			{
				name: "non-root UID",
				setup: func(t *testing.T, sys *fakeSystem) {
					sys.mustSeedFile(t, DefaultSeedLineagePath, officialLineage, 1000, RootGID, 0o0644)
				},
			},
			{
				name: "non-root GID",
				setup: func(t *testing.T, sys *fakeSystem) {
					sys.mustSeedFile(t, DefaultSeedLineagePath, officialLineage, RootUID, 1000, 0o0644)
				},
			},
			{
				name: "group-writable",
				setup: func(t *testing.T, sys *fakeSystem) {
					sys.mustSeedFile(t, DefaultSeedLineagePath, officialLineage, RootUID, RootGID, 0o0664)
				},
			},
			{
				name: "world-writable",
				setup: func(t *testing.T, sys *fakeSystem) {
					sys.mustSeedFile(t, DefaultSeedLineagePath, officialLineage, RootUID, RootGID, 0o0646)
				},
			},
			{
				name: "setuid bit",
				setup: func(t *testing.T, sys *fakeSystem) {
					sys.mustSeedFile(t, DefaultSeedLineagePath, officialLineage, RootUID, RootGID, fs.ModeSetuid|0o0644)
				},
			},
			{
				name: "sticky bit",
				setup: func(t *testing.T, sys *fakeSystem) {
					sys.mustSeedFile(t, DefaultSeedLineagePath, officialLineage, RootUID, RootGID, fs.ModeSticky|0o0644)
				},
			},
			{
				name: "symlink",
				setup: func(t *testing.T, sys *fakeSystem) {
					sys.mustSeedFile(t, "/usr/local/share/cpamp/runtime/real-lineage.json", officialLineage, RootUID, RootGID, 0o0644)
					sys.mustSeedSymlink(t, "/usr/local/share/cpamp/runtime/real-lineage.json", DefaultSeedLineagePath, RootUID, RootGID)
				},
			},
			{
				name: "empty file",
				setup: func(t *testing.T, sys *fakeSystem) {
					sys.mustSeedFile(t, DefaultSeedLineagePath, nil, RootUID, RootGID, 0o0644)
				},
			},
			{
				name: "oversized file",
				setup: func(t *testing.T, sys *fakeSystem) {
					sys.mustSeedFile(t, DefaultSeedLineagePath, bytes.Repeat([]byte(" "), maxSeedLineageBytes+1), RootUID, RootGID, 0o0644)
				},
			},
			{
				name: "read error",
				setup: func(t *testing.T, sys *fakeSystem) {
					sys.mustSeedFile(t, DefaultSeedLineagePath, officialLineage, RootUID, RootGID, 0o0644)
					sys.readFileErr = map[string]error{DefaultSeedLineagePath: errors.New("io read failure")}
				},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				sys := newFakeSystem(t)
				sys.mustSeedFile(t, DefaultSeedConfigPath, officialSeed, RootUID, RootGID, 0o0644)
				if _, err := prepare(PrepareConfig{}, sys); err != nil {
					t.Fatal(err)
				}
				sys.mustSeedFile(t, DefaultSeedConfigPath, []byte(testSeedYAML+"# next seed\n"), RootUID, RootGID, 0o0644)
				tc.setup(t, sys)

				before := sys.mutations
				_, err := prepare(PrepareConfig{}, sys)
				if err == nil || !strings.Contains(err.Error(), "invalid or untrusted seed lineage") {
					t.Fatalf("expected invalid or untrusted seed lineage refusal for %s, got: %v", tc.name, err)
				}
				if sys.mutations != before {
					t.Fatalf("seed lineage refusal (%s) mutated volume %d times; want 0", tc.name, sys.mutations-before)
				}
			})
		}
	})

	t.Run("untrusted GatewayDir ownership permissions or special bits fail closed without mutation", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			uid  int
			gid  int
			perm fs.FileMode
		}{
			{name: "wrong owner", uid: RootUID, gid: CPAGID, perm: GatewayDirMode},
			{name: "wrong group", uid: CPAUID, gid: RootGID, perm: GatewayDirMode},
			{name: "wrong mode", uid: CPAUID, gid: CPAGID, perm: 0o0755},
			{name: "setgid bit", uid: CPAUID, gid: CPAGID, perm: fs.ModeSetgid | GatewayDirMode},
			{name: "sticky bit", uid: CPAUID, gid: CPAGID, perm: fs.ModeSticky | GatewayDirMode},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sys := newFakeSystem(t)
				if _, err := prepare(PrepareConfig{}, sys); err != nil {
					t.Fatal(err)
				}
				sys.meta["/data/runtime/gateway"] = nodeMeta{
					uid:  tc.uid,
					gid:  tc.gid,
					perm: NormalizeUnixPerm(tc.perm),
				}
				before := sys.mutations
				_, err := prepare(PrepareConfig{}, sys)
				if err == nil || !strings.Contains(err.Error(), "Gateway directory") {
					t.Fatalf("expected Gateway directory refusal for %s, got: %v", tc.name, err)
				}
				if sys.mutations != before {
					t.Fatalf("GatewayDir refusal (%s) mutated volume %d times; want 0", tc.name, sys.mutations-before)
				}
			})
		}
	})

	t.Run("osSystem seed lineage single-fd checks missing symlink and non-root", func(t *testing.T) {
		dir := t.TempDir()
		missingPath := filepath.Join(dir, "missing-seed-lineage.json")
		if accepted, err := acceptsHistoricalBootstrap("official-cpa-v8-bootstrap:"+strings.Repeat("0", 64), missingPath, osSystem{}); err != nil || accepted {
			t.Fatalf("missing osSystem lineage = (%v, %v); want (false, nil)", accepted, err)
		}

		targetPath := filepath.Join(dir, "target.json")
		if err := os.WriteFile(targetPath, officialLineage, 0o600); err != nil {
			t.Fatal(err)
		}
		symlinkPath := filepath.Join(dir, "symlink-lineage.json")
		if err := os.Symlink(targetPath, symlinkPath); err != nil {
			t.Fatal(err)
		}
		if _, err := acceptsHistoricalBootstrap("official-cpa-v8-bootstrap:"+strings.Repeat("0", 64), symlinkPath, osSystem{}); err == nil || !strings.Contains(err.Error(), "invalid or untrusted seed lineage") {
			t.Fatalf("symlink osSystem lineage = %v; want refusal", err)
		}

		if os.Getuid() != RootUID {
			if _, err := acceptsHistoricalBootstrap("official-cpa-v8-bootstrap:"+strings.Repeat("0", 64), targetPath, osSystem{}); err == nil || !strings.Contains(err.Error(), "invalid or untrusted seed lineage") {
				t.Fatalf("non-root osSystem lineage = %v; want refusal", err)
			}
		}
	})
}

func TestPrepareReadBackVerificationAndStorageID(t *testing.T) {
	t.Run("fails when chown silently does not persist ownership", func(t *testing.T) {
		sys := newFakeSystem(t)
		sys.mustSeedDir(t, "/data", 1000, 1000, 0o0755)
		sys.dataMagic = fsMagicSMB2
		sys.ignoreChown = true

		_, err := prepare(PrepareConfig{}, sys)
		if err == nil || !strings.Contains(err.Error(), "filesystem did not persist POSIX ownership/mode") || !strings.Contains(err.Error(), "SMB2/SMB3") {
			t.Fatalf("expected non-POSIX read-back mismatch diagnostic, got: %v", err)
		}
	})

	t.Run("fails when chmod drops sticky bit on /data", func(t *testing.T) {
		sys := newFakeSystem(t)
		sys.ignoreChmodSticky = true

		_, err := prepare(PrepareConfig{}, sys)
		if err == nil || !strings.Contains(err.Error(), "filesystem did not persist POSIX ownership/mode") || !strings.Contains(err.Error(), "01771") {
			t.Fatalf("expected sticky-bit read-back mismatch diagnostic, got: %v", err)
		}
	})

	t.Run("surfaces NFS root-squash diagnostic on chown EPERM", func(t *testing.T) {
		sys := newFakeSystem(t)
		sys.dataMagic = fsMagicNFS
		sys.chownErrHook = func(cleaned string, uid, gid int) error {
			if cleaned == "/data" {
				return syscall.EPERM
			}
			return nil
		}

		_, err := prepare(PrepareConfig{}, sys)
		if err == nil || !strings.Contains(err.Error(), "NFS") || !strings.Contains(err.Error(), "no_root_squash") {
			t.Fatalf("expected NFS diagnostic, got: %v", err)
		}
	})

	t.Run("surfaces SELinux hint on EACCES", func(t *testing.T) {
		sys := newFakeSystem(t)
		sys.chownErrHook = func(cleaned string, uid, gid int) error {
			if cleaned == "/data" {
				return syscall.EACCES
			}
			return nil
		}

		_, err := prepare(PrepareConfig{}, sys)
		if err == nil || !strings.Contains(err.Error(), "SELinux") {
			t.Fatalf("expected SELinux hint, got: %v", err)
		}
	})

	t.Run("rejects pre-created non-root token directory without mutation", func(t *testing.T) {
		sys := newFakeSystem(t)
		sys.mustSeedDir(t, "/data", RootUID, ManagerGID, DataDirMode)
		sys.mustSeedDir(t, "/data/runtime-secret", 1000, 1000, 0o0750)
		before := sys.mutations

		_, err := prepare(PrepareConfig{}, sys)
		if err == nil || !strings.Contains(err.Error(), "Supervisor persisted directory owner is not root: /data/runtime-secret (uid 1000)") {
			t.Fatalf("expected pre-created token dir refusal, got: %v", err)
		}
		if sys.mutations != before {
			t.Fatalf("expected zero mutations on refusal, got %d", sys.mutations-before)
		}
	})

	t.Run("CPAMP_STORAGE_ID verification succeeds when matching and fails closed before mutation otherwise", func(t *testing.T) {
		const validID = "cpamp-storage-0123456789abcdef0123456789abcdef"

		sys := newFakeSystem(t)
		sys.mustSeedDir(t, "/data", RootUID, ManagerGID, DataDirMode)
		sys.mustSeedFile(t, "/data/.cpamp-storage-id", []byte(validID+"\n"), RootUID, RootGID, 0o0644)

		got, err := prepare(PrepareConfig{ExpectedStorageID: validID}, sys)
		if err != nil {
			t.Fatalf("expected matching storage ID prepare to succeed, got: %v", err)
		}
		if got.ExpectedStorageID != validID {
			t.Fatalf("ExpectedStorageID=%q, want %q", got.ExpectedStorageID, validID)
		}

		// Also allow mode 0600 owned by 0:0.
		sys.mustSeedFile(t, "/data/.cpamp-storage-id", []byte(validID), RootUID, RootGID, 0o0600)
		if _, err := prepare(PrepareConfig{ExpectedStorageID: validID}, sys); err != nil {
			t.Fatalf("expected 0600 storage ID file to succeed, got: %v", err)
		}

		// Missing .cpamp-storage-id while ExpectedStorageID is set must fail without mutating.
		sysMissing := newFakeSystem(t)
		sysMissing.mustSeedDir(t, "/data", RootUID, ManagerGID, DataDirMode)
		before := sysMissing.mutations
		if _, err := prepare(PrepareConfig{ExpectedStorageID: validID}, sysMissing); err == nil || !strings.Contains(err.Error(), "does not exist") {
			t.Fatalf("expected missing .cpamp-storage-id refusal, got: %v", err)
		}
		if sysMissing.mutations != before {
			t.Fatalf("expected zero mutations on missing storage ID, got %d", sysMissing.mutations-before)
		}

		// Mismatched ID must fail without mutating.
		sys.mustSeedFile(t, "/data/.cpamp-storage-id", []byte("cpamp-storage-ffffffffffffffffffffffffffffffff\n"), RootUID, RootGID, 0o0644)
		before = sys.mutations
		if _, err := prepare(PrepareConfig{ExpectedStorageID: validID}, sys); err == nil || !strings.Contains(err.Error(), "storage identity mismatch") {
			t.Fatalf("expected storage ID mismatch refusal, got: %v", err)
		}
		if sys.mutations != before {
			t.Fatalf("expected zero mutations on storage ID mismatch, got %d", sys.mutations-before)
		}

		// Symlinked .cpamp-storage-id must fail.
		sys.mustSeedFile(t, "/data/other-id", []byte(validID+"\n"), RootUID, RootGID, 0o0644)
		sys.mustSeedSymlink(t, "/data/other-id", "/data/.cpamp-storage-id", RootUID, RootGID)
		if _, err := prepare(PrepareConfig{ExpectedStorageID: validID}, sys); err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Fatalf("expected symlink storage ID refusal, got: %v", err)
		}

		// Untrusted owner or mode must fail.
		_ = sys.Remove("/data/.cpamp-storage-id")
		sys.mustSeedFile(t, "/data/.cpamp-storage-id", []byte(validID+"\n"), 1000, RootGID, 0o0644)
		if _, err := prepare(PrepareConfig{ExpectedStorageID: validID}, sys); err == nil || !strings.Contains(err.Error(), "untrusted owner") {
			t.Fatalf("expected non-root storage ID refusal, got: %v", err)
		}
		sys.mustSeedFile(t, "/data/.cpamp-storage-id", []byte(validID+"\n"), RootUID, RootGID, 0o0666)
		if _, err := prepare(PrepareConfig{ExpectedStorageID: validID}, sys); err == nil || !strings.Contains(err.Error(), "untrusted mode") {
			t.Fatalf("expected writable storage ID refusal, got: %v", err)
		}

		// Unset CPAMP_STORAGE_ID skips requirement even when .cpamp-storage-id is absent or present.
		sysNoPin := newFakeSystem(t)
		if _, err := prepare(PrepareConfig{}, sysNoPin); err != nil {
			t.Fatalf("expected unset ExpectedStorageID to succeed, got: %v", err)
		}
	})

	t.Run("recursive Gateway repair verifies fchown read-back persistence", func(t *testing.T) {
		dir := t.TempDir()
		uid := os.Getuid()
		gid := os.Getgid()
		layout := ResolveRuntimeLayout(dir, filepath.Join(dir, "runtime"), filepath.Join(dir, "runtime-secret", "token"))
		for _, gdir := range layout.GatewayDirs() {
			if err := os.MkdirAll(gdir, 0o700); err != nil {
				t.Fatalf("MkdirAll %s: %v", gdir, err)
			}
		}
		authFile := filepath.Join(layout.GatewayDir, "auth", "cred.json")
		if err := os.WriteFile(authFile, []byte("{}\n"), 0o600); err != nil {
			t.Fatalf("WriteFile %s: %v", authFile, err)
		}
		noopChownFD := func(fd, wantUID, wantGID int) error {
			return nil
		}
		err := repairGatewayTreeNoFollowFDWithChown(context.Background(), layout, uid+1, gid+1, noopChownFD)
		if err == nil || !strings.Contains(err.Error(), "did not persist") {
			t.Fatalf("expected recursive Gateway fchown read-back mismatch error, got: %v", err)
		}
	})
}

func TestPrepareIngressStateDirPermissionsAndSymlinkRefusal(t *testing.T) {
	t.Run("rejects symlinked ingress-state directory with zero volume mutations", func(t *testing.T) {
		for _, initialized := range []bool{false, true} {
			sys := newFakeSystem(t)
			if initialized {
				if _, err := prepare(PrepareConfig{}, sys); err != nil {
					t.Fatal(err)
				}
				_ = os.RemoveAll(sys.hostPath("/data/ingress-state"))
				delete(sys.meta, "/data/ingress-state")
			} else {
				sys.mustSeedDir(t, "/data", RootUID, ManagerGID, DataDirMode)
			}
			sys.mustSeedDir(t, "/data/elsewhere", IngressUID, IngressGID, 0o0700)
			sys.mustSeedSymlink(t, "/data/elsewhere", "/data/ingress-state", IngressUID, IngressGID)

			before := sys.mutations
			_, err := prepare(PrepareConfig{}, sys)
			if err == nil || !strings.Contains(err.Error(), "Ingress state path is not a real directory: /data/ingress-state") {
				t.Fatalf("initialized=%v expected symlink refusal, got: %v", initialized, err)
			}
			if sys.mutations != before {
				t.Fatalf("initialized=%v symlink refusal mutated volume %d times; want 0", initialized, sys.mutations-before)
			}
		}
	})

	t.Run("rejects non-directory ingress-state path with zero volume mutations", func(t *testing.T) {
		sys := newFakeSystem(t)
		sys.mustSeedDir(t, "/data", RootUID, ManagerGID, DataDirMode)
		sys.mustSeedFile(t, "/data/ingress-state", []byte("not-a-dir"), IngressUID, IngressGID, 0o0600)

		before := sys.mutations
		_, err := prepare(PrepareConfig{}, sys)
		if err == nil || !strings.Contains(err.Error(), "Ingress state path is not a real directory: /data/ingress-state") {
			t.Fatalf("expected non-directory refusal, got: %v", err)
		}
		if sys.mutations != before {
			t.Fatalf("non-directory refusal mutated volume %d times; want 0", sys.mutations-before)
		}
	})

	t.Run("rejects pre-created non-root non-ingress owner with zero volume mutations", func(t *testing.T) {
		for _, badUID := range []int{1000, CPAUID, ManagerUID} {
			sys := newFakeSystem(t)
			sys.mustSeedDir(t, "/data", RootUID, ManagerGID, DataDirMode)
			sys.mustSeedDir(t, "/data/ingress-state", badUID, badUID, 0o0700)

			before := sys.mutations
			_, err := prepare(PrepareConfig{}, sys)
			if err == nil || !strings.Contains(err.Error(), "Ingress state directory owner is not root or 10003") {
				t.Fatalf("uid=%d expected owner refusal, got: %v", badUID, err)
			}
			if sys.mutations != before {
				t.Fatalf("uid=%d owner refusal mutated volume %d times; want 0", badUID, sys.mutations-before)
			}
		}
	})

	t.Run("normalizes root-owned or loose-mode ingress-state directory to 10003:10003 0700", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			uid  int
			gid  int
			mode fs.FileMode
		}{
			{name: "root-owned 0755", uid: RootUID, gid: RootGID, mode: 0o0755},
			{name: "ingress-owned 0777", uid: IngressUID, gid: RootGID, mode: 0o0777},
			{name: "ingress-owned sticky setgid", uid: IngressUID, gid: IngressGID, mode: fs.ModeSticky | fs.ModeSetgid | 0o0750},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sys := newFakeSystem(t)
				sys.mustSeedDir(t, "/data", RootUID, ManagerGID, DataDirMode)
				sys.mustSeedDir(t, "/data/ingress-state", tc.uid, tc.gid, tc.mode)

				got, err := prepare(PrepareConfig{}, sys)
				if err != nil {
					t.Fatalf("prepare failed: %v", err)
				}
				if got.IngressStateDir != "/data/ingress-state" {
					t.Fatalf("IngressStateDir=%q, want /data/ingress-state", got.IngressStateDir)
				}
				sys.assertNode(t, "/data/ingress-state", IngressUID, IngressGID, 0o0700, true)
			})
		}
	})

	t.Run("osSystem refuses symlink and enforces 0700 regardless of umask", func(t *testing.T) {
		base := t.TempDir()
		targetDir := filepath.Join(base, "real-target")
		if err := os.Mkdir(targetDir, 0o755); err != nil {
			t.Fatal(err)
		}
		linkPath := filepath.Join(base, "ingress-state-link")
		if err := os.Symlink(targetDir, linkPath); err != nil {
			t.Fatal(err)
		}
		if _, err := checkIngressStateDirectory(linkPath, osSystem{}); err == nil || !strings.Contains(err.Error(), "Ingress state path is not a real directory") {
			t.Fatalf("expected osSystem symlink refusal, got: %v", err)
		}
		if err := setAndVerifyDirOwnershipAndMode(linkPath, "ingress state directory", os.Getuid(), os.Getgid(), IngressStateDirMode, osSystem{}); err == nil {
			t.Fatal("expected setAndVerifyDirOwnershipAndMode to refuse symlink on osSystem")
		}

		realDir := filepath.Join(base, "ingress-state")
		oldUmask := syscall.Umask(0)
		defer syscall.Umask(oldUmask)
		if err := os.Mkdir(realDir, 0o777); err != nil {
			t.Fatal(err)
		}
		if err := setAndVerifyDirOwnershipAndMode(realDir, "ingress state directory", os.Getuid(), os.Getgid(), IngressStateDirMode, osSystem{}); err != nil {
			t.Fatalf("setAndVerifyDirOwnershipAndMode failed: %v", err)
		}
		info, err := os.Lstat(realDir)
		if err != nil {
			t.Fatal(err)
		}
		if NormalizeUnixPerm(info.Mode()) != 0o0700 {
			t.Fatalf("realDir mode=%#04o, want 0700", NormalizeUnixPerm(info.Mode()))
		}
	})
}

func TestPrepareControlPlaneTokensAndOverrides(t *testing.T) {
	t.Run("generates distinct 32-byte hex control tokens omitted from SupervisorEnv", func(t *testing.T) {
		sys := newFakeSystem(t)
		got, err := prepare(PrepareConfig{}, sys)
		if err != nil {
			t.Fatalf("prepare failed: %v", err)
		}
		for label, tok := range map[string]string{
			"IngressControlToken":  got.IngressControlToken,
			"ManagerInternalToken": got.ManagerInternalToken,
		} {
			if len(tok) != 64 {
				t.Fatalf("%s len=%d, want 64 hex chars", label, len(tok))
			}
			if _, err := hex.DecodeString(tok); err != nil {
				t.Fatalf("%s is not valid hex: %v", label, err)
			}
		}
		if got.IngressControlToken == got.ManagerInternalToken {
			t.Fatal("IngressControlToken and ManagerInternalToken must be distinct")
		}
		if got.IngressControlToken == got.RuntimeToken || got.ManagerInternalToken == got.RuntimeToken {
			t.Fatal("control tokens must not reuse RuntimeToken")
		}
		supEnv := environSliceToMap(got.SupervisorEnv())
		if _, leaked := supEnv["CPAMP_INGRESS_CONTROL_TOKEN"]; leaked {
			t.Fatal("SupervisorEnv must not emit CPAMP_INGRESS_CONTROL_TOKEN")
		}
		if _, leaked := supEnv["CPAMP_MANAGER_INTERNAL_TOKEN"]; leaked {
			t.Fatal("SupervisorEnv must not emit CPAMP_MANAGER_INTERNAL_TOKEN")
		}
	})

	t.Run("honors trimmed explicit control tokens and reads them from PrepareConfigFromEnv", func(t *testing.T) {
		t.Setenv("CPAMP_INGRESS_CONTROL_TOKEN", "  explicit-ingress-token-value  ")
		t.Setenv("CPAMP_MANAGER_INTERNAL_TOKEN", "  explicit-manager-token-value  ")
		t.Setenv("CPAMP_INGRESS_STATE_DIR", "  /data/custom-ingress-state  ")
		envCfg := PrepareConfigFromEnv()
		if envCfg.ExplicitIngressControlToken != "explicit-ingress-token-value" ||
			envCfg.ExplicitManagerInternalToken != "explicit-manager-token-value" ||
			envCfg.ExplicitIngressStateDir != "/data/custom-ingress-state" {
			t.Fatalf("unexpected PrepareConfigFromEnv fields: %+v", envCfg)
		}

		sys := newFakeSystem(t)
		got, err := prepare(PrepareConfig{
			ExplicitIngressControlToken:  "  explicit-ingress-token-value  ",
			ExplicitManagerInternalToken: "  explicit-manager-token-value  ",
		}, sys)
		if err != nil {
			t.Fatalf("prepare failed: %v", err)
		}
		if got.IngressControlToken != "explicit-ingress-token-value" {
			t.Fatalf("IngressControlToken=%q, want explicit-ingress-token-value", got.IngressControlToken)
		}
		if got.ManagerInternalToken != "explicit-manager-token-value" {
			t.Fatalf("ManagerInternalToken=%q, want explicit-manager-token-value", got.ManagerInternalToken)
		}
	})
}

func TestPrepareIngressStateDirOverrideValidationAndHardening(t *testing.T) {
	t.Run("creates and enforces 0700 on both override dir and default dir", func(t *testing.T) {
		sys := newFakeSystem(t)
		got, err := prepare(PrepareConfig{
			ExplicitIngressStateDir: "/custom/nested/ingress-state",
		}, sys)
		if err != nil {
			t.Fatalf("prepare failed: %v", err)
		}
		if got.IngressStateDir != "/custom/nested/ingress-state" {
			t.Fatalf("IngressStateDir=%q, want /custom/nested/ingress-state", got.IngressStateDir)
		}
		sys.assertNode(t, "/data/ingress-state", IngressUID, IngressGID, IngressStateDirMode, true)
		sys.assertNode(t, "/custom/nested/ingress-state", IngressUID, IngressGID, IngressStateDirMode, true)
	})

	t.Run("normalizes pre-created root-owned loose override dir to 10003:10003 0700", func(t *testing.T) {
		sys := newFakeSystem(t)
		sys.mustSeedDir(t, "/data", RootUID, ManagerGID, DataDirMode)
		sys.mustSeedDir(t, "/data/custom-ingress-state", RootUID, RootGID, 0o0755)

		got, err := prepare(PrepareConfig{
			ExplicitIngressStateDir: "/data/custom-ingress-state",
		}, sys)
		if err != nil {
			t.Fatalf("prepare failed: %v", err)
		}
		if got.IngressStateDir != "/data/custom-ingress-state" {
			t.Fatalf("IngressStateDir=%q, want /data/custom-ingress-state", got.IngressStateDir)
		}
		sys.assertNode(t, "/data/custom-ingress-state", IngressUID, IngressGID, 0o0700, true)
		sys.assertNode(t, "/data/ingress-state", IngressUID, IngressGID, 0o0700, true)
	})

	t.Run("permits root-owned OS-root symlink ancestor for host OS and rejects non-root OS-root symlink ancestor", func(t *testing.T) {
		if runtime.GOOS == "darwin" {
			sysOK := newFakeSystem(t)
			sysOK.mustSeedDir(t, "/private/var", RootUID, RootGID, 0o0755)
			sysOK.mustSeedSymlink(t, "private/var", "/var", RootUID, RootGID)
			got, err := prepare(PrepareConfig{
				ExplicitIngressStateDir: "/var/cpamp/ingress-state",
			}, sysOK)
			if err != nil {
				t.Fatalf("expected root-owned /var OS symlink ancestor to succeed on darwin, got: %v", err)
			}
			if got.IngressStateDir != "/var/cpamp/ingress-state" {
				t.Fatalf("IngressStateDir=%q, want /var/cpamp/ingress-state", got.IngressStateDir)
			}
			sysOK.assertNode(t, "/var/cpamp/ingress-state", IngressUID, IngressGID, IngressStateDirMode, true)

			sysBad := newFakeSystem(t)
			sysBad.mustSeedDir(t, "/private/var", RootUID, RootGID, 0o0755)
			sysBad.mustSeedSymlink(t, "private/var", "/var", 1000, 1000)
			before := sysBad.mutations
			if _, err := prepare(PrepareConfig{ExplicitIngressStateDir: "/var/cpamp/ingress-state"}, sysBad); err == nil || !strings.Contains(err.Error(), "ancestor is a symlink") {
				t.Fatalf("expected non-root /var symlink refusal, got: %v", err)
			}
			if sysBad.mutations != before {
				t.Fatalf("non-root /var symlink refusal mutated volume %d times", sysBad.mutations-before)
			}
		} else {
			sysOK := newFakeSystem(t)
			sysOK.mustSeedDir(t, "/run", RootUID, RootGID, 0o0755)
			sysOK.mustSeedDir(t, "/var", RootUID, RootGID, 0o0755)
			sysOK.mustSeedSymlink(t, "../run", "/var/run", RootUID, RootGID)
			got, err := prepare(PrepareConfig{
				ExplicitIngressStateDir: "/var/run/cpamp/ingress-state",
			}, sysOK)
			if err != nil {
				t.Fatalf("expected root-owned /var/run OS symlink ancestor to succeed on non-darwin, got: %v", err)
			}
			if got.IngressStateDir != "/var/run/cpamp/ingress-state" {
				t.Fatalf("IngressStateDir=%q, want /var/run/cpamp/ingress-state", got.IngressStateDir)
			}
			sysOK.assertNode(t, "/var/run/cpamp/ingress-state", IngressUID, IngressGID, IngressStateDirMode, true)

			sysBad := newFakeSystem(t)
			sysBad.mustSeedDir(t, "/run", RootUID, RootGID, 0o0755)
			sysBad.mustSeedDir(t, "/var", RootUID, RootGID, 0o0755)
			sysBad.mustSeedSymlink(t, "../run", "/var/run", 1000, 1000)
			before := sysBad.mutations
			if _, err := prepare(PrepareConfig{ExplicitIngressStateDir: "/var/run/cpamp/ingress-state"}, sysBad); err == nil || !strings.Contains(err.Error(), "ancestor is a symlink") {
				t.Fatalf("expected non-root /var/run symlink refusal, got: %v", err)
			}
			if sysBad.mutations != before {
				t.Fatalf("non-root /var/run symlink refusal mutated volume %d times", sysBad.mutations-before)
			}
		}
	})

	t.Run("isAllowedOSRootSymlinkForOS enforces OS scope and readlink targets", func(t *testing.T) {
		sys := newFakeSystem(t)
		sys.mustSeedDir(t, "/private/var", RootUID, RootGID, 0o0755)
		sys.mustSeedDir(t, "/private/tmp", RootUID, RootGID, 0o0755)
		sys.mustSeedDir(t, "/private/etc", RootUID, RootGID, 0o0755)
		sys.mustSeedDir(t, "/run/lock", RootUID, RootGID, 0o0755)
		sys.mustSeedDir(t, "/other", RootUID, RootGID, 0o0755)
		sys.mustSeedSymlink(t, "private/var", "/var", RootUID, RootGID)
		sys.mustSeedSymlink(t, "/private/tmp", "/tmp", RootUID, RootGID)
		sys.mustSeedSymlink(t, "private/etc", "/etc", RootUID, RootGID)
		sys.mustSeedSymlink(t, "../run", "/private/var/run", RootUID, RootGID)
		sys.mustSeedSymlink(t, "/run/lock", "/private/var/lock", RootUID, RootGID)
		sys.mustSeedSymlink(t, "/other", "/badvar", RootUID, RootGID)

		if !isAllowedOSRootSymlinkForOS("/var", RootUID, "darwin", sys) {
			t.Fatal("expected darwin /var -> private/var to be allowed")
		}
		if !isAllowedOSRootSymlinkForOS("/tmp", RootUID, "darwin", sys) {
			t.Fatal("expected darwin /tmp -> /private/tmp to be allowed")
		}
		if !isAllowedOSRootSymlinkForOS("/etc", RootUID, "darwin", sys) {
			t.Fatal("expected darwin /etc -> private/etc to be allowed")
		}
		if isAllowedOSRootSymlinkForOS("/var", RootUID, "linux", sys) {
			t.Fatal("expected linux to reject /var symlink")
		}
		if isAllowedOSRootSymlinkForOS("/tmp", RootUID, "linux", sys) {
			t.Fatal("expected linux to reject /tmp symlink")
		}
		if isAllowedOSRootSymlinkForOS("/var/run", RootUID, "darwin", sys) {
			t.Fatal("expected darwin to reject /var/run symlink")
		}

		sysLinux := newFakeSystem(t)
		sysLinux.mustSeedDir(t, "/run/lock", RootUID, RootGID, 0o0755)
		sysLinux.mustSeedDir(t, "/var", RootUID, RootGID, 0o0755)
		sysLinux.mustSeedSymlink(t, "../run", "/var/run", RootUID, RootGID)
		sysLinux.mustSeedSymlink(t, "/run/lock", "/var/lock", RootUID, RootGID)
		if !isAllowedOSRootSymlinkForOS("/var/run", RootUID, "linux", sysLinux) {
			t.Fatal("expected linux /var/run -> ../run to be allowed")
		}
		if !isAllowedOSRootSymlinkForOS("/var/lock", RootUID, "linux", sysLinux) {
			t.Fatal("expected linux /var/lock -> /run/lock to be allowed")
		}
		sysLinuxAbs := newFakeSystem(t)
		sysLinuxAbs.mustSeedDir(t, "/run/lock", RootUID, RootGID, 0o0755)
		sysLinuxAbs.mustSeedDir(t, "/var", RootUID, RootGID, 0o0755)
		sysLinuxAbs.mustSeedSymlink(t, "/run", "/var/run", RootUID, RootGID)
		sysLinuxAbs.mustSeedSymlink(t, "../run/lock", "/var/lock", RootUID, RootGID)
		if !isAllowedOSRootSymlinkForOS("/var/run", RootUID, "linux", sysLinuxAbs) {
			t.Fatal("expected linux /var/run -> /run to be allowed")
		}
		if !isAllowedOSRootSymlinkForOS("/var/lock", RootUID, "linux", sysLinuxAbs) {
			t.Fatal("expected linux /var/lock -> ../run/lock to be allowed")
		}
		sysRelativeSelf := newFakeSystem(t)
		sysRelativeSelf.mustSeedDir(t, "/var", RootUID, RootGID, 0o0755)
		sysRelativeSelf.mustSeedSymlink(t, "run", "/var/run", RootUID, RootGID)
		sysRelativeSelf.mustSeedSymlink(t, "run/lock", "/var/lock", RootUID, RootGID)
		if isAllowedOSRootSymlinkForOS("/var/run", RootUID, "linux", sysRelativeSelf) {
			t.Fatal("expected linux /var/run -> run (non-canonical relative target) to be rejected")
		}
		if isAllowedOSRootSymlinkForOS("/var/lock", RootUID, "linux", sysRelativeSelf) {
			t.Fatal("expected linux /var/lock -> run/lock (non-canonical relative target) to be rejected")
		}
		if isAllowedOSRootSymlinkForOS("/var/run", RootUID, "darwin", sysLinux) {
			t.Fatal("expected darwin to reject /var/run symlink")
		}
		if isAllowedOSRootSymlinkForOS("/var/lock", RootUID, "darwin", sysLinux) {
			t.Fatal("expected darwin to reject /var/lock symlink")
		}
		if isAllowedOSRootSymlinkForOS("/var/run", 1000, "linux", sysLinux) {
			t.Fatal("expected non-root /var/run symlink to be rejected")
		}

		sysWrongTarget := newFakeSystem(t)
		sysWrongTarget.mustSeedDir(t, "/evil", RootUID, RootGID, 0o0755)
		sysWrongTarget.mustSeedDir(t, "/var", RootUID, RootGID, 0o0755)
		sysWrongTarget.mustSeedSymlink(t, "/evil", "/var/run", RootUID, RootGID)
		if isAllowedOSRootSymlinkForOS("/var/run", RootUID, "linux", sysWrongTarget) {
			t.Fatal("expected /var/run -> /evil to be rejected even when owned by uid 0")
		}
		sysWrongDarwin := newFakeSystem(t)
		sysWrongDarwin.mustSeedDir(t, "/evil", RootUID, RootGID, 0o0755)
		sysWrongDarwin.mustSeedSymlink(t, "/evil", "/var", RootUID, RootGID)
		if isAllowedOSRootSymlinkForOS("/var", RootUID, "darwin", sysWrongDarwin) {
			t.Fatal("expected /var -> /evil on darwin to be rejected even when owned by uid 0")
		}
	})

	t.Run("rejects reserved layout collisions and top-level OS dirs with zero mutations while allowing sibling and explicit default", func(t *testing.T) {
		for _, allowed := range []string{
			"/data/custom-ingress-state",
			"/data/ingress-state",
		} {
			sys := newFakeSystem(t)
			got, err := prepare(PrepareConfig{ExplicitIngressStateDir: allowed}, sys)
			if err != nil {
				t.Fatalf("prepare(%q) unexpected error: %v", allowed, err)
			}
			if got.IngressStateDir != allowed {
				t.Fatalf("prepare(%q) IngressStateDir = %q, want %q", allowed, got.IngressStateDir, allowed)
			}
		}

		for _, blocked := range []string{
			"/data",
			"/data/runtime-secret",
			"/data/runtime-secret/sub",
			"/data/runtime",
			"/runtime",
			"/runtime/sub",
			"/data/runtime/supervisor",
			"/data/runtime/supervisor/artifacts",
			"/data/runtime/supervisor/artifacts/cpa",
			"/data/runtime/gateway",
			"/data/runtime/gateway/sub",
			"/data/runtime/cpamp",
			"/data/runtime/cpamp/slots",
			"/tmp",
		} {
			sys := newFakeSystem(t)
			before := sys.mutations
			if _, err := prepare(PrepareConfig{ExplicitIngressStateDir: blocked}, sys); err == nil {
				t.Fatalf("prepare(%q) succeeded, expected collision/reserved refusal", blocked)
			}
			if sys.mutations != before {
				t.Fatalf("prepare(%q) mutated volume %d times before refusal", blocked, sys.mutations-before)
			}
		}
	})

	t.Run("rejects symlinked non-OS-root ancestor, non-dir ancestor, symlink leaf, wrong owner, and invalid path with zero mutations", func(t *testing.T) {
		cases := []struct {
			name     string
			override string
			seed     func(*testing.T, *fakeSystem)
			wantErr  string
		}{
			{
				name:     "symlinked non-OS-root ancestor",
				override: "/data/link-parent/custom-state",
				seed: func(t *testing.T, sys *fakeSystem) {
					sys.mustSeedDir(t, "/data", RootUID, ManagerGID, DataDirMode)
					sys.mustSeedDir(t, "/elsewhere", RootUID, RootGID, 0o0755)
					sys.mustSeedSymlink(t, "/elsewhere", "/data/link-parent", RootUID, RootGID)
				},
				wantErr: "ancestor is a symlink",
			},
			{
				name:     "non-directory ancestor",
				override: "/data/file-parent/custom-state",
				seed: func(t *testing.T, sys *fakeSystem) {
					sys.mustSeedDir(t, "/data", RootUID, ManagerGID, DataDirMode)
					sys.mustSeedFile(t, "/data/file-parent", []byte("not-a-dir"), RootUID, RootGID, 0o0644)
				},
				wantErr: "ancestor is not a directory",
			},
			{
				name:     "symlinked override leaf",
				override: "/data/custom-link",
				seed: func(t *testing.T, sys *fakeSystem) {
					sys.mustSeedDir(t, "/data", RootUID, ManagerGID, DataDirMode)
					sys.mustSeedDir(t, "/data/real-target", IngressUID, IngressGID, 0o0700)
					sys.mustSeedSymlink(t, "/data/real-target", "/data/custom-link", IngressUID, IngressGID)
				},
				wantErr: "Ingress state path is not a real directory",
			},
			{
				name:     "regular file override leaf",
				override: "/data/custom-file",
				seed: func(t *testing.T, sys *fakeSystem) {
					sys.mustSeedDir(t, "/data", RootUID, ManagerGID, DataDirMode)
					sys.mustSeedFile(t, "/data/custom-file", []byte("file"), IngressUID, IngressGID, 0o0600)
				},
				wantErr: "Ingress state path is not a real directory",
			},
			{
				name:     "wrong owner override leaf",
				override: "/data/wrong-owner-state",
				seed: func(t *testing.T, sys *fakeSystem) {
					sys.mustSeedDir(t, "/data", RootUID, ManagerGID, DataDirMode)
					sys.mustSeedDir(t, "/data/wrong-owner-state", ManagerUID, ManagerGID, 0o0700)
				},
				wantErr: "Ingress state directory owner is not root or 10003",
			},
			{
				name:     "relative override path",
				override: "relative/ingress-state",
				wantErr:  "must be an absolute path",
			},
			{
				name:     "root override path",
				override: "/",
				wantErr:  "must not be a filesystem root",
			},
			{
				name:     "traversal override path",
				override: "/data/../tmp/state",
				wantErr:  "must not contain parent traversal",
			},
			{
				name:     "control char override path",
				override: "/data/state\nbad",
				wantErr:  "must not contain control characters",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				sys := newFakeSystem(t)
				if tc.seed != nil {
					tc.seed(t, sys)
				}
				before := sys.mutations
				_, err := prepare(PrepareConfig{ExplicitIngressStateDir: tc.override}, sys)
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("prepare(%q) err=%v, want substring %q", tc.override, err, tc.wantErr)
				}
				if sys.mutations != before {
					t.Fatalf("refusal mutated volume %d times; want 0", sys.mutations-before)
				}
			})
		}
	})

	t.Run("osSystem checkIngressStateDirAncestors permits OS temp root and rejects nested symlink ancestor", func(t *testing.T) {
		base := t.TempDir()
		validPath := filepath.Join(base, "nested", "ingress-state")
		if err := checkIngressStateDirAncestors(validPath, osSystem{}); err != nil {
			t.Fatalf("expected valid path under t.TempDir() to pass ancestor check, got: %v", err)
		}

		realParent := filepath.Join(base, "real-parent")
		if err := os.MkdirAll(realParent, 0o700); err != nil {
			t.Fatal(err)
		}
		linkParent := filepath.Join(base, "link-parent")
		if err := os.Symlink(realParent, linkParent); err != nil {
			t.Fatal(err)
		}
		badPath := filepath.Join(linkParent, "ingress-state")
		if err := checkIngressStateDirAncestors(badPath, osSystem{}); err == nil || !strings.Contains(err.Error(), "ancestor is a symlink") {
			t.Fatalf("expected symlink ancestor refusal on osSystem, got: %v", err)
		}
	})
}

func TestPreparePersistsIngressControlTokenFileWithRestrictedMode(t *testing.T) {
	t.Run("docker_prepare_writes_ingress_control_token_file_0640_root_manager", func(t *testing.T) {
		sys := newFakeSystem(t)
		prepared, err := prepare(PrepareConfig{}, sys)
		if err != nil {
			t.Fatalf("prepare: %v", err)
		}
		if prepared.IngressControlTokenFile != DefaultIngressControlTokenFile {
			t.Fatalf("IngressControlTokenFile = %q, want %q", prepared.IngressControlTokenFile, DefaultIngressControlTokenFile)
		}
		if prepared.Layout.IngressControlTokenFile != DefaultIngressControlTokenFile {
			t.Fatalf("Layout.IngressControlTokenFile = %q, want %q", prepared.Layout.IngressControlTokenFile, DefaultIngressControlTokenFile)
		}
		sys.assertNode(t, DefaultIngressControlTokenFile, RootUID, ManagerGID, TokenFileMode, false)
		raw, err := sys.ReadFile(DefaultIngressControlTokenFile)
		if err != nil {
			t.Fatalf("ReadFile(%s): %v", DefaultIngressControlTokenFile, err)
		}
		if string(raw) != prepared.IngressControlToken {
			t.Fatalf("persisted token = %q, want %q", string(raw), prepared.IngressControlToken)
		}
		supEnv := environSliceToMap(BuildSupervisorChildEnv(prepared, map[string]string{
			"CPAMP_INGRESS_CONTROL_TOKEN_FILE": DefaultIngressControlTokenFile,
		}))
		if _, ok := supEnv["CPAMP_INGRESS_CONTROL_TOKEN_FILE"]; ok {
			t.Fatalf("supervisor env must not include CPAMP_INGRESS_CONTROL_TOKEN_FILE")
		}
		ingEnv := environSliceToMap(BuildIngressChildEnvWithAddrs(prepared, 15*time.Second, "0.0.0.0:18317", "127.0.0.1:18320", "127.0.0.1:18319", "127.0.0.1:18317", map[string]string{
			"CPAMP_INGRESS_CONTROL_TOKEN_FILE": DefaultIngressControlTokenFile,
		}))
		if _, ok := ingEnv["CPAMP_INGRESS_CONTROL_TOKEN_FILE"]; ok {
			t.Fatalf("ingress env must not include CPAMP_INGRESS_CONTROL_TOKEN_FILE")
		}

		// Explicit override on subsequent start replaces persisted file atomically.
		const explicitTok = "explicit-ingress-control-token-abcdef0123456789"
		prepared2, err := prepare(PrepareConfig{ExplicitIngressControlToken: explicitTok}, sys)
		if err != nil {
			t.Fatalf("second prepare: %v", err)
		}
		if prepared2.IngressControlToken != explicitTok {
			t.Fatalf("second IngressControlToken = %q, want %q", prepared2.IngressControlToken, explicitTok)
		}
		raw2, err := sys.ReadFile(DefaultIngressControlTokenFile)
		if err != nil {
			t.Fatalf("ReadFile second: %v", err)
		}
		if string(raw2) != explicitTok {
			t.Fatalf("updated persisted token = %q, want %q", string(raw2), explicitTok)
		}
		sys.assertNode(t, DefaultIngressControlTokenFile, RootUID, ManagerGID, TokenFileMode, false)
	})

	t.Run("refuses_symlink_or_non_root_ingress_control_token_file_with_zero_mutations", func(t *testing.T) {
		cases := []struct {
			name    string
			seed    func(t *testing.T, sys *fakeSystem)
			wantErr string
		}{
			{
				name: "symlink_token_file",
				seed: func(t *testing.T, sys *fakeSystem) {
					sys.mustSeedDir(t, "/data", RootUID, ManagerGID, DataDirMode)
					sys.mustSeedDir(t, "/data/runtime-secret", RootUID, ManagerGID, TokenDirMode)
					sys.mustSeedFile(t, "/data/elsewhere", []byte("x"), RootUID, RootGID, 0o0600)
					sys.mustSeedSymlink(t, "/data/elsewhere", DefaultIngressControlTokenFile, RootUID, RootGID)
				},
				wantErr: "Ingress control secret is not a regular file",
			},
			{
				name: "directory_token_file",
				seed: func(t *testing.T, sys *fakeSystem) {
					sys.mustSeedDir(t, "/data", RootUID, ManagerGID, DataDirMode)
					sys.mustSeedDir(t, "/data/runtime-secret", RootUID, ManagerGID, TokenDirMode)
					sys.mustSeedDir(t, DefaultIngressControlTokenFile, RootUID, ManagerGID, 0o0700)
				},
				wantErr: "Ingress control secret is not a regular file",
			},
			{
				name: "non_root_owner_token_file",
				seed: func(t *testing.T, sys *fakeSystem) {
					sys.mustSeedDir(t, "/data", RootUID, ManagerGID, DataDirMode)
					sys.mustSeedDir(t, "/data/runtime-secret", RootUID, ManagerGID, TokenDirMode)
					sys.mustSeedFile(t, DefaultIngressControlTokenFile, []byte("stale"), IngressUID, IngressGID, 0o0600)
				},
				wantErr: "Ingress control secret owner is not root",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				sys := newFakeSystem(t)
				tc.seed(t, sys)
				before := sys.mutations
				if _, err := prepare(PrepareConfig{}, sys); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("prepare err=%v, want substring %q", err, tc.wantErr)
				}
				if sys.mutations != before {
					t.Fatalf("refusal mutated volume %d times; want 0", sys.mutations-before)
				}
			})
		}
	})

	t.Run("osSystem_writeTokenFile_writes_replaces_and_refuses_symlink", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "ingress-control-token")
		if err := writeTokenFile(target, "first-token-value", os.Getuid(), os.Getegid(), 0o0640, osSystem{}); err != nil {
			t.Fatalf("writeTokenFile first: %v", err)
		}
		st, err := os.Lstat(target)
		if err != nil {
			t.Fatalf("lstat: %v", err)
		}
		if st.Mode().Perm() != 0o0640 {
			t.Fatalf("mode = %#o, want 0640", st.Mode().Perm())
		}
		data, err := os.ReadFile(target)
		if err != nil || string(data) != "first-token-value" {
			t.Fatalf("read first = %q err=%v", string(data), err)
		}
		if err := writeTokenFile(target, "second-token-value", os.Getuid(), os.Getegid(), 0o0600, osSystem{}); err != nil {
			t.Fatalf("writeTokenFile replace: %v", err)
		}
		st2, err := os.Lstat(target)
		if err != nil || st2.Mode().Perm() != 0o0600 {
			t.Fatalf("replaced mode = %#o err=%v, want 0600", st2.Mode().Perm(), err)
		}
		data2, err := os.ReadFile(target)
		if err != nil || string(data2) != "second-token-value" {
			t.Fatalf("read second = %q err=%v", string(data2), err)
		}
		symPath := filepath.Join(dir, "sym-token")
		if err := os.Symlink(target, symPath); err != nil {
			t.Fatal(err)
		}
		if err := writeTokenFile(symPath, "bad", os.Getuid(), os.Getegid(), 0o0600, osSystem{}); err == nil {
			t.Fatal("expected symlink target to be refused by writeTokenFileFD")
		}
	})
}

func TestDockerPreStartupIngressStateDirValidationAndPinnedFDHardening(t *testing.T) {
	t.Run("validateDockerIngressStateDirPreStartup_fails_closed_before_mutations", func(t *testing.T) {
		layout := ResolveRuntimeLayout(DefaultDataDir, DefaultRuntimeRoot, DefaultRuntimeTokenFile)
		cases := []struct {
			name     string
			override string
			seed     func(t *testing.T, sys *fakeSystem)
			wantErr  string
		}{
			{
				name:     "relative_path",
				override: "relative/state",
				wantErr:  "must be an absolute path",
			},
			{
				name:     "blocked_unix_os_dir",
				override: "/boot",
				wantErr:  "top-level OS directory",
			},
			{
				name:     "reserved_token_dir_collision",
				override: "/data/runtime-secret/nested",
				wantErr:  "must not be inside reserved directory",
			},
			{
				name:     "symlink_leaf",
				override: "/data/custom-link",
				seed: func(t *testing.T, sys *fakeSystem) {
					sys.mustSeedDir(t, "/data", RootUID, ManagerGID, DataDirMode)
					sys.mustSeedDir(t, "/data/real-target", IngressUID, IngressGID, 0o0700)
					sys.mustSeedSymlink(t, "/data/real-target", "/data/custom-link", RootUID, RootGID)
				},
				wantErr: "Ingress state path is not a real directory",
			},
			{
				name:     "foreign_owner_leaf",
				override: "/data/foreign-state",
				seed: func(t *testing.T, sys *fakeSystem) {
					sys.mustSeedDir(t, "/data", RootUID, ManagerGID, DataDirMode)
					sys.mustSeedDir(t, "/data/foreign-state", ManagerUID, ManagerGID, 0o0700)
				},
				wantErr: "Ingress state directory owner is not root or 10003",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				sys := newFakeSystem(t)
				if tc.seed != nil {
					tc.seed(t, sys)
				}
				before := sys.mutations
				err := validateDockerIngressStateDirPreStartup(layout, tc.override, sys)
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("validateDockerIngressStateDirPreStartup(%q) err=%v, want %q", tc.override, err, tc.wantErr)
				}
				if sys.mutations != before {
					t.Fatalf("pre-startup validation mutated filesystem %d times; want 0", sys.mutations-before)
				}
			})
		}
	})

	t.Run("pinned_fd_walk_creates_0700_enforces_owner_before_mutation_and_rejects_symlinks", func(t *testing.T) {
		base := t.TempDir()
		nested := filepath.Join(base, "a", "b", "ingress-state")
		if err := ensureIngressStateDirPinnedOS(nested, []int{os.Geteuid()}, os.Geteuid(), os.Getegid(), osSystem{}); err != nil {
			t.Fatalf("ensureIngressStateDirPinnedOS nested create: %v", err)
		}
		st, err := os.Lstat(nested)
		if err != nil {
			t.Fatalf("lstat nested: %v", err)
		}
		if !st.IsDir() || st.Mode().Perm() != 0o0700 {
			t.Fatalf("nested dir mode = %#o, want 0700", st.Mode().Perm())
		}

		// Foreign owner refusal must happen BEFORE Fchown/Fchmod.
		foreignDir := filepath.Join(base, "foreign-dir")
		if err := os.Mkdir(foreignDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(foreignDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := ensureIngressStateDirPinnedOS(foreignDir, []int{os.Geteuid() + 1}, os.Geteuid(), os.Getegid(), osSystem{}); err == nil || !strings.Contains(err.Error(), "owner is not root") {
			t.Fatalf("expected foreign owner refusal, got: %v", err)
		}
		stAfter, err := os.Lstat(foreignDir)
		if err != nil {
			t.Fatal(err)
		}
		if stAfter.Mode().Perm() != 0o755 {
			t.Fatalf("foreign directory permissions were mutated to %#o; want untouched 0755", stAfter.Mode().Perm())
		}

		// Symlinked ancestor and symlinked leaf are refused by openat(O_NOFOLLOW).
		realTarget := filepath.Join(base, "real-anc")
		if err := os.Mkdir(realTarget, 0o700); err != nil {
			t.Fatal(err)
		}
		linkAnc := filepath.Join(base, "link-anc")
		if err := os.Symlink(realTarget, linkAnc); err != nil {
			t.Fatal(err)
		}
		if err := ensureIngressStateDirPinnedOS(filepath.Join(linkAnc, "state"), []int{os.Geteuid()}, os.Geteuid(), os.Getegid(), osSystem{}); err == nil || !strings.Contains(err.Error(), "ancestor is a symlink") {
			t.Fatalf("expected symlink ancestor refusal, got: %v", err)
		}
		if err := ensureIngressStateDirPinnedOS(linkAnc, []int{os.Geteuid()}, os.Geteuid(), os.Getegid(), osSystem{}); err == nil || !strings.Contains(err.Error(), "not a real directory") {
			t.Fatalf("expected symlink leaf refusal, got: %v", err)
		}

		// Native pinned FD helper enforces 0700 and refuses foreign owner before chmod.
		nativeNested := filepath.Join(base, "native-a", "state")
		if err := ensureNativeOverrideStateDir(nativeNested, os.Geteuid(), os.Getegid()); err != nil {
			t.Fatalf("ensureNativeOverrideStateDir: %v", err)
		}
		if stN, err := os.Lstat(nativeNested); err != nil || stN.Mode().Perm() != 0o700 {
			t.Fatalf("nativeNested mode = %#o err=%v, want 0700", stN.Mode().Perm(), err)
		}
		if err := ensureNativeOverrideStateDir(foreignDir, os.Geteuid()+1, os.Getegid()); err == nil || !strings.Contains(err.Error(), "owned by uid") {
			t.Fatalf("expected native foreign owner refusal, got: %v", err)
		}
		if stAfterN, err := os.Lstat(foreignDir); err != nil || stAfterN.Mode().Perm() != 0o755 {
			t.Fatalf("native foreign directory mode mutated to %#o err=%v, want 0755", stAfterN.Mode().Perm(), err)
		}
	})
}
