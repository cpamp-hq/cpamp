package upgrade

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	domain "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/credentiallineage"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/processlock"
	lineagerepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/credentiallineage"
	managersqlite "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/sqlite"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/cpaauthfiles"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/credentiallineage"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func jsonHTTPResponse(status int, body any) *http.Response {
	raw, _ := json.Marshal(body)
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(string(raw))),
	}
}

func startMockLegacy1xCPAServer(t *testing.T, expectedKey string, files []map[string]any) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+expectedKey {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
			return
		}
		if r.URL.Path == "/v8/management/credentials" {
			// Simulate 1.x CPA predating v8 management routes so FetchStrictInventory falls back to /v0/management/auth-files.
			http.NotFound(w, r)
			return
		}
		if r.URL.Path == "/v0/management/auth-files" && r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"files": files})
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestCaptureSourceCredentialInventoryValidatesURLBeforeFetch(t *testing.T) {
	for _, tc := range []struct {
		url   string
		valid bool
	}{
		{"http://cpa-source.example.com:8317", true},
		{"https://cpamp-v1.internal.example.com", true},
		{"http://cpa_source.example.com", false},
		{"https://source.example.com/ya29.fixture", false},
	} {
		t.Run(tc.url, func(t *testing.T) {
			requests := 0
			client := cpaauthfiles.New(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				requests++
				if !strings.HasPrefix(req.URL.String(), tc.url+"/") {
					t.Errorf("unexpected request URL: %s", req.URL)
				}
				return jsonHTTPResponse(http.StatusOK, map[string]any{"files": []map[string]any{{
					"id": "codex.json", "name": "codex.json", "auth_index": "old", "provider": "codex",
				}}}), nil
			})})
			result, err := CaptureSourceCredentialInventory(context.Background(), CaptureSourceInventoryOptions{
				SourceURL: tc.url, SourceManagementKey: "src-key", Client: client, OutputPath: filepath.Join(t.TempDir(), "capture.json"),
			})
			if !tc.valid {
				if err == nil || requests != 0 {
					t.Fatalf("invalid URL was not rejected before fetch: requests=%d err=%v", requests, err)
				}
				return
			}
			if err != nil || requests != 1 {
				t.Fatalf("valid URL capture: requests=%d err=%v", requests, err)
			}
			capture, err := domain.ReadInventoryCaptureFile(result.OutputPath)
			if err != nil || capture.SourceBaseURL != tc.url || len(capture.Items) != 1 {
				t.Fatalf("invalid capture for %s: %+v (%v)", tc.url, capture, err)
			}
		})
	}
}

