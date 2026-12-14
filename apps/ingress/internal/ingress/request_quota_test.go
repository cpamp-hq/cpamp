package ingress

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type decodedStage3PolicyError struct {
	Error struct {
		Code           string `json:"code"`
		Message        string `json:"message"`
		RuleID         string `json:"ruleId"`
		PolicyRevision int64  `json:"policyRevision"`
		Durability     string `json:"durability"`
		Limit          *int64 `json:"limit"`
		Used           *int64 `json:"used"`
		WindowStartMs  int64  `json:"windowStartMs"`
		WindowEndMs    int64  `json:"windowEndMs"`
		RequestedModel string `json:"requestedModel"`
	} `json:"error"`
}

func decodeStage3PolicyError(t *testing.T, body io.Reader) decodedStage3PolicyError {
	t.Helper()
	var out decodedStage3PolicyError
	if err := json.NewDecoder(body).Decode(&out); err != nil {
		t.Fatalf("decode stage3 policy error: %v", err)
	}
	return out
}

const (
	testPolicyID1 = "0123456789abcdef0123456789abcdef"
	testPolicyID2 = "fedcba9876543210fedcba9876543210"
	testRuleID1   = "11111111111111111111111111111111"
	testRuleID2   = "22222222222222222222222222222222"
	testRuleID3   = "33333333333333333333333333333333"
	testRuleID4   = "44444444444444444444444444444444"
)

func TestDecodePolicySnapshotStage3ContractAndValidation(t *testing.T) {
	t.Parallel()

	digest := HashAPIKey("sk-stage3-contract")
	raw := fmt.Sprintf(`{
		"schemaVersion": 1,
		"installationId": "inst-s3",
		"generation": "gen-s3",
		"revision": 9,
		"restoreEpoch": 2,
		"generatedAtMs": 1700000000000,
		"expiresAtMs": 1700000060000,
		"keys": [
			{
				"keyId": "key-s3",
				"keyDigest": %q,
				"lifecycle": "active",
				"expiresAtMs": 0,
				"requestQuota": {
					"policyId": %q,
					"policyRevision": 3,
					"rules": [
						{
							"ruleId": %q,
							"enforcement": "hard",
							"durability": "runtime_local",
							"limit": 100,
							"window": {
								"kind": "fixed",
								"durationMs": 18000000,
								"calendarMonths": 0,
								"anchorMs": 1700000000000,
								"timezone": "UTC"
							}
						},
						{
							"ruleId": %q,
							"enforcement": "hard",
							"durability": "crash_durable",
							"limit": 50,
							"window": {
								"kind": "rolling",
								"durationMs": 60000
							}
						}
					]
				},
				"modelAccess": {
					"policyId": %q,
					"policyRevision": 3,
					"ruleId": %q,
					"mode": "allowlist",
					"models": ["gpt-6-astra", "claude-4-sonnet"],
					"denyReservedPrefixes": true
				}
			}
		]
	}`, digest, testPolicyID1, testRuleID1, testRuleID2, testPolicyID1, testRuleID3)

	snap, err := DecodePolicySnapshot(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("DecodePolicySnapshot stage3 failed: %v", err)
	}
	if snap.RestoreEpoch != 2 || len(snap.Keys) != 1 || snap.Keys[0].RequestQuota == nil || snap.Keys[0].ModelAccess == nil {
		t.Fatalf("unexpected decoded snapshot: %+v", snap)
	}
	if len(snap.Keys[0].RequestQuota.Rules) != 2 || snap.Keys[0].ModelAccess.Mode != ModelAccessModeAllowlist {
		t.Fatalf("unexpected decoded stage3 key policy: quota=%+v acl=%+v", snap.Keys[0].RequestQuota, snap.Keys[0].ModelAccess)
	}

	// Stage 1/2 snapshot omits Stage 3 fields cleanly on re-encode.
	stage1JSON := fmt.Sprintf(`{
		"schemaVersion": 1,
		"installationId": "inst-s1",
		"revision": 1,
		"generatedAtMs": 1700000000000,
		"expiresAtMs": 1700000060000,
		"keys": [{"keyId": "k1", "keyDigest": %q, "lifecycle": "active", "expiresAtMs": 0}]
	}`, digest)
	s1, err := DecodePolicySnapshot(strings.NewReader(stage1JSON))
	if err != nil {
		t.Fatalf("DecodePolicySnapshot stage1 failed: %v", err)
	}
	encoded, err := json.Marshal(s1)
	if err != nil {
		t.Fatalf("marshal stage1: %v", err)
	}
	for _, forbidden := range []string{"restoreEpoch", "requestQuota", "modelAccess"} {
		if strings.Contains(string(encoded), forbidden) {
			t.Fatalf("stage1 re-encode leaked %q: %s", forbidden, string(encoded))
		}
	}

	// Unknown nested fields must be rejected by DisallowUnknownFields.
	unknownPayloads := []string{
		fmt.Sprintf(`{"schemaVersion":1,"installationId":"i","revision":1,"generatedAtMs":1700000000000,"expiresAtMs":1700000060000,"keys":[{"keyId":"k","keyDigest":%q,"lifecycle":"active","expiresAtMs":0,"requestQuota":{"policyId":%q,"policyRevision":1,"extra":1,"rules":[]}}]}`, digest, testPolicyID1),
		fmt.Sprintf(`{"schemaVersion":1,"installationId":"i","revision":1,"generatedAtMs":1700000000000,"expiresAtMs":1700000060000,"keys":[{"keyId":"k","keyDigest":%q,"lifecycle":"active","expiresAtMs":0,"requestQuota":{"policyId":%q,"policyRevision":1,"rules":[{"ruleId":%q,"enforcement":"hard","durability":"runtime_local","limit":1,"window":{"kind":"rolling","durationMs":1000,"extra":true}}]}}]}`, digest, testPolicyID1, testRuleID1),
		fmt.Sprintf(`{"schemaVersion":1,"installationId":"i","revision":1,"generatedAtMs":1700000000000,"expiresAtMs":1700000060000,"keys":[{"keyId":"k","keyDigest":%q,"lifecycle":"active","expiresAtMs":0,"modelAccess":{"policyId":%q,"policyRevision":1,"ruleId":%q,"mode":"allowlist","models":[],"denyReservedPrefixes":true,"bogus":1}}]}`, digest, testPolicyID1, testRuleID1),
	}
	for idx, payload := range unknownPayloads {
		if _, err := DecodePolicySnapshot(strings.NewReader(payload)); err == nil {
			t.Fatalf("unknown payload[%d] unexpectedly decoded", idx)
		}
	}

	// Apply validation & deep copy isolation.
	now := time.UnixMilli(1_700_000_010_000)
	store := NewPolicyStore(nil, WithPolicyClock(func() time.Time { return now }))
	if err := store.Apply(snap); err != nil {
		t.Fatalf("Apply valid stage3 snapshot failed: %v", err)
	}

	// Mutating original input slice must not mutate store snapshot.
	snap.Keys[0].RequestQuota.Rules[0].Limit = 999999
	snap.Keys[0].ModelAccess.Models[0] = "tampered"
	got, ok := store.Snapshot()
	if !ok {
		t.Fatal("Snapshot() returned false")
	}
	if got.Keys[0].RequestQuota.Rules[0].Limit != 100 || got.Keys[0].ModelAccess.Models[0] != "gpt-6-astra" {
		t.Fatalf("input mutation leaked into PolicyStore: %+v", got.Keys[0])
	}
	// Mutating returned Snapshot() must not mutate store snapshot.
	got.Keys[0].RequestQuota.Rules[0].Limit = 12345
	got.Keys[0].ModelAccess.Models[0] = "mutated"
	got2, _ := store.Snapshot()
	if got2.Keys[0].RequestQuota.Rules[0].Limit != 100 || got2.Keys[0].ModelAccess.Models[0] != "gpt-6-astra" {
		t.Fatalf("Snapshot() return mutation leaked into PolicyStore: %+v", got2.Keys[0])
	}
}

func TestPolicyStoreRequestQuotaValidationRejections(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_000_010_000)
	digest := HashAPIKey("sk-validate")
	makeSnap := func(rq *KeyRequestQuotaSpec) PolicySnapshot {
		return PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-val",
			Generation:     "gen-val",
			Revision:       1,
			GeneratedAtMs:  now.UnixMilli() - 1000,
			ExpiresAtMs:    now.UnixMilli() + 60_000,
			Keys: []PolicyKeyEntry{
				{
					KeyID:        "key-val",
					KeyDigest:    digest,
					Lifecycle:    KeyLifecycleActive,
					RequestQuota: rq,
				},
			},
		}
	}

	tooManyRules := make([]KeyRequestQuotaRule, MaxRequestQuotaRules+1)
	for i := range tooManyRules {
		tooManyRules[i] = KeyRequestQuotaRule{
			RuleID:      fmt.Sprintf("%032x", i+1),
			Enforcement: QuotaEnforcementHard,
			Durability:  QuotaDurabilityRuntimeLocal,
			Limit:       10,
			Window:      QuotaWindowSpec{Kind: QuotaWindowKindRolling, DurationMs: 60_000},
		}
	}

	cases := []struct {
		name string
		spec *KeyRequestQuotaSpec
	}{
		{
			name: "empty policyId",
			spec: &KeyRequestQuotaSpec{
				PolicyID: "  ",
				Rules: []KeyRequestQuotaRule{{
					RuleID: testRuleID1, Enforcement: QuotaEnforcementHard, Durability: QuotaDurabilityRuntimeLocal, Limit: 1,
					Window: QuotaWindowSpec{Kind: QuotaWindowKindRolling, DurationMs: 1000},
				}},
			},
		},
		{
			name: "empty rules",
			spec: &KeyRequestQuotaSpec{PolicyID: testPolicyID1, Rules: nil},
		},
		{
			name: "more than 16 rules",
			spec: &KeyRequestQuotaSpec{PolicyID: testPolicyID1, Rules: tooManyRules},
		},
		{
			name: "invalid ruleId format",
			spec: &KeyRequestQuotaSpec{
				PolicyID: testPolicyID1,
				Rules: []KeyRequestQuotaRule{{
					RuleID: "not-32-hex", Enforcement: QuotaEnforcementHard, Durability: QuotaDurabilityRuntimeLocal, Limit: 1,
					Window: QuotaWindowSpec{Kind: QuotaWindowKindRolling, DurationMs: 1000},
				}},
			},
		},
		{
			name: "duplicate ruleId",
			spec: &KeyRequestQuotaSpec{
				PolicyID: testPolicyID1,
				Rules: []KeyRequestQuotaRule{
					{
						RuleID: testRuleID1, Enforcement: QuotaEnforcementHard, Durability: QuotaDurabilityRuntimeLocal, Limit: 1,
						Window: QuotaWindowSpec{Kind: QuotaWindowKindRolling, DurationMs: 1000},
					},
					{
						RuleID: testRuleID1, Enforcement: QuotaEnforcementHard, Durability: QuotaDurabilityCrashDurable, Limit: 5,
						Window: QuotaWindowSpec{Kind: QuotaWindowKindRolling, DurationMs: 60_000},
					},
				},
			},
		},
		{
			name: "non-hard enforcement",
			spec: &KeyRequestQuotaSpec{
				PolicyID: testPolicyID1,
				Rules: []KeyRequestQuotaRule{{
					RuleID: testRuleID1, Enforcement: "observed", Durability: QuotaDurabilityRuntimeLocal, Limit: 1,
					Window: QuotaWindowSpec{Kind: QuotaWindowKindRolling, DurationMs: 1000},
				}},
			},
		},
		{
			name: "invalid durability",
			spec: &KeyRequestQuotaSpec{
				PolicyID: testPolicyID1,
				Rules: []KeyRequestQuotaRule{{
					RuleID: testRuleID1, Enforcement: QuotaEnforcementHard, Durability: "best_effort", Limit: 1,
					Window: QuotaWindowSpec{Kind: QuotaWindowKindRolling, DurationMs: 1000},
				}},
			},
		},
		{
			name: "negative limit",
			spec: &KeyRequestQuotaSpec{
				PolicyID: testPolicyID1,
				Rules: []KeyRequestQuotaRule{{
					RuleID: testRuleID1, Enforcement: QuotaEnforcementHard, Durability: QuotaDurabilityRuntimeLocal, Limit: -1,
					Window: QuotaWindowSpec{Kind: QuotaWindowKindRolling, DurationMs: 1000},
				}},
			},
		},
		{
			name: "rolling duration exceeds 366d",
			spec: &KeyRequestQuotaSpec{
				PolicyID: testPolicyID1,
				Rules: []KeyRequestQuotaRule{{
					RuleID: testRuleID1, Enforcement: QuotaEnforcementHard, Durability: QuotaDurabilityRuntimeLocal, Limit: 1,
					Window: QuotaWindowSpec{Kind: QuotaWindowKindRolling, DurationMs: MaxQuotaWindowDurationMs + 1},
				}},
			},
		},
		{
			name: "rolling with calendarMonths",
			spec: &KeyRequestQuotaSpec{
				PolicyID: testPolicyID1,
				Rules: []KeyRequestQuotaRule{{
					RuleID: testRuleID1, Enforcement: QuotaEnforcementHard, Durability: QuotaDurabilityRuntimeLocal, Limit: 1,
					Window: QuotaWindowSpec{Kind: QuotaWindowKindRolling, DurationMs: 1000, CalendarMonths: 1},
				}},
			},
		},
		{
			name: "fixed with both durationMs and calendarMonths",
			spec: &KeyRequestQuotaSpec{
				PolicyID: testPolicyID1,
				Rules: []KeyRequestQuotaRule{{
					RuleID: testRuleID1, Enforcement: QuotaEnforcementHard, Durability: QuotaDurabilityRuntimeLocal, Limit: 1,
					Window: QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 1000, CalendarMonths: 1, AnchorMs: 1_700_000_000_000, Timezone: "UTC"},
				}},
			},
		},
		{
			name: "fixed calendarMonths out of range",
			spec: &KeyRequestQuotaSpec{
				PolicyID: testPolicyID1,
				Rules: []KeyRequestQuotaRule{{
					RuleID: testRuleID1, Enforcement: QuotaEnforcementHard, Durability: QuotaDurabilityRuntimeLocal, Limit: 1,
					Window: QuotaWindowSpec{Kind: QuotaWindowKindFixed, CalendarMonths: 13, AnchorMs: 1_700_000_000_000, Timezone: "UTC"},
				}},
			},
		},
		{
			name: "fixed invalid IANA timezone",
			spec: &KeyRequestQuotaSpec{
				PolicyID: testPolicyID1,
				Rules: []KeyRequestQuotaRule{{
					RuleID: testRuleID1, Enforcement: QuotaEnforcementHard, Durability: QuotaDurabilityRuntimeLocal, Limit: 1,
					Window: QuotaWindowSpec{Kind: QuotaWindowKindFixed, CalendarMonths: 1, AnchorMs: 1_700_000_000_000, Timezone: "Mars/Olympus"},
				}},
			},
		},
		{
			name: "fixed Local timezone rejected",
			spec: &KeyRequestQuotaSpec{
				PolicyID: testPolicyID1,
				Rules: []KeyRequestQuotaRule{{
					RuleID: testRuleID1, Enforcement: QuotaEnforcementHard, Durability: QuotaDurabilityRuntimeLocal, Limit: 1,
					Window: QuotaWindowSpec{Kind: QuotaWindowKindFixed, CalendarMonths: 1, AnchorMs: 1_700_000_000_000, Timezone: "Local"},
				}},
			},
		},
		{
			name: "fixed missing anchorMs",
			spec: &KeyRequestQuotaSpec{
				PolicyID: testPolicyID1,
				Rules: []KeyRequestQuotaRule{{
					RuleID: testRuleID1, Enforcement: QuotaEnforcementHard, Durability: QuotaDurabilityRuntimeLocal, Limit: 1,
					Window: QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 60_000},
				}},
			},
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

