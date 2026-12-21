package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultNativeRuntimeAddr        = "127.0.0.1:18318"
	DefaultNativeManagerAddr        = "127.0.0.1:18319"
	DefaultNativeIngressControlAddr = "127.0.0.1:18320"
	DefaultNativeIngressPublicAddr  = "0.0.0.0:18317"
	DefaultNativeCPAAddr            = "127.0.0.1:8317"
)

type nativePathsAndAddrs struct {
	HomeDir             string
	BinDir              string
	DataDir             string
	RunDir              string
	LogDir              string
	PIDFile             string
	LogFile             string
	RuntimeDataDir      string
	JournalPath         string
	RuntimeRoot         string
	IngressStateDir     string
	TokenFile           string
	LauncherTokenFile   string
	IngressControlTokenFile string
	BootstrapKeyFile    string
	IngressPublicAddr   string
	RuntimeAddr         string
	ManagerAddr         string
	IngressControlAddr  string
	RuntimeCPAAddr      string
	LauncherControlAddr string
}

func resolveNativePathsAndAddrs(homeDir string, envMap map[string]string) (nativePathsAndAddrs, error) {
	get := func(k string) string { return strings.TrimSpace(envMap[k]) }

	binDir := firstNonEmptyString(get("CPAMP_NATIVE_BIN_DIR"), filepath.Join(homeDir, "bin"))
	dataDir := firstNonEmptyString(get("CPAMP_NATIVE_DATA_DIR"), filepath.Join(homeDir, "data"))
	runDir := firstNonEmptyString(get("CPAMP_NATIVE_RUN_DIR"), filepath.Join(homeDir, "run"))
	logDir := firstNonEmptyString(get("CPAMP_NATIVE_LOG_DIR"), filepath.Join(homeDir, "logs"))
	pidFile := firstNonEmptyString(get("CPAMP_NATIVE_PID_FILE"), filepath.Join(runDir, "cpamp.pid"))
	logFile := firstNonEmptyString(get("CPAMP_NATIVE_LOG_FILE"), filepath.Join(logDir, "cpamp.log"))
	runtimeDataDir := firstNonEmptyString(get("CPAMP_RUNTIME_DATA_DIR"), filepath.Join(dataDir, "runtime"))
	journalPath := firstNonEmptyString(get("CPAMP_RUNTIME_JOURNAL_PATH"), filepath.Join(runtimeDataDir, "supervisor", "operations.sqlite"))
	runtimeRoot := filepath.Dir(filepath.Dir(filepath.Clean(journalPath)))
	tokenFile := firstNonEmptyString(get("CPAMP_RUNTIME_TOKEN_FILE"), filepath.Join(runDir, "runtime-token"))
	launcherTokenFile := filepath.Join(filepath.Dir(tokenFile), "launcher-token")
	ingressControlTokenFile := filepath.Join(filepath.Dir(tokenFile), "ingress-control-token")
	bootstrapKeyFile := filepath.Join(runDir, "gateway-bootstrap-key")

	ingressAddr, err := resolveNativeIngressAddr(envMap)
	if err != nil {
		return nativePathsAndAddrs{}, err
	}
	runtimeAddr, err := resolveNativeLoopbackServiceAddr(
		"runtime-supervisor",
		get("CPAMP_RUNTIME_ADDR"),
		get("CPAMP_RUNTIME_PORT"),
		get("CPAMP_RUNTIME_URL"),
		DefaultNativeRuntimeAddr,
	)
	if err != nil {
		return nativePathsAndAddrs{}, err
	}
	managerAddr, err := resolveNativeLoopbackServiceAddr(
		"manager",
		get("CPAMP_MANAGER_ADDR"),
		get("CPAMP_MANAGER_PORT"),
		get("CPAMP_MANAGER_URL"),
		DefaultNativeManagerAddr,
	)
	if err != nil {
		return nativePathsAndAddrs{}, err
	}
	ingressControlAddr, err := resolveNativeLoopbackServiceAddr(
		"ingress-control",
		get("CPAMP_INGRESS_CONTROL_ADDR"),
		get("CPAMP_INGRESS_CONTROL_PORT"),
		get("CPAMP_INGRESS_CONTROL_URL"),
		DefaultNativeIngressControlAddr,
	)
	if err != nil {
		return nativePathsAndAddrs{}, err
	}
	cpaURLFallback := get("CPAMP_GATEWAY_URL")
	cpaAddr, err := resolveNativeLoopbackServiceAddr(
		"cpa",
		get("CPAMP_RUNTIME_CPA_ADDR"),
		get("CPAMP_CPA_PORT"),
		cpaURLFallback,
		DefaultNativeCPAAddr,
	)
	if err != nil {
		return nativePathsAndAddrs{}, err
	}
	launcherControlAddr, err := ValidateLoopbackListenAddr(firstNonEmptyString(get("CPAMP_LAUNCHER_CONTROL_ADDR"), DefaultLauncherControlAddr))
	if err != nil {
		return nativePathsAndAddrs{}, err
	}

	if err := checkDistinctPorts(map[string]string{
		"ingress":            ingressAddr,
		"runtime-supervisor": runtimeAddr,
		"manager":            managerAddr,
		"ingress-control":    ingressControlAddr,
		"cpa":                cpaAddr,
		"launcher-control":   launcherControlAddr,
	}); err != nil {
		return nativePathsAndAddrs{}, err
	}

	return nativePathsAndAddrs{
		HomeDir:             filepath.Clean(homeDir),
		BinDir:              filepath.Clean(binDir),
		DataDir:             filepath.Clean(dataDir),
		RunDir:              filepath.Clean(runDir),
		LogDir:              filepath.Clean(logDir),
		PIDFile:             filepath.Clean(pidFile),
		LogFile:             filepath.Clean(logFile),
		RuntimeDataDir:      filepath.Clean(runtimeDataDir),
		JournalPath:         filepath.Clean(journalPath),
		RuntimeRoot:         filepath.Clean(runtimeRoot),
		IngressStateDir:     filepath.Join(filepath.Clean(dataDir), "ingress-state"),
		TokenFile:           filepath.Clean(tokenFile),
		LauncherTokenFile:   filepath.Clean(launcherTokenFile),
		IngressControlTokenFile: filepath.Clean(ingressControlTokenFile),
		BootstrapKeyFile:    filepath.Clean(bootstrapKeyFile),
		IngressPublicAddr:   ingressAddr,
		RuntimeAddr:         runtimeAddr,
		ManagerAddr:         managerAddr,
		IngressControlAddr:  ingressControlAddr,
		RuntimeCPAAddr:      cpaAddr,
		LauncherControlAddr: launcherControlAddr,
	}, nil
}

