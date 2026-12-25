package labs

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestProxyProbePublicAddressPolicyAndDNSPinning(t *testing.T) {
	for _, raw := range []string{
		"0.0.0.1", "127.0.0.1", "10.0.0.1", "100.64.0.1", "169.254.169.254", "168.63.129.16", "172.16.0.1",
		"192.168.0.1", "192.0.2.1", "198.18.0.1", "203.0.113.1", "224.0.0.1", "240.0.0.1", "255.255.255.255",
		"::", "::1", "::ffff:127.0.0.1", "64:ff9b::a00:1", "2001:db8::2", "2002:7f00:1::", "fc00::1", "fe80::1", "ff02::1",
	} {
		if publicProbeIP(netip.MustParseAddr(raw)) {
			t.Errorf("allowed special-use test IP %s", raw)
		}
	}
	for _, raw := range []string{"1.1.1.1", "8.8.8.8", "2606:4700:4700::1111"} {
		if !publicProbeIP(netip.MustParseAddr(raw)) {
			t.Errorf("blocked global test IP %s", raw)
		}
	}
	e := proxyEndpoint{"http", "proxy.example", 8080}
	lookup := func(_ context.Context, network, host string) ([]netip.Addr, error) {
		if network != "ip" || host != "proxy.example." {
			t.Fatalf("lookup was not fully qualified: %q %q", network, host)
		}
		return []netip.Addr{netip.MustParseAddr("8.8.8.8"), netip.MustParseAddr("::ffff:10.0.0.1")}, nil
	}
	p := proxyProbe{lookup: lookup, dial: func(context.Context, string, string) (net.Conn, error) {
		t.Fatal("probe dialed a mixed public/non-public DNS result")
		return nil, errors.New("unexpected dial")
	}}
	if code := p.run(t.Context(), e, nil); code != probeBlocked {
		t.Fatalf("mixed DNS result: %q", code)
	}
	p.lookup = func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("2606:4700:4700::1111"), netip.MustParseAddr("8.8.8.8")}, nil
	}
	calls := 0
	p.dial = func(_ context.Context, network, address string) (net.Conn, error) {
		calls++
		if network != "tcp" || address != "[2606:4700:4700::1111]:8080" {
			t.Fatalf("dial did not pin the validated numeric endpoint: %q %q", network, address)
		}
		return nil, errors.New("upstream-secret-sentinel")
	}
	if code := p.run(t.Context(), e, nil); code != probeConnect || calls != 1 {
		t.Fatalf("dial did not use one pinned endpoint: code=%q calls=%d", code, calls)
	}
}

func TestProxyProbeHTTPHandshakeNoRedirectOrForwarding(t *testing.T) {
	for _, tc := range []struct{ name, response, want string }{
		{"ok", "HTTP/1.1 200 OK\r\n", ""},
		{"options-not-supported", "HTTP/1.1 405 Method Not Allowed\r\n", ""},
		{"auth-rejected", "HTTP/1.0 407 Proxy Authentication Required\r\n", probeAuth},
		{"redirect", "HTTP/1.1 302 Found\r\nLocation: http://127.0.0.1:80\r\n\r\n", probeHandshake},
		{"unbounded-line", "HTTP/1.1 200 " + strings.Repeat("x", maxProxyHTTPStatusLine) + "\r\n", probeHandshake},
		{"malformed", "HTTP/1.1 2x0 status\r\n", probeHandshake},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, _, _ := proxyServiceFixture(t)
			id := createProxy(t, svc, "http://user:pass@proxy.example:8080")
			var calls atomic.Int32
			svc.probe = proxyProbe{
				lookup: func(context.Context, string, string) ([]netip.Addr, error) {
					return []netip.Addr{netip.MustParseAddr("8.8.8.8")}, nil
				},
				dial: func(ctx context.Context, network, address string) (net.Conn, error) {
					deadline, bounded := ctx.Deadline()
					if !bounded || time.Until(deadline) > proxyTestTimeout || address != "8.8.8.8:8080" || network != "tcp" || calls.Add(1) != 1 {
						t.Error("probe attempted an unbounded or redirected connection")
						return nil, errors.New("unexpected dial")
					}
					return proxyPipeFixture(t, func(server net.Conn) {
						reader := bufio.NewReader(server)
						var request strings.Builder
						for {
							line, err := reader.ReadString('\n')
							if err != nil {
								t.Errorf("request ended before headers: %v", err)
								return
							}
							request.WriteString(line)
							if line == "\r\n" {
								break
							}
						}
						want := "OPTIONS * HTTP/1.1\r\nHost: proxy.example:8080\r\nConnection: close\r\nProxy-Authorization: Basic dXNlcjpwYXNz\r\n\r\n"
						if request.String() != want {
							t.Error("unexpected proxy handshake wire request")
						}
						_, _ = io.WriteString(server, tc.response)
						if _, err := reader.ReadByte(); !errors.Is(err, io.EOF) {
							t.Error("probe did not close after the bounded response")
						}
					}), nil
				},
			}
			result, err := svc.Test(t.Context(), id)
			if err != nil || result.ErrorCode != tc.want || result.Reachable != (tc.want == "") || result.TestedAtMS != 1700000000000 || calls.Load() != 1 {
				t.Fatalf("unexpected handshake result: %+v %v", result, err)
			}
		})
	}
}