func TestCaptureSourceCredentialInventoryLive1xCPAAndZeroSecrets(t *testing.T) {
	const mgmtKey = "legacy-secret-mgmt-key-98765"
	const accessToken = "sk-live-secret-access-token-12345"
	const refreshToken = "rt-secret-refresh-token-67890"

	legacySrv := startMockLegacy1xCPAServer(t, mgmtKey, []map[string]any{
		{
			"id":            "codex-team-a.json",
			"name":          "codex-team-a.json",
			"auth_index":    "1111222233334444",
			"provider":      "codex",
			"account":       "alpha@example.com",
			"account_id":    "acc-alpha-01",
			"runtime_only":  false,
			"access_token":  accessToken,
			"refresh_token": refreshToken,
		},
		{
			"id":           "antigravity-plugin.json#slot-1",
			"name":         "antigravity-plugin.json",
			"auth_index":   "aaaa1111bbbb2222",
			"provider":     "antigravity",
			"account":      "beta@example.com",
			"account_id":   "acc-beta-02",
			"project_id":   "proj-beta-02",
			"runtime_only": true,
			"token":        accessToken,
		},
		{
			// Missing auth_index -> counted as skipped rather than failing capture.
			"id":       "incomplete.json",
			"name":     "incomplete.json",
			"provider": "codex",
		},
		{
			"id": "config-key", "name": "configured", "provider": "codex",
			"account_type": "api_key", "source": "memory",
		},
	})

	targetRoot := canonicalTempDir(t)
	wantPath := filepath.Join(t.TempDir(), "source-inventory.json")
	fixedNow := time.UnixMilli(1760000123000)

	res, err := CaptureSourceCredentialInventory(context.Background(), CaptureSourceInventoryOptions{
		SourceURL:           legacySrv.URL + "/",
		SourceManagementKey: mgmtKey,
		TargetRoot:          targetRoot,
		OutputPath:          wantPath,
		Now:                 func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("CaptureSourceCredentialInventory() error = %v", err)
	}

	if res.OutputPath != wantPath {
		t.Fatalf("OutputPath = %q, want %q", res.OutputPath, wantPath)
	}
	if res.TotalItems != 2 || res.OAuthFileCount != 1 || res.PluginVirtualCount != 1 || res.SkippedCount != 1 || res.SkippedConfigAPIKeyCount != 1 {
		t.Fatalf("counts mismatch: %+v", res)
	}
	if res.PersistedToDB {
		t.Fatal("PersistedToDB = true before upgrade run creates v2 DB, want false")
	}
	if _, err := os.Stat(TargetDatabasePath(targetRoot)); !os.IsNotExist(err) {
		t.Fatalf("v2 database should not be created during pre-stop capture, stat err = %v", err)
	}
	if res.SourceBaseURL != legacySrv.URL {
		t.Fatalf("SourceBaseURL = %q, want %q", res.SourceBaseURL, legacySrv.URL)
	}

	info, err := os.Stat(wantPath)
	if err != nil {
		t.Fatalf("stat capture file: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("capture file mode = %o, want 0600", info.Mode().Perm())
	}

	rawFile, err := os.ReadFile(wantPath)
	if err != nil {
		t.Fatalf("read capture file: %v", err)
	}
	for _, secret := range []string{mgmtKey, accessToken, refreshToken} {
		if strings.Contains(string(rawFile), secret) {
			t.Fatalf("capture file leaked secret %q", secret)
		}
	}

	for _, original := range []string{string(rawFile), "unrelated existing file"} {
		out := filepath.Join(t.TempDir(), "occupied.json")
		if err := os.WriteFile(out, []byte(original), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := CaptureSourceCredentialInventory(context.Background(), CaptureSourceInventoryOptions{SourceURL: legacySrv.URL, SourceManagementKey: mgmtKey, OutputPath: out})
		if err == nil || !strings.Contains(err.Error(), "capture output path already exists; choose a new --out path") {
			t.Fatalf("occupied output refusal: %v", err)
		}
		if got, err := os.ReadFile(out); err != nil || string(got) != original {
			t.Fatalf("occupied output changed: %v", err)
		}
	}

	rawRes, err := json.Marshal(res)
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	for _, secret := range []string{mgmtKey, accessToken, refreshToken} {
		if strings.Contains(string(rawRes), secret) {
			t.Fatalf("result JSON leaked secret %q", secret)
		}
	}

	verified, err := domain.ReadInventoryCaptureFile(wantPath)
	if err != nil {
		t.Fatalf("ReadInventoryCaptureFile() error = %v", err)
	}
	builtFile, err := domain.BuildInventoryCaptureFile(verified)
	if err != nil {
		t.Fatalf("BuildInventoryCaptureFile() error = %v", err)
	}
	if builtFile.SHA256 != res.SHA256 || verified.CaptureID != res.CaptureID {
		t.Fatalf("verified capture mismatch: %+v vs result %+v", verified, res)
	}
	if len(verified.Items) != 2 {
		t.Fatalf("verified items = %d, want 2", len(verified.Items))
	}

	// Verify unauthorized error never leaks the management key.
	_, err = CaptureSourceCredentialInventory(context.Background(), CaptureSourceInventoryOptions{
		SourceURL:           legacySrv.URL,
		SourceManagementKey: "wrong-" + mgmtKey,
		OutputPath:          filepath.Join(t.TempDir(), "unused.json"),
	})
	if err == nil {
		t.Fatal("expected error for unauthorized management key")
	}
	if strings.Contains(err.Error(), mgmtKey) {
		t.Fatalf("error message leaked management key: %v", err)
	}
}

func TestCaptureSourceCredentialInventoryOptionalDBPersistenceAndLockSafety(t *testing.T) {
	const mgmtKey = "test-mgmt-key"
	legacySrv := startMockLegacy1xCPAServer(t, mgmtKey, []map[string]any{
		{
			"id":         "codex-db.json",
			"name":       "codex-db.json",
			"auth_index": "idx-db-1",
			"provider":   "codex",
			"account":    "dbuser@example.com",
			"account_id": "acc-db-1",
		},
	})

	// 1. Existing unlocked writable v2 DB -> persists to upgrade_source_credential_inventory.
	targetRoot := canonicalTempDir(t)
	dbPath := TargetDatabasePath(targetRoot)
	db, err := managersqlite.Open(dbPath)
	if err != nil {
		t.Fatalf("open v2 DB: %v", err)
	}
	_ = db.Close()
	marker, err := processlock.Acquire(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := marker.Close(); err != nil {
		t.Fatal(err)
	}

	res, err := CaptureSourceCredentialInventory(context.Background(), CaptureSourceInventoryOptions{
		SourceURL:           legacySrv.URL,
		SourceManagementKey: mgmtKey,
		TargetRoot:          targetRoot,
		OutputPath:          filepath.Join(t.TempDir(), "capture.json"),
		Now:                 func() time.Time { return time.UnixMilli(1760000200000) },
	})
	if err != nil {
		t.Fatalf("CaptureSourceCredentialInventory() with unlocked DB error = %v", err)
	}
	if !res.PersistedToDB {
		t.Fatal("PersistedToDB = false for existing unlocked v2 DB, want true")
	}

	readDB, err := managersqlite.Open(dbPath)
	if err != nil {
		t.Fatalf("reopen v2 DB: %v", err)
	}
	defer func() { _ = readDB.Close() }()
	svc := credentiallineage.New(lineagerepo.New(readDB), nil)
	latest, err := svc.LatestSourceInventoryCapture(context.Background(), 1)
	if err != nil || latest == nil {
		t.Fatalf("LatestSourceInventoryCapture = (%v, %v), want captured row", latest, err)
	}
	if latest.CaptureID != res.CaptureID || len(latest.Items) != 1 {
		t.Fatalf("DB persisted capture = %+v, want CaptureID %q with 1 item", latest, res.CaptureID)
	}

	// 2. Locked DB -> skips DB persistence cleanly while still writing capture JSON file.
	lock, err := processlock.Acquire(dbPath)
	if err != nil {
		t.Fatalf("acquire process lock: %v", err)
	}
	defer func() { _ = lock.Close() }()

	lockedOut := filepath.Join(t.TempDir(), "locked-capture.json")
	lockedRes, err := CaptureSourceCredentialInventory(context.Background(), CaptureSourceInventoryOptions{
		SourceURL:           legacySrv.URL,
		SourceManagementKey: mgmtKey,
		TargetRoot:          targetRoot,
		OutputPath:          lockedOut,
		Now:                 func() time.Time { return time.UnixMilli(1760000300000) },
	})
	if err != nil {
		t.Fatalf("CaptureSourceCredentialInventory() while DB locked error = %v", err)
	}
	if lockedRes.PersistedToDB {
		t.Fatal("PersistedToDB = true while DB processlock held, want false")
	}
	if _, err := domain.ReadInventoryCaptureFile(lockedOut); err != nil {
		t.Fatalf("capture file not readable when DB was locked: %v", err)
	}
}

func TestImportCPALineageContainerVsHostAuthIndexAndZeroSecrets(t *testing.T) {
	const credentialSecret = "sk-cred-access-secret-value-xyz"
	fixture := newImportFixture(t, cleanSourceConfig, map[string]string{
		"codex-container.json": fmt.Sprintf(`{"type":"codex","access_token":%q,"account_id":"acc-1","email":"owner@example.com"}`, credentialSecret),
	})
	destination := newFakeDestinationCPA(t, "")
	runtime := newFakeImportRuntime(model.RuntimeStateOffline)
	runtime.staged = destination
	modTime := time.UnixMilli(1760000399000)
	if err := os.Chtimes(filepath.Join(fixture.cpaDir, cpaAuthDirectoryName, "codex-container.json"), modTime, modTime); err != nil {
		t.Fatal(err)
	}
	fileSize := len(fixture.credentials["codex-container.json"])

	// Pre-stop capture from 1.x container CPA with container-path auth_index.
	legacySrv := startMockLegacy1xCPAServer(t, "old-1x-mgmt-key", []map[string]any{
		{
			"id":         "codex-container.json",
			"name":       "codex-container.json",
			"auth_index": "old-container-idx-001",
			"provider":   "codex",
			"source":     "file", "path": "/root/.cli-proxy-api/codex-container.json",
			"size": fileSize, "modtime": modTime.Format(time.RFC3339Nano),
			"account":      "owner@example.com",
			"account_id":   "acc-1",
			"runtime_only": false,
		},
	})
	seedCaptureAuthority(t, fixture.legacyRoot, legacySrv.URL)
	execTarget(t, TargetDatabasePath(fixture.targetRoot), "delete from settings where key in ('manager_config_v1', 'setup')")
	capRes, err := CaptureSourceCredentialInventory(context.Background(), CaptureSourceInventoryOptions{
		SourceURL:           legacySrv.URL,
		SourceManagementKey: "old-1x-mgmt-key",
		TargetRoot:          fixture.targetRoot,
		OutputPath:          filepath.Join(t.TempDir(), "pre-stop.json"),
		Now:                 func() time.Time { return time.UnixMilli(1760000400000) },
	})
	if err != nil {
		t.Fatalf("CaptureSourceCredentialInventory() error = %v", err)
	}

	// Inject destination runtime auth-files observation with host-path auth_index.
	prevClient := testCPAImportAuthFilesClient
	inventoryRequests := 0
	changeGenerationDuringReadback := false
	testCPAImportAuthFilesClient = cpaauthfiles.New(&http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodGet && r.URL.Path == "/v8/management/credentials" {
				inventoryRequests++
				if changeGenerationDuringReadback {
					runtime.restart()
				}
				return jsonHTTPResponse(http.StatusOK, map[string]any{
					"files": []map[string]any{
						{
							"id":         "codex-container.json",
							"name":       "codex-container.json",
							"auth_index": "new-host-idx-999",
							"provider":   "codex",
							"source":     "file", "path": "/runtime/auth/codex-container.json",
							"size": fileSize, "modtime": modTime.UnixMilli(),
							"account":      "owner@example.com",
							"account_id":   "acc-1",
							"runtime_only": false,
						},
					},
				}), nil
			}
			return http.DefaultTransport.RoundTrip(r)
		}),
	})
	t.Cleanup(func() { testCPAImportAuthFilesClient = prevClient })

	initial := importOptions(fixture, runtime, destination.url(), boolPointer(true))
	initial.SourceInventoryPath = capRes.OutputPath
	result, err := ImportCPA(context.Background(), initial)
	if err != nil {
		t.Fatalf("ImportCPA() error = %v", err)
	}
	if result.LineageStatus != "reconciled" {
		t.Fatalf("LineageStatus = %q, want reconciled", result.LineageStatus)
	}
	if result.LineageLinkedCount != 1 || result.LineageUnchangedCount != 0 || result.LineageUnresolvedCount != 0 {
		t.Fatalf("lineage counts = (linked=%d, unchanged=%d, unresolved=%d), want (1, 0, 0)",
			result.LineageLinkedCount, result.LineageUnchangedCount, result.LineageUnresolvedCount)
	}

	// Privacy rule: CPAImportResult must never leak raw filenames, emails, or secrets.
	encodedResult, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	for _, forbidden := range []string{"codex-container.json", "owner@example.com", credentialSecret, "old-1x-mgmt-key"} {
		if strings.Contains(string(encodedResult), forbidden) {
			t.Fatalf("CPAImportResult leaked %q: %s", forbidden, string(encodedResult))
		}
	}

	// Verify persisted lineage link in DB.
	db, err := managersqlite.Open(newTargetPaths(fixture.targetRoot).Database)
	if err != nil {
		t.Fatalf("open DB: %v", err)
	}
	defer func() { _ = db.Close() }()
	svc := credentiallineage.New(lineagerepo.New(db), nil)
	links, err := svc.List(context.Background(), domain.ListFilter{})
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if len(links) != 1 {
		t.Fatalf("lineage links = %d, want 1", len(links))
	}
	link := links[0]
	if link.OldAuthIndex != "old-container-idx-001" || link.NewAuthIndex != "new-host-idx-999" {
		t.Fatalf("auth_index link = %s -> %s, want old-container-idx-001 -> new-host-idx-999", link.OldAuthIndex, link.NewAuthIndex)
	}
	if link.ProvenanceKind != domain.ProvenanceUpgradeVerified || link.SourceCaptureID != capRes.CaptureID {
		t.Fatalf("link provenance/capture = %q / %q, want %q / %q", link.ProvenanceKind, link.SourceCaptureID, domain.ProvenanceUpgradeVerified, capRes.CaptureID)
	}
	if link.UpgradeAttempt == "" || link.DestinationRuntimeGeneration == "" {
		t.Fatalf("expected non-empty UpgradeAttempt and DestinationRuntimeGeneration, got %q / %q", link.UpgradeAttempt, link.DestinationRuntimeGeneration)
	}

	if _, err := svc.Unlink(context.Background(), link.LineageKey, "operator_revoked"); err != nil {
		t.Fatal(err)
	}
	requestsBeforeReplay := inventoryRequests
	explicitPath := filepath.Join(t.TempDir(), "explicit.json")
	capture, err := domain.ReadInventoryCaptureFile(capRes.OutputPath)
	if err != nil {
		t.Fatal(err)
	}
	capture.CaptureID = fmt.Sprintf("src-inv-%d-000000000001", capture.CapturedAtMS)
	for i := range capture.Items {
		capture.Items[i].CaptureID = capture.CaptureID
	}
	if err := domain.WriteInventoryCaptureFile(explicitPath, capture); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(capRes.OutputPath, []byte("corrupt default"), 0o600); err != nil {
		t.Fatal(err)
	}
	opts := importOptions(fixture, runtime, destination.url(), boolPointer(true))
	replay, err := ImportCPA(context.Background(), opts)
	if err != nil || !replay.AlreadyComplete || replay.LineageStatus != "recorded" || replay.LineagePreservedRevokedCount != 1 || inventoryRequests != requestsBeforeReplay {
		t.Fatalf("default replay = %+v, %v (inventory requests=%d, previously %d)", replay, err, inventoryRequests, requestsBeforeReplay)
	}
	opts.SourceInventoryPath = explicitPath
	changeGenerationDuringReadback = true
	replay, err = ImportCPA(context.Background(), opts)
	changeGenerationDuringReadback = false
	if err != nil || !replay.AlreadyComplete || replay.LineageStatus != "skipped_replay_generation_changed" || inventoryRequests != requestsBeforeReplay+1 {
		t.Fatalf("replay with generation change during readback = %+v, %v (inventory requests=%d)", replay, err, inventoryRequests)
	}
	requestsBeforeReplay = inventoryRequests
	for _, table := range []string{"upgrade_source_credential_captures", "upgrade_source_credential_inventory", "upgrade_credential_lineage_links"} {
		var count int
		if err := db.QueryRow("select count(*) from " + table).Scan(&count); err != nil || count != 1 {
			t.Fatalf("replay changed rows in %s: %d, %v", table, count, err)
		}
	}
	runtime.restart()
	runtime.mu.Lock()
	runtime.state = model.RuntimeStateOffline
	runtime.mu.Unlock()
	opts.SourceInventoryPath = explicitPath
	replay, err = ImportCPA(context.Background(), opts)
	if err != nil || !replay.AlreadyComplete || replay.LineageStatus != "skipped_replay_generation_changed" || replay.LineageLinkedCount != 0 || inventoryRequests != requestsBeforeReplay {
		t.Fatalf("explicit replay = %+v, %v (inventory requests=%d)", replay, err, inventoryRequests)
	}
	links, err = svc.List(context.Background(), domain.ListFilter{Status: domain.LinkStatusRevoked})
	if err != nil || len(links) != 1 || links[0].LineageKey != link.LineageKey || links[0].RevokeReason != "operator_revoked" {
		t.Fatalf("revocation changed during replay: %+v, %v", links, err)
	}
}

func TestImportCPACorruptedOrMissingExplicitSourceInventoryFailsClosed(t *testing.T) {
	// 1. Corrupted explicit capture file fails closed BEFORE completing cpa_config.
	t.Run("corrupted explicit file", func(t *testing.T) {
		fixture := newImportFixture(t, cleanSourceConfig, map[string]string{
			"codex-a.json": `{"type":"codex","access_token":"tok"}`,
		})
		destination := newFakeDestinationCPA(t, "")
		runtime := newFakeImportRuntime(model.RuntimeStateOffline)
		runtime.staged = destination

		capturePath := filepath.Join(t.TempDir(), "explicit-source-inventory.json")
		err := domain.WriteInventoryCaptureFile(capturePath, domain.InventoryCapture{
			CaptureID:          "src-inv-1760000500000-000000000001",
			UpgradeOperationID: 1,
			SourceBaseURL:      "http://127.0.0.1:8317",
			CapturedAtMS:       1760000500000,
			Items: []domain.InventoryObservation{
				{
					SourceAuthID:      "codex-a.json",
					AuthIndex:         "old-idx-1",
					Provider:          "codex",
					PhysicalName:      "codex-a.json",
					AccountSnapshot:   "a@example.com",
					AccountIDSnapshot: "acc-1",
					CredentialKind:    domain.CredentialKindOAuthFile,
					CapturedAtMS:      1760000500000,
				},
			},
		})
		if err != nil {
			t.Fatalf("WriteInventoryCaptureFile: %v", err)
		}
		raw, err := os.ReadFile(capturePath)
		if err != nil {
			t.Fatalf("read capture file: %v", err)
		}
		corrupted := strings.Replace(string(raw), "old-idx-1", "corrupted-idx-9", 1)
		if corrupted == string(raw) {
			t.Fatal("failed to mutate capture payload for corruption test")
		}
		if err := os.WriteFile(capturePath, []byte(corrupted), 0o600); err != nil {
			t.Fatalf("write corrupted capture file: %v", err)
		}

		opts := importOptions(fixture, runtime, destination.url(), boolPointer(true))
		opts.SourceInventoryPath = capturePath
		_, err = ImportCPA(context.Background(), opts)
		if !errors.Is(err, domain.ErrInvalidLineage) {
			t.Fatalf("corrupted explicit file error = %v, want ErrInvalidLineage", err)
		}
		if op := readOperation(t, fixture.targetRoot); op.Stage == model.UpgradeStageCPAImport || containsValue(op.DomainsDone, model.UpgradeDomainCPAConfig) {
			t.Fatalf("corrupted capture mutated completion: stage=%q domains=%v", op.Stage, op.DomainsDone)
		}
		assertLineageImportUntouched(t, runtime, destination)
	})

	// 2. Missing explicit capture file fails closed BEFORE completing cpa_config.
	t.Run("missing explicit file", func(t *testing.T) {
		fixture := newImportFixture(t, cleanSourceConfig, map[string]string{
			"codex-b.json": `{"type":"codex","access_token":"tok"}`,
		})
		destination := newFakeDestinationCPA(t, "")
		runtime := newFakeImportRuntime(model.RuntimeStateOffline)
		runtime.staged = destination

		opts := importOptions(fixture, runtime, destination.url(), boolPointer(true))
		opts.SourceInventoryPath = filepath.Join(t.TempDir(), "does-not-exist.json")
		_, err := ImportCPA(context.Background(), opts)
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("missing explicit file error = %v, want os.ErrNotExist", err)
		}
		if op := readOperation(t, fixture.targetRoot); op.Stage == model.UpgradeStageCPAImport || containsValue(op.DomainsDone, model.UpgradeDomainCPAConfig) {
			t.Fatalf("missing explicit capture mutated completion: stage=%q domains=%v", op.Stage, op.DomainsDone)
		}
		assertLineageImportUntouched(t, runtime, destination)
	})

	// 3. No source inventory anywhere -> gracefully skips without blocking ImportCPA.
	t.Run("missing capture gracefully skips", func(t *testing.T) {
		fixture := newImportFixture(t, cleanSourceConfig, map[string]string{
			"codex-c.json": `{"type":"codex","access_token":"tok"}`,
		})
		destination := newFakeDestinationCPA(t, "")
		runtime := newFakeImportRuntime(model.RuntimeStateOffline)
		runtime.staged = destination

		res, err := ImportCPA(context.Background(), importOptions(fixture, runtime, destination.url(), boolPointer(true)))
		if err != nil {
			t.Fatalf("ImportCPA() without source capture error = %v", err)
		}
		if res.LineageStatus != "skipped_no_source_inventory" {
			t.Fatalf("LineageStatus = %q, want skipped_no_source_inventory", res.LineageStatus)
		}
		if res.Stage != model.UpgradeStageCPAImport || !containsValue(res.DomainsDone, model.UpgradeDomainCPAConfig) {
			t.Fatalf("expected completed cpa_import, got stage=%q domains=%v", res.Stage, res.DomainsDone)
		}
	})
}

