package ingress

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestPolicyStoreModelAccessValidationRejections(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_000_010_000)
	digest := HashAPIKey("sk-acl-val")
	makeSnap := func(ma *KeyModelAccessSpec) PolicySnapshot {
		return PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-acl-val",
			Revision:       1,
			GeneratedAtMs:  now.UnixMilli(),
			ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
			Keys: []PolicyKeyEntry{{
				KeyID:       "key-acl-val",
				KeyDigest:   digest,
				Lifecycle:   KeyLifecycleActive,
				ModelAccess: ma,
			}},
		}
	}

	tooManyModels := make([]string, MaxModelAccessEntries+1)
	for i := range tooManyModels {
		tooManyModels[i] = fmt.Sprintf("model-%d", i)
	}

	cases := []struct {
		name string
		spec *KeyModelAccessSpec
	}{
		{
			name: "empty policyId",
			spec: &KeyModelAccessSpec{PolicyID: "", RuleID: testRuleID1, Mode: ModelAccessModeAllowlist, Models: []string{"m1"}},
		},
		{
			name: "negative policyRevision",
			spec: &KeyModelAccessSpec{PolicyID: testPolicyID1, PolicyRevision: -1, RuleID: testRuleID1, Mode: ModelAccessModeAllowlist, Models: []string{"m1"}},
		},
		{
			name: "invalid ruleId",
			spec: &KeyModelAccessSpec{PolicyID: testPolicyID1, RuleID: "bad", Mode: ModelAccessModeAllowlist, Models: []string{"m1"}},
		},
		{
			name: "invalid mode",
			spec: &KeyModelAccessSpec{PolicyID: testPolicyID1, RuleID: testRuleID1, Mode: "prefix", Models: []string{"m1"}},
		},
		{
			name: "more than 256 models",
			spec: &KeyModelAccessSpec{PolicyID: testPolicyID1, RuleID: testRuleID1, Mode: ModelAccessModeAllowlist, Models: tooManyModels},
		},
		{
			name: "empty model string",
			spec: &KeyModelAccessSpec{PolicyID: testPolicyID1, RuleID: testRuleID1, Mode: ModelAccessModeAllowlist, Models: []string{""}},
		},
		{
			name: "whitespace padded model",
			spec: &KeyModelAccessSpec{PolicyID: testPolicyID1, RuleID: testRuleID1, Mode: ModelAccessModeAllowlist, Models: []string{" gpt-6-astra"}},
		},
		{
			name: "control character in model",
			spec: &KeyModelAccessSpec{PolicyID: testPolicyID1, RuleID: testRuleID1, Mode: ModelAccessModeAllowlist, Models: []string{"gpt-6\nastra"}},
		},
		{
			name: "duplicate model entry",
			spec: &KeyModelAccessSpec{PolicyID: testPolicyID1, RuleID: testRuleID1, Mode: ModelAccessModeAllowlist, Models: []string{"gpt-6-astra", "gpt-6-astra"}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := NewPolicyStore(nil, WithPolicyClock(func() time.Time { return now }))
			if err := store.Apply(makeSnap(tc.spec)); err == nil {
				t.Fatalf("expected validation error for %s", tc.name)
			}
		})
	}
}

