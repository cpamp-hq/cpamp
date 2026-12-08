package proxy

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPluginResourceFetchMetadataIsFailClosed(t *testing.T) {
	header := func(values ...string) http.Header {
		h := http.Header{}
		for index := 0; index+1 < len(values); index += 2 {
			h.Set(values[index], values[index+1])
		}
		return h
	}
	cases := []struct {
		name   string
		header http.Header
		want   bool
	}{
		// A Control document framing, navigating to, or drawing a plugin resource
		// never executes plugin code with admin authority, so these are admitted.
		{"same-origin iframe", header("Sec-Fetch-Site", "same-origin", "Sec-Fetch-Dest", "iframe"), true},
		{"same-origin document", header("Sec-Fetch-Site", "same-origin", "Sec-Fetch-Dest", "document"), true},
		{"same-origin image", header("Sec-Fetch-Site", "same-origin", "Sec-Fetch-Dest", "image"), true},
		// The exact bug this policy exists to stop: the admin document pulling a
		// plugin path as an executing subresource.
		{"same-origin script", header("Sec-Fetch-Site", "same-origin", "Sec-Fetch-Dest", "script"), false},
		{"same-origin worker", header("Sec-Fetch-Site", "same-origin", "Sec-Fetch-Dest", "worker"), false},
		{"same-origin sharedworker", header("Sec-Fetch-Site", "same-origin", "Sec-Fetch-Dest", "sharedworker"), false},
		{"same-origin serviceworker", header("Sec-Fetch-Site", "same-origin", "Sec-Fetch-Dest", "serviceworker"), false},
		{"same-origin style", header("Sec-Fetch-Site", "same-origin", "Sec-Fetch-Dest", "style"), false},
		{"same-origin font", header("Sec-Fetch-Site", "same-origin", "Sec-Fetch-Dest", "font"), false},
		{"same-origin object", header("Sec-Fetch-Site", "same-origin", "Sec-Fetch-Dest", "object"), false},
		{"same-origin embed", header("Sec-Fetch-Site", "same-origin", "Sec-Fetch-Dest", "embed"), false},
		{"same-origin fetch", header("Sec-Fetch-Site", "same-origin", "Sec-Fetch-Dest", "empty"), false},
		{"same-origin missing dest", header("Sec-Fetch-Site", "same-origin"), false},
		// A sandboxed plugin document is an opaque origin, so the browser marks its
		// own subresource requests cross-site and the sandbox CSP keeps it opaque.
		{"cross-site plugin asset", header("Sec-Fetch-Site", "cross-site", "Sec-Fetch-Dest", "script"), true},
		{"same-site plugin asset", header("Sec-Fetch-Site", "same-site", "Sec-Fetch-Dest", "image"), true},
		{"user navigation", header("Sec-Fetch-Site", "none", "Sec-Fetch-Dest", "document"), true},
		// Fail closed: a client that cannot prove a browser sandbox context never
		// receives plugin content, so the private profile cannot be reached by a
		// proxy or an old browser that omits the header.
		{"no fetch metadata", http.Header{}, false},
		{"empty site", header("Sec-Fetch-Site", "", "Sec-Fetch-Dest", "iframe"), false},
		{"whitespace site", header("Sec-Fetch-Site", "   ", "Sec-Fetch-Dest", "iframe"), false},
		{"unknown site", header("Sec-Fetch-Site", "bogus", "Sec-Fetch-Dest", "iframe"), true},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := pluginResourceFetchMetadataAllowed(testCase.header); got != testCase.want {
				t.Fatalf("allowed = %v, want %v", got, testCase.want)
			}
		})
	}
}

func TestPluginResourceSandboxHeadersOverridePluginResponse(t *testing.T) {
	header := http.Header{}
	// A plugin tries to grant itself same-origin authority, plant a credential and
	// opt out of sniffing. Every one of these must be replaced or removed.
	header.Set("Content-Security-Policy", "sandbox allow-scripts allow-same-origin allow-top-navigation")
	header.Set("Set-Cookie", "cpamp_admin=stolen; Path=/")
	header.Add("Set-Cookie", "second=also-stolen; Path=/")
	header.Set("X-Content-Type-Options", "sniff")
	header.Set("Access-Control-Allow-Origin", "https://evil.example")
	header.Set("Referrer-Policy", "unsafe-url")

	applyPluginResourceSandboxHeaders(header)

	if got := header.Get("Content-Security-Policy"); got != pluginResourceSandboxCSP {
		t.Fatalf("policy = %q, want %q", got, pluginResourceSandboxCSP)
	}
	if strings.Contains(header.Get("Content-Security-Policy"), "allow-same-origin") {
		t.Fatal("sandbox policy retained allow-same-origin")
	}
	if cookies := header.Values("Set-Cookie"); len(cookies) != 0 {
		t.Fatalf("Set-Cookie survived isolation: %v", cookies)
	}
	if got := header.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("nosniff = %q", got)
	}
	if got := header.Get("Access-Control-Allow-Origin"); got != "*" {
		t.Fatalf("allow-origin = %q, want *", got)
	}
	if got := header.Get("Referrer-Policy"); got != "no-referrer" {
		t.Fatalf("referrer-policy = %q, want no-referrer", got)
	}
}