func TestReconcileCPAImportCredentialLineageVirtualAndNestedCases(t *testing.T) {
	setupCase := func(t *testing.T, sourceFiles []map[string]any, destFiles []map[string]any, receipts map[string]cpaImportCredentialReceipt) lineageReconcileSummary {
		t.Helper()
		targetRoot := canonicalTempDir(t)
		dbPath := TargetDatabasePath(targetRoot)
		db, err := managersqlite.Open(dbPath)
		if err != nil {
			t.Fatalf("open v2 DB: %v", err)
		}
		_ = db.Close()

		legacySrv := startMockLegacy1xCPAServer(t, "src-key", sourceFiles)
		legacyRoot := canonicalTempDir(t)
		seedCaptureAuthority(t, legacyRoot, legacySrv.URL)
		captureResult, err := CaptureSourceCredentialInventory(context.Background(), CaptureSourceInventoryOptions{
			SourceURL:           legacySrv.URL,
			SourceManagementKey: "src-key",
			TargetRoot:          targetRoot,
			OutputPath:          filepath.Join(t.TempDir(), "capture.json"),
			Now:                 func() time.Time { return time.UnixMilli(1760000600000) },
		})
		if err != nil {
			t.Fatalf("CaptureSourceCredentialInventory: %v", err)
		}
		capture, err := domain.ReadInventoryCaptureFile(captureResult.OutputPath)
		if err != nil {
			t.Fatal(err)
		}
		settled := convertSettledReceipts(receipts, nil)
		for i := range settled {
			for _, obs := range capture.Items {
				if settled[i].FileName == obs.PhysicalName || settled[i].FileName == obs.BackingSourceName {
					settled[i].ExpectedProvider = obs.Provider
					settled[i].ExpectedEmail = obs.AccountSnapshot
					settled[i].ExpectedAccountID = obs.AccountIDSnapshot
					settled[i].ExpectedProjectID = obs.ProjectIDSnapshot
					settled[i].ExpectedFileSizeBytes = obs.FileSizeBytes
					settled[i].ExpectedFileModTimeMS = obs.FileModTimeMS
				}
			}
		}

		destSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer dest-key" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if r.URL.Path == "/v8/management/credentials" && r.Method == http.MethodGet {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"files": destFiles})
				return
			}
			http.NotFound(w, r)
		}))
		t.Cleanup(destSrv.Close)

		summary, err := reconcileCPAImportCredentialLineage(
			context.Background(),
			dbPath,
			&capture,
			destSrv.URL,
			"dest-key",
			func() []domain.SettledImportReceipt { return settled },
			"42",
			"attempt-1",
			CPAImportOptions{LegacyRoot: legacyRoot},
			capture.CapturedAtMS,
			cpaauthfiles.New(nil),
			nil,
		)
		if err != nil {
			t.Fatalf("reconcileCPAImportCredentialLineage: %v", err)
		}
		return summary
	}

	t.Run("plugin virtual child unambiguous links cleanly", func(t *testing.T) {
		summary := setupCase(
			t,
			[]map[string]any{
				{
					"id":           "antigravity-plugin.json#slot-a",
					"name":         "virtual-child.json",
					"auth_index":   "virt-old-1",
					"provider":     "antigravity",
					"account":      "member-a@example.com",
					"account_id":   "acct-a",
					"project_id":   "proj-a",
					"runtime_only": true,
					"size":         100,
					"modtime":      int64(1760000000000),
					"attributes":   map[string]any{"virtual_source": "/source/auth/antigravity-plugin.json"},
				},
			},
			[]map[string]any{
				{
					"id":           "antigravity-plugin.json#slot-a",
					"name":         "virtual-child.json",
					"auth_index":   "virt-new-1",
					"provider":     "antigravity",
					"account":      "member-a@example.com",
					"account_id":   "acct-a",
					"project_id":   "proj-a",
					"runtime_only": true,
					"attributes":   map[string]any{"virtual_source": "/destination/auth/antigravity-plugin.json"},
				},
			},
			map[string]cpaImportCredentialReceipt{
				"credential:antigravity-plugin.json": {
					Provider:     "antigravity",
					Outcome:      "migrated",
					SourceSHA256: strings.Repeat("a", 64),
				},
			},
		)
		if summary.Status != "reconciled" || summary.LinkedCount != 1 || summary.UnresolvedCount != 0 {
			t.Fatalf("summary = %+v, want reconciled with LinkedCount=1", summary)
		}
	})

	t.Run("plugin virtual child ambiguous stays unresolved", func(t *testing.T) {
		summary := setupCase(
			t,
			[]map[string]any{
				{
					"id":           "antigravity-plugin.json#slot-1",
					"name":         "antigravity-plugin.json",
					"auth_index":   "virt-old-1",
					"provider":     "antigravity",
					"account":      "dup@example.com",
					"account_id":   "acct-dup",
					"project_id":   "proj-dup",
					"runtime_only": true,
					"attributes":   map[string]any{"virtual_source": "/source/auth/antigravity-plugin.json"},
				},
			},
			[]map[string]any{
				{
					"id":           "antigravity-plugin.json#slot-1",
					"name":         "antigravity-plugin.json",
					"auth_index":   "virt-new-1",
					"provider":     "antigravity",
					"account":      "dup@example.com",
					"account_id":   "acct-dup",
					"project_id":   "proj-dup",
					"runtime_only": true,
					"attributes":   map[string]any{"virtual_source": "/destination/auth/antigravity-plugin.json"},
				},
				{
					"id":           "antigravity-plugin.json#slot-1",
					"name":         "antigravity-plugin.json",
					"auth_index":   "virt-new-2",
					"provider":     "antigravity",
					"account":      "dup@example.com",
					"account_id":   "acct-dup",
					"project_id":   "proj-dup",
					"runtime_only": true,
					"attributes":   map[string]any{"virtual_source": "/destination/auth/antigravity-plugin.json"},
				},
			},
			map[string]cpaImportCredentialReceipt{
				"credential:antigravity-plugin.json": {
					Provider:     "antigravity",
					Outcome:      "migrated",
					SourceSHA256: strings.Repeat("b", 64),
				},
			},
		)
		if summary.Status != "reconciled_with_unresolved" || summary.LinkedCount != 0 || summary.UnresolvedCount != 1 {
			t.Fatalf("summary = %+v, want reconciled_with_unresolved UnresolvedCount=1", summary)
		}
		if summary.UnresolvedReasons["plugin_virtual_member_ambiguous"] != 1 {
			t.Fatalf("UnresolvedReasons = %+v, want plugin_virtual_member_ambiguous=1", summary.UnresolvedReasons)
		}
	})

	t.Run("runtime-only child without explicit backing does not inherit a filename receipt", func(t *testing.T) {
		const file = "virtual.json"
		side := func(index string) []map[string]any {
			return []map[string]any{{"name": file, "id": "child", "auth_index": index, "provider": "antigravity", "runtime_only": true, "account": "member@example.com"}}
		}
		summary := setupCase(t, side("old"), side("new"), map[string]cpaImportCredentialReceipt{
			"credential:" + file: {Provider: "antigravity", Outcome: "migrated", SourceSHA256: strings.Repeat("a", 64)},
		})
		if summary.LinkedCount != 0 || summary.UnresolvedReasons["plugin_virtual_backing_unproven"] != 1 {
			t.Fatalf("unexpected reconciliation: %+v", summary)
		}
	})

	for _, tc := range []struct {
		name                   string
		sourceExtra, destExtra map[string]any
		linked, unresolved     int
		reason                 string
	}{
		{name: "config API keys are excluded on both sides", sourceExtra: map[string]any{"account_type": "api_key", "source": "memory", "path": "/auth/codex-shared.json"}, destExtra: map[string]any{"account_type": "api_key", "source": "memory", "path": "/auth/codex-shared.json"}, linked: 1},
		{name: "invalid source sibling is excluded with its group", sourceExtra: map[string]any{}},
		{name: "invalid destination sibling blocks group", destExtra: map[string]any{}, unresolved: 1, reason: "sibling_observation_unverifiable"},
		{name: "unmarked source sibling shares normalized path", sourceExtra: map[string]any{"id": "slot", "auth_index": "src-slot", "source": "file", "path": "/auth/other/../codex-shared.json", "size": 100, "modtime": int64(1760000000000)}},
		{name: "unmarked destination sibling with a different provider shares normalized path", destExtra: map[string]any{"id": "slot", "provider": "antigravity", "auth_index": "dst-slot", "source": "file", "path": "/auth/other/../codex-shared.json", "size": 100, "modtime": int64(1760000000000)}, unresolved: 1, reason: "sibling_observation_unverifiable"},
		{name: "unmarked destination sibling shares provider and basename", destExtra: map[string]any{"id": "slot", "auth_index": "dst-slot", "source": "file", "path": "/other/codex-shared.json", "size": 100, "modtime": int64(1760000000000)}, unresolved: 1, reason: "sibling_observation_unverifiable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const file = "codex-shared.json"
			side := func(index string, extra map[string]any) []map[string]any {
				items := []map[string]any{{"id": file, "name": file, "provider": "codex", "auth_index": index, "account": "member@example.com", "account_id": "workspace", "source": "file", "path": "/auth/" + file, "size": 100, "modtime": int64(1760000000000)}}
				if extra != nil {
					extra["name"] = file
					if _, ok := extra["provider"]; !ok {
						extra["provider"] = "codex"
					}
					items = append(items, extra)
				}
				return items
			}
			summary := setupCase(t, side("old", tc.sourceExtra), side("new", tc.destExtra), map[string]cpaImportCredentialReceipt{
				"credential:" + file: {Provider: "codex", Outcome: "migrated", SourceSHA256: strings.Repeat("a", 64)},
			})
			if summary.LinkedCount != tc.linked || summary.UnresolvedCount != tc.unresolved || (tc.reason != "" && summary.UnresolvedReasons[tc.reason] != 1) {
				t.Fatalf("unexpected reconciliation counts: %+v", summary)
			}
		})
	}

	t.Run("nested subdirectory stays unresolved", func(t *testing.T) {
		summary := setupCase(
			t,
			[]map[string]any{
				{
					"id":           "team-sub/codex-nested.json",
					"name":         "team-sub/codex-nested.json",
					"auth_index":   "nested-old-1",
					"provider":     "codex",
					"account":      "nested@example.com",
					"account_id":   "acc-nested",
					"runtime_only": false,
				},
			},
			[]map[string]any{},
			nil,
		)
		if summary.Status != "reconciled_with_unresolved" || summary.UnresolvedCount != 1 {
			t.Fatalf("summary = %+v, want reconciled_with_unresolved UnresolvedCount=1", summary)
		}
		if summary.UnresolvedReasons["nested_source_not_imported"] != 1 {
			t.Fatalf("UnresolvedReasons = %+v, want nested_source_not_imported=1", summary.UnresolvedReasons)
		}
	})
}

