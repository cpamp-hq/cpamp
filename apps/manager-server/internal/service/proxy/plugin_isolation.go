package proxy

import (
	"errors"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"strconv"
	"strings"
)

// Plugin pages are untrusted executable documents served from the Control
// origin. The isolation that contains them is delivered by the Manager, never
// by the plugin, so every /v0/resource/plugins/* response is rewritten to one
// opaque-origin document with no ambient authority:
//
//   - a sandbox CSP without allow-same-origin, which removes storage, DOM and
//     same-origin API access for plugin code;
//   - response headers confined to an allowlist, so a plugin cannot plant
//     origin-wide directives (Clear-Site-Data, NEL, Report-To,
//     Reporting-Endpoints, Strict-Transport-Security, Alt-Svc) or grant the
//     Control origin's credentials to another origin;
//   - no Location outside its own plugin prefix, resolved the way a browser
//     resolves it, so a redirect cannot move the sandbox into the Control
//     document or into another plugin;
//   - a fixed Access-Control-Allow-Origin without credentials so the
//     opaque-origin page can still read its own public resources.
//
// A write is treated exactly like a read: the method changes nothing about the
// containment above, and it changes nothing about the answer either, because CPA
// serves this namespace read-only and refuses the write itself.
const (
	pluginResourceSandboxCSP  = "sandbox allow-scripts allow-forms"
	pluginResourceAllowOrigin = "*"
)

// pluginResourceAllowedResponseHeaders is the complete set of upstream response
// headers a plugin resource may contribute. Everything else is dropped before
// the sandbox headers are written.
//
// The list is the representation of the document itself (type, length, encoding,
// language, disposition, validators, caching, ranges) and nothing that acts on
// the Control origin as a whole. Origin-wide directives are exactly what an
// untrusted document must not be able to set: Clear-Site-Data wipes Console
// storage and cache, NEL/Report-To/Reporting-Endpoints redirect origin-wide
// failure reports to an endpoint the plugin chooses, Strict-Transport-Security
// and Alt-Svc change how every later Console request is made.
var pluginResourceAllowedResponseHeaders = map[string]bool{
	"Content-Type":        true,
	"Content-Length":      true,
	"Content-Encoding":    true,
	"Content-Language":    true,
	"Content-Disposition": true,
	"ETag":                true,
	"Last-Modified":       true,
	"Cache-Control":       true,
	"Expires":             true,
	"Vary":                true,
	"Accept-Ranges":       true,
	"Content-Range":       true,
	// Location is carried, but only after pluginResourceRedirectAllowed has
	// confirmed it stays inside the answering plugin's own prefix. The hook
	// validates it before this rewrite runs, and a value that fails validation
	// fails the whole response with 502 rather than reaching here.
	"Location": true,
}

var errPluginResourceRedirectOutsidePrefix = errors.New("plugin resource redirect leaves its own plugin prefix")

// applyPluginResourceSandboxHeaders replaces the upstream response headers with
// the allowlisted representation and then writes the sandbox headers on top, so
// neither the plugin nor CPA can widen what the sandboxed document receives.
func applyPluginResourceSandboxHeaders(header http.Header) {
	allowed := make(http.Header, len(pluginResourceAllowedResponseHeaders))
	for name := range pluginResourceAllowedResponseHeaders {
		for _, value := range header.Values(name) {
			allowed.Add(name, value)
		}
	}
	for name := range header {
		delete(header, name)
	}
	for name, values := range allowed {
		header[name] = values
	}
	header.Set("Content-Security-Policy", pluginResourceSandboxCSP)
	header.Set("Referrer-Policy", "no-referrer")
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Access-Control-Allow-Origin", pluginResourceAllowOrigin)
	header.Del("Access-Control-Allow-Credentials")
}

// pluginResourceHeaderValueIsRepresentable reports whether a header value is
// safe to emit: ASCII without control characters. A control character cannot
// travel in an HTTP field value, and a non-ASCII byte leaves the meaning to the
// recipient's decoding.
func pluginResourceHeaderValueIsRepresentable(value string) bool {
	for index := range len(value) {
		character := value[index]
		if character < 0x20 || character == 0x7f || character > 0x7e {
			return false
		}
	}
	return true
}

