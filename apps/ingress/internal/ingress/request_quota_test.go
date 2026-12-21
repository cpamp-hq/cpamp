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

	// 1. Healthy restart on matching (epoch=2, rev=10) retains exhausted durable count (2/2).
	if err := store2.Apply(makeSnap(10, 2)); err != nil {
		t.Fatalf("valid Apply(rev=10, epoch=2) failed: %v", err)
	}
	reqExhausted := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	reqExhausted.Header.Set("Authorization", "Bearer "+secret)
	if dec := store2.EvaluateRequest(reqExhausted); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected durable quota still exhausted after restart, got %+v", dec)
	}

	// 2. Stale revision within the same restoreEpoch must be rejected, recorded in lastRefreshError, and latch rollbackErr.
	if err := store2.Apply(makeSnap(9, 2)); err == nil {
		t.Fatal("expected regressive revision (9 < 10) at same restoreEpoch=2 to be rejected")
	}
	if got := store2.LastRefreshError(); !strings.Contains(got, "older than current") {
		t.Fatalf("LastRefreshError = %q, want rollback error", got)
	}

	// 3. Stale restoreEpoch (even with higher revision 99) must be rejected.
	if err := store2.Apply(makeSnap(99, 1)); err == nil {
		t.Fatal("expected regressive restoreEpoch (1 < 2) to be rejected")
	}
	if got := store2.Diagnostics().LastRefreshError; !strings.Contains(got, "restoreEpoch") {
		t.Fatalf("Diagnostics().LastRefreshError = %q, want restoreEpoch error", got)
	}

	// 4. Same-epoch non-regressing snapshot (epoch=2, rev=10) clears LastRefreshError while
	// keeping rollbackErr latched fail-closed (503) per unified FC-02 recovery contract.
	if err := store2.Apply(makeSnap(10, 2)); err != nil {
		t.Fatalf("valid Apply(rev=10, epoch=2) failed: %v", err)
	}
	if got := store2.LastRefreshError(); got != "" {
		t.Fatalf("expected LastRefreshError cleared after non-regressing Apply, got %q", got)
	}
	if dec := store2.EvaluateRequest(reqExhausted); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable || dec.ErrorCode != "durable_quota_state_unavailable" {
		t.Fatalf("expected 503 durable_quota_state_unavailable while rollback latch remains active on same epoch, got %+v", dec)
	}

	// 5. Explicit restore transition (restoreEpoch=3 > 2, revision=1 < 10) clears rollback latch,
	// resets both durable & runtime_local old-epoch counters, and persists the new epoch!
	if err := store2.Apply(makeSnap(1, 3)); err != nil {
		t.Fatalf("explicit restoreEpoch transition Apply(rev=1, epoch=3) failed: %v", err)
	}
	if diag := store2.Diagnostics(); !diag.DurableStateHealthy || diag.RestoreEpoch != 3 || diag.AppliedRevision != 1 || diag.LastRefreshError != "" {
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

	// Process 2 exits and Process 3 restarts: startup rollback latch stays 503 across same-epoch
	// snapshot (epoch=3, rev=1) and unlocks ONLY when restoreEpoch advances to 4.
	if err := store2.Close(); err != nil {
		t.Fatalf("store2.Close: %v", err)
	}
	store3 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
	t.Cleanup(func() { _ = store3.Close() })
	if err := store3.Apply(makeSnap(100, 2)); err == nil {
		t.Fatal("expected epoch=2 rejected after restart when epoch=3 persisted")
	}
	if err := store3.Apply(makeSnap(1, 3)); err != nil {
		t.Fatalf("store3 Apply(1, 3) failed: %v", err)
	}
	if dec := store3.EvaluateRequest(reqExhausted); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected startup rollback latch to remain 503 on same epoch=3, got %+v", dec)
	}
	if err := store3.Apply(makeSnap(1, 4)); err != nil {
		t.Fatalf("store3 Apply(1, 4) failed: %v", err)
	}
	if diag := store3.Diagnostics(); !diag.DurableStateHealthy || diag.RestoreEpoch != 4 {
		t.Fatalf("expected healthy recovery at epoch=4, got %+v", diag)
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

	// 4. Same-epoch non-regressing snapshots (rev=10 and rev=11 at epoch=2) MUST keep
	// rollbackErr latched fail-closed (503) — only restoreEpoch advancement unlocks!
	if err := store.Apply(makeSnap(10, 2)); err != nil {
		t.Fatalf("same-epoch Apply(10, 2) failed: %v", err)
	}
	if diag := store.Diagnostics(); diag.DurableStateHealthy || diag.DurableStateError == "" {
		t.Fatalf("expected DurableStateHealthy=false while rollback latch stays active on same epoch, got %+v", diag)
	}
	if dec := eval(); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable || dec.ErrorCode != "durable_quota_state_unavailable" {
		t.Fatalf("expected 503 durable_quota_state_unavailable after same-epoch Apply(10, 2), got %+v", dec)
	}
	if err := store.Apply(makeSnap(11, 2)); err != nil {
		t.Fatalf("same-epoch higher-rev Apply(11, 2) failed: %v", err)
	}
	if diag := store.Diagnostics(); diag.DurableStateHealthy || diag.AppliedRevision != 11 {
		t.Fatalf("expected AppliedRevision=11 while remaining latched fail-closed on same epoch=2, got %+v", diag)
	}
	if dec := eval(); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable || dec.ErrorCode != "durable_quota_state_unavailable" {
		t.Fatalf("expected 503 durable_quota_state_unavailable after same-epoch Apply(11, 2), got %+v", dec)
	}

	// 5. Explicit restoreEpoch advancement (epoch=3 > 2) clears rollback latch and recovers to 200.
	if err := store.Apply(makeSnap(1, 3)); err != nil {
		t.Fatalf("higher-epoch recovery Apply(1, 3) failed: %v", err)
	}
	if diag := store.Diagnostics(); !diag.DurableStateHealthy || diag.DurableStateError != "" || diag.RestoreEpoch != 3 {
		t.Fatalf("expected clean diagnostics at epoch=3, got %+v", diag)
	}
	if dec := eval(); !dec.Allowed {
		t.Fatalf("expected 200 recovery at epoch=3, got %+v", dec)
	}

	// 6. Regressed restoreEpoch (epoch=1 < 3) also latches rollbackFault, and epoch=4 recovers.
	if err := store.Apply(makeSnap(99, 1)); err == nil {
		t.Fatal("expected Apply(99, 1) epoch rollback to fail")
	}
	if dec := eval(); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected immediate 503 on epoch rollback latch, got %+v", dec)
	}
	if err := store.Apply(makeSnap(1, 4)); err != nil {
		t.Fatalf("higher-epoch recovery Apply(1, 4) failed: %v", err)
	}
	if diag := store.Diagnostics(); !diag.DurableStateHealthy || diag.DurableStateError != "" || diag.RestoreEpoch != 4 {
		t.Fatalf("expected clean diagnostics at epoch=4, got %+v", diag)
	}
	if dec := eval(); !dec.Allowed {
		t.Fatalf("expected 200 recovery at epoch=4, got %+v", dec)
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
				scopeType: QuotaScopeTypeKey,
				scopeID:   fmt.Sprintf("synthetic-key-%04d", i),
				policyID:  testPolicyID1,
				ruleID:    testRuleID2,
			}
			store.durableState.entries[ck] = &durableQuotaCounter{
				kind:       QuotaWindowKindRolling,
				durationMs: 60_000,
				timestamps: ts,
			}
		}
		store.durableState.mu.Unlock()

		dec := store.EvaluateRequest(req)
		if dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable || dec.ErrorCode != "durable_quota_capacity_exceeded" {
			t.Fatalf("expected 503 durable_quota_capacity_exceeded when encoded state exceeds 16 MiB, got %+v", dec)
		}
		if diag := store.Diagnostics(); diag.DurableStateHealthy || !strings.Contains(diag.DurableStateError, "exceeds maximum") || diag.DurableCapacityExceededCount != 1 || diag.DurableInitFailed || diag.DurableLedgerCorrupt {
			t.Fatalf("unexpected size cap diagnostics, got %+v", diag)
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

		// Advance epoch on Process 3 (Explicit Administrator Recovery Boundary):
		// (epoch=3, rev=1) atomically writes policy-meta.json -> fresh empty quota-state.json -> syncDir,
		// clears ledgerCorrupt/initFailed, and restores crash_durable health!
		if err := store3.Apply(makeSnap(1, 3, QuotaWindowKindFixed, 5)); err != nil {
			t.Fatalf("store3 Apply(1, 3) failed: %v", err)
		}
		if diag := store3.Diagnostics(); !diag.DurableStateHealthy || diag.DurableLedgerCorrupt || diag.DurableInitFailed || diag.RestoreEpoch != 3 || diag.AppliedRevision != 1 {
			t.Fatalf("unexpected diagnostics after Apply(1, 3) recovery: %+v", diag)
		}
		reqRecovered := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		reqRecovered.Header.Set("Authorization", "Bearer "+secret)
		if dec := store3.EvaluateRequest(reqRecovered); !dec.Allowed {
			t.Fatalf("expected 200 after epoch=3 explicit recovery, got %+v", dec)
		}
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

func TestR138701WindowProgressionAndClockRollback(t *testing.T) {
	t.Parallel()

	t.Run("delayed goroutine paused in W1 cannot overwrite W2 across fixed and calendar windows", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			durability string
			window     QuotaWindowSpec
			w1Now      time.Time
			w2Now      time.Time
		}{
			{
				name:       "fixed_runtime_local",
				durability: QuotaDurabilityRuntimeLocal,
				window: QuotaWindowSpec{
					Kind:       QuotaWindowKindFixed,
					DurationMs: 60_000,
					AnchorMs:   1_700_000_000_000,
				},
				w1Now: time.UnixMilli(1_700_000_030_000),
				w2Now: time.UnixMilli(1_700_000_070_000),
			},
			{
				name:       "fixed_crash_durable",
				durability: QuotaDurabilityCrashDurable,
				window: QuotaWindowSpec{
					Kind:       QuotaWindowKindFixed,
					DurationMs: 60_000,
					AnchorMs:   1_700_000_000_000,
				},
				w1Now: time.UnixMilli(1_700_000_030_000),
				w2Now: time.UnixMilli(1_700_000_070_000),
			},
			{
				name:       "calendar_runtime_local",
				durability: QuotaDurabilityRuntimeLocal,
				window: QuotaWindowSpec{
					Kind:           QuotaWindowKindFixed,
					CalendarMonths: 1,
					AnchorMs:       time.Date(2026, 2, 1, 0, 0, 0, 0, mustLoadLoc(t, "America/New_York")).UnixMilli(),
					Timezone:       "America/New_York",
				},
				w1Now: time.Date(2026, 2, 28, 23, 59, 30, 0, mustLoadLoc(t, "America/New_York")),
				w2Now: time.Date(2026, 3, 1, 0, 0, 10, 0, mustLoadLoc(t, "America/New_York")),
			},
			{
				name:       "calendar_crash_durable",
				durability: QuotaDurabilityCrashDurable,
				window: QuotaWindowSpec{
					Kind:           QuotaWindowKindFixed,
					CalendarMonths: 1,
					AnchorMs:       time.Date(2026, 2, 1, 0, 0, 0, 0, mustLoadLoc(t, "America/New_York")).UnixMilli(),
					Timezone:       "America/New_York",
				},
				w1Now: time.Date(2026, 2, 28, 23, 59, 30, 0, mustLoadLoc(t, "America/New_York")),
				w2Now: time.Date(2026, 3, 1, 0, 0, 10, 0, mustLoadLoc(t, "America/New_York")),
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var clockMu sync.Mutex
				now := tc.w1Now
				getNow := func() time.Time {
					clockMu.Lock()
					defer clockMu.Unlock()
					return now
				}
				setNow := func(next time.Time) {
					clockMu.Lock()
					now = next
					clockMu.Unlock()
				}

				dir := ""
				if tc.durability == QuotaDurabilityCrashDurable {
					dir = filepath.Join(t.TempDir(), "ingress-state")
				}
				secret := "sk-r138701-" + tc.name
				var opts []PolicyStoreOption
				opts = append(opts, WithPolicyClock(getNow), WithPolicyFailClosedOnUnknown(true))
				if dir != "" {
					opts = append(opts, WithDurableStateDir(dir))
				}
				store := NewPolicyStore(nil, opts...)
				defer func() { _ = store.Close() }()

				makeSnap := func() PolicySnapshot {
					cur := getNow()
					return PolicySnapshot{
						SchemaVersion:  PolicySnapshotSchemaVersion,
						InstallationID: "inst-r138701",
						Generation:     "gen-r138701",
						Revision:       1,
						RestoreEpoch:   1,
						GeneratedAtMs:  cur.UnixMilli(),
						ExpiresAtMs:    cur.Add(4 * time.Minute).UnixMilli(),
						Keys: []PolicyKeyEntry{
							{
								KeyID:     "key-1",
								KeyDigest: HashAPIKey(secret),
								Lifecycle: KeyLifecycleActive,
								RequestQuota: &KeyRequestQuotaSpec{
									PolicyID:       testPolicyID1,
									PolicyRevision: 1,
									Rules: []KeyRequestQuotaRule{
										{
											RuleID:      testRuleID1,
											Enforcement: QuotaEnforcementHard,
											Durability:  tc.durability,
											Limit:       1,
											Window:      tc.window,
										},
									},
								},
							},
						},
					}
				}
				if err := store.Apply(makeSnap()); err != nil {
					t.Fatalf("Apply: %v", err)
				}

				entered := make(chan struct{})
				release := make(chan struct{})
				var hookOnce sync.Once
				store.testBeforeQuotaLock = func() {
					hookOnce.Do(func() {
						close(entered)
						<-release
					})
				}

				// Goroutine A starts in W1 and pauses before quota lock.
				aDone := make(chan PolicyDecision, 1)
				go func() {
					req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
					req.Header.Set("Authorization", "Bearer "+secret)
					aDone <- store.EvaluateRequest(req)
				}()

				<-entered
				// Advance clock into W2 and exhaust W2 (limit=1) with Goroutine B.
				setNow(tc.w2Now)
				store.testBeforeQuotaLock = nil
				reqB := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
				reqB.Header.Set("Authorization", "Bearer "+secret)
				if decB := store.EvaluateRequest(reqB); !decB.Allowed {
					t.Fatalf("B in W2 expected 200, got %+v", decB)
				}

				// Resume Goroutine A: it sampled pre-lock W1, MUST re-sample under lock -> see W2 exhausted -> 429,
				// and MUST NOT overwrite W2 back to W1!
				close(release)
				decA := <-aDone
				if decA.Allowed || decA.StatusCode != http.StatusTooManyRequests {
					t.Fatalf("paused Goroutine A expected 429 in W2 without overwriting W2, got %+v", decA)
				}

				// Goroutine C in W2 MUST still be rejected 429!
				reqC := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
				reqC.Header.Set("Authorization", "Bearer "+secret)
				if decC := store.EvaluateRequest(reqC); decC.Allowed || decC.StatusCode != http.StatusTooManyRequests {
					t.Fatalf("C in W2 expected 429, got %+v", decC)
				}

				if tc.durability == QuotaDurabilityCrashDurable {
					if err := store.Close(); err != nil {
						t.Fatalf("store.Close: %v", err)
					}
					store2 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(getNow), WithPolicyFailClosedOnUnknown(true))
					defer func() { _ = store2.Close() }()
					if err := store2.Apply(makeSnap()); err != nil {
						t.Fatalf("store2 Apply: %v", err)
					}
					reqAfterRestart := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
					reqAfterRestart.Header.Set("Authorization", "Bearer "+secret)
					if dec := store2.EvaluateRequest(reqAfterRestart); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests {
						t.Fatalf("after restart in W2 expected 429, got %+v", dec)
					}
				}
			})
		}
	})

	t.Run("host clock rollback clamps fixed, calendar, and rolling windows monotonically across runtime and durable stores", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			durability string
			window     QuotaWindowSpec
			w2Now      time.Time
			rollbackTo time.Time
		}{
			{
				name:       "fixed_runtime_local",
				durability: QuotaDurabilityRuntimeLocal,
				window:     QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 60_000, AnchorMs: 1_700_000_000_000},
				w2Now:      time.UnixMilli(1_700_000_070_000),
				rollbackTo: time.UnixMilli(1_700_000_010_000),
			},
			{
				name:       "fixed_crash_durable",
				durability: QuotaDurabilityCrashDurable,
				window:     QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 60_000, AnchorMs: 1_700_000_000_000},
				w2Now:      time.UnixMilli(1_700_000_070_000),
				rollbackTo: time.UnixMilli(1_700_000_010_000),
			},
			{
				name:       "calendar_runtime_local",
				durability: QuotaDurabilityRuntimeLocal,
				window: QuotaWindowSpec{
					Kind:           QuotaWindowKindFixed,
					CalendarMonths: 1,
					AnchorMs:       time.Date(2026, 2, 1, 0, 0, 0, 0, mustLoadLoc(t, "America/New_York")).UnixMilli(),
					Timezone:       "America/New_York",
				},
				w2Now:      time.Date(2026, 3, 1, 0, 0, 30, 0, mustLoadLoc(t, "America/New_York")),
				rollbackTo: time.Date(2026, 2, 28, 23, 59, 30, 0, mustLoadLoc(t, "America/New_York")),
			},
			{
				name:       "calendar_crash_durable",
				durability: QuotaDurabilityCrashDurable,
				window: QuotaWindowSpec{
					Kind:           QuotaWindowKindFixed,
					CalendarMonths: 1,
					AnchorMs:       time.Date(2026, 2, 1, 0, 0, 0, 0, mustLoadLoc(t, "America/New_York")).UnixMilli(),
					Timezone:       "America/New_York",
				},
				w2Now:      time.Date(2026, 3, 1, 0, 0, 30, 0, mustLoadLoc(t, "America/New_York")),
				rollbackTo: time.Date(2026, 2, 28, 23, 59, 30, 0, mustLoadLoc(t, "America/New_York")),
			},
			{
				name:       "rolling_runtime_local",
				durability: QuotaDurabilityRuntimeLocal,
				window:     QuotaWindowSpec{Kind: QuotaWindowKindRolling, DurationMs: 60_000},
				w2Now:      time.UnixMilli(1_700_000_070_000),
				rollbackTo: time.UnixMilli(1_700_000_040_000),
			},
			{
				name:       "rolling_crash_durable",
				durability: QuotaDurabilityCrashDurable,
				window:     QuotaWindowSpec{Kind: QuotaWindowKindRolling, DurationMs: 60_000},
				w2Now:      time.UnixMilli(1_700_000_070_000),
				rollbackTo: time.UnixMilli(1_700_000_040_000),
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				now := tc.w2Now
				dir := ""
				if tc.durability == QuotaDurabilityCrashDurable {
					dir = filepath.Join(t.TempDir(), "ingress-state")
				}
				secret := "sk-rollback-" + tc.name
				var opts []PolicyStoreOption
				opts = append(opts, WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
				if dir != "" {
					opts = append(opts, WithDurableStateDir(dir))
				}
				store := NewPolicyStore(nil, opts...)
				defer func() { _ = store.Close() }()

				makeSnap := func(cur time.Time) PolicySnapshot {
					return PolicySnapshot{
						SchemaVersion:  PolicySnapshotSchemaVersion,
						InstallationID: "inst-clk-rollback",
						Generation:     "gen-clk-rollback",
						Revision:       1,
						RestoreEpoch:   1,
						GeneratedAtMs:  cur.UnixMilli(),
						ExpiresAtMs:    cur.Add(4 * time.Minute).UnixMilli(),
						Keys: []PolicyKeyEntry{
							{
								KeyID:     "key-1",
								KeyDigest: HashAPIKey(secret),
								Lifecycle: KeyLifecycleActive,
								RequestQuota: &KeyRequestQuotaSpec{
									PolicyID:       testPolicyID1,
									PolicyRevision: 1,
									Rules: []KeyRequestQuotaRule{
										{
											RuleID:      testRuleID1,
											Enforcement: QuotaEnforcementHard,
											Durability:  tc.durability,
											Limit:       2,
											Window:      tc.window,
										},
									},
								},
							},
						},
					}
				}
				if err := store.Apply(makeSnap(tc.w2Now)); err != nil {
					t.Fatalf("Apply: %v", err)
				}
				// Consume 1/2 in W2 (or at t=w2Now).
				req1 := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
				req1.Header.Set("Authorization", "Bearer "+secret)
				if dec := store.EvaluateRequest(req1); !dec.Allowed {
					t.Fatalf("req1 at w2Now denied: %+v", dec)
				}

				// Host clock rolls back to rollbackTo! Must preserve count=1 monotonically,
				// admit req2 (2/2), and reject req3 (429)!
				now = tc.rollbackTo
				req2 := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
				req2.Header.Set("Authorization", "Bearer "+secret)
				if dec := store.EvaluateRequest(req2); !dec.Allowed {
					t.Fatalf("req2 after clock rollback denied: %+v", dec)
				}
				req3 := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
				req3.Header.Set("Authorization", "Bearer "+secret)
				if dec := store.EvaluateRequest(req3); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests {
					t.Fatalf("req3 after clock rollback expected 429, got %+v", dec)
				}

				if tc.durability == QuotaDurabilityCrashDurable {
					if err := store.Close(); err != nil {
						t.Fatalf("store.Close: %v", err)
					}
					store2 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
					defer func() { _ = store2.Close() }()
					if err := store2.Apply(makeSnap(now)); err != nil {
						t.Fatalf("store2 Apply: %v", err)
					}
					req4 := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
					req4.Header.Set("Authorization", "Bearer "+secret)
					if dec := store2.EvaluateRequest(req4); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests {
						t.Fatalf("req4 after durable restart with rolled-back clock expected 429, got %+v", dec)
					}
				}
			})
		}
	})

	t.Run("expired legacy wh=0 fixed counter is not resurrected or pinned when window spec widens", func(t *testing.T) {
		const anchorMs = int64(1_700_000_000_000)
		now := time.UnixMilli(anchorMs + 55_000)
		secret := "sk-r138701-legacy-widen"
		dir := filepath.Join(t.TempDir(), "ingress-state")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Fatalf("Chmod: %v", err)
		}

		metaBytes, err := json.Marshal(durablePolicyMetaFile{
			SchemaVersion:       durablePolicyMetaSchemaVersion,
			InstallationID:      "inst-1",
			Generation:          "gen-1",
			RestoreEpoch:        1,
			LastAppliedRevision: 1,
			UpdatedAtMs:         anchorMs + 50_000,
		})
		if err != nil {
			t.Fatalf("marshal meta: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, durablePolicyMetaFileName), metaBytes, 0o600); err != nil {
			t.Fatalf("write meta: %v", err)
		}
		// Legacy quota-state.json entry without wh (WindowHash == 0) holding an
		// active [50s, 60s) counter with count=1 when the widened 120s rule is applied at t=55s.
		stateJSON := fmt.Sprintf(`{"schemaVersion":1,"installationId":"inst-1","generation":"gen-1","restoreEpoch":1,"lastAppliedRevision":1,"updatedAtMs":%d,"entries":[{"keyId":%q,"policyId":%q,"ruleId":%q,"kind":"fixed","windowStartMs":%d,"windowEndMs":%d,"count":1}]}`,
			anchorMs+50_000, "key-1", testPolicyID1, testRuleID1, anchorMs+50_000, anchorMs+60_000,
		)
		if err := os.WriteFile(filepath.Join(dir, durableQuotaStateFileName), []byte(stateJSON), 0o600); err != nil {
			t.Fatalf("write legacy state: %v", err)
		}

		store := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		defer func() { _ = store.Close() }()

		if err := store.Apply(PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-1",
			Generation:     "gen-1",
			Revision:       2,
			RestoreEpoch:   1,
			GeneratedAtMs:  now.UnixMilli(),
			ExpiresAtMs:    now.Add(4 * time.Minute).UnixMilli(),
			Keys: []PolicyKeyEntry{{
				KeyID:     "key-1",
				KeyDigest: HashAPIKey(secret),
				Lifecycle: KeyLifecycleActive,
				RequestQuota: &KeyRequestQuotaSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 2,
					Rules: []KeyRequestQuotaRule{{
						RuleID:      testRuleID1,
						Enforcement: QuotaEnforcementHard,
						Durability:  QuotaDurabilityCrashDurable,
						Limit:       2,
						Window:      QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 120_000, AnchorMs: anchorMs},
					}},
				},
			}},
		}); err != nil {
			t.Fatalf("Apply widened rule at t=55s: %v", err)
		}

		// Advance past the legacy [50s, 60s) window end to t=70s without another Apply.
		now = time.UnixMilli(anchorMs + 70_000)
		for i := range 2 {
			req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			req.Header.Set("Authorization", "Bearer "+secret)
			if dec := store.EvaluateRequest(req); !dec.Allowed {
				t.Fatalf("req %d in fresh widened [0s,120s) window expected 200, got %+v", i+1, dec)
			}
		}
		req3 := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req3.Header.Set("Authorization", "Bearer "+secret)
		dec3 := store.EvaluateRequest(req3)
		if dec3.Allowed || dec3.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("req3 expected 429 after exhausting widened limit=2, got %+v", dec3)
		}
		// Remaining time in [0s, 120s) from t=70s is 50s (proves we are on [0s, 120s), not pinned to expired [50s, 60s)).
		if dec3.RetryAfterSeconds < 49 {
			t.Fatalf("expected RetryAfterSeconds >= 49 for [0s,120s) at t=70s, got %d", dec3.RetryAfterSeconds)
		}
	})
}

