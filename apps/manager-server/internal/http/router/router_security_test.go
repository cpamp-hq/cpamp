package router

import (
	"bytes"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/app"
)

func TestV2RouterRefusesNonCanonicalProxyNamespaceWithoutRedirectOrLogInjection(t *testing.T) {
	var logBuf bytes.Buffer
	origWriter := log.Writer()
	log.SetOutput(&logBuf)
	t.Cleanup(func() { log.SetOutput(origWriter) })

	h := New(&app.Context{})

	targets := []string{
		"/v0/management/../status",
		"/v0/management//auth-files",
		"/v0/management/./auth-files",
		"/v0/management/%61uth-files",
		"/v0/management/codex-invite/%2e%2e/auth-files",
		"/v0/management/auth-files;param=1",
		"/v0/resource/plugins/demo/../../v0/management/auth-files",
		"/v0/resource/plugins/demo/%2e%2e/%2e%2e/%2e%2e/v0/management/auth-files",
		"/v0/resource/plugins/demo/%252e%252e/index.html",
		"/v0//resource/plugins/demo/index.html",
		"/v8/management/config/api-keys/",
		"/v8/management/config/api-keys/../../credentials",
		"/v8//management/config/api-keys",
		"/v8/management/credentials/",
		"/v8/management/models/refresh/",
		"/v1//models",
		"/v1/%6dodels",
		"/models/%2e%2e/v0/management/config",
		"/foo/../v0/management/auth-files",
		"/v0/management/config%0aFORGED_LOG_LINE",
		"/v0//management%3Ffoo=1",
		"/v0//management%23bar",
		"/v8//management%3Ffoo=1",
		"/v1//models%3Ffoo=1",
		"//%252525252525252525760/management/auth-files",
	}

	for _, target := range targets {
		t.Run(target, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, target, nil)
			req.Header.Set("Authorization", "Bearer should-not-follow-redirect")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if rec.Code != http.StatusNotFound {
				t.Fatalf("GET %s status = %d, want 404", target, rec.Code)
			}
			if loc := rec.Header().Get("Location"); loc != "" {
				t.Fatalf("GET %s emitted redirect Location=%q", target, loc)
			}
			if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
				t.Fatalf("GET %s Cache-Control = %q, want no-store", target, cc)
			}
		})
	}

	if strings.Contains(logBuf.String(), "\nFORGED_LOG_LINE") {
		t.Fatalf("control character in request path forged a newline in request log: %q", logBuf.String())
	}
}
