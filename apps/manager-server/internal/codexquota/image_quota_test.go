package codexquota

import "testing"

func TestClassifyActiveLimitAndScopeResolution(t *testing.T) {
	cases := []struct {
		name        string
		activeLimit string
		conflict    bool
		want        ActiveLimitStatus
	}{
		{name: "missing empty", activeLimit: "", want: ActiveLimitMissing},
		{name: "missing spaces", activeLimit: "   ", want: ActiveLimitMissing},
		{name: "explicit premium", activeLimit: "premium", want: ActiveLimitMain},
		{name: "explicit premium uppercase trimmed", activeLimit: "  PREMIUM  ", want: ActiveLimitMain},
		{name: "explicit imagegen", activeLimit: "imagegen_premium", want: ActiveLimitImage},
		{name: "explicit imagegen mixed case", activeLimit: " ImageGen_Premium ", want: ActiveLimitImage},
		{name: "conflict overrides value", activeLimit: "imagegen_premium", conflict: true, want: ActiveLimitConflict},
		{name: "conflict with empty value", activeLimit: "", conflict: true, want: ActiveLimitConflict},
		{name: "malformed control char", activeLimit: "imagegen_premium\n", want: ActiveLimitMalformed},
		{name: "malformed comma list", activeLimit: "imagegen_premium, premium", want: ActiveLimitMalformed},
		{name: "malformed leading symbol", activeLimit: "$imagegen_premium", want: ActiveLimitMalformed},
		{name: "unknown hyphenated imagegen", activeLimit: "imagegen-premium", want: ActiveLimitUnknown},
		{name: "unknown spark codename", activeLimit: "codex_bengalfox", want: ActiveLimitUnknown},
		{name: "unknown future pool", activeLimit: "video_premium", want: ActiveLimitUnknown},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClassifyActiveLimit(tc.activeLimit, tc.conflict); got != tc.want {
				t.Fatalf("ClassifyActiveLimit(%q, %v) = %q, want %q", tc.activeLimit, tc.conflict, got, tc.want)
			}
		})
	}

	// Conflict and malformed fail closed (ok=false).
	if _, _, ok := ResolveUsageScopeWithActiveLimit("imagegen_premium", true, "/v1/responses", "", "gpt-5.4", "", "", ""); ok {
		t.Fatalf("conflict active_limit must fail closed")
	}
	if _, _, ok := ResolveUsageScopeWithActiveLimit("premium\r\n", false, "/v1/responses", "", "gpt-5.4", "", "", ""); ok {
		t.Fatalf("malformed active_limit must fail closed")
	}
	if _, _, ok := ResolveUsageScopeWithActiveLimit("\n", false, "/v1/responses", "", "gpt-5.4", "", "", ""); ok {
		t.Fatalf("control-only active_limit must fail closed")
	}

	// Explicit imagegen_premium overrides text model and uses codex:imagegen.
	scope, inv, ok := ResolveUsageScopeWithActiveLimit("imagegen_premium", false, "/v1/responses", "", "gpt-5.4", "", "", "")
	if !ok || !IsImageScope(scope.Scope.Kind, scope.Scope.Key) || scope.ProviderWindowPrefix != ImageProviderWindowPrefix || inv != ImageInventoryScopeKey {
		t.Fatalf("imagegen_premium resolution = (%+v, %q, %v)", scope, inv, ok)
	}

	// Explicit premium overrides historical image model and empty model.
	scope, inv, ok = ResolveUsageScopeWithActiveLimit("premium", false, "/v1/images/edits", "", "gpt-image-2", "", "", "")
	if !ok || !IsMainScope(scope.Scope.Kind, scope.Scope.Key) || inv != MainInventoryScopeKey {
		t.Fatalf("explicit premium image resolution = (%+v, %q, %v)", scope, inv, ok)
	}
	scope, inv, ok = ResolveUsageScopeWithActiveLimit("premium", false, "/v1/responses", "", "", "", "", "")
	if !ok || !IsMainScope(scope.Scope.Kind, scope.Scope.Key) || inv != MainInventoryScopeKey {
		t.Fatalf("explicit premium empty model resolution = (%+v, %q, %v)", scope, inv, ok)
	}

	// Unknown active_limit on Spark keeps Spark scope; on non-Spark isolates as incomplete feature scope.
	scope, inv, ok = ResolveUsageScopeWithActiveLimit("codex_bengalfox", false, "/v1/responses", "", SparkModelID, "", "", "")
	if !ok || !IsSparkScope(scope.Scope) || inv != MainInventoryScopeKey {
		t.Fatalf("spark codex_bengalfox resolution = (%+v, %q, %v)", scope, inv, ok)
	}
	scope, inv, ok = ResolveUsageScopeWithActiveLimit("future_pool", false, "/v1/responses", "", "gpt-5.4", "", "", "")
	if !ok || IsMainScope(scope.Scope.Kind, scope.Scope.Key) || IsImageScope(scope.Scope.Kind, scope.Scope.Key) || scope.Scope.Complete {
		t.Fatalf("unknown future_pool must stay isolated from main/image: (%+v, %q, %v)", scope, inv, ok)
	}

	// Missing active_limit on image-shaped path/endpoint/model refuses to write either main or image snapshot.
	if _, _, ok := ResolveUsageScopeWithActiveLimit("", false, "/v1/responses", "", "gpt-image-1", "", "", ""); ok {
		t.Fatalf("missing active_limit on gpt-image-1 must fail closed")
	}
	if _, _, ok := ResolveUsageScopeWithActiveLimit("", false, "/v1/images/generations", "", "gpt-5.4", "", "", ""); ok {
		t.Fatalf("missing active_limit on /v1/images/generations must fail closed")
	}
	if _, _, ok := ResolveUsageScopeWithActiveLimit("", false, "/v1/responses", "POST /v1/images/edits", "gpt-5.4", "", "", ""); ok {
		t.Fatalf("missing active_limit with image endpoint must fail closed")
	}

	// Cross-source #1666 parity in ClassifyEventQuotaPoolAttribution (bounded output).
	attrCases := []struct {
		name string
		meta string
		raw  string
		path string
		want string
	}{
		{"raw_only_image", `{}`, `{"response_headers":{"X-Codex-Active-Limit":"imagegen_premium"}}`, "/v1/responses", QuotaAttributionImage},
		{"meta_image_raw_premium_conflict", `{"quota":{"active_limit":"imagegen_premium"}}`, `{"response_headers":{"X-Codex-Active-Limit":"premium"}}`, "/v1/responses", QuotaAttributionConflict},
		{"null_conflict_flag", `{"quota":{"active_limit":"imagegen_premium","active_limit_conflict":null}}`, ``, "/v1/responses", QuotaAttributionConflict},
		{"duplicate_conflict_flag_false_true", `{"quota":{"active_limit":"imagegen_premium","active_limit_conflict":false,"active_limit_conflict":true}}`, ``, "/v1/responses", QuotaAttributionConflict},
		{"json_escaped_duplicate_conflict", `{"quota":{"\u0061ctive_limit":"premium","active_limit":"imagegen_premium"}}`, ``, "/v1/responses", QuotaAttributionConflict},
		{"identical_duplicate_allowed", `{"quota":{"active_limit":"imagegen_premium","active_limit":"imagegen_premium"}}`, ``, "/v1/responses", QuotaAttributionImage},
		{"invalid_json_without_marker", `{bad json`, ``, "/v1/responses", QuotaAttributionConflict},
		{"invalid_raw_json", `{}`, `{bad raw`, "/v1/responses", QuotaAttributionConflict},
		{"control_only_active_limit", `{"quota":{"active_limit":"\n"}}`, ``, "/v1/responses", QuotaAttributionConflict},
		{"bounded_unknown_1", `{"quota":{"active_limit":"future_pool_alpha"}}`, ``, "/v1/responses", QuotaAttributionUnknown},
		{"bounded_unknown_2", `{"quota":{"active_limit":"future_pool_beta"}}`, ``, "/v1/responses", QuotaAttributionUnknown},
	}
	for _, tc := range attrCases {
		if got := ClassifyEventQuotaPoolAttribution(tc.meta, tc.raw, tc.path, ""); got != tc.want {
			t.Fatalf("ClassifyEventQuotaPoolAttribution(%s) = %q, want %q", tc.name, got, tc.want)
		}
	}

	// Provider window and additional scope recognition.
	if got := ResolveProviderWindowScope("imagegen-premium-0-window-1d-0", "", ModelScope{Kind: "all"}); !IsImageScope(got.Kind, got.Key) {
		t.Fatalf("ResolveProviderWindowScope(imagegen) = %+v", got)
	}
	if got := InferScopeFromProviderWindowID("imagegen-premium-0-window-12h-0"); !IsImageScope(got.Kind, got.Key) {
		t.Fatalf("InferScopeFromProviderWindowID(imagegen 12h) = %+v", got)
	}
	if got := ResolveAdditionalScope(AdditionalScopeInput{MeteredFeature: "imagegen_premium"}); !IsImageScope(got.Scope.Kind, got.Scope.Key) || got.ProviderWindowPrefix != ImageProviderWindowPrefix {
		t.Fatalf("ResolveAdditionalScope(imagegen_premium) = %+v", got)
	}
}

