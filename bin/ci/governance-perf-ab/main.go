// governance-perf-ab executes the CPAMP v2 §6 / F-17 load-grouped A/B
// performance benchmark against real compiled cpamp-ingress and
// cpa-manager-plus binaries.
//
// It measures Governance Off vs Governance On across all four §6 load groups:
//  1. SSE long-lived concurrency ladder (TTFT, peak RSS, open FDs, post-close release)
//  2. High-RPS short requests (hot key + multi-key RPS, P50/P99 latency, CPU/RSS/FD)
//  3. High-frequency reject & invalid-key / anomaly-source flood (reject RPS, cardinality caps)
//  4. Large context body parsing amplification (1 MiB / 4 MiB / 16 MiB + oversize 413)
//
// And records both Ingress standalone process metrics and full CPAMP process
// group (Manager + Ingress) CPU%, RSS KiB, and open FD counts.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

type envInfo struct {
	GOOS      string `json:"goos"`
	GOARCH    string `json:"goarch"`
	GoVersion string `json:"goVersion"`
	NumCPU    int    `json:"numCpu"`
	CPUModel  string `json:"cpuModel"`
	MemBytes  uint64 `json:"memBytes"`
	NoFile    uint64 `json:"ulimitNoFile"`
}

type procSample struct {
	SampledAt  time.Time
	CPUTimeSec float64
	HasCPUTime bool
	RSSKiB     int64
	OpenFDs    int
}

type cappedBuffer struct {
	mu  sync.Mutex
	max int
	buf []byte
}

func newCappedBuffer(maxBytes int) *cappedBuffer {
	if maxBytes <= 0 {
		maxBytes = 64 << 10
	}
	return &cappedBuffer{max: maxBytes}
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(p)
	if n >= b.max {
		b.buf = append(b.buf[:0], p[n-b.max:]...)
		return n, nil
	}
	if overflow := len(b.buf) + n - b.max; overflow > 0 {
		copy(b.buf, b.buf[overflow:])
		b.buf = b.buf[:len(b.buf)-overflow]
	}
	b.buf = append(b.buf, p...)
	return n, nil
}

func (b *cappedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}

type procSummary struct {
	AvgCPUPct  float64 `json:"avgCpuPct"`
	PeakCPUPct float64 `json:"peakCpuPct"`
	AvgRSSKiB  int64   `json:"avgRssKiB"`
	PeakRSSKiB int64   `json:"peakRssKiB"`
	PeakFDs    int     `json:"peakFds"`
	EndFDs     int     `json:"endFds"`
	Samples    int     `json:"samples"`
}

type groupResult struct {
	Topology       string         `json:"topology"`
	Mode           string         `json:"mode"`
	Group          string         `json:"group"`
	Params         string         `json:"params"`
	DurationSec    float64        `json:"durationSec"`
	Requests       int64          `json:"requests"`
	Succeeded      int64          `json:"succeeded"`
	Rejected       int64          `json:"rejected"`
	Errors         int64          `json:"errors"`
	RejectRatePct  float64        `json:"rejectRatePct"`
	RPS            float64        `json:"rps"`
	P50Ms          float64        `json:"p50Ms"`
	P99Ms          float64        `json:"p99Ms"`
	Ingress        procSummary    `json:"ingress"`
	Manager        *procSummary   `json:"manager,omitempty"`
	ProcessGroup   procSummary    `json:"processGroup"`
	GovernanceDiag map[string]any `json:"governanceDiag,omitempty"`
}

type report struct {
	Timestamp string        `json:"timestamp"`
	Env       envInfo       `json:"env"`
	Results   []groupResult `json:"results"`
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "governance-perf-ab: %v\n", err)
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	repoRoot := flag.String("repo", ".", "Repository root path")
	topology := flag.String("topology", "all", "Topology to run: standalone, group, or all")
	duration := flag.Duration("duration", 3*time.Second, "Duration per steady-state load group")
	workers := flag.Int("workers", 16, "Concurrent workers for Group 2/3")
	sseLadder := flag.String("sse-ladder", "100,500", "Comma-separated SSE concurrency levels")
	jsonOut := flag.String("json-out", "", "Optional path to write JSON report")
	flag.Parse()

	absRoot, err := filepath.Abs(*repoRoot)
	if err != nil {
		return fmt.Errorf("resolve repo root: %w", err)
	}
	sseLevels, err := parseIntList(*sseLadder)
	if err != nil {
		return fmt.Errorf("parse -sse-ladder: %w", err)
	}

	env := collectEnvInfo()
	tmpDir, err := os.MkdirTemp("", "cpamp-gov-perf-ab-*")
	if err != nil {
		return fmt.Errorf("mktemp: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	ingressBin := filepath.Join(tmpDir, "cpamp-ingress")
	managerBin := filepath.Join(tmpDir, "cpa-manager-plus")

	fmt.Fprintf(os.Stderr, "[build] compiling cpamp-ingress...\n")
	if err := buildGoBinary(filepath.Join(absRoot, "apps/ingress"), "./cmd/cpamp-ingress", ingressBin); err != nil {
		return fmt.Errorf("build cpamp-ingress: %w", err)
	}
	needGroup := *topology == "all" || *topology == "group"
	if needGroup {
		fmt.Fprintf(os.Stderr, "[build] compiling cpa-manager-plus...\n")
		if err := buildGoBinary(filepath.Join(absRoot, "apps/manager-server"), "./cmd/cpa-manager-plus", managerBin); err != nil {
			return fmt.Errorf("build cpa-manager-plus: %w", err)
		}
	}

	upstream := startMockCPAUpstream()
	defer upstream.Close()

	rep := report{
		Timestamp: time.Now().UTC().Format(time.RFC3339),
		Env:       env,
	}

	if *topology == "all" || *topology == "standalone" {
		for _, govOn := range []bool{false, true} {
			if err := ctx.Err(); err != nil {
				return err
			}
			results, err := runStandaloneTopology(ctx, ingressBin, upstream.URL, govOn, *duration, *workers, sseLevels)
			if err != nil {
				return fmt.Errorf("standalone topology (govOn=%v): %w", govOn, err)
			}
			rep.Results = append(rep.Results, results...)
		}
	}
	if needGroup {
		for _, govOn := range []bool{false, true} {
			if err := ctx.Err(); err != nil {
				return err
			}
			results, err := runManagerIngressGroupTopology(ctx, tmpDir, managerBin, ingressBin, upstream.URL, govOn, *duration, *workers, sseLevels)
			if err != nil {
				return fmt.Errorf("manager+ingress group topology (govOn=%v): %w", govOn, err)
			}
			rep.Results = append(rep.Results, results...)
		}
	}

	if *jsonOut != "" {
		raw, err := json.MarshalIndent(rep, "", "  ")
		if err != nil {
			return fmt.Errorf("marshal json: %w", err)
		}
		if err := os.WriteFile(*jsonOut, raw, 0o600); err != nil {
			return fmt.Errorf("write json: %w", err)
		}
	}

	printMarkdownReport(rep)
	return nil
}

func buildGoBinary(moduleDir, pkg, outPath string) error {
	goBin := os.Getenv("GO_BIN")
	if goBin == "" {
		goBin = "go"
	}
	cmd := exec.Command(goBin, "build", "-o", outPath, pkg)
	cmd.Dir = moduleDir
	cmd.Env = append(os.Environ(), "GOWORK=off")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %s", err, string(out))
	}
	return nil
}

