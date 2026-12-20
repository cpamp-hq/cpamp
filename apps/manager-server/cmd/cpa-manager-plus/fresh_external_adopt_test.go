package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/config"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/bootstrap"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/httpapi"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/freshstore"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/cpa"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/fresh"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/freshkeyapply"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/legacypreflight"
)

// freshExternalAdoptApp builds a committed External Fresh application wired to
// one stateful user CPA. The CPA tracks api-keys PUTs so the test proves the
// adopt path never writes it.
func freshExternalAdoptApp(t *testing.T, cpaKeys ...string) (*freshApplication, *statefulExternalCPA, *atomic.Int32) {
	app, extCPA, puts, _ := freshExternalAdoptAppDB(t, cpaKeys...)
	return app, extCPA, puts
}

func freshExternalAdoptAppDB(t *testing.T, cpaKeys ...string) (*freshApplication, *statefulExternalCPA, *atomic.Int32, *sql.DB) {
	t.Helper()
	extMgmt := strings.Repeat("cd", 32)
	extCPA := newStatefulExternalCPA(t, extMgmt)
	extCPA.mu.Lock()
	extCPA.clientKeys = append([]string(nil), cpaKeys...)
	extCPA.mu.Unlock()
	// Count every PUT to the CPA so the adopt route can prove zero writes.
	puts := &atomic.Int32{}
	inner := extCPA.server.Config.Handler
	extCPA.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/api-keys") {
			puts.Add(1)
		}
		inner.ServeHTTP(w, r)
	})

	paths := legacypreflight.DefaultPaths(filepath.Join(t.TempDir(), "manager.sqlite"))
	paths.Config = filepath.Join(filepath.Dir(paths.Database), "config.json")
	opened, err := fresh.Open(t.Context(), paths, fresh.OpenOptions{Initialize: true, AdminKey: strategyTestAdmin})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = opened.Close() })
	app := newFreshApplication(opened, config.Config{}, nil)
	baseURL, err := cpa.NormalizeV8BaseURL(extCPA.server.URL)
	if err != nil {
		t.Fatal(err)
	}
	protected, err := app.protector.ProtectString(extMgmt)
	if err != nil {
		t.Fatal(err)
	}
	op := opened.Record.Operation
	if _, err := app.store.Update(t.Context(), op.Identity, op.Revision, func(r *freshstore.Record) error {
		r.Operation.Routing.OperationID = op.Identity.OperationID
		r.Operation.Routing.Revision = 1
		r.Operation.Routing.Target = "/cpamp-admin"
		r.Operation.Routing.Stage = bootstrap.PrefixCommitted
		r.Operation.Routing.Committed = true
		r.Operation.Strategy = bootstrap.FreshStrategyCheckpoint{
			Strategy:         bootstrap.ConnectExternal,
			Stage:            "committed",
			TargetIdentity:   freshkeyapply.ExternalIdentity(baseURL),
			TargetGeneration: 1,
		}
		r.Operation.ProductComplete = true
		r.Connection = &model.ManagerCPAConnectionConfig{CPABaseURL: baseURL, ManagementKey: protected}
		return nil
	}); err != nil {
		t.Fatalf("commit external strategy: %v", err)
	}
	app.externalSource = externalInstallSource(app.store, app.protector)
	app.keyApply = freshkeyapply.NewExternal(app.keyRepo, app.keys, func(ctx context.Context) (freshkeyapply.ExternalInstall, error) {
		return app.externalSource(ctx)
	})
	app.keyApply.SetExternalCommitFence(freshExternalCommitFence(freshStoreView{app: app}))
	return app, extCPA, puts, opened.DB
}