func mustLoadLoc(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatalf("LoadLocation(%q): %v", name, err)
	}
	return loc
}

func TestR138702SameEpochRevisionLinearizationAndZeroDoubleRPMBurn(t *testing.T) {
	t.Parallel()

	t.Run("same-epoch concurrent publish lowering limit replays body and burns RPM once", func(t *testing.T) {
		now := time.UnixMilli(1_700_000_000_000)
		secret := "sk-r138702-rpm"
		store := NewPolicyStore(nil, WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		defer func() { _ = store.Close() }()

		makeSnap := func(rev int64, limit int64) PolicySnapshot {
			return PolicySnapshot{
				SchemaVersion:  PolicySnapshotSchemaVersion,
				InstallationID: "inst-r138702",
				Generation:     "gen-r138702",
				Revision:       rev,
				RestoreEpoch:   1,
				GeneratedAtMs:  now.UnixMilli(),
				ExpiresAtMs:    now.Add(4 * time.Minute).UnixMilli(),
				Keys: []PolicyKeyEntry{
					{
						KeyID:     "key-rpm",
						KeyDigest: HashAPIKey(secret),
						Lifecycle: KeyLifecycleActive,
						Traffic: &KeyTrafficLimits{
							RPM:                 60,
							Burst:               2,
							MaxRequestBodyBytes: 4096,
						},
						ModelAccess: &KeyModelAccessSpec{
							PolicyID:       testPolicyID1,
							PolicyRevision: rev,
							RuleID:         testRuleID2,
							Mode:           ModelAccessModeAllowlist,
							Models:         []string{"gpt-6-astra"},
						},
						RequestQuota: &KeyRequestQuotaSpec{
							PolicyID:       testPolicyID1,
							PolicyRevision: rev,
							Rules: []KeyRequestQuotaRule{
								{
									RuleID:      testRuleID1,
									Enforcement: QuotaEnforcementHard,
									Durability:  QuotaDurabilityRuntimeLocal,
									Limit:       limit,
									Window:      QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 60_000, AnchorMs: 1_700_000_000_000},
								},
							},
						},
					},
				},
			}
		}
		if err := store.Apply(makeSnap(1, 10)); err != nil {
			t.Fatalf("Apply rev 1: %v", err)
		}

		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		store.testBeforeQuotaLock = func() {
			once.Do(func() {
				close(entered)
				<-release
			})
		}

		payload := `{"model":"gpt-6-astra","prompt":"preserve-me"}`
		// Unknown length (-1) non-rewindable stream body.
		req1 := httptest.NewRequest(http.MethodPost, "/v1/responses", io.NopCloser(strings.NewReader(payload)))
		req1.ContentLength = -1
		req1.Header.Set("Content-Type", "application/json")
		req1.Header.Set("Authorization", "Bearer "+secret)

		done := make(chan PolicyDecision, 1)
		go func() {
			done <- store.EvaluateRequest(req1)
		}()
		<-entered

		// Publish rev 2 (same epoch!) lowering quota limit from 10 to 1.
		if err := store.Apply(makeSnap(2, 1)); err != nil {
			t.Fatalf("Apply rev 2: %v", err)
		}
		store.testBeforeQuotaLock = nil
		close(release)

		dec1 := <-done
		if !dec1.Allowed {
			t.Fatalf("req1 retry on rev 2 expected Allowed, got %+v", dec1)
		}
		if dec1.Release != nil {
			dec1.Release()
		}
		gotBody, err := io.ReadAll(req1.Body)
		if err != nil || string(gotBody) != payload {
			t.Fatalf("replayed req1 body = %q (err=%v), want %q", string(gotBody), err, payload)
		}
		if diag := store.Diagnostics(); diag.ActiveInFlight != 0 {
			t.Fatalf("ActiveInFlight leaked: %d", diag.ActiveInFlight)
		}

		// Verify quota limit=1 is now exhausted (rev 2 limit enforced!) while RPM still had 1 token left
		// (proving req1 burned RPM ONCE, not twice). First raise quota limit in rev 3 so RPM is observable:
		if err := store.Apply(makeSnap(3, 5)); err != nil {
			t.Fatalf("Apply rev 3: %v", err)
		}
		req2 := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(payload))
		req2.Header.Set("Content-Type", "application/json")
		req2.Header.Set("Authorization", "Bearer "+secret)
		dec2 := store.EvaluateRequest(req2)
		if !dec2.Allowed {
			t.Fatalf("req2 expected Allowed (1 RPM token remaining since req1 charged RPM once), got %+v", dec2)
		}
		if dec2.Release != nil {
			dec2.Release()
		}
		req3 := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(payload))
		req3.Header.Set("Content-Type", "application/json")
		req3.Header.Set("Authorization", "Bearer "+secret)
		if dec3 := store.EvaluateRequest(req3); dec3.Allowed || dec3.StatusCode != http.StatusTooManyRequests || dec3.ErrorCode != "rate_limit_exceeded" {
			t.Fatalf("req3 expected 429 rate_limit_exceeded (2/2 burst consumed), got %+v", dec3)
		}
	})

	t.Run("same-epoch rule deletion/unbind cannot resurrect pruned counters and retry to 429 burns 0 RPM", func(t *testing.T) {
		now := time.UnixMilli(1_700_000_000_000)
		dir := filepath.Join(t.TempDir(), "ingress-state")
		secret := "sk-r138702-delete"
		store := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		defer func() { _ = store.Close() }()

		snapWithQuota := func(rev int64, limit int64) PolicySnapshot {
			return PolicySnapshot{
				SchemaVersion:  PolicySnapshotSchemaVersion,
				InstallationID: "inst-r138702-del",
				Generation:     "gen-r138702-del",
				Revision:       rev,
				RestoreEpoch:   1,
				GeneratedAtMs:  now.UnixMilli(),
				ExpiresAtMs:    now.Add(4 * time.Minute).UnixMilli(),
				Keys: []PolicyKeyEntry{
					{
						KeyID:     "key-del",
						KeyDigest: HashAPIKey(secret),
						Lifecycle: KeyLifecycleActive,
						Traffic:   &KeyTrafficLimits{RPM: 60, Burst: 1},
						RequestQuota: &KeyRequestQuotaSpec{
							PolicyID:       testPolicyID1,
							PolicyRevision: rev,
							Rules: []KeyRequestQuotaRule{
								{
									RuleID:      testRuleID1,
									Enforcement: QuotaEnforcementHard,
									Durability:  QuotaDurabilityRuntimeLocal,
									Limit:       limit,
									Window:      QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 60_000, AnchorMs: 1_700_000_000_000},
								},
								{
									RuleID:      testRuleID2,
									Enforcement: QuotaEnforcementHard,
									Durability:  QuotaDurabilityCrashDurable,
									Limit:       limit,
									Window:      QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 60_000, AnchorMs: 1_700_000_000_000},
								},
							},
						},
					},
				},
			}
		}
		snapNoQuota := func(rev int64) PolicySnapshot {
			s := snapWithQuota(rev, 1)
			s.Keys[0].RequestQuota = nil
			return s
		}
		if err := store.Apply(snapWithQuota(1, 5)); err != nil {
			t.Fatalf("Apply rev 1: %v", err)
		}

		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		store.testBeforeQuotaLock = func() {
			once.Do(func() {
				close(entered)
				<-release
			})
		}
		done := make(chan PolicyDecision, 1)
		go func() {
			req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			req.Header.Set("Authorization", "Bearer "+secret)
			done <- store.EvaluateRequest(req)
		}()
		<-entered
		// Rev 2 deletes all quota rules for the key.
		if err := store.Apply(snapNoQuota(2)); err != nil {
			t.Fatalf("Apply rev 2: %v", err)
		}
		store.testBeforeQuotaLock = nil
		close(release)
		dec := <-done
		if !dec.Allowed {
			t.Fatalf("expected 200 after rev 2 unbind, got %+v", dec)
		}
		if dec.Release != nil {
			dec.Release()
		}

		// Neither runtime nor durable store may contain resurrected counters for testRuleID1/testRuleID2!
		store.durableState.mu.Lock()
		durEntries := len(store.durableState.entries)
		store.durableState.mu.Unlock()
		if durEntries != 0 {
			t.Fatalf("expected 0 durable entries after unbind, got %d", durEntries)
		}
		shard := store.runtimeQuota.shardForScope(QuotaScopeTypeKey, "key-del")
		shard.mu.Lock()
		rtEntries := len(shard.entries)
		shard.mu.Unlock()
		if rtEntries != 0 {
			t.Fatalf("expected 0 runtime entries after unbind, got %d", rtEntries)
		}
	})

	t.Run("same-epoch window change, durability switch, and retry exhaustion fail closed 503 policy_generation_mismatch", func(t *testing.T) {
		now := time.UnixMilli(1_700_000_050_000)
		dir := filepath.Join(t.TempDir(), "ingress-state")
		secret := "sk-r138702-switch"
		store := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		defer func() { _ = store.Close() }()

		makeRuleSnap := func(rev int64, durability string, durMs int64, limit int64) PolicySnapshot {
			return PolicySnapshot{
				SchemaVersion:  PolicySnapshotSchemaVersion,
				InstallationID: "inst-r138702-sw",
				Generation:     "gen-r138702-sw",
				Revision:       rev,
				RestoreEpoch:   1,
				GeneratedAtMs:  now.UnixMilli(),
				ExpiresAtMs:    now.Add(4 * time.Minute).UnixMilli(),
				Keys: []PolicyKeyEntry{
					{
						KeyID:     "key-sw",
						KeyDigest: HashAPIKey(secret),
						Lifecycle: KeyLifecycleActive,
						Traffic:   &KeyTrafficLimits{RPM: 60, Burst: 1},
						RequestQuota: &KeyRequestQuotaSpec{
							PolicyID:       testPolicyID1,
							PolicyRevision: rev,
							Rules: []KeyRequestQuotaRule{
								{
									RuleID:      testRuleID1,
									Enforcement: QuotaEnforcementHard,
									Durability:  durability,
									Limit:       limit,
									Window:      QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: durMs, AnchorMs: 1_700_000_000_000},
								},
							},
						},
					},
				},
			}
		}
		// Start with 10s runtime_local (used=1/1 at [50_000, 60_000)).
		if err := store.Apply(makeRuleSnap(1, QuotaDurabilityRuntimeLocal, 10_000, 1)); err != nil {
			t.Fatalf("Apply rev 1: %v", err)
		}
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req.Header.Set("Authorization", "Bearer "+secret)
		dec1 := store.EvaluateRequest(req)
		if !dec1.Allowed {
			t.Fatalf("rev 1 req1 denied: %+v", dec1)
		}
		if dec1.Release != nil {
			dec1.Release()
		}
		// Switch window to 60s ([0, 60_000) where newWin.StartMs < oldWin.StartMs!) and durability to crash_durable with limit=2!
		if err := store.Apply(makeRuleSnap(2, QuotaDurabilityCrashDurable, 60_000, 2)); err != nil {
			t.Fatalf("Apply rev 2: %v", err)
		}
		now = now.Add(time.Minute) // refresh RPM token cleanly
		req2 := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req2.Header.Set("Authorization", "Bearer "+secret)
		dec2 := store.EvaluateRequest(req2)
		if !dec2.Allowed {
			t.Fatalf("rev 2 req2 expected Allowed after window/durability transition, got %+v", dec2)
		}
		if dec2.Release != nil {
			dec2.Release()
		}

		// Continuous same-epoch revision races across all maxEvaluateStaleRetries must fail closed 503 policy_generation_mismatch with 0 RPM/quota burned!
		var nextRev atomic.Int64
		nextRev.Store(3)
		store.testBeforeQuotaLock = func() {
			r := nextRev.Add(1)
			_ = store.Apply(makeRuleSnap(r, QuotaDurabilityCrashDurable, 60_000, 0))
		}
		reqStorm := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		reqStorm.Header.Set("Authorization", "Bearer "+secret)
		decStorm := store.EvaluateRequest(reqStorm)
		if decStorm.Allowed || decStorm.StatusCode != http.StatusServiceUnavailable || decStorm.ErrorCode != "policy_generation_mismatch" {
			t.Fatalf("expected 503 policy_generation_mismatch on quota retry exhaustion, got %+v", decStorm)
		}
		if diag := store.Diagnostics(); diag.ActiveInFlight != 0 {
			t.Fatalf("ActiveInFlight leaked after retry exhaustion: %d", diag.ActiveInFlight)
		}
	})
}