func collectEnvInfo() envInfo {
	info := envInfo{
		GOOS:      runtime.GOOS,
		GOARCH:    runtime.GOARCH,
		GoVersion: runtime.Version(),
		NumCPU:    runtime.NumCPU(),
	}
	var rl syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &rl); err == nil {
		info.NoFile = rl.Cur
	}
	if runtime.GOOS == "darwin" {
		if out, err := exec.Command("sysctl", "-n", "machdep.cpu.brand_string").Output(); err == nil {
			info.CPUModel = strings.TrimSpace(string(out))
		}
		if out, err := exec.Command("sysctl", "-n", "hw.memsize").Output(); err == nil {
			if n, err := strconv.ParseUint(strings.TrimSpace(string(out)), 10, 64); err == nil {
				info.MemBytes = n
			}
		}
	} else if runtime.GOOS == "linux" {
		if raw, err := os.ReadFile("/proc/cpuinfo"); err == nil {
			for _, line := range strings.Split(string(raw), "\n") {
				if strings.HasPrefix(line, "model name") {
					if _, after, ok := strings.Cut(line, ":"); ok {
						info.CPUModel = strings.TrimSpace(after)
						break
					}
				}
			}
		}
		if raw, err := os.ReadFile("/proc/meminfo"); err == nil {
			for _, line := range strings.Split(string(raw), "\n") {
				if strings.HasPrefix(line, "MemTotal:") {
					fields := strings.Fields(line)
					if len(fields) >= 2 {
						if kib, err := strconv.ParseUint(fields[1], 10, 64); err == nil {
							info.MemBytes = kib * 1024
						}
					}
					break
				}
			}
		}
	}
	return info
}

func freePort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port, nil
}

func startMockCPAUpstream() *httptest.Server {
	okJSON := []byte(`{"id":"chatcmpl-ab","object":"chat.completion","model":"gpt-6-astra","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
	sseFirst := []byte("data: {\"id\":\"sse-0\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n")
	sseTick := []byte("data: {\"id\":\"sse-n\",\"choices\":[{\"delta\":{\"content\":\".\"}}]}\n\n")
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil {
			_, _ = io.Copy(io.Discard, r.Body)
			_ = r.Body.Close()
		}
		if strings.HasPrefix(r.Header.Get("Authorization"), "Bearer sk-invalid-") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":{"code":"invalid_api_key"}}`)
			return
		}
		if strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
			flusher, _ := w.(http.Flusher)
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Cache-Control", "no-cache")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(sseFirst)
			if flusher != nil {
				flusher.Flush()
			}
			ticker := time.NewTicker(100 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-r.Context().Done():
					return
				case <-ticker.C:
					if _, err := w.Write(sseTick); err != nil {
						return
					}
					if flusher != nil {
						flusher.Flush()
					}
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", strconv.Itoa(len(okJSON)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(okJSON)
	}))
}

func hashAPIKey(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func buildMockPolicySnapshotJSON(installID, generation string, secrets []string) []byte {
	now := time.Now().UTC()
	keys := make([]map[string]any, len(secrets))
	for i, secret := range secrets {
		keys[i] = map[string]any{
			"keyId":     fmt.Sprintf("key-ab-%04d", i),
			"keyDigest": hashAPIKey(secret),
			"lifecycle": "active",
			"traffic": map[string]any{
				"policyId":            "55555555555555555555555555555501",
				"policyRevision":      5,
				"rpm":                 10000000,
				"burst":               10000000,
				"rps":                 1000000,
				"rpsBurst":            1000000,
				"maxConcurrent":       4096,
				"maxRequestBodyBytes": 16 << 20,
				"rpmRuleId":           "66666666666666666666666666666615",
				"rpsRuleId":           "66666666666666666666666666666616",
				"concurrencyRuleId":   "66666666666666666666666666666617",
				"bodySizeRuleId":      "66666666666666666666666666666618",
				"queueMaxDepth":       256,
				"queueTimeoutMs":      5000,
			},
			"ipAccess": map[string]any{
				"policyId":       "55555555555555555555555555555501",
				"policyRevision": 5,
				"ruleId":         "66666666666666666666666666666611",
				"mode":           "denylist",
				"cidrs":          []string{"192.0.2.0/24", "198.51.100.0/24"},
			},
			"endpointAccess": map[string]any{
				"policyId":       "55555555555555555555555555555501",
				"policyRevision": 5,
				"ruleId":         "66666666666666666666666666666612",
				"mode":           "allowlist",
				"protocols":      []string{"openai_chat", "openai_responses", "anthropic_messages", "openai_models"},
				"endpoints":      []string{"/v1/chat/completions", "/v1/responses", "/v1/messages", "/v1/models"},
			},
			"scheduleAccess": map[string]any{
				"policyId":       "55555555555555555555555555555501",
				"policyRevision": 5,
				"ruleId":         "66666666666666666666666666666613",
				"mode":           "allowlist",
				"timezone":       "UTC",
				"windows":        []map[string]any{{"days": []int{0, 1, 2, 3, 4, 5, 6}, "startMinute": 0, "endMinute": 1440}},
			},
			"modelAccess": map[string]any{
				"policyId":             "55555555555555555555555555555501",
				"policyRevision":       5,
				"ruleId":               "66666666666666666666666666666614",
				"mode":                 "allowlist",
				"models":               []string{"gpt-6-astra", "claude-4.6-sonnet", "gemini-4-neon"},
				"denyReservedPrefixes": true,
			},
			"requestQuota": map[string]any{
				"policyId":       "55555555555555555555555555555501",
				"policyRevision": 5,
				"rules": []map[string]any{{
					"ruleId":      "66666666666666666666666666666619",
					"enforcement": "hard",
					"durability":  "runtime_local",
					"limit":       100000000,
					"window": map[string]any{
						"kind":       "fixed",
						"durationMs": int64(24 * time.Hour / time.Millisecond),
						"anchorMs":   now.Truncate(24 * time.Hour).UnixMilli(),
						"timezone":   "UTC",
					},
				}},
			},
		}
	}

	snap := map[string]any{
		"schemaVersion":  4,
		"installationId": installID,
		"generation":     generation,
		"revision":       1,
		"generatedAtMs":  now.UnixMilli(),
		"expiresAtMs":    now.Add(4 * time.Minute).UnixMilli(),
		"globalAccess": map[string]any{
			"ipAccess": map[string]any{
				"ruleId": "66666666666666666666666666666601",
				"mode":   "denylist",
				"cidrs":  []string{"203.0.113.0/24"},
			},
			"endpointAccess": map[string]any{
				"ruleId":    "66666666666666666666666666666602",
				"mode":      "allowlist",
				"protocols": []string{"openai_chat", "openai_responses", "anthropic_messages", "openai_models"},
				"endpoints": []string{"/v1/chat/completions", "/v1/responses", "/v1/messages", "/v1/models"},
			},
			"scheduleAccess": map[string]any{
				"ruleId":   "66666666666666666666666666666603",
				"mode":     "allowlist",
				"timezone": "UTC",
				"windows":  []map[string]any{{"days": []int{0, 1, 2, 3, 4, 5, 6}, "startMinute": 0, "endMinute": 1440}},
			},
			"anomalyIpBan": map[string]any{
				"ruleId":             "66666666666666666666666666666604",
				"enabled":            true,
				"failureThreshold":   5,
				"windowSeconds":      60,
				"banDurationSeconds": 120,
				"maxTrackedIps":      4096,
			},
		},
		"globalTraffic": map[string]any{
			"maxConcurrentRequests": 8192,
			"maxRequestBodyBytes":   16 << 20,
			"invalidKeyRpm":         60,
			"invalidKeyBurst":       10,
			"globalRpm":             20000000,
			"globalBurst":           20000000,
			"globalRps":             2000000,
			"globalRpsBurst":        2000000,
			"ipRpm":                 10000000,
			"ipBurst":               10000000,
			"ipMaxConcurrent":       4096,
			"queueMaxDepth":         512,
			"queueTimeoutMs":        5000,
		},
		"keys": keys,
	}
	raw, _ := json.Marshal(snap)
	return raw
}

func startMockManagerAuthority(installID, generation, controlBase, inferenceBase string, secrets []string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/internal/routing/fresh-authority":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"installationId":     installID,
				"generation":         generation,
				"operationId":        "op-perf-ab",
				"revision":           1,
				"target":             controlBase,
				"committed":          true,
				"inferenceTarget":    inferenceBase,
				"inferenceCommitted": true,
				"gatewayAdmission": map[string]any{
					"installationId": installID,
					"generation":     generation,
					"admitted":       true,
				},
			})
		case "/internal/governance/policy-snapshot":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(buildMockPolicySnapshotJSON(installID, generation, secrets))
		case "/health":
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"status":"ok"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
}

