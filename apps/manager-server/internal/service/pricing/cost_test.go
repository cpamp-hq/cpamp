package pricing

import (
	"math"
	"testing"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
)

func TestCostForModelSeparatesCachedInputTokens(t *testing.T) {
	prices := map[string]model.ModelPrice{
		"gpt-cached": {Prompt: 2, Completion: 4, Cache: 1},
	}

	cost := CostForModel("gpt-cached", ModelTokens{
		InputTokens:  1_000_000,
		OutputTokens: 500_000,
		CachedTokens: 250_000,
	}, prices)

	if math.Abs(cost-3.75) > 0.000001 {
		t.Fatalf("cost = %v, want 3.75", cost)
	}
}

func TestCostForModelDoesNotCreateNegativePromptCost(t *testing.T) {
	prices := map[string]model.ModelPrice{
		"gpt-cached": {Prompt: 10, Cache: 1},
	}

	cost := CostForModel("gpt-cached", ModelTokens{
		InputTokens:  100_000,
		CachedTokens: 250_000,
	}, prices)

	if math.Abs(cost-0.25) > 0.000001 {
		t.Fatalf("cost = %v, want 0.25", cost)
	}
}

func TestCostForModelPricesFineGrainedCacheOutsideInput(t *testing.T) {
	prices := map[string]model.ModelPrice{
		"claude-cached": {Prompt: 2, Completion: 4, Cache: 1, CacheRead: 1, CacheCreation: 3},
	}

	cost := CostForModel("claude-cached", ModelTokens{
		InputTokens:         2_600_000,
		OutputTokens:        250_000,
		CachedTokens:        0,
		CacheReadTokens:     2_000_000,
		CacheCreationTokens: 100_000,
	}, prices)

	if math.Abs(cost-4.3) > 0.000001 {
		t.Fatalf("cost = %v, want 4.3", cost)
	}
}

func TestCostForModelPricesResidualCompatCachedWithFineGrainedCache(t *testing.T) {
	prices := map[string]model.ModelPrice{
		"mixed-cache": {Prompt: 2, Completion: 4, Cache: 1, CacheRead: 0.5, CacheCreation: 3},
	}

	cost := CostForModel("mixed-cache", ModelTokens{
		InputTokens:         1_300_000,
		CachedTokens:        100_000,
		CacheReadTokens:     200_000,
		CacheCreationTokens: 100_000,
	}, prices)

	if math.Abs(cost-2.3) > 0.000001 {
		t.Fatalf("cost = %v, want 2.3", cost)
	}
}

func TestCostForModelDoesNotDoubleBillOpenAICacheMirror(t *testing.T) {
	prices := map[string]model.ModelPrice{
		"gpt-5.4-mini": {Prompt: 2, Cache: 1, CacheRead: 1},
	}
	cost := CostForModel("gpt-5.4-mini", ModelTokens{
		InputTokens:     1_000_000,
		CacheReadTokens: 400_000,
	}, prices)
	if math.Abs(cost-1.6) > 0.000001 {
		t.Fatalf("cost = %v, want 1.6", cost)
	}
}

func TestCostForModelAppliesContextTierToWholeAggregate(t *testing.T) {
	prices := map[string]model.ModelPrice{
		"tiered-model": {
			Prompt: 1, Completion: 2,
			ContextTiers: []model.ModelPriceContextTier{
				{ThresholdTokens: 100, Prompt: 3, Completion: 4, PromptConfigured: true, CompletionConfigured: true},
			},
		},
	}
	cost := CostForModel("tiered-model", ModelTokens{
		ContextThresholdTokens: 100,
		InputTokens:            1_000_000,
		OutputTokens:           500_000,
	}, prices)
	if math.Abs(cost-5) > 0.000001 {
		t.Fatalf("tiered cost = %v, want 5", cost)
	}
	baseCost := CostForModel("tiered-model", ModelTokens{
		ContextThresholdTokens: model.ModelPriceBaseContextThreshold,
		InputTokens:            1_000_000,
		OutputTokens:           500_000,
	}, prices)
	if math.Abs(baseCost-2) > 0.000001 {
		t.Fatalf("base-band cost = %v, want 2", baseCost)
	}
}

func TestContextTierOverridesLegacyLongContextPricing(t *testing.T) {
	prices := map[string]model.ModelPrice{
		"gpt-5.6-sol": {
			Prompt: 5, Completion: 30,
			ContextTiers: []model.ModelPriceContextTier{
				{ThresholdTokens: 272_000, Prompt: 10, Completion: 40, PromptConfigured: true, CompletionConfigured: true},
			},
		},
	}
	cost := CostForModel("gpt-5.6-sol", ModelTokens{
		ContextThresholdTokens: 272_000,
		InputTokens:            1_000_000,
		LongInputTokens:        1_000_000,
	}, prices)
	if math.Abs(cost-10) > 0.000001 {
		t.Fatalf("generic context-tier cost = %v, want 10", cost)
	}
}