func assertLineageImportUntouched(t *testing.T, runtime *fakeImportRuntime, destination *fakeDestinationCPA) {
	t.Helper()
	if stages, starts := runtime.callCounts(); stages != 0 || starts != 0 {
		t.Fatalf("destination staged=%d started=%d before validation", stages, starts)
	}
	if len(destination.requests()) != 0 {
		t.Fatal("destination contacted before explicit inventory validation")
	}
}

func TestCaptureDoesNotInitializeLegacyDatabase(t *testing.T) {
	root := t.TempDir()
	dbPath := TargetDatabasePath(root)
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("create table settings (key text, value text); create table usage_events (id int)"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	server := startMockLegacy1xCPAServer(t, "source-key", []map[string]any{})
	result, err := CaptureSourceCredentialInventory(context.Background(), CaptureSourceInventoryOptions{
		SourceURL: server.URL, SourceManagementKey: "source-key", TargetRoot: root,
		OutputPath: filepath.Join(t.TempDir(), "capture.json"),
	})
	if err != nil || result.PersistedToDB {
		t.Fatalf("pre-stop capture on 1.x = %+v, %v", result, err)
	}
	for _, suffix := range []string{".manager.lock", "-wal", "-shm", "-journal"} {
		if _, err := os.Lstat(dbPath + suffix); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("capture touched DB sidecar %s: %v", suffix, err)
		}
	}
	after, err := os.ReadFile(dbPath)
	if err != nil || string(after) != string(before) {
		t.Fatalf("capture changed 1.x database: %v", err)
	}
}

