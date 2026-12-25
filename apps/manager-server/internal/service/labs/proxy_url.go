package labs

import (
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	labsrepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/labs"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/security"
)

const (
	maxProxyURLBytes      = 2048
	maxProxyUserinfoBytes = 255 // The directory supports SOCKS5 username/password auth.
	maxProxyNameBytes     = 80
	maxProxyNoteBytes     = 512
	maxProxyGroupBytes    = 80
	maxProxyTags          = 8
	maxProxyTagBytes      = 40
)

type proxyEndpoint struct {
	scheme, host string
	port         uint16
}

func endpointOf(item labsrepo.ProxyRecord) proxyEndpoint {
	return proxyEndpoint{item.Scheme, item.Host, item.Port}
}

func (e proxyEndpoint) valid() bool {
	host, ok := canonicalProxyHost(e.host)
	return validProxyScheme(e.scheme) && ok && host == e.host && e.port != 0
}

func (e proxyEndpoint) url(user *url.Userinfo) string {
	u := url.URL{Scheme: e.scheme, Host: net.JoinHostPort(e.host, strconv.Itoa(int(e.port))), User: user}
	return u.String()
}

func validProxyScheme(s string) bool {
	return s == "http" || s == "https" || s == "socks5" || s == "socks5h"
}

func parseProxyURL(raw string) (proxyEndpoint, *url.Userinfo, error) {
	bad := func() (proxyEndpoint, *url.Userinfo, error) { return proxyEndpoint{}, nil, ErrInvalidProxyItem }
	if raw == "" || len(raw) > maxProxyURLBytes || !utf8.ValidString(raw) || strings.ContainsAny(raw, "\\?#") || strings.Count(raw, "@") > 1 || strings.ContainsFunc(raw, proxySpaceOrControl) {
		return bad()
	}
	u, err := url.Parse(raw)
	if err != nil || !validProxyScheme(u.Scheme) || u.Opaque != "" || u.Host == "" || u.Path != "" {
		return bad()
	}
	host, port, err := net.SplitHostPort(u.Host)
	if err != nil || port == "" || strings.Contains(u.Host, "%") {
		return bad()
	}
	host, ok := canonicalProxyHost(host)
	if !ok || strings.HasPrefix(u.Host, "[") != strings.Contains(host, ":") {
		return bad()
	}
	for i := range len(port) {
		if port[i] < '0' || port[i] > '9' {
			return bad()
		}
	}
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || n == 0 {
		return bad()
	}
	e := proxyEndpoint{u.Scheme, host, uint16(n)}
	if u.User != nil {
		name := u.User.Username()
		password, present := u.User.Password()
		if !present || strings.Contains(name, ":") || !validProxyUserinfo(name) || !validProxyUserinfo(password) || len(e.url(u.User)) > maxProxyURLBytes {
			return bad()
		}
	}
	return e, u.User, nil
}

func proxySpaceOrControl(r rune) bool {
	return unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
}

func validProxyUserinfo(s string) bool {
	return s != "" && len(s) <= maxProxyUserinfoBytes && utf8.ValidString(s) && !strings.ContainsFunc(s, proxySpaceOrControl)
}

func canonicalProxyHost(host string) (string, bool) {
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.String(), ip.Zone() == "" && !ip.Is4In6()
	}
	if host == "" || len(host) > 253 {
		return "", false
	}
	// Reject ambiguous numeric addresses rather than passing them to a resolver.
	numeric := true
	for _, label := range strings.Split(host, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", false
		}
		for i := range len(label) {
			c := label[i]
			if c >= '0' && c <= '9' {
				continue
			}
			numeric = false
			if c != '-' && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') {
				return "", false
			}
		}
	}
	return strings.ToLower(host), !numeric
}

func validProxyMetadata(in ProxyItemInput, user *url.Userinfo) bool {
	valid := func(value string, max int, multiline bool) bool {
		if len(value) > max || !utf8.ValidString(value) || containsCredentialURL(value) {
			return false
		}
		for _, r := range value {
			if (!multiline || (r != '\n' && r != '\t')) && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r)) {
				return false
			}
		}
		if user != nil {
			password, _ := user.Password()
			// Metadata is not a credential channel. Reject explicit fragments
			// without making every character of a very short password unusable.
			_, escapedPassword, _ := strings.Cut(user.String(), ":")
			if value == password || value == user.Username() || strings.Contains(value, user.String()+"@") ||
				(len(password) >= 4 && (strings.Contains(value, password) || strings.Contains(value, escapedPassword))) {
				return false
			}
		}
		return true
	}
	if strings.TrimSpace(in.Name) == "" || !valid(in.Name, maxProxyNameBytes, false) || !valid(in.Note, maxProxyNoteBytes, true) || !valid(in.FallbackGroup, maxProxyGroupBytes, false) || len(in.Tags) > maxProxyTags {
		return false
	}
	for _, tag := range in.Tags {
		if strings.TrimSpace(tag) == "" || !valid(tag, maxProxyTagBytes, false) {
			return false
		}
	}
	return true
}

func containsCredentialURL(value string) bool {
	for _, field := range strings.Fields(value) {
		if _, rest, ok := strings.Cut(field, "://"); ok {
			authority := strings.SplitN(rest, "/", 2)[0]
			if strings.Contains(authority, "@") {
				return true
			}
		}
	}
	return false
}

func credentialPrefix(id string) string { return "labs:proxy_directory:v1:" + id + "\n" }

func (s *ProxyDirectory) openCredentials(item labsrepo.ProxyRecord) (*url.Userinfo, error) {
	if item.CredentialEnvelope == "" {
		return nil, nil
	}
	if s.protector == nil || !security.IsValidProtectedEnvelope(item.CredentialEnvelope) {
		return nil, ErrProxyCredentialsUnavailable
	}
	plain, err := s.protector.UnprotectString(item.CredentialEnvelope)
	if err != nil {
		return nil, ErrProxyCredentialsUnavailable
	}
	rawURL, ok := strings.CutPrefix(plain, credentialPrefix(item.ID))
	if !ok {
		return nil, ErrProxyCredentialsUnavailable
	}
	endpoint, user, err := parseProxyURL(rawURL)
	if err != nil || user == nil || endpoint != endpointOf(item) || endpoint.url(user) != rawURL {
		return nil, ErrProxyCredentialsUnavailable
	}
	return user, nil
}