func quotaTestMs(t *testing.T, zone, value string) int64 {
	t.Helper()
	loc, err := time.LoadLocation(zone)
	if err != nil {
		t.Fatal(err)
	}
	tm, err := time.ParseInLocation("2006-01-02 15:04:05.000", value, loc)
	if err != nil {
		t.Fatal(err)
	}
	return tm.UnixMilli()
}

func TestResolveQuotaWindowParityWithManager(t *testing.T) {
	t.Parallel()

	durationTests := []struct {
		name    string
		spec    QuotaWindowSpec
		ref     int64
		want    ResolvedQuotaWindow
		invalid bool
	}{
		{"rolling exact ms", QuotaWindowSpec{Kind: QuotaWindowKindRolling, DurationMs: 10}, 100, ResolvedQuotaWindow{91, 101}, false},
		{"rolling start nonpositive", QuotaWindowSpec{Kind: QuotaWindowKindRolling, DurationMs: 101}, 100, ResolvedQuotaWindow{}, true},
		{"rolling overflow", QuotaWindowSpec{Kind: QuotaWindowKindRolling, DurationMs: 10}, math.MaxInt64, ResolvedQuotaWindow{}, true},
		{"fixed anchor", QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 10, AnchorMs: 100}, 100, ResolvedQuotaWindow{100, 110}, false},
		{"fixed before anchor floor", QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 10, AnchorMs: 100}, 89, ResolvedQuotaWindow{80, 90}, false},
		{"fixed before anchor boundary", QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 10, AnchorMs: 100}, 90, ResolvedQuotaWindow{90, 100}, false},
		{"fixed after anchor", QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 10, AnchorMs: 100}, 119, ResolvedQuotaWindow{110, 120}, false},
		{"fixed end overflow", QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 10, AnchorMs: 100}, math.MaxInt64, ResolvedQuotaWindow{}, true},
	}
	for _, tc := range durationTests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ResolveQuotaWindow(tc.spec, tc.ref)
			if tc.invalid {
				if !errors.Is(err, ErrQuotaWindowUnresolvable) {
					t.Fatalf("err = %v, want ErrQuotaWindowUnresolvable", err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("got (%+v, %v), want %+v", got, err, tc.want)
			}
		})
	}

	calendarTests := []struct {
		name, zone, anchor, reference, start, end string
		months                                    int64
	}{
		{"basic", "UTC", "2025-01-15 10:20:30.123", "2025-02-01 00:00:00.000", "2025-01-15 10:20:30.123", "2025-02-15 10:20:30.123", 1},
		{"before anchor prior month", "UTC", "2025-02-15 00:00:00.000", "2025-01-20 00:00:00.000", "2025-01-15 00:00:00.000", "2025-02-15 00:00:00.000", 1},
		{"before anchor same month", "UTC", "2025-02-15 00:00:00.000", "2025-02-10 00:00:00.000", "2025-01-15 00:00:00.000", "2025-02-15 00:00:00.000", 1},
		{"Jan31 clamp common year", "UTC", "2025-01-31 10:00:00.000", "2025-02-28 10:00:00.000", "2025-02-28 10:00:00.000", "2025-03-31 10:00:00.000", 1},
		{"Jan31 clamp leap year", "UTC", "2024-01-31 10:00:00.000", "2024-02-29 10:00:00.000", "2024-02-29 10:00:00.000", "2024-03-31 10:00:00.000", 1},
		{"Mar31 no drift", "UTC", "2025-01-31 10:00:00.000", "2025-03-31 10:00:00.000", "2025-03-31 10:00:00.000", "2025-04-30 10:00:00.000", 1},
		{"Asia/Shanghai", "Asia/Shanghai", "2025-01-15 10:20:30.123", "2025-02-15 10:20:30.123", "2025-02-15 10:20:30.123", "2025-03-15 10:20:30.123", 1},
		{"spring DST", "America/New_York", "2025-02-09 03:30:00.000", "2025-03-09 03:30:00.000", "2025-03-09 03:30:00.000", "2025-04-09 03:30:00.000", 1},
		{"fall DST", "America/New_York", "2025-10-02 03:30:00.000", "2025-11-02 03:30:00.000", "2025-11-02 03:30:00.000", "2025-12-02 03:30:00.000", 1},
	}
	for _, tc := range calendarTests {
		t.Run("calendar/"+tc.name, func(t *testing.T) {
			spec := QuotaWindowSpec{
				Kind:           QuotaWindowKindFixed,
				AnchorMs:       quotaTestMs(t, tc.zone, tc.anchor),
				CalendarMonths: tc.months,
				Timezone:       tc.zone,
			}
			got, err := ResolveQuotaWindow(spec, quotaTestMs(t, tc.zone, tc.reference))
			want := ResolvedQuotaWindow{
				StartMs: quotaTestMs(t, tc.zone, tc.start),
				EndMs:   quotaTestMs(t, tc.zone, tc.end),
			}
			if err != nil || got != want {
				t.Fatalf("got (%+v, %v), want %+v", got, err, want)
			}
		})
	}
}

func TestCG04ARuntimeQuotaMultiWindowAllOrNothingAndConcurrencyRelease(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_000_000_000)
	secret := "sk-cg04a-multi"
	var upstreamHits atomic.Int32

	store := NewPolicyStore(nil, WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnEmpty(true), WithPolicyFailClosedOnUnknown(true))
	applySnap := func(rev int64) {
		snap := PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-cg04a",
			Generation:     "gen-1",
			Revision:       rev,
			GeneratedAtMs:  now.UnixMilli(),
			ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
			Keys: []PolicyKeyEntry{
				{
					KeyID:     "key-multi",
					KeyDigest: HashAPIKey(secret),
					Lifecycle: KeyLifecycleActive,
					Traffic: &KeyTrafficLimits{
						PolicyID:          testPolicyID1,
						PolicyRevision:    4,
						MaxConcurrent:     1,
						ConcurrencyRuleID: testRuleID4,
					},
					RequestQuota: &KeyRequestQuotaSpec{
						PolicyID:       testPolicyID1,
						PolicyRevision: 4,
						Rules: []KeyRequestQuotaRule{
							{
								RuleID:      testRuleID1, // Longer rolling window: 5 per 60s
								Enforcement: QuotaEnforcementHard,
								Durability:  QuotaDurabilityRuntimeLocal,
								Limit:       5,
								Window:      QuotaWindowSpec{Kind: QuotaWindowKindRolling, DurationMs: 60_000},
							},
							{
								RuleID:      testRuleID2, // Shorter fixed window: 2 per 10s
								Enforcement: QuotaEnforcementHard,
								Durability:  QuotaDurabilityRuntimeLocal,
								Limit:       2,
								Window: QuotaWindowSpec{
									Kind:       QuotaWindowKindFixed,
									DurationMs: 10_000,
									AnchorMs:   1_700_000_000_000,
								},
							},
						},
					},
				},
			},
		}
		if err := store.Apply(snap); err != nil {
			t.Fatalf("Apply failed: %v", err)
		}
	}
	applySnap(1)

	h, _ := newTestGatewayHandler(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}), store)

	send := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-6-astra"}`))
		req.Header.Set("Authorization", "Bearer "+secret)
		h.ServeHTTP(rec, req)
		return rec
	}

	// Requests 1 and 2 succeed (rule1=2/5, rule2=2/2).
	for i := range 2 {
		rec := send()
		if rec.Code != http.StatusOK {
			t.Fatalf("request %d status = %d, want 200 (body=%s)", i+1, rec.Code, rec.Body.String())
		}
	}

	// Request 3 fails on rule2 (short fixed window) and MUST NOT increment rule1 or leak concurrency.
	now = now.Add(2500 * time.Millisecond)
	rec3 := send()
	if rec3.Code != http.StatusTooManyRequests {
		t.Fatalf("request 3 status = %d, want 429", rec3.Code)
	}
	if ra := rec3.Header().Get("Retry-After"); ra != "8" {
		t.Fatalf("Retry-After = %q, want 8", ra)
	}
	errBody := decodeStage3PolicyError(t, rec3.Body)
	if errBody.Error.Code != "quota_exceeded" ||
		errBody.Error.RuleID != testRuleID2 ||
		errBody.Error.PolicyRevision != 4 ||
		errBody.Error.Durability != QuotaDurabilityRuntimeLocal ||
		errBody.Error.Limit == nil || *errBody.Error.Limit != 2 ||
		errBody.Error.Used == nil || *errBody.Error.Used != 2 ||
		errBody.Error.WindowStartMs != 1_700_000_000_000 ||
		errBody.Error.WindowEndMs != 1_700_000_010_000 {
		t.Fatalf("unexpected 429 quota_exceeded payload: %+v", errBody.Error)
	}
	if diag := store.Diagnostics(); diag.ActiveInFlight != 0 || diag.RejectedQuota != 1 {
		t.Fatalf("diagnostics after quota rejection = %+v, want activeInFlight=0 rejectedQuota=1", diag)
	}

	// Fire 5 more denied attempts while rule2 is exhausted; rule1 must stay untouched at 2/5.
	for range 5 {
		if r := send(); r.Code != http.StatusTooManyRequests {
			t.Fatalf("expected 429 during blocked fixed window, got %d", r.Code)
		}
	}

	// Advance past rule2's first 10s window (to t=+10s) and then t=+20s while staying inside rule1's 60s window.
	// Because denied attempts did NOT burn rule1, exactly 3 more requests must succeed (2+2+1=5), then rule1 blocks!
	now = time.UnixMilli(1_700_000_010_000)
	for i := range 2 {
		if r := send(); r.Code != http.StatusOK {
			t.Fatalf("second fixed window request %d status = %d, want 200", i+1, r.Code)
		}
	}
	now = time.UnixMilli(1_700_000_020_000)
	if r := send(); r.Code != http.StatusOK {
		t.Fatalf("5th total request status = %d, want 200", r.Code)
	}
	// 6th request must now hit rule1 (rolling 5/60s)!
	rec6 := send()
	if rec6.Code != http.StatusTooManyRequests {
		t.Fatalf("6th request status = %d, want 429 on rolling rule1", rec6.Code)
	}
	errBody6 := decodeStage3PolicyError(t, rec6.Body)
	if errBody6.Error.RuleID != testRuleID1 || errBody6.Error.Limit == nil || *errBody6.Error.Limit != 5 || errBody6.Error.Used == nil || *errBody6.Error.Used != 5 {
		t.Fatalf("expected rolling rule1 violation, got %+v", errBody6.Error)
	}
	if upstreamHits.Load() != 5 {
		t.Fatalf("upstreamHits = %d, want 5", upstreamHits.Load())
	}
	if diag := store.Diagnostics(); diag.ActiveInFlight != 0 {
		t.Fatalf("ActiveInFlight leaked: %d", diag.ActiveInFlight)
	}
}