func TestPluginResourceRedirectConfinedToOwnPluginPrefix(t *testing.T) {
	const prefix = "/v0/resource/plugins/demo"
	cases := []struct {
		name     string
		location string
		want     bool
	}{
		{"own asset", "/v0/resource/plugins/demo/index.html", true},
		{"own nested asset", "/v0/resource/plugins/demo/assets/app.js", true},
		{"own prefix root", "/v0/resource/plugins/demo", true},
		{"relative escape to plugins root", "../../other/index.html", false},
		{"relative within plugin", "other.js", true},
		{"relative from nested asset", "sibling.js", true},
		// A redirect is the cheapest way out of the sandbox: into the Console, into
		// another plugin, or off-origin entirely.
		{"admin document", "/console/", false},
		{"other plugin", "/v0/resource/plugins/other/index.html", false},
		{"absolute same origin", "https://cpamp.example/v0/resource/plugins/demo/x.js", false},
		{"protocol relative", "//evil.example/x.js", false},
		{"dot segment escape", "/v0/resource/plugins/demo/../../console", false},
		// Go treats `\` as an ordinary path character and a browser treats it as
		// a separator, so every one of these passes a leading-slash or prefix
		// check here and still leaves the sandbox in the browser.
		{"backslash escape", `/v0/resource/plugins/demo\..\console`, false},
		{"backslash traversal to admin", `..\..\..\..\console`, false},
		{"backslash protocol relative", `\\evil.example/x`, false},
		{"backslash into another plugin", `.\..\other\x`, false},
		{"control character", "/v0/resource/plugins/demo/x\x00.js", false},
		{"carriage return", "/v0/resource/plugins/demo/x\r\nSet-Cookie: a=b", false},
		{"empty", "", false},
		{"scheme only", "javascript:alert(1)", false},
		{"data url", "data:text/html,<script>alert(1)</script>", false},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := pluginResourceRedirectAllowed(testCase.location, "/v0/resource/plugins/demo/pages/view.html", prefix); got != testCase.want {
				t.Fatalf("allowed(%q) = %v, want %v", testCase.location, got, testCase.want)
			}
		})
	}
}

func TestPluginResourceRequestPrefixIsPerPlugin(t *testing.T) {
	cases := []struct {
		path string
		want string
	}{
		{"/v0/resource/plugins/demo/index.html", "/v0/resource/plugins/demo"},
		{"/v0/resource/plugins/demo", "/v0/resource/plugins/demo"},
		{"/v0/resource/plugins/demo/", "/v0/resource/plugins/demo"},
		{"/v0/resource/plugins/", ""},
		{"/v0/resource/plugins", ""},
		{"/v0/management/plugins", ""},
	}
	for _, testCase := range cases {
		if got := pluginResourceRequestPrefix(testCase.path); got != testCase.want {
			t.Fatalf("prefix(%q) = %q, want %q", testCase.path, got, testCase.want)
		}
	}
}

// A plugin response must not be able to set directives that act on the whole
// Control origin, nor grant the Control origin's credentials to another origin.
// The allowlist keeps the document's own representation and drops everything
// else, then the sandbox headers are written on top.
func TestPluginResourceSandboxDropsOriginWideDirectives(t *testing.T) {
	header := http.Header{}
	// The document's own representation survives.
	header.Set("Content-Type", "text/html; charset=utf-8")
	header.Set("Content-Length", "128")
	header.Set("Content-Encoding", "gzip")
	header.Set("Content-Language", "en")
	header.Set("Content-Disposition", "inline")
	header.Set("ETag", `"v1"`)
	header.Set("Last-Modified", "Wed, 21 Oct 2026 07:28:00 GMT")
	header.Set("Cache-Control", "no-cache")
	header.Set("Expires", "0")
	header.Set("Vary", "Accept-Encoding")
	header.Set("Accept-Ranges", "bytes")
	header.Set("Content-Range", "bytes 0-127/128")

	// Origin-wide directives and credential grants must not survive.
	dropped := []string{
		"Clear-Site-Data",
		"NEL",
		"Report-To",
		"Reporting-Endpoints",
		"Strict-Transport-Security",
		"Alt-Svc",
		"Access-Control-Allow-Credentials",
		"Set-Cookie",
		"Set-Cookie2",
		"Permissions-Policy",
		"Public-Key-Pins",
		"Service-Worker-Allowed",
		"Link",
		"Refresh",
		"X-Frame-Options",
	}
	for _, name := range dropped {
		header.Set(name, "default")
	}

	applyPluginResourceSandboxHeaders(header)

	for _, name := range dropped {
		if values := header.Values(name); len(values) != 0 {
			t.Fatalf("%s survived isolation: %v", name, values)
		}
	}
	for _, name := range []string{
		"Content-Type", "Content-Length", "Content-Encoding", "Content-Language",
		"Content-Disposition", "ETag", "Last-Modified", "Cache-Control", "Expires",
		"Vary", "Accept-Ranges", "Content-Range",
	} {
		if got := header.Get(name); got == "" {
			t.Fatalf("%s was dropped from the document representation", name)
		}
	}
	// An in-prefix redirect target survives, because the proxy validated it
	// before this rewrite. Without it a validated redirect would be dropped and
	// the plugin's own navigation would silently stop working.
	header.Set("Location", "/v0/resource/plugins/demo/next.js")
	applyPluginResourceSandboxHeaders(header)
	if got := header.Get("Location"); got != "/v0/resource/plugins/demo/next.js" {
		t.Fatalf("validated Location was dropped: %q", got)
	}
	// The sandbox headers are added after the allowlist, so an allowlisted name
	// can never reintroduce a plugin-chosen value.
	if got := header.Get("Content-Security-Policy"); got != pluginResourceSandboxCSP {
		t.Fatalf("policy = %q", got)
	}
	if got := header.Get("Access-Control-Allow-Origin"); got != pluginResourceAllowOrigin {
		t.Fatalf("allow-origin = %q", got)
	}
	if got := header.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("nosniff = %q", got)
	}
}