func TestContextTierDoesNotStackPriorityMultiplier(t *testing.T) {
	prices := map[string]model.ModelPrice{
		"gpt-5.6-sol": {
			Prompt: 5, Completion: 30,
			ContextTiers: []model.ModelPriceContextTier{
				{ThresholdTokens: 272_000, Prompt: 10, Completion: 40, PromptConfigured: true, CompletionConfigured: true},
			},
			ServiceTiers: []model.ModelPriceServiceTier{
				{Mode: "fast", ServiceTier: "priority", Prompt: 12.5, Completion: 75, PromptConfigured: true, CompletionConfigured: true},
			},
		},
	}
	tokens := ModelTokens{
		ContextThresholdTokens: 272_000,
		InputTokens:            1_000_000,
		LongInputTokens:        1_000_000,
	}
	standard := CostForModelWithServiceTier("gpt-5.6-sol", "default", tokens, prices)
	priority := CostForModelWithServiceTier("gpt-5.6-sol", "priority", tokens, prices)
	if math.Abs(priority-standard) > 0.000001 {
		t.Fatalf("priority context-tier cost = %v, want standard context-tier cost %v", priority, standard)
	}
}

func TestExplicitFastPriceAppliesToBaseContextBandForFastAndPriority(t *testing.T) {
	prices := map[string]model.ModelPrice{
		"gpt-5.5": {
			Prompt: 5, Completion: 30,
			ContextTiers: []model.ModelPriceContextTier{
				{ThresholdTokens: 272_000, Prompt: 10, Completion: 45, PromptConfigured: true, CompletionConfigured: true},
			},
			ServiceTiers: []model.ModelPriceServiceTier{
				{Mode: "fast", ServiceTier: "priority", Prompt: 12.5, Completion: 75, PromptConfigured: true, CompletionConfigured: true},
			},
		},
	}
	tokens := ModelTokens{
		ContextThresholdTokens: model.ModelPriceBaseContextThreshold,
		InputTokens:            100_000,
		OutputTokens:           10_000,
	}
	for _, tier := range []string{"fast", "priority"} {
		if got := CostForModelWithServiceTier("gpt-5.5", tier, tokens, prices); math.Abs(got-2) > 0.000001 {
			t.Fatalf("%s base-band cost = %v, want 2", tier, got)
		}
	}
	if got := CostForModelWithServiceTier("gpt-5.5", "default", tokens, prices); math.Abs(got-0.8) > 0.000001 {
		t.Fatalf("default base-band cost = %v, want 0.8", got)
	}
}

func TestExplicitFastBaseBandDoesNotReenableLegacyLongContext(t *testing.T) {
	prices := map[string]model.ModelPrice{
		"gpt-5.5": {
			Prompt: 5, Completion: 30,
			ContextTiers: []model.ModelPriceContextTier{
				{ThresholdTokens: 500_000, Prompt: 10, Completion: 45, PromptConfigured: true, CompletionConfigured: true},
			},
			ServiceTiers: []model.ModelPriceServiceTier{
				{Mode: "fast", ServiceTier: "priority", Prompt: 10, Completion: 20, PromptConfigured: true, CompletionConfigured: true},
			},
		},
	}
	tokens := ModelTokens{
		ContextThresholdTokens: model.ModelPriceBaseContextThreshold,
		InputTokens:            300_000,
		OutputTokens:           100_000,
		LongInputTokens:        300_000,
		LongOutputTokens:       100_000,
	}
	if got := CostForModelWithServiceTier("gpt-5.5", "priority", tokens, prices); math.Abs(got-5) > 0.000001 {
		t.Fatalf("priority base-band cost = %v, want 5", got)
	}
}

func TestLegacyLongContextPriceOverridesExplicitFastPrice(t *testing.T) {
	prices := map[string]model.ModelPrice{
		"gpt-5.5": {
			Prompt: 5, Completion: 30,
			ServiceTiers: []model.ModelPriceServiceTier{
				{Mode: "fast", ServiceTier: "priority", Prompt: 12.5, Completion: 75, PromptConfigured: true, CompletionConfigured: true},
			},
		},
	}
	tokens := ModelTokens{
		InputTokens:      300_000,
		OutputTokens:     100_000,
		LongInputTokens:  300_000,
		LongOutputTokens: 100_000,
	}
	if got := CostForModelWithServiceTier("gpt-5.5", "priority", tokens, prices); math.Abs(got-7.5) > 0.000001 {
		t.Fatalf("priority long-context cost = %v, want 7.5", got)
	}
}