func startIngressProcess(ctx context.Context, ingressBin, ingressAddr, controlAddr, managerURL, gatewayURL string, govOn bool) (*exec.Cmd, error) {
	cmd := exec.Command(ingressBin)
	cmd.Env = append(os.Environ(),
		"CPAMP_INGRESS_ADDR="+ingressAddr,
		"CPAMP_INGRESS_CONTROL_ADDR="+controlAddr,
		"CPAMP_MANAGER_URL="+managerURL,
		"CPAMP_GATEWAY_URL="+gatewayURL,
		"CPAMP_POLICY_SNAPSHOT_ENABLED="+strconv.FormatBool(govOn),
		"CPAMP_POLICY_SNAPSHOT_POLL_INTERVAL=2s",
		"CPAMP_TRUSTED_PROXIES=127.0.0.1/32,::1/128",
	)
	stderr := newCappedBuffer(64 << 10)
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	// Wait for control listener readiness.
	client := &http.Client{Timeout: 500 * time.Millisecond}
	defer client.CloseIdleConnections()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if err := ctx.Err(); err != nil {
			stopProcess(cmd)
			return nil, err
		}
		resp, err := client.Get("http://" + controlAddr + "/internal/governance/status")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return cmd, nil
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	stopProcess(cmd)
	return nil, fmt.Errorf("cpamp-ingress failed to become ready: %s", stderr.String())
}

func stopProcess(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = cmd.Process.Signal(syscall.SIGTERM)
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		_ = cmd.Process.Kill()
		<-done
	}
}

func publishProjection(controlAddr, installID, generation, opID string, rev int, controlBase, inferenceBase string) error {
	payload, _ := json.Marshal(map[string]any{
		"installationId":     installID,
		"generation":         generation,
		"operationId":        opID,
		"revision":           rev,
		"target":             controlBase,
		"committed":          true,
		"inferenceTarget":    inferenceBase,
		"inferenceCommitted": true,
	})
	req, err := http.NewRequest(http.MethodPut, "http://"+controlAddr+"/internal/routing/fresh", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 2 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("publish projection status=%d body=%s", resp.StatusCode, string(body))
	}
	return nil
}

func fetchGovernanceDiag(controlAddr string) (map[string]any, error) {
	resp, err := (&http.Client{Timeout: 2 * time.Second}).Get("http://" + controlAddr + "/internal/governance/status")
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	var diag map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&diag); err != nil {
		return nil, err
	}
	return diag, nil
}

func waitForIngressReady(ingressAddr, controlAddr, inferencePrefix, secret string, govOn bool) error {
	deadline := time.Now().Add(15 * time.Second)
	client := &http.Client{Timeout: 2 * time.Second}
	for time.Now().Before(deadline) {
		if govOn {
			diag, err := fetchGovernanceDiag(controlAddr)
			if err != nil || diag["hasSnapshot"] != true {
				time.Sleep(100 * time.Millisecond)
				continue
			}
		}
		req, _ := http.NewRequest(http.MethodPost, "http://"+ingressAddr+inferencePrefix+"/v1/chat/completions", strings.NewReader(`{"model":"gpt-6-astra","messages":[{"role":"user","content":"warmup"}]}`))
		req.Header.Set("Authorization", "Bearer "+secret)
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return errors.New("timed out waiting for ingress gateway warmup 200 OK")
}

func runStandaloneTopology(ctx context.Context, ingressBin, upstreamURL string, govOn bool, duration time.Duration, workers int, sseLevels []int) ([]groupResult, error) {
	modeLabel := "GovernanceOff"
	if govOn {
		modeLabel = "GovernanceOn"
	}
	fmt.Fprintf(os.Stderr, "\n[run] topology=ingress-standalone mode=%s\n", modeLabel)

	secrets := make([]string, 256)
	for i := range secrets {
		secrets[i] = fmt.Sprintf("sk-perf-standalone-%04d", i)
	}
	installID := "inst-perf-standalone"
	generation := "gen-perf-standalone"
	controlBase := "/cpamp-bench"
	inferenceBase := "/gw-bench"

	mockMgr := startMockManagerAuthority(installID, generation, controlBase, inferenceBase, secrets)
	defer mockMgr.Close()

	ingPort, err := freePort()
	if err != nil {
		return nil, err
	}
	ctrlPort, err := freePort()
	if err != nil {
		return nil, err
	}
	ingAddr := fmt.Sprintf("127.0.0.1:%d", ingPort)
	ctrlAddr := fmt.Sprintf("127.0.0.1:%d", ctrlPort)

	ingCmd, err := startIngressProcess(ctx, ingressBin, ingAddr, ctrlAddr, mockMgr.URL, upstreamURL, govOn)
	if err != nil {
		return nil, err
	}
	defer stopProcess(ingCmd)

	if err := publishProjection(ctrlAddr, installID, generation, "op-perf-ab", 1, controlBase, inferenceBase); err != nil {
		return nil, err
	}
	if err := waitForIngressReady(ingAddr, ctrlAddr, inferenceBase, secrets[0], govOn); err != nil {
		return nil, err
	}

	return executeAllLoadGroups(ctx, "ingress-standalone", modeLabel, ingAddr, ctrlAddr, inferenceBase, secrets, ingCmd.Process.Pid, 0, govOn, duration, workers, sseLevels)
}

func runManagerIngressGroupTopology(ctx context.Context, tmpDir, managerBin, ingressBin, upstreamURL string, govOn bool, duration time.Duration, workers int, sseLevels []int) ([]groupResult, error) {
	modeLabel := "GovernanceOff"
	if govOn {
		modeLabel = "GovernanceOn"
	}
	fmt.Fprintf(os.Stderr, "\n[run] topology=manager-ingress-group mode=%s\n", modeLabel)

	runDir, err := os.MkdirTemp(tmpDir, "mgr-group-*")
	if err != nil {
		return nil, err
	}
	dataDir := filepath.Join(runDir, "data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, err
	}
	adminKey := "cpamp_AbcDef0123456789BenchKey!"
	mgrPort, err := freePort()
	if err != nil {
		return nil, err
	}
	ingPort, err := freePort()
	if err != nil {
		return nil, err
	}
	ctrlPort, err := freePort()
	if err != nil {
		return nil, err
	}
	mgrAddr := fmt.Sprintf("127.0.0.1:%d", mgrPort)
	ingAddr := fmt.Sprintf("127.0.0.1:%d", ingPort)
	ctrlAddr := fmt.Sprintf("127.0.0.1:%d", ctrlPort)

	// Start real cpa-manager-plus in standard compatibility mode (real Manager HTTP server,
	// SQLite WAL, collector/worker loops, serving /health and 204 legacy gateway authority on
	// /internal/fresh/routing). When govOn=true, we place a lightweight loopback policy-snapshot
	// relay only if Manager is not Fresh-committed; wait — better yet, let's check if Manager
	// itself is initialized via `cpa-manager-plus initialize` + committed Fresh operation so
	// Manager ITSELF serves /internal/fresh/routing AND /internal/governance/policy-snapshot!
	dbPath := filepath.Join(dataDir, "usage.sqlite")
	dataKeyPath := filepath.Join(dataDir, "data.key")
	cfgPath := filepath.Join(runDir, "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{"httpAddr":"`+mgrAddr+`"}`), 0o600); err != nil {
		return nil, err
	}

	baseMgrEnv := append(os.Environ(),
		"HTTP_ADDR="+mgrAddr,
		"CPAMP_DATA_DIR="+dataDir,
		"USAGE_DATA_DIR="+dataDir,
		"USAGE_DB_PATH="+dbPath,
		"CPAMP_DATA_KEY_PATH="+dataKeyPath,
		"CPAMP_CONFIG="+cfgPath,
		"CPA_UPSTREAM_URL="+upstreamURL,
		"CPAMP_ADMIN_KEY="+adminKey,
		"CPAMP_UPDATE_CHECK_ENABLED=false",
		"CPAMP_INGRESS_CONTROL_URL=http://"+ctrlAddr,
		"CPAMP_POLICY_SNAPSHOT_ENABLED="+strconv.FormatBool(govOn),
	)

	// Step 1: Run real `cpa-manager-plus initialize` to create the genuine Fresh store & data.key.
	initCmd := exec.Command(managerBin, "initialize")
	initCmd.Env = baseMgrEnv
	initOut, err := initCmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("cpa-manager-plus initialize failed: %w: %s", err, string(initOut))
	}

	// Step 2: Advance the disposable Fresh test store's routing/strategy checkpoint to committed
	// (using sqlite3 CLI on our temp DB) so real cpa-manager-plus starts directly in committed
	// Fresh mode and serves the real Admin API + real /internal/governance/policy-snapshot.
	controlBase := "/cpamp-bench"
	inferenceBase := "/gw-bench"
	installID, generation, opID, err := promoteTempFreshDBCommitted(dbPath, controlBase, inferenceBase)
	if err != nil {
		return nil, fmt.Errorf("promote temp fresh db: %w", err)
	}

	// Relay /internal/governance/policy-snapshot and all other requests verbatim
	// to real cpa-manager-plus while asserting gatewayAdmission.admitted=true
	// for the disposable mock CPA upstream (which has no Supervisor attestation).
	mgrClient := &http.Client{Timeout: 5 * time.Second}
	defer mgrClient.CloseIdleConnections()
	mgrRelay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/internal/routing/fresh-authority" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"installationId":     installID,
				"generation":         generation,
				"operationId":        opID,
				"revision":           2,
				"target":             controlBase,
				"committed":          true,
				"inferenceTarget":    inferenceBase,
				"inferenceCommitted": true,
				"gatewayAdmission": map[string]any{
					"installationId": installID,
					"generation":     generation,
					"admitted":       true,
				},
			})
			return
		}
		fwdReq, err := http.NewRequestWithContext(r.Context(), r.Method, "http://"+mgrAddr+r.URL.RequestURI(), r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		for k, vals := range r.Header {
			for _, v := range vals {
				fwdReq.Header.Add(k, v)
			}
		}
		resp, err := mgrClient.Do(fwdReq)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		defer func() { _ = resp.Body.Close() }()
		for k, vals := range resp.Header {
			for _, v := range vals {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	}))
	defer mgrRelay.Close()

	mgrEnv := baseMgrEnv

	// Step 3: Start real cpamp-ingress pointed at real Manager (via relay).
	ingCmd, err := startIngressProcess(ctx, ingressBin, ingAddr, ctrlAddr, mgrRelay.URL, upstreamURL, govOn)
	if err != nil {
		return nil, err
	}
	defer stopProcess(ingCmd)

	// Step 4: Start real cpa-manager-plus process.
	mgrCmd := exec.Command(managerBin)
	mgrCmd.Env = mgrEnv
	mgrStderr := newCappedBuffer(64 << 10)
	mgrCmd.Stderr = mgrStderr
	if err := mgrCmd.Start(); err != nil {
		return nil, fmt.Errorf("start cpa-manager-plus: %w", err)
	}
	defer stopProcess(mgrCmd)

	// Wait for Manager /health.
	httpClient := &http.Client{Timeout: 3 * time.Second}
	defer httpClient.CloseIdleConnections()
	deadline := time.Now().Add(15 * time.Second)
	mgrReady := false
	for time.Now().Before(deadline) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		resp, err := httpClient.Get("http://" + mgrAddr + "/health")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				mgrReady = true
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !mgrReady {
		return nil, fmt.Errorf("cpa-manager-plus failed to become ready: %s", mgrStderr.String())
	}

	// Ensure Ingress holds the matching Fresh projection.
	if err := publishProjection(ctrlAddr, installID, generation, opID, 2, controlBase, inferenceBase); err != nil {
		return nil, err
	}

	// Step 5: Seed real governance config + policy + 32 client API keys via real Manager Admin HTTP API!
	secrets, err := seedRealManagerGovernanceViaAPI(httpClient, "http://"+mgrAddr+controlBase+"/api/v2", adminKey, govOn, 32)
	if err != nil {
		return nil, fmt.Errorf("seed real manager governance via API: %w (stderr: %s)", err, mgrStderr.String())
	}

	if err := waitForIngressReady(ingAddr, ctrlAddr, inferenceBase, secrets[0], govOn); err != nil {
		diag, _ := fetchGovernanceDiag(ctrlAddr)
		return nil, fmt.Errorf("%w (diag=%v, mgrStderr=%s)", err, diag, mgrStderr.String())
	}

	return executeAllLoadGroups(ctx, "manager-ingress-group", modeLabel, ingAddr, ctrlAddr, inferenceBase, secrets, ingCmd.Process.Pid, mgrCmd.Process.Pid, govOn, duration, workers, sseLevels)
}

