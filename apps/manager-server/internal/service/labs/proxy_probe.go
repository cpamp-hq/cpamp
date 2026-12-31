package labs

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	proxyTestLimit         = 4
	proxyTestTimeout       = 5 * time.Second
	maxProxyDNSAnswers     = 32
	maxProxyHTTPStatusLine = 1024
)

const (
	probeBlocked   = "destination_blocked"
	probeDNS       = "dns_failed"
	probeConnect   = "connect_failed"
	probeTLS       = "tls_failed"
	probeHandshake = "handshake_failed"
	probeAuth      = "authentication_failed"
	probeTimeout   = "timeout"
)

// All directory services in this process share the same non-waiting budget.
var proxyTestSlots = make(chan struct{}, proxyTestLimit)

// Dependencies are private so callers cannot bypass destination validation.
type proxyProbe struct {
	lookup func(context.Context, string, string) ([]netip.Addr, error)
	dial   func(context.Context, string, string) (net.Conn, error)
}

func newProxyProbe() proxyProbe {
	return proxyProbe{lookup: net.DefaultResolver.LookupNetIP, dial: (&net.Dialer{}).DialContext}
}

type ProxyTestResult struct {
	Reachable  bool   `json:"reachable"`
	LatencyMS  int64  `json:"latency_ms"`
	ErrorCode  string `json:"error_code"`
	TestedAtMS int64  `json:"tested_at_ms"`
}

func (s *ProxyDirectory) Test(ctx context.Context, id string) (ProxyTestResult, error) {
	select {
	case proxyTestSlots <- struct{}{}:
		defer func() { <-proxyTestSlots }()
	default:
		return ProxyTestResult{}, ErrProxyTestBusy
	}
	start := time.Now()
	ctx, cancel := context.WithTimeout(ctx, proxyTestTimeout)
	defer cancel()
	item, err := s.activeItem(ctx, id)
	if err != nil {
		return ProxyTestResult{}, err
	}
	user, err := s.openCredentials(item)
	if err != nil {
		return ProxyTestResult{}, err
	}
	code := s.probe.run(ctx, endpointOf(item), user)
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		code = probeTimeout
	} else if err := ctx.Err(); err != nil {
		return ProxyTestResult{}, err
	}
	return ProxyTestResult{Reachable: code == "", LatencyMS: time.Since(start).Milliseconds(), ErrorCode: code, TestedAtMS: s.now().UnixMilli()}, nil
}

func (p proxyProbe) run(ctx context.Context, endpoint proxyEndpoint, user *url.Userinfo) string {
	address, code := p.destination(ctx, endpoint)
	if code != "" {
		return code
	}
	if ctx.Err() != nil {
		return probeTimeout
	}
	conn, err := p.dial(ctx, "tcp", address)
	if err != nil {
		return probeFailure(err, probeConnect)
	}
	defer conn.Close()
	// Closing the socket handles request cancellation even before the hard
	// deadline, including while blocked in TLS, Write or Read.
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetDeadline(deadline); err != nil {
			return probeFailure(err, probeConnect)
		}
	}
	if endpoint.scheme == "https" {
		tlsConn := tls.Client(conn, &tls.Config{ServerName: endpoint.host, MinVersion: tls.VersionTLS12})
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			return probeFailure(err, probeTLS)
		}
		return probeHTTP(tlsConn, endpoint, user)
	}
	if endpoint.scheme == "http" {
		return probeHTTP(conn, endpoint, user)
	}
	return probeSOCKS5(conn, user)
}

func (p proxyProbe) destination(ctx context.Context, endpoint proxyEndpoint) (string, string) {
	if ip, err := netip.ParseAddr(endpoint.host); err == nil {
		if !allowedProbeIP(ip) {
			return "", probeBlocked
		}
		return net.JoinHostPort(ip.Unmap().String(), strconv.Itoa(int(endpoint.port))), ""
	}
	if blockedProbeHost(endpoint.host) {
		return "", probeBlocked
	}
	// Resolve dotted hostnames as absolute FQDNs so resolver search domains
	// cannot redirect them; single-label names (e.g. localhost or sidecar
	// services) resolve directly. Pin one numeric IP only after validating
	// every returned answer. No fallback, redial, or redirect is performed.
	lookupHost := endpoint.host
	if strings.Contains(lookupHost, ".") && !strings.HasSuffix(lookupHost, ".") {
		lookupHost += "."
	}
	ips, err := p.lookup(ctx, "ip", lookupHost)
	if err != nil || len(ips) == 0 {
		return "", probeFailure(err, probeDNS)
	}
	if len(ips) > maxProxyDNSAnswers {
		return "", probeBlocked
	}
	for _, ip := range ips {
		if !allowedProbeIP(ip) {
			return "", probeBlocked
		}
	}
	return net.JoinHostPort(ips[0].Unmap().String(), strconv.Itoa(int(endpoint.port))), ""
}

func blockedProbeHost(host string) bool {
	switch host {
	case "metadata.google.internal", "metadata.goog", "metadata.azure.com",
		"metadata.tencentyun.com", "metadata.aliyun.com",
		"instance-data", "instance-data.ec2.internal":
		return true
	}
	return strings.HasSuffix(host, ".metadata.google.internal")
}