func TestLegacyLongContextAppliesServiceTierOnlyToShortSegment(t *testing.T) {
	tokens := ModelTokens{
		InputTokens:     400_000,
		LongInputTokens: 300_000,
	}
	tests := []struct {
		name   string
		prices map[string]model.ModelPrice
	}{
		{
			name: "explicit fast price",
			prices: map[string]model.ModelPrice{
				"gpt-5.5": {
					Prompt: 5,
					ServiceTiers: []model.ModelPriceServiceTier{
						{Mode: "fast", ServiceTier: "priority", Prompt: 12.5, PromptConfigured: true},
					},
				},
			},
		},
		{
			name: "compatibility multiplier",
			prices: map[string]model.ModelPrice{
				"gpt-5.5": {Prompt: 5},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := CostForModelWithServiceTier("gpt-5.5", "priority", tokens, tt.prices); math.Abs(got-4.25) > 0.000001 {
				t.Fatalf("mixed priority cost = %v, want 4.25", got)
			}
		})
	}
}

func TestLegacyLongContextSplitsEveryTokenBucketForPriorityPricing(t *testing.T) {
	prices := map[string]model.ModelPrice{
		"gpt-5.5": {
			Prompt: 5, Completion: 10, Cache: 1, CacheRead: 2, CacheCreation: 3,
			ServiceTiers: []model.ModelPriceServiceTier{
				{
					Mode: "fast", ServiceTier: "priority",
					Prompt: 10, Completion: 20, Cache: 2, CacheRead: 4, CacheCreation: 6,
					PromptConfigured: true, CompletionConfigured: true, CacheConfigured: true,
					CacheReadConfigured: true, CacheCreationConfigured: true,
				},
			},
		},
	}
	tokens := ModelTokens{
		InputTokens:             400_000,
		OutputTokens:            40_000,
		CachedTokens:            40_000,
		CacheReadTokens:         40_000,
		CacheCreationTokens:     40_000,
		LongInputTokens:         300_000,
		LongOutputTokens:        30_000,
		LongCachedTokens:        30_000,
		LongCacheReadTokens:     30_000,
		LongCacheCreationTokens: 30_000,
	}
	if got := CostForModelWithServiceTier("gpt-5.5", "priority", tokens, prices); math.Abs(got-3.93) > 0.000001 {
		t.Fatalf("mixed priority token-bucket cost = %v, want 3.93", got)
	}
}

func TestLegacyLongContextKeepsFlexAndBatchDiscounts(t *testing.T) {
	prices := map[string]model.ModelPrice{"gpt-5.5": {Prompt: 5}}
	tokens := ModelTokens{
		InputTokens:     400_000,
		LongInputTokens: 300_000,
	}
	standard := CostForModelWithServiceTier("gpt-5.5", "default", tokens, prices)
	for _, tier := range []string{"flex", "batch"} {
		if got := CostForModelWithServiceTier("gpt-5.5", tier, tokens, prices); math.Abs(got-standard*0.5) > 0.000001 {
			t.Fatalf("%s mixed long-context cost = %v, want %v", tier, got, standard*0.5)
		}
	}
}

func TestLegacyLongContextUsesExplicitNonPriorityServiceTierPrice(t *testing.T) {
	prices := map[string]model.ModelPrice{
		"gpt-5.5": {
			Prompt: 5,
			ServiceTiers: []model.ModelPriceServiceTier{
				{Mode: "batch", ServiceTier: "batch", Prompt: 2, PromptConfigured: true},
			},
		},
	}
	tokens := ModelTokens{InputTokens: 300_000, LongInputTokens: 300_000}
	if got := CostForModelWithServiceTier("gpt-5.5", "batch", tokens, prices); math.Abs(got-1.2) > 0.000001 {
		t.Fatalf("explicit batch long-context cost = %v, want 1.2", got)
	}
}

func TestCostCandidatesUseClassifiedPricingModel(t *testing.T) {
	prices := map[string]model.ModelPrice{
		"display-model": {Prompt: 1},
		"priced-alias": {
			Prompt: 2,
			ContextTiers: []model.ModelPriceContextTier{
				{ThresholdTokens: 100, Prompt: 7, PromptConfigured: true},
			},
		},
	}
	cost := CostForModelCandidatesWithServiceTier(
		[]string{"missing-resolved", "display-model"},
		"default",
		ModelTokens{
			PricingModel:           "priced-alias",
			ContextThresholdTokens: 100,
			InputTokens:            1_000_000,
		},
		prices,
	)
	if math.Abs(cost-7) > 0.000001 {
		t.Fatalf("classified pricing-model cost = %v, want 7", cost)
	}
}