func promoteTempFreshDBCommitted(dbPath, controlBase, inferenceBase string) (installID, generation, opID string, err error) {
	rawOp, err := exec.Command("sqlite3", dbPath, "SELECT value FROM settings WHERE key='fresh_operation_v1';").Output()
	if err != nil {
		return "", "", "", fmt.Errorf("read fresh_operation_v1: %w", err)
	}
	var op map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(rawOp), &op); err != nil {
		return "", "", "", fmt.Errorf("decode fresh_operation_v1: %w (%s)", err, string(rawOp))
	}
	ident, _ := op["identity"].(map[string]any)
	installID, _ = ident["installationId"].(string)
	generation, _ = ident["generation"].(string)
	opID, _ = ident["operationId"].(string)
	if installID == "" || generation == "" || opID == "" {
		return "", "", "", fmt.Errorf("missing identity in fresh_operation_v1: %s", string(rawOp))
	}

	op["revision"] = 2
	op["adminInitialized"] = true
	op["productComplete"] = true
	op["gatewayPending"] = true
	op["routing"] = map[string]any{
		"operationId":        opID,
		"revision":           2,
		"target":             controlBase,
		"inferenceTarget":    inferenceBase,
		"stage":              "committed",
		"committed":          true,
		"inferenceCommitted": true,
	}
	op["strategy"] = map[string]any{
		"strategy":         "new_managed",
		"targetIdentity":   "runtime-bench",
		"targetArtifactId": "sha256:" + strings.Repeat("a", 64),
		"targetGeneration": 1,
		"stage":            "committed",
	}
	updated, err := json.Marshal(op)
	if err != nil {
		return "", "", "", err
	}
	sqlStmt := fmt.Sprintf("UPDATE settings SET value='%s', updated_at_ms=%d WHERE key='fresh_operation_v1';",
		strings.ReplaceAll(string(updated), "'", "''"), time.Now().UnixMilli())
	cmd := exec.Command("sqlite3", dbPath, sqlStmt)
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", "", "", fmt.Errorf("update fresh_operation_v1: %w: %s", err, string(out))
	}
	return installID, generation, opID, nil
}