func TestImportCPAUnreadableExplicitInventoryDoesNotStage(t *testing.T) {
	for _, kind := range []string{"malformed", "oversize", "symlink", "symlink parent"} {
		t.Run(kind, func(t *testing.T) {
			fixture := newImportFixture(t, cleanSourceConfig, nil)
			destination := newFakeDestinationCPA(t, "")
			runtime := newFakeImportRuntime(model.RuntimeStateOffline)
			runtime.staged = destination
			dir := t.TempDir()
			path := filepath.Join(dir, "inventory.json")
			if err := os.WriteFile(path, []byte("not JSON"), 0o600); err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "oversize":
				if err := os.Truncate(path, domain.MaxCaptureFileBytes+1); err != nil {
					t.Fatal(err)
				}
			case "symlink", "symlink parent":
				link := filepath.Join(t.TempDir(), "link")
				target := path
				if kind == "symlink parent" {
					target = dir
				}
				if err := os.Symlink(target, link); err != nil {
					t.Fatal(err)
				}
				path = link
				if kind == "symlink parent" {
					path = filepath.Join(link, "inventory.json")
				}
			}
			opts := importOptions(fixture, runtime, destination.url(), boolPointer(true))
			opts.SourceInventoryPath = path
			if _, err := ImportCPA(context.Background(), opts); !errors.Is(err, domain.ErrInvalidLineage) {
				t.Fatalf("invalid explicit file: %v", err)
			}
			if op := readOperation(t, fixture.targetRoot); op.Stage != model.UpgradeStageReconcile {
				t.Fatalf("stage moved to %s", op.Stage)
			}
			assertLineageImportUntouched(t, runtime, destination)
		})
	}
}