func TestServiceTierMultiplier(t *testing.T) {
	tests := []struct {
		name        string
		model       string
		serviceTier string
		want        float64
	}{
		{name: "gpt-5.4 default", model: "gpt-5.4", serviceTier: "default", want: 1},
		{name: "gpt-5.6 priority", model: "gpt-5.6-sol", serviceTier: "priority", want: 2},
		{name: "namespaced gpt-5.6 fast", model: "openai/gpt-5.6-terra", serviceTier: "fast", want: 2},
		{name: "gpt-5.4 priority", model: "gpt-5.4", serviceTier: "priority", want: 2},
		{name: "gpt-5.4 fast", model: "gpt-5.4", serviceTier: "fast", want: 2},
		{name: "gpt-5.4 mini priority", model: "gpt-5.4-mini", serviceTier: "priority", want: 2},
		{name: "gpt-5.5 priority", model: "gpt-5.5", serviceTier: "priority", want: 2.5},
		{name: "gpt-5.3 codex priority", model: "gpt-5.3-codex", serviceTier: "priority", want: 2},
		{name: "unknown tier", model: "gpt-5.4", serviceTier: "accelerated", want: 1},
		{name: "unknown priority model", model: "gpt-unknown", serviceTier: "priority", want: 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ServiceTierMultiplier(tt.model, tt.serviceTier)
			if got != tt.want {
				t.Fatalf("ServiceTierMultiplier(%q, %q) = %v, want %v", tt.model, tt.serviceTier, got, tt.want)
			}
		})
	}
}

func TestCostForGPT56UsesOfficialFallbackPrice(t *testing.T) {
	cost := CostForModel("openai/gpt-5.6-sol", ModelTokens{
		InputTokens:         1_000_000,
		OutputTokens:        100_000,
		CachedTokens:        100_000,
		CacheReadTokens:     200_000,
		CacheCreationTokens: 100_000,
	}, nil)

	if math.Abs(cost-6.775) > 0.000001 {
		t.Fatalf("fallback cost = %v, want 6.775", cost)
	}
}

func TestCostForGPT56PrefersConfiguredBasePrice(t *testing.T) {
	prices := map[string]model.ModelPrice{
		"gpt-5.6-sol": {Prompt: 9, Completion: 18},
	}

	cost := CostForModel("gpt-5.6-sol", ModelTokens{InputTokens: 1_000_000}, prices)
	if math.Abs(cost-9) > 0.000001 {
		t.Fatalf("configured cost = %v, want 9", cost)
	}
}

func TestCostForGPT56AppliesLongContextMultipliers(t *testing.T) {
	tokens := ModelTokens{
		InputTokens:             1_000_000,
		OutputTokens:            100_000,
		CacheReadTokens:         200_000,
		CacheCreationTokens:     100_000,
		LongInputTokens:         1_000_000,
		LongOutputTokens:        100_000,
		LongCacheReadTokens:     200_000,
		LongCacheCreationTokens: 100_000,
	}

	cost := CostForModel("gpt-5.6-sol", tokens, nil)
	if math.Abs(cost-12.95) > 0.000001 {
		t.Fatalf("long-context cost = %v, want 12.95", cost)
	}
}

func TestCostForGPT56KeepsExactly272KAtStandardRates(t *testing.T) {
	cost := CostForModel("gpt-5.6-luna", ModelTokens{
		InputTokens:  272_000,
		OutputTokens: 100_000,
	}, nil)

	if math.Abs(cost-0.872) > 0.000001 {
		t.Fatalf("272K cost = %v, want 0.872", cost)
	}
}

func TestCostForGPT56UsesPromptRatiosWhenCachePricesAreMissing(t *testing.T) {
	prices := map[string]model.ModelPrice{
		"gpt-5.6-terra": {Prompt: 10, Completion: 20, Cache: 10},
	}
	cost := CostForModelWithServiceTier("gpt-5.6-terra", "priority", ModelTokens{
		InputTokens:         1_000_000,
		CacheReadTokens:     200_000,
		CacheCreationTokens: 100_000,
	}, prices)

	if math.Abs(cost-16.9) > 0.000001 {
		t.Fatalf("priority fallback-ratio cost = %v, want 16.9", cost)
	}
}

func TestCostForGPT56RespectsExplicitZeroPrices(t *testing.T) {
	prices := map[string]model.ModelPrice{
		"gpt-5.6-sol": {
			Prompt: 5, Completion: 30, Cache: 0.5,
			PromptConfigured: true, CompletionConfigured: true, CacheReadConfigured: true, CacheCreationConfigured: true,
		},
	}
	cost := CostForModel("gpt-5.6-sol", ModelTokens{
		InputTokens:         250_000,
		CacheReadTokens:     150_000,
		CacheCreationTokens: 100_000,
	}, prices)

	if cost != 0 {
		t.Fatalf("explicit-zero cost = %v, want 0", cost)
	}
}

func TestCostForGPT56AliasPriceUsesResolvedModelBehavior(t *testing.T) {
	prices := map[string]model.ModelPrice{
		"internal-fast": {Prompt: 2, Completion: 4},
	}
	cost := CostForModelCandidatesWithServiceTier(
		[]string{"openai/gpt-5.6-luna", "internal-fast"},
		"default",
		ModelTokens{
			InputTokens:         1_000_000,
			CacheReadTokens:     200_000,
			CacheCreationTokens: 100_000,
		},
		prices,
	)

	if math.Abs(cost-1.69) > 0.000001 {
		t.Fatalf("alias cost = %v, want 1.69", cost)
	}
}