func TestCG04ARollingTimeDrivenReleaseAndZeroLimit(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_000_000_000)
	secret := "sk-rolling"
	zeroSecret := "sk-zero-limit"
	store := NewPolicyStore(nil, WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-roll",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{
			{
				KeyID:     "key-roll",
				KeyDigest: HashAPIKey(secret),
				Lifecycle: KeyLifecycleActive,
				RequestQuota: &KeyRequestQuotaSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					Rules: []KeyRequestQuotaRule{{
						RuleID:      testRuleID1,
						Enforcement: QuotaEnforcementHard,
						Durability:  QuotaDurabilityRuntimeLocal,
						Limit:       2,
						Window:      QuotaWindowSpec{Kind: QuotaWindowKindRolling, DurationMs: 10_000},
					}},
				},
			},
			{
				KeyID:     "key-zero",
				KeyDigest: HashAPIKey(zeroSecret),
				Lifecycle: KeyLifecycleActive,
				RequestQuota: &KeyRequestQuotaSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					Rules: []KeyRequestQuotaRule{{
						RuleID:      testRuleID2,
						Enforcement: QuotaEnforcementHard,
						Durability:  QuotaDurabilityRuntimeLocal,
						Limit:       0,
						Window:      QuotaWindowSpec{Kind: QuotaWindowKindRolling, DurationMs: 10_000},
					}},
				},
			},
		},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	eval := func(key string) PolicyDecision {
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req.Header.Set("Authorization", "Bearer "+key)
		return store.EvaluateRequest(req)
	}

	// Zero-limit key always fails closed with limit=0, used=0 encoded in JSON.
	zDec := eval(zeroSecret)
	if zDec.Allowed || zDec.StatusCode != http.StatusTooManyRequests || zDec.ErrorCode != "quota_exceeded" {
		t.Fatalf("zero-limit decision = %+v, want 429 quota_exceeded", zDec)
	}
	recZero := httptest.NewRecorder()
	writePolicyError(recZero, zDec)
	rawZero := recZero.Body.String()
	if !strings.Contains(rawZero, `"limit":0`) || !strings.Contains(rawZero, `"used":0`) {
		t.Fatalf("expected explicit limit:0 and used:0 in JSON, got %s", rawZero)
	}

	// Request 1 at t=0, Request 2 at t=3000ms.
	if dec := eval(secret); !dec.Allowed {
		t.Fatalf("t=0 denied: %+v", dec)
	}
	now = now.Add(3 * time.Second)
	if dec := eval(secret); !dec.Allowed {
		t.Fatalf("t=3s denied: %+v", dec)
	}

	// At t=9999ms: oldest (t=0) is still inside [0, 10000), must deny with Retry-After=1.
	now = time.UnixMilli(1_700_000_009_999)
	dec := eval(secret)
	if dec.Allowed || dec.RetryAfterSeconds != 1 {
		t.Fatalf("t=9999ms decision = %+v, want denied Retry-After=1", dec)
	}

	// At t=10000ms: oldest (t=0) drops out -> 1 slot released automatically!
	now = time.UnixMilli(1_700_000_010_000)
	if dec := eval(secret); !dec.Allowed {
		t.Fatalf("t=10000ms expected allowed after rolling release: %+v", dec)
	}
	// Immediate second request at t=10000ms is denied until t=13000ms (Retry-After=3).
	dec = eval(secret)
	if dec.Allowed || dec.RetryAfterSeconds != 3 {
		t.Fatalf("second request at t=10000ms decision = %+v, want denied Retry-After=3", dec)
	}

	// At t=13000ms: t=3000ms timestamp drops out -> slot released again!
	now = time.UnixMilli(1_700_000_013_000)
	if dec := eval(secret); !dec.Allowed {
		t.Fatalf("t=13000ms expected allowed: %+v", dec)
	}
}

func TestCG04ARotatePreservesQuotaContinuityAndRejectsWebSocket(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_000_000_000)
	oldSecret := "sk-rot-old"
	newSecret := "sk-rot-new"

	store := NewPolicyStore(nil, WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
	quotaSpec := &KeyRequestQuotaSpec{
		PolicyID:       testPolicyID1,
		PolicyRevision: 2,
		Rules: []KeyRequestQuotaRule{{
			RuleID:      testRuleID1,
			Enforcement: QuotaEnforcementHard,
			Durability:  QuotaDurabilityRuntimeLocal,
			Limit:       2,
			Window:      QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 60_000, AnchorMs: 1_700_000_000_000},
		}},
	}
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-rot",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{{
			KeyID:        "key-canonical-rot",
			KeyDigest:    HashAPIKey(oldSecret),
			Lifecycle:    KeyLifecycleActive,
			Traffic:      &KeyTrafficLimits{MaxConcurrent: 1},
			RequestQuota: quotaSpec,
		}},
	}); err != nil {
		t.Fatalf("Apply rev 1 failed: %v", err)
	}

	var wsUpstreamHits atomic.Int32
	h, _ := newTestGatewayHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isWebSocketUpgrade(r) {
			wsUpstreamHits.Add(1)
			hijacker, ok := w.(http.Hijacker)
			if !ok {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			conn, rw, err := hijacker.Hijack()
			if err != nil {
				return
			}
			_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
			_ = rw.Flush()
			_ = conn.Close()
			return
		}
		w.WriteHeader(http.StatusOK)
	}), store)

	// 1. WebSocket Upgrade handshake must be rejected with 403 governance_ws_unsupported_for_request_quota
	// and must not leak concurrency or burn quota.
	srv := httptest.NewServer(h)
	defer srv.Close()
	conn, err := net.Dial("tcp", strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatalf("dial ingress: %v", err)
	}
	defer conn.Close()
	_, err = io.WriteString(conn, "GET /v1/responses HTTP/1.1\r\nHost: localhost\r\nAuthorization: Bearer "+oldSecret+"\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
	if err != nil {
		t.Fatalf("write ws upgrade: %v", err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), httptest.NewRequest(http.MethodGet, "/v1/responses", nil))
	if err != nil {
		t.Fatalf("read ws response: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("WS upgrade status = %d, want 403", resp.StatusCode)
	}
	wsErr := decodeStage3PolicyError(t, resp.Body)
	if wsErr.Error.Code != "governance_ws_unsupported_for_request_quota" {
		t.Fatalf("WS upgrade error code = %q, want governance_ws_unsupported_for_request_quota", wsErr.Error.Code)
	}
	if wsUpstreamHits.Load() != 0 {
		t.Fatalf("WS upgrade reached upstream (%d hits)", wsUpstreamHits.Load())
	}
	if diag := store.Diagnostics(); diag.ActiveInFlight != 0 {
		t.Fatalf("ActiveInFlight leaked after WS rejection: %d", diag.ActiveInFlight)
	}

	// 2. Consume 1 of 2 requests with oldSecret.
	req1 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req1.Header.Set("Authorization", "Bearer "+oldSecret)
	dec1 := store.EvaluateRequest(req1)
	if !dec1.Allowed {
		t.Fatalf("oldSecret req1 denied: %+v", dec1)
	}
	dec1.Release()

	// 3. Rotate key in-place: same KeyID, new KeyDigest, old digest revoked.
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-rot",
		Revision:       2,
		GeneratedAtMs:  now.UnixMilli() + 1000,
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{
			{
				KeyID:        "key-canonical-rot",
				KeyDigest:    HashAPIKey(newSecret),
				Lifecycle:    KeyLifecycleActive,
				Traffic:      &KeyTrafficLimits{MaxConcurrent: 1},
				RequestQuota: quotaSpec,
			},
			{
				KeyID:     "key-canonical-rot",
				KeyDigest: HashAPIKey(oldSecret),
				Lifecycle: KeyLifecycleRevoked,
			},
		},
	}); err != nil {
		t.Fatalf("Apply rev 2 failed: %v", err)
	}

	// 4. newSecret gets only the 1 remaining request (count continues at 1 -> 2), then 3rd fails!
	req2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req2.Header.Set("Authorization", "Bearer "+newSecret)
	dec2 := store.EvaluateRequest(req2)
	if !dec2.Allowed {
		t.Fatalf("newSecret req2 denied: %+v", dec2)
	}
	dec2.Release()

	req3 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req3.Header.Set("Authorization", "Bearer "+newSecret)
	dec3 := store.EvaluateRequest(req3)
	if dec3.Allowed || dec3.StatusCode != http.StatusTooManyRequests || dec3.ErrorCode != "quota_exceeded" {
		t.Fatalf("newSecret req3 = %+v, want 429 quota_exceeded (continuity across rotate)", dec3)
	}
}