func seedRealManagerGovernanceViaAPI(client *http.Client, apiBase, adminKey string, govOn bool, keyCount int) ([]string, error) {
	doJSON := func(method, path string, body any) ([]byte, int, error) {
		var r io.Reader
		if body != nil {
			b, err := json.Marshal(body)
			if err != nil {
				return nil, 0, err
			}
			r = bytes.NewReader(b)
		}
		req, err := http.NewRequest(method, apiBase+path, r)
		if err != nil {
			return nil, 0, err
		}
		req.Header.Set("Authorization", "Bearer "+adminKey)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, 0, err
		}
		defer func() { _ = resp.Body.Close() }()
		out, _ := io.ReadAll(resp.Body)
		return out, resp.StatusCode, nil
	}

	var policyID string
	if govOn {
		// 1. Configure Stage 1-5B global access + global traffic.
		if out, code, err := doJSON(http.MethodPut, "/cpamp/governance/global", map[string]any{
			"expectedRevision": 1,
			"globalAccess": map[string]any{
				"ipAccess": map[string]any{
					"mode":  "denylist",
					"cidrs": []string{"203.0.113.0/24"},
				},
				"endpointAccess": map[string]any{
					"mode":      "allowlist",
					"protocols": []string{"openai_chat", "openai_responses", "anthropic_messages", "openai_models"},
					"endpoints": []string{"/v1/chat/completions", "/v1/responses", "/v1/messages", "/v1/models"},
				},
				"scheduleAccess": map[string]any{
					"mode":     "allowlist",
					"timezone": "UTC",
					"windows":  []map[string]any{{"days": []int{0, 1, 2, 3, 4, 5, 6}, "startMinute": 0, "endMinute": 1440}},
				},
				"anomalyIpBan": map[string]any{
					"enabled":            true,
					"failureThreshold":   5,
					"windowSeconds":      60,
					"banDurationSeconds": 120,
					"maxTrackedIps":      4096,
				},
			},
			"globalTraffic": map[string]any{
				"maxConcurrentRequests": 8192,
				"maxRequestBodyBytes":   16 << 20,
				"invalidKeyRpm":         60,
				"invalidKeyBurst":       10,
				"globalRpm":             20000000,
				"globalBurst":           20000000,
				"globalRps":             2000000,
				"globalRpsBurst":        2000000,
				"ipRpm":                 10000000,
				"ipBurst":               10000000,
				"ipMaxConcurrent":       4096,
				"queueMaxDepth":         512,
				"queueTimeoutMs":        5000,
			},
		}); err != nil || code != http.StatusOK {
			return nil, fmt.Errorf("PUT /governance/global code=%d err=%v body=%s", code, err, string(out))
		}

		// 2. Create a full Stage 1-5B per-key policy.
		out, code, err := doJSON(http.MethodPost, "/cpamp/governance/policies", map[string]any{
			"name": "Stage5B2 Perf Benchmark Policy",
			"traffic": map[string]any{
				"rpm":                 10000000,
				"burst":               10000000,
				"rps":                 1000000,
				"rpsBurst":            1000000,
				"maxConcurrent":       4096,
				"maxRequestBodyBytes": 16 << 20,
				"queueMaxDepth":       256,
				"queueTimeoutMs":      5000,
			},
			"ipAccess": map[string]any{
				"mode":  "denylist",
				"cidrs": []string{"192.0.2.0/24", "198.51.100.0/24"},
			},
			"endpointAccess": map[string]any{
				"mode":      "allowlist",
				"protocols": []string{"openai_chat", "openai_responses", "anthropic_messages", "openai_models"},
				"endpoints": []string{"/v1/chat/completions", "/v1/responses", "/v1/messages", "/v1/models"},
			},
			"scheduleAccess": map[string]any{
				"mode":     "allowlist",
				"timezone": "UTC",
				"windows":  []map[string]any{{"days": []int{0, 1, 2, 3, 4, 5, 6}, "startMinute": 0, "endMinute": 1440}},
			},
			"modelAccess": map[string]any{
				"mode":                 "allowlist",
				"models":               []string{"gpt-6-astra", "claude-4.6-sonnet", "gemini-4-neon"},
				"denyReservedPrefixes": true,
			},
			"rules": []map[string]any{{
				"metric":      "request",
				"enforcement": "hard",
				"action":      "reject",
				"durability":  "runtime_local",
				"limitValue":  100000000,
				"window": map[string]any{
					"kind":       "fixed",
					"durationMs": int64(24 * time.Hour / time.Millisecond),
					"anchorAtMs": time.Now().UTC().Truncate(24 * time.Hour).UnixMilli(),
				},
			}},
		})
		if err != nil || code != http.StatusCreated {
			return nil, fmt.Errorf("POST /governance/policies code=%d err=%v body=%s", code, err, string(out))
		}
		var polResp struct {
			Policy struct {
				ID string `json:"id"`
			} `json:"policy"`
		}
		if err := json.Unmarshal(out, &polResp); err != nil || polResp.Policy.ID == "" {
			return nil, fmt.Errorf("decode created policy: %v (%s)", err, string(out))
		}
		policyID = polResp.Policy.ID
	}

	secrets := make([]string, 0, keyCount)
	for i := range keyCount {
		out, code, err := doJSON(http.MethodPost, "/api-keys", map[string]any{
			"requestId": fmt.Sprintf("a0a0a0a0a0a0a0a0a0a0a0a0%08x", i+1),
			"name":      fmt.Sprintf("Bench Key %03d", i),
		})
		if err != nil || (code != http.StatusCreated && code != http.StatusOK) {
			return nil, fmt.Errorf("POST /api-keys[%d] code=%d err=%v body=%s", i, code, err, string(out))
		}
		var keyResp struct {
			Key struct {
				ID string `json:"id"`
			} `json:"key"`
			CreatedSecret string `json:"createdSecret"`
		}
		if err := json.Unmarshal(out, &keyResp); err != nil || keyResp.CreatedSecret == "" {
			return nil, fmt.Errorf("decode api-key[%d]: %v (%s)", i, err, string(out))
		}
		secrets = append(secrets, keyResp.CreatedSecret)
		if govOn && policyID != "" {
			bindOut, bindCode, bindErr := doJSON(http.MethodPut, "/cpamp/api-keys/"+keyResp.Key.ID+"/policy", map[string]any{
				"policyId": policyID,
			})
			if bindErr != nil || bindCode != http.StatusOK {
				return nil, fmt.Errorf("bind policy key[%d] code=%d err=%v body=%s", i, bindCode, bindErr, string(bindOut))
			}
		}
	}
	return secrets, nil
}

// parsePSCPUTime parses ps -o time= formats: "MM:SS.cc", "MM:SS", "HH:MM:SS", or "D-HH:MM:SS".
func parsePSCPUTime(raw string) (float64, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, false
	}
	var days float64
	if dStr, rest, ok := strings.Cut(raw, "-"); ok {
		d, err := strconv.ParseFloat(dStr, 64)
		if err != nil {
			return 0, false
		}
		days = d
		raw = rest
	}
	parts := strings.Split(raw, ":")
	switch len(parts) {
	case 2:
		mins, err1 := strconv.ParseFloat(parts[0], 64)
		secs, err2 := strconv.ParseFloat(parts[1], 64)
		if err1 != nil || err2 != nil {
			return 0, false
		}
		return days*86400 + mins*60 + secs, true
	case 3:
		hrs, err1 := strconv.ParseFloat(parts[0], 64)
		mins, err2 := strconv.ParseFloat(parts[1], 64)
		secs, err3 := strconv.ParseFloat(parts[2], 64)
		if err1 != nil || err2 != nil || err3 != nil {
			return 0, false
		}
		return days*86400 + hrs*3600 + mins*60 + secs, true
	default:
		return 0, false
	}
}

func readLinuxCPUTimeSec(pid int) (float64, bool) {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, false
	}
	idx := bytes.LastIndexByte(raw, ')')
	if idx < 0 || idx+2 >= len(raw) {
		return 0, false
	}
	fields := strings.Fields(string(raw[idx+2:]))
	// After ") ", field[0] is state (field 3), utime is field 14 (idx 11), stime is field 15 (idx 12).
	if len(fields) <= 12 {
		return 0, false
	}
	utime, err1 := strconv.ParseUint(fields[11], 10, 64)
	stime, err2 := strconv.ParseUint(fields[12], 10, 64)
	if err1 != nil || err2 != nil {
		return 0, false
	}
	const linuxUserHZ = 100.0
	return float64(utime+stime) / linuxUserHZ, true
}

func countMacOSNumericFDs(pid int) int {
	out, err := exec.Command("lsof", "-F", "f", "-nP", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return 0
	}
	count := 0
	for _, line := range bytes.Split(out, []byte("\n")) {
		if len(line) >= 2 && line[0] == 'f' && line[1] >= '0' && line[1] <= '9' {
			count++
		}
	}
	return count
}

