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

func TestProxyProbeAddressPolicyAndDNSPinning(t *testing.T) {
	for _, raw := range []string{
		"0.0.0.0", "0.0.0.1", "100.100.100.200", "169.254.169.254", "168.63.129.16",
		"192.0.0.192", "192.0.2.1", "198.18.0.1", "198.51.100.1", "203.0.113.1",
		"224.0.0.1", "240.0.0.1", "255.255.255.255",
		"::", "::ffff:100.100.100.200", "::ffff:169.254.169.254", "100::1", "2001:db8::1", "3fff::1",
		"fe80::1", "ff02::1", "fd00:ec2::254",
	} {
		if allowedProbeIP(netip.MustParseAddr(raw)) {
			t.Errorf("allowed blocked metadata/special-use IP %s", raw)
		}
	}
	for _, raw := range []string{
		"1.1.1.1", "8.8.8.8", "2606:4700:4700::1111",
		"127.0.0.1", "::1", "10.0.0.1", "172.16.0.1", "192.168.0.1", "100.64.0.1", "fc00::1",
	} {
		if !allowedProbeIP(netip.MustParseAddr(raw)) {
			t.Errorf("blocked legitimate proxy IP %s", raw)
		}
	}
	pNoDial := proxyProbe{dial: func(context.Context, string, string) (net.Conn, error) {
		t.Fatal("probe dialed a blocked metadata hostname")
		return nil, errors.New("unexpected dial")
	}}
	for _, host := range []string{"metadata.google.internal", "sub.metadata.google.internal", "metadata.goog"} {
		if code := pNoDial.run(t.Context(), proxyEndpoint{"http", host, 80}, nil); code != probeBlocked {
			t.Fatalf("metadata host %s produced %q, want %q", host, code, probeBlocked)
		}
	}
	for _, blockedAddr := range []string{"100.100.100.200", "192.0.0.192", "169.254.169.254", "198.51.100.1", "3fff::1"} {
		if code := pNoDial.run(t.Context(), proxyEndpoint{"http", blockedAddr, 80}, nil); code != probeBlocked {
			t.Fatalf("metadata/non-routable literal %s produced %q, want %q", blockedAddr, code, probeBlocked)
		}
	}
	e := proxyEndpoint{"http", "proxy.example", 8080}
	var p proxyProbe
	for _, badIP := range []string{"::ffff:169.254.169.254", "100.100.100.200", "192.0.0.192"} {
		lookup := func(_ context.Context, network, host string) ([]netip.Addr, error) {
			if network != "ip" || host != "proxy.example." {
				t.Fatalf("unexpected lookup args: %q %q", network, host)
			}
			return []netip.Addr{netip.MustParseAddr("8.8.8.8"), netip.MustParseAddr(badIP)}, nil
		}
		p = proxyProbe{lookup: lookup, dial: func(context.Context, string, string) (net.Conn, error) {
			t.Fatalf("probe dialed DNS result containing blocked address %s", badIP)
			return nil, errors.New("unexpected dial")
		}}
		if code := p.run(t.Context(), e, nil); code != probeBlocked {
			t.Fatalf("mixed DNS result with %s: %q", badIP, code)
		}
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

func TestProxyProbeRealLocalHTTPAndSOCKS5Handshake(t *testing.T) {
	httpLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = httpLn.Close() })
	go func() {
		for {
			conn, err := httpLn.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(2 * time.Second))
				reader := bufio.NewReader(c)
				line, err := reader.ReadString('\n')
				if err != nil || !strings.HasPrefix(line, "OPTIONS * HTTP/1.1") {
					return
				}
				for {
					h, err := reader.ReadString('\n')
					if err != nil || h == "\r\n" {
						break
					}
				}
				_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n")
			}(conn)
		}
	}()

	socksLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = socksLn.Close() })
	go func() {
		for {
			conn, err := socksLn.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(2 * time.Second))
				var head [2]byte
				if _, err := io.ReadFull(c, head[:]); err != nil || head[0] != 5 {
					return
				}
				methods := make([]byte, head[1])
				if _, err := io.ReadFull(c, methods); err != nil {
					return
				}
				if !bytes.Contains(methods, []byte{2}) {
					_, _ = c.Write([]byte{5, 0xff})
					return
				}
				_, _ = c.Write([]byte{5, 2})
				var verLen [2]byte
				if _, err := io.ReadFull(c, verLen[:]); err != nil || verLen[0] != 1 {
					return
				}
				u := make([]byte, verLen[1])
				if _, err := io.ReadFull(c, u); err != nil {
					return
				}
				var pLen [1]byte
				if _, err := io.ReadFull(c, pLen[:]); err != nil {
					return
				}
				p := make([]byte, pLen[0])
				if _, err := io.ReadFull(c, p); err != nil {
					return
				}
				if string(u) == "socks-user" && string(p) == "socks-pass" {
					_, _ = c.Write([]byte{1, 0})
				} else {
					_, _ = c.Write([]byte{1, 1})
				}
			}(conn)
		}
	}()

	closedLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedAddr := closedLn.Addr().String()
	_ = closedLn.Close()

	svc, _, _ := proxyServiceFixture(t)
	var rev uint64
	addItem := func(name, raw string) string {
		t.Helper()
		view, err := svc.Create(t.Context(), rev, ProxyItemInput{Name: name, ProxyURL: raw, Enabled: true})
		if err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		rev = view.Revision
		return view.Items[len(view.Items)-1].ID
	}
	httpID := addItem("local-http", "http://"+httpLn.Addr().String())
	socksOKID := addItem("local-socks-ok", "socks5://socks-user:socks-pass@"+socksLn.Addr().String())
	socksBadID := addItem("local-socks-bad", "socks5://socks-user:wrong-pass@"+socksLn.Addr().String())
	closedID := addItem("local-closed", "http://"+closedAddr)
	res, err := svc.Test(t.Context(), httpID)
	if err != nil || !res.Reachable || res.ErrorCode != "" {
		t.Fatalf("local HTTP proxy probe failed: %+v %v", res, err)
	}
	res, err = svc.Test(t.Context(), socksOKID)
	if err != nil || !res.Reachable || res.ErrorCode != "" {
		t.Fatalf("local SOCKS5 auth proxy probe failed: %+v %v", res, err)
	}
	res, err = svc.Test(t.Context(), socksBadID)
	if err != nil || res.Reachable || res.ErrorCode != probeAuth {
		t.Fatalf("local SOCKS5 bad auth expected %q, got: %+v %v", probeAuth, res, err)
	}
	res, err = svc.Test(t.Context(), closedID)
	if err != nil || res.Reachable || res.ErrorCode != probeConnect {
		t.Fatalf("closed port expected %q, got: %+v %v", probeConnect, res, err)
	}
}