func resolveNativeIngressAddr(envMap map[string]string) (string, error) {
	raw := firstNonEmptyString(
		strings.TrimSpace(envMap["CPAMP_INGRESS_ADDR"]),
		strings.TrimSpace(envMap["HTTP_ADDR"]),
	)
	if raw == "" {
		port := firstNonEmptyString(
			strings.TrimSpace(envMap["PORT"]),
			strings.TrimSpace(envMap["CPAMP_PUBLIC_PORT"]),
		)
		if port != "" {
			raw = "0.0.0.0:" + port
		} else {
			raw = DefaultNativeIngressPublicAddr
		}
	}
	if strings.HasPrefix(raw, ":") {
		raw = "0.0.0.0" + raw
	}
	host, portStr, err := net.SplitHostPort(raw)
	if err != nil {
		return "", fmt.Errorf("invalid ingress address %q: %w", raw, err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return "", fmt.Errorf("invalid ingress port in %q", raw)
	}
	if host == "" {
		host = "0.0.0.0"
	}
	return net.JoinHostPort(host, strconv.Itoa(port)), nil
}

func resolveNativeLoopbackServiceAddr(name, explicitAddr, explicitPort, urlOverride, defaultAddr string) (string, error) {
	candidate := explicitAddr
	if candidate == "" && explicitPort != "" {
		candidate = "127.0.0.1:" + explicitPort
	}
	if candidate == "" && urlOverride != "" {
		u, err := url.Parse(urlOverride)
		if err != nil || !strings.EqualFold(u.Scheme, "http") || u.Host == "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.User != nil {
			return "", fmt.Errorf("invalid %s URL override %q", name, urlOverride)
		}
		candidate = u.Host
	}
	if candidate == "" {
		candidate = defaultAddr
	}
	host, portStr, err := net.SplitHostPort(candidate)
	if err != nil {
		return "", fmt.Errorf("invalid %s address %q: %w", name, candidate, err)
	}
	if strings.EqualFold(host, "localhost") {
		host = "127.0.0.1"
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || !ip.IsLoopback() || ip.Zone() != "" {
		return "", fmt.Errorf("%s address %q must bind a loopback IP", name, candidate)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return "", fmt.Errorf("invalid %s port in %q", name, candidate)
	}
	return net.JoinHostPort(ip.String(), strconv.Itoa(port)), nil
}

// ValidateLoopbackListenAddr validates that addr is a literal loopback IP:port
// (e.g. 127.0.0.1:9083 or [::1]:9083; port 0 allowed for ephemeral test listeners).
func ValidateLoopbackListenAddr(addr string) (string, error) {
	trimmed := strings.TrimSpace(addr)
	host, portStr, err := net.SplitHostPort(trimmed)
	if err != nil {
		return "", fmt.Errorf("invalid loopback control address %q: %w", addr, err)
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || !ip.IsLoopback() || ip.Zone() != "" {
		return "", fmt.Errorf("launcher control address %q must bind a literal loopback IP", addr)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 0 || port > 65535 {
		return "", fmt.Errorf("launcher control address %q has invalid port", addr)
	}
	return net.JoinHostPort(ip.String(), strconv.Itoa(port)), nil
}

// NormalizeTCPProbeAddr maps wildcard bind hosts (0.0.0.0, ::, "") to loopback
// so tcpProbeReady can dial Ingress public listeners bound to 0.0.0.0:18317.
func NormalizeTCPProbeAddr(bindAddr string) string {
	trimmed := strings.TrimSpace(bindAddr)
	if trimmed == "" {
		return ""
	}
	host, port, err := net.SplitHostPort(trimmed)
	if err != nil {
		return trimmed
	}
	switch host {
	case "", "0.0.0.0":
		return net.JoinHostPort("127.0.0.1", port)
	case "::":
		return net.JoinHostPort("::1", port)
	default:
		return trimmed
	}
}

func checkDistinctPorts(namedAddrs map[string]string) error {
	seen := make(map[string]string, len(namedAddrs))
	for role, addr := range namedAddrs {
		_, port, err := net.SplitHostPort(addr)
		if err != nil || port == "0" {
			continue
		}
		if prevRole, dup := seen[port]; dup {
			return fmt.Errorf("port collision on %s between %s and %s", port, prevRole, role)
		}
		seen[port] = role
	}
	return nil
}

func checkNativePortsAvailable(paths nativePathsAndAddrs) error {
	checks := []struct {
		name string
		addr string
	}{
		{name: "runtime-supervisor", addr: paths.RuntimeAddr},
		{name: "manager", addr: paths.ManagerAddr},
		{name: "ingress", addr: paths.IngressPublicAddr},
		{name: "ingress-control", addr: paths.IngressControlAddr},
	}
	for _, item := range checks {
		probeAddr := NormalizeTCPProbeAddr(item.addr)
		if probeAddr == "" {
			continue
		}
		if tcpProbeReady(context.Background(), probeAddr, 125*time.Millisecond) {
			return fmt.Errorf("native %s address %s is already accepting TCP connections from an existing listener", item.name, item.addr)
		}
	}
	return nil
}

func randomHexToken(byteLen int) (string, error) {
	buf := make([]byte, byteLen)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func validateRuntimeToken(candidate string) error {
	for i := range len(candidate) {
		if candidate[i] < 0x21 || candidate[i] > 0x7e {
			return errors.New("Runtime transport secret must not contain whitespace")
		}
	}
	if len(candidate) < 32 {
		return errors.New("Runtime transport secret must contain at least 32 bytes")
	}
	return nil
}

var (
	reYAMLPort        = regexp.MustCompile(`(?m)^(\s*)port:\s*8317\s*$`)
	reYAMLHost        = regexp.MustCompile(`(?m)^(\s*)host:\s*"(?:127\.0\.0\.1)?"\s*$`)
	reYAMLAuthDir     = regexp.MustCompile(`(?m)^(\s*)auth-dir:\s*"/runtime/gateway/auth"\s*$`)
	reYAMLPluginDir   = regexp.MustCompile(`(?m)^(\s*)(plugin-dir|dir):\s*"/runtime/gateway/plugins"\s*$`)
	reYAMLEmptyAPIKey = regexp.MustCompile(`(?m)^(\s*)api-keys:\s*\[\]\s*$`)
)

func seedNativeGatewayConfig(configPath, seedPath, gatewayDir, cpaAddr, bootstrapKeyFile string) error {
	if st, err := os.Lstat(configPath); err == nil {
		if st.Mode()&fs.ModeSymlink != 0 || !st.Mode().IsRegular() {
			return fmt.Errorf("refusing non-regular gateway config %s", configPath)
		}
		return nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}

	seedRaw, err := os.ReadFile(seedPath)
	if err != nil {
		return fmt.Errorf("failed reading seed config %s: %w", seedPath, err)
	}

	bootstrapKey, err := ensureNativeBootstrapKey(bootstrapKeyFile)
	if err != nil {
		return err
	}

	cpaHost, cpaPort, err := net.SplitHostPort(cpaAddr)
	if err != nil {
		return err
	}

	escapeYAMLQuoted := func(s string) string {
		s = strings.ReplaceAll(s, `\`, `\\`)
		s = strings.ReplaceAll(s, `"`, `\"`)
		return `"` + s + `"`
	}

	rendered := string(seedRaw)
	replaceLeadingIndent := func(re *regexp.Regexp, src string, build func(indent string) string) string {
		return re.ReplaceAllStringFunc(src, func(match string) string {
			parts := re.FindStringSubmatch(match)
			indent := ""
			if len(parts) > 1 {
				indent = parts[1]
			}
			return build(indent)
		})
	}
	rendered = replaceLeadingIndent(reYAMLPort, rendered, func(indent string) string {
		return indent + "port: " + cpaPort
	})
	rendered = replaceLeadingIndent(reYAMLHost, rendered, func(indent string) string {
		return indent + "host: " + escapeYAMLQuoted(cpaHost)
	})
	rendered = replaceLeadingIndent(reYAMLAuthDir, rendered, func(indent string) string {
		return indent + "auth-dir: " + escapeYAMLQuoted(filepath.Join(gatewayDir, "auth"))
	})
	rendered = reYAMLPluginDir.ReplaceAllStringFunc(rendered, func(match string) string {
		parts := reYAMLPluginDir.FindStringSubmatch(match)
		indent, key := "", "dir"
		if len(parts) > 2 {
			indent, key = parts[1], parts[2]
		}
		return indent + key + ": " + escapeYAMLQuoted(filepath.Join(gatewayDir, "plugins"))
	})
	rendered = replaceLeadingIndent(reYAMLEmptyAPIKey, rendered, func(indent string) string {
		return indent + "api-keys:\n" + indent + "  - " + escapeYAMLQuoted(bootstrapKey)
	})

	return writeAtomicPrivateFile(configPath, []byte(rendered), 0o600)
}

func ensureNativeBootstrapKey(keyFile string) (string, error) {
	if st, err := os.Lstat(keyFile); err == nil {
		if st.Mode()&fs.ModeSymlink != 0 || !st.Mode().IsRegular() {
			return "", fmt.Errorf("refusing non-regular bootstrap key file %s", keyFile)
		}
		raw, readErr := os.ReadFile(keyFile)
		if readErr == nil {
			trimmed := strings.TrimSpace(string(raw))
			if len(trimmed) >= 32 {
				return trimmed, nil
			}
		}
	}
	tok, err := randomHexToken(24)
	if err != nil {
		return "", err
	}
	key := "cpamp-bootstrap-" + tok
	if err := writeAtomicPrivateFile(keyFile, []byte(key+"\n"), 0o600); err != nil {
		return "", err
	}
	return key, nil
}

func writeAtomicPrivateFile(target string, data []byte, mode fs.FileMode) error {
	suffix, err := randomHexToken(6)
	if err != nil {
		return err
	}
	tmp := target + ".tmp." + suffix
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, wErr := f.Write(data)
	cErr := f.Chmod(mode)
	sErr := f.Sync()
	if sErr != nil && isSyncIgnoredErr(sErr) {
		sErr = nil
	}
	clErr := f.Close()
	if err := errors.Join(wErr, cErr, sErr, clErr); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := applyPrivatePathACL(tmp, false); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func isSyncIgnoredErr(err error) bool {
	if err == nil {
		return true
	}
	return errors.Is(err, fs.ErrInvalid)
}

func tcpProbeReady(_ context.Context, addr string, timeout time.Duration) bool {
	if timeout <= 0 {
		timeout = DefaultReadinessPollInterval
	}
	conn, err := net.DialTimeout("tcp", addr, timeout*2)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func readinessHTTPClient(interval time.Duration) *http.Client {
	if interval <= 0 {
		interval = DefaultReadinessPollInterval
	}
	return &http.Client{Timeout: interval * 2}
}

func newLoopbackNoProxyHTTPClient(timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = 500 * time.Millisecond
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	return &http.Client{
		Transport: transport,
		Timeout:   timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func probeRuntimeSupervisorHTTPReady(ctx context.Context, client *http.Client, runtimeAddr, runtimeToken string) bool {
	if strings.TrimSpace(runtimeAddr) == "" || strings.TrimSpace(runtimeToken) == "" {
		return false
	}
	statusReq, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+runtimeAddr+"/v1/runtime/status", nil)
	if err != nil {
		return false
	}
	statusReq.Header.Set("Authorization", "Bearer "+runtimeToken)
	statusReq.Header.Set("X-CPAMP-Runtime-Features", "active-gateway-artifact-v1")
	resp, err := client.Do(statusReq)
	if err != nil {
		return false
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
	_ = resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		return true
	}
	if resp.StatusCode != http.StatusNotFound {
		return false
	}

	healthReq, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+runtimeAddr+"/health", nil)
	if err != nil {
		return false
	}
	hResp, err := client.Do(healthReq)
	if err != nil {
		return false
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(hResp.Body, 64*1024))
	_ = hResp.Body.Close()
	return hResp.StatusCode == http.StatusOK
}

func managerBootstrapURL(healthURL string) string {
	if strings.HasSuffix(healthURL, "/health") {
		return strings.TrimSuffix(healthURL, "/health") + "/.well-known/cpamp-bootstrap"
	}
	return ""
}

func httpEndpointStatusOK(ctx context.Context, client *http.Client, healthURL, bootstrapURL string) bool {
	status, ok := httpGetStatus(ctx, client, healthURL)
	if !ok {
		return false
	}
	if status == http.StatusOK {
		return true
	}
	if status != http.StatusServiceUnavailable || bootstrapURL == "" {
		return false
	}
	uiStatus, uiOK := httpGetStatus(ctx, client, strings.TrimRight(bootstrapURL, "/")+"/ui")
	if uiOK && uiStatus == http.StatusOK {
		return true
	}
	bootStatus, ok := httpGetStatus(ctx, client, bootstrapURL)
	return ok && bootStatus == http.StatusOK
}

func httpGetStatus(ctx context.Context, client *http.Client, targetURL string) (int, bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return 0, false
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, false
	}
	_ = resp.Body.Close()
	return resp.StatusCode, true
}