func TestProxyProbeTLSHandshakeFailsWithoutSendingCredentials(t *testing.T) {
	// A plain HTTP endpoint cannot downgrade an HTTPS proxy. It only receives
	// a TLS ClientHello, not proxy authorization or an HTTP request.
	p := proxyProbe{dial: func(_ context.Context, _, _ string) (net.Conn, error) {
		return proxyPipeFixture(t, func(server net.Conn) {
			var header [5]byte
			if _, err := io.ReadFull(server, header[:]); err != nil || header[0] != 22 || header[1] != 3 {
				t.Error("client did not begin with TLS")
				return
			}
			size := (int(header[3]) << 8) | int(header[4])
			payload := make([]byte, size)
			if _, err := io.ReadFull(server, payload); err != nil || bytes.Contains(payload, []byte("dXNlcjpwYXNz")) {
				t.Error("TLS handshake read failed or leaked proxy authorization")
				return
			}
			_, _ = io.WriteString(server, "HTTP/1.1 200 OK\r\n")
		}), nil
	}}
	if got := p.run(t.Context(), proxyEndpoint{"https", "8.8.8.8", 443}, url.UserPassword("user", "pass")); got != probeTLS {
		t.Fatalf("invalid TLS peer produced %q, want %q", got, probeTLS)
	}
	p.dial = func(context.Context, string, string) (net.Conn, error) { return nil, context.DeadlineExceeded }
	if got := p.run(t.Context(), proxyEndpoint{"https", "8.8.8.8", 443}, nil); got != probeTimeout {
		t.Fatalf("deadline produced %q, want %q", got, probeTimeout)
	}
}

func proxyPipeFixture(t *testing.T, serve func(net.Conn)) net.Conn {
	t.Helper()
	client, server := net.Pipe()
	done := make(chan struct{})
	// A failed expectation cannot leave test cleanup waiting indefinitely.
	_ = server.SetDeadline(time.Now().Add(time.Second))
	go func() {
		defer close(done)
		defer server.Close()
		serve(server)
	}()
	t.Cleanup(func() {
		_ = client.Close()
		<-done
	})
	return client
}

func TestProxyProbeSOCKSOnlyUsesMethodAndAuthHandshake(t *testing.T) {
	for _, tc := range []struct {
		name                           string
		user                           *url.Userinfo
		selection, authReply, wantAuth []byte
		want                           string
	}{
		{name: "no-auth", selection: []byte{5, 0}},
		{name: "auth", user: url.UserPassword("user", "pass"), selection: []byte{5, 2}, authReply: []byte{1, 0}, wantAuth: []byte("\x01\x04user\x04pass")},
		{name: "auth-rejected", user: url.UserPassword("user", "pass"), selection: []byte{5, 2}, authReply: []byte{1, 1}, wantAuth: []byte("\x01\x04user\x04pass"), want: probeAuth},
		{name: "no-auth-downgrade", user: url.UserPassword("user", "pass"), selection: []byte{5, 0}, want: probeAuth},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := proxyProbe{dial: func(_ context.Context, _, _ string) (net.Conn, error) {
				return proxyPipeFixture(t, func(server net.Conn) {
					wantMethod := byte(0)
					if tc.user != nil {
						wantMethod = 2
					}
					wire := make([]byte, 3)
					if _, err := io.ReadFull(server, wire); err != nil || !bytes.Equal(wire, []byte{5, 1, wantMethod}) {
						t.Error("unexpected SOCKS methods")
						return
					}
					_, _ = server.Write(tc.selection)
					if tc.wantAuth != nil {
						wire = make([]byte, len(tc.wantAuth))
						if _, err := io.ReadFull(server, wire); err != nil || !bytes.Equal(wire, tc.wantAuth) {
							t.Error("unexpected SOCKS credentials handshake")
							return
						}
						_, _ = server.Write(tc.authReply)
					}
					if n, err := server.Read(wire); n != 0 || !errors.Is(err, io.EOF) {
						t.Error("SOCKS probe sent a destination or did not close")
					}
				}), nil
			}}
			if got := p.run(t.Context(), proxyEndpoint{"socks5h", "1.1.1.1", 1080}, tc.user); got != tc.want {
				t.Fatalf("SOCKS test code=%q, want %q", got, tc.want)
			}
		})
	}
}

func TestProxyTestBudgetSharedAndNonWaiting(t *testing.T) {
	svc, _, _ := proxyServiceFixture(t)
	id := createProxy(t, svc, "http://8.8.8.8:8080")
	entered, release := make(chan struct{}, proxyTestLimit), make(chan struct{})
	releaseWorkers := func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}
	defer releaseWorkers()
	svc.probe.dial = func(ctx context.Context, _, _ string) (net.Conn, error) {
		entered <- struct{}{}
		select {
		case <-release:
			return nil, errors.New("fixture dial failed")
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	other := NewProxyDirectory(svc.repo, nil)
	other.probe = svc.probe
	results := make(chan error, proxyTestLimit)
	for range proxyTestLimit {
		go func() {
			_, err := svc.Test(t.Context(), id)
			results <- err
		}()
	}
	for range proxyTestLimit {
		select {
		case <-entered:
		case <-time.After(proxyTestTimeout):
			t.Fatal("test did not acquire the probe budget")
		}
	}
	if _, err := other.Test(t.Context(), id); !errors.Is(err, ErrProxyTestBusy) {
		t.Fatalf("full process budget did not reject another test: %v", err)
	}
	releaseWorkers()
	for range proxyTestLimit {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
}