func TestR138703TwoPhaseCommitCrashAndRecoveryStateMachine(t *testing.T) {
	t.Parallel()

	baseNow := time.UnixMilli(1_700_000_000_000)
	secret := "sk-r138703"
	makeSnapAt := func(cur time.Time, rev int64, epoch uint64, inst string) PolicySnapshot {
		return PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: inst,
			Generation:     "gen-r138703",
			Revision:       rev,
			RestoreEpoch:   epoch,
			GeneratedAtMs:  cur.UnixMilli(),
			ExpiresAtMs:    cur.Add(4 * time.Minute).UnixMilli(),
			Keys: []PolicyKeyEntry{
				{
					KeyID:     "key-dur",
					KeyDigest: HashAPIKey(secret),
					Lifecycle: KeyLifecycleActive,
					Traffic:   &KeyTrafficLimits{RPM: 60, Burst: 1},
					RequestQuota: &KeyRequestQuotaSpec{
						PolicyID:       testPolicyID1,
						PolicyRevision: rev,
						Rules: []KeyRequestQuotaRule{
							{
								RuleID:      testRuleID1,
								Enforcement: QuotaEnforcementHard,
								Durability:  QuotaDurabilityCrashDurable,
								Limit:       2,
								Window:      QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 60_000, AnchorMs: 1_700_000_000_000},
							},
						},
					},
				},
			},
		}
	}

	t.Run("healthy same-epoch revision catch-up preserves intact ledger (meta.Rev > state.Rev)", func(t *testing.T) {
		now := baseNow
		dir := filepath.Join(t.TempDir(), "ingress-state")
		store1 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		if err := store1.Apply(makeSnapAt(now, 4, 1, "inst-a")); err != nil {
			t.Fatalf("Apply(4, 1): %v", err)
		}
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req.Header.Set("Authorization", "Bearer "+secret)
		if dec := store1.EvaluateRequest(req); !dec.Allowed {
			t.Fatalf("req1 denied: %+v", dec)
		} else if dec.Release != nil {
			dec.Release()
		}
		// Crash after policy-meta.json advances to rev 5, before quota-state.json advances to rev 5.
		store1.durableState.setTestHooks(nil, func() error {
			return errors.New("simulated crash after meta rename")
		}, nil, nil, nil)
		if err := store1.Apply(makeSnapAt(now, 5, 1, "inst-a")); err == nil {
			t.Fatal("expected injected error on Apply(5, 1)")
		}
		_ = store1.Close()

		store2 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		defer func() { _ = store2.Close() }()
		if diag := store2.Diagnostics(); diag.DurableStateHealthy || !diag.DurablePendingRevisionSync || diag.DurableInitFailed || diag.DurablePendingEpochReset || diag.DurableLedgerCorrupt {
			t.Fatalf("expected pending revision sync barrier at startup on same-epoch meta.Rev>state.Rev, got %+v", diag)
		}
		if err := store2.Apply(makeSnapAt(now, 5, 1, "inst-a")); err != nil {
			t.Fatalf("store2 Apply(5, 1): %v", err)
		}
		if diag := store2.Diagnostics(); !diag.DurableStateHealthy || diag.DurablePendingRevisionSync || diag.DurableInitFailed || diag.DurablePendingEpochReset || diag.DurableLedgerCorrupt {
			t.Fatalf("expected healthy recovered state after Apply(5, 1), got %+v", diag)
		}
		now = now.Add(time.Second)
		req2 := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req2.Header.Set("Authorization", "Bearer "+secret)
		if dec := store2.EvaluateRequest(req2); !dec.Allowed {
			t.Fatalf("req2 expected 200 (1/2 preserved), got %+v", dec)
		} else if dec.Release != nil {
			dec.Release()
		}
		now = now.Add(time.Second)
		req3 := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req3.Header.Set("Authorization", "Bearer "+secret)
		if dec := store2.EvaluateRequest(req3); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("req3 expected 429 (2/2 preserved), got %+v", dec)
		}
	})

	t.Run("beforeMetaRename fault leaves both files intact across epoch transition", func(t *testing.T) {
		now := baseNow
		dir := filepath.Join(t.TempDir(), "ingress-state")
		store1 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		if err := store1.Apply(makeSnapAt(now, 4, 1, "inst-b")); err != nil {
			t.Fatalf("Apply(4, 1): %v", err)
		}
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req.Header.Set("Authorization", "Bearer "+secret)
		if dec := store1.EvaluateRequest(req); !dec.Allowed {
			t.Fatalf("req1 denied: %+v", dec)
		} else if dec.Release != nil {
			dec.Release()
		}
		store1.durableState.setTestHooks(func() error {
			return errors.New("injected beforeMetaRename")
		}, nil, nil, nil, nil)
		if err := store1.Apply(makeSnapAt(now, 1, 2, "inst-b")); err == nil {
			t.Fatal("expected beforeMetaRename fault on Apply(1, 2)")
		}
		_ = store1.Close()

		store2 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		defer func() { _ = store2.Close() }()
		if diag := store2.Diagnostics(); !diag.DurableStateHealthy {
			t.Fatalf("expected healthy restart after beforeMetaRename abort, got %+v", diag)
		}
		if err := store2.Apply(makeSnapAt(now, 4, 1, "inst-b")); err != nil {
			t.Fatalf("store2 Apply(4, 1): %v", err)
		}
		// Intact count 1/2 still preserved in the same 60s window: advance 1s for RPM token, 1 more succeeds, next gets 429!
		now = now.Add(time.Second)
		req2 := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req2.Header.Set("Authorization", "Bearer "+secret)
		if dec := store2.EvaluateRequest(req2); !dec.Allowed {
			t.Fatalf("req2 expected 200, got %+v", dec)
		} else if dec.Release != nil {
			dec.Release()
		}
		now = now.Add(time.Second)
		req3 := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req3.Header.Set("Authorization", "Bearer "+secret)
		if dec := store2.EvaluateRequest(req3); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("req3 expected 429, got %+v", dec)
		}
	})

	t.Run("afterMetaRenameBeforeStateRename interrupted epoch transition fails closed 503 pendingEpochReset until verified epoch>=2", func(t *testing.T) {
		now := baseNow
		dir := filepath.Join(t.TempDir(), "ingress-state")
		store1 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		if err := store1.Apply(makeSnapAt(now, 4, 1, "inst-c")); err != nil {
			t.Fatalf("Apply(4, 1): %v", err)
		}
		store1.durableState.setTestHooks(nil, func() error {
			return errors.New("injected crash after meta rename before state rename")
		}, nil, nil, nil)
		if err := store1.Apply(makeSnapAt(now, 1, 2, "inst-c")); err == nil {
			t.Fatal("expected injected error on Apply(1, 2)")
		}
		// Even live process immediately reflects pendingEpochReset + initFailed!
		if diag := store1.Diagnostics(); diag.DurableStateHealthy || !diag.DurablePendingEpochReset || !diag.DurableInitFailed {
			t.Fatalf("expected live pendingEpochReset diagnostics, got %+v", diag)
		}
		_ = store1.Close()

		store2 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		defer func() { _ = store2.Close() }()
		diag2 := store2.Diagnostics()
		if diag2.DurableStateHealthy || !diag2.DurablePendingEpochReset || !diag2.DurableInitFailed || diag2.DurableLedgerCorrupt || diag2.DurableMetaFailed {
			t.Fatalf("expected pendingEpochReset diagnostics at startup, got %+v", diag2)
		}
		// Regressed epoch=1 must be rejected!
		if err := store2.Apply(makeSnapAt(now, 99, 1, "inst-c")); err == nil {
			t.Fatal("expected epoch=1 rejected during pendingEpochReset at meta epoch=2")
		}
		// Verified epoch=3 recovers atomically (resetting quota-state.json cleanly and clearing pendingEpochReset)!
		if err := store2.Apply(makeSnapAt(now, 1, 3, "inst-c")); err != nil {
			t.Fatalf("Apply(1, 3) recovery failed: %v", err)
		}
		if diag := store2.Diagnostics(); !diag.DurableStateHealthy || diag.DurablePendingEpochReset || diag.DurableInitFailed || diag.RestoreEpoch != 3 {
			t.Fatalf("expected clean recovery after Apply(1, 3), got %+v", diag)
		}
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req.Header.Set("Authorization", "Bearer "+secret)
		if dec := store2.EvaluateRequest(req); !dec.Allowed {
			t.Fatalf("expected 200 after pendingEpochReset recovery, got %+v", dec)
		} else if dec.Release != nil {
			dec.Release()
		}
	})

	t.Run("afterStateRenameBeforeDirSync post-rename error latches persistUncertain + initFailed 503 while pre-rename write error refunds RPM", func(t *testing.T) {
		now := baseNow
		dir := filepath.Join(t.TempDir(), "ingress-state")
		store := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		defer func() { _ = store.Close() }()

		if err := store.Apply(makeSnapAt(now, 1, 1, "inst-d")); err != nil {
			t.Fatalf("Apply(1, 1): %v", err)
		}
		// 1) Pre-rename failure on request 1 must fail closed 503 AND refund the 1 RPM burst token!
		store.durableState.setTestHooks(nil, nil, func() error {
			return errors.New("pre-rename disk write aborted")
		}, nil, nil)
		reqPreFail := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		reqPreFail.Header.Set("Authorization", "Bearer "+secret)
		if dec := store.EvaluateRequest(reqPreFail); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 on pre-rename write failure, got %+v", dec)
		}
		// Clear hook: RPM burst (1) MUST have been refunded so request succeeds immediately without advancing clock!
		store.durableState.setTestHooks(nil, nil, nil, nil, nil)
		reqRefunded := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		reqRefunded.Header.Set("Authorization", "Bearer "+secret)
		if dec := store.EvaluateRequest(reqRefunded); !dec.Allowed {
			t.Fatalf("expected 200 after RPM refund following pre-rename 503, got %+v", dec)
		} else if dec.Release != nil {
			dec.Release()
		}

		// 2) Post-rename syncDir failure latches persistUncertain=true + initFailed=true + updates in-memory count to match disk!
		now = now.Add(time.Second)
		store.durableState.setTestHooks(nil, nil, nil, nil, func(string) error {
			return errors.New("simulated EIO on directory fsync")
		})
		reqPostFail := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		reqPostFail.Header.Set("Authorization", "Bearer "+secret)
		if dec := store.EvaluateRequest(reqPostFail); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 on post-rename syncDir error, got %+v", dec)
		}
		diagUncertain := store.Diagnostics()
		if diagUncertain.DurableStateHealthy || !diagUncertain.DurablePersistUncertain || !diagUncertain.DurableInitFailed || !strings.Contains(diagUncertain.DurableLastError, "EIO") {
			t.Fatalf("expected persistUncertain diagnostics, got %+v", diagUncertain)
		}
		// Verify in-memory entries updated to 2/2 matching replaced quota-state.json on disk!
		store.durableState.mu.Lock()
		cnt := store.durableState.entries[quotaCounterKey{scopeType: QuotaScopeTypeKey, scopeID: "key-dur", policyID: testPolicyID1, ruleID: testRuleID1}].count
		store.durableState.mu.Unlock()
		if cnt != 2 {
			t.Fatalf("expected in-memory durable count updated to 2 matching replaced file, got %d", cnt)
		}
		// Same-epoch snapshot keeps persistUncertain latched 503; explicit epoch bump after syncDir heals recovers cleanly!
		store.durableState.setTestHooks(nil, nil, nil, nil, nil)
		if err := store.Apply(makeSnapAt(now, 2, 1, "inst-d")); err != nil {
			t.Fatalf("Apply(2, 1): %v", err)
		}
		if diag := store.Diagnostics(); diag.DurableStateHealthy || !diag.DurablePersistUncertain {
			t.Fatalf("expected persistUncertain to stay latched on same epoch=1, got %+v", diag)
		}
		if err := store.Apply(makeSnapAt(now, 1, 2, "inst-d")); err != nil {
			t.Fatalf("Apply(1, 2) recovery: %v", err)
		}
		if diag := store.Diagnostics(); !diag.DurableStateHealthy || diag.DurablePersistUncertain || diag.DurableInitFailed {
			t.Fatalf("expected clean recovery after epoch=2 sync, got %+v", diag)
		}
	})

	t.Run("metaFailed never clears on restoreEpoch bump or scope change", func(t *testing.T) {
		now := baseNow
		dir := filepath.Join(t.TempDir(), "ingress-state")
		store1 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		if err := store1.Apply(makeSnapAt(now, 1, 1, "inst-e")); err != nil {
			t.Fatalf("Apply(1, 1): %v", err)
		}
		_ = store1.Close()
		if err := os.WriteFile(filepath.Join(dir, durablePolicyMetaFileName), []byte("{corrupt"), 0o600); err != nil {
			t.Fatal(err)
		}
		store2 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		defer func() { _ = store2.Close() }()
		if err := store2.Apply(makeSnapAt(now, 1, 99, "inst-new-scope")); err != nil {
			t.Fatalf("Apply(1, 99): %v", err)
		}
		diag := store2.Diagnostics()
		if diag.DurableStateHealthy || !diag.DurableMetaFailed || !diag.DurableInitFailed {
			t.Fatalf("metaFailed must NEVER clear on restoreEpoch bump or scope change, got %+v", diag)
		}
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req.Header.Set("Authorization", "Bearer "+secret)
		if dec := store2.EvaluateRequest(req); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 when metaFailed, got %+v", dec)
		}
	})
}

func TestR138706CapacityBudgetDiagnosticsAndIsolation(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_000_000_000)
	dir := filepath.Join(t.TempDir(), "ingress-state")
	durSecret := "sk-r138706-dur"
	rtSecret := "sk-r138706-rt"
	freeSecret := "sk-r138706-free"

	store := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
	defer func() { _ = store.Close() }()

	snap := PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-cap",
		Generation:     "gen-cap",
		Revision:       1,
		RestoreEpoch:   1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(4 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{
			{
				KeyID:     "key-dur",
				KeyDigest: HashAPIKey(durSecret),
				Lifecycle: KeyLifecycleActive,
				Traffic:   &KeyTrafficLimits{RPM: 60, Burst: 1},
				RequestQuota: &KeyRequestQuotaSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					Rules: []KeyRequestQuotaRule{
						{
							RuleID:      testRuleID1,
							Enforcement: QuotaEnforcementHard,
							Durability:  QuotaDurabilityCrashDurable,
							Limit:       100,
							Window:      QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 60_000, AnchorMs: 1_700_000_000_000},
						},
					},
				},
			},
			{
				KeyID:     "key-rt",
				KeyDigest: HashAPIKey(rtSecret),
				Lifecycle: KeyLifecycleActive,
				RequestQuota: &KeyRequestQuotaSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					Rules: []KeyRequestQuotaRule{
						{
							RuleID:      testRuleID2,
							Enforcement: QuotaEnforcementHard,
							Durability:  QuotaDurabilityRuntimeLocal,
							Limit:       100,
							Window:      QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 60_000, AnchorMs: 1_700_000_000_000},
						},
					},
				},
			},
			{
				KeyID:     "key-free",
				KeyDigest: HashAPIKey(freeSecret),
				Lifecycle: KeyLifecycleActive,
			},
		},
	}
	if err := store.Apply(snap); err != nil {
		t.Fatalf("Apply: %v", err)
	}

	ts := make([]int64, MaxHardRollingRequestLimit)
	for i := range ts {
		ts[i] = now.UnixMilli()
	}
	store.durableState.mu.Lock()
	for i := range 160 {
		ck := quotaCounterKey{
			scopeType: QuotaScopeTypeKey,
			scopeID:   fmt.Sprintf("synthetic-cap-%04d", i),
			policyID:  testPolicyID1,
			ruleID:    testRuleID2,
		}
		store.durableState.entries[ck] = &durableQuotaCounter{
			kind:       QuotaWindowKindRolling,
			durationMs: 30_000,
			timestamps: ts,
		}
	}
	store.durableState.mu.Unlock()

	// 1. Durable key fails 503 durable_quota_capacity_exceeded, increments counter, refunds RPM, does NOT set initFailed/ledgerCorrupt.
	reqDur := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	reqDur.Header.Set("Authorization", "Bearer "+durSecret)
	decDur := store.EvaluateRequest(reqDur)
	if decDur.Allowed || decDur.StatusCode != http.StatusServiceUnavailable || decDur.ErrorCode != "durable_quota_capacity_exceeded" {
		t.Fatalf("expected 503 durable_quota_capacity_exceeded, got %+v", decDur)
	}
	diag := store.Diagnostics()
	if diag.DurableCapacityExceededCount != 1 || diag.DurableStateMaxBytes != maxDurableQuotaStateBytes || diag.DurableInitFailed || diag.DurableLedgerCorrupt {
		t.Fatalf("unexpected diagnostics during capacity exceed: %+v", diag)
	}

	// 2. runtime_local-only and non-quota keys remain completely unaffected (200 OK)!
	for _, sec := range []string{rtSecret, freeSecret} {
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req.Header.Set("Authorization", "Bearer "+sec)
		if dec := store.EvaluateRequest(req); !dec.Allowed {
			t.Fatalf("key %s impacted by durable capacity exceeded: %+v", sec, dec)
		}
	}

	// 3. Advance clock past the 30s rolling window so expired synthetic entries are pruned automatically -> recovers to 200 OK!
	now = now.Add(31 * time.Second)
	reqRecover := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	reqRecover.Header.Set("Authorization", "Bearer "+durSecret)
	if dec := store.EvaluateRequest(reqRecover); !dec.Allowed {
		t.Fatalf("expected automatic recovery after rolling entries expired, got %+v", dec)
	}
	diagRec := store.Diagnostics()
	if !diagRec.DurableStateHealthy || diagRec.DurableStateBytes <= 0 || diagRec.DurableEntryCount != 1 || diagRec.DurableCapacityExceededCount != 1 {
		t.Fatalf("unexpected recovered diagnostics: %+v", diagRec)
	}
	encodedDiag, err := json.Marshal(diagRec)
	if err != nil {
		t.Fatalf("json.Marshal(Diagnostics): %v", err)
	}
	var rawDiag map[string]any
	if err := json.Unmarshal(encodedDiag, &rawDiag); err != nil {
		t.Fatalf("json.Unmarshal(Diagnostics): %v", err)
	}
	for _, field := range []string{
		"durableStateHealthy",
		"durableInitFailed",
		"durableMetaFailed",
		"durablePendingEpochReset",
		"durablePendingRevisionSync",
		"durableRollbackLatched",
		"durableLedgerCorrupt",
		"durableLastError",
		"durableStateBytes",
		"durableStateMaxBytes",
		"durableEntryCount",
		"durableCapacityExceededCount",
	} {
		if _, ok := rawDiag[field]; !ok {
			t.Fatalf("missing expected PolicyDiagnostics JSON field %q in %s", field, string(encodedDiag))
		}
	}
}