func TestCostForModelCandidatesKeepsResolvedNonGPTBehavior(t *testing.T) {
	prices := map[string]model.ModelPrice{
		"resolved-other": {Prompt: 2, Completion: 4},
	}
	cost := CostForModelCandidatesWithServiceTier(
		[]string{"resolved-other", "gpt-5.6-sol"},
		"priority",
		ModelTokens{InputTokens: 1_000_000, LongInputTokens: 1_000_000},
		prices,
	)

	if math.Abs(cost-2) > 0.000001 {
		t.Fatalf("resolved non-GPT cost = %v, want 2", cost)
	}
}

func TestCostForModelWithServiceTier(t *testing.T) {
	prices := map[string]model.ModelPrice{
		"gpt-5.4": {Prompt: 2.5, Completion: 5, Cache: 1},
	}

	tokens := ModelTokens{InputTokens: 1_000_000}
	if cost := CostForModelWithServiceTier("gpt-5.4", "default", tokens, prices); math.Abs(cost-2.5) > 0.000001 {
		t.Fatalf("default cost = %v, want 2.5", cost)
	}
	if cost := CostForModelWithServiceTier("gpt-5.4", "priority", tokens, prices); math.Abs(cost-5) > 0.000001 {
		t.Fatalf("priority cost = %v, want 5", cost)
	}
	if cost := CostForModelWithServiceTier("missing-model", "priority", tokens, prices); cost != 0 {
		t.Fatalf("missing model cost = %v, want 0", cost)
	}
}

func TestCostForModelCandidatesWithServiceTierFallsBackToRequestedModel(t *testing.T) {
	prices := map[string]model.ModelPrice{
		"gpt-5.4": {Prompt: 2.5, Completion: 5, Cache: 1},
	}

	cost := CostForModelCandidatesWithServiceTier(
		[]string{"missing-upstream", "gpt-5.4"},
		"priority",
		ModelTokens{InputTokens: 1_000_000},
		prices,
	)

	if math.Abs(cost-2.5) > 0.000001 {
		t.Fatalf("fallback cost = %v, want 2.5", cost)
	}
}

func TestCostForModelCandidatesWithServiceTierPrefersResolvedModel(t *testing.T) {
	prices := map[string]model.ModelPrice{
		"gpt-resolved": {Prompt: 1, Completion: 2, Cache: 0.5},
		"gpt-5.4":      {Prompt: 2.5, Completion: 5, Cache: 1},
	}

	cost := CostForModelCandidatesWithServiceTier(
		[]string{"gpt-resolved", "gpt-5.4"},
		"priority",
		ModelTokens{InputTokens: 1_000_000},
		prices,
	)

	if math.Abs(cost-1) > 0.000001 {
		t.Fatalf("resolved cost = %v, want 1", cost)
	}
}

func TestCostForModelWithServiceTierPreservesCacheBuckets(t *testing.T) {
	prices := map[string]model.ModelPrice{
		"gpt-5.4": {Prompt: 2, Completion: 4, Cache: 1, CacheRead: 0.5, CacheCreation: 3},
	}

	cost := CostForModelWithServiceTier("gpt-5.4", "priority", ModelTokens{
		InputTokens:         1_300_000,
		CachedTokens:        100_000,
		CacheReadTokens:     200_000,
		CacheCreationTokens: 100_000,
	}, prices)

	if math.Abs(cost-4.6) > 0.000001 {
		t.Fatalf("priority cache cost = %v, want 4.6", cost)
	}
}

func TestLongContextPremiumCoversGPT54AndGPT55(t *testing.T) {
	prices := map[string]model.ModelPrice{
		"gpt-5.4": {Prompt: 2.5, Completion: 15, Cache: 0.25},
		"gpt-5.5": {Prompt: 5, Completion: 30, Cache: 0.5},
	}
	tokens := ModelTokens{
		InputTokens:      300_000,
		OutputTokens:     100_000,
		LongInputTokens:  300_000,
		LongOutputTokens: 100_000,
	}
	if got := CostForModel("gpt-5.4", tokens, prices); math.Abs(got-3.75) > 0.000001 {
		t.Fatalf("gpt-5.4 long cost = %v, want 3.75", got)
	}
	if got := CostForModel("gpt-5.5", tokens, prices); math.Abs(got-7.5) > 0.000001 {
		t.Fatalf("gpt-5.5 long cost = %v, want 7.5", got)
	}
}