// Special-use, cloud metadata, documentation, and non-routable allocations
// that must never be dialed by the manual proxy handshake probe. Loopback and
// private LAN/Docker addresses remain allowed for self-hosted proxies.
var excludedProbeNetworks = [...]netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.100.100.200/32"), // Alibaba Cloud ECS IMDS
	netip.MustParsePrefix("168.63.129.16/32"),   // Azure wire server / metadata
	netip.MustParsePrefix("192.0.0.0/24"),       // IETF protocol assignments (incl. 192.0.0.192 OCI legacy metadata)
	netip.MustParsePrefix("192.0.2.0/24"),       // TEST-NET-1 documentation
	netip.MustParsePrefix("198.18.0.0/15"),      // Benchmarking
	netip.MustParsePrefix("198.51.100.0/24"),    // TEST-NET-2 documentation
	netip.MustParsePrefix("203.0.113.0/24"),     // TEST-NET-3 documentation
	netip.MustParsePrefix("240.0.0.0/4"),        // Reserved + 255.255.255.255/32 broadcast
	netip.MustParsePrefix("100::/64"),           // IPv6 discard-only
	netip.MustParsePrefix("2001:db8::/32"),      // IPv6 documentation
	netip.MustParsePrefix("3fff::/20"),          // RFC 9637 IPv6 documentation
	netip.MustParsePrefix("fd00:ec2::254/128"),  // AWS IPv6 IMDS
}

func allowedProbeIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if ip.Zone() != "" || ip.IsUnspecified() || ip.IsMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsLinkLocalMulticast() || ip.IsLinkLocalUnicast() {
		return false
	}
	for _, excluded := range excludedProbeNetworks {
		if excluded.Contains(ip) {
			return false
		}
	}
	return true
}

func probeFailure(err error, failure string) string {
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
		return probeTimeout
	}
	return failure
}

func probeHTTP(conn net.Conn, endpoint proxyEndpoint, user *url.Userinfo) string {
	var req strings.Builder
	req.WriteString("OPTIONS * HTTP/1.1\r\nHost: ")
	req.WriteString(net.JoinHostPort(endpoint.host, strconv.Itoa(int(endpoint.port))))
	req.WriteString("\r\nConnection: close\r\n")
	if user != nil {
		password, _ := user.Password()
		req.WriteString("Proxy-Authorization: Basic ")
		req.WriteString(base64.StdEncoding.EncodeToString([]byte(user.Username() + ":" + password)))
		req.WriteString("\r\n")
	}
	req.WriteString("\r\n")
	if _, err := io.WriteString(conn, req.String()); err != nil {
		return probeFailure(err, probeHandshake)
	}
	// Only the first bounded status line is interpreted. No header or body is
	// parsed, no CONNECT or forwarding request is issued, and no redirect follows.
	line, err := bufio.NewReaderSize(conn, maxProxyHTTPStatusLine).ReadSlice('\n')
	if err != nil {
		return probeFailure(err, probeHandshake)
	}
	if len(line) < len("HTTP/1.1 200\r\n") || (string(line[:9]) != "HTTP/1.0 " && string(line[:9]) != "HTTP/1.1 ") ||
		line[len(line)-2] != '\r' || (len(line) > 14 && line[12] != ' ') {
		return probeHandshake
	}
	for _, digit := range line[9:12] {
		if digit < '0' || digit > '9' {
			return probeHandshake
		}
	}
	for _, c := range line[12 : len(line)-2] {
		if (c < 0x20 && c != '\t') || c == 0x7f {
			return probeHandshake
		}
	}
	if string(line[9:12]) == "407" {
		return probeAuth
	}
	if line[9] < '2' || line[9] > '5' || line[9] == '3' {
		return probeHandshake
	}
	return ""
}

func probeSOCKS5(conn net.Conn, user *url.Userinfo) string {
	method := byte(0)
	if user != nil {
		method = 2
	}
	if _, err := conn.Write([]byte{5, 1, method}); err != nil {
		return probeFailure(err, probeHandshake)
	}
	var replied [2]byte
	if _, err := io.ReadFull(conn, replied[:]); err != nil {
		return probeFailure(err, probeHandshake)
	}
	if replied[0] != 5 {
		return probeHandshake
	}
	if replied[1] != method {
		return probeAuth
	}
	if user == nil {
		return ""
	}
	name := user.Username()
	password, _ := user.Password()
	request := make([]byte, 0, 3+len(name)+len(password))
	request = append(request, 1, byte(len(name)))
	request = append(request, name...)
	request = append(request, byte(len(password)))
	request = append(request, password...)
	if _, err := conn.Write(request); err != nil {
		return probeFailure(err, probeHandshake)
	}
	if _, err := io.ReadFull(conn, replied[:]); err != nil {
		return probeFailure(err, probeHandshake)
	}
	if replied != [2]byte{1, 0} {
		return probeAuth
	}
	return ""
}