func TestMatchCodexPoolUsageMatrix(t *testing.T) {
	mainScope := MainScope()
	imageScope := ImageScope()
	sparkScope := SparkScope()

	type want struct {
		matched   bool
		unmatched bool
	}
	cases := []struct {
		name         string
		attribution  string
		requestModel string
		billingModel string
		main         want
		image        want
		spark        want
	}{
		{
			name:         "explicit premium text",
			attribution:  QuotaAttributionMain,
			requestModel: "gpt-5.4",
			billingModel: "gpt-5.4",
			main:         want{matched: true},
			image:        want{matched: false},
			spark:        want{matched: false},
		},
		{
			name:         "explicit premium historical image",
			attribution:  QuotaAttributionMain,
			requestModel: "gpt-image-2",
			billingModel: "gpt-image-2",
			main:         want{matched: true},
			image:        want{matched: false},
			spark:        want{matched: false},
		},
		{
			name:         "explicit imagegen on responses model",
			attribution:  QuotaAttributionImage,
			requestModel: "gpt-5.4",
			billingModel: "gpt-5.4",
			main:         want{matched: false},
			image:        want{matched: true},
			spark:        want{matched: false},
		},
		{
			name:         "explicit imagegen on spark model overrides model",
			attribution:  QuotaAttributionImage,
			requestModel: SparkModelID,
			billingModel: SparkModelID,
			main:         want{matched: false},
			image:        want{matched: true},
			spark:        want{matched: false},
		},
		{
			name:         "missing active_limit normal text",
			attribution:  QuotaAttributionNone,
			requestModel: "gpt-5.4",
			billingModel: "gpt-5.4",
			main:         want{matched: true},
			image:        want{matched: false},
			spark:        want{matched: false},
		},
		{
			name:         "missing active_limit image path stays unattributed",
			attribution:  QuotaAttributionMissingImagePath,
			requestModel: "custom-image-alias",
			billingModel: "custom-image-alias",
			main:         want{unmatched: true},
			image:        want{unmatched: true},
			spark:        want{matched: false},
		},
		{
			name:         "missing active_limit gpt-image model stays unattributed",
			attribution:  QuotaAttributionNone,
			requestModel: "gpt-image-1",
			billingModel: "gpt-image-1",
			main:         want{unmatched: true},
			image:        want{unmatched: true},
			spark:        want{matched: false},
		},
		{
			name:         "conflict never degrades to missing",
			attribution:  QuotaAttributionConflict,
			requestModel: "gpt-5.4",
			billingModel: "gpt-5.4",
			main:         want{unmatched: true},
			image:        want{unmatched: true},
			spark:        want{matched: false},
		},
		{
			name:         "conflict on spark model marks spark unmatched",
			attribution:  QuotaAttributionConflict,
			requestModel: SparkModelID,
			billingModel: SparkModelID,
			main:         want{unmatched: true},
			image:        want{unmatched: true},
			spark:        want{unmatched: true},
		},
		{
			name:         "malformed active_limit stays unmatched",
			attribution:  QuotaAttributionMalformed,
			requestModel: "gpt-5.4",
			billingModel: "gpt-5.4",
			main:         want{unmatched: true},
			image:        want{unmatched: true},
			spark:        want{matched: false},
		},
		{
			name:         "unknown explicit pool on text model stays unmatched",
			attribution:  QuotaAttributionUnknown,
			requestModel: "gpt-5.4",
			billingModel: "gpt-5.4",
			main:         want{unmatched: true},
			image:        want{unmatched: true},
			spark:        want{matched: false},
		},
		{
			name:         "spark with codex_bengalfox excluded cleanly from main and image",
			attribution:  QuotaAttributionUnknown,
			requestModel: SparkModelID,
			billingModel: SparkModelID,
			main:         want{matched: false},
			image:        want{matched: false},
			spark:        want{matched: true},
		},
		{
			name:         "archived missing raw event fails closed",
			attribution:  QuotaAttributionArchivedMissing,
			requestModel: "gpt-5.4",
			billingModel: "gpt-5.4",
			main:         want{unmatched: true},
			image:        want{unmatched: true},
			spark:        want{matched: false},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if m, u := MatchCodexPoolUsage(mainScope, tc.attribution, tc.requestModel, tc.billingModel); m != tc.main.matched || u != tc.main.unmatched {
				t.Fatalf("main match = (%v, %v), want (%v, %v)", m, u, tc.main.matched, tc.main.unmatched)
			}
			if m, u := MatchCodexPoolUsage(imageScope, tc.attribution, tc.requestModel, tc.billingModel); m != tc.image.matched || u != tc.image.unmatched {
				t.Fatalf("image match = (%v, %v), want (%v, %v)", m, u, tc.image.matched, tc.image.unmatched)
			}
			if m, u := MatchCodexPoolUsage(sparkScope, tc.attribution, tc.requestModel, tc.billingModel); m != tc.spark.matched || u != tc.spark.unmatched {
				t.Fatalf("spark match = (%v, %v), want (%v, %v)", m, u, tc.spark.matched, tc.spark.unmatched)
			}
		})
	}
}