func sampleProcess(pid int) procSample {
	if pid <= 0 {
		return procSample{}
	}
	s := procSample{SampledAt: time.Now()}
	if runtime.GOOS == "linux" {
		if cpuSec, ok := readLinuxCPUTimeSec(pid); ok {
			s.CPUTimeSec = cpuSec
			s.HasCPUTime = true
		}
		if out, err := exec.Command("ps", "-o", "rss=", "-p", strconv.Itoa(pid)).Output(); err == nil {
			s.RSSKiB, _ = strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
		}
		if entries, err := os.ReadDir(fmt.Sprintf("/proc/%d/fd", pid)); err == nil {
			s.OpenFDs = len(entries)
		}
	} else {
		if out, err := exec.Command("ps", "-o", "time=,rss=", "-p", strconv.Itoa(pid)).Output(); err == nil {
			fields := strings.Fields(string(out))
			if len(fields) >= 2 {
				if cpuSec, ok := parsePSCPUTime(fields[0]); ok {
					s.CPUTimeSec = cpuSec
					s.HasCPUTime = true
				}
				s.RSSKiB, _ = strconv.ParseInt(fields[1], 10, 64)
			}
		}
		s.OpenFDs = countMacOSNumericFDs(pid)
	}
	return s
}

type procSampler struct {
	ingressPID int
	managerPID int
	cancel     context.CancelFunc
	wg         sync.WaitGroup
	mu         sync.Mutex
	ingSamples []procSample
	mgrSamples []procSample
}

func startProcSampler(ingressPID, managerPID int, interval time.Duration) *procSampler {
	if interval <= 0 {
		interval = 100 * time.Millisecond
	}
	ctx, cancel := context.WithCancel(context.Background())
	ps := &procSampler{
		ingressPID: ingressPID,
		managerPID: managerPID,
		cancel:     cancel,
	}
	sampleOnce := func() {
		ing := sampleProcess(ingressPID)
		var mgr procSample
		if managerPID > 0 {
			mgr = sampleProcess(managerPID)
		}
		ps.mu.Lock()
		ps.ingSamples = append(ps.ingSamples, ing)
		if managerPID > 0 {
			ps.mgrSamples = append(ps.mgrSamples, mgr)
		}
		ps.mu.Unlock()
	}
	// Capture exact baseline CPU time synchronously before the load group starts.
	sampleOnce()
	ps.wg.Add(1)
	go func() {
		defer ps.wg.Done()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				sampleOnce()
				return
			case <-ticker.C:
				sampleOnce()
			}
		}
	}()
	return ps
}

func (ps *procSampler) stop() (ing procSummary, mgr *procSummary, group procSummary) {
	ps.cancel()
	ps.wg.Wait()
	ps.mu.Lock()
	defer ps.mu.Unlock()
	ing = summarizeSamples(ps.ingSamples)
	if ps.managerPID > 0 && len(ps.mgrSamples) > 0 {
		m := summarizeSamples(ps.mgrSamples)
		mgr = &m
		n := min(len(ps.ingSamples), len(ps.mgrSamples))
		combined := make([]procSample, n)
		for i := range n {
			combined[i] = procSample{
				SampledAt:  ps.ingSamples[i].SampledAt,
				CPUTimeSec: ps.ingSamples[i].CPUTimeSec + ps.mgrSamples[i].CPUTimeSec,
				HasCPUTime: ps.ingSamples[i].HasCPUTime && ps.mgrSamples[i].HasCPUTime,
				RSSKiB:     ps.ingSamples[i].RSSKiB + ps.mgrSamples[i].RSSKiB,
				OpenFDs:    ps.ingSamples[i].OpenFDs + ps.mgrSamples[i].OpenFDs,
			}
		}
		group = summarizeSamples(combined)
	} else {
		group = ing
	}
	return ing, mgr, group
}

func summarizeSamples(samples []procSample) procSummary {
	if len(samples) == 0 {
		return procSummary{}
	}
	var sumRSS int64
	var out procSummary
	out.Samples = len(samples)
	for i, s := range samples {
		sumRSS += s.RSSKiB
		if s.RSSKiB > out.PeakRSSKiB {
			out.PeakRSSKiB = s.RSSKiB
		}
		if s.OpenFDs > out.PeakFDs {
			out.PeakFDs = s.OpenFDs
		}
		if i > 0 && s.HasCPUTime && samples[i-1].HasCPUTime {
			dt := s.SampledAt.Sub(samples[i-1].SampledAt).Seconds()
			dCPU := s.CPUTimeSec - samples[i-1].CPUTimeSec
			if dt >= 0.04 && dCPU >= 0 {
				pct := (dCPU / dt) * 100.0
				if pct > out.PeakCPUPct {
					out.PeakCPUPct = pct
				}
			}
		}
	}
	if len(samples) >= 2 {
		first, last := samples[0], samples[len(samples)-1]
		if first.HasCPUTime && last.HasCPUTime {
			totalDT := last.SampledAt.Sub(first.SampledAt).Seconds()
			totalCPU := last.CPUTimeSec - first.CPUTimeSec
			if totalDT > 0 && totalCPU >= 0 {
				out.AvgCPUPct = (totalCPU / totalDT) * 100.0
				if out.AvgCPUPct > out.PeakCPUPct {
					out.PeakCPUPct = out.AvgCPUPct
				}
			}
		}
	}
	out.AvgRSSKiB = sumRSS / int64(len(samples))
	out.EndFDs = samples[len(samples)-1].OpenFDs
	return out
}

func newLoadHTTPClient(maxConns int) *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			Proxy: nil,
			DialContext: (&net.Dialer{
				Timeout:   5 * time.Second,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			MaxIdleConns:        maxConns,
			MaxIdleConnsPerHost: maxConns,
			IdleConnTimeout:     60 * time.Second,
			DisableCompression:  true,
		},
	}
}

func percentileMs(samplesNs []int64, pct float64) float64 {
	if len(samplesNs) == 0 {
		return 0
	}
	cp := slices.Clone(samplesNs)
	slices.Sort(cp)
	idx := int(float64(len(cp)-1) * pct)
	if idx < 0 {
		idx = 0
	}
	if idx >= len(cp) {
		idx = len(cp) - 1
	}
	return float64(cp[idx]) / 1e6
}

func buildLargeJSON(sizeBytes int) []byte {
	prefix := []byte(`{"model":"gpt-6-astra","stream":false,"messages":[{"role":"user","content":"`)
	suffix := []byte(`"}]}`)
	padLen := sizeBytes - len(prefix) - len(suffix)
	if padLen < 16 {
		padLen = 16
	}
	buf := make([]byte, 0, len(prefix)+padLen+len(suffix))
	buf = append(buf, prefix...)
	buf = append(buf, bytes.Repeat([]byte("a"), padLen)...)
	buf = append(buf, suffix...)
	return buf
}