// pluginResourceRequestPrefix derives the exact /v0/resource/plugins/<id>
// prefix that owns a request, or "" when the path has no plugin segment.
func pluginResourceRequestPrefix(requestPath string) string {
	cleaned := strings.TrimRight(requestPath, "/")
	if !strings.HasPrefix(cleaned, cpaPluginResourcePrefix+"/") {
		return ""
	}
	rest := strings.TrimPrefix(cleaned, cpaPluginResourcePrefix+"/")
	pluginID, _, _ := strings.Cut(rest, "/")
	if pluginID == "" {
		return ""
	}
	return cpaPluginResourcePrefix + "/" + pluginID
}

// pluginResourceRedirectAllowed reports whether a redirect target stays inside
// the plugin resource prefix that answered the request. Absolute URLs, traversal
// targets and targets whose meaning differs between this parser and a browser
// are refused: a plugin must not bounce the sandbox into the Control document,
// another plugin, or any other origin.
//
// A relative target resolves against the directory of the request path, exactly
// as the browser resolves Location, so a nested asset keeps its own redirects
// while the confinement check still runs on the resolved path.
func pluginResourceRedirectAllowed(location, requestPath, pluginPrefix string) bool {
	value := strings.TrimSpace(location)
	if value == "" || pluginPrefix == "" {
		return false
	}
	// Reject anything whose path meaning is not agreed on by every parser that
	// will see it:
	//
	//   - `\` is an ordinary path character to url.Parse but a separator to a
	//     browser, so `..\..\console` passes a leading-slash check and still
	//     resolves to /console, and `\\evil.example/x` resolves to
	//     https://evil.example/x;
	//   - control characters cannot appear in the value the browser receives.
	//
	// Refusing them is the only answer that does not depend on modelling every
	// browser's normalization.
	if strings.ContainsRune(value, '\\') || !pluginResourceHeaderValueIsRepresentable(value) {
		return false
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.Scheme != "" || parsed.Host != "" || parsed.Opaque != "" {
		return false
	}
	if parsed.Path == "" {
		return false
	}
	target := parsed.Path
	if !strings.HasPrefix(target, "/") {
		base := requestPath
		if base == "" {
			base = pluginPrefix
		}
		target = path.Dir(base) + "/" + target
	}
	if path.Clean(target) != target {
		return false
	}
	return target == pluginPrefix || strings.HasPrefix(target, pluginPrefix+"/")
}

// pluginResourceFetchMetadataAllowed is the fail-closed Fetch Metadata policy
// for plugin resources.
//
// A sandboxed plugin document runs in an opaque origin, so the browser marks
// its own subresource requests cross-site. A same-origin request for a plugin
// resource can therefore only come from a Control document (script, worker,
// style, font, object/embed, fetch), which is exactly how plugin content would
// otherwise execute with admin authority. Those are refused, and so are
// requests without Sec-Fetch-Site at all: a client that cannot prove the
// request came from a browser-controlled sandbox context never receives plugin
// content.
func pluginResourceFetchMetadataAllowed(header http.Header) bool {
	site := strings.ToLower(strings.TrimSpace(header.Get("Sec-Fetch-Site")))
	if site == "" {
		return false
	}
	if site != "same-origin" {
		// cross-site / same-site (the sandboxed plugin document itself) and
		// none (user-initiated navigation) carry no Control authority; the
		// sandbox CSP then keeps the document opaque.
		return true
	}
	switch strings.ToLower(strings.TrimSpace(header.Get("Sec-Fetch-Dest"))) {
	case "iframe", "document", "image":
		// A Control page may frame, navigate or draw a plugin resource; none of
		// these destinations executes plugin code in the Control origin.
		return true
	default:
		return false
	}
}

var sharedAddressSpacePrefix = netip.MustParsePrefix("100.64.0.0/10")

// pluginResourceRequestAllowed evaluates request-side isolation for plugin
// resources. When Sec-Fetch-Site is present, the primary Fetch Metadata rule
// applies unchanged. When Sec-Fetch-Site is absent, browsers omit Fetch
// Metadata only on non-potentially-trustworthy http:// origins; the fallback
// admits read-only requests only after proving the deployment and request share
// an eligible non-secure http:// origin and that the request shape cannot load
// plugin content as executable script, style, or fetch data into the Console
// origin. HTTPS, loopback/localhost, and unconfigured domain origins continue
// to fail closed when Sec-Fetch-Site is missing.
func pluginResourceRequestAllowed(r *http.Request, configuredPublicOrigin string) bool {
	if r == nil || r.Header == nil {
		return false
	}
	if strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")) != "" {
		return pluginResourceFetchMetadataAllowed(r.Header)
	}
	if hasNonEmptyHeaderValue(r.Header, "Sec-Fetch-Site", "Sec-Fetch-Dest", "Sec-Fetch-Mode", "Sec-Fetch-User") {
		return false
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	effectiveOrigin, ok := resolveEligibleNonSecureHTTPOrigin(r, configuredPublicOrigin)
	if !ok {
		return false
	}
	if len(r.Header.Values("Origin")) > 1 {
		return false
	}
	rawOrigin := strings.TrimSpace(r.Header.Get("Origin"))
	opaqueOrigin := strings.EqualFold(rawOrigin, "null")
	if rawOrigin != "" && !opaqueOrigin {
		return false
	}
	if len(r.Header.Values("Referer")) > 1 {
		return false
	}
	rawReferer := strings.TrimSpace(r.Header.Get("Referer"))
	if rawReferer != "" {
		refOrigin, ok := normalizeRefererOrigin(rawReferer)
		if !ok || refOrigin != effectiveOrigin {
			return false
		}
		if opaqueOrigin {
			return true
		}
		return acceptsAdminEmbedOrImageOnly(joinHeaderValues(r.Header.Values("Accept")))
	}
	return opaqueOrigin || strings.TrimSpace(r.Header.Get("Accept")) != ""
}

func hasNonEmptyHeaderValue(header http.Header, names ...string) bool {
	for _, name := range names {
		for _, value := range header.Values(name) {
			if strings.TrimSpace(value) != "" {
				return true
			}
		}
	}
	return false
}

func joinHeaderValues(values []string) string {
	if len(values) == 0 {
		return ""
	}
	if len(values) == 1 {
		return values[0]
	}
	return strings.Join(values, ", ")
}

func resolveEligibleNonSecureHTTPOrigin(r *http.Request, configuredPublicOrigin string) (string, bool) {
	if r == nil || r.TLS != nil {
		return "", false
	}
	rawHost := strings.TrimSpace(r.Host)
	if rawHost == "" {
		return "", false
	}
	reqOrigin, reqScheme, reqHostname, ok := normalizeBareHTTPOrigin("http://" + rawHost)
	if !ok || reqScheme != "http" || isPotentiallyTrustworthyOrigin(reqScheme, reqHostname) {
		return "", false
	}
	if !forwardedHeadersConsistentWithNonSecureOrigin(r.Header, reqOrigin) {
		return "", false
	}
	trimmedPublic := strings.TrimSpace(configuredPublicOrigin)
	if trimmedPublic != "" {
		trimmedPublic = strings.TrimSuffix(trimmedPublic, "/")
		pubOrigin, pubScheme, pubHostname, ok := normalizeBareHTTPOrigin(trimmedPublic)
		if !ok || pubScheme != "http" || isPotentiallyTrustworthyOrigin(pubScheme, pubHostname) {
			return "", false
		}
		if reqOrigin != pubOrigin {
			return "", false
		}
		return pubOrigin, true
	}
	if !isNonLoopbackLocalIP(reqHostname) {
		return "", false
	}
	return reqOrigin, true
}

func forwardedHeadersConsistentWithNonSecureOrigin(header http.Header, reqOrigin string) bool {
	if header == nil {
		return true
	}
	for _, protoHeader := range []string{"X-Forwarded-Proto", "X-Forwarded-Scheme"} {
		for _, raw := range header.Values(protoHeader) {
			for _, part := range strings.Split(raw, ",") {
				if !strings.EqualFold(strings.TrimSpace(part), "http") {
					return false
				}
			}
		}
	}
	for _, tlsFlagHeader := range []string{"Front-End-Https", "X-Forwarded-Ssl"} {
		for _, raw := range header.Values(tlsFlagHeader) {
			for _, part := range strings.Split(raw, ",") {
				token := strings.TrimSpace(part)
				if token == "" || strings.EqualFold(token, "on") || !strings.EqualFold(token, "off") {
					return false
				}
			}
		}
	}
	for _, raw := range header.Values("X-Forwarded-Host") {
		for _, part := range strings.Split(raw, ",") {
			fwdHost := strings.TrimSpace(part)
			if fwdHost == "" {
				return false
			}
			fwdOrigin, fwdScheme, _, ok := normalizeBareHTTPOrigin("http://" + fwdHost)
			if !ok || fwdScheme != "http" || fwdOrigin != reqOrigin {
				return false
			}
		}
	}
	for _, raw := range header.Values("Forwarded") {
		if strings.TrimSpace(raw) == "" {
			return false
		}
		elements, ok := splitHTTPHeaderList(raw, ',')
		if !ok || len(elements) == 0 {
			return false
		}
		for _, rawElem := range elements {
			elem := strings.TrimSpace(rawElem)
			if elem == "" {
				return false
			}
			pairs, ok := splitHTTPHeaderList(elem, ';')
			if !ok || len(pairs) == 0 {
				return false
			}
			seenParams := make(map[string]bool, len(pairs))
			for _, rawPair := range pairs {
				pair := strings.TrimSpace(rawPair)
				if pair == "" {
					return false
				}
				eq := strings.IndexByte(pair, '=')
				if eq <= 0 {
					return false
				}
				paramName := strings.ToLower(strings.TrimSpace(pair[:eq]))
				rawVal := strings.TrimSpace(pair[eq+1:])
				if !isHTTPToken(paramName) || rawVal == "" || seenParams[paramName] {
					return false
				}
				seenParams[paramName] = true
				val, ok := parseForwardedParamValue(rawVal)
				if !ok {
					return false
				}
				switch paramName {
				case "proto":
					if !strings.EqualFold(val, "http") {
						return false
					}
				case "host":
					fwdOrigin, fwdScheme, _, ok := normalizeBareHTTPOrigin("http://" + val)
					if !ok || fwdScheme != "http" || fwdOrigin != reqOrigin {
						return false
					}
				}
			}
		}
	}
	return true
}

func parseForwardedParamValue(raw string) (string, bool) {
	if raw == "" {
		return "", false
	}
	if strings.HasPrefix(raw, "\"") {
		if len(raw) < 2 || !strings.HasSuffix(raw, "\"") {
			return "", false
		}
		var out strings.Builder
		out.Grow(len(raw) - 2)
		escaped := false
		for index := 1; index < len(raw)-1; index++ {
			ch := raw[index]
			if (ch < 0x20 && ch != '\t') || ch >= 0x7f {
				return "", false
			}
			if escaped {
				out.WriteByte(ch)
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
				continue
			}
			if ch == '"' {
				return "", false
			}
			out.WriteByte(ch)
		}
		if escaped {
			return "", false
		}
		return out.String(), true
	}
	for index := range len(raw) {
		ch := raw[index]
		if ch <= 0x20 || ch >= 0x7f || ch == '"' {
			return "", false
		}
	}
	return raw, true
}

func normalizeBareHTTPOrigin(raw string) (origin string, scheme string, hostname string, ok bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "", "", false
	}
	for index := range len(trimmed) {
		ch := trimmed[index]
		if ch <= 0x20 || ch >= 0x7f {
			return "", "", "", false
		}
	}
	if strings.ContainsAny(trimmed, "%@?#\\") {
		return "", "", "", false
	}
	schemeSep := strings.Index(trimmed, "://")
	if schemeSep <= 0 {
		return "", "", "", false
	}
	scheme = strings.ToLower(trimmed[:schemeSep])
	if scheme != "http" && scheme != "https" {
		return "", "", "", false
	}
	hostport := trimmed[schemeSep+3:]
	if hostport == "" || strings.ContainsRune(hostport, '/') {
		return "", "", "", false
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.User != nil || parsed.Opaque != "" || parsed.Host == "" ||
		parsed.Path != "" || parsed.RawPath != "" || parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
		return "", "", "", false
	}

	var formattedHost string
	var rawPort string
	if strings.HasPrefix(hostport, "[") {
		closeBracket := strings.IndexByte(hostport, ']')
		if closeBracket <= 1 {
			return "", "", "", false
		}
		rawIPv6 := hostport[1:closeBracket]
		if strings.ContainsAny(rawIPv6, "[]") {
			return "", "", "", false
		}
		rest := hostport[closeBracket+1:]
		if rest != "" {
			if !strings.HasPrefix(rest, ":") || len(rest) == 1 {
				return "", "", "", false
			}
			rawPort = rest[1:]
		}
		addr, addrErr := netip.ParseAddr(rawIPv6)
		if addrErr != nil || !addr.Is6() || addr.Zone() != "" {
			return "", "", "", false
		}
		hostname = addr.String()
		formattedHost = "[" + hostname + "]"
	} else {
		if strings.ContainsAny(hostport, "[]") {
			return "", "", "", false
		}
		rawHost := hostport
		if colon := strings.IndexByte(hostport, ':'); colon >= 0 {
			if strings.IndexByte(hostport[colon+1:], ':') >= 0 {
				return "", "", "", false
			}
			rawHost = hostport[:colon]
			rawPort = hostport[colon+1:]
			if rawPort == "" {
				return "", "", "", false
			}
		}
		if rawHost == "" {
			return "", "", "", false
		}
		lowerHost := strings.ToLower(rawHost)
		if addr, addrErr := netip.ParseAddr(lowerHost); addrErr == nil {
			if !addr.Is4() {
				return "", "", "", false
			}
			hostname = addr.String()
			formattedHost = hostname
		} else {
			if !isValidOriginRegName(lowerHost) {
				return "", "", "", false
			}
			hostname = lowerHost
			formattedHost = lowerHost
		}
	}

	if rawPort != "" {
		portNum, portOK := parseValidOriginPort(rawPort)
		if !portOK {
			return "", "", "", false
		}
		if (scheme == "http" && portNum == 80) || (scheme == "https" && portNum == 443) {
			rawPort = ""
		} else {
			rawPort = strconv.Itoa(portNum)
		}
	}

	if rawPort != "" {
		return scheme + "://" + formattedHost + ":" + rawPort, scheme, hostname, true
	}
	return scheme + "://" + formattedHost, scheme, hostname, true
}