func TestR138707PersistedRollbackLatchAcrossRestart(t *testing.T) {
	t.Parallel()

	secret := "sk-r138707-rollback-latch-secret-0123456789abcdef"
	digest := HashAPIKey(secret)
	baseNow := time.Unix(1_700_000_000, 0).UTC()

	makeSnap := func(cur time.Time, rev int64, epoch uint64, limit int64) PolicySnapshot {
		return PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			Revision:       rev,
			InstallationID: "inst-r138707",
			Generation:     "gen-r138707",
			RestoreEpoch:   epoch,
			GeneratedAtMs:  cur.UnixMilli(),
			ExpiresAtMs:    cur.Add(5 * time.Minute).UnixMilli(),
			Keys: []PolicyKeyEntry{
				{
					KeyID:     "k-r138707",
					KeyDigest: digest,
					Lifecycle: KeyLifecycleActive,
					RequestQuota: &KeyRequestQuotaSpec{
						PolicyID:       testPolicyID1,
						PolicyRevision: rev,
						Rules: []KeyRequestQuotaRule{
							{
								RuleID:      testRuleID1,
								Enforcement: QuotaEnforcementHard,
								Window:      QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 60_000, AnchorMs: 1_700_000_000_000},
								Limit:       limit,
								Durability:  QuotaDurabilityCrashDurable,
							},
						},
					},
				},
			},
		}
	}

	readMetaFile := func(t *testing.T, dir string) durablePolicyMetaFile {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(dir, durablePolicyMetaFileName))
		if err != nil {
			t.Fatalf("read policy-meta.json: %v", err)
		}
		parsed, err := decodeDurablePolicyMetaFile(raw)
		if err != nil {
			t.Fatalf("decode policy-meta.json: %v", err)
		}
		return parsed
	}

	evalReq := func(s *PolicyStore) PolicyDecision {
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req.Header.Set("Authorization", "Bearer "+secret)
		dec := s.EvaluateRequest(req)
		if dec.Release != nil {
			dec.Release()
		}
		return dec
	}

	t.Run("rollback latch persists across same-epoch revisions and restarts and clears on higher epoch", func(t *testing.T) {
		now := baseNow
		dir := filepath.Join(t.TempDir(), "ingress-state")
		store1 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		if err := store1.Apply(makeSnap(now, 10, 2, 10)); err != nil {
			t.Fatalf("Apply(10, 2): %v", err)
		}
		if dec := evalReq(store1); !dec.Allowed {
			t.Fatalf("initial req denied: %+v", dec)
		}

		// Regress rev 10 -> rev 9 on epoch 2: latches 503 and persists rollbackLatchedEpoch=2.
		if err := store1.Apply(makeSnap(now, 9, 2, 10)); err == nil {
			t.Fatal("expected regressed rev 9 on epoch 2 to fail")
		}
		if diag := store1.Diagnostics(); !diag.DurableRollbackLatched || diag.DurableRollbackLatchedEpoch != 2 || diag.DurableStateHealthy {
			t.Fatalf("expected rollback latch on epoch 2 in diagnostics, got %+v", diag)
		}
		if dec := evalReq(store1); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 during rollback latch, got %+v", dec)
		}
		meta := readMetaFile(t, dir)
		if meta.RestoreEpoch != 2 || meta.LastAppliedRevision != 10 || meta.RollbackLatchedEpoch != 2 || meta.RollbackReason == "" {
			t.Fatalf("unexpected persisted rollback latch metadata: %+v", meta)
		}

		// Same-epoch rev 11 must stay latched 503 AND preserve rollbackLatchedEpoch=2 on disk.
		if err := store1.Apply(makeSnap(now, 11, 2, 10)); err != nil {
			t.Fatalf("same-epoch Apply(11, 2) failed: %v", err)
		}
		if dec := evalReq(store1); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 after same-epoch rev 11, got %+v", dec)
		}
		meta = readMetaFile(t, dir)
		if meta.RestoreEpoch != 2 || meta.LastAppliedRevision != 11 || meta.RollbackLatchedEpoch != 2 || meta.RollbackReason == "" {
			t.Fatalf("expected same-epoch rev 11 to preserve rollbackLatchedEpoch=2, got %+v", meta)
		}
		if err := store1.Close(); err != nil {
			t.Fatalf("store1.Close: %v", err)
		}

		// Restart process: latch MUST remain 503 across rev 11 and rev 12 on epoch 2!
		store2 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		defer func() { _ = store2.Close() }()
		if diag := store2.Diagnostics(); !diag.DurableRollbackLatched || diag.DurableRollbackLatchedEpoch != 2 || diag.DurableStateHealthy {
			t.Fatalf("expected persisted rollback latch immediately after restart, got %+v", diag)
		}
		if err := store2.Apply(makeSnap(now, 11, 2, 10)); err != nil {
			t.Fatalf("store2 Apply(11, 2): %v", err)
		}
		if dec := evalReq(store2); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 after restart Apply(11, 2), got %+v", dec)
		}
		if err := store2.Apply(makeSnap(now, 12, 2, 10)); err != nil {
			t.Fatalf("store2 Apply(12, 2): %v", err)
		}
		if dec := evalReq(store2); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 after restart Apply(12, 2), got %+v", dec)
		}
		meta = readMetaFile(t, dir)
		if meta.LastAppliedRevision != 12 || meta.RollbackLatchedEpoch != 2 || meta.RollbackReason == "" {
			t.Fatalf("expected rev 12 metadata to keep rollbackLatchedEpoch=2, got %+v", meta)
		}

		// Explicit restoreEpoch advancement (epoch 3 rev 1) unlocks 200 and clears persisted latch.
		if err := store2.Apply(makeSnap(now, 1, 3, 10)); err != nil {
			t.Fatalf("store2 Apply(1, 3): %v", err)
		}
		if diag := store2.Diagnostics(); diag.DurableRollbackLatched || diag.DurableRollbackLatchedEpoch != 0 || !diag.DurableStateHealthy || diag.RestoreEpoch != 3 {
			t.Fatalf("expected cleared rollback latch after epoch 3, got %+v", diag)
		}
		meta = readMetaFile(t, dir)
		if meta.RestoreEpoch != 3 || meta.LastAppliedRevision != 1 || meta.RollbackLatchedEpoch != 0 || meta.RollbackReason != "" {
			t.Fatalf("expected cleared rollback latch on disk after epoch 3, got %+v", meta)
		}
		if dec := evalReq(store2); !dec.Allowed {
			t.Fatalf("expected 200 after epoch 3 recovery, got %+v", dec)
		}
	})

	t.Run("partial metadata write failure on rollback latch (pre-rename and post-rename sync)", func(t *testing.T) {
		t.Run("pre-rename beforeMetaRename error retries on same-epoch refresh", func(t *testing.T) {
			now := baseNow
			dir := filepath.Join(t.TempDir(), "ingress-state")
			store1 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
			if err := store1.Apply(makeSnap(now, 10, 2, 10)); err != nil {
				t.Fatalf("Apply(10, 2): %v", err)
			}

			store1.durableState.setTestHooks(func() error {
				return errors.New("injected pre-rename meta failure")
			}, nil, nil, nil, nil)
			if err := store1.Apply(makeSnap(now, 9, 2, 10)); err == nil {
				t.Fatal("expected rollback Apply(9, 2) error")
			}

			diag := store1.Diagnostics()
			if !diag.DurableRollbackLatched || diag.DurableRollbackLatchedEpoch != 2 || !diag.DurableInitFailed || !diag.DurablePersistUncertain || diag.DurableStateHealthy {
				t.Fatalf("expected fail-closed initFailed+persistUncertain+rollbackLatched diagnostics, got %+v", diag)
			}
			if dec := evalReq(store1); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable {
				t.Fatalf("expected immediate 503 on pre-rename latch write failure, got %+v", dec)
			}

			// Disk clears: same-epoch refresh retries persisting policy-meta.json with rollbackLatchedEpoch=2,
			// while keeping initFailed and 503 until explicit restoreEpoch advancement.
			store1.durableState.setTestHooks(nil, nil, nil, nil, nil)
			if err := store1.Apply(makeSnap(now, 10, 2, 10)); err != nil {
				t.Fatalf("same-epoch retry Apply(10, 2) failed: %v", err)
			}
			meta := readMetaFile(t, dir)
			if meta.RollbackLatchedEpoch != 2 || meta.RollbackReason == "" {
				t.Fatalf("expected retried same-epoch Apply to persist rollbackLatchedEpoch=2, got %+v", meta)
			}
			if diag := store1.Diagnostics(); !diag.DurableInitFailed || !diag.DurablePersistUncertain || !diag.DurableRollbackLatched || diag.DurableStateHealthy {
				t.Fatalf("expected initFailed+rollbackLatched to remain on same epoch, got %+v", diag)
			}
			if dec := evalReq(store1); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable {
				t.Fatalf("expected 503 after retried same-epoch Apply, got %+v", dec)
			}
			_ = store1.Close()

			// Restarted store sees persisted latch and stays 503 until epoch=3.
			store2 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
			defer func() { _ = store2.Close() }()
			if diag := store2.Diagnostics(); !diag.DurableRollbackLatched || diag.DurableRollbackLatchedEpoch != 2 || diag.DurableStateHealthy {
				t.Fatalf("expected persisted latch after restart, got %+v", diag)
			}
			if err := store2.Apply(makeSnap(now, 10, 2, 10)); err != nil {
				t.Fatalf("store2 Apply(10, 2): %v", err)
			}
			if dec := evalReq(store2); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable {
				t.Fatalf("expected 503 on store2 epoch=2, got %+v", dec)
			}
			if err := store2.Apply(makeSnap(now, 1, 3, 10)); err != nil {
				t.Fatalf("store2 Apply(1, 3): %v", err)
			}
			if dec := evalReq(store2); !dec.Allowed {
				t.Fatalf("expected 200 after store2 epoch=3 recovery, got %+v", dec)
			}
		})

		t.Run("post-rename syncDirFn error keeps disk latch and fails closed until higher epoch", func(t *testing.T) {
			now := baseNow
			dir := filepath.Join(t.TempDir(), "ingress-state")
			store1 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
			if err := store1.Apply(makeSnap(now, 10, 2, 10)); err != nil {
				t.Fatalf("Apply(10, 2): %v", err)
			}

			store1.durableState.setTestHooks(nil, nil, nil, nil, func(string) error {
				return errors.New("injected post-rename syncDir error")
			})
			if err := store1.Apply(makeSnap(now, 9, 2, 10)); err == nil {
				t.Fatal("expected rollback Apply(9, 2) error")
			}

			diag := store1.Diagnostics()
			if !diag.DurableRollbackLatched || diag.DurableRollbackLatchedEpoch != 2 || !diag.DurableInitFailed || !diag.DurablePersistUncertain || diag.DurableStateHealthy {
				t.Fatalf("expected post-rename sync failure diagnostics, got %+v", diag)
			}
			meta := readMetaFile(t, dir)
			if meta.RollbackLatchedEpoch != 2 || meta.RollbackReason == "" {
				t.Fatalf("expected renamed policy-meta.json to already carry rollback latch, got %+v", meta)
			}
			if dec := evalReq(store1); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable {
				t.Fatalf("expected 503 on post-rename sync failure, got %+v", dec)
			}

			// Same-revision refresh (rev 10, epoch 2) MUST retry syncing d.dir even before revision increments!
			syncRetries := 0
			store1.durableState.setTestHooks(nil, nil, nil, nil, func(string) error {
				syncRetries++
				if syncRetries == 1 {
					return errors.New("injected post-rename syncDir retry error")
				}
				return nil
			})
			if err := store1.Apply(makeSnap(now, 10, 2, 10)); err == nil {
				t.Fatal("expected second same-revision Apply(10, 2) syncDir error")
			}
			if err := store1.Apply(makeSnap(now, 10, 2, 10)); err != nil {
				t.Fatalf("same-revision Apply(10, 2) retry failed after syncDir healed: %v", err)
			}
			if syncRetries != 2 {
				t.Fatalf("expected syncDirFn retried across both same-revision Apply(10, 2) calls, got %d calls", syncRetries)
			}
			if dec := evalReq(store1); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable {
				t.Fatalf("expected 503 after same-revision syncDir retry, got %+v", dec)
			}
			store1.durableState.setTestHooks(nil, nil, nil, nil, nil)
			if err := store1.Apply(makeSnap(now, 11, 2, 10)); err != nil {
				t.Fatalf("same-epoch Apply(11, 2) failed: %v", err)
			}
			if dec := evalReq(store1); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable {
				t.Fatalf("expected 503 on same-epoch rev 11, got %+v", dec)
			}
			if err := store1.Apply(makeSnap(now, 1, 3, 10)); err != nil {
				t.Fatalf("Apply(1, 3): %v", err)
			}
			if dec := evalReq(store1); !dec.Allowed {
				t.Fatalf("expected 200 after epoch=3 recovery, got %+v", dec)
			}
			_ = store1.Close()
		})
	})

	t.Run("same-epoch pendingEpochReset completion preserves rollback latch and long reason is bounded", func(t *testing.T) {
		now := baseNow
		dir := filepath.Join(t.TempDir(), "ingress-state")
		store1 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		if err := store1.Apply(makeSnap(now, 1, 3, 10)); err != nil {
			t.Fatalf("Apply(1, 3): %v", err)
		}
		store1.durableState.setTestHooks(nil, func() error {
			return errors.New("crash mid epoch 3->4")
		}, nil, nil, nil)
		if err := store1.Apply(makeSnap(now, 1, 4, 10)); err == nil {
			t.Fatal("expected epoch 4 mid-transition failure")
		}
		_ = store1.Close()

		store2 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		defer func() { _ = store2.Close() }()
		if diag := store2.Diagnostics(); !diag.DurablePendingEpochReset || !diag.DurableInitFailed {
			t.Fatalf("expected pendingEpochReset on startup, got %+v", diag)
		}
		// Rollback arrives while pendingEpochReset=true at epoch=4: latches epoch=4 on disk.
		if err := store2.Apply(makeSnap(now, 99, 3, 10)); err == nil {
			t.Fatal("expected epoch 3 rejected while epoch 4 pendingEpochReset active")
		}
		// Complete pendingEpochReset on SAME epoch=4 rev=2: must clear pendingEpochReset
		// while preserving rollbackLatchedEpoch=4 and staying 503 until epoch=5!
		if err := store2.Apply(makeSnap(now, 2, 4, 10)); err != nil {
			t.Fatalf("same-epoch Apply(2, 4) completion failed: %v", err)
		}
		diag := store2.Diagnostics()
		if diag.DurablePendingEpochReset || diag.DurableInitFailed || !diag.DurableRollbackLatched || diag.DurableRollbackLatchedEpoch != 4 || diag.DurableStateHealthy {
			t.Fatalf("expected rollback latch preserved after same-epoch pendingEpochReset completion, got %+v", diag)
		}
		meta := readMetaFile(t, dir)
		if meta.RollbackLatchedEpoch != 4 || meta.RollbackReason == "" {
			t.Fatalf("expected policy-meta.json to preserve rollbackLatchedEpoch=4, got %+v", meta)
		}
		if dec := evalReq(store2); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 after same-epoch pendingEpochReset completion with rollback latch, got %+v", dec)
		}

		// Verify encodeDurablePolicyMeta bounds long rollback reasons to 512 bytes.
		longReason := strings.Repeat("x", 2048)
		encoded, err := encodeDurablePolicyMeta("inst-r138707", "gen-r138707", 4, 2, now.UnixMilli(), now.UnixMilli(), 4, longReason)
		if err != nil {
			t.Fatalf("encodeDurablePolicyMeta: %v", err)
		}
		decoded, err := decodeDurablePolicyMetaFile(encoded)
		if err != nil {
			t.Fatalf("decodeDurablePolicyMetaFile: %v", err)
		}
		if len(decoded.RollbackReason) > maxPersistedRollbackReasonBytes {
			t.Fatalf("expected rollback reason truncated to <=%d bytes, got %d", maxPersistedRollbackReasonBytes, len(decoded.RollbackReason))
		}
	})

	t.Run("schema v1 backward compatibility and malformed rollback metadata rejection", func(t *testing.T) {
		t.Run("old schema v1 policy-meta.json without new fields loads cleanly", func(t *testing.T) {
			now := baseNow
			dir := filepath.Join(t.TempDir(), "ingress-state")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatalf("mkdir: %v", err)
			}
			oldMeta := []byte(`{"schemaVersion":1,"installationId":"inst-r138707","generation":"gen-r138707","restoreEpoch":2,"lastAppliedRevision":1,"updatedAtMs":1700000000000}` + "\n")
			oldState := []byte(`{"schemaVersion":1,"installationId":"inst-r138707","generation":"gen-r138707","restoreEpoch":2,"lastAppliedRevision":1,"updatedAtMs":1700000000000,"entries":[]}` + "\n")
			if err := os.WriteFile(filepath.Join(dir, durablePolicyMetaFileName), oldMeta, 0o600); err != nil {
				t.Fatalf("write meta: %v", err)
			}
			if err := os.WriteFile(filepath.Join(dir, durableQuotaStateFileName), oldState, 0o600); err != nil {
				t.Fatalf("write state: %v", err)
			}
			store := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
			defer func() { _ = store.Close() }()
			if diag := store.Diagnostics(); !diag.DurableStateHealthy || diag.DurableMetaFailed || diag.DurableRollbackLatched || diag.RestoreEpoch != 2 {
				t.Fatalf("expected healthy load of schema v1 metadata, got %+v", diag)
			}
			if err := store.Apply(makeSnap(now, 1, 2, 10)); err != nil {
				t.Fatalf("Apply(1, 2): %v", err)
			}
			if dec := evalReq(store); !dec.Allowed {
				t.Fatalf("expected 200 on schema v1 metadata, got %+v", dec)
			}
		})

		t.Run("malformed rollbackLatchedEpoch > restoreEpoch rejected as metaFailed", func(t *testing.T) {
			now := baseNow
			dir := filepath.Join(t.TempDir(), "ingress-state")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatalf("mkdir: %v", err)
			}
			badMeta := []byte(`{"schemaVersion":1,"installationId":"inst-r138707","generation":"gen-r138707","restoreEpoch":2,"lastAppliedRevision":1,"updatedAtMs":1700000000000,"rollbackLatchedEpoch":5,"rollbackReason":"bad"}` + "\n")
			goodState := []byte(`{"schemaVersion":1,"installationId":"inst-r138707","generation":"gen-r138707","restoreEpoch":2,"lastAppliedRevision":1,"updatedAtMs":1700000000000,"entries":[]}` + "\n")
			if err := os.WriteFile(filepath.Join(dir, durablePolicyMetaFileName), badMeta, 0o600); err != nil {
				t.Fatalf("write meta: %v", err)
			}
			if err := os.WriteFile(filepath.Join(dir, durableQuotaStateFileName), goodState, 0o600); err != nil {
				t.Fatalf("write state: %v", err)
			}
			store := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
			defer func() { _ = store.Close() }()
			if diag := store.Diagnostics(); !diag.DurableMetaFailed || !diag.DurableInitFailed || diag.DurableStateHealthy {
				t.Fatalf("expected metaFailed+initFailed for rollbackLatchedEpoch>restoreEpoch, got %+v", diag)
			}
			if err := store.Apply(makeSnap(now, 1, 99, 10)); err != nil {
				t.Fatalf("Apply(1, 99): %v", err)
			}
			if dec := evalReq(store); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable {
				t.Fatalf("expected fail-closed 503 on metaFailed even after epoch bump, got %+v", dec)
			}
		})

		t.Run("malformed rollbackReason without rollbackLatchedEpoch and negative clockHighWaterMs rejected", func(t *testing.T) {
			if _, err := decodeDurablePolicyMetaFile([]byte(`{"schemaVersion":1,"installationId":"inst","restoreEpoch":1,"lastAppliedRevision":1,"updatedAtMs":10,"rollbackReason":"orphan"}`)); err == nil {
				t.Fatal("expected error for rollbackReason without rollbackLatchedEpoch")
			}
			if _, err := decodeDurablePolicyMetaFile([]byte(`{"schemaVersion":1,"installationId":"inst","restoreEpoch":1,"lastAppliedRevision":1,"updatedAtMs":10,"clockHighWaterMs":-1}`)); err == nil {
				t.Fatal("expected error for negative clockHighWaterMs in policy-meta.json")
			}
			if _, err := decodeDurableQuotaStateFile([]byte(`{"schemaVersion":1,"installationId":"inst","restoreEpoch":1,"lastAppliedRevision":1,"updatedAtMs":10,"clockHighWaterMs":-1,"entries":[]}`)); err == nil {
				t.Fatal("expected error for negative clockHighWaterMs in quota-state.json")
			}
		})
	})
}