func executeAllLoadGroups(
	ctx context.Context,
	topology, modeLabel, ingAddr, ctrlAddr, inferenceBase string,
	secrets []string,
	ingPID, mgrPID int,
	govOn bool,
	duration time.Duration,
	workers int,
	sseLevels []int,
) ([]groupResult, error) {
	baseURL := "http://" + ingAddr + inferenceBase + "/v1/chat/completions"
	var results []groupResult

	// Group 1: SSE Concurrency Ladder
	for _, level := range sseLevels {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		res := runGroup1SSE(ctx, topology, modeLabel, baseURL, ctrlAddr, secrets, ingPID, mgrPID, level)
		results = append(results, res)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// Group 2A: High-RPS Short Requests (Single Hot Key)
	results = append(results, runGroup2ShortHTTP(ctx, topology, modeLabel, "G2-HighRPS-HotKey", baseURL, ctrlAddr, secrets[:1], ingPID, mgrPID, workers, duration))
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// Group 2B: High-RPS Short Requests (Multi-Key)
	results = append(results, runGroup2ShortHTTP(ctx, topology, modeLabel, fmt.Sprintf("G2-HighRPS-MultiKey%d", len(secrets)), baseURL, ctrlAddr, secrets, ingPID, mgrPID, workers, duration))
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// Group 3: High-Frequency Reject & Invalid-Key / Anomaly-Source Flood (8192 unique IPs)
	results = append(results, runGroup3RejectFlood(ctx, topology, modeLabel, baseURL, ctrlAddr, ingPID, mgrPID, workers, duration))
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// Group 4: Large Context Body Amplification (1 MiB, 4 MiB, 16 MiB + oversize 413 when GovernanceOn)
	for _, sizeMiB := range []int{1, 4, 16} {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		results = append(results, runGroup4LargeBody(ctx, topology, modeLabel, baseURL, ctrlAddr, secrets[0], ingPID, mgrPID, sizeMiB, govOn, false))
	}
	if govOn {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		results = append(results, runGroup4LargeBody(ctx, topology, modeLabel, baseURL, ctrlAddr, secrets[0], ingPID, mgrPID, 18, govOn, true))
	}
	return results, nil
}

func runGroup1SSE(parentCtx context.Context, topology, modeLabel, url, ctrlAddr string, secrets []string, ingPID, mgrPID, concurrency int) groupResult {
	client := newLoadHTTPClient(concurrency + 64)
	defer client.CloseIdleConnections()

	sampler := startProcSampler(ingPID, mgrPID, 100*time.Millisecond)
	startWall := time.Now()

	ctx, cancel := context.WithCancel(parentCtx)
	defer cancel()

	payload := []byte(`{"model":"gpt-6-astra","stream":true,"messages":[{"role":"user","content":"sse"}]}`)
	var latMu sync.Mutex
	ttfts := make([]int64, 0, concurrency)
	var okCount, errCount atomic.Int64
	ready := make(chan struct{}, concurrency)
	var wg sync.WaitGroup

	const rampBatch = 64
	for base := 0; base < concurrency; base += rampBatch {
		end := min(base+rampBatch, concurrency)
		batch := end - base
		for i := base; i < end; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
				if err != nil {
					errCount.Add(1)
					ready <- struct{}{}
					return
				}
				req.Header.Set("Authorization", "Bearer "+secrets[idx%len(secrets)])
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Accept", "text/event-stream")
				t0 := time.Now()
				resp, err := client.Do(req)
				if err != nil {
					errCount.Add(1)
					ready <- struct{}{}
					return
				}
				defer func() { _ = resp.Body.Close() }()
				if resp.StatusCode != http.StatusOK {
					errCount.Add(1)
					ready <- struct{}{}
					return
				}
				buf := make([]byte, 256)
				if _, err := resp.Body.Read(buf); err != nil {
					errCount.Add(1)
					ready <- struct{}{}
					return
				}
				dt := time.Since(t0).Nanoseconds()
				latMu.Lock()
				ttfts = append(ttfts, dt)
				latMu.Unlock()
				okCount.Add(1)
				ready <- struct{}{}
				<-ctx.Done()
			}(i)
		}
		for range batch {
			<-ready
		}
	}

	// Hold all concurrent SSE connections open briefly so OS sampler captures steady-state RSS & FDs.
	time.Sleep(600 * time.Millisecond)
	cancel()
	wg.Wait()
	client.CloseIdleConnections()
	time.Sleep(200 * time.Millisecond)

	elapsed := time.Since(startWall).Seconds()
	ing, mgr, grp := sampler.stop()
	diag, _ := fetchGovernanceDiag(ctrlAddr)

	return groupResult{
		Topology:       topology,
		Mode:           modeLabel,
		Group:          fmt.Sprintf("G1-SSE-%d", concurrency),
		Params:         fmt.Sprintf("conns=%d hold=600ms", concurrency),
		DurationSec:    elapsed,
		Requests:       int64(concurrency),
		Succeeded:      okCount.Load(),
		Errors:         errCount.Load(),
		RPS:            float64(okCount.Load()) / elapsed,
		P50Ms:          percentileMs(ttfts, 0.50),
		P99Ms:          percentileMs(ttfts, 0.99),
		Ingress:        ing,
		Manager:        mgr,
		ProcessGroup:   grp,
		GovernanceDiag: diag,
	}
}

func runGroup2ShortHTTP(parentCtx context.Context, topology, modeLabel, groupName, url, ctrlAddr string, secrets []string, ingPID, mgrPID, workers int, duration time.Duration) groupResult {
	client := newLoadHTTPClient(workers * 4)
	defer client.CloseIdleConnections()
	payload := []byte(`{"model":"gpt-6-astra","stream":false,"messages":[{"role":"user","content":"ping"}]}`)

	sampler := startProcSampler(ingPID, mgrPID, 100*time.Millisecond)
	startWall := time.Now()
	stopAt := startWall.Add(duration)

	var total, okCount, rejCount, errCount atomic.Int64
	var latMu sync.Mutex
	samples := make([]int64, 0, 16384)
	var wg sync.WaitGroup

	for w := range workers {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			const maxLocal = 4096
			local := make([]int64, 0, 2048)
			rng := rand.New(rand.NewPCG(0x5b2d44f0, uint64(workerID)+1))
			var seen uint64
			var i int
			for time.Now().Before(stopAt) && parentCtx.Err() == nil {
				i++
				n := total.Add(1)
				req, err := http.NewRequestWithContext(parentCtx, http.MethodPost, url, bytes.NewReader(payload))
				if err != nil {
					errCount.Add(1)
					continue
				}
				req.Header.Set("Authorization", "Bearer "+secrets[(workerID+i)%len(secrets)])
				req.Header.Set("Content-Type", "application/json")
				t0 := time.Now()
				resp, err := client.Do(req)
				if err != nil {
					errCount.Add(1)
					continue
				}
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
				dt := time.Since(t0).Nanoseconds()
				if resp.StatusCode == http.StatusOK {
					okCount.Add(1)
				} else if resp.StatusCode >= 400 && resp.StatusCode < 500 {
					rejCount.Add(1)
				} else {
					errCount.Add(1)
				}
				if (n & 3) == 0 {
					seen++
					if len(local) < maxLocal {
						local = append(local, dt)
					} else if slot := rng.Uint64N(seen); slot < maxLocal {
						local[slot] = dt
					}
				}
			}
			latMu.Lock()
			samples = append(samples, local...)
			latMu.Unlock()
		}(w)
	}
	wg.Wait()
	elapsed := time.Since(startWall).Seconds()
	ing, mgr, grp := sampler.stop()
	diag, _ := fetchGovernanceDiag(ctrlAddr)

	reqs := total.Load()
	rejPct := 0.0
	if reqs > 0 {
		rejPct = float64(rejCount.Load()) * 100.0 / float64(reqs)
	}
	return groupResult{
		Topology:       topology,
		Mode:           modeLabel,
		Group:          groupName,
		Params:         fmt.Sprintf("workers=%d keys=%d dur=%s", workers, len(secrets), duration),
		DurationSec:    elapsed,
		Requests:       reqs,
		Succeeded:      okCount.Load(),
		Rejected:       rejCount.Load(),
		Errors:         errCount.Load(),
		RejectRatePct:  rejPct,
		RPS:            float64(reqs) / elapsed,
		P50Ms:          percentileMs(samples, 0.50),
		P99Ms:          percentileMs(samples, 0.99),
		Ingress:        ing,
		Manager:        mgr,
		ProcessGroup:   grp,
		GovernanceDiag: diag,
	}
}