func TestFreshExternalAdoptExternalRouteContract(t *testing.T) {
	adoptableOne := "user-external-key-one"
	adoptableTwo := "user-external-key-two"
	app, extCPA, puts := freshExternalAdoptApp(t, adoptableOne, adoptableTwo)
	// The admin secret itself is carried by the user's CPA; it must be skipped.
	extCPA.mu.Lock()
	extCPA.clientKeys = append(extCPA.clientKeys, strategyTestAdmin)
	extCPA.mu.Unlock()

	// Every request goes through the real canonical Admin verifier.
	call := func(method, resource, token, body, contentType string) *httptest.ResponseRecorder {
		t.Helper()
		var reader *strings.Reader
		if body == "" {
			reader = strings.NewReader("")
		} else {
			reader = strings.NewReader(body)
		}
		request := httptest.NewRequest(method, currentInstallManagementAPIV2Prefix+""+resource, reader)
		if contentType != "" {
			request.Header.Set("Content-Type", contentType)
		}
		if token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
		response := httptest.NewRecorder()
		httpapi.InitialFullWebHandler(currentInstallControlPrefix, http.HandlerFunc(app.canonicalAPI)).ServeHTTP(response, request)
		return response
	}

	// Unauthorized is refused before the route body is reachable.
	for _, token := range []string{"", "wrong-admin"} {
		if got := call(http.MethodPost, "api-keys/adopt-external", token, "{}", "application/json"); got.Code != http.StatusUnauthorized {
			t.Fatalf("unauthorized adopt = %d, want 401", got.Code)
		}
	}
	// Non-POST is 405 with Allow: POST.
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
		got := call(method, "api-keys/adopt-external", strategyTestAdmin, "", "")
		if got.Code != http.StatusMethodNotAllowed || got.Header().Get("Allow") != "POST" {
			t.Fatalf("%s adopt = %d allow=%q, want 405 POST", method, got.Code, got.Header().Get("Allow"))
		}
	}
	// Content-Type gate and strict empty object.
	if got := call(http.MethodPost, "api-keys/adopt-external", strategyTestAdmin, "{}", "text/plain"); got.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("wrong content-type adopt = %d, want 415", got.Code)
	}
	for _, body := range []string{`{"unexpected":true}`, `[]`, `null`, `{} {}`, ``} {
		if got := call(http.MethodPost, "api-keys/adopt-external", strategyTestAdmin, body, "application/json"); got.Code != http.StatusBadRequest {
			t.Fatalf("invalid body %q = %d, want 400", body, got.Code)
		}
	}

	// GET api-keys reports the unmanaged summary with masked previews and no plaintext.
	listed := call(http.MethodGet, "api-keys", strategyTestAdmin, "", "")
	if listed.Code != http.StatusOK {
		t.Fatalf("GET api-keys = %d %s", listed.Code, listed.Body.String())
	}
	body := listed.Body.String()
	for _, secret := range []string{adoptableOne, adoptableTwo, strategyTestAdmin} {
		if strings.Contains(body, secret) {
			t.Fatalf("GET api-keys leaked plaintext %q", secret)
		}
	}
	var listPayload struct {
		Keys              []map[string]any `json:"keys"`
		ExternalUnmanaged *struct {
			AdoptableCount       int      `json:"adoptableCount"`
			Previews             []string `json:"previews"`
			SkippedAdminKeyCount int      `json:"skippedAdminKeyCount,omitempty"`
		} `json:"externalUnmanaged"`
	}
	if err := json.Unmarshal(listed.Body.Bytes(), &listPayload); err != nil {
		t.Fatal(err)
	}
	if listPayload.ExternalUnmanaged == nil || listPayload.ExternalUnmanaged.AdoptableCount != 2 ||
		len(listPayload.ExternalUnmanaged.Previews) != 2 || listPayload.ExternalUnmanaged.SkippedAdminKeyCount != 1 {
		t.Fatalf("externalUnmanaged = %+v", listPayload.ExternalUnmanaged)
	}

	// POST adopt registers the two adoptable keys locally, skips the admin key,
	// and never writes the user's CPA.
	adopted := call(http.MethodPost, "api-keys/adopt-external", strategyTestAdmin, `{}`, "application/json")
	if adopted.Code != http.StatusOK {
		t.Fatalf("POST adopt = %d %s", adopted.Code, adopted.Body.String())
	}
	if strings.Contains(adopted.Body.String(), adoptableOne) || strings.Contains(adopted.Body.String(), adoptableTwo) {
		t.Fatal("adopt response leaked plaintext")
	}
	var adoptResult freshkeyapply.ExternalAdoptResult
	if err := json.Unmarshal(adopted.Body.Bytes(), &adoptResult); err != nil {
		t.Fatal(err)
	}
	if adoptResult.AdoptedCount != 2 || adoptResult.SkippedAdminKeyCount != 1 || adoptResult.AlreadyManagedCount != 0 {
		t.Fatalf("adopt result = %+v", adoptResult)
	}
	if puts.Load() != 0 {
		t.Fatalf("adopt wrote the user's CPA %d times, want 0", puts.Load())
	}

	// The second call is idempotent: 0 adopted, 2 already managed.
	again := call(http.MethodPost, "api-keys/adopt-external", strategyTestAdmin, `{}`, "application/json")
	if again.Code != http.StatusOK {
		t.Fatalf("second adopt = %d %s", again.Code, again.Body.String())
	}
	var againResult freshkeyapply.ExternalAdoptResult
	if err := json.Unmarshal(again.Body.Bytes(), &againResult); err != nil {
		t.Fatal(err)
	}
	if againResult.AdoptedCount != 0 || againResult.AlreadyManagedCount != 2 {
		t.Fatalf("second adopt = %+v, want 0 adopted / 2 already managed", againResult)
	}
	if puts.Load() != 0 {
		t.Fatalf("idempotent adopt wrote the user's CPA %d times", puts.Load())
	}

	// The list now shows two adopted keys with Origin: adopted and effective
	// observation, and the unmanaged summary disappears.
	afterList := call(http.MethodGet, "api-keys", strategyTestAdmin, "", "")
	if afterList.Code != http.StatusOK {
		t.Fatalf("GET api-keys after adopt = %d", afterList.Code)
	}
	var afterPayload struct {
		Keys []struct {
			Origin        string `json:"origin"`
			RuntimeState  string `json:"runtimeState"`
			MaskedPreview string `json:"maskedPreview"`
		} `json:"keys"`
		ExternalUnmanaged *struct {
			AdoptableCount       int `json:"adoptableCount"`
			SkippedAdminKeyCount int `json:"skippedAdminKeyCount"`
		} `json:"externalUnmanaged"`
	}
	if err := json.Unmarshal(afterList.Body.Bytes(), &afterPayload); err != nil {
		t.Fatal(err)
	}
	if len(afterPayload.Keys) != 2 {
		t.Fatalf("adopted keys = %d, want 2", len(afterPayload.Keys))
	}
	// The adoptable count is now zero; only the skipped admin-key notice remains.
	if afterPayload.ExternalUnmanaged == nil || afterPayload.ExternalUnmanaged.AdoptableCount != 0 ||
		afterPayload.ExternalUnmanaged.SkippedAdminKeyCount != 1 {
		t.Fatalf("post-adopt summary = %+v, want adoptable=0 adminSkipped=1", afterPayload.ExternalUnmanaged)
	}
	for _, key := range afterPayload.Keys {
		if key.Origin != "adopted" || key.RuntimeState != "effective_observed" {
			t.Fatalf("adopted key = %+v, want origin=adopted runtimeState=effective_observed", key)
		}
	}
}