func TestCG05CrashDurablePersistenceAcrossRestartAndMixedAtomicity(t *testing.T) {
	t.Parallel()

	stateDir := filepath.Join(t.TempDir(), "ingress-state")
	now := time.UnixMilli(1_700_000_000_000)
	secret := "sk-durable"

	makeSnap := func(rev int64, epoch uint64) PolicySnapshot {
		return PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-dur",
			Generation:     "gen-dur",
			Revision:       rev,
			RestoreEpoch:   epoch,
			GeneratedAtMs:  now.UnixMilli(),
			ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
			Keys: []PolicyKeyEntry{{
				KeyID:     "key-dur-1",
				KeyDigest: HashAPIKey(secret),
				Lifecycle: KeyLifecycleActive,
				Traffic:   &KeyTrafficLimits{MaxConcurrent: 2},
				RequestQuota: &KeyRequestQuotaSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 5,
					Rules: []KeyRequestQuotaRule{
						{
							RuleID:      testRuleID1, // crash_durable fixed: 4 per 60s
							Enforcement: QuotaEnforcementHard,
							Durability:  QuotaDurabilityCrashDurable,
							Limit:       4,
							Window:      QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 60_000, AnchorMs: 1_700_000_000_000},
						},
						{
							RuleID:      testRuleID2, // crash_durable rolling: 3 per 10s
							Enforcement: QuotaEnforcementHard,
							Durability:  QuotaDurabilityCrashDurable,
							Limit:       3,
							Window:      QuotaWindowSpec{Kind: QuotaWindowKindRolling, DurationMs: 10_000},
						},
					},
				},
			}},
		}
	}

	// Process 1 boots, creates stateDir with mode 0700, serves 2 requests, then "crashes".
	store1 := NewPolicyStore(nil, WithDurableStateDir(stateDir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
	if runtime.GOOS != "windows" {
		info, err := os.Lstat(stateDir)
		if err != nil {
			t.Fatalf("Lstat stateDir: %v", err)
		}
		if perm := info.Mode().Perm(); perm != 0o700 {
			t.Fatalf("stateDir mode = %#o, want 0700", perm)
		}
	}
	if err := store1.Apply(makeSnap(10, 1)); err != nil {
		t.Fatalf("store1 Apply failed: %v", err)
	}
	if diag := store1.Diagnostics(); !diag.DurableStateConfigured || !diag.DurableStateHealthy || diag.DurableStateError != "" || diag.RestoreEpoch != 1 {
		t.Fatalf("store1 unexpected diagnostics: %+v", diag)
	}

	for i := range 2 {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		req.Header.Set("Authorization", "Bearer "+secret)
		dec := store1.EvaluateRequest(req)
		if !dec.Allowed {
			t.Fatalf("store1 req %d denied: %+v", i+1, dec)
		}
		dec.Release()
		now = now.Add(time.Second)
	}

	// Inspect quota-state.json on disk.
	rawState, err := os.ReadFile(filepath.Join(stateDir, durableQuotaStateFileName))
	if err != nil {
		t.Fatalf("read quota-state.json: %v", err)
	}
	var persisted durableQuotaStateFile
	if err := json.Unmarshal(rawState, &persisted); err != nil {
		t.Fatalf("unmarshal quota-state.json: %v", err)
	}
	if persisted.SchemaVersion != 1 || persisted.InstallationID != "inst-dur" || persisted.Generation != "gen-dur" ||
		persisted.RestoreEpoch != 1 || persisted.LastAppliedRevision != 10 || len(persisted.Entries) != 2 {
		t.Fatalf("unexpected persisted quota-state.json: %+v", persisted)
	}

	// Process 1 exits (releasing its OS lock) and Process 2 starts fresh from stateDir.
	if err := store1.Close(); err != nil {
		t.Fatalf("store1.Close: %v", err)
	}
	store2 := NewPolicyStore(nil, WithDurableStateDir(stateDir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
	t.Cleanup(func() { _ = store2.Close() })
	if err := store2.Apply(makeSnap(10, 1)); err != nil {
		t.Fatalf("store2 Apply failed: %v", err)
	}

	// Request 3 succeeds (rolling=3/3, fixed=3/4).
	req3 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req3.Header.Set("Authorization", "Bearer "+secret)
	dec3 := store2.EvaluateRequest(req3)
	if !dec3.Allowed {
		t.Fatalf("store2 req3 denied: %+v", dec3)
	}
	dec3.Release()

	// Request 4 hits rolling limit 3/3 (must NOT increment fixed rule from 3 to 4!).
	req4 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req4.Header.Set("Authorization", "Bearer "+secret)
	dec4 := store2.EvaluateRequest(req4)
	if dec4.Allowed || dec4.StatusCode != http.StatusTooManyRequests || dec4.RuleID != testRuleID2 || dec4.Durability != QuotaDurabilityCrashDurable {
		t.Fatalf("store2 req4 = %+v, want 429 crash_durable on rule2", dec4)
	}

	// Advance clock by 15s (past 10s rolling window, still within 60s fixed window).
	// Fixed rule should still be at 3/4, so exactly 1 more request succeeds, then fixed blocks at 4/4!
	now = now.Add(15 * time.Second)
	req5 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req5.Header.Set("Authorization", "Bearer "+secret)
	dec5 := store2.EvaluateRequest(req5)
	if !dec5.Allowed {
		t.Fatalf("store2 req5 denied after rolling release: %+v", dec5)
	}
	dec5.Release()

	req6 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req6.Header.Set("Authorization", "Bearer "+secret)
	dec6 := store2.EvaluateRequest(req6)
	if dec6.Allowed || dec6.StatusCode != http.StatusTooManyRequests || dec6.RuleID != testRuleID1 || dec6.Durability != QuotaDurabilityCrashDurable ||
		dec6.QuotaLimit == nil || *dec6.QuotaLimit != 4 || dec6.QuotaUsed == nil || *dec6.QuotaUsed != 4 {
		t.Fatalf("store2 req6 = %+v, want 429 crash_durable on fixed rule1 (4/4)", dec6)
	}
}

func TestCG05FailClosed503WhenDurableStateUnconfiguredCorruptOrSymlink(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_000_000_000)
	secret := "sk-dur-fc"
	makeSnap := func() PolicySnapshot {
		return PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-fc",
			Generation:     "gen-fc",
			Revision:       1,
			GeneratedAtMs:  now.UnixMilli(),
			ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
			Keys: []PolicyKeyEntry{{
				KeyID:     "key-dur-fc",
				KeyDigest: HashAPIKey(secret),
				Lifecycle: KeyLifecycleActive,
				Traffic:   &KeyTrafficLimits{MaxConcurrent: 1},
				RequestQuota: &KeyRequestQuotaSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					Rules: []KeyRequestQuotaRule{
						{
							RuleID:      testRuleID1,
							Enforcement: QuotaEnforcementHard,
							Durability:  QuotaDurabilityRuntimeLocal,
							Limit:       10,
							Window:      QuotaWindowSpec{Kind: QuotaWindowKindRolling, DurationMs: 60_000},
						},
						{
							RuleID:      testRuleID2,
							Enforcement: QuotaEnforcementHard,
							Durability:  QuotaDurabilityCrashDurable,
							Limit:       5,
							Window:      QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 60_000, AnchorMs: 1_700_000_000_000},
						},
					},
				},
			}},
		}
	}

	assertFailClosed503 := func(t *testing.T, store *PolicyStore, wantConfigured bool) {
		t.Helper()
		if err := store.Apply(makeSnap()); err != nil {
			t.Fatalf("Apply failed: %v", err)
		}
		var upstreamHits atomic.Int32
		h, _ := newTestGatewayHandler(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			upstreamHits.Add(1)
			w.WriteHeader(http.StatusOK)
		}), store)

		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-6-astra"}`))
		req.Header.Set("Authorization", "Bearer "+secret)
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503 (body=%s)", rec.Code, rec.Body.String())
		}
		errBody := decodeStage3PolicyError(t, rec.Body)
		if errBody.Error.Code != "durable_quota_state_unavailable" {
			t.Fatalf("error code = %q, want durable_quota_state_unavailable", errBody.Error.Code)
		}
		if upstreamHits.Load() != 0 {
			t.Fatalf("upstream was called %d times, want 0", upstreamHits.Load())
		}
		diag := store.Diagnostics()
		if diag.ActiveInFlight != 0 {
			t.Fatalf("ActiveInFlight leaked: %d", diag.ActiveInFlight)
		}
		if diag.DurableStateConfigured != wantConfigured || diag.DurableStateHealthy {
			t.Fatalf("unexpected durable diagnostics: %+v", diag)
		}
		if wantConfigured && diag.DurableStateError == "" {
			t.Fatalf("expected non-empty durableStateError when configured and unhealthy: %+v", diag)
		}
	}

	t.Run("unconfigured durable state dir", func(t *testing.T) {
		store := NewPolicyStore(nil, WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		assertFailClosed503(t, store, false)
	})

	new0700Dir := func(t *testing.T) string {
		t.Helper()
		d := filepath.Join(t.TempDir(), "ingress-state")
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(d, 0o700); err != nil {
			t.Fatal(err)
		}
		return d
	}

	t.Run("corrupt quota-state.json", func(t *testing.T) {
		dir := new0700Dir(t)
		if err := os.WriteFile(filepath.Join(dir, durableQuotaStateFileName), []byte(`{corrupt json`), 0o600); err != nil {
			t.Fatal(err)
		}
		store := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		t.Cleanup(func() { _ = store.Close() })
		assertFailClosed503(t, store, true)
	})

	t.Run("unknown schemaVersion in quota-state.json", func(t *testing.T) {
		dir := new0700Dir(t)
		if err := os.WriteFile(filepath.Join(dir, durableQuotaStateFileName), []byte(`{"schemaVersion":99,"installationId":"i","restoreEpoch":0,"lastAppliedRevision":1,"updatedAtMs":1,"entries":[]}`), 0o600); err != nil {
			t.Fatal(err)
		}
		store := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		t.Cleanup(func() { _ = store.Close() })
		assertFailClosed503(t, store, true)
	})

	t.Run("state path is regular file instead of directory", func(t *testing.T) {
		filePath := filepath.Join(t.TempDir(), "not-a-dir")
		if err := os.WriteFile(filePath, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		store := NewPolicyStore(nil, WithDurableStateDir(filePath), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		assertFailClosed503(t, store, true)
	})

	if runtime.GOOS != "windows" {
		t.Run("symlink durable state directory", func(t *testing.T) {
			root := t.TempDir()
			realDir := filepath.Join(root, "real")
			if err := os.Mkdir(realDir, 0o700); err != nil {
				t.Fatal(err)
			}
			linkDir := filepath.Join(root, "link")
			if err := os.Symlink(realDir, linkDir); err != nil {
				t.Fatal(err)
			}
			store := NewPolicyStore(nil, WithDurableStateDir(linkDir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
			assertFailClosed503(t, store, true)
		})

		t.Run("symlink quota-state.json at startup", func(t *testing.T) {
			dir := new0700Dir(t)
			target := filepath.Join(t.TempDir(), "target.json")
			if err := os.WriteFile(target, []byte(`{"schemaVersion":1,"installationId":"i","restoreEpoch":0,"lastAppliedRevision":0,"updatedAtMs":0,"entries":[]}`), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, filepath.Join(dir, durableQuotaStateFileName)); err != nil {
				t.Fatal(err)
			}
			store := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
			t.Cleanup(func() { _ = store.Close() })
			assertFailClosed503(t, store, true)
		})

		t.Run("symlink quota-state.json swapped at runtime fails closed without mutating runtime_local", func(t *testing.T) {
			dir := new0700Dir(t)
			store := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
			t.Cleanup(func() { _ = store.Close() })
			if err := store.Apply(makeSnap()); err != nil {
				t.Fatalf("Apply failed: %v", err)
			}
			// Replace quota-state.json with a symlink at runtime.
			statePath := filepath.Join(dir, durableQuotaStateFileName)
			_ = os.Remove(statePath)
			target := filepath.Join(t.TempDir(), "external.json")
			if err := os.WriteFile(target, []byte("untouched"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, statePath); err != nil {
				t.Fatal(err)
			}

			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			req.Header.Set("Authorization", "Bearer "+secret)
			dec := store.EvaluateRequest(req)
			if dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable || dec.ErrorCode != "durable_quota_state_unavailable" {
				t.Fatalf("runtime symlink swap decision = %+v, want 503 durable_quota_state_unavailable", dec)
			}
			// Verify external target was never overwritten.
			gotTarget, _ := os.ReadFile(target)
			if string(gotTarget) != "untouched" {
				t.Fatalf("symlink target was modified: %q", string(gotTarget))
			}
			if diag := store.Diagnostics(); diag.ActiveInFlight != 0 || diag.DurableStateHealthy {
				t.Fatalf("unexpected diagnostics after runtime symlink swap: %+v", diag)
			}
		})
	}
}

func TestCG05ZeroDiskIOForRuntimeLocalOnlyRequests(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "ingress-state")
	now := time.UnixMilli(1_700_000_000_000)
	secret := "sk-local-only"

	store := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-noio",
		Generation:     "gen-noio",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{{
			KeyID:     "key-local-only",
			KeyDigest: HashAPIKey(secret),
			Lifecycle: KeyLifecycleActive,
			RequestQuota: &KeyRequestQuotaSpec{
				PolicyID:       testPolicyID1,
				PolicyRevision: 1,
				Rules: []KeyRequestQuotaRule{{
					RuleID:      testRuleID1,
					Enforcement: QuotaEnforcementHard,
					Durability:  QuotaDurabilityRuntimeLocal,
					Limit:       100,
					Window:      QuotaWindowSpec{Kind: QuotaWindowKindRolling, DurationMs: 60_000},
				}},
			},
		}},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	statePath := filepath.Join(dir, durableQuotaStateFileName)
	before, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("read initial quota-state.json: %v", err)
	}
	beforeInfo, err := os.Stat(statePath)
	if err != nil {
		t.Fatalf("stat initial quota-state.json: %v", err)
	}

	for range 20 {
		now = now.Add(50 * time.Millisecond)
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		req.Header.Set("Authorization", "Bearer "+secret)
		dec := store.EvaluateRequest(req)
		if !dec.Allowed {
			t.Fatalf("runtime_local request denied: %+v", dec)
		}
	}

	after, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("read after quota-state.json: %v", err)
	}
	afterInfo, err := os.Stat(statePath)
	if err != nil {
		t.Fatalf("stat after quota-state.json: %v", err)
	}
	if string(before) != string(after) || !beforeInfo.ModTime().Equal(afterInfo.ModTime()) {
		t.Fatalf("runtime_local requests unexpectedly wrote to quota-state.json")
	}
}

func TestFC02AntiRollbackAndRestoreEpochTransition(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "ingress-state")
	now := time.UnixMilli(1_700_000_000_000)
	secret := "sk-fc02"
	makeSnap := func(rev int64, epoch uint64) PolicySnapshot {
		return PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-fc02",
			Generation:     "gen-fc02",
			Revision:       rev,
			RestoreEpoch:   epoch,
			GeneratedAtMs:  now.UnixMilli(),
			ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
			Keys: []PolicyKeyEntry{{
				KeyID:     "key-fc02",
				KeyDigest: HashAPIKey(secret),
				Lifecycle: KeyLifecycleActive,
				RequestQuota: &KeyRequestQuotaSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					Rules: []KeyRequestQuotaRule{
						{
							RuleID:      testRuleID1,
							Enforcement: QuotaEnforcementHard,
							Durability:  QuotaDurabilityCrashDurable,
							Limit:       2,
							Window:      QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 60_000, AnchorMs: 1_700_000_000_000},
						},
						{
							RuleID:      testRuleID2,
							Enforcement: QuotaEnforcementHard,
							Durability:  QuotaDurabilityRuntimeLocal,
							Limit:       2,
							Window:      QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 60_000, AnchorMs: 1_700_000_000_000},
						},
					},
				},
			}},
		}
	}

	// Process 1 applies epoch=2, rev=10 and exhausts the 2-request quota.
	store1 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
	if err := store1.Apply(makeSnap(10, 2)); err != nil {
		t.Fatalf("store1 Apply failed: %v", err)
	}
	for range 2 {
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req.Header.Set("Authorization", "Bearer "+secret)
		if dec := store1.EvaluateRequest(req); !dec.Allowed {
			t.Fatalf("store1 expected allowed, got %+v", dec)
		}
	}

	// Process 1 exits and Process 2 restarts from the same state directory.
	if err := store1.Close(); err != nil {
		t.Fatalf("store1.Close: %v", err)
	}
	store2 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
	t.Cleanup(func() { _ = store2.Close() })
	// 1. Stale revision within the same restoreEpoch must be rejected and recorded in lastRefreshError.
	if err := store2.Apply(makeSnap(9, 2)); err == nil {
		t.Fatal("expected regressive revision (9 < 10) at same restoreEpoch=2 to be rejected")
	}
	if got := store2.LastRefreshError(); !strings.Contains(got, "regressed") {
		t.Fatalf("LastRefreshError = %q, want rollback error", got)
	}

	// 2. Stale restoreEpoch (even with higher revision 99) must be rejected.
	if err := store2.Apply(makeSnap(99, 1)); err == nil {
		t.Fatal("expected regressive restoreEpoch (1 < 2) to be rejected")
	}
	if got := store2.Diagnostics().LastRefreshError; !strings.Contains(got, "restoreEpoch") {
		t.Fatalf("Diagnostics().LastRefreshError = %q, want restoreEpoch error", got)
	}

	// 3. Matching (epoch=2, rev=10) is accepted, clears lastRefreshError, and retains the exhausted durable count (2/2).
	if err := store2.Apply(makeSnap(10, 2)); err != nil {
		t.Fatalf("valid Apply(rev=10, epoch=2) failed: %v", err)
	}
	if got := store2.LastRefreshError(); got != "" {
		t.Fatalf("expected LastRefreshError cleared after valid Apply, got %q", got)
	}
	reqExhausted := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	reqExhausted.Header.Set("Authorization", "Bearer "+secret)
	if dec := store2.EvaluateRequest(reqExhausted); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected durable quota still exhausted after restart, got %+v", dec)
	}

	// 4. Explicit restore transition (restoreEpoch=3 > 2, revision=1 < 10) is accepted,
	// resets both durable & runtime_local old-epoch counters, and persists the new epoch!
	if err := store2.Apply(makeSnap(1, 3)); err != nil {
		t.Fatalf("explicit restoreEpoch transition Apply(rev=1, epoch=3) failed: %v", err)
	}
	if diag := store2.Diagnostics(); diag.RestoreEpoch != 3 || diag.AppliedRevision != 1 || diag.LastRefreshError != "" {
		t.Fatalf("unexpected diagnostics after restoreEpoch transition: %+v", diag)
	}

	// Quota is freshly reset in epoch=3: 2 requests now succeed!
	for i := range 2 {
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req.Header.Set("Authorization", "Bearer "+secret)
		if dec := store2.EvaluateRequest(req); !dec.Allowed {
			t.Fatalf("epoch=3 req %d denied: %+v", i+1, dec)
		}
	}

	// Process 2 exits and Process 3 restarts and must refuse epoch=2 now that epoch=3 is persisted on disk.
	if err := store2.Close(); err != nil {
		t.Fatalf("store2.Close: %v", err)
	}
	store3 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
	t.Cleanup(func() { _ = store3.Close() })
	if err := store3.Apply(makeSnap(100, 2)); err == nil {
		t.Fatal("expected epoch=2 rejected after restart when epoch=3 persisted")
	}
}