func TestLongContextDoesNotStackPriorityMultiplier(t *testing.T) {
	tokens := ModelTokens{InputTokens: 300_000, OutputTokens: 100_000, LongInputTokens: 300_000, LongOutputTokens: 100_000}
	standard := CostForModelWithServiceTier("gpt-5.6-luna", "default", tokens, nil)
	priority := CostForModelWithServiceTier("gpt-5.6-luna", "priority", tokens, nil)
	if math.Abs(priority-standard) > 0.000001 {
		t.Fatalf("priority long cost = %v, want standard long cost %v", priority, standard)
	}
}

func TestFlexUsesHalfPrice(t *testing.T) {
	prices := map[string]model.ModelPrice{"gpt-5.5": {Prompt: 5, Completion: 30, Cache: 0.5}}
	got := CostForModelWithServiceTier("gpt-5.5", "flex", ModelTokens{InputTokens: 1_000_000}, prices)
	if math.Abs(got-2.5) > 0.000001 {
		t.Fatalf("flex cost = %v, want 2.5", got)
	}
}

func BenchmarkCostForModelWithExplicitServiceTier(b *testing.B) {
	prices := map[string]model.ModelPrice{
		"gpt-5.5": {
			Prompt: 5, Completion: 30, Cache: 0.5,
			ContextTiers: []model.ModelPriceContextTier{
				{ThresholdTokens: 272_000, Prompt: 10, Completion: 45, PromptConfigured: true, CompletionConfigured: true},
			},
			ServiceTiers: []model.ModelPriceServiceTier{
				{Mode: "fast", ServiceTier: "priority", Prompt: 12.5, Completion: 75, PromptConfigured: true, CompletionConfigured: true},
			},
		},
	}
	tokens := ModelTokens{
		ContextThresholdTokens: model.ModelPriceBaseContextThreshold,
		InputTokens:            100_000,
		OutputTokens:           10_000,
	}
	b.ReportAllocs()
	var cost float64
	for b.Loop() {
		cost = CostForModelWithServiceTier("gpt-5.5", "priority", tokens, prices)
	}
	if cost == 0 {
		b.Fatal("cost = 0")
	}
}

func TestGeminiReasoningTokensBilledAtOutputRate(t *testing.T) {
	prices := map[string]model.ModelPrice{
		"gemini-2.5-pro":    {Prompt: 1.25, Completion: 10.0, Cache: 0.3125},
		"gpt-5.5":           {Prompt: 5.0, Completion: 30.0, Cache: 0.5},
		"claude-sonnet-4-5": {Prompt: 3.0, Completion: 15.0, CacheRead: 0.3, CacheCreation: 3.75},
	}
	geminiCost := CostForModel("gemini-2.5-pro", ModelTokens{
		InputTokens:     1_000_000,
		OutputTokens:    500_000,
		ReasoningTokens: 500_000,
	}, prices)
	// 1M * 1.25 + (0.5M + 0.5M) * 10.0 = 11.25
	if math.Abs(geminiCost-11.25) > 0.000001 {
		t.Fatalf("gemini cost = %v, want 11.25", geminiCost)
	}

	gptCost := CostForModel("gpt-5.5", ModelTokens{
		InputTokens:     1_000_000,
		OutputTokens:    500_000,
		ReasoningTokens: 500_000,
	}, prices)
	// 1M * 5.0 + 0.5M * 30.0 = 20.0 (reasoning already included in output)
	if math.Abs(gptCost-20.0) > 0.000001 {
		t.Fatalf("gpt cost = %v, want 20.0", gptCost)
	}

	claudeCost := CostForModel("claude-sonnet-4-5", ModelTokens{
		InputTokens:     1_000_000,
		OutputTokens:    500_000,
		ReasoningTokens: 500_000,
	}, prices)
	// 1M * 3.0 + 0.5M * 15.0 = 10.5 (reasoning already included in output)
	if math.Abs(claudeCost-10.5) > 0.000001 {
		t.Fatalf("claude cost = %v, want 10.5", claudeCost)
	}
}