func isValidOriginRegName(host string) bool {
	if len(host) == 0 || len(host) > 253 {
		return false
	}
	withoutTrailingDot := strings.TrimSuffix(host, ".")
	if withoutTrailingDot == "" || strings.HasSuffix(withoutTrailingDot, ".") {
		return false
	}
	labels := strings.Split(withoutTrailingDot, ".")
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for index := range len(label) {
			ch := label[index]
			if !((ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') || ch == '-') {
				return false
			}
		}
	}
	lastLabel := labels[len(labels)-1]
	if isAllDigits(lastLabel) || isHexNumberLabel(lastLabel) {
		return false
	}
	return true
}

func isAllDigits(value string) bool {
	if value == "" {
		return false
	}
	for index := range len(value) {
		if value[index] < '0' || value[index] > '9' {
			return false
		}
	}
	return true
}

func isHexNumberLabel(value string) bool {
	if !strings.HasPrefix(value, "0x") {
		return false
	}
	rest := value[2:]
	for index := range len(rest) {
		ch := rest[index]
		if !((ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f')) {
			return false
		}
	}
	return true
}

func parseValidOriginPort(port string) (int, bool) {
	if len(port) == 0 || len(port) > 5 || port[0] == '0' {
		return 0, false
	}
	for index := range len(port) {
		if port[index] < '0' || port[index] > '9' {
			return 0, false
		}
	}
	portNum, err := strconv.Atoi(port)
	if err != nil || portNum < 1 || portNum > 65535 {
		return 0, false
	}
	return portNum, true
}

func isPotentiallyTrustworthyOrigin(scheme, hostname string) bool {
	if strings.EqualFold(scheme, "https") {
		return true
	}
	host := strings.ToLower(strings.TrimSpace(hostname))
	trimmedDot := strings.TrimSuffix(host, ".")
	if trimmedDot == "localhost" || strings.HasSuffix(trimmedDot, ".localhost") {
		return true
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if addr.Unmap().IsLoopback() {
			return true
		}
	}
	return false
}

func isNonLoopbackLocalIP(hostname string) bool {
	parsed, err := netip.ParseAddr(strings.TrimSpace(hostname))
	if err != nil || parsed.Zone() != "" {
		return false
	}
	addr := parsed.Unmap()
	if !addr.IsValid() || addr.IsLoopback() || addr.IsUnspecified() || addr.IsMulticast() {
		return false
	}
	return addr.IsPrivate() || addr.IsLinkLocalUnicast() || sharedAddressSpacePrefix.Contains(addr)
}

func normalizeRefererOrigin(rawReferer string) (string, bool) {
	trimmed := strings.TrimSpace(rawReferer)
	if trimmed == "" {
		return "", false
	}
	for index := range len(trimmed) {
		ch := trimmed[index]
		if ch <= 0x20 || ch >= 0x7f {
			return "", false
		}
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.User != nil || parsed.Opaque != "" || parsed.Host == "" {
		return "", false
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", false
	}
	schemeSep := strings.Index(trimmed, "://")
	if schemeSep <= 0 {
		return "", false
	}
	afterScheme := trimmed[schemeSep+3:]
	authorityEnd := len(afterScheme)
	if idx := strings.IndexAny(afterScheme, "/?#"); idx >= 0 {
		authorityEnd = idx
	}
	rawAuthority := afterScheme[:authorityEnd]
	if rawAuthority == "" || strings.ContainsAny(rawAuthority, "%@\\") {
		return "", false
	}
	origin, _, _, ok := normalizeBareHTTPOrigin(scheme + "://" + rawAuthority)
	if !ok {
		return "", false
	}
	return origin, true
}

func acceptsAdminEmbedOrImageOnly(acceptHeader string) bool {
	if strings.TrimSpace(acceptHeader) == "" {
		return false
	}
	ranges, ok := splitHTTPHeaderList(acceptHeader, ',')
	if !ok || len(ranges) == 0 {
		return false
	}
	bestAllowed := 0
	bestWildcard := 0
	for _, rawRange := range ranges {
		item := strings.TrimSpace(rawRange)
		if item == "" {
			return false
		}
		parts, ok := splitHTTPHeaderList(item, ';')
		if !ok || len(parts) == 0 {
			return false
		}
		mediaRange := strings.ToLower(strings.TrimSpace(parts[0]))
		mediaType, mediaSubtype, ok := parseMediaRange(mediaRange)
		if !ok {
			return false
		}
		weight := 1000
		seenQ := false
		for _, rawParam := range parts[1:] {
			param := strings.TrimSpace(rawParam)
			if param == "" {
				return false
			}
			eq := strings.IndexByte(param, '=')
			if eq <= 0 {
				return false
			}
			name := strings.ToLower(strings.TrimSpace(param[:eq]))
			val := strings.TrimSpace(param[eq+1:])
			if !isHTTPToken(name) || val == "" {
				return false
			}
			if name == "q" {
				if seenQ {
					return false
				}
				seenQ = true
				parsedQ, ok := parseAcceptQThousandths(val)
				if !ok {
					return false
				}
				weight = parsedQ
			}
		}
		if weight == 0 {
			continue
		}
		if isDisallowedAdminPluginAcceptRange(mediaRange) {
			return false
		}
		if mediaRange == "text/html" || mediaRange == "application/xhtml+xml" || mediaType == "image" {
			if weight > bestAllowed {
				bestAllowed = weight
			}
		}
		if mediaSubtype == "*" && mediaType != "image" {
			if weight > bestWildcard {
				bestWildcard = weight
			}
		}
	}
	return bestAllowed > 0 && bestAllowed > bestWildcard
}

func isDisallowedAdminPluginAcceptRange(mediaRange string) bool {
	switch mediaRange {
	case "text/css",
		"text/javascript",
		"application/javascript",
		"application/x-javascript",
		"text/ecmascript",
		"application/ecmascript",
		"application/json":
		return true
	default:
		return false
	}
}

func splitHTTPHeaderList(input string, sep byte) ([]string, bool) {
	var items []string
	start := 0
	inQuotes := false
	escaped := false
	for index := range len(input) {
		ch := input[index]
		if (ch < 0x20 && ch != '\t') || ch >= 0x7f {
			return nil, false
		}
		if inQuotes {
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
				continue
			}
			if ch == '"' {
				inQuotes = false
			}
			continue
		}
		if ch == '"' {
			inQuotes = true
			continue
		}
		if ch == sep {
			items = append(items, input[start:index])
			start = index + 1
		}
	}
	if inQuotes {
		return nil, false
	}
	items = append(items, input[start:])
	return items, true
}

func parseMediaRange(mediaRange string) (string, string, bool) {
	slash := strings.IndexByte(mediaRange, '/')
	if slash <= 0 || slash != strings.LastIndexByte(mediaRange, '/') || slash == len(mediaRange)-1 {
		return "", "", false
	}
	mediaType := mediaRange[:slash]
	mediaSubtype := mediaRange[slash+1:]
	if mediaType == "*" {
		if mediaSubtype != "*" {
			return "", "", false
		}
		return "*", "*", true
	}
	if !isHTTPToken(mediaType) {
		return "", "", false
	}
	if mediaSubtype != "*" && !isHTTPToken(mediaSubtype) {
		return "", "", false
	}
	return mediaType, mediaSubtype, true
}

func isHTTPToken(value string) bool {
	if value == "" {
		return false
	}
	for index := range len(value) {
		ch := value[index]
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') {
			continue
		}
		switch ch {
		case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
			continue
		default:
			return false
		}
	}
	return true
}