func TestRequestQuotaConcurrentRaceSafetyRuntimeAndDurable(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "ingress-state")
	now := time.UnixMilli(1_700_000_000_000)
	localSecret := "sk-race-local"
	durableSecret := "sk-race-durable"

	store := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-race",
		Generation:     "gen-race",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{
			{
				KeyID:     "key-race-local",
				KeyDigest: HashAPIKey(localSecret),
				Lifecycle: KeyLifecycleActive,
				Traffic:   &KeyTrafficLimits{MaxConcurrent: 100},
				RequestQuota: &KeyRequestQuotaSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					Rules: []KeyRequestQuotaRule{{
						RuleID:      testRuleID1,
						Enforcement: QuotaEnforcementHard,
						Durability:  QuotaDurabilityRuntimeLocal,
						Limit:       25,
						Window:      QuotaWindowSpec{Kind: QuotaWindowKindRolling, DurationMs: 60_000},
					}},
				},
			},
			{
				KeyID:     "key-race-durable",
				KeyDigest: HashAPIKey(durableSecret),
				Lifecycle: KeyLifecycleActive,
				Traffic:   &KeyTrafficLimits{MaxConcurrent: 100},
				RequestQuota: &KeyRequestQuotaSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					Rules: []KeyRequestQuotaRule{{
						RuleID:      testRuleID2,
						Enforcement: QuotaEnforcementHard,
						Durability:  QuotaDurabilityCrashDurable,
						Limit:       8,
						Window:      QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 60_000, AnchorMs: 1_700_000_000_000},
					}},
				},
			},
		},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	runBurst := func(secret string, workers, wantAllowed int) {
		var allowed, denied atomic.Int32
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := range workers {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-start
				req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
				req.Header.Set("Authorization", "Bearer "+secret)
				req.Header.Set("X-Req-Idx", strconv.Itoa(idx))
				dec := store.EvaluateRequest(req)
				if dec.Allowed {
					allowed.Add(1)
					if dec.Release != nil {
						dec.Release()
					}
				} else {
					if dec.StatusCode != http.StatusTooManyRequests || dec.ErrorCode != "quota_exceeded" {
						t.Errorf("unexpected denial: %+v", dec)
					}
					denied.Add(1)
				}
			}(i)
		}
		close(start)
		wg.Wait()
		if int(allowed.Load()) != wantAllowed || int(denied.Load()) != workers-wantAllowed {
			t.Fatalf("secret=%s allowed=%d denied=%d, want allowed=%d denied=%d", secret, allowed.Load(), denied.Load(), wantAllowed, workers-wantAllowed)
		}
	}

	runBurst(localSecret, 64, 25)
	runBurst(durableSecret, 20, 8)
	if diag := store.Diagnostics(); diag.ActiveInFlight != 0 || !diag.DurableStateHealthy {
		t.Fatalf("post-race diagnostics = %+v", diag)
	}
}

func TestCG05PrunesExpiredEntriesOnPersistAndLoad(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "ingress-state")
	now := time.UnixMilli(1_700_000_000_000)
	secret := "sk-prune"

	store := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
	snap := PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-prune",
		Generation:     "gen-prune",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{{
			KeyID:     "key-prune",
			KeyDigest: HashAPIKey(secret),
			Lifecycle: KeyLifecycleActive,
			RequestQuota: &KeyRequestQuotaSpec{
				PolicyID:       testPolicyID1,
				PolicyRevision: 1,
				Rules: []KeyRequestQuotaRule{{
					RuleID:      testRuleID1,
					Enforcement: QuotaEnforcementHard,
					Durability:  QuotaDurabilityCrashDurable,
					Limit:       2,
					Window:      QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 10_000, AnchorMs: 1_700_000_000_000},
				}},
			},
		}},
	}
	if err := store.Apply(snap); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	req.Header.Set("Authorization", "Bearer "+secret)
	if dec := store.EvaluateRequest(req); !dec.Allowed {
		t.Fatalf("initial req denied: %+v", dec)
	}

	// Advance past window end and restart: expired entry must be pruned on load.
	now = now.Add(20 * time.Second)
	if err := store.Close(); err != nil {
		t.Fatalf("store.Close: %v", err)
	}
	store2 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
	t.Cleanup(func() { _ = store2.Close() })
	snap.Revision = 2
	snap.GeneratedAtMs = now.UnixMilli()
	snap.ExpiresAtMs = now.Add(5 * time.Minute).UnixMilli()
	if err := store2.Apply(snap); err != nil {
		t.Fatalf("store2 Apply failed: %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(dir, durableQuotaStateFileName))
	if err != nil {
		t.Fatalf("read pruned quota-state.json: %v", err)
	}
	var file durableQuotaStateFile
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatalf("unmarshal pruned quota-state.json: %v", err)
	}
	if len(file.Entries) != 0 {
		t.Fatalf("expected expired entry pruned from quota-state.json, got %+v", file.Entries)
	}
}