func TestNoCacheCostPreservesPricingBehavior(t *testing.T) {
	tests := []struct {
		name, billing, tier string
		price               model.ModelPrice
		tokens              ModelTokens
		actual, noCache     float64
	}{
		{"read discount", "claude", "", model.ModelPrice{Prompt: 2, CacheRead: 1}, ModelTokens{InputTokens: 1_000_000, CacheReadTokens: 400_000}, 1.6, 2},
		{"creation surcharge", "claude", "", model.ModelPrice{Prompt: 2, CacheRead: 1, CacheCreation: 4}, ModelTokens{InputTokens: 1_000_000, CacheReadTokens: 100_000, CacheCreationTokens: 300_000}, 2.5, 2},
		{"context tier", "tiered", "", model.ModelPrice{Prompt: 1, ContextTiers: []model.ModelPriceContextTier{{ThresholdTokens: 100, Prompt: 3, PromptConfigured: true}}}, ModelTokens{ContextThresholdTokens: 100, InputTokens: 1_000_000, CacheReadTokens: 500_000}, 1.65, 3},
		{"legacy long context", "gpt-5.5", "", model.ModelPrice{Prompt: 5, CacheRead: 1}, ModelTokens{InputTokens: 400_000, LongInputTokens: 300_000, CacheReadTokens: 100_000, LongCacheReadTokens: 100_000}, 2.7, 3.5},
		{"service multiplier", "gpt-5.5", "priority", model.ModelPrice{Prompt: 5, CacheRead: 1}, ModelTokens{InputTokens: 1_000_000, CacheReadTokens: 200_000}, 10.5, 12.5},
		{"gemini reasoning", "gemini-2.5-pro", "", model.ModelPrice{Prompt: 2, Completion: 10, CacheRead: 1}, ModelTokens{InputTokens: 1_000_000, CacheReadTokens: 500_000, OutputTokens: 100_000, ReasoningTokens: 200_000}, 4.5, 5},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			models := []string{tt.billing}
			prices := map[string]model.ModelPrice{tt.billing: tt.price}
			actual, matched := CostForModelCandidatesWithServiceTierMatched(models, tt.tier, tt.tokens, prices)
			noCache, ok := NoCacheCostForModelCandidatesWithServiceTierMatched(models, tt.tier, tt.tokens, prices)
			if !matched || !ok || math.Abs(actual-tt.actual) > 1e-9 || math.Abs(noCache-tt.noCache) > 1e-9 {
				t.Fatalf("actual=%v matched=%v no-cache=%v ok=%v; want %v and %v", actual, matched, noCache, ok, tt.actual, tt.noCache)
			}
		})
	}
}

func TestNoCacheCostRejectsInvalidTokens(t *testing.T) {
	prices := map[string]model.ModelPrice{"model": {Prompt: 1}}
	tests := []ModelTokens{
		{InputTokens: 5, CachedTokens: 3, CacheReadTokens: 2, CacheCreationTokens: 1},
		{InputTokens: 10, LongInputTokens: 5, LongCachedTokens: 3, LongCacheReadTokens: 2, LongCacheCreationTokens: 1},
		{InputTokens: 1, OutputTokens: -1},
		{InputTokens: 1, ReasoningTokens: -1},
		{InputTokens: 1, LongOutputTokens: -1},
		{InputTokens: 1, CacheReadTokens: -1},
		{InputTokens: 1, LongCacheCreationTokens: -1},
		{InputTokens: 1<<63 - 1, CachedTokens: 1<<63 - 1, CacheReadTokens: 1},
		// Short-context remainder invalid (shortInput=20k < shortCacheRead=25k) even though total 300k >= 25k.
		{InputTokens: 300_000, LongInputTokens: 280_000, CacheReadTokens: 25_000, LongCacheReadTokens: 0},
		// Long-context subset exceeds total bucket.
		{InputTokens: 100, LongInputTokens: 120},
		{InputTokens: 100, OutputTokens: 10, LongOutputTokens: 11},
		{InputTokens: 100, LongInputTokens: 50, CacheReadTokens: 10, LongCacheReadTokens: 15},
	}
	for _, tokens := range tests {
		if cost, ok := NoCacheCostForModelCandidatesWithServiceTierMatched([]string{"model"}, "", tokens, prices); ok || cost != 0 {
			t.Errorf("tokens=%+v: got (%v, %v), want (0, false)", tokens, cost, ok)
		}
	}
	if cost, ok := NoCacheCostForModelCandidatesWithServiceTierMatched([]string{"missing"}, "", ModelTokens{}, prices); ok || cost != 0 {
		t.Errorf("unmatched got (%v, %v)", cost, ok)
	}
}

func TestModelHasContextTierPricingUsesSelectedPrice(t *testing.T) {
	prices := map[string]model.ModelPrice{
		"tiered": {ContextTiers: []model.ModelPriceContextTier{{ThresholdTokens: 100}}},
		"plain":  {},
	}
	tests := []struct {
		models       []string
		pricingModel string
		want         bool
	}{
		{[]string{"unknown", "tiered"}, "", true},
		{[]string{"tiered"}, "plain", false},
		{[]string{"plain"}, "tiered", true},
		{[]string{"gpt-5.5", "plain"}, "", true},
		{[]string{"plain", "gpt-5.6"}, "", false},
		{[]string{"gpt-5.6-sol"}, "", true},
		{[]string{"unknown"}, "", false},
	}
	for _, tt := range tests {
		if got := ModelHasContextTierPricing(tt.models, tt.pricingModel, prices); got != tt.want {
			t.Errorf("models=%v pricing=%q got %v want %v", tt.models, tt.pricingModel, got, tt.want)
		}
	}
}