func TestCG06ProtocolModelExtractionReplayAndAllowDeny(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_000_000_000)
	allowKey := "sk-acl-allow"
	denyKey := "sk-acl-deny"
	emptyAllowKey := "sk-acl-empty-allow"
	allowReservedKey := "sk-acl-allow-reserved"

	store := NewPolicyStore(
		nil,
		WithPolicyClock(func() time.Time { return now }),
		WithPolicyFailClosedOnEmpty(true),
		WithPolicyFailClosedOnUnknown(true),
		WithReservedModelPrefixes([]string{"ch-a/", "ch-b/"}),
	)
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-acl",
		Revision:       3,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{
			{
				KeyID:     "key-allow",
				KeyDigest: HashAPIKey(allowKey),
				Lifecycle: KeyLifecycleActive,
				ModelAccess: &KeyModelAccessSpec{
					PolicyID:             testPolicyID1,
					PolicyRevision:       7,
					RuleID:               testRuleID1,
					Mode:                 ModelAccessModeAllowlist,
					Models:               []string{"gpt-6-astra", "claude-4-sonnet", "gemini-2.5-pro", "cpamp/explicit-in-list"},
					DenyReservedPrefixes: true,
				},
			},
			{
				KeyID:     "key-deny",
				KeyDigest: HashAPIKey(denyKey),
				Lifecycle: KeyLifecycleActive,
				ModelAccess: &KeyModelAccessSpec{
					PolicyID:             testPolicyID1,
					PolicyRevision:       8,
					RuleID:               testRuleID2,
					Mode:                 ModelAccessModeDenylist,
					Models:               []string{"blocked-model"},
					DenyReservedPrefixes: true,
				},
			},
			{
				KeyID:     "key-empty-allow",
				KeyDigest: HashAPIKey(emptyAllowKey),
				Lifecycle: KeyLifecycleActive,
				ModelAccess: &KeyModelAccessSpec{
					PolicyID:             testPolicyID1,
					PolicyRevision:       9,
					RuleID:               testRuleID3,
					Mode:                 ModelAccessModeAllowlist,
					Models:               []string{},
					DenyReservedPrefixes: true,
				},
			},
			{
				KeyID:     "key-allow-reserved",
				KeyDigest: HashAPIKey(allowReservedKey),
				Lifecycle: KeyLifecycleActive,
				ModelAccess: &KeyModelAccessSpec{
					PolicyID:             testPolicyID1,
					PolicyRevision:       10,
					RuleID:               testRuleID4,
					Mode:                 ModelAccessModeAllowlist,
					Models:               []string{"cpamp/internal-route"},
					DenyReservedPrefixes: false,
				},
			},
		},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	var upstreamHits atomic.Int32
	var lastUpstreamBody atomic.Value
	var lastUpstreamPath atomic.Value

	h, _ := newTestGatewayHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		lastUpstreamPath.Store(r.URL.Path)
		b, _ := io.ReadAll(r.Body)
		lastUpstreamBody.Store(string(b))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}), store)

	doReq := func(key, method, path, body string, extraHeaders map[string]string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		var bodyReader io.Reader
		if body != "" {
			bodyReader = strings.NewReader(body)
		}
		req := httptest.NewRequest(method, path, bodyReader)
		req.Header.Set("Authorization", "Bearer "+key)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		for k, v := range extraHeaders {
			req.Header.Set(k, v)
		}
		h.ServeHTTP(rec, req)
		return rec
	}

	// 1. OpenAI /v1/chat/completions allowed + exact verbatim body replay (with nested "model" ignored).
	chatBody := `{"messages":[{"role":"user","content":"hi","model":"blocked-nested"}],"model":"gpt-6-astra","temperature":0.5}`
	if rec := doReq(allowKey, http.MethodPost, "/v1/chat/completions", chatBody, nil); rec.Code != http.StatusOK {
		t.Fatalf("OpenAI chat allowed status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	if got := lastUpstreamBody.Load().(string); got != chatBody {
		t.Fatalf("replayed body mismatch: got %q, want %q", got, chatBody)
	}

	// 2. OpenAI /v1/responses allowed.
	respBody := `{"model":"gpt-6-astra","input":"hello"}`
	if rec := doReq(allowKey, http.MethodPost, "/v1/responses", respBody, nil); rec.Code != http.StatusOK {
		t.Fatalf("OpenAI responses allowed status = %d, want 200", rec.Code)
	}

	// 3. Anthropic /v1/messages & /v1/messages/count_tokens allowed.
	claudeBody := `{"model":"claude-4-sonnet","max_tokens":128,"messages":[{"role":"user","content":"hi"}]}`
	if rec := doReq(allowKey, http.MethodPost, "/v1/messages", claudeBody, nil); rec.Code != http.StatusOK {
		t.Fatalf("Anthropic messages allowed status = %d, want 200", rec.Code)
	}
	if got := lastUpstreamBody.Load().(string); got != claudeBody {
		t.Fatalf("Anthropic replayed body mismatch: got %q, want %q", got, claudeBody)
	}
	if rec := doReq(allowKey, http.MethodPost, "/v1/messages/count_tokens", claudeBody, nil); rec.Code != http.StatusOK {
		t.Fatalf("Anthropic count_tokens allowed status = %d, want 200", rec.Code)
	}

	// 4. Google Gemini /v1beta/models/<m>:generateContent & :streamGenerateContent & /v1/models/<m>:countTokens.
	for _, p := range []string{
		"/v1beta/models/gemini-2.5-pro:generateContent",
		"/v1beta/models/gemini-2.5-pro:streamGenerateContent?alt=sse",
		"/v1/models/gemini-2.5-pro:countTokens",
	} {
		if rec := doReq(allowKey, http.MethodPost, p, `{"contents":[]}`, nil); rec.Code != http.StatusOK {
			t.Fatalf("Gemini allowed path %s status = %d, want 200 (body=%s)", p, rec.Code, rec.Body.String())
		}
	}

	hitsBeforeDenials := upstreamHits.Load()

	// 5. Disallowed model on OpenAI, Anthropic, and Gemini returns 403 model_not_allowed with zero upstream call.
	for _, tc := range []struct {
		path, body, wantModel string
	}{
		{"/v1/chat/completions", `{"model":"gpt-other"}`, "gpt-other"},
		{"/v1/responses", `{"model":"o3-mini"}`, "o3-mini"},
		{"/v1/messages", `{"model":"claude-3-haiku"}`, "claude-3-haiku"},
		{"/v1beta/models/gemini-2.5-flash:generateContent", `{"contents":[]}`, "gemini-2.5-flash"},
		{"/v1/models/gemini-2.5-flash:generateContent", `{"contents":[]}`, "gemini-2.5-flash"},
	} {
		rec := doReq(allowKey, http.MethodPost, tc.path, tc.body, nil)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("disallowed %s status = %d, want 403", tc.path, rec.Code)
		}
		eb := decodeStage3PolicyError(t, rec.Body)
		if eb.Error.Code != "model_not_allowed" || eb.Error.RuleID != testRuleID1 || eb.Error.PolicyRevision != 7 || eb.Error.RequestedModel != tc.wantModel {
			t.Fatalf("disallowed %s payload = %+v, want model_not_allowed for %q", tc.path, eb.Error, tc.wantModel)
		}
	}

	// 6. Reserved prefixes (default cpamp/, case-insensitive CPAMP/, configured ch-a/ and ch-b/) -> 403 model_prefix_reserved.
	for _, tc := range []struct {
		key, path, body, wantModel string
	}{
		{allowKey, "/v1/chat/completions", `{"model":"cpamp/explicit-in-list"}`, "cpamp/explicit-in-list"},
		{denyKey, "/v1/chat/completions", `{"model":"CPAMP/gpt-6-astra"}`, "CPAMP/gpt-6-astra"},
		{denyKey, "/v1/messages", `{"model":"ch-a/claude-4-sonnet"}`, "ch-a/claude-4-sonnet"},
		{denyKey, "/v1/responses", `{"model":"ch-b/gpt-6-astra"}`, "ch-b/gpt-6-astra"},
		{denyKey, "/v1beta/models/cpamp/gemini-2.5-pro:generateContent", `{}`, "cpamp/gemini-2.5-pro"},
		{denyKey, "/v1beta/models/ch-a/gemini-2.5-pro:generateContent", `{}`, "ch-a/gemini-2.5-pro"},
	} {
		rec := doReq(tc.key, http.MethodPost, tc.path, tc.body, nil)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("reserved %s status = %d, want 403", tc.wantModel, rec.Code)
		}
		eb := decodeStage3PolicyError(t, rec.Body)
		if eb.Error.Code != "model_prefix_reserved" || eb.Error.RequestedModel != tc.wantModel {
			t.Fatalf("reserved %s payload = %+v, want model_prefix_reserved", tc.wantModel, eb.Error)
		}
	}

	// 7. Empty allowlist denies every model.
	if rec := doReq(emptyAllowKey, http.MethodPost, "/v1/chat/completions", `{"model":"gpt-6-astra"}`, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("empty allowlist status = %d, want 403", rec.Code)
	}

	// 8. Denylist blocks listed model and permits unlisted non-reserved models.
	if rec := doReq(denyKey, http.MethodPost, "/v1/chat/completions", `{"model":"blocked-model"}`, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("denylist blocked status = %d, want 403", rec.Code)
	}

	// 9. Missing/invalid/duplicate model field -> 400 model_required.
	for _, tc := range []struct {
		name, path, body string
	}{
		{"missing model key", "/v1/chat/completions", `{"messages":[]}`},
		{"empty model string", "/v1/chat/completions", `{"model":""}`},
		{"numeric model", "/v1/chat/completions", `{"model":123}`},
		{"duplicate top-level model", "/v1/chat/completions", `{"model":"gpt-6-astra","model":"blocked"}`},
		{"trailing JSON", "/v1/chat/completions", `{"model":"gpt-6-astra"}{"extra":1}`},
		{"malformed JSON", "/v1/chat/completions", `{not-json`},
		{"empty body", "/v1/chat/completions", ``},
		{"Gemini empty model", "/v1beta/models/:generateContent", `{}`},
	} {
		rec := doReq(allowKey, http.MethodPost, tc.path, tc.body, nil)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s status = %d, want 400 (body=%s)", tc.name, rec.Code, rec.Body.String())
		}
		eb := decodeStage3PolicyError(t, rec.Body)
		if eb.Error.Code != "model_required" {
			t.Fatalf("%s error code = %q, want model_required", tc.name, eb.Error.Code)
		}
	}

	// 10. WebSocket, unknown paths, compressed JSON, multipart, path traversal -> fail-closed 403 model_acl_protocol_unsupported.
	for _, tc := range []struct {
		name, method, path, body string
		headers                  map[string]string
	}{
		{"WebSocket upgrade", http.MethodGet, "/v1/responses", "", map[string]string{"Connection": "Upgrade", "Upgrade": "websocket"}},
		{"unknown POST path", http.MethodPost, "/v1/unknown-inference", `{"model":"gpt-6-astra"}`, nil},
		{"multipart audio transcriptions", http.MethodPost, "/v1/audio/transcriptions", `form-data`, map[string]string{"Content-Type": "multipart/form-data; boundary=x"}},
		{"compressed JSON body", http.MethodPost, "/v1/chat/completions", `{"model":"gpt-6-astra"}`, map[string]string{"Content-Encoding": "gzip"}},
		{"Gemini missing action", http.MethodPost, "/v1beta/models/gemini-2.5-pro", `{}`, nil},
		{"path traversal", http.MethodPost, "/v1beta/models/a/../gemini-2.5-pro:generateContent", `{}`, nil},
		{"unknown GET path", http.MethodGet, "/v1/files", "", nil},
	} {
		rec := doReq(allowKey, tc.method, tc.path, tc.body, tc.headers)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s status = %d, want 403 (body=%s)", tc.name, rec.Code, rec.Body.String())
		}
		eb := decodeStage3PolicyError(t, rec.Body)
		if eb.Error.Code != "model_acl_protocol_unsupported" {
			t.Fatalf("%s error code = %q, want model_acl_protocol_unsupported", tc.name, eb.Error.Code)
		}
	}

	// Verify ZERO upstream calls happened during ALL denial cases above!
	if got := upstreamHits.Load(); got != hitsBeforeDenials {
		t.Fatalf("denied requests reached upstream: hits went from %d to %d", hitsBeforeDenials, got)
	}
	if diag := store.Diagnostics(); diag.RejectedModelACL == 0 {
		t.Fatalf("expected RejectedModelACL > 0, got %+v", diag)
	}

	// 11. Denylist permits unlisted non-reserved model, and denyReservedPrefixes=false permits cpamp/ when allowlisted.
	if rec := doReq(denyKey, http.MethodPost, "/v1/chat/completions", `{"model":"any-other-model"}`, nil); rec.Code != http.StatusOK {
		t.Fatalf("denylist permitted model status = %d, want 200", rec.Code)
	}
	if rec := doReq(allowReservedKey, http.MethodPost, "/v1/chat/completions", `{"model":"cpamp/internal-route"}`, nil); rec.Code != http.StatusOK {
		t.Fatalf("denyReservedPrefixes=false status = %d, want 200", rec.Code)
	}
}