func TestRequestQuotaUnknownLengthTier1PreCheckConsumesZeroQuotaOn413(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_000_500_000)
	secret := "sk-tier1-quota"

	var upstreamHits atomic.Int64
	gatewayFn := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	})
	store := NewPolicyStore(nil, WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-tier1-q",
		Revision:       1,
		RestoreEpoch:   1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{{
			KeyID:     "key-tier1-q",
			KeyDigest: HashAPIKey(secret),
			Lifecycle: KeyLifecycleActive,
			Traffic: &KeyTrafficLimits{
				PolicyID:            testPolicyID1,
				PolicyRevision:      1,
				MaxRequestBodyBytes: 64, // Tier 1 (<= 4 MiB)
				BodySizeRuleID:      "body-rule-64",
			},
			RequestQuota: &KeyRequestQuotaSpec{
				PolicyID:       testPolicyID1,
				PolicyRevision: 1,
				Rules: []KeyRequestQuotaRule{{
					RuleID:      testRuleID1,
					Enforcement: QuotaEnforcementHard,
					Durability:  QuotaDurabilityRuntimeLocal,
					Limit:       1,
					Window:      QuotaWindowSpec{Kind: QuotaWindowKindRolling, DurationMs: 60_000},
				}},
			},
		}},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	h, _ := newTestGatewayHandler(t, gatewayFn, store)

	// 1. Oversized unknown-length (ContentLength = -1) Tier 1 body must fail with 413,
	// set Connection: close, release concurrency lease, and consume ZERO quota.
	reqOver := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", io.NopCloser(strings.NewReader(strings.Repeat("x", 128))))
	reqOver.ContentLength = -1
	reqOver.Header.Set("Authorization", "Bearer "+secret)
	recOver := httptest.NewRecorder()
	h.ServeHTTP(recOver, reqOver)
	if recOver.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized Tier 1 chunked status = %d, want 413 (%s)", recOver.Code, recOver.Body.String())
	}
	if recOver.Header().Get("Connection") != "close" {
		t.Fatalf("oversized Tier 1 chunked Connection = %q, want close", recOver.Header().Get("Connection"))
	}
	if diag := store.Diagnostics(); diag.ActiveInFlight != 0 || diag.RejectedQuota != 0 || diag.RejectedBodyTooLarge != 1 {
		t.Fatalf("unexpected diagnostics after Tier 1 413: %+v", diag)
	}

	// 2. Subsequent valid unknown-length Tier 1 request succeeds (consuming 1/1 quota).
	reqOK := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", io.NopCloser(strings.NewReader(`{"model":"gpt-6-astra"}`)))
	reqOK.ContentLength = -1
	reqOK.Header.Set("Authorization", "Bearer "+secret)
	recOK := httptest.NewRecorder()
	h.ServeHTTP(recOK, reqOK)
	if recOK.Code != http.StatusOK {
		t.Fatalf("valid Tier 1 chunked status = %d, want 200 (%s)", recOK.Code, recOK.Body.String())
	}

	// 3. Next valid request hits 429 quota_exceeded.
	reqLimit := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", io.NopCloser(strings.NewReader(`{"model":"gpt-6-astra"}`)))
	reqLimit.ContentLength = -1
	reqLimit.Header.Set("Authorization", "Bearer "+secret)
	recLimit := httptest.NewRecorder()
	h.ServeHTTP(recLimit, reqLimit)
	if recLimit.Code != http.StatusTooManyRequests {
		t.Fatalf("post-quota status = %d, want 429 (%s)", recLimit.Code, recLimit.Body.String())
	}
	if upstreamHits.Load() != 1 {
		t.Fatalf("upstreamHits = %d, want 1", upstreamHits.Load())
	}
}

func TestRequestQuotaPolicyScopedCountersAcrossRebindAndRestart(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "ingress-state")
	now := time.UnixMilli(1_700_000_600_000)
	secret := "sk-policy-scoped"

	// Policy A and Policy B intentionally share the exact same ruleIDs!
	makeSnap := func(rev int64, policyID string) PolicySnapshot {
		return PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-pol-scope",
			Generation:     "gen-pol-scope",
			Revision:       rev,
			RestoreEpoch:   1,
			GeneratedAtMs:  now.UnixMilli(),
			ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
			Keys: []PolicyKeyEntry{{
				KeyID:     "key-pol-scope",
				KeyDigest: HashAPIKey(secret),
				Lifecycle: KeyLifecycleActive,
				RequestQuota: &KeyRequestQuotaSpec{
					PolicyID:       policyID,
					PolicyRevision: 1,
					Rules: []KeyRequestQuotaRule{
						{
							RuleID:      testRuleID1, // identical ruleID in Policy A and Policy B
							Enforcement: QuotaEnforcementHard,
							Durability:  QuotaDurabilityRuntimeLocal,
							Limit:       1,
							Window:      QuotaWindowSpec{Kind: QuotaWindowKindRolling, DurationMs: 60_000},
						},
						{
							RuleID:      testRuleID2, // identical ruleID in Policy A and Policy B
							Enforcement: QuotaEnforcementHard,
							Durability:  QuotaDurabilityCrashDurable,
							Limit:       1,
							Window:      QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 60_000, AnchorMs: 1_700_000_600_000},
						},
					},
				},
			}},
		}
	}

	eval := func(s *PolicyStore) PolicyDecision {
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req.Header.Set("Authorization", "Bearer "+secret)
		dec := s.EvaluateRequest(req)
		if dec.Release != nil {
			dec.Release()
		}
		return dec
	}

	store1 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
	if err := store1.Apply(makeSnap(1, testPolicyID1)); err != nil {
		t.Fatalf("Apply Policy A: %v", err)
	}
	if dec := eval(store1); !dec.Allowed {
		t.Fatalf("Policy A req 1 denied: %+v", dec)
	}
	if dec := eval(store1); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("Policy A req 2 = %+v, want 429", dec)
	}

	// Rebind key to Policy B with identical ruleIDs: must start fresh at 0/1 instead of inheriting Policy A's 1/1!
	if err := store1.Apply(makeSnap(2, testPolicyID2)); err != nil {
		t.Fatalf("Apply Policy B: %v", err)
	}
	if dec := eval(store1); !dec.Allowed {
		t.Fatalf("Policy B req 1 denied (inherited Policy A counter!): %+v", dec)
	}
	if dec := eval(store1); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("Policy B req 2 = %+v, want 429", dec)
	}

	// Verify quota-state.json persists distinct (keyId, policyId, ruleId) records.
	rawState, err := os.ReadFile(filepath.Join(dir, durableQuotaStateFileName))
	if err != nil {
		t.Fatalf("read quota-state.json: %v", err)
	}
	var persisted durableQuotaStateFile
	if err := json.Unmarshal(rawState, &persisted); err != nil {
		t.Fatalf("unmarshal quota-state.json: %v", err)
	}
	if len(persisted.Entries) != 2 ||
		persisted.Entries[0].PolicyID != testPolicyID1 ||
		persisted.Entries[1].PolicyID != testPolicyID2 {
		t.Fatalf("persisted entries = %+v, want 2 policy-scoped records", persisted.Entries)
	}

	// Restart process: both Policy B (current) and Policy A (if rebound back) retain their independent durable usage!
	if err := store1.Close(); err != nil {
		t.Fatalf("store1.Close: %v", err)
	}
	store2 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
	t.Cleanup(func() { _ = store2.Close() })

	if err := store2.Apply(makeSnap(2, testPolicyID2)); err != nil {
		t.Fatalf("store2 Apply Policy B: %v", err)
	}
	if dec := eval(store2); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests || dec.RuleID != testRuleID2 {
		t.Fatalf("store2 Policy B after restart = %+v, want 429 on durable rule", dec)
	}
	if err := store2.Apply(makeSnap(3, testPolicyID1)); err != nil {
		t.Fatalf("store2 rebind back to Policy A: %v", err)
	}
	if dec := eval(store2); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests || dec.RuleID != testRuleID2 {
		t.Fatalf("store2 Policy A after rebind = %+v, want 429 on durable rule", dec)
	}

	// Decoding quota-state.json with missing policyId must fail validation.
	if _, err := decodeDurableQuotaStateFile([]byte(`{"schemaVersion":1,"installationId":"inst","restoreEpoch":1,"lastAppliedRevision":1,"updatedAtMs":1,"entries":[{"keyId":"k1","ruleId":"11111111111111111111111111111111","kind":"fixed","windowStartMs":1,"windowEndMs":2,"count":1}]}`)); err == nil {
		t.Fatal("expected decodeDurableQuotaStateFile to reject missing policyId")
	}
}

func TestFC02LiveRollbackLatchFailsClosedAndRecoversOnValidSnapshot(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "ingress-state")
	now := time.UnixMilli(1_700_000_700_000)
	durableSecret := "sk-fc02-live"

	makeSnap := func(rev int64, epoch uint64) PolicySnapshot {
		return PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-fc02-live",
			Generation:     "gen-fc02-live",
			Revision:       rev,
			RestoreEpoch:   epoch,
			GeneratedAtMs:  now.UnixMilli(),
			ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
			Keys: []PolicyKeyEntry{{
				KeyID:     "key-fc02-live",
				KeyDigest: HashAPIKey(durableSecret),
				Lifecycle: KeyLifecycleActive,
				RequestQuota: &KeyRequestQuotaSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					Rules: []KeyRequestQuotaRule{{
						RuleID:      testRuleID1,
						Enforcement: QuotaEnforcementHard,
						Durability:  QuotaDurabilityCrashDurable,
						Limit:       10,
						Window:      QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 60_000, AnchorMs: 1_700_000_700_000},
					}},
				},
			}},
		}
	}

	var fetchFn atomic.Value
	store := NewPolicyStore(
		func(ctx context.Context) (PolicySnapshot, error) {
			fn := fetchFn.Load().(func() (PolicySnapshot, error))
			return fn()
		},
		WithDurableStateDir(dir),
		WithPolicyClock(func() time.Time { return now }),
		WithPolicyFailClosedOnUnknown(true),
	)
	t.Cleanup(func() { _ = store.Close() })

	eval := func() PolicyDecision {
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req.Header.Set("Authorization", "Bearer "+durableSecret)
		dec := store.EvaluateRequest(req)
		if dec.Release != nil {
			dec.Release()
		}
		return dec
	}

	// 1. Live unexpired snapshot (epoch=2, rev=10) serves durable key normally.
	if err := store.Apply(makeSnap(10, 2)); err != nil {
		t.Fatalf("Apply(10, 2): %v", err)
	}
	if dec := eval(); !dec.Allowed {
		t.Fatalf("initial durable request denied: %+v", dec)
	}

	// 2. Ordinary transient network error does NOT latch rollbackFault while snapshot is unexpired.
	fetchFn.Store(func() (PolicySnapshot, error) {
		return PolicySnapshot{}, errors.New("temporary connection timeout")
	})
	if err := store.Refresh(context.Background()); err == nil {
		t.Fatal("expected Refresh network error")
	}
	if diag := store.Diagnostics(); !diag.DurableStateHealthy || diag.SnapshotExpired {
		t.Fatalf("transient network error should not mark DurableStateHealthy=false: %+v", diag)
	}
	if dec := eval(); !dec.Allowed {
		t.Fatalf("durable request after transient network error should succeed under unexpired snapshot: %+v", dec)
	}

	// 3. Regressed revision (epoch=2, rev=9 < 10) is rejected AND latches rollbackFault immediately!
	if err := store.Apply(makeSnap(9, 2)); err == nil {
		t.Fatal("expected Apply(9, 2) rollback to fail")
	}
	diagLatched := store.Diagnostics()
	if diagLatched.DurableStateHealthy || !strings.Contains(diagLatched.DurableStateError, "older than current") || diagLatched.SnapshotExpired {
		t.Fatalf("expected rollbackFault latched in diagnostics while snapshot unexpired, got %+v", diagLatched)
	}
	if dec := eval(); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable || dec.ErrorCode != "durable_quota_state_unavailable" {
		t.Fatalf("expected immediate 503 durable_quota_state_unavailable while rollbackFault latched, got %+v", dec)
	}

	// Subsequent transient network failure must NOT clear rollbackFault.
	_ = store.Refresh(context.Background())
	if dec := eval(); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected rollbackFault to remain latched across transient Refresh error, got %+v", dec)
	}

	// 4. Valid non-regressed snapshot (same epoch=2, rev=10 >= 10) clears rollbackFault and recovers to 200.
	if err := store.Apply(makeSnap(10, 2)); err != nil {
		t.Fatalf("recovery Apply(10, 2) failed: %v", err)
	}
	if diag := store.Diagnostics(); !diag.DurableStateHealthy || diag.DurableStateError != "" {
		t.Fatalf("expected DurableStateHealthy restored after valid Apply(10, 2), got %+v", diag)
	}
	if dec := eval(); !dec.Allowed {
		t.Fatalf("expected 200 recovery after valid Apply(10, 2), got %+v", dec)
	}

	// 5. Regressed restoreEpoch (epoch=1 < 2) also latches rollbackFault, and higher restoreEpoch (epoch=3) recovers.
	if err := store.Apply(makeSnap(99, 1)); err == nil {
		t.Fatal("expected Apply(99, 1) epoch rollback to fail")
	}
	if dec := eval(); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected immediate 503 on epoch rollback latch, got %+v", dec)
	}
	if err := store.Apply(makeSnap(1, 3)); err != nil {
		t.Fatalf("higher-epoch recovery Apply(1, 3) failed: %v", err)
	}
	if diag := store.Diagnostics(); !diag.DurableStateHealthy || diag.DurableStateError != "" || diag.RestoreEpoch != 3 {
		t.Fatalf("expected clean diagnostics at epoch=3, got %+v", diag)
	}
	if dec := eval(); !dec.Allowed {
		t.Fatalf("expected 200 recovery at epoch=3, got %+v", dec)
	}
}