func TestPluginResourceRequestAllowedNonSecureHTTPMatrix(t *testing.T) {
	const (
		chromiumDocumentAccept = "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,image/apng,*/*;q=0.8,application/signed-exchange;v=b3;q=0.7"
		firefoxDocumentAccept  = "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"
		chromiumImageAccept    = "image/avif,image/webp,image/apng,image/svg+xml,image/*,*/*;q=0.8"
		firefoxImageAccept     = "image/avif,image/webp,image/png,image/svg+xml,image/*;q=0.8,*/*;q=0.5"
		safariImageAccept      = "image/webp,image/avif,image/jxl,image/heic,image/heic-sequence,video/*;q=0.8,image/png,image/svg+xml,image/*;q=0.8,*/*;q=0.5"
	)

	buildRequest := func(method, host string, withTLS bool, headers map[string][]string) *http.Request {
		req := httptest.NewRequest(method, "http://placeholder.invalid/v0/resource/plugins/demo/index.html", nil)
		req.Host = host
		if withTLS {
			req.TLS = &tls.ConnectionState{}
		}
		for key, values := range headers {
			for _, value := range values {
				req.Header.Add(key, value)
			}
		}
		return req
	}

	if pluginResourceRequestAllowed(nil, "") {
		t.Fatal("nil request must fail closed")
	}
	if pluginResourceRequestAllowed(&http.Request{Method: http.MethodGet, Host: "192.168.1.50:18317"}, "") {
		t.Fatal("nil header map must fail closed")
	}

	cases := []struct {
		name         string
		method       string
		host         string
		publicOrigin string
		withTLS      bool
		headers      map[string][]string
		want         bool
	}{
		// Primary Sec-Fetch-Site rules remain unchanged even on LAN HTTP hosts.
		{
			name:   "sec-fetch-site present keeps primary same-origin script rejection",
			method: http.MethodGet,
			host:   "192.168.1.50:18317",
			headers: map[string][]string{
				"Sec-Fetch-Site": {"same-origin"},
				"Sec-Fetch-Dest": {"script"},
				"Accept":         {chromiumDocumentAccept},
			},
			want: false,
		},
		{
			name:         "sec-fetch-site present keeps primary cross-site admission",
			method:       http.MethodPost,
			host:         "cpamp.example.com",
			publicOrigin: "https://cpamp.example.com",
			headers: map[string][]string{
				"Sec-Fetch-Site": {"cross-site"},
				"Sec-Fetch-Dest": {"empty"},
			},
			want: true,
		},

		// Eligible non-secure HTTP origins without CPAMP_PUBLIC_ORIGIN (private, CGNAT/Tailscale, link-local, ULA).
		{
			name:   "lan ipv4 admin iframe with no-referrer",
			method: http.MethodGet,
			host:   "192.168.1.50:18317",
			headers: map[string][]string{
				"Accept": {chromiumDocumentAccept},
			},
			want: true,
		},
		{
			name:   "lan ipv4 head probe with accept",
			method: http.MethodHead,
			host:   "10.10.10.224:18317",
			headers: map[string][]string{
				"Accept": {firefoxDocumentAccept},
			},
			want: true,
		},
		{
			name:   "rfc1918 172.16 admin image chromium accept",
			method: http.MethodGet,
			host:   "172.16.0.1:18317",
			headers: map[string][]string{
				"Referer": {"http://172.16.0.1:18317/console/plugins"},
				"Accept":  {chromiumImageAccept},
			},
			want: true,
		},
		{
			name:   "tailscale cgnat admin image firefox accept",
			method: http.MethodGet,
			host:   "100.100.1.2:18317",
			headers: map[string][]string{
				"Referer": {"http://100.100.1.2:18317/console/plugins?q=user%40example.com"},
				"Accept":  {firefoxImageAccept},
			},
			want: true,
		},
		{
			name:   "ipv6 ula admin image safari accept",
			method: http.MethodGet,
			host:   "[fd12:3456::1]:18317",
			headers: map[string][]string{
				"Referer": {"http://[fd12:3456::1]:18317/console/plugins"},
				"Accept":  {safariImageAccept},
			},
			want: true,
		},
		{
			name:   "ipv4 link-local direct navigation",
			method: http.MethodGet,
			host:   "169.254.10.20:18317",
			headers: map[string][]string{
				"Accept": {firefoxDocumentAccept},
			},
			want: true,
		},
		{
			name:   "ipv6 link-local without zone id",
			method: http.MethodGet,
			host:   "[fe80::1]:18317",
			headers: map[string][]string{
				"Accept": {firefoxDocumentAccept},
			},
			want: true,
		},
		{
			name:   "ipv4-mapped private ipv6 allowed",
			method: http.MethodGet,
			host:   "[::ffff:192.168.1.50]:18317",
			headers: map[string][]string{
				"Accept": {chromiumDocumentAccept},
			},
			want: true,
		},
		{
			name:   "default port 80 normalization between host and referer",
			method: http.MethodGet,
			host:   "192.168.1.50:80",
			headers: map[string][]string{
				"Referer": {"http://192.168.1.50/console"},
				"Accept":  {chromiumImageAccept},
			},
			want: true,
		},
		{
			name:   "sandboxed plugin classic script subresource without referer",
			method: http.MethodGet,
			host:   "192.168.1.50:18317",
			headers: map[string][]string{
				"Accept": {"*/*"},
			},
			want: true,
		},
		{
			name:   "sandboxed plugin stylesheet subresource without referer",
			method: http.MethodGet,
			host:   "192.168.1.50:18317",
			headers: map[string][]string{
				"Accept": {"text/css,*/*;q=0.1"},
			},
			want: true,
		},
		{
			name:   "sandboxed plugin module or cors fetch with opaque origin and empty accept",
			method: http.MethodGet,
			host:   "192.168.1.50:18317",
			headers: map[string][]string{
				"Origin": {"null"},
			},
			want: true,
		},
		{
			name:   "sandboxed plugin fetch with uppercase NULL origin",
			method: http.MethodGet,
			host:   "192.168.1.50:18317",
			headers: map[string][]string{
				"Origin": {"NULL"},
			},
			want: true,
		},

		// Explicit non-secure HTTP CPAMP_PUBLIC_ORIGIN (intranet / MagicDNS / mDNS hostnames).
		{
			name:         "explicit http nas.local origin admin image",
			method:       http.MethodGet,
			host:         "nas.local:18317",
			publicOrigin: "http://nas.local:18317",
			headers: map[string][]string{
				"Referer": {"http://nas.local:18317/console/plugins"},
				"Accept":  {safariImageAccept},
			},
			want: true,
		},
		{
			name:         "explicit http origin normalizes case and default port 80",
			method:       http.MethodGet,
			host:         "NAS.LOCAL",
			publicOrigin: "HTTP://nas.local:80",
			headers: map[string][]string{
				"Referer": {"http://NAS.local:80/console"},
				"Accept":  {chromiumDocumentAccept},
			},
			want: true,
		},
		{
			name:         "explicit http ipv6 ula origin normalizes uncompressed address",
			method:       http.MethodGet,
			host:         "[fd00::1]:18317",
			publicOrigin: "http://[FD00:0:0::1]:18317",
			headers: map[string][]string{
				"Origin": {"null"},
			},
			want: true,
		},

		// Fail-closed rejections: HTTPS, TLS, loopback, localhost, and public domains without Sec-Fetch-Site.
		{
			name:    "direct tls connection missing sec-fetch-site fails closed",
			method:  http.MethodGet,
			host:    "192.168.1.50:18317",
			withTLS: true,
			headers: map[string][]string{"Accept": {chromiumDocumentAccept}},
			want:    false,
		},
		{
			name:         "https public origin fails closed even when accessed via lan ip",
			method:       http.MethodGet,
			host:         "192.168.1.50:18317",
			publicOrigin: "https://cpamp.example.com",
			headers:      map[string][]string{"Accept": {chromiumDocumentAccept}},
			want:         false,
		},
		{
			name:         "https public origin fails closed on matching host",
			method:       http.MethodGet,
			host:         "cpamp.example.com",
			publicOrigin: "https://cpamp.example.com",
			headers:      map[string][]string{"Accept": {chromiumDocumentAccept}},
			want:         false,
		},
		{
			name:    "localhost missing sec-fetch-site fails closed",
			method:  http.MethodGet,
			host:    "localhost:18317",
			headers: map[string][]string{"Accept": {chromiumDocumentAccept}},
			want:    false,
		},
		{
			name:         "explicit http localhost public origin still fails closed",
			method:       http.MethodGet,
			host:         "localhost:18317",
			publicOrigin: "http://localhost:18317",
			headers:      map[string][]string{"Accept": {chromiumDocumentAccept}},
			want:         false,
		},
		{
			name:    "subdomain localhost missing sec-fetch-site fails closed",
			method:  http.MethodGet,
			host:    "admin.localhost:18317",
			headers: map[string][]string{"Accept": {chromiumDocumentAccept}},
			want:    false,
		},
		{
			name:         "trailing-dot localhost missing sec-fetch-site fails closed",
			method:       http.MethodGet,
			host:         "localhost.:18317",
			publicOrigin: "http://localhost.:18317",
			headers:      map[string][]string{"Accept": {chromiumDocumentAccept}},
			want:         false,
		},
		{
			name:    "trailing-dot subdomain localhost missing sec-fetch-site fails closed",
			method:  http.MethodGet,
			host:    "sub.localhost.:18317",
			headers: map[string][]string{"Accept": {chromiumDocumentAccept}},
			want:    false,
		},
		{
			name:         "ipv4 loopback 127.0.0.1 fails closed",
			method:       http.MethodGet,
			host:         "127.0.0.1:18317",
			publicOrigin: "http://127.0.0.1:18317",
			headers:      map[string][]string{"Accept": {chromiumDocumentAccept}},
			want:         false,
		},
		{
			name:    "ipv4 loopback 127.255.255.254 fails closed",
			method:  http.MethodGet,
			host:    "127.255.255.254:18317",
			headers: map[string][]string{"Accept": {chromiumDocumentAccept}},
			want:    false,
		},
		{
			name:         "ipv6 loopback [::1] fails closed",
			method:       http.MethodGet,
			host:         "[::1]:18317",
			publicOrigin: "http://[::1]:18317",
			headers:      map[string][]string{"Accept": {chromiumDocumentAccept}},
			want:         false,
		},
		{
			name:         "ipv4-mapped ipv6 loopback [::ffff:127.0.0.1] fails closed",
			method:       http.MethodGet,
			host:         "[::ffff:127.0.0.1]:18317",
			publicOrigin: "http://[::ffff:127.0.0.1]:18317",
			headers:      map[string][]string{"Accept": {chromiumDocumentAccept}},
			want:         false,
		},
		{
			name:    "unconfigured public domain fails closed",
			method:  http.MethodGet,
			host:    "cpamp.company.com",
			headers: map[string][]string{"Accept": {chromiumDocumentAccept}},
			want:    false,
		},
		{
			name:    "unconfigured public ipv4 fails closed",
			method:  http.MethodGet,
			host:    "8.8.8.8:18317",
			headers: map[string][]string{"Accept": {chromiumDocumentAccept}},
			want:    false,
		},
		{
			name:    "outside cgnat 100.128.0.1 fails closed",
			method:  http.MethodGet,
			host:    "100.128.0.1:18317",
			headers: map[string][]string{"Accept": {chromiumDocumentAccept}},
			want:    false,
		},
		{
			name:    "outside rfc1918 172.32.0.1 fails closed",
			method:  http.MethodGet,
			host:    "172.32.0.1:18317",
			headers: map[string][]string{"Accept": {chromiumDocumentAccept}},
			want:    false,
		},
		{
			name:    "unspecified 0.0.0.0 fails closed",
			method:  http.MethodGet,
			host:    "0.0.0.0:18317",
			headers: map[string][]string{"Accept": {chromiumDocumentAccept}},
			want:    false,
		},
		{
			name:    "multicast 224.0.0.1 fails closed",
			method:  http.MethodGet,
			host:    "224.0.0.1:18317",
			headers: map[string][]string{"Accept": {chromiumDocumentAccept}},
			want:    false,
		},
		{
			name:         "non-canonical octal ipv4 fails closed",
			method:       http.MethodGet,
			host:         "0177.0.0.1:18317",
			publicOrigin: "http://0177.0.0.1:18317",
			headers:      map[string][]string{"Accept": {chromiumDocumentAccept}},
			want:         false,
		},
		{
			name:         "non-canonical integer ipv4 fails closed",
			method:       http.MethodGet,
			host:         "2130706433:18317",
			publicOrigin: "http://2130706433:18317",
			headers:      map[string][]string{"Accept": {chromiumDocumentAccept}},
			want:         false,
		},
		{
			name:    "ipv6 zone id rejected",
			method:  http.MethodGet,
			host:    "[fe80::1%25en0]:18317",
			headers: map[string][]string{"Accept": {chromiumDocumentAccept}},
			want:    false,
		},
		{
			name:    "empty host rejected",
			method:  http.MethodGet,
			host:    "",
			headers: map[string][]string{"Accept": {chromiumDocumentAccept}},
			want:    false,
		},

		// DNS rebinding & malformed configured public origin rejections.
		{
			name:         "dns rebinding host mismatch against configured lan ip rejected",
			method:       http.MethodGet,
			host:         "rebind.external.example:18317",
			publicOrigin: "http://192.168.1.50:18317",
			headers:      map[string][]string{"Accept": {chromiumDocumentAccept}},
			want:         false,
		},
		{
			name:         "port mismatch against configured public origin rejected",
			method:       http.MethodGet,
			host:         "nas.local:9999",
			publicOrigin: "http://nas.local:18317",
			headers:      map[string][]string{"Accept": {chromiumDocumentAccept}},
			want:         false,
		},
		{
			name:         "configured public origin with path fails closed",
			method:       http.MethodGet,
			host:         "192.168.1.50:18317",
			publicOrigin: "http://192.168.1.50:18317/console",
			headers:      map[string][]string{"Accept": {chromiumDocumentAccept}},
			want:         false,
		},
		{
			name:         "configured public origin with userinfo fails closed",
			method:       http.MethodGet,
			host:         "192.168.1.50:18317",
			publicOrigin: "http://admin:secret@192.168.1.50:18317",
			headers:      map[string][]string{"Accept": {chromiumDocumentAccept}},
			want:         false,
		},
		{
			name:         "configured public origin with invalid port fails closed",
			method:       http.MethodGet,
			host:         "192.168.1.50:18317",
			publicOrigin: "http://192.168.1.50:65536",
			headers:      map[string][]string{"Accept": {chromiumDocumentAccept}},
			want:         false,
		},

		// Partial Sec-Fetch-* stripping and unsafe method rejections.
		{
			name:   "partial strip leaving sec-fetch-dest fails closed",
			method: http.MethodGet,
			host:   "192.168.1.50:18317",
			headers: map[string][]string{
				"Sec-Fetch-Dest": {"iframe"},
				"Accept":         {chromiumDocumentAccept},
			},
			want: false,
		},
		{
			name:   "partial strip leaving sec-fetch-mode fails closed",
			method: http.MethodGet,
			host:   "192.168.1.50:18317",
			headers: map[string][]string{
				"Sec-Fetch-Mode": {"navigate"},
				"Accept":         {chromiumDocumentAccept},
			},
			want: false,
		},
		{
			name:   "partial strip leaving sec-fetch-user fails closed",
			method: http.MethodGet,
			host:   "192.168.1.50:18317",
			headers: map[string][]string{
				"Sec-Fetch-User": {"?1"},
				"Accept":         {chromiumDocumentAccept},
			},
			want: false,
		},
		{
			name:   "empty first sec-fetch-site followed by non-empty second value fails closed",
			method: http.MethodGet,
			host:   "192.168.1.50:18317",
			headers: map[string][]string{
				"Sec-Fetch-Site": {"", "same-origin"},
				"Accept":         {chromiumDocumentAccept},
			},
			want: false,
		},
		{
			name:    "post without sec-fetch-site rejected",
			method:  http.MethodPost,
			host:    "192.168.1.50:18317",
			headers: map[string][]string{"Origin": {"null"}},
			want:    false,
		},
		{
			name:    "options without sec-fetch-site rejected",
			method:  http.MethodOptions,
			host:    "192.168.1.50:18317",
			headers: map[string][]string{"Origin": {"null"}},
			want:    false,
		},

		// Origin, Referer, and Accept isolation boundaries.
		{
			name:   "same-origin dynamic import or font with non-null origin rejected",
			method: http.MethodGet,
			host:   "192.168.1.50:18317",
			headers: map[string][]string{
				"Origin":  {"http://192.168.1.50:18317"},
				"Referer": {"http://192.168.1.50:18317/console"},
				"Accept":  {"*/*"},
			},
			want: false,
		},
		{
			name:   "cross-site origin rejected",
			method: http.MethodGet,
			host:   "192.168.1.50:18317",
			headers: map[string][]string{
				"Origin": {"http://external.example"},
				"Accept": {"*/*"},
			},
			want: false,
		},
		{
			name:   "multiple origin headers rejected",
			method: http.MethodGet,
			host:   "192.168.1.50:18317",
			headers: map[string][]string{
				"Origin": {"null", "null"},
			},
			want: false,
		},
		{
			name:   "cross-origin referer rejected",
			method: http.MethodGet,
			host:   "192.168.1.50:18317",
			headers: map[string][]string{
				"Referer": {"http://external.example/page.html"},
				"Accept":  {chromiumImageAccept},
			},
			want: false,
		},
		{
			name:   "referer with userinfo rejected",
			method: http.MethodGet,
			host:   "192.168.1.50:18317",
			headers: map[string][]string{
				"Referer": {"http://user@192.168.1.50:18317/console"},
				"Accept":  {chromiumImageAccept},
			},
			want: false,
		},
		{
			name:   "multiple referer headers rejected",
			method: http.MethodGet,
			host:   "192.168.1.50:18317",
			headers: map[string][]string{
				"Referer": {"http://192.168.1.50:18317/console", "http://192.168.1.50:18317/console"},
				"Accept":  {chromiumImageAccept},
			},
			want: false,
		},
		{
			name:   "same-origin referer with script wildcard accept rejected",
			method: http.MethodGet,
			host:   "192.168.1.50:18317",
			headers: map[string][]string{
				"Referer": {"http://192.168.1.50:18317/console"},
				"Accept":  {"*/*"},
			},
			want: false,
		},
		{
			name:   "same-origin referer with stylesheet accept rejected",
			method: http.MethodGet,
			host:   "192.168.1.50:18317",
			headers: map[string][]string{
				"Referer": {"http://192.168.1.50:18317/console"},
				"Accept":  {"text/css,*/*;q=0.1"},
			},
			want: false,
		},
		{
			name:   "same-origin referer with json accept rejected",
			method: http.MethodGet,
			host:   "192.168.1.50:18317",
			headers: map[string][]string{
				"Referer": {"http://192.168.1.50:18317/console"},
				"Accept":  {"application/json, text/plain, */*"},
			},
			want: false,
		},
		{
			name:   "same-origin referer with javascript accept across split header lines rejected",
			method: http.MethodGet,
			host:   "192.168.1.50:18317",
			headers: map[string][]string{
				"Referer": {"http://192.168.1.50:18317/console"},
				"Accept":  {"image/png", "application/javascript;q=0.5"},
			},
			want: false,
		},
		{
			name:   "same-origin referer where wildcard ties html weight rejected",
			method: http.MethodGet,
			host:   "192.168.1.50:18317",
			headers: map[string][]string{
				"Referer": {"http://192.168.1.50:18317/console"},
				"Accept":  {"text/html, */*"},
			},
			want: false,
		},
		{
			name:   "same-origin referer where text wildcard exceeds image weight rejected",
			method: http.MethodGet,
			host:   "192.168.1.50:18317",
			headers: map[string][]string{
				"Referer": {"http://192.168.1.50:18317/console"},
				"Accept":  {"image/png;q=0.5, text/*;q=0.8"},
			},
			want: false,
		},
		{
			name:   "same-origin referer with malformed q weight rejected",
			method: http.MethodGet,
			host:   "192.168.1.50:18317",
			headers: map[string][]string{
				"Referer": {"http://192.168.1.50:18317/console"},
				"Accept":  {"image/png;q=1.5,*/*;q=0.1"},
			},
			want: false,
		},
		{
			name:    "bare non-browser request without origin referer or accept rejected",
			method:  http.MethodGet,
			host:    "192.168.1.50:18317",
			headers: nil,
			want:    false,
		},

		// WebKit/Safari opaque-origin plugin requests that still carry same-origin Referer vs cross-origin/malformed Referer.
		{
			name:   "webkit sandboxed module or fetch with opaque origin and same-origin plugin referer allowed",
			method: http.MethodGet,
			host:   "192.168.1.50:18317",
			headers: map[string][]string{
				"Origin":  {"null"},
				"Referer": {"http://192.168.1.50:18317/v0/resource/plugins/demo/index.html"},
				"Accept":  {"*/*"},
			},
			want: true,
		},
		{
			name:   "opaque origin with cross-origin referer rejected",
			method: http.MethodGet,
			host:   "192.168.1.50:18317",
			headers: map[string][]string{
				"Origin":  {"null"},
				"Referer": {"http://external.example/frame.html"},
				"Accept":  {"*/*"},
			},
			want: false,
		},
		{
			name:   "opaque origin with malformed referer rejected",
			method: http.MethodGet,
			host:   "192.168.1.50:18317",
			headers: map[string][]string{
				"Origin":  {"null"},
				"Referer": {"http://user@192.168.1.50:18317/v0/resource/plugins/demo/index.html"},
				"Accept":  {"*/*"},
			},
			want: false,
		},

		// CPAMP_PUBLIC_ORIGIN trailing slash normalization.
		{
			name:         "configured public origin with single trailing slash allowed",
			method:       http.MethodGet,
			host:         "nas.local:18317",
			publicOrigin: "http://nas.local:18317/",
			headers: map[string][]string{
				"Accept": {chromiumDocumentAccept},
			},
			want: true,
		},
		{
			name:         "configured public origin with double trailing slash fails closed",
			method:       http.MethodGet,
			host:         "nas.local:18317",
			publicOrigin: "http://nas.local:18317//",
			headers: map[string][]string{
				"Accept": {chromiumDocumentAccept},
			},
			want: false,
		},
		{
			name:         "configured public origin with path and trailing slash fails closed",
			method:       http.MethodGet,
			host:         "192.168.1.50:18317",
			publicOrigin: "http://192.168.1.50:18317/console/",
			headers: map[string][]string{
				"Accept": {chromiumDocumentAccept},
			},
			want: false,
		},
		{
			name:         "request host with trailing slash fails closed even when public origin has trailing slash",
			method:       http.MethodGet,
			host:         "nas.local:18317/",
			publicOrigin: "http://nas.local:18317/",
			headers: map[string][]string{
				"Accept": {chromiumDocumentAccept},
			},
			want: false,
		},

		// Forwarded / TLS-terminating reverse-proxy headers.
		{
			name:   "cpamp-ingress x-forwarded-proto http and matching x-forwarded-host allowed",
			method: http.MethodGet,
			host:   "192.168.1.50:18317",
			headers: map[string][]string{
				"X-Forwarded-Proto": {"http"},
				"X-Forwarded-Host":  {"192.168.1.50:18317"},
				"Accept":            {chromiumDocumentAccept},
			},
			want: true,
		},
		{
			name:   "x-forwarded-proto https fails closed",
			method: http.MethodGet,
			host:   "192.168.1.50:18317",
			headers: map[string][]string{
				"X-Forwarded-Proto": {"https"},
				"Accept":            {chromiumDocumentAccept},
			},
			want: false,
		},
		{
			name:   "multi-hop x-forwarded-proto https then http fails closed",
			method: http.MethodGet,
			host:   "192.168.1.50:18317",
			headers: map[string][]string{
				"X-Forwarded-Proto": {"https, http"},
				"Accept":            {chromiumDocumentAccept},
			},
			want: false,
		},
		{
			name:   "x-forwarded-proto with empty token fails closed",
			method: http.MethodGet,
			host:   "192.168.1.50:18317",
			headers: map[string][]string{
				"X-Forwarded-Proto": {"http, "},
				"Accept":            {chromiumDocumentAccept},
			},
			want: false,
		},
		{
			name:   "x-forwarded-scheme https fails closed",
			method: http.MethodGet,
			host:   "192.168.1.50:18317",
			headers: map[string][]string{
				"X-Forwarded-Scheme": {"https"},
				"Accept":             {chromiumDocumentAccept},
			},
			want: false,
		},
		{
			name:   "x-url-scheme http allowed",
			method: http.MethodGet,
			host:   "192.168.1.50:18317",
			headers: map[string][]string{
				"X-Url-Scheme": {"http"},
				"Accept":       {chromiumDocumentAccept},
			},
			want: true,
		},
		{
			name:   "x-url-scheme uppercase multi-hop http allowed",
			method: http.MethodGet,
			host:   "192.168.1.50:18317",
			headers: map[string][]string{
				"X-Url-Scheme": {" HTTP , http "},
				"Accept":       {chromiumDocumentAccept},
			},
			want: true,
		},
		{
			name:   "x-url-scheme https fails closed",
			method: http.MethodGet,
			host:   "192.168.1.50:18317",
			headers: map[string][]string{
				"X-Url-Scheme": {"https"},
				"Accept":       {chromiumDocumentAccept},
			},
			want: false,
		},
		{
			name:   "x-url-scheme empty value fails closed",
			method: http.MethodGet,
			host:   "192.168.1.50:18317",
			headers: map[string][]string{
				"X-Url-Scheme": {""},
				"Accept":       {chromiumDocumentAccept},
			},
			want: false,
		},
		{
			name:   "x-url-scheme malformed trailing comma fails closed",
			method: http.MethodGet,
			host:   "192.168.1.50:18317",
			headers: map[string][]string{
				"X-Url-Scheme": {"http, "},
				"Accept":       {chromiumDocumentAccept},
			},
			want: false,
		},
		{
			name:   "x-url-scheme conflicting comma list fails closed",
			method: http.MethodGet,
			host:   "192.168.1.50:18317",
			headers: map[string][]string{
				"X-Url-Scheme": {"http, https"},
				"Accept":       {chromiumDocumentAccept},
			},
			want: false,
		},
		{
			name:   "x-url-scheme conflicting multiple header values fails closed",
			method: http.MethodGet,
			host:   "192.168.1.50:18317",
			headers: map[string][]string{
				"X-Url-Scheme": {"http", "https"},
				"Accept":       {chromiumDocumentAccept},
			},
			want: false,
		},
		{
			name:   "front-end-https on fails closed",
			method: http.MethodGet,
			host:   "192.168.1.50:18317",
			headers: map[string][]string{
				"Front-End-Https": {"on"},
				"Accept":          {chromiumDocumentAccept},
			},
			want: false,
		},
		{
			name:   "x-forwarded-ssl on fails closed",
			method: http.MethodGet,
			host:   "192.168.1.50:18317",
			headers: map[string][]string{
				"X-Forwarded-Ssl": {"on"},
				"Accept":          {chromiumDocumentAccept},
			},
			want: false,
		},
		{
			name:   "forwarded proto https fails closed",
			method: http.MethodGet,
			host:   "192.168.1.50:18317",
			headers: map[string][]string{
				"Forwarded": {"for=203.0.113.10;proto=https"},
				"Accept":    {chromiumDocumentAccept},
			},
			want: false,
		},
		{
			name:   "forwarded proto http and matching quoted host allowed",
			method: http.MethodGet,
			host:   "192.168.1.50:18317",
			headers: map[string][]string{
				"Forwarded": {`for=192.168.1.10;proto=http;host="192.168.1.50:18317"`},
				"Accept":    {chromiumDocumentAccept},
			},
			want: true,
		},
		{
			name:   "forwarded proto http and mismatched public host fails closed",
			method: http.MethodGet,
			host:   "192.168.1.50:18317",
			headers: map[string][]string{
				"Forwarded": {`for=203.0.113.10;proto=http;host="cpamp.example.com"`},
				"Accept":    {chromiumDocumentAccept},
			},
			want: false,
		},
		{
			name:   "malformed forwarded header fails closed",
			method: http.MethodGet,
			host:   "192.168.1.50:18317",
			headers: map[string][]string{
				"Forwarded": {"malformed-token"},
				"Accept":    {chromiumDocumentAccept},
			},
			want: false,
		},
		{
			name:   "x-forwarded-host public mismatch fails closed",
			method: http.MethodGet,
			host:   "192.168.1.50:18317",
			headers: map[string][]string{
				"X-Forwarded-Host": {"cpamp.example.com"},
				"Accept":           {chromiumDocumentAccept},
			},
			want: false,
		},
		{
			name:   "x-forwarded-host multi-hop conflict fails closed",
			method: http.MethodGet,
			host:   "192.168.1.50:18317",
			headers: map[string][]string{
				"X-Forwarded-Host": {"cpamp.example.com, 192.168.1.50:18317"},
				"Accept":           {chromiumDocumentAccept},
			},
			want: false,
		},

		// Non-image subtype wildcards (e.g. application/*) treated as wildcards in Accept comparison.
		{
			name:   "same-origin referer where application wildcard exceeds image weight rejected",
			method: http.MethodGet,
			host:   "192.168.1.50:18317",
			headers: map[string][]string{
				"Referer": {"http://192.168.1.50:18317/console"},
				"Accept":  {"image/png;q=0.5, application/*;q=0.8"},
			},
			want: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := buildRequest(tc.method, tc.host, tc.withTLS, tc.headers)
			if got := pluginResourceRequestAllowed(req, tc.publicOrigin); got != tc.want {
				t.Fatalf("pluginResourceRequestAllowed() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestForwardedHeaderRFC7239TokenAndQuotedValueSyntax(t *testing.T) {
	const reqOrigin = "http://192.168.1.50:18317"

	cases := []struct {
		name   string
		values []string
		want   bool
	}{
		{
			name:   "valid unquoted token parameters in for by and extension",
			values: []string{"for=192.168.1.10;by=_edge-1;ext=v1.2_ok~tag!#$%&'*+-^`|;proto=http"},
			want:   true,
		},
		{
			name:   "valid quoted parameters with separators and escaped characters",
			values: []string{`for="[fd00::1]:8080";by="proxy/1 (lan)";ext="note=\"ok\"\\v1";proto="HTTP";host="192.168.1.50:18317"`},
			want:   true,
		},
		{
			name:   "valid multi-element forwarded list with distinct elements",
			values: []string{`for=192.168.1.10;proto=http;host="192.168.1.50:18317", for=192.168.1.1;proto=http`},
			want:   true,
		},
		{
			name:   "unquoted colon in for rejected",
			values: []string{"for=192.168.1.10:8080;proto=http"},
			want:   false,
		},
		{
			name:   "unquoted brackets in for ipv6 rejected",
			values: []string{"for=[fd00::1];proto=http"},
			want:   false,
		},
		{
			name:   "unquoted slash in by rejected",
			values: []string{"by=proxy/1;proto=http"},
			want:   false,
		},
		{
			name:   "unquoted parentheses in by rejected",
			values: []string{"by=node(1);proto=http"},
			want:   false,
		},
		{
			name:   "unquoted at-sign in extension rejected",
			values: []string{"ext=node@lan;proto=http"},
			want:   false,
		},
		{
			name:   "unquoted equals in extension rejected",
			values: []string{"ext=k=v;proto=http"},
			want:   false,
		},
		{
			name:   "unquoted question mark in extension rejected",
			values: []string{"ext=a?b;proto=http"},
			want:   false,
		},
		{
			name:   "unquoted angle brackets in extension rejected",
			values: []string{"ext=<tag>;proto=http"},
			want:   false,
		},
		{
			name:   "unquoted braces in extension rejected",
			values: []string{"ext={v};proto=http"},
			want:   false,
		},
		{
			name:   "unquoted backslash in extension rejected",
			values: []string{`ext=a\b;proto=http`},
			want:   false,
		},
		{
			name:   "unquoted internal whitespace in parameter value rejected",
			values: []string{"by=edge 1;proto=http"},
			want:   false,
		},
		{
			name:   "unquoted host with port colon rejected",
			values: []string{"proto=http;host=192.168.1.50:18317"},
			want:   false,
		},
		{
			name:   "duplicate proto parameter in single element rejected",
			values: []string{"proto=http;PROTO=http"},
			want:   false,
		},
		{
			name:   "duplicate for parameter in single element rejected",
			values: []string{"for=192.168.1.10;for=192.168.1.11;proto=http"},
			want:   false,
		},
		{
			name:   "duplicate extension parameter in single element rejected",
			values: []string{"ext=one;EXT=two;proto=http"},
			want:   false,
		},
		{
			name:   "dangling escape before closing quote rejected",
			values: []string{`for="192.168.1.10\";proto=http`},
			want:   false,
		},
		{
			name:   "trailing characters after quoted string rejected",
			values: []string{`for="192.168.1.10"extra;proto=http`},
			want:   false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hdr := http.Header{}
			for _, v := range tc.values {
				hdr.Add("Forwarded", v)
			}
			if got := forwardedHeadersConsistentWithNonSecureOrigin(hdr, reqOrigin); got != tc.want {
				t.Fatalf("forwardedHeadersConsistentWithNonSecureOrigin(%q) = %v, want %v", tc.values, got, tc.want)
			}
		})
	}
}
