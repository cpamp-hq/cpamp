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
		shard := store.runtimeQuota.shardFor("key-del")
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
		if diag := store2.Diagnostics(); !diag.DurableStateHealthy || diag.DurableInitFailed || diag.DurablePendingEpochReset || diag.DurableLedgerCorrupt {
			t.Fatalf("expected healthy startup on same-epoch meta.Rev>state.Rev, got %+v", diag)
		}
		if err := store2.Apply(makeSnapAt(now, 5, 1, "inst-a")); err != nil {
			t.Fatalf("store2 Apply(5, 1): %v", err)
		}
		// Must preserve count=1/2 from rev 4 within the same 60s window: advance 1s to refill 1 RPM token!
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
		cnt := store.durableState.entries[quotaCounterKey{keyID: "key-dur", policyID: testPolicyID1, ruleID: testRuleID1}].count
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
			keyID:    fmt.Sprintf("synthetic-cap-%04d", i),
			policyID: testPolicyID1,
			ruleID:   testRuleID2,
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
		"durableLedgerCorrupt",
		"durablePersistUncertain",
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