func TestLinearizableEpochTransitionInterleaving(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_000_800_000)
	secret := "sk-linear-epoch"

	makeSnap := func(rev int64, epoch uint64) PolicySnapshot {
		return PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-linear",
			Generation:     "gen-linear",
			Revision:       rev,
			RestoreEpoch:   epoch,
			GeneratedAtMs:  now.UnixMilli(),
			ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
			Keys: []PolicyKeyEntry{{
				KeyID:     "key-linear",
				KeyDigest: HashAPIKey(secret),
				Lifecycle: KeyLifecycleActive,
				Traffic:   &KeyTrafficLimits{MaxConcurrent: 16},
				RequestQuota: &KeyRequestQuotaSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					Rules: []KeyRequestQuotaRule{
						{
							RuleID:      testRuleID1,
							Enforcement: QuotaEnforcementHard,
							Durability:  QuotaDurabilityRuntimeLocal,
							Limit:       1,
							Window:      QuotaWindowSpec{Kind: QuotaWindowKindRolling, DurationMs: 60_000},
						},
						{
							RuleID:      testRuleID2,
							Enforcement: QuotaEnforcementHard,
							Durability:  QuotaDurabilityCrashDurable,
							Limit:       1,
							Window:      QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 60_000, AnchorMs: 1_700_000_800_000},
						},
					},
				},
			}},
		}
	}

	t.Run("old-epoch request paused before RLock cannot charge new-epoch ledger", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "ingress-state")
		store := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		t.Cleanup(func() { _ = store.Close() })

		if err := store.Apply(makeSnap(5, 1)); err != nil {
			t.Fatalf("Apply epoch 1: %v", err)
		}

		enteredHook := make(chan struct{})
		releaseHook := make(chan struct{})
		var hookOnce sync.Once
		store.testBeforeQuotaLock = func() {
			hookOnce.Do(func() {
				close(enteredHook)
				<-releaseHook
			})
		}

		var r1Dec PolicyDecision
		r1Done := make(chan struct{})
		go func() {
			defer close(r1Done)
			req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			req.Header.Set("Authorization", "Bearer "+secret)
			r1Dec = store.EvaluateRequest(req)
			if r1Dec.Release != nil {
				r1Dec.Release()
			}
		}()

		<-enteredHook
		// Transition store from epoch 1 to epoch 2 while R1 is paused holding compiled(epoch=1).
		if err := store.Apply(makeSnap(1, 2)); err != nil {
			t.Fatalf("Apply epoch 2: %v", err)
		}
		store.testBeforeQuotaLock = nil
		close(releaseHook)
		<-r1Done

		if r1Dec.Allowed || r1Dec.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("stale-epoch R1 decision = %+v, want 503 rejection without charging epoch 2", r1Dec)
		}
		if diag := store.Diagnostics(); diag.ActiveInFlight != 0 {
			t.Fatalf("ActiveInFlight leaked after stale-epoch rejection: %d", diag.ActiveInFlight)
		}

		// Epoch 2 has limit=1: R2 MUST succeed (proving R1 charged 0 to epoch 2), and R3 MUST hit 429!
		req2 := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req2.Header.Set("Authorization", "Bearer "+secret)
		dec2 := store.EvaluateRequest(req2)
		if !dec2.Allowed {
			t.Fatalf("new-epoch R2 denied: %+v", dec2)
		}
		dec2.Release()

		req3 := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req3.Header.Set("Authorization", "Bearer "+secret)
		dec3 := store.EvaluateRequest(req3)
		if dec3.Allowed || dec3.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("new-epoch R3 = %+v, want 429 quota_exceeded", dec3)
		}
	})

	t.Run("old-epoch request inside RLock linearizes before epoch reset and new-epoch admission is never lost", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "ingress-state")
		store := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		t.Cleanup(func() { _ = store.Close() })

		if err := store.Apply(makeSnap(5, 1)); err != nil {
			t.Fatalf("Apply epoch 1: %v", err)
		}

		insideRLock := make(chan struct{})
		releaseRLock := make(chan struct{})
		var hookOnce sync.Once
		store.testInsideQuotaRLock = func() {
			hookOnce.Do(func() {
				close(insideRLock)
				<-releaseRLock
			})
		}

		var r1Dec PolicyDecision
		r1Done := make(chan struct{})
		go func() {
			defer close(r1Done)
			req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			req.Header.Set("Authorization", "Bearer "+secret)
			r1Dec = store.EvaluateRequest(req)
			if r1Dec.Release != nil {
				r1Dec.Release()
			}
		}()

		<-insideRLock
		applyDone := make(chan error, 1)
		go func() {
			applyDone <- store.Apply(makeSnap(1, 2))
		}()

		// Apply(epoch=2) must wait for R1's RLock to complete before publishing epoch=2.
		select {
		case err := <-applyDone:
			t.Fatalf("Apply(epoch=2) completed while R1 still held quotaTransitionMu.RLock (err=%v)", err)
		case <-time.After(30 * time.Millisecond):
		}

		close(releaseRLock)
		<-r1Done
		if !r1Dec.Allowed {
			t.Fatalf("R1 inside epoch 1 RLock should succeed in epoch 1, got %+v", r1Dec)
		}
		if err := <-applyDone; err != nil {
			t.Fatalf("Apply(epoch=2) failed: %v", err)
		}

		// Epoch 2 was cleanly reset after R1 committed to epoch 1: R2 succeeds (1/1) and R3 hits 429 (never wiped by trailing resetAll).
		req2 := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req2.Header.Set("Authorization", "Bearer "+secret)
		dec2 := store.EvaluateRequest(req2)
		if !dec2.Allowed {
			t.Fatalf("epoch 2 R2 denied: %+v", dec2)
		}
		dec2.Release()

		req3 := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req3.Header.Set("Authorization", "Bearer "+secret)
		dec3 := store.EvaluateRequest(req3)
		if dec3.Allowed || dec3.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("epoch 2 R3 = %+v, want 429 quota_exceeded", dec3)
		}
	})
}