func TestCG06ModelListResponseFilteringAndMalformedFailClosed502(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_000_000_000)
	aclKey := "sk-list-acl"
	emptyACLKey := "sk-list-empty"
	plainKey := "sk-list-plain"

	store := NewPolicyStore(
		nil,
		WithPolicyClock(func() time.Time { return now }),
		WithPolicyFailClosedOnUnknown(true),
		WithReservedModelPrefixes([]string{"ch-a/"}),
	)
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-list",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{
			{
				KeyID:     "key-list-acl",
				KeyDigest: HashAPIKey(aclKey),
				Lifecycle: KeyLifecycleActive,
				ModelAccess: &KeyModelAccessSpec{
					PolicyID:             testPolicyID1,
					PolicyRevision:       1,
					RuleID:               testRuleID1,
					Mode:                 ModelAccessModeAllowlist,
					Models:               []string{"gpt-6-astra", "gemini-2.5-pro", "cpamp/should-hide", "ch-a/should-hide"},
					DenyReservedPrefixes: true,
				},
			},
			{
				KeyID:     "key-list-empty",
				KeyDigest: HashAPIKey(emptyACLKey),
				Lifecycle: KeyLifecycleActive,
				ModelAccess: &KeyModelAccessSpec{
					PolicyID:             testPolicyID1,
					PolicyRevision:       1,
					RuleID:               testRuleID2,
					Mode:                 ModelAccessModeAllowlist,
					Models:               []string{},
					DenyReservedPrefixes: true,
				},
			},
			{
				KeyID:     "key-list-plain",
				KeyDigest: HashAPIKey(plainKey),
				Lifecycle: KeyLifecycleActive,
			},
		},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	var mode atomic.Value
	mode.Store("normal")
	var observedAcceptEncoding atomic.Value

	h, _ := newTestGatewayHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		observedAcceptEncoding.Store(r.Header.Get("Accept-Encoding"))
		switch mode.Load().(string) {
		case "malformed":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"secret-leak"`))
			return
		case "missing-array":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"object":"list","unexpected":["secret-leak"]}`))
			return
		case "unknown-encoding":
			w.Header().Set("Content-Encoding", "br")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`secret-compressed-models`))
			return
		case "gzip-fallback":
			var buf bytes.Buffer
			gz := gzip.NewWriter(&buf)
			_, _ = gz.Write([]byte(`{"object":"list","data":[{"id":"gpt-6-astra"},{"id":"forbidden"}]}`))
			_ = gz.Close()
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(buf.Bytes())
			return
		case "upstream-503":
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"down"}`))
			return
		}

		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("ETag", `"upstream-etag"`)
		if r.URL.Path == "/v1beta/models" {
			_, _ = w.Write([]byte(`{"models":[{"name":"models/gemini-2.5-pro","displayName":"Pro"},{"name":"models/gemini-2.5-flash","displayName":"Flash"},{"name":"models/cpamp/should-hide"},{"name":"models/ch-a/should-hide"}],"nextPageToken":"tok"}`))
			return
		}
		_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"gpt-6-astra","owned_by":"openai"},{"id":"claude-4-sonnet","owned_by":"anthropic"},{"id":"cpamp/should-hide"},{"id":"ch-a/should-hide"}]}`))
	}), store)

	// 1. OpenAI GET /v1/models: strips Accept-Encoding before forwarding, filters data, updates Content-Length, clears ETag/Content-Encoding.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Header.Set("Authorization", "Bearer "+aclKey)
	req.Header.Set("Accept-Encoding", "br, zstd, gzip")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/models status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	if ae := observedAcceptEncoding.Load().(string); ae != "" {
		t.Fatalf("upstream received Accept-Encoding = %q, want empty", ae)
	}
	if ce := rec.Header().Get("Content-Encoding"); ce != "" {
		t.Fatalf("filtered response still has Content-Encoding = %q", ce)
	}
	if cl := rec.Header().Get("Content-Length"); cl != strconv.Itoa(rec.Body.Len()) {
		t.Fatalf("Content-Length = %q, want %d", cl, rec.Body.Len())
	}
	var openAIResp struct {
		Object string `json:"object"`
		Data   []struct {
			ID      string `json:"id"`
			OwnedBy string `json:"owned_by"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &openAIResp); err != nil {
		t.Fatalf("unmarshal filtered OpenAI list: %v", err)
	}
	if openAIResp.Object != "list" || len(openAIResp.Data) != 1 || openAIResp.Data[0].ID != "gpt-6-astra" || openAIResp.Data[0].OwnedBy != "openai" {
		t.Fatalf("unexpected filtered OpenAI model list: %+v", openAIResp)
	}

	// 2. Empty allowlist yields empty JSON array [] (never null).
	recEmpty := httptest.NewRecorder()
	reqEmpty := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	reqEmpty.Header.Set("Authorization", "Bearer "+emptyACLKey)
	h.ServeHTTP(recEmpty, reqEmpty)
	if recEmpty.Code != http.StatusOK || !strings.Contains(recEmpty.Body.String(), `"data":[]`) {
		t.Fatalf("empty allowlist /v1/models = %d %s, want 200 with \"data\":[]", recEmpty.Code, recEmpty.Body.String())
	}

	// 3. Gemini GET /v1beta/models: filters models[].name stripping "models/".
	recGem := httptest.NewRecorder()
	reqGem := httptest.NewRequest(http.MethodGet, "/v1beta/models", nil)
	reqGem.Header.Set("Authorization", "Bearer "+aclKey)
	h.ServeHTTP(recGem, reqGem)
	if recGem.Code != http.StatusOK {
		t.Fatalf("GET /v1beta/models status = %d, want 200 (body=%s)", recGem.Code, recGem.Body.String())
	}
	var gemResp struct {
		NextPageToken string `json:"nextPageToken"`
		Models        []struct {
			Name        string `json:"name"`
			DisplayName string `json:"displayName"`
		} `json:"models"`
	}
	if err := json.Unmarshal(recGem.Body.Bytes(), &gemResp); err != nil {
		t.Fatalf("unmarshal filtered Gemini list: %v", err)
	}
	if gemResp.NextPageToken != "tok" || len(gemResp.Models) != 1 || gemResp.Models[0].Name != "models/gemini-2.5-pro" || gemResp.Models[0].DisplayName != "Pro" {
		t.Fatalf("unexpected filtered Gemini model list: %+v", gemResp)
	}

	// 4. Plain key (no modelAccess) passes through unmodified.
	recPlain := httptest.NewRecorder()
	reqPlain := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	reqPlain.Header.Set("Authorization", "Bearer "+plainKey)
	h.ServeHTTP(recPlain, reqPlain)
	if recPlain.Code != http.StatusOK || !strings.Contains(recPlain.Body.String(), "claude-4-sonnet") {
		t.Fatalf("plain key /v1/models unexpectedly filtered: %d %s", recPlain.Code, recPlain.Body.String())
	}

	// 5. Upstream gzip fallback is safely decoded, filtered, and returned uncompressed without Content-Encoding.
	mode.Store("gzip-fallback")
	recGzip := httptest.NewRecorder()
	reqGzip := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	reqGzip.Header.Set("Authorization", "Bearer "+aclKey)
	h.ServeHTTP(recGzip, reqGzip)
	if recGzip.Code != http.StatusOK || recGzip.Header().Get("Content-Encoding") != "" || strings.Contains(recGzip.Body.String(), "forbidden") || !strings.Contains(recGzip.Body.String(), "gpt-6-astra") {
		t.Fatalf("gzip fallback failed: status=%d ce=%q body=%s", recGzip.Code, recGzip.Header().Get("Content-Encoding"), recGzip.Body.String())
	}

	// 6. Malformed JSON, unexpected schema, or unsupported encoding on 200 OK -> fail-closed 502 with ZERO model leakage!
	for _, m := range []string{"malformed", "missing-array", "unknown-encoding"} {
		mode.Store(m)
		for _, path := range []string{"/v1/models", "/v1beta/models"} {
			recBad := httptest.NewRecorder()
			reqBad := httptest.NewRequest(http.MethodGet, path, nil)
			reqBad.Header.Set("Authorization", "Bearer "+aclKey)
			h.ServeHTTP(recBad, reqBad)
			if recBad.Code != http.StatusBadGateway {
				t.Fatalf("mode=%s path=%s status = %d, want 502 (body=%s)", m, path, recBad.Code, recBad.Body.String())
			}
			if strings.Contains(recBad.Body.String(), "secret") {
				t.Fatalf("mode=%s path=%s leaked unfiltered upstream body: %s", m, path, recBad.Body.String())
			}
		}
	}

	// 7. Non-200 upstream error passes through without filtering failure.
	mode.Store("upstream-503")
	rec503 := httptest.NewRecorder()
	req503 := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req503.Header.Set("Authorization", "Bearer "+aclKey)
	h.ServeHTTP(rec503, req503)
	if rec503.Code != http.StatusServiceUnavailable {
		t.Fatalf("upstream 503 passthrough got %d, want 503", rec503.Code)
	}
}

func TestCG06Preserves413BodyLimitPrecedenceAndDoesNotBurnQuotaOnACLDenial(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_000_000_000)
	secret := "sk-acl-413-quota"
	var upstreamHits atomic.Int32

	store := NewPolicyStore(nil, WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-413",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{{
			KeyID:     "key-413",
			KeyDigest: HashAPIKey(secret),
			Lifecycle: KeyLifecycleActive,
			Traffic: &KeyTrafficLimits{
				PolicyID:            testPolicyID1,
				PolicyRevision:      2,
				MaxRequestBodyBytes: 64,
				BodySizeRuleID:      testRuleID4,
			},
			RequestQuota: &KeyRequestQuotaSpec{
				PolicyID:       testPolicyID1,
				PolicyRevision: 2,
				Rules: []KeyRequestQuotaRule{{
					RuleID:      testRuleID2,
					Enforcement: QuotaEnforcementHard,
					Durability:  QuotaDurabilityRuntimeLocal,
					Limit:       1,
					Window:      QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 60_000, AnchorMs: 1_700_000_000_000},
				}},
			},
			ModelAccess: &KeyModelAccessSpec{
				PolicyID:             testPolicyID1,
				PolicyRevision:       2,
				RuleID:               testRuleID1,
				Mode:                 ModelAccessModeAllowlist,
				Models:               []string{"gpt-6-astra"},
				DenyReservedPrefixes: true,
			},
		}},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	h, _ := newTestGatewayHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}), store)

	// 1. Oversized known Content-Length with disallowed model MUST return 413 (not 403) and not increment RejectedModelACL.
	oversized := `{"model":"forbidden","padding":"` + strings.Repeat("a", 128) + `"}`
	recKnown := httptest.NewRecorder()
	reqKnown := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(oversized))
	reqKnown.Header.Set("Authorization", "Bearer "+secret)
	h.ServeHTTP(recKnown, reqKnown)
	if recKnown.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("known Content-Length oversized status = %d, want 413 (body=%s)", recKnown.Code, recKnown.Body.String())
	}

	// 2. Oversized chunked body (ContentLength == -1) MUST also return 413 (not 400/403).
	recChunked := httptest.NewRecorder()
	reqChunked := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", io.NopCloser(strings.NewReader(oversized)))
	reqChunked.ContentLength = -1
	reqChunked.Header.Set("Authorization", "Bearer "+secret)
	h.ServeHTTP(recChunked, reqChunked)
	if recChunked.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("chunked oversized status = %d, want 413 (body=%s)", recChunked.Code, recChunked.Body.String())
	}
	if diag := store.Diagnostics(); diag.RejectedBodyTooLarge != 2 || diag.RejectedModelACL != 0 || diag.RejectedQuota != 0 {
		t.Fatalf("expected 413 precedence diagnostics, got %+v", diag)
	}

	// 3. Disallowed model rejections (5 times) must NOT burn the 1-request hard quota.
	for range 5 {
		recDeny := httptest.NewRecorder()
		reqDeny := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"blocked"}`))
		reqDeny.Header.Set("Authorization", "Bearer "+secret)
		h.ServeHTTP(recDeny, reqDeny)
		if recDeny.Code != http.StatusForbidden {
			t.Fatalf("disallowed model status = %d, want 403", recDeny.Code)
		}
	}

	// 4. Allowed model within bodyLimit succeeds (proving quota was untouched by 413s and 403s!).
	recAllow := httptest.NewRecorder()
	reqAllow := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-6-astra"}`))
	reqAllow.Header.Set("Authorization", "Bearer "+secret)
	h.ServeHTTP(recAllow, reqAllow)
	if recAllow.Code != http.StatusOK {
		t.Fatalf("first allowed request status = %d, want 200 (body=%s)", recAllow.Code, recAllow.Body.String())
	}

	// 5. Second allowed model hits the 1-request hard quota!
	recQuota := httptest.NewRecorder()
	reqQuota := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-6-astra"}`))
	reqQuota.Header.Set("Authorization", "Bearer "+secret)
	h.ServeHTTP(recQuota, reqQuota)
	if recQuota.Code != http.StatusTooManyRequests {
		t.Fatalf("second allowed request status = %d, want 429", recQuota.Code)
	}
	if upstreamHits.Load() != 1 {
		t.Fatalf("upstreamHits = %d, want 1", upstreamHits.Load())
	}
}