func TestLegacyCacheConfiguredFlagAndNoCacheComponentCoverage(t *testing.T) {
	// 1. Explicit $0 CacheReadConfigured must NOT mark legacy Cache as configured.
	cacheReadFreeOnly := map[string]model.ModelPrice{
		"m-legacy": {
			Prompt:               2.0,
			PromptConfigured:     true,
			Completion:           4.0,
			CompletionConfigured: true,
			CacheRead:            0,
			CacheReadConfigured:  true,
		},
	}
	_, complete, cardMatched := CostCoverageForModelCandidatesWithServiceTier(
		[]string{"m-legacy"}, "",
		ModelTokens{InputTokens: 1000, CachedTokens: 1000, OutputTokens: 500},
		cacheReadFreeOnly,
	)
	if complete || !cardMatched {
		t.Fatalf("CacheReadConfigured=true,CacheRead=0 with legacy CachedTokens: got (complete=%v, matched=%v), want (false, true)", complete, cardMatched)
	}

	// 2. Explicit $0 CacheConfigured marks legacy Cache as configured AND overrides prompt*0.1 fallback for CacheReadTokens.
	legacyZero := map[string]model.ModelPrice{
		"m-legacy-zero": {
			Prompt:               2.0,
			PromptConfigured:     true,
			Completion:           4.0,
			CompletionConfigured: true,
			Cache:                0,
			CacheConfigured:      true,
		},
	}
	_, complete, cardMatched = CostCoverageForModelCandidatesWithServiceTier(
		[]string{"m-legacy-zero"}, "",
		ModelTokens{InputTokens: 1_000_000, CachedTokens: 1_000_000},
		legacyZero,
	)
	if !complete || !cardMatched {
		t.Fatalf("explicit CacheConfigured=true,Cache=0 should cover legacy CachedTokens")
	}
	readCost, matched := CostForModelCandidatesWithServiceTierMatched(
		[]string{"m-legacy-zero"}, "",
		ModelTokens{InputTokens: 1_000_000, CacheReadTokens: 1_000_000},
		legacyZero,
	)
	if !matched || readCost != 0 {
		t.Fatalf("explicit legacy Cache=0 should override prompt*0.1 fallback: got (%v, %v), want (0, true)", readCost, matched)
	}

	// 3. All-cache request with missing Prompt price: actual cost is covered, but NoCache counterfactual must fail closed.
	cacheOnlyCard := map[string]model.ModelPrice{
		"m-cache-only": {
			CacheRead:           0.5,
			CacheReadConfigured: true,
		},
	}
	allCacheTokens := ModelTokens{InputTokens: 1_000_000, CacheReadTokens: 1_000_000}
	_, complete, cardMatched = CostCoverageForModelCandidatesWithServiceTier([]string{"m-cache-only"}, "", allCacheTokens, cacheOnlyCard)
	if !complete || !cardMatched {
		t.Fatalf("all-cache request should be covered on actual side when CacheRead is configured")
	}
	if noCacheCost, ok := NoCacheCostForModelCandidatesWithServiceTierMatched([]string{"m-cache-only"}, "", allCacheTokens, cacheOnlyCard); ok || noCacheCost != 0 {
		t.Fatalf("all-cache request missing Prompt rate must reject NoCache counterfactual, got (%v, %v)", noCacheCost, ok)
	}

	// 4. GPT-5.6-sol enrichment must NOT overwrite explicit legacy Cache=0 with Prompt*0.1,
	//    while a migrated legacy positive Cache=Prompt row (CacheConfigured=true, Cache>0, CacheReadConfigured=false)
	//    preserves GPT-5.6 prompt*0.1 ratio behavior.
	gpt56Prices := map[string]model.ModelPrice{
		"gpt-5.6-sol": {
			Prompt:               2.5,
			PromptConfigured:     true,
			Completion:           10.0,
			CompletionConfigured: true,
			Cache:                0,
			CacheConfigured:      true,
		},
		"gpt-5.6-terra": {
			Prompt:               10,
			Completion:           20,
			Cache:                10,
			PromptConfigured:     true,
			CompletionConfigured: true,
			CacheConfigured:      true,
		},
	}
	got56Zero, ok56Zero := CostForModelCandidatesWithServiceTierMatched(
		[]string{"gpt-5.6-sol"}, "",
		ModelTokens{InputTokens: 1_000_000, CacheReadTokens: 1_000_000},
		gpt56Prices,
	)
	if !ok56Zero || got56Zero != 0 {
		t.Fatalf("GPT-5.6-sol explicit legacy Cache=0 must not be overridden by prompt*0.1, got (%v, %v)", got56Zero, ok56Zero)
	}
	got56Migrated := CostForModelWithServiceTier("gpt-5.6-terra", "priority", ModelTokens{
		InputTokens:         1_000_000,
		CacheReadTokens:     200_000,
		CacheCreationTokens: 100_000,
	}, gpt56Prices)
	if math.Abs(got56Migrated-16.9) > 1e-6 {
		t.Fatalf("migrated GPT-5.6-terra with backfilled positive CacheConfigured=true cost = %v, want 16.9", got56Migrated)
	}
}