func TestImportCPAOptionalLineageDoesNotBlockCompletion(t *testing.T) {
	const upstreamSecret = "unexpected-upstream-refresh-token"
	for _, tc := range []struct{ name, wantStatus string }{
		{"corrupt default", "skipped_no_source_inventory"},
		{"other operation", "skipped_capture_provenance_unverified"},
		{"future capture", "skipped_capture_provenance_unverified"},
		{"post-copy-in capture", "skipped_capture_provenance_unverified"},
		{"missing recorded URL", "skipped_capture_provenance_unverified"},
		{"missing capture URL", "skipped_capture_provenance_unverified"},
		{"different source URL", "skipped_capture_provenance_unverified"},
		{"same-name replacement", "reconciled_with_unresolved"},
		{"destination unavailable", "skipped_destination_inventory_unavailable"},
		{"transaction failure", "failed_nonblocking"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newImportFixture(t, cleanSourceConfig, map[string]string{
				"codex-a.json": `{"type":"codex","access_token":"tok","account_id":"acc","email":"member@example.com"}`,
			})
			destination := newFakeDestinationCPA(t, "")
			runtime := newFakeImportRuntime(model.RuntimeStateOffline)
			runtime.staged = destination
			capture := domain.InventoryCapture{
				CaptureID: "src-inv-1-000000000001", UpgradeOperationID: 1, CapturedAtMS: time.Now().Add(-time.Hour).UnixMilli(),
				Items: []domain.InventoryObservation{{Provider: "codex", PhysicalName: "codex-a.json", SourceAuthID: "codex-a.json", AuthIndex: "idx-old", AccountIDSnapshot: "acc", AccountSnapshot: "member@example.com", CredentialKind: domain.CredentialKindOAuthFile, FileBackedProven: true}},
			}
			fileTime := capture.CapturedAtMS - 1000
			modTime := time.UnixMilli(fileTime)
			if err := os.Chtimes(filepath.Join(fixture.cpaDir, cpaAuthDirectoryName, "codex-a.json"), modTime, modTime); err != nil {
				t.Fatal(err)
			}
			capture.Items[0].FileSizeBytes = int64(len(fixture.credentials["codex-a.json"]))
			capture.Items[0].FileModTimeMS = fileTime
			dbPath := TargetDatabasePath(fixture.targetRoot)
			path := filepath.Join(t.TempDir(), "inventory.json")
			execTarget(t, dbPath, "delete from settings where key in ('manager_config_v1', 'setup')")
			execTarget(t, dbPath, fmt.Sprintf("update upgrade_operations set created_at_ms = %d where id = 1", time.Now().Add(-30*time.Minute).UnixMilli()))
			capture.SourceBaseURL = "http://recorded-cpa.example.com:8317"
			if tc.name != "missing recorded URL" {
				seedCaptureAuthority(t, fixture.legacyRoot, capture.SourceBaseURL)
			} else {
				execTarget(t, SourceDatabasePath(fixture.legacyRoot), "delete from settings where key in ('manager_config_v1', 'setup')")
			}
			switch tc.name {
			case "other operation":
				capture.UpgradeOperationID = 2
			case "future capture":
				capture.CapturedAtMS = time.Now().Add(time.Hour).UnixMilli()
			case "post-copy-in capture":
				capture.CapturedAtMS = time.Now().Add(-time.Minute).UnixMilli()
			case "missing capture URL":
				capture.SourceBaseURL = ""
			case "different source URL":
				capture.SourceBaseURL = "http://different-cpa.example.com:8317"
			case "same-name replacement":
				capture.Items[0].AccountSnapshot = "oldowner@example.com"
			case "transaction failure":
				execTarget(t, dbPath, `create trigger fail_test_lineage before insert on upgrade_credential_lineage_links begin select raise(abort, 'test write failure'); end`)
			}
			if tc.name == "corrupt default" {
				path = filepath.Join(fixture.targetRoot, "upgrade-source-inventory.json")
				if err := os.WriteFile(path, []byte("invalid capture"), 0o600); err != nil {
					t.Fatal(err)
				}
			} else if err := domain.WriteInventoryCaptureFile(path, capture); err != nil {
				t.Fatal(err)
			}
			inventoryCalls := 0
			prev := testCPAImportAuthFilesClient
			testCPAImportAuthFilesClient = cpaauthfiles.New(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				inventoryCalls++
				if tc.name == "destination unavailable" {
					return jsonHTTPResponse(http.StatusServiceUnavailable, map[string]string{"token": upstreamSecret}), nil
				}
				return jsonHTTPResponse(http.StatusOK, map[string]any{"files": []map[string]any{{
					"provider": "codex", "name": "codex-a.json", "id": "codex-a.json", "auth_index": "idx-new", "account_id": "acc", "account": capture.Items[0].AccountSnapshot,
					"source": "file", "path": "/runtime/auth/codex-a.json",
					"size": capture.Items[0].FileSizeBytes, "modtime": fileTime,
				}}}), nil
			})})
			t.Cleanup(func() { testCPAImportAuthFilesClient = prev })
			opts := importOptions(fixture, runtime, destination.url(), boolPointer(true))
			if tc.name != "corrupt default" {
				opts.SourceInventoryPath = path
			}
			res, err := ImportCPA(context.Background(), opts)
			op := readOperation(t, fixture.targetRoot)
			if err != nil || res.LineageStatus != tc.wantStatus || !op.HasDomain(model.UpgradeDomainCPAConfig) {
				t.Fatalf("import did not complete independently of lineage: %+v, %v", res, err)
			}
			if (tc.wantStatus == "skipped_capture_provenance_unverified" || tc.name == "corrupt default") && inventoryCalls != 0 {
				t.Fatal("invalid source capture reached destination inventory")
			}
			encoded, err := json.Marshal(res)
			if err != nil || strings.Contains(string(encoded), upstreamSecret) {
				t.Fatalf("unsafe lineage result: %v", err)
			}
			db, err := managersqlite.OpenUpgradeOperations(dbPath)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			for _, table := range []string{"upgrade_source_credential_captures", "upgrade_source_credential_inventory", "upgrade_credential_lineage_links"} {
				if tc.name == "same-name replacement" && table != "upgrade_credential_lineage_links" {
					continue
				}
				var count int
				if err := db.QueryRow("select count(*) from " + table).Scan(&count); err != nil || count != 0 {
					t.Fatalf("failed lineage left rows in %s: count=%d, err=%v", table, count, err)
				}
			}
		})
	}
}