func parseAcceptQThousandths(raw string) (int, bool) {
	if raw == "0" {
		return 0, true
	}
	if raw == "1" {
		return 1000, true
	}
	if strings.HasPrefix(raw, "1.") {
		frac := raw[2:]
		if len(frac) < 1 || len(frac) > 3 {
			return 0, false
		}
		for index := range len(frac) {
			if frac[index] != '0' {
				return 0, false
			}
		}
		return 1000, true
	}
	if strings.HasPrefix(raw, "0.") {
		frac := raw[2:]
		if len(frac) < 1 || len(frac) > 3 {
			return 0, false
		}
		thousandths := 0
		multiplier := 100
		for index := range len(frac) {
			ch := frac[index]
			if ch < '0' || ch > '9' {
				return 0, false
			}
			thousandths += int(ch-'0') * multiplier
			multiplier /= 10
		}
		return thousandths, true
	}
	return 0, false
}

// IsCanonicalPluginResourceRequest reports whether a request addresses exactly
// one plugin resource under the prefix, in the shape the sandbox contract is
// written for. It is the predicate the cross-site admin exemption uses.
//
// A plain prefix test would exempt `%2f`-encoded and dot-segment paths that a
// canonical router rejects, so the exemption would cover requests the contract
// never described. The shape here matches pluginResourceRequestPrefix: a bare
// path, no encoded or doubled separator, no dot segment, and a URI whose path
// is the one parsed.
func IsCanonicalPluginResourceRequest(r *http.Request) bool {
	if r == nil || r.URL == nil {
		return false
	}
	if !IsCPAPluginResourcePath(r.URL.Path) {
		return false
	}
	if r.URL.EscapedPath() != r.URL.Path || (r.URL.RawPath != "" && r.URL.RawPath != r.URL.Path) {
		return false
	}
	if path.Clean(r.URL.Path) != r.URL.Path || strings.Contains(r.URL.Path, "//") {
		return false
	}
	if r.RequestURI != "" && strings.SplitN(r.RequestURI, "?", 2)[0] != r.URL.Path {
		return false
	}
	return pluginResourceRequestPrefix(r.URL.Path) != ""
}