func TestR138708ClockHighWaterAcrossPruneAndRestart(t *testing.T) {
	t.Parallel()

	secretA := "sk-r138708-key-a-secret-0123456789abcdef0123"
	secretB := "sk-r138708-key-b-secret-0123456789abcdef0123"
	digestA := HashAPIKey(secretA)
	digestB := HashAPIKey(secretB)

	makeTwoKeySnap := func(cur time.Time, rev int64, epoch uint64, durability string, win QuotaWindowSpec) PolicySnapshot {
		rq := &KeyRequestQuotaSpec{
			PolicyID:       testPolicyID1,
			PolicyRevision: rev,
			Rules: []KeyRequestQuotaRule{
				{
					RuleID:      testRuleID1,
					Enforcement: QuotaEnforcementHard,
					Window:      win,
					Limit:       1,
					Durability:  durability,
				},
			},
		}
		return PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			Revision:       rev,
			InstallationID: "inst-r138708",
			Generation:     "gen-r138708",
			RestoreEpoch:   epoch,
			GeneratedAtMs:  cur.UnixMilli(),
			ExpiresAtMs:    cur.Add(5 * time.Minute).UnixMilli(),
			Keys: []PolicyKeyEntry{
				{KeyID: "key-a", KeyDigest: digestA, Lifecycle: KeyLifecycleActive, RequestQuota: rq},
				{KeyID: "key-b", KeyDigest: digestB, Lifecycle: KeyLifecycleActive, RequestQuota: rq},
			},
		}
	}

	sendReq := func(s *PolicyStore, sec string) PolicyDecision {
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req.Header.Set("Authorization", "Bearer "+sec)
		dec := s.EvaluateRequest(req)
		if dec.Release != nil {
			dec.Release()
		}
		return dec
	}

	readStateFile := func(t *testing.T, dir string) durableQuotaStateFile {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(dir, durableQuotaStateFileName))
		if err != nil {
			t.Fatalf("read quota-state.json: %v", err)
		}
		parsed, err := decodeDurableQuotaStateFile(raw)
		if err != nil {
			t.Fatalf("decode quota-state.json: %v", err)
		}
		return parsed
	}

	runWindowRegressionCase := func(
		t *testing.T,
		durability string,
		win QuotaWindowSpec,
		w1Time, w2Time, w3Time time.Time,
		w1EndMs int64,
		w2StartMs int64,
		pruneMode string, // "keyB" | "refresh" | "startup"
	) {
		t.Helper()
		if durability == QuotaDurabilityRuntimeLocal && pruneMode == "startup" {
			return
		}
		now := w1Time
		var dir string
		opts := func(clk *time.Time) []PolicyStoreOption {
			o := []PolicyStoreOption{
				WithPolicyClock(func() time.Time { return *clk }),
				WithPolicyFailClosedOnUnknown(true),
			}
			if durability == QuotaDurabilityCrashDurable {
				o = append(o, WithDurableStateDir(dir))
			}
			return o
		}
		if durability == QuotaDurabilityCrashDurable {
			dir = filepath.Join(t.TempDir(), "ingress-state")
		}
		store := NewPolicyStore(nil, opts(&now)...)
		closed := false
		defer func() {
			if !closed {
				_ = store.Close()
			}
		}()

		nextRev := int64(1)
		if err := store.Apply(makeTwoKeySnap(now, nextRev, 1, durability, win)); err != nil {
			t.Fatalf("Apply(rev=%d): %v", nextRev, err)
		}

		// Exhaust Key A in W1.
		if dec := sendReq(store, secretA); !dec.Allowed {
			t.Fatalf("Key A W1 req1 denied: %+v", dec)
		}
		if dec := sendReq(store, secretA); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("Key A W1 req2 expected 429, got %+v", dec)
		}
		totalAdmittedW1W2 := 1

		// Advance clock to W2 and trigger pruning.
		now = w2Time
		switch pruneMode {
		case "keyB":
			if dec := sendReq(store, secretB); !dec.Allowed {
				t.Fatalf("Key B W2 req denied: %+v", dec)
			}
			if durability == QuotaDurabilityCrashDurable {
				st := readStateFile(t, dir)
				if st.ClockHighWaterMs < w2Time.UnixMilli() || st.ClockHighWaterMs < w1EndMs {
					t.Fatalf("expected quota-state.json ClockHighWaterMs >= %d (>= %d), got %+v", w2Time.UnixMilli(), w1EndMs, st)
				}
				for _, e := range st.Entries {
					if e.KeyID == "key-a" {
						t.Fatalf("expected Key A W1 entry pruned by Key B commit, found %+v", e)
					}
				}
			}
		case "refresh":
			nextRev++
			if err := store.Apply(makeTwoKeySnap(now, nextRev, 1, durability, win)); err != nil {
				t.Fatalf("snapshot refresh Apply(rev=%d) at W2: %v", nextRev, err)
			}
			if durability == QuotaDurabilityCrashDurable {
				st := readStateFile(t, dir)
				if st.ClockHighWaterMs < w2Time.UnixMilli() || st.ClockHighWaterMs < w1EndMs || len(st.Entries) != 0 {
					t.Fatalf("expected snapshot refresh prune and ClockHighWaterMs >= W2, got %+v", st)
				}
			}
		case "startup":
			_ = store.Close()
			closed = true
			store = NewPolicyStore(nil, opts(&now)...)
			closed = false
			if diag := store.Diagnostics(); diag.DurableEntryCount != 0 || !diag.DurableStateHealthy {
				t.Fatalf("expected startup initLocked(W2) to prune Key A W1, got %+v", diag)
			}
			// Persist rev=2 at W2 so a subsequent restart at rolled-back W1 still sees W2 HWM on disk.
			nextRev++
			if err := store.Apply(makeTwoKeySnap(now, nextRev, 1, durability, win)); err != nil {
				t.Fatalf("Apply(rev=%d) after startup prune: %v", nextRev, err)
			}
		default:
			t.Fatalf("unknown pruneMode %q", pruneMode)
		}

		// Roll host clock back to W1!
		now = w1Time

		// In-process: Key A must evaluate in W2 (NEVER re-acquire W1 quota).
		decW2 := sendReq(store, secretA)
		if !decW2.Allowed {
			t.Fatalf("expected Key A to get single W2 slot at rolled-back W1 clock, got %+v", decW2)
		}
		totalAdmittedW1W2++
		decBlocked := sendReq(store, secretA)
		if decBlocked.Allowed || decBlocked.StatusCode != http.StatusTooManyRequests || decBlocked.WindowStartMs != w2StartMs {
			t.Fatalf("expected 429 in W2 (windowStartMs=%d) even at rolled-back W1 clock, got %+v", w2StartMs, decBlocked)
		}

		// For crash_durable: restart at rolled-back W1 clock and verify W2 remains exhausted!
		if durability == QuotaDurabilityCrashDurable {
			_ = store.Close()
			closed = true
			store = NewPolicyStore(nil, opts(&now)...)
			closed = false
			if err := store.Apply(makeTwoKeySnap(now, nextRev, 1, durability, win)); err != nil {
				t.Fatalf("restarted Apply at rolled-back W1: %v", err)
			}
			decRestart := sendReq(store, secretA)
			if decRestart.Allowed || decRestart.StatusCode != http.StatusTooManyRequests || decRestart.WindowStartMs != w2StartMs {
				t.Fatalf("expected 429 in W2 after restart at rolled-back W1 clock, got %+v", decRestart)
			}
		}

		// Return clock to real W2: Key A must remain exhausted (total across W1+W2 strictly bounded at 2).
		now = w2Time
		if decRealW2 := sendReq(store, secretA); decRealW2.Allowed || decRealW2.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("expected 429 on returning to real W2 (total W1+W2=%d), got %+v", totalAdmittedW1W2, decRealW2)
		}
		if totalAdmittedW1W2 != 2 {
			t.Fatalf("expected total across W1+W2 == 2, got %d", totalAdmittedW1W2)
		}

		// Normal forward progression into W3 releases fresh W3 quota.
		now = w3Time
		nextRev++
		if err := store.Apply(makeTwoKeySnap(now, nextRev, 1, durability, win)); err != nil {
			t.Fatalf("Apply(rev=%d) at W3: %v", nextRev, err)
		}
		if decW3 := sendReq(store, secretA); !decW3.Allowed {
			t.Fatalf("expected fresh W3 quota on normal forward progression, got %+v", decW3)
		}
		if decW3Dup := sendReq(store, secretA); decW3Dup.Allowed || decW3Dup.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("expected 429 on 2nd W3 req, got %+v", decW3Dup)
		}
	}

	t.Run("fixed window across runtime_local and crash_durable", func(t *testing.T) {
		w1 := time.Unix(1_700_000_010, 0).UTC() // [1_700_000_000s, 1_700_000_060s)
		w2 := time.Unix(1_700_000_070, 0).UTC() // [1_700_000_060s, 1_700_000_120s)
		w3 := time.Unix(1_700_000_130, 0).UTC() // [1_700_000_120s, 1_700_000_180s)
		win := QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 60_000, AnchorMs: 1_700_000_000_000}
		w1EndMs := int64(1_700_000_060_000)
		w2StartMs := int64(1_700_000_060_000)

		for _, dur := range []string{QuotaDurabilityRuntimeLocal, QuotaDurabilityCrashDurable} {
			for _, mode := range []string{"keyB", "refresh", "startup"} {
				if dur == QuotaDurabilityRuntimeLocal && mode == "startup" {
					continue
				}
				t.Run(dur+"/"+mode, func(t *testing.T) {
					runWindowRegressionCase(t, dur, win, w1, w2, w3, w1EndMs, w2StartMs, mode)
				})
			}
		}
	})

	t.Run("calendar windows (Asia/Shanghai and America/New_York)", func(t *testing.T) {
		shLoc := mustLoadLoc(t, "Asia/Shanghai")
		shAnchor := time.Date(2026, 3, 1, 0, 0, 0, 0, shLoc)
		shW1 := time.Date(2026, 3, 10, 23, 58, 0, 0, shLoc)
		shW2 := time.Date(2026, 3, 11, 0, 1, 0, 0, shLoc)
		shW3 := time.Date(2026, 3, 12, 0, 1, 0, 0, shLoc)
		shWin := QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 24 * 60 * 60 * 1000, AnchorMs: shAnchor.UnixMilli(), Timezone: "Asia/Shanghai"}
		shW2Start := time.Date(2026, 3, 11, 0, 0, 0, 0, shLoc).UnixMilli()

		nyLoc := mustLoadLoc(t, "America/New_York")
		nyAnchor := time.Date(2026, 2, 1, 0, 0, 0, 0, nyLoc)
		nyW1 := time.Date(2026, 2, 28, 23, 58, 0, 0, nyLoc)
		nyW2 := time.Date(2026, 3, 1, 0, 1, 0, 0, nyLoc)
		nyW3 := time.Date(2026, 4, 1, 0, 1, 0, 0, nyLoc)
		nyWin := QuotaWindowSpec{Kind: QuotaWindowKindFixed, CalendarMonths: 1, AnchorMs: nyAnchor.UnixMilli(), Timezone: "America/New_York"}
		nyW2Start := time.Date(2026, 3, 1, 0, 0, 0, 0, nyLoc).UnixMilli()

		for _, dur := range []string{QuotaDurabilityRuntimeLocal, QuotaDurabilityCrashDurable} {
			for _, mode := range []string{"keyB", "refresh", "startup"} {
				if dur == QuotaDurabilityRuntimeLocal && mode == "startup" {
					continue
				}
				t.Run("Asia_Shanghai/"+dur+"/"+mode, func(t *testing.T) {
					runWindowRegressionCase(t, dur, shWin, shW1, shW2, shW3, shW2Start, shW2Start, mode)
				})
				t.Run("America_New_York/"+dur+"/"+mode, func(t *testing.T) {
					runWindowRegressionCase(t, dur, nyWin, nyW1, nyW2, nyW3, nyW2Start, nyW2Start, mode)
				})
			}
		}
	})

	t.Run("rolling window stamps at effectiveNowMs and prevents early expiry", func(t *testing.T) {
		win := QuotaWindowSpec{Kind: QuotaWindowKindRolling, DurationMs: 60_000}
		t1 := time.Unix(1_700_000_010, 0).UTC()
		t2 := t1.Add(65 * time.Second) // t1 expired (65s > 60s)
		rollbackT3 := t1.Add(15 * time.Second)
		earlyCheckT4 := t2.Add(30 * time.Second) // 75s after rollbackT3, only 30s after t2!
		releaseT5 := t2.Add(60 * time.Second)    // 60s after t2 -> naturally expires

		for _, dur := range []string{QuotaDurabilityRuntimeLocal, QuotaDurabilityCrashDurable} {
			for _, mode := range []string{"keyB", "refresh"} {
				t.Run(dur+"/"+mode, func(t *testing.T) {
					now := t1
					var dir string
					makeOpts := func(clk *time.Time) []PolicyStoreOption {
						o := []PolicyStoreOption{
							WithPolicyClock(func() time.Time { return *clk }),
							WithPolicyFailClosedOnUnknown(true),
						}
						if dur == QuotaDurabilityCrashDurable {
							o = append(o, WithDurableStateDir(dir))
						}
						return o
					}
					if dur == QuotaDurabilityCrashDurable {
						dir = filepath.Join(t.TempDir(), "ingress-state")
					}
					store := NewPolicyStore(nil, makeOpts(&now)...)
					closed := false
					defer func() {
						if !closed {
							_ = store.Close()
						}
					}()
					if err := store.Apply(makeTwoKeySnap(now, 1, 1, dur, win)); err != nil {
						t.Fatalf("Apply(rev=1): %v", err)
					}
					if dec := sendReq(store, secretA); !dec.Allowed {
						t.Fatalf("t1 req1 denied: %+v", dec)
					}
					if dec := sendReq(store, secretA); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests {
						t.Fatalf("t1 req2 expected 429, got %+v", dec)
					}

					now = t2
					if mode == "keyB" {
						if dec := sendReq(store, secretB); !dec.Allowed {
							t.Fatalf("Key B at t2 denied: %+v", dec)
						}
					} else {
						if err := store.Apply(makeTwoKeySnap(now, 2, 1, dur, win)); err != nil {
							t.Fatalf("Apply(rev=2) at t2: %v", err)
						}
					}
					if dur == QuotaDurabilityCrashDurable {
						st := readStateFile(t, dir)
						if st.ClockHighWaterMs < t2.UnixMilli() {
							t.Fatalf("expected persisted ClockHighWaterMs >= %d, got %+v", t2.UnixMilli(), st)
						}
						for _, e := range st.Entries {
							if e.KeyID == "key-a" {
								t.Fatalf("expected Key A rolling entry pruned at t2, found %+v", e)
							}
						}
					}

					// Roll back clock to rollbackT3 (< t2) and send Key A request.
					now = rollbackT3
					if dec := sendReq(store, secretA); !dec.Allowed {
						t.Fatalf("Key A first post-expiry request at rolled-back clock denied: %+v", dec)
					}
					if dur == QuotaDurabilityCrashDurable {
						st := readStateFile(t, dir)
						var foundKeyA *durableQuotaCounterRecord
						for i := range st.Entries {
							if st.Entries[i].KeyID == "key-a" {
								foundKeyA = &st.Entries[i]
								break
							}
						}
						if foundKeyA == nil || len(foundKeyA.Timestamps) != 1 || foundKeyA.Timestamps[0] < t2.UnixMilli() {
							t.Fatalf("expected Key A rolling timestamp stamped at effectiveNowMs >= %d (not rolled-back %d), got %+v", t2.UnixMilli(), rollbackT3.UnixMilli(), foundKeyA)
						}
					}
					if dec := sendReq(store, secretA); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests {
						t.Fatalf("expected 429 for Key A 2nd req at rolled-back clock, got %+v", dec)
					}

					if dur == QuotaDurabilityCrashDurable {
						_ = store.Close()
						closed = true
						store = NewPolicyStore(nil, makeOpts(&now)...)
						closed = false
						rev := int64(1)
						if mode == "refresh" {
							rev = 2
						}
						if err := store.Apply(makeTwoKeySnap(now, rev, 1, dur, win)); err != nil {
							t.Fatalf("restarted Apply at rollbackT3: %v", err)
						}
						if dec := sendReq(store, secretA); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests {
							t.Fatalf("expected 429 after restart at rollbackT3, got %+v", dec)
						}
					}

					// Early expiry check at t2+30s: MUST still return 429!
					now = earlyCheckT4
					if dec := sendReq(store, secretA); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests {
						t.Fatalf("expected 429 at earlyCheckT4 (no early expiry from rolled-back stamp), got %+v", dec)
					}

					// Normal forward progression to t2+60s: naturally expires and admits 200!
					now = releaseT5
					if dec := sendReq(store, secretA); !dec.Allowed {
						t.Fatalf("expected 200 at releaseT5 after 60s from effectiveNowMs, got %+v", dec)
					}
				})
			}
		}
	})

	t.Run("explicit restoreEpoch advancement resets clockHighWaterMs as NTP-recovery escape hatch", func(t *testing.T) {
		w1 := time.Unix(1_700_000_010, 0).UTC()
		w2 := time.Unix(1_700_000_070, 0).UTC()
		win := QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 60_000, AnchorMs: 1_700_000_000_000}

		for _, dur := range []string{QuotaDurabilityRuntimeLocal, QuotaDurabilityCrashDurable} {
			t.Run(dur, func(t *testing.T) {
				now := w2
				var opts []PolicyStoreOption
				opts = append(opts, WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
				var dir string
				if dur == QuotaDurabilityCrashDurable {
					dir = filepath.Join(t.TempDir(), "ingress-state")
					opts = append(opts, WithDurableStateDir(dir))
				}
				store := NewPolicyStore(nil, opts...)
				defer func() { _ = store.Close() }()

				if err := store.Apply(makeTwoKeySnap(now, 1, 1, dur, win)); err != nil {
					t.Fatalf("Apply(rev=1, epoch=1): %v", err)
				}
				if dec := sendReq(store, secretA); !dec.Allowed {
					t.Fatalf("W2 req denied: %+v", dec)
				}
				// Roll back to W1 and bump restoreEpoch 1 -> 2: resets clockHighWaterMs to W1!
				now = w1
				if err := store.Apply(makeTwoKeySnap(now, 1, 2, dur, win)); err != nil {
					t.Fatalf("Apply(rev=1, epoch=2): %v", err)
				}
				if dec := sendReq(store, secretA); !dec.Allowed {
					t.Fatalf("expected W1 quota after epoch=2 NTP-recovery reset, got %+v", dec)
				}
				if dec2 := sendReq(store, secretA); dec2.Allowed || dec2.StatusCode != http.StatusTooManyRequests || dec2.WindowStartMs != 1_700_000_000_000 {
					t.Fatalf("expected 429 in W1 (windowStartMs=1700000000000) after epoch=2 reset, got %+v", dec2)
				}
				if dur == QuotaDurabilityCrashDurable {
					st := readStateFile(t, dir)
					if st.ClockHighWaterMs != w1.UnixMilli() {
						t.Fatalf("expected ClockHighWaterMs reset to %d on epoch=2, got %d", w1.UnixMilli(), st.ClockHighWaterMs)
					}
				}
				now = w2
				if decW2 := sendReq(store, secretA); !decW2.Allowed {
					t.Fatalf("expected fresh W2 quota when advancing from W1 after epoch=2 reset, got %+v", decW2)
				}
			})
		}
	})

	t.Run("same-epoch pendingEpochReset completion does not regress PolicyStore clockHighWaterMs", func(t *testing.T) {
		w1 := time.Unix(1_700_000_010, 0).UTC() // [1_700_000_000s, 1_700_000_060s)
		w2 := time.Unix(1_700_000_070, 0).UTC() // [1_700_000_060s, 1_700_000_120s)
		w3 := time.Unix(1_700_000_130, 0).UTC() // [1_700_000_120s, 1_700_000_180s)
		w2StartMs := int64(1_700_000_060_000)
		win := QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 60_000, AnchorMs: 1_700_000_000_000}

		makeDualSnap := func(cur time.Time, rev int64, epoch uint64) PolicySnapshot {
			return PolicySnapshot{
				SchemaVersion:  PolicySnapshotSchemaVersion,
				Revision:       rev,
				InstallationID: "inst-r138708-epoch-reset",
				Generation:     "gen-r138708-epoch-reset",
				RestoreEpoch:   epoch,
				GeneratedAtMs:  cur.UnixMilli(),
				ExpiresAtMs:    cur.Add(5 * time.Minute).UnixMilli(),
				Keys: []PolicyKeyEntry{
					{
						KeyID:     "key-a",
						KeyDigest: digestA,
						Lifecycle: KeyLifecycleActive,
						RequestQuota: &KeyRequestQuotaSpec{
							PolicyID:       testPolicyID1,
							PolicyRevision: rev,
							Rules: []KeyRequestQuotaRule{{
								RuleID:      testRuleID1,
								Enforcement: QuotaEnforcementHard,
								Window:      win,
								Limit:       1,
								Durability:  QuotaDurabilityRuntimeLocal,
							}},
						},
					},
					{
						KeyID:     "key-b",
						KeyDigest: digestB,
						Lifecycle: KeyLifecycleActive,
						RequestQuota: &KeyRequestQuotaSpec{
							PolicyID:       testPolicyID1,
							PolicyRevision: rev,
							Rules: []KeyRequestQuotaRule{{
								RuleID:      testRuleID1,
								Enforcement: QuotaEnforcementHard,
								Window:      win,
								Limit:       1,
								Durability:  QuotaDurabilityCrashDurable,
							}},
						},
					},
				},
			}
		}

		now := w2
		dir := filepath.Join(t.TempDir(), "ingress-state")
		store1 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		if err := store1.Apply(makeDualSnap(now, 1, 3)); err != nil {
			t.Fatalf("store1 Apply(1, 3): %v", err)
		}
		store1.durableState.setTestHooks(nil, func() error {
			return errors.New("simulated interrupted epoch 3->4 after meta rename")
		}, nil, nil, nil)
		if err := store1.Apply(makeDualSnap(now, 1, 4)); err == nil {
			t.Fatal("expected store1 Apply(1, 4) interruption error")
		}
		_ = store1.Close()

		// Roll host clock back to W1 and restart.
		now = w1
		store2 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		defer func() { _ = store2.Close() }()
		if diag := store2.Diagnostics(); !diag.DurablePendingEpochReset || !diag.DurableInitFailed {
			t.Fatalf("expected pendingEpochReset at startup, got %+v", diag)
		}
		if err := store2.Apply(makeDualSnap(now, 1, 4)); err != nil {
			t.Fatalf("store2 Apply(1, 4) same-epoch completion failed: %v", err)
		}
		if hwm := store2.clockHighWaterMs.Load(); hwm < w2.UnixMilli() {
			t.Fatalf("expected PolicyStore.clockHighWaterMs >= %d after same-epoch pendingEpochReset completion, got %d", w2.UnixMilli(), hwm)
		}

		// Both runtime_local (key-a) and crash_durable (key-b) must evaluate in W2, NOT W1!
		for _, tc := range []struct {
			name   string
			secret string
		}{
			{name: "runtime_local", secret: secretA},
			{name: "crash_durable", secret: secretB},
		} {
			if dec := sendReq(store2, tc.secret); !dec.Allowed {
				t.Fatalf("%s req1 at rolled-back clock denied: %+v", tc.name, dec)
			}
			if dec := sendReq(store2, tc.secret); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests || dec.WindowStartMs != w2StartMs {
				t.Fatalf("%s req2 expected 429 in W2 (windowStartMs=%d), got %+v", tc.name, w2StartMs, dec)
			}
		}

		// Advancing to real W2 must NOT allow double admission!
		now = w2
		for _, tc := range []struct {
			name   string
			secret string
		}{
			{name: "runtime_local", secret: secretA},
			{name: "crash_durable", secret: secretB},
		} {
			if dec := sendReq(store2, tc.secret); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests || dec.WindowStartMs != w2StartMs {
				t.Fatalf("%s at real W2 expected 429 without double admission, got %+v", tc.name, dec)
			}
		}

		// Normal forward progression to W3 releases fresh W3 quota for both.
		now = w3
		for _, tc := range []struct {
			name   string
			secret string
		}{
			{name: "runtime_local", secret: secretA},
			{name: "crash_durable", secret: secretB},
		} {
			if dec := sendReq(store2, tc.secret); !dec.Allowed {
				t.Fatalf("%s at W3 expected 200, got %+v", tc.name, dec)
			}
		}
	})

	t.Run("in-process same-epoch pendingEpochReset completion preserves clockHighWaterMs for runtime_local", func(t *testing.T) {
		w1 := time.Unix(1_700_000_010, 0).UTC() // [1_700_000_000s, 1_700_000_060s)
		w2 := time.Unix(1_700_000_070, 0).UTC() // [1_700_000_060s, 1_700_000_120s)
		w3 := time.Unix(1_700_000_130, 0).UTC() // [1_700_000_120s, 1_700_000_180s)
		w2StartMs := int64(1_700_000_060_000)
		win := QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 60_000, AnchorMs: 1_700_000_000_000}

		makeDualSnap := func(cur time.Time, rev int64, epoch uint64) PolicySnapshot {
			return PolicySnapshot{
				SchemaVersion:  PolicySnapshotSchemaVersion,
				Revision:       rev,
				InstallationID: "inst-r138708-inproc-reset",
				Generation:     "gen-r138708-inproc-reset",
				RestoreEpoch:   epoch,
				GeneratedAtMs:  cur.UnixMilli(),
				ExpiresAtMs:    cur.Add(5 * time.Minute).UnixMilli(),
				Keys: []PolicyKeyEntry{
					{
						KeyID:     "key-a",
						KeyDigest: digestA,
						Lifecycle: KeyLifecycleActive,
						RequestQuota: &KeyRequestQuotaSpec{
							PolicyID:       testPolicyID1,
							PolicyRevision: rev,
							Rules: []KeyRequestQuotaRule{{
								RuleID:      testRuleID1,
								Enforcement: QuotaEnforcementHard,
								Window:      win,
								Limit:       1,
								Durability:  QuotaDurabilityRuntimeLocal,
							}},
						},
					},
					{
						KeyID:     "key-b",
						KeyDigest: digestB,
						Lifecycle: KeyLifecycleActive,
						RequestQuota: &KeyRequestQuotaSpec{
							PolicyID:       testPolicyID1,
							PolicyRevision: rev,
							Rules: []KeyRequestQuotaRule{{
								RuleID:      testRuleID1,
								Enforcement: QuotaEnforcementHard,
								Window:      win,
								Limit:       1,
								Durability:  QuotaDurabilityCrashDurable,
							}},
						},
					},
				},
			}
		}

		now := w2
		dir := filepath.Join(t.TempDir(), "ingress-state")
		store := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		defer func() { _ = store.Close() }()

		if err := store.Apply(makeDualSnap(now, 1, 3)); err != nil {
			t.Fatalf("Apply(1, 3): %v", err)
		}
		if dec := sendReq(store, secretA); !dec.Allowed {
			t.Fatalf("initial W2 runtime_local req denied: %+v", dec)
		}

		store.durableState.setTestHooks(nil, func() error {
			return errors.New("simulated interrupted epoch 3->4 after meta rename")
		}, nil, nil, nil)
		if err := store.Apply(makeDualSnap(now, 1, 4)); err == nil {
			t.Fatal("expected Apply(1, 4) interruption error")
		}
		store.durableState.setTestHooks(nil, nil, nil, nil, nil)

		// Roll host clock back to W1 in-process (prev is still epoch=3!) and complete epoch=4.
		now = w1
		if err := store.Apply(makeDualSnap(now, 1, 4)); err != nil {
			t.Fatalf("in-process same-epoch pendingEpochReset completion failed: %v", err)
		}
		if hwm := store.clockHighWaterMs.Load(); hwm < w2.UnixMilli() {
			t.Fatalf("expected PolicyStore.clockHighWaterMs >= %d after in-process pendingEpochReset completion, got %d", w2.UnixMilli(), hwm)
		}

		for _, tc := range []struct {
			name   string
			secret string
		}{
			{name: "runtime_local", secret: secretA},
			{name: "crash_durable", secret: secretB},
		} {
			if dec := sendReq(store, tc.secret); !dec.Allowed {
				t.Fatalf("%s req1 at rolled-back clock denied: %+v", tc.name, dec)
			}
			if dec := sendReq(store, tc.secret); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests || dec.WindowStartMs != w2StartMs {
				t.Fatalf("%s req2 expected 429 in W2 (windowStartMs=%d), got %+v", tc.name, w2StartMs, dec)
			}
		}

		now = w2
		for _, tc := range []struct {
			name   string
			secret string
		}{
			{name: "runtime_local", secret: secretA},
			{name: "crash_durable", secret: secretB},
		} {
			if dec := sendReq(store, tc.secret); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests || dec.WindowStartMs != w2StartMs {
				t.Fatalf("%s at real W2 expected 429 without double admission, got %+v", tc.name, dec)
			}
		}

		now = w3
		for _, tc := range []struct {
			name   string
			secret string
		}{
			{name: "runtime_local", secret: secretA},
			{name: "crash_durable", secret: secretB},
		} {
			if dec := sendReq(store, tc.secret); !dec.Allowed {
				t.Fatalf("%s at W3 expected 200, got %+v", tc.name, dec)
			}
		}
	})

	t.Run("epoch transition failing post-state-rename resets runtimeQuota and clockHighWaterMs", func(t *testing.T) {
		w1 := time.Unix(1_700_000_010, 0).UTC()
		w2 := time.Unix(1_700_000_070, 0).UTC()
		w1StartMs := int64(1_700_000_000_000)
		win := QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 60_000, AnchorMs: 1_700_000_000_000}

		now := w2
		dir := filepath.Join(t.TempDir(), "ingress-state")
		store := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		defer func() { _ = store.Close() }()

		if err := store.Apply(makeTwoKeySnap(now, 1, 3, QuotaDurabilityRuntimeLocal, win)); err != nil {
			t.Fatalf("Apply(1, 3): %v", err)
		}
		if dec := sendReq(store, secretA); !dec.Allowed {
			t.Fatalf("initial W2 runtime_local req denied: %+v", dec)
		}

		// Roll clock back to W1 and bump restoreEpoch 3 -> 4 with post-state-rename dir sync failure.
		now = w1
		store.durableState.setTestHooks(nil, nil, nil, func() error {
			return errors.New("simulated post-state-rename sync failure")
		}, nil)
		if err := store.Apply(makeTwoKeySnap(now, 1, 4, QuotaDurabilityRuntimeLocal, win)); err == nil {
			t.Fatal("expected Apply(1, 4) post-state-rename error")
		}
		if hwm := store.clockHighWaterMs.Load(); hwm != w1.UnixMilli() {
			t.Fatalf("expected PolicyStore.clockHighWaterMs reset to %d on stateReplaced epoch transition error, got %d", w1.UnixMilli(), hwm)
		}
		if dec := sendReq(store, secretA); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 while barrier active after failed epoch bump, got %+v", dec)
		}

		store.durableState.setTestHooks(nil, nil, nil, nil, nil)
		if err := store.Apply(makeTwoKeySnap(now, 1, 4, QuotaDurabilityRuntimeLocal, win)); err != nil {
			t.Fatalf("recovery Apply(1, 4) failed: %v", err)
		}
		if hwm := store.clockHighWaterMs.Load(); hwm != w1.UnixMilli() {
			t.Fatalf("expected PolicyStore.clockHighWaterMs == %d after epoch=4 recovery, got %d", w1.UnixMilli(), hwm)
		}
		if dec := sendReq(store, secretA); !dec.Allowed {
			t.Fatalf("expected W1 runtime_local req1 200 after epoch=4 recovery, got %+v", dec)
		}
		if dec := sendReq(store, secretA); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests || dec.WindowStartMs != w1StartMs {
			t.Fatalf("expected W1 runtime_local req2 429 (windowStartMs=%d), got %+v", w1StartMs, dec)
		}
	})
}