func TestDurableStateSingleWriterLockPermissionsBudgetCapAndPolicyMeta(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_000_900_000)
	secret := "sk-durable-hardening"

	makeSnap := func(rev int64, epoch uint64, kind string, limit int64) PolicySnapshot {
		win := QuotaWindowSpec{Kind: QuotaWindowKindRolling, DurationMs: 60_000}
		if kind == QuotaWindowKindFixed {
			win = QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 60_000, AnchorMs: 1_700_000_900_000}
		}
		return PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-hardening",
			Generation:     "gen-hardening",
			Revision:       rev,
			RestoreEpoch:   epoch,
			GeneratedAtMs:  now.UnixMilli(),
			ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
			Keys: []PolicyKeyEntry{{
				KeyID:     "key-hardening",
				KeyDigest: HashAPIKey(secret),
				Lifecycle: KeyLifecycleActive,
				RequestQuota: &KeyRequestQuotaSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					Rules: []KeyRequestQuotaRule{{
						RuleID:      testRuleID1,
						Enforcement: QuotaEnforcementHard,
						Durability:  QuotaDurabilityCrashDurable,
						Limit:       limit,
						Window:      win,
					}},
				},
			}},
		}
	}

	t.Run("MaxHardRollingRequestLimit enforced at 10000 while fixed hard quotas remain uncapped", func(t *testing.T) {
		store := NewPolicyStore(nil, WithPolicyClock(func() time.Time { return now }))
		if err := store.Apply(makeSnap(1, 1, QuotaWindowKindRolling, MaxHardRollingRequestLimit)); err != nil {
			t.Fatalf("rolling hard limit=%d should succeed: %v", MaxHardRollingRequestLimit, err)
		}
		if err := store.Apply(makeSnap(2, 1, QuotaWindowKindRolling, MaxHardRollingRequestLimit+1)); err == nil || !strings.Contains(err.Error(), "rolling hard limit") {
			t.Fatalf("rolling hard limit=%d err=%v, want rejection", MaxHardRollingRequestLimit+1, err)
		}
		if err := store.Apply(makeSnap(3, 1, QuotaWindowKindFixed, 1_000_000)); err != nil {
			t.Fatalf("fixed hard limit=1000000 should remain uncapped: %v", err)
		}
	})

	t.Run("OS single-writer lock prevents concurrent owners and releases on Close", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "ingress-state")
		store1 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		defer func() { _ = store1.Close() }()

		if err := store1.Apply(makeSnap(1, 1, QuotaWindowKindFixed, 2)); err != nil {
			t.Fatalf("store1 Apply: %v", err)
		}
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req.Header.Set("Authorization", "Bearer "+secret)
		if dec := store1.EvaluateRequest(req); !dec.Allowed {
			t.Fatalf("store1 req 1 denied: %+v", dec)
		}

		// Concurrent store2 on the same directory must fail closed immediately without disturbing store1.
		store2 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		defer func() { _ = store2.Close() }()
		if diag2 := store2.Diagnostics(); diag2.DurableStateHealthy || !strings.Contains(diag2.DurableStateError, "lock") {
			t.Fatalf("expected store2 lock failure in diagnostics, got %+v", diag2)
		}
		if err := store2.Apply(makeSnap(1, 1, QuotaWindowKindFixed, 2)); err != nil {
			t.Fatalf("store2 Apply: %v", err)
		}
		if dec2 := store2.EvaluateRequest(req); dec2.Allowed || dec2.StatusCode != http.StatusServiceUnavailable || dec2.ErrorCode != "durable_quota_state_unavailable" {
			t.Fatalf("store2 expected 503 durable_quota_state_unavailable, got %+v", dec2)
		}

		// store1 remains healthy and reaches 2/2.
		if dec1 := store1.EvaluateRequest(req); !dec1.Allowed {
			t.Fatalf("store1 req 2 denied: %+v", dec1)
		}

		// Closing store1 releases the OS lock; store3 now acquires it and loads 2/2 durable count.
		if err := store1.Close(); err != nil {
			t.Fatalf("store1.Close: %v", err)
		}
		store3 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		t.Cleanup(func() { _ = store3.Close() })
		if diag3 := store3.Diagnostics(); !diag3.DurableStateHealthy {
			t.Fatalf("expected store3 healthy after store1.Close, got %+v", diag3)
		}
		if err := store3.Apply(makeSnap(1, 1, QuotaWindowKindFixed, 2)); err != nil {
			t.Fatalf("store3 Apply: %v", err)
		}
		if dec3 := store3.EvaluateRequest(req); dec3.Allowed || dec3.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("store3 expected 429 from persisted 2/2 counter, got %+v", dec3)
		}
	})

	if runtime.GOOS != "windows" {
		t.Run("group-accessible pre-existing directory rejected on Unix", func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "group-open")
			if err := os.Mkdir(dir, 0o750); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(dir, 0o750); err != nil {
				t.Fatal(err)
			}
			store := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
			t.Cleanup(func() { _ = store.Close() })
			if diag := store.Diagnostics(); diag.DurableStateHealthy || !strings.Contains(diag.DurableStateError, "permissions") {
				t.Fatalf("expected Unix group-permission failure in diagnostics, got %+v", diag)
			}
			if err := store.Apply(makeSnap(1, 1, QuotaWindowKindFixed, 5)); err != nil {
				t.Fatalf("Apply: %v", err)
			}
			req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			req.Header.Set("Authorization", "Bearer "+secret)
			if dec := store.EvaluateRequest(req); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable {
				t.Fatalf("expected 503 for group-accessible dir, got %+v", dec)
			}
		})
	}

	t.Run("write-side 16 MiB budget cap refuses >16 MiB without touching existing quota-state.json", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "ingress-state")
		store := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		t.Cleanup(func() { _ = store.Close() })

		if err := store.Apply(makeSnap(1, 1, QuotaWindowKindFixed, 10)); err != nil {
			t.Fatalf("Apply: %v", err)
		}
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req.Header.Set("Authorization", "Bearer "+secret)
		if dec := store.EvaluateRequest(req); !dec.Allowed {
			t.Fatalf("initial req denied: %+v", dec)
		}

		statePath := filepath.Join(dir, durableQuotaStateFileName)
		beforeBytes, err := os.ReadFile(statePath)
		if err != nil {
			t.Fatalf("read initial quota-state.json: %v", err)
		}

		// Populate active durable rolling entries whose JSON encoding exceeds 16 MiB.
		ts := make([]int64, MaxHardRollingRequestLimit)
		for i := range ts {
			ts[i] = now.UnixMilli()
		}
		store.durableState.mu.Lock()
		for i := range 160 {
			ck := quotaCounterKey{
				keyID:    fmt.Sprintf("synthetic-key-%04d", i),
				policyID: testPolicyID1,
				ruleID:   testRuleID2,
			}
			store.durableState.entries[ck] = &durableQuotaCounter{
				kind:       QuotaWindowKindRolling,
				durationMs: 60_000,
				timestamps: ts,
			}
		}
		store.durableState.mu.Unlock()

		dec := store.EvaluateRequest(req)
		if dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable || dec.ErrorCode != "durable_quota_state_unavailable" {
			t.Fatalf("expected 503 when encoded state exceeds 16 MiB, got %+v", dec)
		}
		if diag := store.Diagnostics(); diag.DurableStateHealthy || !strings.Contains(diag.DurableStateError, "exceeds maximum") {
			t.Fatalf("expected size cap error in diagnostics, got %+v", diag)
		}

		// Existing quota-state.json on disk must be byte-for-byte untouched and no temp files created.
		afterBytes, err := os.ReadFile(statePath)
		if err != nil {
			t.Fatalf("read quota-state.json after capped write: %v", err)
		}
		if !bytes.Equal(beforeBytes, afterBytes) {
			t.Fatal("existing quota-state.json was modified when write exceeded 16 MiB cap")
		}
		dirEntries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("ReadDir: %v", err)
		}
		for _, de := range dirEntries {
			if strings.Contains(de.Name(), ".tmp.") {
				t.Fatalf("unexpected temp file %q created when write exceeded 16 MiB cap", de.Name())
			}
		}
	})

	t.Run("corrupt quota-state.json at startup still enforces policy-meta.json FC-02 anti-rollback", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "ingress-state")
		store1 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		if err := store1.Apply(makeSnap(10, 2, QuotaWindowKindFixed, 5)); err != nil {
			t.Fatalf("store1 Apply(10, 2): %v", err)
		}
		if err := store1.Close(); err != nil {
			t.Fatalf("store1.Close: %v", err)
		}

		// Verify policy-meta.json exists independently, then corrupt quota-state.json.
		metaBytes, err := os.ReadFile(filepath.Join(dir, durablePolicyMetaFileName))
		if err != nil {
			t.Fatalf("read policy-meta.json: %v", err)
		}
		var meta durablePolicyMetaFile
		if err := json.Unmarshal(metaBytes, &meta); err != nil {
			t.Fatalf("unmarshal policy-meta.json: %v", err)
		}
		if meta.RestoreEpoch != 2 || meta.LastAppliedRevision != 10 || meta.InstallationID != "inst-hardening" {
			t.Fatalf("unexpected policy-meta.json: %+v", meta)
		}
		if err := os.WriteFile(filepath.Join(dir, durableQuotaStateFileName), []byte("{corrupt-state"), 0o600); err != nil {
			t.Fatal(err)
		}

		// Restart Process 2 with corrupt quota-state.json and intact policy-meta.json.
		store2 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		t.Cleanup(func() { _ = store2.Close() })
		if diag := store2.Diagnostics(); diag.DurableStateHealthy {
			t.Fatalf("expected DurableStateHealthy=false with corrupt quota-state.json, got %+v", diag)
		}

		// Regressed revision (9 < 10 at epoch=2) and regressed restoreEpoch (1 < 2) MUST still be rejected via policy-meta.json!
		if err := store2.Apply(makeSnap(9, 2, QuotaWindowKindFixed, 5)); err == nil || !strings.Contains(err.Error(), "regressed") {
			t.Fatalf("Apply(9, 2) err = %v, want FC-02 revision regression rejection from policy-meta.json", err)
		}
		if err := store2.Apply(makeSnap(99, 1, QuotaWindowKindFixed, 5)); err == nil || !strings.Contains(err.Error(), "restoreEpoch") {
			t.Fatalf("Apply(99, 1) err = %v, want FC-02 restoreEpoch regression rejection from policy-meta.json", err)
		}

		// Non-regressed snapshot (10, 2) applies for non-durable metadata while durable key remains fail-closed 503.
		if err := store2.Apply(makeSnap(10, 2, QuotaWindowKindFixed, 5)); err != nil {
			t.Fatalf("non-regressed Apply(10, 2) failed: %v", err)
		}
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req.Header.Set("Authorization", "Bearer "+secret)
		if dec := store2.EvaluateRequest(req); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("durable key must remain fail-closed 503 when quota-state.json was corrupt at startup, got %+v", dec)
		}
	})

	t.Run("corrupt quota-state.json still advances policy-meta.json high-water mark across revisions and epochs without touching quota-state.json", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "ingress-state")
		store1 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		if err := store1.Apply(makeSnap(10, 2, QuotaWindowKindFixed, 5)); err != nil {
			t.Fatalf("store1 Apply(10, 2): %v", err)
		}
		if err := store1.Close(); err != nil {
			t.Fatalf("store1.Close: %v", err)
		}

		statePath := filepath.Join(dir, durableQuotaStateFileName)
		metaPath := filepath.Join(dir, durablePolicyMetaFileName)
		corruptState := []byte("{corrupt-state")
		if err := os.WriteFile(statePath, corruptState, 0o600); err != nil {
			t.Fatal(err)
		}

		assertQuotaStateUntouched := func() {
			t.Helper()
			got, err := os.ReadFile(statePath)
			if err != nil {
				t.Fatalf("read corrupt quota-state.json: %v", err)
			}
			if !bytes.Equal(got, corruptState) {
				t.Fatalf("corrupt quota-state.json was modified: got %q, want %q", got, corruptState)
			}
		}
		readMeta := func() durablePolicyMetaFile {
			t.Helper()
			raw, err := os.ReadFile(metaPath)
			if err != nil {
				t.Fatalf("read policy-meta.json: %v", err)
			}
			var m durablePolicyMetaFile
			if err := json.Unmarshal(raw, &m); err != nil {
				t.Fatalf("unmarshal policy-meta.json: %v", err)
			}
			return m
		}
		assertFailClosed503 := func(store *PolicyStore) {
			t.Helper()
			req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			req.Header.Set("Authorization", "Bearer "+secret)
			dec := store.EvaluateRequest(req)
			if dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable || dec.ErrorCode != "durable_quota_state_unavailable" {
				t.Fatalf("expected 503 durable_quota_state_unavailable, got %+v", dec)
			}
		}

		// Process 2 starts with valid policy-meta.json at (epoch=2, rev=10) and corrupt quota-state.json.
		store2 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		if diag := store2.Diagnostics(); diag.DurableStateHealthy || !diag.DurableStateConfigured {
			t.Fatalf("expected DurableStateHealthy=false at startup, got %+v", diag)
		}

		// Advance revision within epoch=2: (epoch=2, rev=15) succeeds and updates policy-meta.json while leaving quota-state.json untouched.
		if err := store2.Apply(makeSnap(15, 2, QuotaWindowKindFixed, 5)); err != nil {
			t.Fatalf("store2 Apply(15, 2) failed: %v", err)
		}
		if diag := store2.Diagnostics(); diag.DurableStateHealthy || diag.RestoreEpoch != 2 || diag.AppliedRevision != 15 {
			t.Fatalf("unexpected diagnostics after Apply(15, 2): %+v", diag)
		}
		assertFailClosed503(store2)
		assertQuotaStateUntouched()
		if m := readMeta(); m.RestoreEpoch != 2 || m.LastAppliedRevision != 15 {
			t.Fatalf("policy-meta.json after Apply(15, 2) = %+v, want (epoch=2, rev=15)", m)
		}
		if err := store2.Close(); err != nil {
			t.Fatalf("store2.Close: %v", err)
		}

		// Process 3 restarts on same dir: rolled-back (epoch=2, rev=12) MUST be rejected fail-closed!
		store3 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		if err := store3.Apply(makeSnap(12, 2, QuotaWindowKindFixed, 5)); err == nil || !strings.Contains(err.Error(), "regressed") {
			t.Fatalf("store3 Apply(12, 2) err = %v, want FC-02 revision regression rejection", err)
		}

		// Advance epoch on Process 3: (epoch=3, rev=1) succeeds, updates policy-meta.json, leaves quota-state.json untouched, and stays 503 for crash_durable.
		if err := store3.Apply(makeSnap(1, 3, QuotaWindowKindFixed, 5)); err != nil {
			t.Fatalf("store3 Apply(1, 3) failed: %v", err)
		}
		if diag := store3.Diagnostics(); diag.DurableStateHealthy || diag.RestoreEpoch != 3 || diag.AppliedRevision != 1 {
			t.Fatalf("unexpected diagnostics after Apply(1, 3): %+v", diag)
		}
		assertFailClosed503(store3)
		assertQuotaStateUntouched()
		if m := readMeta(); m.RestoreEpoch != 3 || m.LastAppliedRevision != 1 {
			t.Fatalf("policy-meta.json after Apply(1, 3) = %+v, want (epoch=3, rev=1)", m)
		}
		if err := store3.Close(); err != nil {
			t.Fatalf("store3.Close: %v", err)
		}

		// Process 4 restarts on same dir: rolled-back (epoch=2, rev=99) MUST be rejected fail-closed!
		store4 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		t.Cleanup(func() { _ = store4.Close() })
		if err := store4.Apply(makeSnap(99, 2, QuotaWindowKindFixed, 5)); err == nil || !strings.Contains(err.Error(), "restoreEpoch") {
			t.Fatalf("store4 Apply(99, 2) err = %v, want FC-02 restoreEpoch regression rejection", err)
		}
		assertQuotaStateUntouched()
	})

	t.Run("corrupt policy-meta.json leaves metaUsable=false and never overwrites disk", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "ingress-state")
		store1 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		if err := store1.Apply(makeSnap(10, 2, QuotaWindowKindFixed, 5)); err != nil {
			t.Fatalf("store1 Apply(10, 2): %v", err)
		}
		if err := store1.Close(); err != nil {
			t.Fatalf("store1.Close: %v", err)
		}

		metaPath := filepath.Join(dir, durablePolicyMetaFileName)
		corruptMeta := []byte("{corrupt-meta")
		if err := os.WriteFile(metaPath, corruptMeta, 0o600); err != nil {
			t.Fatal(err)
		}

		store2 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		t.Cleanup(func() { _ = store2.Close() })
		if diag := store2.Diagnostics(); diag.DurableStateHealthy {
			t.Fatalf("expected DurableStateHealthy=false with corrupt policy-meta.json, got %+v", diag)
		}
		if err := store2.Apply(makeSnap(15, 2, QuotaWindowKindFixed, 5)); err != nil {
			t.Fatalf("store2 Apply(15, 2): %v", err)
		}
		gotMeta, err := os.ReadFile(metaPath)
		if err != nil {
			t.Fatalf("read corrupt policy-meta.json: %v", err)
		}
		if !bytes.Equal(gotMeta, corruptMeta) {
			t.Fatalf("corrupt policy-meta.json was overwritten when metaUsable=false: got %q", gotMeta)
		}
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req.Header.Set("Authorization", "Bearer "+secret)
		if dec := store2.EvaluateRequest(req); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 with corrupt policy-meta.json, got %+v", dec)
		}
	})
}