// A non-External installation (Managed) refuses the adopt route with 409 before
// any method or body gate: the route is External-only.
func TestFreshManagedRefusesAdoptExternalRoute(t *testing.T) {
	paths := legacypreflight.DefaultPaths(filepath.Join(t.TempDir(), "manager.sqlite"))
	paths.Config = filepath.Join(filepath.Dir(paths.Database), "config.json")
	opened, err := fresh.Open(t.Context(), paths, fresh.OpenOptions{Initialize: true, AdminKey: strategyTestAdmin})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = opened.Close() })
	app := newFreshApplication(opened, config.Config{}, nil)
	op := opened.Record.Operation
	if _, err := app.store.Update(t.Context(), op.Identity, op.Revision, func(r *freshstore.Record) error {
		r.Operation.Routing.OperationID = op.Identity.OperationID
		r.Operation.Routing.Revision = 1
		r.Operation.Routing.Target = "/cpamp-admin"
		r.Operation.Routing.Stage = bootstrap.PrefixCommitted
		r.Operation.Routing.Committed = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
		req := httptest.NewRequest(method, currentInstallManagementAPIV2Prefix+"api-keys/adopt-external", nil)
		req.Header.Set("Authorization", "Bearer "+strategyTestAdmin)
		rec := httptest.NewRecorder()
		httpapi.InitialFullWebHandler(currentInstallControlPrefix, http.HandlerFunc(app.canonicalAPI)).ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "POST" {
			t.Fatalf("managed %s adopt-external = %d allow=%q, want 405 POST", method, rec.Code, rec.Header().Get("Allow"))
		}
	}
	request := httptest.NewRequest(http.MethodPost, currentInstallManagementAPIV2Prefix+"api-keys/adopt-external", strings.NewReader("{}"))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+strategyTestAdmin)
	response := httptest.NewRecorder()
	httpapi.InitialFullWebHandler(currentInstallControlPrefix, http.HandlerFunc(app.canonicalAPI)).ServeHTTP(response, request)
	if response.Code != http.StatusConflict {
		t.Fatalf("managed adopt-external = %d %s, want 409", response.Code, response.Body.String())
	}
}