func runGroup3RejectFlood(parentCtx context.Context, topology, modeLabel, url, ctrlAddr string, ingPID, mgrPID, workers int, duration time.Duration) groupResult {
	client := newLoadHTTPClient(workers * 4)
	defer client.CloseIdleConnections()

	const uniqueIPs = 8192
	ips := make([]string, uniqueIPs)
	for i := range uniqueIPs {
		ips[i] = fmt.Sprintf("10.%d.%d.%d", 1+(i/62500)%250, (i/250)%250, (i%250)+1)
	}
	payload := []byte(`{"model":"gpt-6-astra"}`)

	sampler := startProcSampler(ingPID, mgrPID, 100*time.Millisecond)
	startWall := time.Now()
	stopAt := startWall.Add(duration)

	var total, rejCount, errCount atomic.Int64
	var latMu sync.Mutex
	samples := make([]int64, 0, 16384)
	var wg sync.WaitGroup

	for w := range workers {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			const maxLocal = 4096
			local := make([]int64, 0, 2048)
			rng := rand.New(rand.NewPCG(0x5b2e55f1, uint64(workerID)+1))
			var seen uint64
			for time.Now().Before(stopAt) && parentCtx.Err() == nil {
				n := total.Add(1)
				ip := ips[int(n)%uniqueIPs]
				req, err := http.NewRequestWithContext(parentCtx, http.MethodPost, url, bytes.NewReader(payload))
				if err != nil {
					errCount.Add(1)
					continue
				}
				req.Header.Set("Authorization", fmt.Sprintf("Bearer sk-invalid-%d-%d", workerID, n&1023))
				req.Header.Set("X-Forwarded-For", ip)
				req.Header.Set("Content-Type", "application/json")
				t0 := time.Now()
				resp, err := client.Do(req)
				if err != nil {
					errCount.Add(1)
					continue
				}
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
				dt := time.Since(t0).Nanoseconds()
				if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusForbidden {
					rejCount.Add(1)
				} else {
					errCount.Add(1)
				}
				if (n & 3) == 0 {
					seen++
					if len(local) < maxLocal {
						local = append(local, dt)
					} else if slot := rng.Uint64N(seen); slot < maxLocal {
						local[slot] = dt
					}
				}
			}
			latMu.Lock()
			samples = append(samples, local...)
			latMu.Unlock()
		}(w)
	}
	wg.Wait()
	elapsed := time.Since(startWall).Seconds()
	ing, mgr, grp := sampler.stop()
	diag, _ := fetchGovernanceDiag(ctrlAddr)

	reqs := total.Load()
	rejPct := 0.0
	if reqs > 0 {
		rejPct = float64(rejCount.Load()) * 100.0 / float64(reqs)
	}
	return groupResult{
		Topology:       topology,
		Mode:           modeLabel,
		Group:          "G3-RejectFlood-8192IP",
		Params:         fmt.Sprintf("workers=%d uniqueIPs=%d dur=%s", workers, uniqueIPs, duration),
		DurationSec:    elapsed,
		Requests:       reqs,
		Rejected:       rejCount.Load(),
		Errors:         errCount.Load(),
		RejectRatePct:  rejPct,
		RPS:            float64(reqs) / elapsed,
		P50Ms:          percentileMs(samples, 0.50),
		P99Ms:          percentileMs(samples, 0.99),
		Ingress:        ing,
		Manager:        mgr,
		ProcessGroup:   grp,
		GovernanceDiag: diag,
	}
}

func runGroup4LargeBody(parentCtx context.Context, topology, modeLabel, url, ctrlAddr, secret string, ingPID, mgrPID, sizeMiB int, govOn, expectOversize413 bool) groupResult {
	client := newLoadHTTPClient(16)
	defer client.CloseIdleConnections()

	payload := buildLargeJSON(sizeMiB << 20)
	iterations := 30
	if expectOversize413 {
		iterations = 10
	} else if sizeMiB >= 16 {
		iterations = 10
	} else if sizeMiB >= 4 {
		iterations = 20
	}

	sampler := startProcSampler(ingPID, mgrPID, 50*time.Millisecond)
	startWall := time.Now()
	samples := make([]int64, 0, iterations)
	var okCount, rejCount, errCount int64

	for range iterations {
		if parentCtx.Err() != nil {
			break
		}
		req, err := http.NewRequestWithContext(parentCtx, http.MethodPost, url, bytes.NewReader(payload))
		if err != nil {
			errCount++
			continue
		}
		req.Header.Set("Authorization", "Bearer "+secret)
		req.Header.Set("Content-Type", "application/json")
		t0 := time.Now()
		resp, err := client.Do(req)
		if err != nil {
			errCount++
			continue
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		samples = append(samples, time.Since(t0).Nanoseconds())
		if expectOversize413 {
			if resp.StatusCode == http.StatusRequestEntityTooLarge {
				rejCount++
			} else {
				errCount++
			}
			continue
		}
		if resp.StatusCode == http.StatusOK {
			okCount++
		} else if resp.StatusCode >= 400 && resp.StatusCode < 500 {
			rejCount++
		} else {
			errCount++
		}
	}
	elapsed := time.Since(startWall).Seconds()
	ing, mgr, grp := sampler.stop()
	diag, _ := fetchGovernanceDiag(ctrlAddr)

	groupName := fmt.Sprintf("G4-LargeBody-%dMiB", sizeMiB)
	if expectOversize413 {
		groupName = fmt.Sprintf("G4-LargeBody-Oversize%dMiB-413", sizeMiB)
	}
	total := int64(len(samples))
	rejPct := 0.0
	if total > 0 {
		rejPct = float64(rejCount) * 100.0 / float64(total)
	}
	return groupResult{
		Topology:       topology,
		Mode:           modeLabel,
		Group:          groupName,
		Params:         fmt.Sprintf("size=%dMiB iters=%d modelACL=%v", sizeMiB, total, govOn),
		DurationSec:    elapsed,
		Requests:       total,
		Succeeded:      okCount,
		Rejected:       rejCount,
		Errors:         errCount,
		RejectRatePct:  rejPct,
		RPS:            float64(total) / elapsed,
		P50Ms:          percentileMs(samples, 0.50),
		P99Ms:          percentileMs(samples, 0.99),
		Ingress:        ing,
		Manager:        mgr,
		ProcessGroup:   grp,
		GovernanceDiag: diag,
	}
}

func parseIntList(raw string) ([]int, error) {
	parts := strings.Split(raw, ",")
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		v, err := strconv.Atoi(p)
		if err != nil || v <= 0 {
			return nil, fmt.Errorf("invalid integer %q", p)
		}
		out = append(out, v)
	}
	return out, nil
}

func printMarkdownReport(rep report) {
	fmt.Printf("# CPAMP v2 §6 / F-17 Multi-Process A/B Benchmark Report\n\n")
	fmt.Printf("- Timestamp: `%s`\n", rep.Timestamp)
	fmt.Printf("- Environment: `%s/%s`, CPU: `%s` (%d cores), RAM: `%.1f GiB`, Go: `%s`, `ulimit -n`: `%d`\n\n",
		rep.Env.GOOS, rep.Env.GOARCH, rep.Env.CPUModel, rep.Env.NumCPU,
		float64(rep.Env.MemBytes)/(1024*1024*1024), rep.Env.GoVersion, rep.Env.NoFile)

	fmt.Println("| Topology | Mode | Group | Reqs | Err | Reject% | RPS | P50 (ms) | P99 (ms) | Ingress CPU% (avg/pk) | Ingress RSS KiB (pk) | Ingress FD (pk/end) | Group CPU% (pk) | Group RSS KiB (pk) | Group FD (pk) |")
	fmt.Println("|---|---|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|")
	for _, r := range rep.Results {
		fmt.Printf("| %s | %s | %s | %d | %d | %.1f%% | %.1f | %.2f | %.2f | %.1f / %.1f | %d | %d / %d | %.1f | %d | %d |\n",
			r.Topology, r.Mode, r.Group, r.Requests, r.Errors, r.RejectRatePct, r.RPS,
			r.P50Ms, r.P99Ms,
			r.Ingress.AvgCPUPct, r.Ingress.PeakCPUPct, r.Ingress.PeakRSSKiB, r.Ingress.PeakFDs, r.Ingress.EndFDs,
			r.ProcessGroup.PeakCPUPct, r.ProcessGroup.PeakRSSKiB, r.ProcessGroup.PeakFDs)
	}
}