type trackingReadCloser struct {
	r         io.Reader
	readCalls *atomic.Int64
}

func (t *trackingReadCloser) Read(p []byte) (int, error) {
	t.readCalls.Add(1)
	return t.r.Read(p)
}

func (t *trackingReadCloser) Close() error {
	return nil
}

func TestModelAccessCPAUpstreamCanonicalizationInvariants(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_000_200_000)

	t.Run("case-folded duplicate model entry rejected on Apply", func(t *testing.T) {
		store := NewPolicyStore(nil, WithPolicyClock(func() time.Time { return now }))
		err := store.Apply(PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-canon-val",
			Revision:       1,
			RestoreEpoch:   1,
			GeneratedAtMs:  now.UnixMilli(),
			ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
			Keys: []PolicyKeyEntry{{
				KeyID:     "key-dup",
				KeyDigest: HashAPIKey("sk-dup"),
				Lifecycle: KeyLifecycleActive,
				ModelAccess: &KeyModelAccessSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					RuleID:         testRuleID1,
					Mode:           ModelAccessModeAllowlist,
					Models:         []string{"GPT-6-Astra", "gpt-6-astra"},
				},
			}},
		})
		if err == nil || !strings.Contains(err.Error(), "duplicate model") {
			t.Fatalf("Apply error = %v, want case-folded duplicate model rejection", err)
		}
	})

	allowKey := "sk-canon-allow"
	allowAutoKey := "sk-canon-allow-auto"
	denyKey := "sk-canon-deny"

	var upstreamHits atomic.Int64
	gatewayFn := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/models" {
			mode := r.Header.Get("X-Test-Catalog")
			w.Header().Set("Content-Type", "application/json")
			if mode == "empty-after-filter" {
				_, _ = io.WriteString(w, `{
					"data":[
						{"id":"claude-fable-5-dd-ledom-dekcolb","type":"model"},
						{"id":"claude-fable-5-dd-lanretni/pmapc","type":"model"},
						{"id":"auto","type":"model"}
					],
					"has_more":false,
					"first_id":"claude-fable-5-dd-ledom-dekcolb",
					"last_id":"auto"
				}`)
				return
			}
			_, _ = io.WriteString(w, `{
				"data":[
					{"id":"claude-fable-5-dd-ledom-dekcolb","type":"model"},
					{"id":"claude-4-sonnet","type":"model"},
					{"id":"claude-fable-5-dd-artsa-6-tpg","type":"model"},
					{"id":"claude-fable-5-dd-lanretni/pmapc","type":"model"},
					{"id":"claude-fable-5-dd-otua","type":"model"}
				],
				"has_more":false,
				"first_id":"claude-fable-5-dd-ledom-dekcolb",
				"last_id":"claude-fable-5-dd-otua"
			}`)
			return
		}
		upstreamHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	})
	store := NewPolicyStore(
		nil,
		WithPolicyClock(func() time.Time { return now }),
		WithPolicyFailClosedOnUnknown(true),
		WithReservedModelPrefixes([]string{"ch-a/"}),
	)
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-canon",
		Revision:       3,
		RestoreEpoch:   1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{
			{
				KeyID:     "key-allow",
				KeyDigest: HashAPIKey(allowKey),
				Lifecycle: KeyLifecycleActive,
				ModelAccess: &KeyModelAccessSpec{
					PolicyID:             testPolicyID1,
					PolicyRevision:       1,
					RuleID:               testRuleID1,
					Mode:                 ModelAccessModeAllowlist,
					Models:               []string{"GPT-6-Astra", "Claude-4-Sonnet", "Gemini-2.5-Pro", "GPT-Image-1.5", "Grok-Imagine-Image", "Grok-TTS"},
					DenyReservedPrefixes: true,
				},
			},
			{
				KeyID:     "key-allow-auto",
				KeyDigest: HashAPIKey(allowAutoKey),
				Lifecycle: KeyLifecycleActive,
				ModelAccess: &KeyModelAccessSpec{
					PolicyID:             testPolicyID1,
					PolicyRevision:       1,
					RuleID:               testRuleID1,
					Mode:                 ModelAccessModeAllowlist,
					Models:               []string{"auto", "gpt-6-astra"},
					DenyReservedPrefixes: true,
				},
			},
			{
				KeyID:     "key-deny",
				KeyDigest: HashAPIKey(denyKey),
				Lifecycle: KeyLifecycleActive,
				ModelAccess: &KeyModelAccessSpec{
					PolicyID:             testPolicyID2,
					PolicyRevision:       2,
					RuleID:               testRuleID2,
					Mode:                 ModelAccessModeDenylist,
					Models:               []string{"Blocked-Model", "GPT-Image-1.5", "Grok-Imagine-Image", "Grok-TTS"},
					DenyReservedPrefixes: true,
				},
			},
		},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	h, _ := newTestGatewayHandler(t, gatewayFn, store)

	callReq := func(secret, method, path, body string, extraHeaders map[string]string) *httptest.ResponseRecorder {
		var rdr io.Reader
		if body != "" {
			rdr = strings.NewReader(body)
		}
		req := httptest.NewRequest(method, path, rdr)
		req.Header.Set("Authorization", "Bearer "+secret)
		for k, v := range extraHeaders {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// 1. Case-folding, thinking suffixes, and Claude cloaked IDs admitted when base is allowlisted.
	allowedCases := []struct {
		secret string
		method string
		path   string
		body   string
	}{
		{allowKey, http.MethodPost, "/v1/chat/completions", `{"model":"gpt-6-astra"}`},
		{allowKey, http.MethodPost, "/v1/chat/completions", `{"model":"GPT-6-ASTRA(high)"}`},
		{allowKey, http.MethodPost, "/v1/chat/completions", `{"model":"gpt-6-astra (16384)"}`},
		{allowKey, http.MethodPost, "/v1/messages", `{"model":"claude-fable-5-dd-artsa-6-tpg"}`},
		{allowKey, http.MethodPost, "/v1/messages", `{"model":"CLAUDE-FABLE-5-DD-artsa-6-tpg(high)"}`},
		{allowKey, http.MethodPost, "/v1/messages", `{"model":"claude-fable-5-dd-)hgih(artsa-6-tpg"}`},
		{allowKey, http.MethodGet, "/v1/models/claude-fable-5-dd-artsa-6-tpg", ""},
		{allowKey, http.MethodGet, "/v1beta/models/models/gemini-2.5-pro", ""},
		{allowKey, http.MethodPost, "/v1beta/models/models/gemini-2.5-pro:generateContent", `{"contents":[]}`},
		{allowKey, http.MethodPost, "/v1/images/generations", `{"model":"gpt-image-1.5"}`},
		{allowKey, http.MethodPost, "/v1/images/generations", `{"model":"GPT-IMAGE-1.5"}`},
		{allowKey, http.MethodPost, "/v1/images/generations", `{"model":"gpt-image-1.5(high)"}`},
		{allowKey, http.MethodPost, "/v1/images/generations", `{"model":"grok-imagine-image"}`},
		{allowKey, http.MethodPost, "/v1/audio/speech", `{"model":"tts-1"}`},
		{allowKey, http.MethodPost, "/v1/audio/speech", `{"model":"tts-1-hd"}`},
		{allowKey, http.MethodPost, "/v1/audio/speech", `{"model":"gpt-4o-mini-tts"}`},
		{allowKey, http.MethodPost, "/v1/audio/speech", `{"model":"xai/grok-tts"}`},
		{allowKey, http.MethodPost, "/v1/tts", `{"model":"x-ai/grok-tts"}`},
		{allowKey, http.MethodPost, "/v1/tts", `{"model":"grok/grok-tts"}`},
	}
	for _, tc := range allowedCases {
		rec := callReq(tc.secret, tc.method, tc.path, tc.body, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 for %s %s body=%s, got %d (%s)", tc.method, tc.path, tc.body, rec.Code, rec.Body.String())
		}
	}
	hitsAfterAllowed := upstreamHits.Load()
	if hitsAfterAllowed != int64(len(allowedCases)) {
		t.Fatalf("upstreamHits = %d, want %d", hitsAfterAllowed, len(allowedCases))
	}

	// 2. Denied variants: thinking suffixes, cloaked IDs, "auto", redundant Gemini models/, images & speech aliases.
	deniedCases := []struct {
		name     string
		secret   string
		method   string
		path     string
		body     string
		wantCode int
		wantErr  string
	}{
		{"denylist exact case-folded", denyKey, http.MethodPost, "/v1/chat/completions", `{"model":"blocked-model"}`, http.StatusForbidden, "model_not_allowed"},
		{"denylist thinking suffix", denyKey, http.MethodPost, "/v1/chat/completions", `{"model":"BLOCKED-MODEL (16384)"}`, http.StatusForbidden, "model_not_allowed"},
		{"empty base thinking suffix allowlist", allowKey, http.MethodPost, "/v1/chat/completions", `{"model":"(high)"}`, http.StatusForbidden, "model_not_allowed"},
		{"empty base thinking suffix denylist", denyKey, http.MethodPost, "/v1/chat/completions", `{"model":"(high)"}`, http.StatusForbidden, "model_not_allowed"},
		{"chained thinking suffixes denylist", denyKey, http.MethodPost, "/v1/chat/completions", `{"model":"blocked-model(a)(b)"}`, http.StatusForbidden, "model_not_allowed"},
		{"cloaked denied model on messages", denyKey, http.MethodPost, "/v1/messages", `{"model":"claude-fable-5-dd-ledom-dekcolb"}`, http.StatusForbidden, "model_not_allowed"},
		{"cloaked inner-suffixed denied model", denyKey, http.MethodPost, "/v1/messages", `{"model":"claude-fable-5-dd-)hgih(ledom-dekcolb"}`, http.StatusForbidden, "model_not_allowed"},
		{"cloaked non-allowlisted model", allowKey, http.MethodPost, "/v1/messages", `{"model":"claude-fable-5-dd-ledom-rehtona"}`, http.StatusForbidden, "model_not_allowed"},
		{"cloaked empty tail", denyKey, http.MethodPost, "/v1/messages", `{"model":"claude-fable-5-dd-"}`, http.StatusForbidden, "model_not_allowed"},
		{"cloaked reserved prefix", allowKey, http.MethodPost, "/v1/messages", `{"model":"claude-fable-5-dd-lanretni/pmapc"}`, http.StatusForbidden, "model_prefix_reserved"},
		{"cloaked custom reserved prefix", denyKey, http.MethodGet, "/v1/models/CLAUDE-FABLE-5-DD-1v/a-hc", "", http.StatusForbidden, "model_prefix_reserved"},
		{"auto rejected under allowlist even when listed", allowAutoKey, http.MethodPost, "/v1/chat/completions", `{"model":"auto"}`, http.StatusForbidden, "model_not_allowed"},
		{"AUTO rejected under denylist", denyKey, http.MethodPost, "/v1/chat/completions", `{"model":"AUTO"}`, http.StatusForbidden, "model_not_allowed"},
		{"auto with thinking suffix rejected", denyKey, http.MethodPost, "/v1/chat/completions", `{"model":"auto(high)"}`, http.StatusForbidden, "model_not_allowed"},
		{"cloaked auto rejected", allowAutoKey, http.MethodPost, "/v1/messages", `{"model":"claude-fable-5-dd-otua"}`, http.StatusForbidden, "model_not_allowed"},
		{"gemini GET redundant models/ reserved prefix", denyKey, http.MethodGet, "/v1beta/models/models/cpamp/internal", "", http.StatusForbidden, "model_prefix_reserved"},
		{"gemini POST redundant models/ reserved prefix", allowKey, http.MethodPost, "/v1beta/models/MODELS/ch-a/gemini-2.5-pro:generateContent", `{"contents":[]}`, http.StatusForbidden, "model_prefix_reserved"},
		{"gemini POST redundant models/ denylist", denyKey, http.MethodPost, "/v1beta/models/models/blocked-model:generateContent", `{"contents":[]}`, http.StatusForbidden, "model_not_allowed"},
		{"images prefix alias denylist gpt-image-1.5", denyKey, http.MethodPost, "/v1/images/generations", `{"model":"openai/gpt-image-1.5"}`, http.StatusForbidden, "model_not_allowed"},
		{"images prefix alias denylist grok-imagine-image", denyKey, http.MethodPost, "/v1/images/generations", `{"model":"xai/grok-imagine-image"}`, http.StatusForbidden, "model_not_allowed"},
		{"images allowlist rejects prefixed openai/gpt-image-1.5", allowKey, http.MethodPost, "/v1/images/generations", `{"model":"openai/gpt-image-1.5"}`, http.StatusForbidden, "model_not_allowed"},
		{"images allowlist rejects prefixed vip/gpt-image-1.5", allowKey, http.MethodPost, "/v1/images/generations", `{"model":"vip/gpt-image-1.5"}`, http.StatusForbidden, "model_not_allowed"},
		{"images allowlist rejects prefixed xai/grok-imagine-image", allowKey, http.MethodPost, "/v1/images/generations", `{"model":"xai/grok-imagine-image"}`, http.StatusForbidden, "model_not_allowed"},
		{"images reserved prefix denied even when base allowlisted", allowKey, http.MethodPost, "/v1/images/generations", `{"model":"cpamp/gpt-image-1.5"}`, http.StatusForbidden, "model_prefix_reserved"},
		{"speech tts-1 alias denied when grok-tts on denylist", denyKey, http.MethodPost, "/v1/audio/speech", `{"model":"tts-1"}`, http.StatusForbidden, "model_not_allowed"},
		{"speech tts-1-hd alias denied when grok-tts on denylist", denyKey, http.MethodPost, "/v1/audio/speech", `{"model":"tts-1-hd"}`, http.StatusForbidden, "model_not_allowed"},
		{"speech gpt-4o-mini-tts alias denied when grok-tts on denylist", denyKey, http.MethodPost, "/v1/tts", `{"model":"gpt-4o-mini-tts"}`, http.StatusForbidden, "model_not_allowed"},
		{"speech xai/grok-tts alias denied when grok-tts on denylist", denyKey, http.MethodPost, "/v1/tts", `{"model":"xai/grok-tts"}`, http.StatusForbidden, "model_not_allowed"},
		{"speech x-ai/grok-tts alias denied when grok-tts on denylist", denyKey, http.MethodPost, "/v1/audio/speech", `{"model":"x-ai/grok-tts"}`, http.StatusForbidden, "model_not_allowed"},
		{"speech grok/grok-tts alias denied when grok-tts on denylist", denyKey, http.MethodPost, "/v1/audio/speech", `{"model":"grok/grok-tts"}`, http.StatusForbidden, "model_not_allowed"},
		{"speech reserved prefix denied even when grok-tts allowlisted", allowKey, http.MethodPost, "/v1/audio/speech", `{"model":"cpamp/tts-1"}`, http.StatusForbidden, "model_prefix_reserved"},
		{"speech non-allowlisted key denied on tts-1", allowAutoKey, http.MethodPost, "/v1/audio/speech", `{"model":"tts-1"}`, http.StatusForbidden, "model_not_allowed"},
		{"case-folded Model key alone rejected", allowKey, http.MethodPost, "/v1/chat/completions", `{"Model":"gpt-6-astra"}`, http.StatusBadRequest, "model_required"},
		{"case-folded Model sibling after model rejected", allowKey, http.MethodPost, "/v1/chat/completions", `{"model":"gpt-6-astra","Model":"blocked-model"}`, http.StatusBadRequest, "model_required"},
		{"case-folded MODEL sibling before model rejected", denyKey, http.MethodPost, "/v1/chat/completions", `{"MODEL":"blocked-model","model":"gpt-6-astra"}`, http.StatusBadRequest, "model_required"},
	}
	for _, tc := range deniedCases {
		rec := callReq(tc.secret, tc.method, tc.path, tc.body, nil)
		if rec.Code != tc.wantCode {
			t.Fatalf("%s: status = %d, want %d (body=%s)", tc.name, rec.Code, tc.wantCode, rec.Body.String())
		}
		eb := decodeStage3PolicyError(t, rec.Body)
		if eb.Error.Code != tc.wantErr {
			t.Fatalf("%s: error code = %q, want %q", tc.name, eb.Error.Code, tc.wantErr)
		}
	}
	if upstreamHits.Load() != hitsAfterAllowed {
		t.Fatalf("denied requests reached upstream: hits=%d, want %d", upstreamHits.Load(), hitsAfterAllowed)
	}

	// 3. GET /v1/models uncloaks Claude IDs and recomputes first_id / last_id.
	listRec := callReq(allowKey, http.MethodGet, "/v1/models", "", nil)
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET /v1/models status = %d, want 200 (%s)", listRec.Code, listRec.Body.String())
	}
	var claudeList struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
		FirstID string `json:"first_id"`
		LastID  string `json:"last_id"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &claudeList); err != nil {
		t.Fatalf("decode filtered Claude /v1/models: %v", err)
	}
	if len(claudeList.Data) != 2 ||
		claudeList.Data[0].ID != "claude-4-sonnet" ||
		claudeList.Data[1].ID != "claude-fable-5-dd-artsa-6-tpg" {
		t.Fatalf("filtered Claude /v1/models data = %+v, want [claude-4-sonnet, claude-fable-5-dd-artsa-6-tpg]", claudeList.Data)
	}
	if claudeList.FirstID != "claude-4-sonnet" || claudeList.LastID != "claude-fable-5-dd-artsa-6-tpg" {
		t.Fatalf("recomputed first_id=%q last_id=%q, want first_id=claude-4-sonnet last_id=claude-fable-5-dd-artsa-6-tpg", claudeList.FirstID, claudeList.LastID)
	}

	emptyListRec := callReq(allowKey, http.MethodGet, "/v1/models", "", map[string]string{"X-Test-Catalog": "empty-after-filter"})
	if emptyListRec.Code != http.StatusOK {
		t.Fatalf("GET /v1/models empty catalog status = %d, want 200 (%s)", emptyListRec.Code, emptyListRec.Body.String())
	}
	var emptyClaudeList struct {
		Data    []any  `json:"data"`
		FirstID string `json:"first_id"`
		LastID  string `json:"last_id"`
	}
	if err := json.Unmarshal(emptyListRec.Body.Bytes(), &emptyClaudeList); err != nil {
		t.Fatalf("decode empty filtered Claude /v1/models: %v", err)
	}
	if len(emptyClaudeList.Data) != 0 || emptyClaudeList.FirstID != "" || emptyClaudeList.LastID != "" {
		t.Fatalf("expected empty data and cleared first_id/last_id, got %+v", emptyClaudeList)
	}
}

func TestModelAccessImagePrefixIsolationAndSpeechAliases(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_000_250_000)
	bareImageAllowKey := "sk-img-bare-allow"
	prefixedImageAllowKey := "sk-img-prefix-allow"
	speechTTS1AllowKey := "sk-speech-tts1-allow"
	speechGrokAllowKey := "sk-speech-grok-allow"
	speechPrefixedAllowKey := "sk-speech-xai-grok-allow"
	denyBaseKey := "sk-img-speech-deny"

	var upstreamHits atomic.Int64
	gatewayFn := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{
				"data":[
					{"id":"gpt-image-1.5","type":"model"},
					{"id":"vip/gpt-image-1.5","type":"model"},
					{"id":"other/gpt-image-1.5","type":"model"},
					{"id":"grok-imagine-image-2.0","type":"model"},
					{"id":"vip-xai/grok-imagine-image-2.0","type":"model"}
				],
				"has_more":false,
				"first_id":"gpt-image-1.5",
				"last_id":"vip-xai/grok-imagine-image-2.0"
			}`)
			return
		}
		upstreamHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	})

	store := NewPolicyStore(
		nil,
		WithPolicyClock(func() time.Time { return now }),
		WithPolicyFailClosedOnUnknown(true),
	)
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-img-speech",
		Revision:       1,
		RestoreEpoch:   1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{
			{
				KeyID:     "key-bare-img",
				KeyDigest: HashAPIKey(bareImageAllowKey),
				Lifecycle: KeyLifecycleActive,
				ModelAccess: &KeyModelAccessSpec{
					PolicyID:             testPolicyID1,
					PolicyRevision:       1,
					RuleID:               testRuleID1,
					Mode:                 ModelAccessModeAllowlist,
					Models:               []string{"gpt-image-1.5", "grok-imagine-image-2.0"},
					DenyReservedPrefixes: true,
				},
			},
			{
				KeyID:     "key-prefix-img",
				KeyDigest: HashAPIKey(prefixedImageAllowKey),
				Lifecycle: KeyLifecycleActive,
				ModelAccess: &KeyModelAccessSpec{
					PolicyID:             testPolicyID1,
					PolicyRevision:       1,
					RuleID:               testRuleID2,
					Mode:                 ModelAccessModeAllowlist,
					Models:               []string{"vip/gpt-image-1.5"},
					DenyReservedPrefixes: true,
				},
			},
			{
				KeyID:     "key-speech-tts1",
				KeyDigest: HashAPIKey(speechTTS1AllowKey),
				Lifecycle: KeyLifecycleActive,
				ModelAccess: &KeyModelAccessSpec{
					PolicyID:             testPolicyID1,
					PolicyRevision:       1,
					RuleID:               testRuleID3,
					Mode:                 ModelAccessModeAllowlist,
					Models:               []string{"tts-1"},
					DenyReservedPrefixes: true,
				},
			},
			{
				KeyID:     "key-speech-grok",
				KeyDigest: HashAPIKey(speechGrokAllowKey),
				Lifecycle: KeyLifecycleActive,
				ModelAccess: &KeyModelAccessSpec{
					PolicyID:             testPolicyID1,
					PolicyRevision:       1,
					RuleID:               testRuleID4,
					Mode:                 ModelAccessModeAllowlist,
					Models:               []string{"grok-tts"},
					DenyReservedPrefixes: true,
				},
			},
			{
				KeyID:     "key-speech-xai-grok",
				KeyDigest: HashAPIKey(speechPrefixedAllowKey),
				Lifecycle: KeyLifecycleActive,
				ModelAccess: &KeyModelAccessSpec{
					PolicyID:             testPolicyID2,
					PolicyRevision:       1,
					RuleID:               testRuleID1,
					Mode:                 ModelAccessModeAllowlist,
					Models:               []string{"xai/grok-tts"},
					DenyReservedPrefixes: true,
				},
			},
			{
				KeyID:     "key-deny-base",
				KeyDigest: HashAPIKey(denyBaseKey),
				Lifecycle: KeyLifecycleActive,
				ModelAccess: &KeyModelAccessSpec{
					PolicyID:             testPolicyID2,
					PolicyRevision:       2,
					RuleID:               testRuleID2,
					Mode:                 ModelAccessModeDenylist,
					Models:               []string{"gpt-image-1.5", "grok-imagine-image-2.0", "grok-tts"},
					DenyReservedPrefixes: true,
				},
			},
		},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	h, _ := newTestGatewayHandler(t, gatewayFn, store)
	callReq := func(secret, method, path, body string) *httptest.ResponseRecorder {
		var rdr io.Reader
		if body != "" {
			rdr = strings.NewReader(body)
		}
		req := httptest.NewRequest(method, path, rdr)
		req.Header.Set("Authorization", "Bearer "+secret)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	allowedCases := []struct {
		name   string
		secret string
		path   string
		body   string
	}{
		{"bare gpt-image-1.5 exact", bareImageAllowKey, "/v1/images/generations", `{"model":"gpt-image-1.5"}`},
		{"bare gpt-image-1.5 case-folded", bareImageAllowKey, "/v1/images/generations", `{"model":"GPT-IMAGE-1.5"}`},
		{"bare gpt-image-1.5 thinking suffix", bareImageAllowKey, "/v1/images/generations", `{"model":"gpt-image-1.5(high)"}`},
		{"bare grok-imagine-image-2.0", bareImageAllowKey, "/v1/images/generations", `{"model":"grok-imagine-image-2.0"}`},
		{"explicit vip/gpt-image-1.5", prefixedImageAllowKey, "/v1/images/generations", `{"model":"vip/gpt-image-1.5"}`},
		{"explicit vip/gpt-image-1.5 case-folded+suffix", prefixedImageAllowKey, "/v1/images/generations", `{"model":"VIP/GPT-IMAGE-1.5(high)"}`},
		{"speech tts-1 allowlist admits tts-1 on /v1/audio/speech", speechTTS1AllowKey, "/v1/audio/speech", `{"model":"tts-1"}`},
		{"speech tts-1 allowlist admits case-folded TTS-1 on /v1/tts", speechTTS1AllowKey, "/v1/tts", `{"model":"TTS-1"}`},
		{"speech grok-tts allowlist admits tts-1", speechGrokAllowKey, "/v1/audio/speech", `{"model":"tts-1"}`},
		{"speech grok-tts allowlist admits xai/grok-tts", speechGrokAllowKey, "/v1/audio/speech", `{"model":"xai/grok-tts"}`},
		{"speech grok-tts allowlist admits grok-tts", speechGrokAllowKey, "/v1/tts", `{"model":"grok-tts"}`},
		{"speech xai/grok-tts allowlist admits xai/grok-tts", speechPrefixedAllowKey, "/v1/audio/speech", `{"model":"xai/grok-tts"}`},
		{"speech xai/grok-tts allowlist admits case-folded XAI/GROK-TTS", speechPrefixedAllowKey, "/v1/tts", `{"model":"XAI/GROK-TTS"}`},
		{"denylist allows unrelated prefixed image model", denyBaseKey, "/v1/images/generations", `{"model":"vip/unrelated-image"}`},
		{"denylist allows unrelated speech model", denyBaseKey, "/v1/audio/speech", `{"model":"other-tts"}`},
	}
	for _, tc := range allowedCases {
		rec := callReq(tc.secret, http.MethodPost, tc.path, tc.body)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status = %d, want 200 (%s)", tc.name, rec.Code, rec.Body.String())
		}
	}
	hitsAfterAllowed := upstreamHits.Load()
	if hitsAfterAllowed != int64(len(allowedCases)) {
		t.Fatalf("upstreamHits = %d, want %d", hitsAfterAllowed, len(allowedCases))
	}

	deniedCases := []struct {
		name    string
		secret  string
		path    string
		body    string
		wantErr string
	}{
		{"bare image allowlist rejects vip/gpt-image-1.5", bareImageAllowKey, "/v1/images/generations", `{"model":"vip/gpt-image-1.5"}`, "model_not_allowed"},
		{"bare image allowlist rejects openai/gpt-image-1.5", bareImageAllowKey, "/v1/images/generations", `{"model":"openai/gpt-image-1.5"}`, "model_not_allowed"},
		{"bare image allowlist rejects vip-xai/grok-imagine-image-2.0", bareImageAllowKey, "/v1/images/generations", `{"model":"vip-xai/grok-imagine-image-2.0"}`, "model_not_allowed"},
		{"prefixed image allowlist rejects other/gpt-image-1.5", prefixedImageAllowKey, "/v1/images/generations", `{"model":"other/gpt-image-1.5"}`, "model_not_allowed"},
		{"prefixed image allowlist rejects bare gpt-image-1.5", prefixedImageAllowKey, "/v1/images/generations", `{"model":"gpt-image-1.5"}`, "model_not_allowed"},
		{"tts-1 allowlist rejects tts-1-hd", speechTTS1AllowKey, "/v1/audio/speech", `{"model":"tts-1-hd"}`, "model_not_allowed"},
		{"tts-1 allowlist rejects grok-tts", speechTTS1AllowKey, "/v1/audio/speech", `{"model":"grok-tts"}`, "model_not_allowed"},
		{"grok-tts allowlist rejects unrelated prefix vip/grok-tts", speechGrokAllowKey, "/v1/audio/speech", `{"model":"vip/grok-tts"}`, "model_not_allowed"},
		{"xai/grok-tts allowlist rejects bare grok-tts", speechPrefixedAllowKey, "/v1/audio/speech", `{"model":"grok-tts"}`, "model_not_allowed"},
		{"xai/grok-tts allowlist rejects tts-1", speechPrefixedAllowKey, "/v1/audio/speech", `{"model":"tts-1"}`, "model_not_allowed"},
		{"denylist base gpt-image-1.5 rejects vip/gpt-image-1.5", denyBaseKey, "/v1/images/generations", `{"model":"vip/gpt-image-1.5"}`, "model_not_allowed"},
		{"denylist base grok-imagine-image-2.0 rejects vip-xai/grok-imagine-image-2.0", denyBaseKey, "/v1/images/generations", `{"model":"vip-xai/grok-imagine-image-2.0"}`, "model_not_allowed"},
		{"denylist base grok-tts rejects tts-1", denyBaseKey, "/v1/audio/speech", `{"model":"tts-1"}`, "model_not_allowed"},
		{"denylist base grok-tts rejects xai/grok-tts", denyBaseKey, "/v1/tts", `{"model":"xai/grok-tts"}`, "model_not_allowed"},
		{"reserved prefix still fails closed on images", bareImageAllowKey, "/v1/images/generations", `{"model":"cpamp/gpt-image-1.5"}`, "model_prefix_reserved"},
		{"reserved prefix still fails closed on speech", speechGrokAllowKey, "/v1/audio/speech", `{"model":"cpamp/tts-1"}`, "model_prefix_reserved"},
	}
	for _, tc := range deniedCases {
		rec := callReq(tc.secret, http.MethodPost, tc.path, tc.body)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s: status = %d, want 403 (body=%s)", tc.name, rec.Code, rec.Body.String())
		}
		eb := decodeStage3PolicyError(t, rec.Body)
		if eb.Error.Code != tc.wantErr {
			t.Fatalf("%s: error code = %q, want %q", tc.name, eb.Error.Code, tc.wantErr)
		}
	}
	if upstreamHits.Load() != hitsAfterAllowed {
		t.Fatalf("denied requests reached upstream: hits=%d, want %d", upstreamHits.Load(), hitsAfterAllowed)
	}

	// Verify GET /v1/models enforces exact same credential-prefix isolation as /v1/images/generations.
	checkList := func(secret string, wantIDs []string) {
		t.Helper()
		rec := callReq(secret, http.MethodGet, "/v1/models", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /v1/models status = %d, want 200 (%s)", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode /v1/models: %v", err)
		}
		gotIDs := make([]string, len(resp.Data))
		for i, item := range resp.Data {
			gotIDs[i] = item.ID
		}
		if fmt.Sprint(gotIDs) != fmt.Sprint(wantIDs) {
			t.Fatalf("GET /v1/models = %v, want %v", gotIDs, wantIDs)
		}
	}
	checkList(bareImageAllowKey, []string{"gpt-image-1.5", "grok-imagine-image-2.0"})
	checkList(prefixedImageAllowKey, []string{"vip/gpt-image-1.5"})
}