func TestR138709PartialMetaRenameExecutionBarrierAndRecovery(t *testing.T) {
	t.Parallel()

	secret := "sk-r138709-partial-rename-secret-0123456789abc"
	digest := HashAPIKey(secret)
	secretAnchor := "sk-r138709-anchor-secret-0123456789abcdef012"
	digestAnchor := HashAPIKey(secretAnchor)
	baseNow := time.Unix(1_700_000_000, 0).UTC()

	sendReq := func(s *PolicyStore, sec string) PolicyDecision {
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req.Header.Set("Authorization", "Bearer "+sec)
		dec := s.EvaluateRequest(req)
		if dec.Release != nil {
			dec.Release()
		}
		return dec
	}

	readStateFile := func(t *testing.T, dir string) durableQuotaStateFile {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(dir, durableQuotaStateFileName))
		if err != nil {
			t.Fatalf("read quota-state.json: %v", err)
		}
		parsed, err := decodeDurableQuotaStateFile(raw)
		if err != nil {
			t.Fatalf("decode quota-state.json: %v", err)
		}
		return parsed
	}

	makeCustomSnap := func(cur time.Time, rev int64, epoch uint64, rules []KeyRequestQuotaRule, traffic *KeyTrafficLimits) PolicySnapshot {
		var qPolicy *KeyRequestQuotaSpec
		if len(rules) > 0 {
			qPolicy = &KeyRequestQuotaSpec{
				PolicyID:       testPolicyID1,
				PolicyRevision: rev,
				Rules:          rules,
			}
		}
		return PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			Revision:       rev,
			InstallationID: "inst-r138709",
			Generation:     "gen-r138709",
			RestoreEpoch:   epoch,
			GeneratedAtMs:  cur.UnixMilli(),
			ExpiresAtMs:    cur.Add(5 * time.Minute).UnixMilli(),
			Keys: []PolicyKeyEntry{
				{
					KeyID:        "k-main",
					KeyDigest:    digest,
					Lifecycle:    KeyLifecycleActive,
					Traffic:      traffic,
					RequestQuota: qPolicy,
				},
				{
					KeyID:     "k-anchor",
					KeyDigest: digestAnchor,
					Lifecycle: KeyLifecycleActive,
					RequestQuota: &KeyRequestQuotaSpec{
						PolicyID:       testPolicyID2,
						PolicyRevision: rev,
						Rules: []KeyRequestQuotaRule{
							{
								RuleID:      testRuleID2,
								Enforcement: QuotaEnforcementHard,
								Window:      QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 300_000, AnchorMs: 1_700_000_000_000},
								Limit:       10,
								Durability:  QuotaDurabilityCrashDurable,
							},
						},
					},
				},
			},
		}
	}

	t.Run("limit lowered 10 to 1: live barrier blocks rev4 execution, preserves RPM and counters, recovers on rev5", func(t *testing.T) {
		now := baseNow
		dir := filepath.Join(t.TempDir(), "ingress-state")
		store := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		defer func() { _ = store.Close() }()

		traffic := &KeyTrafficLimits{RPM: 60, Burst: 1}
		rev4Rules := []KeyRequestQuotaRule{{
			RuleID: testRuleID1, Enforcement: QuotaEnforcementHard,
			Window: QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 300_000, AnchorMs: 1_700_000_000_000},
			Limit:  10, Durability: QuotaDurabilityCrashDurable,
		}}
		rev5Rules := []KeyRequestQuotaRule{{
			RuleID: testRuleID1, Enforcement: QuotaEnforcementHard,
			Window: QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 300_000, AnchorMs: 1_700_000_000_000},
			Limit:  1, Durability: QuotaDurabilityCrashDurable,
		}}

		if err := store.Apply(makeCustomSnap(now, 4, 1, rev4Rules, traffic)); err != nil {
			t.Fatalf("Apply(rev=4): %v", err)
		}
		for i := range 3 {
			if dec := sendReq(store, secret); !dec.Allowed {
				t.Fatalf("rev4 req%d denied: %+v", i+1, dec)
			}
			now = now.Add(time.Second) // refill 1 RPM burst token for the next step
		}

		// Inject failure right after policy-meta.json renames to rev=5, before quota-state.json renames.
		store.durableState.setTestHooks(nil, func() error {
			return errors.New("injected fail after meta rename before state rename")
		}, nil, nil, nil)
		if err := store.Apply(makeCustomSnap(now, 5, 1, rev5Rules, traffic)); err == nil {
			t.Fatal("expected Apply(rev=5) failure")
		}

		// Do NOT close store! Send live requests while barrier is active.
		for i := range 5 {
			dec := sendReq(store, secret)
			if dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable || dec.ErrorCode != "durable_quota_state_unavailable" {
				t.Fatalf("live req%d expected 503 durable_quota_state_unavailable during barrier, got %+v", i+1, dec)
			}
		}
		diag := store.Diagnostics()
		if diag.DurableStateHealthy || !diag.DurablePendingRevisionSync || diag.DurableInitFailed || diag.DurableLedgerCorrupt || diag.DurablePendingEpochReset {
			t.Fatalf("expected DurableStateHealthy=false, DurablePendingRevisionSync=true, DurableInitFailed=false; got %+v", diag)
		}
		st := readStateFile(t, dir)
		if st.LastAppliedRevision != 4 || len(st.Entries) != 1 || st.Entries[0].Count != 3 {
			t.Fatalf("expected quota-state.json untouched at rev=4 count=3 during barrier, got %+v", st)
		}

		// Clear hook and apply rev=5: recovers WITHOUT restoreEpoch bump, preserves count=3, applies limit=1!
		store.durableState.setTestHooks(nil, nil, nil, nil, nil)
		if err := store.Apply(makeCustomSnap(now, 5, 1, rev5Rules, traffic)); err != nil {
			t.Fatalf("recovery Apply(rev=5): %v", err)
		}
		diag = store.Diagnostics()
		if !diag.DurableStateHealthy || diag.DurablePendingRevisionSync || diag.RestoreEpoch != 1 {
			t.Fatalf("expected healthy recovery at epoch=1 after Apply(rev=5), got %+v", diag)
		}
		st = readStateFile(t, dir)
		if st.LastAppliedRevision != 5 || len(st.Entries) != 1 || st.Entries[0].Count != 3 {
			t.Fatalf("expected quota-state.json caught up to rev=5 preserving count=3, got %+v", st)
		}
		dec := sendReq(store, secret)
		if dec.Allowed || dec.StatusCode != http.StatusTooManyRequests || dec.ErrorCode != "quota_exceeded" || dec.QuotaUsed == nil || *dec.QuotaUsed != 3 || dec.QuotaLimit == nil || *dec.QuotaLimit != 1 {
			t.Fatalf("expected immediate 429 quota_exceeded with used=3 limit=1 on rev=5, got %+v", dec)
		}
		// Raise limit to 4 at rev=6 and verify the 1 available RPM token was NOT burned by the 503s!
		rev6Rules := []KeyRequestQuotaRule{{
			RuleID: testRuleID1, Enforcement: QuotaEnforcementHard,
			Window: QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 300_000, AnchorMs: 1_700_000_000_000},
			Limit:  4, Durability: QuotaDurabilityCrashDurable,
		}}
		if err := store.Apply(makeCustomSnap(now, 6, 1, rev6Rules, traffic)); err != nil {
			t.Fatalf("Apply(rev=6): %v", err)
		}
		if decAllow := sendReq(store, secret); !decAllow.Allowed {
			t.Fatalf("expected immediate 200 proving 503s did not burn RPM token (count 3->4), got %+v", decAllow)
		}
	})

	t.Run("rule deleted (rev4 -> rev5): live barrier blocks stale rev4 rule until rev5 catches up", func(t *testing.T) {
		now := baseNow
		dir := filepath.Join(t.TempDir(), "ingress-state")
		store := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		defer func() { _ = store.Close() }()

		rev4Rules := []KeyRequestQuotaRule{
			{RuleID: testRuleID1, Enforcement: QuotaEnforcementHard, Window: QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 300_000, AnchorMs: 1_700_000_000_000}, Limit: 2, Durability: QuotaDurabilityCrashDurable},
		}
		if err := store.Apply(makeCustomSnap(now, 4, 1, rev4Rules, nil)); err != nil {
			t.Fatalf("Apply(rev=4): %v", err)
		}
		if dec := sendReq(store, secret); !dec.Allowed {
			t.Fatalf("rev4 req1 denied: %+v", dec)
		}

		store.durableState.setTestHooks(nil, func() error {
			return errors.New("injected fail before state rename")
		}, nil, nil, nil)
		if err := store.Apply(makeCustomSnap(now, 5, 1, nil, nil)); err == nil {
			t.Fatal("expected Apply(rev=5) error")
		}
		if dec := sendReq(store, secret); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable || dec.ErrorCode != "durable_quota_state_unavailable" {
			t.Fatalf("expected 503 barrier on rev4 rule pending deletion, got %+v", dec)
		}
		st := readStateFile(t, dir)
		if st.LastAppliedRevision != 4 {
			t.Fatalf("expected quota-state.json still at rev=4, got %+v", st)
		}

		store.durableState.setTestHooks(nil, nil, nil, nil, nil)
		if err := store.Apply(makeCustomSnap(now, 5, 1, nil, nil)); err != nil {
			t.Fatalf("recovery Apply(rev=5): %v", err)
		}
		st = readStateFile(t, dir)
		if st.LastAppliedRevision != 5 || len(st.Entries) != 1 {
			t.Fatalf("expected quota-state.json at rev=5 with rev=4 counter preserved, got %+v", st)
		}
		for range 3 {
			if dec := sendReq(store, secret); !dec.Allowed {
				t.Fatalf("expected 200 after rule deletion took effect in rev=5, got %+v", dec)
			}
		}
	})

	t.Run("rule durability/window changed (runtime_local rev4 -> crash_durable rev5): live barrier blocks stale runtime_local rule", func(t *testing.T) {
		now := baseNow
		dir := filepath.Join(t.TempDir(), "ingress-state")
		store := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		defer func() { _ = store.Close() }()

		traffic := &KeyTrafficLimits{RPM: 60, Burst: 1}
		rev4Rules := []KeyRequestQuotaRule{
			{RuleID: testRuleID1, Enforcement: QuotaEnforcementHard, Window: QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 300_000, AnchorMs: 1_700_000_000_000}, Limit: 10, Durability: QuotaDurabilityRuntimeLocal},
		}
		rev5Rules := []KeyRequestQuotaRule{
			{RuleID: testRuleID1, Enforcement: QuotaEnforcementHard, Window: QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 60_000, AnchorMs: 1_700_000_000_000}, Limit: 1, Durability: QuotaDurabilityCrashDurable},
		}

		if err := store.Apply(makeCustomSnap(now, 4, 1, rev4Rules, traffic)); err != nil {
			t.Fatalf("Apply(rev=4): %v", err)
		}
		if dec := sendReq(store, secretAnchor); !dec.Allowed {
			t.Fatalf("anchor req denied: %+v", dec)
		}
		if dec := sendReq(store, secret); !dec.Allowed {
			t.Fatalf("rev4 runtime_local req denied: %+v", dec)
		}
		now = now.Add(time.Second) // refill 1 RPM token

		store.durableState.setTestHooks(nil, func() error {
			return errors.New("injected fail before state rename")
		}, nil, nil, nil)
		if err := store.Apply(makeCustomSnap(now, 5, 1, rev5Rules, traffic)); err == nil {
			t.Fatal("expected Apply(rev=5) error")
		}

		// Even runtime_local-only key on rev4 MUST fail closed 503 during barrier without burning RPM!
		for i := range 3 {
			if dec := sendReq(store, secret); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable || dec.ErrorCode != "durable_quota_state_unavailable" {
				t.Fatalf("runtime_local req%d expected 503 during pendingRevisionSync barrier, got %+v", i+1, dec)
			}
		}
		st := readStateFile(t, dir)
		if st.LastAppliedRevision != 4 || len(st.Entries) != 1 || st.Entries[0].Count != 1 {
			t.Fatalf("expected anchor counter preserved at rev=4, got %+v", st)
		}

		store.durableState.setTestHooks(nil, nil, nil, nil, nil)
		if err := store.Apply(makeCustomSnap(now, 5, 1, rev5Rules, traffic)); err != nil {
			t.Fatalf("recovery Apply(rev=5): %v", err)
		}
		// New crash_durable limit=1 rule works on the 1st request (RPM wasn't burned) and blocks 2nd with 429!
		if dec := sendReq(store, secret); !dec.Allowed {
			t.Fatalf("expected rev5 crash_durable req1 200 (RPM unburned), got %+v", dec)
		}
		now = now.Add(time.Second)
		if dec := sendReq(store, secret); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests || dec.ErrorCode != "quota_exceeded" {
			t.Fatalf("expected rev5 crash_durable req2 429, got %+v", dec)
		}
	})

	t.Run("restart recovery when policy-meta.json (rev=5) ahead of quota-state.json (rev=4)", func(t *testing.T) {
		setupPartialDir := func(t *testing.T) string {
			t.Helper()
			now := baseNow
			dir := filepath.Join(t.TempDir(), "ingress-state")
			s1 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
			rev4Rules := []KeyRequestQuotaRule{
				{RuleID: testRuleID1, Enforcement: QuotaEnforcementHard, Window: QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 300_000, AnchorMs: 1_700_000_000_000}, Limit: 5, Durability: QuotaDurabilityCrashDurable},
			}
			if err := s1.Apply(makeCustomSnap(now, 4, 1, rev4Rules, nil)); err != nil {
				t.Fatalf("s1 Apply(4): %v", err)
			}
			for range 2 {
				if dec := sendReq(s1, secret); !dec.Allowed {
					t.Fatalf("s1 req denied: %+v", dec)
				}
			}
			s1.durableState.setTestHooks(nil, func() error {
				return errors.New("crash after meta rename")
			}, nil, nil, nil)
			if err := s1.Apply(makeCustomSnap(now, 5, 1, rev4Rules, nil)); err == nil {
				t.Fatal("expected Apply(5) failure")
			}
			_ = s1.Close()
			return dir
		}

		rev5Rules := []KeyRequestQuotaRule{
			{RuleID: testRuleID1, Enforcement: QuotaEnforcementHard, Window: QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 300_000, AnchorMs: 1_700_000_000_000}, Limit: 5, Durability: QuotaDurabilityCrashDurable},
		}

		// Sub-case A: restart rejects rev=4 as rollback.
		dirA := setupPartialDir(t)
		nowA := baseNow
		sRollback := NewPolicyStore(nil, WithDurableStateDir(dirA), WithPolicyClock(func() time.Time { return nowA }), WithPolicyFailClosedOnUnknown(true))
		if err := sRollback.Apply(makeCustomSnap(nowA, 4, 1, rev5Rules, nil)); err == nil {
			t.Fatal("expected rev=4 rejected as rollback when policy-meta.json is at rev=5")
		}
		if diag := sRollback.Diagnostics(); !diag.DurableRollbackLatched || diag.DurableEntryCount != 1 {
			t.Fatalf("expected rollback latch + preserved counter entry, got %+v", diag)
		}
		_ = sRollback.Close()

		// Sub-case B: restart preserves counters, stays unhealthy until Apply(rev=5), then catches up cleanly.
		dirB := setupPartialDir(t)
		nowB := baseNow
		sRecover := NewPolicyStore(nil, WithDurableStateDir(dirB), WithPolicyClock(func() time.Time { return nowB }), WithPolicyFailClosedOnUnknown(true))
		defer func() { _ = sRecover.Close() }()
		if diag := sRecover.Diagnostics(); diag.DurableStateHealthy || !diag.DurablePendingRevisionSync || diag.DurableInitFailed || diag.DurableEntryCount != 1 {
			t.Fatalf("expected pendingRevisionSync=true, healthy=false, initFailed=false, entryCount=1 at startup, got %+v", diag)
		}
		if err := sRecover.Apply(makeCustomSnap(nowB, 5, 1, rev5Rules, nil)); err != nil {
			t.Fatalf("sRecover Apply(5): %v", err)
		}
		if diag := sRecover.Diagnostics(); !diag.DurableStateHealthy || diag.DurablePendingRevisionSync || diag.RestoreEpoch != 1 {
			t.Fatalf("expected clean rev=5 recovery at epoch=1, got %+v", diag)
		}
		st := readStateFile(t, dirB)
		if st.LastAppliedRevision != 5 || len(st.Entries) != 1 || st.Entries[0].Count != 2 {
			t.Fatalf("expected quota-state.json at rev=5 preserving count=2, got %+v", st)
		}
		for i := range 3 {
			if dec := sendReq(sRecover, secret); !dec.Allowed {
				t.Fatalf("expected remaining quota req%d (count %d/5) 200, got %+v", i+1, i+3, dec)
			}
		}
		if dec := sendReq(sRecover, secret); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests || dec.QuotaUsed == nil || *dec.QuotaUsed != 5 || dec.QuotaLimit == nil || *dec.QuotaLimit != 5 {
			t.Fatalf("expected 429 at 5/5 preserved quota, got %+v", dec)
		}
	})

	t.Run("RPM-only, modelAccess+requestQuota, unknown/empty, and beforeApplyPublish mid-sync barrier", func(t *testing.T) {
		secretRPM := "sk-r138709-rpm-only-secret-0123456789abcdef0"
		digestRPM := HashAPIKey(secretRPM)
		secretACL := "sk-r138709-acl-quota-secret-0123456789abcdef"
		digestACL := HashAPIKey(secretACL)

		sendJSONReq := func(s *PolicyStore, sec string, bodyJSON string) PolicyDecision {
			var body io.Reader
			if bodyJSON != "" {
				body = strings.NewReader(bodyJSON)
			}
			req := httptest.NewRequest(http.MethodPost, "/v1/responses", body)
			if bodyJSON != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			if sec != "" {
				req.Header.Set("Authorization", "Bearer "+sec)
			}
			dec := s.EvaluateRequest(req)
			if dec.Release != nil {
				dec.Release()
			}
			return dec
		}

		makeMixedSnap := func(cur time.Time, rev int64, rpmKeyQuota *KeyRequestQuotaSpec) PolicySnapshot {
			return PolicySnapshot{
				SchemaVersion:  PolicySnapshotSchemaVersion,
				Revision:       rev,
				InstallationID: "inst-r138709-mixed",
				Generation:     "gen-r138709-mixed",
				RestoreEpoch:   1,
				GeneratedAtMs:  cur.UnixMilli(),
				ExpiresAtMs:    cur.Add(5 * time.Minute).UnixMilli(),
				GlobalTraffic:  &GlobalTrafficLimits{MaxConcurrentRequests: 10, MaxRequestBodyBytes: 1024},
				Keys: []PolicyKeyEntry{
					{
						KeyID:        "k-rpm",
						KeyDigest:    digestRPM,
						Lifecycle:    KeyLifecycleActive,
						Traffic:      &KeyTrafficLimits{RPM: 60, Burst: 1},
						RequestQuota: rpmKeyQuota,
					},
					{
						KeyID:     "k-acl",
						KeyDigest: digestACL,
						Lifecycle: KeyLifecycleActive,
						Traffic:   &KeyTrafficLimits{RPM: 60, Burst: 1},
						ModelAccess: &KeyModelAccessSpec{
							PolicyID:       testPolicyID2,
							PolicyRevision: rev,
							RuleID:         testRuleID2,
							Mode:           ModelAccessModeAllowlist,
							Models:         []string{"gpt-4o"},
						},
						RequestQuota: &KeyRequestQuotaSpec{
							PolicyID:       testPolicyID1,
							PolicyRevision: rev,
							Rules: []KeyRequestQuotaRule{{
								RuleID:      testRuleID1,
								Enforcement: QuotaEnforcementHard,
								Window:      QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 300_000, AnchorMs: 1_700_000_000_000},
								Limit:       5,
								Durability:  QuotaDurabilityCrashDurable,
							}},
						},
					},
				},
			}
		}

		now := baseNow
		dir := filepath.Join(t.TempDir(), "ingress-state")
		store := NewPolicyStore(
			nil,
			WithDurableStateDir(dir),
			WithPolicyClock(func() time.Time { return now }),
			WithPolicyFailClosedOnUnknown(false),
			WithPolicyFailClosedOnEmpty(false),
		)
		defer func() { _ = store.Close() }()

		if err := store.Apply(makeMixedSnap(now, 4, nil)); err != nil {
			t.Fatalf("Apply(rev=4): %v", err)
		}
		// Consume 1 burst on k-rpm and refill it so 1 RPM token is ready entering barrier.
		if dec := sendJSONReq(store, secretRPM, ""); !dec.Allowed {
			t.Fatalf("rev4 k-rpm req denied: %+v", dec)
		}
		now = now.Add(time.Second)

		rev5RPMQuota := &KeyRequestQuotaSpec{
			PolicyID:       testPolicyID1,
			PolicyRevision: 5,
			Rules: []KeyRequestQuotaRule{{
				RuleID:      testRuleID2,
				Enforcement: QuotaEnforcementHard,
				Window:      QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 300_000, AnchorMs: 1_700_000_000_000},
				Limit:       1,
				Durability:  QuotaDurabilityCrashDurable,
			}},
		}
		store.durableState.setTestHooks(nil, func() error {
			return errors.New("injected fail after meta rename before state rename")
		}, nil, nil, nil)
		if err := store.Apply(makeMixedSnap(now, 5, rev5RPMQuota)); err == nil {
			t.Fatal("expected Apply(rev=5) failure")
		}

		// During barrier (s.current still at rev=4):
		// 1. RPM-only key fails closed 503 without consuming RPM.
		for range 3 {
			dec := sendJSONReq(store, secretRPM, "")
			if dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable || dec.ErrorCode != "durable_quota_state_unavailable" {
				t.Fatalf("expected 503 for RPM-only key during barrier, got %+v", dec)
			}
		}
		// 2. modelAccess+requestQuota key with disallowed model fails closed 503 (preserving RuleID/PolicyRevision) with zero rejectedModelACL!
		for range 3 {
			dec := sendJSONReq(store, secretACL, `{"model":"forbidden-model"}`)
			if dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable || dec.ErrorCode != "durable_quota_state_unavailable" {
				t.Fatalf("expected 503 for modelAccess+quota key during barrier, got %+v", dec)
			}
			if dec.RuleID != testRuleID1 || dec.PolicyRevision != 4 {
				t.Fatalf("expected RuleID=%q PolicyRevision=4 preserved, got %+v", testRuleID1, dec)
			}
		}
		if diag := store.Diagnostics(); diag.RejectedModelACL != 0 || diag.RejectedRateLimit != 0 {
			t.Fatalf("expected zero RejectedModelACL and RejectedRateLimit during barrier, got %+v", diag)
		}
		// 3. Unknown and empty keys (when !failClosedOnUnknown) also fail closed 503 without consuming global RPM!
		if dec := sendJSONReq(store, "", ""); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable || dec.ErrorCode != "durable_quota_state_unavailable" {
			t.Fatalf("expected 503 for missing key during barrier when !failClosedOnUnknown, got %+v", dec)
		}
		if dec := sendJSONReq(store, "sk-unknown-key-r138709", ""); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable || dec.ErrorCode != "durable_quota_state_unavailable" {
			t.Fatalf("expected 503 for unknown key during barrier when !failClosedOnUnknown, got %+v", dec)
		}

		// During recovery Apply(rev=5), keep barrier active until s.current.Store(next) completes!
		store.durableState.setTestHooks(nil, nil, nil, nil, nil)
		hookReached := make(chan struct{})
		allowPublish := make(chan struct{})
		var once sync.Once
		store.beforeApplyPublish = func() {
			once.Do(func() {
				close(hookReached)
				<-allowPublish
			})
		}
		applyDone := make(chan error, 1)
		go func() {
			applyDone <- store.Apply(makeMixedSnap(now, 5, rev5RPMQuota))
		}()
		<-hookReached
		// At this point checkAndSyncSnapshot & reconcileKeys finished, s.current STILL points to rev=4!
		// Concurrent EvaluateRequest calls MUST still hit 503 barrier (NOT slip past stale rev=4 checks)!
		for _, tc := range []struct {
			sec  string
			body string
		}{
			{sec: secretRPM},
			{sec: secretACL, body: `{"model":"forbidden-model"}`},
			{sec: ""},
			{sec: "sk-unknown-key-r138709"},
		} {
			dec := sendJSONReq(store, tc.sec, tc.body)
			if dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable || dec.ErrorCode != "durable_quota_state_unavailable" {
				t.Fatalf("expected 503 mid-Apply before s.current.Store(rev=5), got %+v", dec)
			}
		}
		if diag := store.Diagnostics(); diag.RejectedModelACL != 0 || diag.RejectedRateLimit != 0 {
			t.Fatalf("expected zero RejectedModelACL/RejectedRateLimit mid-Apply, got %+v", diag)
		}
		close(allowPublish)
		if err := <-applyDone; err != nil {
			t.Fatalf("recovery Apply(rev=5) failed: %v", err)
		}
		store.beforeApplyPublish = nil

		// After Apply(rev=5) publishes s.current:
		// k-rpm has its unconsumed RPM token + fresh crash_durable limit=1: req1=200, req2=429!
		if dec := sendJSONReq(store, secretRPM, ""); !dec.Allowed {
			t.Fatalf("expected 200 on k-rpm rev=5 (RPM unburned during barrier), got %+v", dec)
		}
		now = now.Add(time.Second)
		if dec := sendJSONReq(store, secretRPM, ""); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests || dec.ErrorCode != "quota_exceeded" {
			t.Fatalf("expected 429 quota_exceeded on 2nd k-rpm rev=5 req, got %+v", dec)
		}
		// After rev=5 recovery, unknown key passes 200 cleanly.
		if dec := sendJSONReq(store, "sk-unknown-key-r138709", ""); !dec.Allowed {
			t.Fatalf("expected unknown key 200 after rev=5 recovery, got %+v", dec)
		}
	})

	t.Run("failed Apply advancing epoch or post-rename syncDir keeps barrier across runtime_local and non-quota keys", func(t *testing.T) {
		secretRT := "sk-r138709-runtime-local-secret-0123456789abc"
		digestRT := HashAPIKey(secretRT)
		secretNoQuota := "sk-r138709-non-quota-secret-0123456789abcdef0"
		digestNoQuota := HashAPIKey(secretNoQuota)

		makeThreeKeySnap := func(cur time.Time, rev int64, epoch uint64, rtLimit int64) PolicySnapshot {
			return PolicySnapshot{
				SchemaVersion:  PolicySnapshotSchemaVersion,
				Revision:       rev,
				InstallationID: "inst-r138709-p2-3",
				Generation:     "gen-r138709-p2-3",
				RestoreEpoch:   epoch,
				GeneratedAtMs:  cur.UnixMilli(),
				ExpiresAtMs:    cur.Add(5 * time.Minute).UnixMilli(),
				Keys: []PolicyKeyEntry{
					{
						KeyID:     "k-rt",
						KeyDigest: digestRT,
						Lifecycle: KeyLifecycleActive,
						RequestQuota: &KeyRequestQuotaSpec{
							PolicyID:       testPolicyID1,
							PolicyRevision: rev,
							Rules: []KeyRequestQuotaRule{{
								RuleID:      testRuleID1,
								Enforcement: QuotaEnforcementHard,
								Window:      QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 300_000, AnchorMs: 1_700_000_000_000},
								Limit:       rtLimit,
								Durability:  QuotaDurabilityRuntimeLocal,
							}},
						},
					},
					{
						KeyID:     "k-noquota",
						KeyDigest: digestNoQuota,
						Lifecycle: KeyLifecycleActive,
						Traffic:   &KeyTrafficLimits{RPM: 60, Burst: 1},
					},
					{
						KeyID:     "k-durable",
						KeyDigest: digest,
						Lifecycle: KeyLifecycleActive,
						RequestQuota: &KeyRequestQuotaSpec{
							PolicyID:       testPolicyID2,
							PolicyRevision: rev,
							Rules: []KeyRequestQuotaRule{{
								RuleID:      testRuleID2,
								Enforcement: QuotaEnforcementHard,
								Window:      QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 300_000, AnchorMs: 1_700_000_000_000},
								Limit:       5,
								Durability:  QuotaDurabilityCrashDurable,
							}},
						},
					},
				},
			}
		}

		t.Run("(a) in-process Apply(epoch=2, rev=1) failing afterMetaRenameBeforeStateRename", func(t *testing.T) {
			now := baseNow
			dir := filepath.Join(t.TempDir(), "ingress-state")
			store := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
			defer func() { _ = store.Close() }()

			if err := store.Apply(makeThreeKeySnap(now, 1, 1, 10)); err != nil {
				t.Fatalf("Apply(1, 1): %v", err)
			}
			if dec := sendReq(store, secretNoQuota); !dec.Allowed {
				t.Fatalf("initial non-quota req denied: %+v", dec)
			}
			now = now.Add(time.Second)

			store.durableState.setTestHooks(nil, func() error {
				return errors.New("injected crash mid epoch 1->2")
			}, nil, nil, nil)
			if err := store.Apply(makeThreeKeySnap(now, 1, 2, 1)); err == nil {
				t.Fatal("expected Apply(1, 2) failure")
			}
			// While s.current stays stale at epoch=1, ALL keys fail closed 503.
			for _, tc := range []struct {
				name string
				sec  string
			}{
				{"runtime_local", secretRT},
				{"non_quota", secretNoQuota},
				{"crash_durable", secret},
			} {
				dec := sendReq(store, tc.sec)
				if dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable || dec.ErrorCode != "durable_quota_state_unavailable" {
					t.Fatalf("%s expected 503 while pendingEpochReset barrier active, got %+v", tc.name, dec)
				}
			}

			// Recovery Apply(1, 2) clears barrier after s.current.Store(next).
			store.durableState.setTestHooks(nil, nil, nil, nil, nil)
			if err := store.Apply(makeThreeKeySnap(now, 1, 2, 1)); err != nil {
				t.Fatalf("recovery Apply(1, 2) failed: %v", err)
			}
			for _, tc := range []struct {
				name string
				sec  string
			}{
				{"runtime_local", secretRT},
				{"non_quota", secretNoQuota},
				{"crash_durable", secret},
			} {
				if dec := sendReq(store, tc.sec); !dec.Allowed {
					t.Fatalf("%s expected 200 after Apply(1, 2) recovery, got %+v", tc.name, dec)
				}
			}
			// runtime_local now enforces epoch=2 limit=1.
			if dec := sendReq(store, secretRT); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests {
				t.Fatalf("expected runtime_local limit=1 enforced after recovery, got %+v", dec)
			}
		})

		t.Run("(b) Apply(rev=5) failing afterStateRenameBeforeDirSync keeps barrier until Apply publishes rev=5", func(t *testing.T) {
			now := baseNow
			dir := filepath.Join(t.TempDir(), "ingress-state")
			store := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
			defer func() { _ = store.Close() }()

			if err := store.Apply(makeThreeKeySnap(now, 4, 1, 1)); err != nil {
				t.Fatalf("Apply(4, 1): %v", err)
			}
			if dec := sendReq(store, secretNoQuota); !dec.Allowed {
				t.Fatalf("rev4 non-quota req denied: %+v", dec)
			}
			now = now.Add(time.Second)

			store.durableState.setTestHooks(nil, nil, nil, func() error {
				return errors.New("injected syncDir uncertainty after state rename")
			}, nil)
			if err := store.Apply(makeThreeKeySnap(now, 5, 1, 10)); err == nil {
				t.Fatal("expected Apply(5, 1) afterStateRenameBeforeDirSync error")
			}
			// While s.current stays stale at rev=4, runtime_local, non-quota, and crash_durable ALL fail closed 503.
			for _, tc := range []struct {
				name string
				sec  string
			}{
				{"runtime_local", secretRT},
				{"non_quota", secretNoQuota},
				{"crash_durable", secret},
			} {
				dec := sendReq(store, tc.sec)
				if dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable || dec.ErrorCode != "durable_quota_state_unavailable" {
					t.Fatalf("%s expected 503 while s.current stale after stateReplaced failure, got %+v", tc.name, dec)
				}
			}

			// Clear disk fault and publish Apply(rev=5, epoch=1):
			// runtime_local and non-quota recover cleanly under rev=5, while crash_durable STILL respects initFailed!
			store.durableState.setTestHooks(nil, nil, nil, nil, nil)
			if err := store.Apply(makeThreeKeySnap(now, 5, 1, 10)); err != nil {
				t.Fatalf("Apply(5, 1) publish failed: %v", err)
			}
			if dec := sendReq(store, secretRT); !dec.Allowed {
				t.Fatalf("expected runtime_local 200 after rev=5 publish, got %+v", dec)
			}
			if dec := sendReq(store, secretNoQuota); !dec.Allowed {
				t.Fatalf("expected non_quota 200 after rev=5 publish (RPM unburned), got %+v", dec)
			}
			if dec := sendReq(store, secret); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable || dec.ErrorCode != "durable_quota_state_unavailable" {
				t.Fatalf("expected crash_durable still 503 due to persistUncertain/initFailed until epoch bump, got %+v", dec)
			}

			// Explicit epoch=2 clears persistUncertain/initFailed and restores crash_durable too.
			if err := store.Apply(makeThreeKeySnap(now, 1, 2, 10)); err != nil {
				t.Fatalf("Apply(1, 2) epoch recovery failed: %v", err)
			}
			if dec := sendReq(store, secret); !dec.Allowed {
				t.Fatalf("expected crash_durable 200 after epoch=2 recovery, got %+v", dec)
			}
		})
	})

	t.Run("startup pendingEpochReset with WithPolicyFailClosedOnEmpty(false) returns 503 before and during beforeApplyPublish", func(t *testing.T) {
		now := baseNow
		dir := filepath.Join(t.TempDir(), "ingress-state")
		store1 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		rev4Rules := []KeyRequestQuotaRule{
			{RuleID: testRuleID1, Enforcement: QuotaEnforcementHard, Window: QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 300_000, AnchorMs: 1_700_000_000_000}, Limit: 5, Durability: QuotaDurabilityCrashDurable},
		}
		if err := store1.Apply(makeCustomSnap(now, 1, 1, rev4Rules, nil)); err != nil {
			t.Fatalf("store1 Apply(1, 1): %v", err)
		}
		store1.durableState.setTestHooks(nil, func() error {
			return errors.New("simulated interrupted epoch 1->2 after meta rename")
		}, nil, nil, nil)
		if err := store1.Apply(makeCustomSnap(now, 1, 2, rev4Rules, nil)); err == nil {
			t.Fatal("expected store1 Apply(1, 2) error")
		}
		_ = store1.Close()

		store2 := NewPolicyStore(
			nil,
			WithDurableStateDir(dir),
			WithPolicyClock(func() time.Time { return now }),
			WithPolicyFailClosedOnEmpty(false),
			WithPolicyFailClosedOnUnknown(false),
		)
		defer func() { _ = store2.Close() }()
		if diag := store2.Diagnostics(); !diag.DurablePendingEpochReset || !diag.DurableInitFailed {
			t.Fatalf("expected pendingEpochReset + initFailed at startup, got %+v", diag)
		}
		for _, tc := range []struct {
			name string
			sec  string
		}{
			{"known_key", secret},
			{"empty_key", ""},
			{"unknown_key", "sk-unknown-startup-pending-epoch"},
		} {
			dec := sendReq(store2, tc.sec)
			if dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable || dec.ErrorCode != "durable_quota_state_unavailable" {
				t.Fatalf("before Apply %s expected 503 durable_quota_state_unavailable, got %+v", tc.name, dec)
			}
		}

		hookReached := make(chan struct{})
		allowPublish := make(chan struct{})
		var once sync.Once
		store2.beforeApplyPublish = func() {
			once.Do(func() {
				close(hookReached)
				<-allowPublish
			})
		}
		applyDone := make(chan error, 1)
		go func() {
			applyDone <- store2.Apply(makeCustomSnap(now, 1, 2, rev4Rules, nil))
		}()
		<-hookReached

		// During beforeApplyPublish, s.current is still nil and d.pendingEpochReset was cleared,
		// yet pendingRevisionBarrier MUST remain active until s.current.Store completes!
		for _, tc := range []struct {
			name string
			sec  string
		}{
			{"known_key", secret},
			{"empty_key", ""},
			{"unknown_key", "sk-unknown-startup-pending-epoch"},
		} {
			dec := sendReq(store2, tc.sec)
			if dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable || dec.ErrorCode != "durable_quota_state_unavailable" {
				t.Fatalf("during beforeApplyPublish %s expected 503 durable_quota_state_unavailable, got %+v", tc.name, dec)
			}
		}

		close(allowPublish)
		if err := <-applyDone; err != nil {
			t.Fatalf("store2 Apply(1, 2) failed: %v", err)
		}
		store2.beforeApplyPublish = nil

		if diag := store2.Diagnostics(); !diag.DurableStateHealthy || diag.DurablePendingEpochReset || diag.DurableInitFailed {
			t.Fatalf("expected healthy recovered state after Apply(1, 2), got %+v", diag)
		}
		if dec := sendReq(store2, secret); !dec.Allowed {
			t.Fatalf("expected known_key 200 after publish, got %+v", dec)
		}
		if dec := sendReq(store2, ""); !dec.Allowed {
			t.Fatalf("expected empty_key 200 after publish with failClosedOnEmpty=false, got %+v", dec)
		}
	})
}