// Between the External snapshot and the local registration the committed target
// moves; the adopt fails closed with the typed target-moved blocker and writes
// nothing to the workspace or the CPA.
func TestFreshExternalAdoptFailsClosedWhenTargetMoves(t *testing.T) {
	adoptable := "user-external-key-move"
	app, extCPA, puts, db := freshExternalAdoptAppDB(t, adoptable)
	var snapshotServed atomic.Bool
	// Hook the CPA so the committed Fresh record moves right after GET /api-keys
	// serves the snapshot.
	inner := extCPA.server.Config.Handler
	extCPA.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		inner.ServeHTTP(w, r)
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/api-keys") {
			snapshotServed.Store(true)
			if err := moveFreshExternalTarget(db, "https://moved-target.example"); err != nil {
				t.Errorf("move Fresh target: %v", err)
				return
			}
		}
	})
	request := httptest.NewRequest(http.MethodPost, currentInstallManagementAPIV2Prefix+"api-keys/adopt-external", strings.NewReader("{}"))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+strategyTestAdmin)
	response := httptest.NewRecorder()
	httpapi.InitialFullWebHandler(currentInstallControlPrefix, http.HandlerFunc(app.canonicalAPI)).ServeHTTP(response, request)
	if !snapshotServed.Load() {
		t.Fatal("the External snapshot was never served")
	}
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "external_target_moved") {
		t.Fatalf("target-move adopt = %d %s, want 409 external_target_moved", response.Code, response.Body.String())
	}
	if puts.Load() != 0 {
		t.Fatalf("target-move adopt wrote the user's CPA %d times", puts.Load())
	}
	listed, listErr := app.keys.List(t.Context())
	if listErr != nil || len(listed) != 0 {
		t.Fatalf("keys after target-move adopt = %#v %v, want none", listed, listErr)
	}
}

// moveFreshExternalTarget rewrites the committed Fresh connection and strategy
// target to a self-consistent moved URL, simulating a concurrent reconnect that
// lands between the snapshot and the registration commit.
func moveFreshExternalTarget(db *sql.DB, movedURL string) error {
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var rawOp, rawCfg string
	if err := tx.QueryRowContext(ctx, `select value from settings where key='fresh_operation_v1'`).Scan(&rawOp); err != nil {
		return err
	}
	if err := tx.QueryRowContext(ctx, `select value from settings where key='manager_config_v1'`).Scan(&rawCfg); err != nil {
		return err
	}
	var op map[string]any
	if err := json.Unmarshal([]byte(rawOp), &op); err != nil {
		return err
	}
	var cfg map[string]any
	if err := json.Unmarshal([]byte(rawCfg), &cfg); err != nil {
		return err
	}
	sum := sha256.Sum256([]byte(movedURL))
	movedIdentity := "external:sha256:" + hex.EncodeToString(sum[:])
	strategy, ok := op["strategy"].(map[string]any)
	if !ok {
		return sql.ErrNoRows
	}
	strategy["targetIdentity"] = movedIdentity
	conn, ok := cfg["cpaConnection"].(map[string]any)
	if !ok {
		return sql.ErrNoRows
	}
	conn["cpaBaseUrl"] = movedURL
	nextOp, err := json.Marshal(op)
	if err != nil {
		return err
	}
	nextCfg, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `update settings set value=? where key='fresh_operation_v1'`, string(nextOp)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `update settings set value=? where key='manager_config_v1'`, string(nextCfg)); err != nil {
		return err
	}
	return tx.Commit()
}