func TestModelAccessBodyLimitAlignmentAndAdmissionOrdering(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_000_300_000)
	largeLimitKey := "sk-large-body-acl"
	noLimitKey := "sk-no-body-limit-acl"
	concOrderKey := "sk-conc-order-acl"

	var receivedBodyLen atomic.Int64
	holdUpstream := make(chan struct{})
	inUpstream := make(chan struct{})

	gatewayFn := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Hold-Upstream") == "1" {
			close(inUpstream)
			<-holdUpstream
		}
		n, _ := io.Copy(io.Discard, r.Body)
		receivedBodyLen.Store(n)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	})
	store := NewPolicyStore(nil, WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-body-align",
		Revision:       1,
		RestoreEpoch:   1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{
			{
				KeyID:     "key-large-limit",
				KeyDigest: HashAPIKey(largeLimitKey),
				Lifecycle: KeyLifecycleActive,
				Traffic: &KeyTrafficLimits{
					PolicyID:            testPolicyID1,
					PolicyRevision:      3,
					MaxRequestBodyBytes: 20 << 20, // 20 MiB > 16 MiB default ACL pre-read limit
					BodySizeRuleID:      "body-rule-20m",
				},
				ModelAccess: &KeyModelAccessSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 3,
					RuleID:         testRuleID1,
					Mode:           ModelAccessModeAllowlist,
					Models:         []string{"gpt-6-astra"},
				},
				RequestQuota: &KeyRequestQuotaSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 3,
					Rules: []KeyRequestQuotaRule{{
						RuleID:      testRuleID2,
						Enforcement: QuotaEnforcementHard,
						Durability:  QuotaDurabilityRuntimeLocal,
						Limit:       2,
						Window:      QuotaWindowSpec{Kind: QuotaWindowKindRolling, DurationMs: 60_000},
					}},
				},
			},
			{
				KeyID:     "key-no-body-limit",
				KeyDigest: HashAPIKey(noLimitKey),
				Lifecycle: KeyLifecycleActive,
				ModelAccess: &KeyModelAccessSpec{
					PolicyID:       testPolicyID2,
					PolicyRevision: 4,
					RuleID:         testRuleID2,
					Mode:           ModelAccessModeAllowlist,
					Models:         []string{"gpt-6-astra"},
				},
			},
			{
				KeyID:     "key-conc-order",
				KeyDigest: HashAPIKey(concOrderKey),
				Lifecycle: KeyLifecycleActive,
				Traffic: &KeyTrafficLimits{
					PolicyID:          testPolicyID1,
					PolicyRevision:    5,
					MaxConcurrent:     1,
					ConcurrencyRuleID: "conc-rule-1",
				},
				ModelAccess: &KeyModelAccessSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 5,
					RuleID:         testRuleID1,
					Mode:           ModelAccessModeAllowlist,
					Models:         []string{"gpt-6-astra"},
				},
			},
		},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	h, _ := newTestGatewayHandler(t, gatewayFn, store)

	// 1. 17 MiB JSON request succeeds when bodyLimit is configured to 20 MiB (> 16 MiB).
	pad17M := strings.Repeat("a", 17<<20)
	body17M := `{"model":"gpt-6-astra","text":"` + pad17M + `"}`
	req17 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", io.NopCloser(strings.NewReader(body17M)))
	req17.ContentLength = -1 // unknown-length chunked transfer
	req17.Header.Set("Authorization", "Bearer "+largeLimitKey)
	rec17 := httptest.NewRecorder()
	h.ServeHTTP(rec17, req17)
	if rec17.Code != http.StatusOK {
		t.Fatalf("17 MiB body under 20 MiB limit status = %d, want 200 (%s)", rec17.Code, rec17.Body.String())
	}
	if receivedBodyLen.Load() != int64(len(body17M)) {
		t.Fatalf("upstream received %d bytes, want %d", receivedBodyLen.Load(), len(body17M))
	}

	// 2. 21 MiB unknown-length body under 20 MiB bodyLimit returns 413 with Connection: close,
	// records on RejectedBodyTooLarge (not RejectedModelACL), releases lease, and charges 0 quota.
	beforeDiag := store.Diagnostics()
	body21M := `{"model":"gpt-6-astra","text":"` + strings.Repeat("b", 21<<20) + `"}`
	req21 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", io.NopCloser(strings.NewReader(body21M)))
	req21.ContentLength = -1
	req21.Header.Set("Authorization", "Bearer "+largeLimitKey)
	rec21 := httptest.NewRecorder()
	h.ServeHTTP(rec21, req21)
	if rec21.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("21 MiB body status = %d, want 413", rec21.Code)
	}
	if gotConn := rec21.Header().Get("Connection"); gotConn != "close" {
		t.Fatalf("unknown-length 413 Connection header = %q, want close", gotConn)
	}
	eb21 := decodeStage3PolicyError(t, rec21.Body)
	if eb21.Error.RuleID != "body-rule-20m" || eb21.Error.PolicyRevision != 3 {
		t.Fatalf("21 MiB 413 error = %+v, want ruleId=body-rule-20m policyRevision=3", eb21.Error)
	}
	after21Diag := store.Diagnostics()
	if after21Diag.RejectedBodyTooLarge != beforeDiag.RejectedBodyTooLarge+1 ||
		after21Diag.RejectedModelACL != beforeDiag.RejectedModelACL ||
		after21Diag.ActiveInFlight != 0 {
		t.Fatalf("unexpected diagnostics after 21 MiB 413: before=%+v after=%+v", beforeDiag, after21Diag)
	}

	// Known-length 413 also sets Connection: close unconditionally and charges 0 quota.
	reqKnown413 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader("short"))
	reqKnown413.ContentLength = (20 << 20) + 1
	reqKnown413.Header.Set("Authorization", "Bearer "+largeLimitKey)
	recKnown413 := httptest.NewRecorder()
	h.ServeHTTP(recKnown413, reqKnown413)
	if recKnown413.Code != http.StatusRequestEntityTooLarge || recKnown413.Header().Get("Connection") != "close" {
		t.Fatalf("known-length 413 status=%d Connection=%q, want 413 with Connection: close", recKnown413.Code, recKnown413.Header().Get("Connection"))
	}

	// Second valid request on largeLimitKey still succeeds (2/2 quota), proving neither 413 consumed quota.
	reqValid2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-6-astra"}`))
	reqValid2.Header.Set("Authorization", "Bearer "+largeLimitKey)
	recValid2 := httptest.NewRecorder()
	h.ServeHTTP(recValid2, reqValid2)
	if recValid2.Code != http.StatusOK {
		t.Fatalf("second valid request status = %d, want 200", recValid2.Code)
	}

	// 3. When bodyLimit == 0 and body exceeds 16 MiB model inspection bound, records on RejectedModelACL (not RejectedBodyTooLarge).
	beforeNoLimit := store.Diagnostics()
	req17NoLimit := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", io.NopCloser(strings.NewReader(body17M)))
	req17NoLimit.ContentLength = -1
	req17NoLimit.Header.Set("Authorization", "Bearer "+noLimitKey)
	rec17NoLimit := httptest.NewRecorder()
	h.ServeHTTP(rec17NoLimit, req17NoLimit)
	if rec17NoLimit.Code != http.StatusRequestEntityTooLarge || rec17NoLimit.Header().Get("Connection") != "close" {
		t.Fatalf("17 MiB body with bodyLimit=0 status=%d Connection=%q, want 413 with Connection: close", rec17NoLimit.Code, rec17NoLimit.Header().Get("Connection"))
	}
	afterNoLimit := store.Diagnostics()
	if afterNoLimit.RejectedModelACL != beforeNoLimit.RejectedModelACL+1 ||
		afterNoLimit.RejectedBodyTooLarge != beforeNoLimit.RejectedBodyTooLarge ||
		afterNoLimit.ActiveInFlight != 0 {
		t.Fatalf("expected RejectedModelACL+1 and RejectedBodyTooLarge unchanged: before=%+v after=%+v", beforeNoLimit, afterNoLimit)
	}

	// 4. Epic §3 pipeline ordering: Model ACL / canonical model extraction runs BEFORE
	// Joint Traffic limiter (so disallowed models return 403 without consuming traffic/concurrency
	// and ModelLimits sees the canonical model), while allowed models still hit 429 concurrency.
	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		r1 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-6-astra"}`))
		r1.Header.Set("Authorization", "Bearer "+concOrderKey)
		r1.Header.Set("X-Hold-Upstream", "1")
		w1 := httptest.NewRecorder()
		h.ServeHTTP(w1, r1)
	}()
	<-inUpstream

	rDeniedModel := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"claude-disallowed"}`))
	rDeniedModel.Header.Set("Authorization", "Bearer "+concOrderKey)
	wDeniedModel := httptest.NewRecorder()
	h.ServeHTTP(wDeniedModel, rDeniedModel)
	if wDeniedModel.Code != http.StatusForbidden {
		close(holdUpstream)
		<-firstDone
		t.Fatalf("disallowed model while concurrency full status = %d, want 403 (%s)", wDeniedModel.Code, wDeniedModel.Body.String())
	}

	r2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-6-astra"}`))
	r2.Header.Set("Authorization", "Bearer "+concOrderKey)
	w2 := httptest.NewRecorder()
	h.ServeHTTP(w2, r2)

	close(holdUpstream)
	<-firstDone

	if w2.Code != http.StatusTooManyRequests {
		t.Fatalf("concurrent second allowed-model request status = %d, want 429 (%s)", w2.Code, w2.Body.String())
	}
	if eb2 := decodeStage3PolicyError(t, w2.Body); eb2.Error.Code != "concurrency_limit_exceeded" {
		t.Fatalf("concurrent second request error = %+v, want concurrency_limit_exceeded", eb2.Error)
	}
	if diag := store.Diagnostics(); diag.ActiveInFlight != 0 {
		t.Fatalf("ActiveInFlight = %d, want 0", diag.ActiveInFlight)
	}
}

func TestModelAccessRejectsDoubleSlashAndBackslashModels(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_000_000_000)
	secret := "sk-acl-slash-guard"
	store := NewPolicyStore(nil, WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-acl-slash",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{{
			KeyID:     "key-acl-slash",
			KeyDigest: HashAPIKey(secret),
			Lifecycle: KeyLifecycleActive,
			ModelAccess: &KeyModelAccessSpec{
				PolicyID:             testPolicyID1,
				PolicyRevision:       1,
				RuleID:               testRuleID1,
				Mode:                 ModelAccessModeDenylist,
				Models:               []string{"blocked-model"},
				DenyReservedPrefixes: true,
			},
		}},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	h, _ := newTestGatewayHandler(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}), store)
	for _, rawModel := range []string{"a//b", `a\b`} {
		body, _ := json.Marshal(map[string]string{"model": rawModel})
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(string(body)))
		req.Header.Set("Authorization", "Bearer "+secret)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("model=%q status = %d, want 403 (%s)", rawModel, rec.Code, rec.Body.String())
		}
	}
}