func TestR138711CombinedPartialCommitAndRollbackLatchWriteFailureRecovery(t *testing.T) {
	t.Parallel()

	secretNoQuota := "sk-r138711-nonquota-secret-0123456789abcdef01"
	digestNoQuota := HashAPIKey(secretNoQuota)
	secretRT := "sk-r138711-runtime-local-secret-0123456789abc"
	digestRT := HashAPIKey(secretRT)
	secretDur := "sk-r138711-crash-durable-secret-0123456789abc"
	digestDur := HashAPIKey(secretDur)
	baseNow := time.Unix(1_700_000_000, 0).UTC()

	sendReq := func(s *PolicyStore, sec string) PolicyDecision {
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req.Header.Set("Authorization", "Bearer "+sec)
		dec := s.EvaluateRequest(req)
		if dec.Release != nil {
			dec.Release()
		}
		return dec
	}

	readMetaFile := func(t *testing.T, dir string) durablePolicyMetaFile {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(dir, durablePolicyMetaFileName))
		if err != nil {
			t.Fatalf("read policy-meta.json: %v", err)
		}
		parsed, err := decodeDurablePolicyMetaFile(raw)
		if err != nil {
			t.Fatalf("decode policy-meta.json: %v", err)
		}
		return parsed
	}

	readStateFile := func(t *testing.T, dir string) durableQuotaStateFile {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(dir, durableQuotaStateFileName))
		if err != nil {
			t.Fatalf("read quota-state.json: %v", err)
		}
		parsed, err := decodeDurableQuotaStateFile(raw)
		if err != nil {
			t.Fatalf("decode quota-state.json: %v", err)
		}
		return parsed
	}

	makeSnap := func(cur time.Time, rev int64, epoch uint64, rtLimit int64) PolicySnapshot {
		return PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			Revision:       rev,
			InstallationID: "inst-r138711",
			Generation:     "gen-r138711",
			RestoreEpoch:   epoch,
			GeneratedAtMs:  cur.UnixMilli(),
			ExpiresAtMs:    cur.Add(5 * time.Minute).UnixMilli(),
			Keys: []PolicyKeyEntry{
				{
					KeyID:     "k-noquota",
					KeyDigest: digestNoQuota,
					Lifecycle: KeyLifecycleActive,
					Traffic:   &KeyTrafficLimits{RPM: 60, Burst: 1},
				},
				{
					KeyID:     "k-rt",
					KeyDigest: digestRT,
					Lifecycle: KeyLifecycleActive,
					RequestQuota: &KeyRequestQuotaSpec{
						PolicyID:       testPolicyID1,
						PolicyRevision: rev,
						Rules: []KeyRequestQuotaRule{{
							RuleID:      testRuleID1,
							Enforcement: QuotaEnforcementHard,
							Window:      QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 300_000, AnchorMs: 1_700_000_000_000},
							Limit:       rtLimit,
							Durability:  QuotaDurabilityRuntimeLocal,
						}},
					},
				},
				{
					KeyID:     "k-durable",
					KeyDigest: digestDur,
					Lifecycle: KeyLifecycleActive,
					RequestQuota: &KeyRequestQuotaSpec{
						PolicyID:       testPolicyID2,
						PolicyRevision: rev,
						Rules: []KeyRequestQuotaRule{{
							RuleID:      testRuleID2,
							Enforcement: QuotaEnforcementHard,
							Window:      QuotaWindowSpec{Kind: QuotaWindowKindFixed, DurationMs: 300_000, AnchorMs: 1_700_000_000_000},
							Limit:       2,
							Durability:  QuotaDurabilityCrashDurable,
						}},
					},
				},
			},
		}
	}

	assertAllThreeFailClosed503 := func(t *testing.T, s *PolicyStore, phase string) {
		t.Helper()
		for i := range 3 {
			for _, tc := range []struct {
				name string
				sec  string
			}{
				{"non_quota", secretNoQuota},
				{"runtime_local", secretRT},
				{"crash_durable", secretDur},
			} {
				dec := sendReq(s, tc.sec)
				if dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable || dec.ErrorCode != "durable_quota_state_unavailable" {
					t.Fatalf("%s iter %d %s expected 503 durable_quota_state_unavailable, got %+v", phase, i+1, tc.name, dec)
				}
			}
		}
	}

	assertAcceptanceMatrixSameEpoch := func(t *testing.T, s *PolicyStore, phase string) {
		t.Helper()
		// Global rollback latch (P2-3): while FC-02 rollback remains latched on the same epoch,
		// ALL governed keys (non_quota, runtime_local, and crash_durable) MUST fail closed with
		// 503 durable_quota_state_unavailable and consume zero RPM/quota tokens.
		assertAllThreeFailClosed503(t, s, phase)
	}

	assertPostEpochRecoveryMatrix := func(t *testing.T, s *PolicyStore, phase string) {
		t.Helper()
		// Non-quota key: 200 OK (RPM burst=1 was not burned during fault/latch), 2nd immediate request hits 429 rate_limit_exceeded.
		if dec := sendReq(s, secretNoQuota); !dec.Allowed {
			t.Fatalf("%s non_quota req1 expected 200 (unburned burst=1), got %+v", phase, dec)
		}
		if dec := sendReq(s, secretNoQuota); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests || dec.ErrorCode != "rate_limit_exceeded" {
			t.Fatalf("%s non_quota req2 expected 429 rate_limit_exceeded, got %+v", phase, dec)
		}
		// runtime_local key: 200 OK up to limit=2, then 429 quota_exceeded.
		for i := range 2 {
			if dec := sendReq(s, secretRT); !dec.Allowed {
				t.Fatalf("%s runtime_local req%d expected 200, got %+v", phase, i+1, dec)
			}
		}
		if dec := sendReq(s, secretRT); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests || dec.ErrorCode != "quota_exceeded" {
			t.Fatalf("%s runtime_local req3 expected 429 quota_exceeded, got %+v", phase, dec)
		}
		// crash_durable key: 200 OK after epoch bump.
		if dec := sendReq(s, secretDur); !dec.Allowed {
			t.Fatalf("%s crash_durable expected 200 OK after epoch recovery, got %+v", phase, dec)
		}
	}

	t.Run("Subtest A: pre-rename rollback latch write failure after partial rev4->rev5 commit", func(t *testing.T) {
		now := baseNow
		dir := filepath.Join(t.TempDir(), "ingress-state")
		store := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		closedStore1 := false
		defer func() {
			if !closedStore1 {
				_ = store.Close()
			}
		}()

		if err := store.Apply(makeSnap(now, 4, 1, 10)); err != nil {
			t.Fatalf("Apply(rev=4, epoch=1): %v", err)
		}
		// Record 1/2 crash_durable count in rev4.
		if dec := sendReq(store, secretDur); !dec.Allowed {
			t.Fatalf("rev4 crash_durable req1 denied: %+v", dec)
		}

		// 1. Partial same-epoch rev4 -> rev5 commit: policy-meta.json advances to rev5, state rename aborted.
		store.durableState.setTestHooks(nil, func() error {
			return errors.New("simulated fail after meta rename before state rename")
		}, nil, nil, nil)
		if err := store.Apply(makeSnap(now, 5, 1, 2)); err == nil {
			t.Fatal("expected partial Apply(rev=5, epoch=1) failure")
		}

		// 2. Rollback arrives whose latch write fails pre-rename (beforeMetaRename).
		store.durableState.setTestHooks(func() error {
			return errors.New("simulated pre-rename rollback latch write failure")
		}, nil, nil, nil, nil)
		if err := store.Apply(makeSnap(now, 4, 1, 10)); err == nil {
			t.Fatal("expected rollback Apply(rev=4, epoch=1) failure")
		}
		diagFault := store.Diagnostics()
		if !diagFault.DurablePendingRevisionSync || !diagFault.DurableInitFailed || !diagFault.DurablePersistUncertain ||
			!diagFault.DurableRollbackLatched || diagFault.DurableRollbackLatchedEpoch != 1 || diagFault.DurableStateHealthy {
			t.Fatalf("unexpected diagnostics during combined fault: %+v", diagFault)
		}

		// During combined fault: all 3 keys fail closed 503, zero old-rev4 quota writes, zero RPM burn.
		assertAllThreeFailClosed503(t, store, "combined_fault_pre_rename")
		stFault := readStateFile(t, dir)
		if stFault.LastAppliedRevision != 4 || len(stFault.Entries) != 1 || stFault.Entries[0].Count != 1 {
			t.Fatalf("expected rev4 intact counter count=1 during fault, got %+v", stFault)
		}

		// 3. Storage heals + same-epoch Apply(rev=5) arrives: catches up quota-state.json without wiping counters.
		store.durableState.setTestHooks(nil, nil, nil, nil, nil)
		if err := store.Apply(makeSnap(now, 5, 1, 2)); err != nil {
			t.Fatalf("same-epoch recovery Apply(rev=5, epoch=1) failed: %v", err)
		}
		if store.durableState.hasPendingRevisionBarrier() {
			t.Fatal("expected pendingRevisionBarrier cleared after same-epoch Apply(rev=5)")
		}
		diagRecovered := store.Diagnostics()
		if diagRecovered.DurablePendingRevisionSync || !diagRecovered.DurableRollbackLatched || diagRecovered.DurableRollbackLatchedEpoch != 1 ||
			!diagRecovered.DurableInitFailed || !diagRecovered.DurablePersistUncertain || diagRecovered.DurableStateHealthy {
			t.Fatalf("unexpected diagnostics after same-epoch Apply(rev=5): %+v", diagRecovered)
		}
		stSynced := readStateFile(t, dir)
		if stSynced.LastAppliedRevision != 5 || stSynced.RestoreEpoch != 1 || len(stSynced.Entries) != 1 || stSynced.Entries[0].Count != 1 {
			t.Fatalf("expected quota-state.json synced to rev=5 preserving count=1, got %+v", stSynced)
		}
		metaSynced := readMetaFile(t, dir)
		if metaSynced.LastAppliedRevision != 5 || metaSynced.RestoreEpoch != 1 || metaSynced.RollbackLatchedEpoch != 1 || metaSynced.RollbackReason == "" {
			t.Fatalf("expected policy-meta.json at rev=5 with rollbackLatchedEpoch=1, got %+v", metaSynced)
		}
		if diagRecovered.RejectedRateLimit != 0 {
			t.Fatalf("expected zero RejectedRateLimit before post-recovery probes, got %d", diagRecovered.RejectedRateLimit)
		}

		assertAcceptanceMatrixSameEpoch(t, store, "after_rev5_sync")
		stAfterMatrix := readStateFile(t, dir)
		if len(stAfterMatrix.Entries) != 1 || stAfterMatrix.Entries[0].Count != 1 {
			t.Fatalf("expected crash_durable count=1 untouched while FC-02 latched, got %+v", stAfterMatrix)
		}

		// 4. Restart at same epoch=1, rev=5: crash_durable remains 503, intact counter on disk, non-quota & runtime_local admitted.
		if err := store.Close(); err != nil {
			t.Fatalf("store.Close: %v", err)
		}
		closedStore1 = true
		store2 := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		defer func() { _ = store2.Close() }()
		if diag2 := store2.Diagnostics(); !diag2.DurableRollbackLatched || diag2.DurableRollbackLatchedEpoch != 1 ||
			diag2.DurablePendingRevisionSync || diag2.DurableStateHealthy || diag2.DurableEntryCount != 1 {
			t.Fatalf("unexpected diagnostics after restart at epoch=1 rev=5: %+v", diag2)
		}
		if err := store2.Apply(makeSnap(now, 5, 1, 2)); err != nil {
			t.Fatalf("store2 Apply(rev=5, epoch=1): %v", err)
		}
		assertAcceptanceMatrixSameEpoch(t, store2, "after_restart_epoch1_rev5")
		stRestart := readStateFile(t, dir)
		if stRestart.LastAppliedRevision != 5 || len(stRestart.Entries) != 1 || stRestart.Entries[0].Count != 1 {
			t.Fatalf("expected intact counter count=1 on disk after restart, got %+v", stRestart)
		}

		// 5. Explicit restoreEpoch bump (epoch=2, rev=1): clears FC-02 latch and initFailed, crash_durable recovers to 200 OK.
		if err := store2.Apply(makeSnap(now, 1, 2, 2)); err != nil {
			t.Fatalf("store2 Apply(rev=1, epoch=2): %v", err)
		}
		if diag3 := store2.Diagnostics(); !diag3.DurableStateHealthy || diag3.DurableRollbackLatched ||
			diag3.DurableRollbackLatchedEpoch != 0 || diag3.DurableInitFailed || diag3.DurablePersistUncertain || diag3.RestoreEpoch != 2 {
			t.Fatalf("expected clean healthy state after epoch=2 recovery, got %+v", diag3)
		}
		metaEpoch2 := readMetaFile(t, dir)
		if metaEpoch2.RestoreEpoch != 2 || metaEpoch2.LastAppliedRevision != 1 || metaEpoch2.RollbackLatchedEpoch != 0 || metaEpoch2.RollbackReason != "" {
			t.Fatalf("expected cleared rollback latch in policy-meta.json at epoch=2, got %+v", metaEpoch2)
		}
		assertPostEpochRecoveryMatrix(t, store2, "subtest_a_epoch2_recovery")
	})

	t.Run("Subtest B: post-rename syncDirectory rollback latch failure after partial rev4->rev5 commit", func(t *testing.T) {
		now := baseNow
		dir := filepath.Join(t.TempDir(), "ingress-state")
		store := NewPolicyStore(nil, WithDurableStateDir(dir), WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
		defer func() { _ = store.Close() }()

		if err := store.Apply(makeSnap(now, 4, 1, 10)); err != nil {
			t.Fatalf("Apply(rev=4, epoch=1): %v", err)
		}
		if dec := sendReq(store, secretDur); !dec.Allowed {
			t.Fatalf("rev4 crash_durable req1 denied: %+v", dec)
		}

		// 1. Partial same-epoch rev4 -> rev5 commit: policy-meta.json advances to rev5, state rename aborted.
		store.durableState.setTestHooks(nil, func() error {
			return errors.New("simulated fail after meta rename before state rename")
		}, nil, nil, nil)
		if err := store.Apply(makeSnap(now, 5, 1, 2)); err == nil {
			t.Fatal("expected partial Apply(rev=5, epoch=1) failure")
		}

		// 2. Rollback latch write fails post-rename on syncDirectory (syncDirFn).
		store.durableState.setTestHooks(nil, nil, nil, nil, func(string) error {
			return errors.New("simulated EIO on syncDirectory")
		})
		if err := store.Apply(makeSnap(now, 4, 1, 10)); err == nil {
			t.Fatal("expected rollback Apply(rev=4, epoch=1) failure")
		}
		diagFault := store.Diagnostics()
		if !diagFault.DurablePendingRevisionSync || !diagFault.DurableInitFailed || !diagFault.DurablePersistUncertain ||
			!diagFault.DurableRollbackLatched || diagFault.DurableRollbackLatchedEpoch != 1 || diagFault.DurableStateHealthy {
			t.Fatalf("unexpected diagnostics during post-rename syncDir fault: %+v", diagFault)
		}
		assertAllThreeFailClosed503(t, store, "combined_fault_post_rename_sync")

		// 3. Retry Apply(rev=5) twice while syncDirFn STILL fails:
		//    - Retry 1 replaces quota-state.json at rev=5 (stateReplaced=true), clears pendingRevisionSync,
		//      keeps pendingRevisionBarrier=true, and MUST set metaPersisted=false.
		//    - Retry 2 (now pendingRevisionSync=false and rev==5) MUST still attempt dir sync because
		//      persistLocked cleared metaPersisted on syncDirectory failure, keeping barrier active!
		for retry := 1; retry <= 2; retry++ {
			if err := store.Apply(makeSnap(now, 5, 1, 2)); err == nil {
				t.Fatalf("expected retry %d Apply(rev=5, epoch=1) to fail while syncDirFn fails", retry)
			}
			if !store.durableState.hasPendingRevisionBarrier() {
				t.Fatalf("retry %d: expected pendingRevisionBarrier to remain active while syncDirFn fails", retry)
			}
			assertAllThreeFailClosed503(t, store, fmt.Sprintf("retry_%d_sync_still_failing", retry))
		}

		// 4. Storage heals + same-epoch Apply(rev=5) succeeds, syncs meta+state, preserves count=1, clears barrier.
		store.durableState.setTestHooks(nil, nil, nil, nil, nil)
		if err := store.Apply(makeSnap(now, 5, 1, 2)); err != nil {
			t.Fatalf("recovery Apply(rev=5, epoch=1) failed after syncDirFn healed: %v", err)
		}
		if store.durableState.hasPendingRevisionBarrier() {
			t.Fatal("expected pendingRevisionBarrier cleared after healed Apply(rev=5)")
		}
		diagRecovered := store.Diagnostics()
		if diagRecovered.DurablePendingRevisionSync || !diagRecovered.DurableRollbackLatched || diagRecovered.DurableRollbackLatchedEpoch != 1 ||
			!diagRecovered.DurableInitFailed || !diagRecovered.DurablePersistUncertain || diagRecovered.DurableStateHealthy {
			t.Fatalf("unexpected diagnostics after healed Apply(rev=5): %+v", diagRecovered)
		}
		metaSynced := readMetaFile(t, dir)
		if metaSynced.LastAppliedRevision != 5 || metaSynced.RestoreEpoch != 1 || metaSynced.RollbackLatchedEpoch != 1 || metaSynced.RollbackReason == "" {
			t.Fatalf("expected policy-meta.json synced at rev=5 with rollbackLatchedEpoch=1, got %+v", metaSynced)
		}
		stSynced := readStateFile(t, dir)
		if stSynced.LastAppliedRevision != 5 || stSynced.RestoreEpoch != 1 || len(stSynced.Entries) != 1 || stSynced.Entries[0].Count != 1 {
			t.Fatalf("expected quota-state.json synced at rev=5 preserving count=1, got %+v", stSynced)
		}
		if diagRecovered.RejectedRateLimit != 0 {
			t.Fatalf("expected zero RejectedRateLimit before post-recovery probes, got %d", diagRecovered.RejectedRateLimit)
		}

		assertAcceptanceMatrixSameEpoch(t, store, "subtest_b_after_rev5_sync")

		// 5. Explicit epoch=2 clears latch & initFailed in-process; crash_durable recovers to 200 OK.
		if err := store.Apply(makeSnap(now, 1, 2, 2)); err != nil {
			t.Fatalf("Apply(rev=1, epoch=2) failed: %v", err)
		}
		if diagFinal := store.Diagnostics(); !diagFinal.DurableStateHealthy || diagFinal.DurableRollbackLatched ||
			diagFinal.DurableRollbackLatchedEpoch != 0 || diagFinal.DurableInitFailed || diagFinal.DurablePersistUncertain || diagFinal.RestoreEpoch != 2 {
			t.Fatalf("expected healthy recovered state after epoch=2, got %+v", diagFinal)
		}
		assertPostEpochRecoveryMatrix(t, store, "subtest_b_epoch2_recovery")
	})
}