func TestReconcileCPAImportInventoryHTTPErrorOmitsBody(t *testing.T) {
	root := canonicalTempDir(t)
	dbPath := TargetDatabasePath(root)
	db, err := managersqlite.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	const token = "opaque-upstream-access-token"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, token, http.StatusServiceUnavailable)
	}))
	defer server.Close()
	seedCaptureAuthority(t, root, server.URL)
	capture := domain.InventoryCapture{
		CaptureID: "src-inv-1-000000000001", UpgradeOperationID: 1, CapturedAtMS: time.Now().Add(-time.Minute).UnixMilli(),
		SourceBaseURL: server.URL,
		Items:         []domain.InventoryObservation{{Provider: "codex", PhysicalName: "codex.json", AuthIndex: "old", CredentialKind: domain.CredentialKindOAuthFile}},
	}
	summary, err := reconcileCPAImportCredentialLineage(context.Background(), dbPath, &capture, server.URL, "dest-key", nil, "1", "attempt", CPAImportOptions{LegacyRoot: root}, time.Now().UnixMilli(), cpaauthfiles.New(nil), nil)
	if err == nil || strings.Contains(err.Error(), token) || !strings.Contains(err.Error(), "HTTP 503") || summary.Status != "skipped_destination_inventory_unavailable" {
		t.Fatalf("destination inventory failure was not reported safely: status=%s", summary.Status)
	}
}

func seedCaptureAuthority(t *testing.T, root, baseURL string) {
	t.Helper()
	db, err := sql.Open("sqlite", SourceDatabasePath(root))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("create table if not exists settings (key text primary key, value text, updated_at_ms integer)"); err != nil {
		t.Fatal(err)
	}
	manager := fmt.Sprintf(`{"cpaConnection":{"cpaBaseUrl":%q,"managementKey":"fixture-key"}}`, baseURL)
	if _, err := db.Exec(`insert or replace into settings(key, value, updated_at_ms) values
		('manager_config_v1', ?, 1), ('setup', '{"cpaBaseUrl":"http://stale-mirror.example.com:8317","managementKey":"mirror-key"}', 1)`, manager); err != nil {
		t.Fatal(err)
	}
}
