package codexquota

import (
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/usage"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/usageidentity"
)

const (
	MainScopeKey              = "codex_main"
	ImageScopeKey             = usage.CodexImageGenActiveLimit
	ImageProviderWindowPrefix = "imagegen-premium"
	MainInventoryScopeKey     = "codex:rate-limits"
	ImageInventoryScopeKey    = "codex:imagegen"
	SparkModelID              = "gpt-5.3-codex-spark"
	CodeReviewScopeKey        = "code_review"
	UnknownRequestScopeKey    = "request_scope_unknown"
	SparkProviderWindowPrefix = "spark"

	QuotaAttributionNone             = ""
	QuotaAttributionMain             = usage.CodexMainActiveLimit
	QuotaAttributionImage            = usage.CodexImageGenActiveLimit
	QuotaAttributionUnknown          = "unknown"
	QuotaAttributionConflict         = "conflict"
	QuotaAttributionMalformed        = "malformed"
	QuotaAttributionMissingImagePath = "missing_image_path"
	QuotaAttributionArchivedMissing  = "archived_missing"

	maxActiveLimitIdentifierLength = 128
)

type ActiveLimitStatus string

const (
	ActiveLimitMissing   ActiveLimitStatus = "missing"
	ActiveLimitMain      ActiveLimitStatus = "premium"
	ActiveLimitImage     ActiveLimitStatus = "imagegen_premium"
	ActiveLimitUnknown   ActiveLimitStatus = "unknown"
	ActiveLimitConflict  ActiveLimitStatus = "conflict"
	ActiveLimitMalformed ActiveLimitStatus = "malformed"
)

type ModelScope struct {
	Kind     string
	Key      string
	Models   []string
	Complete bool
}

type AdditionalScopeResolution struct {
	Scope                ModelScope
	ProviderWindowPrefix string
	LegacyPrefixes       []string
}

type AdditionalScopeInput struct {
	MeteredFeature    string
	LimitName         string
	AnonymousIdentity string
}

type UsageScopeResolution struct {
	Scope                ModelScope
	ProviderWindowPrefix string
}

var sparkQuotaIdentifiers = map[string]struct{}{
	"spark":               {},
	"codex_spark":         {},
	"gpt_5_3_codex_spark": {},
}

var sparkProviderWindowPrefixes = []string{
	"gpt-5-3-codex-spark",
	"codex-spark",
	SparkProviderWindowPrefix,
}

// sparkLegacyProviderWindowPrefixes contains identifiers emitted by the
// pre-scoped additional-rate-limit parser. They are aliases only: keeping
// them out of CanonicalProviderWindowID prevents a legacy row from being
// rewritten before the lifecycle can mark it inactive.
var sparkLegacyProviderWindowPrefixes = []string{
	"fast-coding",
}

func MainScope() ModelScope {
	return ModelScope{Kind: "family", Key: MainScopeKey, Complete: true}
}

func ImageScope() ModelScope {
	return ModelScope{Kind: "family", Key: ImageScopeKey, Complete: true}
}

func ClassifyActiveLimit(activeLimit string, conflict bool) ActiveLimitStatus {
	if conflict {
		return ActiveLimitConflict
	}
	if strings.ContainsFunc(activeLimit, unicode.IsControl) {
		return ActiveLimitMalformed
	}
	trimmed := strings.TrimSpace(activeLimit)
	if trimmed == "" {
		return ActiveLimitMissing
	}
	if usage.IsCodexImageGenActiveLimit(trimmed) {
		return ActiveLimitImage
	}
	if usage.IsCodexMainActiveLimit(trimmed) {
		return ActiveLimitMain
	}
	if !isWellFormedActiveLimitIdentifier(trimmed) {
		return ActiveLimitMalformed
	}
	return ActiveLimitUnknown
}

func isWellFormedActiveLimitIdentifier(value string) bool {
	if value == "" || len(value) > maxActiveLimitIdentifierLength {
		return false
	}
	for index, r := range value {
		isAlphaNum := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
		if index == 0 {
			if !isAlphaNum {
				return false
			}
			continue
		}
		if isAlphaNum || r == '_' || r == '-' || r == '.' || r == '/' {
			continue
		}
		return false
	}
	return true
}

func IsImageLimit(activeLimit string) bool {
	return usage.IsCodexImageGenActiveLimit(activeLimit)
}

func IsMainLimit(activeLimit string) bool {
	return usage.IsCodexMainActiveLimit(activeLimit)
}

func IsImageScope(kind, key string) bool {
	return strings.EqualFold(strings.TrimSpace(kind), "family") && usage.IsCodexImageGenActiveLimit(key)
}

func IsImagePath(path string) bool {
	normalized := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(path)), "post ")
	switch strings.TrimSpace(normalized) {
	case "/v1/images/generations", "/v1/images/edits", "/v1/images/variations":
		return true
	default:
		return false
	}
}

func IsImageModel(name string) bool {
	model := NormalizeModelID(name)
	return model == "gpt-image" || strings.HasPrefix(model, "gpt-image-")
}

func SparkScope() ModelScope {
	return ModelScope{Kind: "models", Models: []string{SparkModelID}, Complete: true}
}

func CodeReviewScope() ModelScope {
	return ModelScope{Kind: "feature", Key: CodeReviewScopeKey, Complete: false}
}

func UnknownRequestScope() ModelScope {
	return ModelScope{Kind: "feature", Key: UnknownRequestScopeKey, Complete: false}
}

func FeatureScope(key string) ModelScope {
	key = NormalizeFeatureKey(key)
	if key == "" {
		key = "unknown"
	}
	return ModelScope{Kind: "feature", Key: key, Complete: false}
}

func NormalizeScope(scope ModelScope) ModelScope {
	scope.Kind = strings.ToLower(strings.TrimSpace(scope.Kind))
	scope.Key = strings.ToLower(strings.TrimSpace(scope.Key))
	scope.Models = normalizedUniqueModels(scope.Models)
	return scope
}

// ScopeFromFields reconstructs the scope completeness that can be represented
// by the persisted snapshot fields. The snapshot schema does not store the
// complete bit, so callers must derive it from the kind and its identity.
func ScopeFromFields(kind, key string, models []string) ModelScope {
	scope := NormalizeScope(ModelScope{Kind: kind, Key: key, Models: models})
	switch scope.Kind {
	case "all":
		scope.Complete = true
	case "models":
		scope.Complete = len(scope.Models) > 0
	case "family":
		scope.Complete = scope.Key != "" || len(scope.Models) > 0
	default:
		scope.Complete = false
	}
	return scope
}

// ResolveProviderWindowScope applies the provider-window identity as a
// stronger signal than a legacy, implicit `all` scope. Codex additional and
// feature windows are never allowed to become account-wide merely because an
// old client omitted the scoped model information.
func ResolveProviderWindowScope(providerWindowID, windowKind string, provided ModelScope) ModelScope {
	provided = NormalizeScope(provided)
	if provided.Kind != "all" {
		return provided
	}
	canonical := CanonicalProviderWindowID(providerWindowID, windowKind)
	if IsMainProviderWindowID(canonical) {
		// Preserve the caller's explicit account-wide representation. The web
		// view may expose Codex Main as its stable family scope, but legacy
		// lifecycle rows intentionally retain `all` until an explicit family
		// observation migrates them in place.
		return provided
	}
	if IsSparkProviderWindowID(providerWindowID) {
		return SparkScope()
	}
	canonical = CanonicalProviderWindowID(providerWindowID, windowKind)
	if canonical == "code-review" || strings.HasPrefix(canonical, "code-review-") {
		return CodeReviewScope()
	}
	if canonical == ImageProviderWindowPrefix || strings.HasPrefix(canonical, ImageProviderWindowPrefix+"-") {
		return ImageScope()
	}
	// An arbitrary additional ID is not enough evidence to establish an
	// account-wide usage mapping. Legacy rows that omitted scope information
	// therefore fail closed as an incomplete feature scope; the lifecycle layer
	// can suppress that row once a scoped observation arrives.
	return FeatureScope(additionalProviderWindowFamily(canonical))
}

func NormalizeModelID(value string) string {
	return strings.ToLower(strings.TrimSpace(usageidentity.AnalyticsModel(strings.TrimSpace(value))))
}

func NormalizeFeatureKey(value string) string {
	return normalizeIdentifier(value, '_')
}

func NormalizeProviderWindowPrefix(value string) string {
	return normalizeIdentifier(value, '-')
}

func normalizeIdentifier(value string, separator rune) string {
	value = strings.TrimSpace(strings.ToLower(value))
	if value == "" {
		return ""
	}
	var builder strings.Builder
	pendingSeparator := false
	for _, char := range value {
		if (char >= 'a' && char <= 'z') || (char >= '0' && char <= '9') {
			if pendingSeparator && builder.Len() > 0 {
				builder.WriteRune(separator)
			}
			builder.WriteRune(char)
			pendingSeparator = false
			continue
		}
		pendingSeparator = true
	}
	return strings.Trim(builder.String(), string(separator))
}

func ResolveAdditionalScope(input AdditionalScopeInput) AdditionalScopeResolution {
	featureKey := NormalizeFeatureKey(input.MeteredFeature)
	nameKey := NormalizeFeatureKey(input.LimitName)
	if isSparkQuotaIdentifier(featureKey) || (featureKey == "" && isSparkQuotaIdentifier(nameKey)) {
		legacyPrefixes := []string{
			NormalizeProviderWindowPrefix(input.MeteredFeature),
			NormalizeProviderWindowPrefix(input.LimitName),
		}
		legacyPrefixes = append(legacyPrefixes, sparkProviderWindowPrefixes...)
		legacyPrefixes = append(legacyPrefixes, sparkLegacyProviderWindowPrefixes...)
		return AdditionalScopeResolution{
			Scope:                SparkScope(),
			ProviderWindowPrefix: SparkProviderWindowPrefix,
			LegacyPrefixes:       normalizedUniqueStrings(legacyPrefixes),
		}
	}

	key := featureKey
	if key == "" {
		key = nameKey
	}
	if key == "" {
		key = NormalizeFeatureKey(input.AnonymousIdentity)
	}
	if IsImageLimit(key) {
		return AdditionalScopeResolution{
			Scope:                ImageScope(),
			ProviderWindowPrefix: ImageProviderWindowPrefix,
		}
	}
	prefix := NormalizeProviderWindowPrefix(input.LimitName)
	if featureKey != "" && isSparkQuotaIdentifier(nameKey) {
		prefix = NormalizeProviderWindowPrefix(input.MeteredFeature)
	}
	if prefix == "" {
		prefix = NormalizeProviderWindowPrefix(input.MeteredFeature)
	}
	if prefix == "" {
		prefix = NormalizeProviderWindowPrefix(input.AnonymousIdentity)
	}
	if key == "" || prefix == "" {
		key = "additional_unknown"
		prefix = "additional-unknown"
	}
	return AdditionalScopeResolution{
		Scope:                FeatureScope(key),
		ProviderWindowPrefix: prefix,
		LegacyPrefixes:       []string{prefix},
	}
}

func ResolveUsageScope(model, analyticsModel, requestedModel, resolvedModel string) UsageScopeResolution {
	if resolved := NormalizeModelID(resolvedModel); resolved != "" {
		return usageScopeForModel(resolved)
	}
	identity := firstNonEmptyModel(analyticsModel, requestedModel, model)
	if identity == "" {
		return UsageScopeResolution{
			Scope:                UnknownRequestScope(),
			ProviderWindowPrefix: "request-scope-unknown",
		}
	}
	return usageScopeForModel(identity)
}

// ResolveUsageScopeWithActiveLimit applies explicit X-Codex-Active-Limit pool
// evidence ahead of model/path heuristics. Conflicting or malformed active
// limits fail closed (ok=false) so untrusted headers never pollute either pool.
func ResolveUsageScopeWithActiveLimit(
	activeLimit string,
	activeLimitConflict bool,
	path, endpoint, model, analyticsModel, requestedModel, resolvedModel string,
) (UsageScopeResolution, string, bool) {
	switch ClassifyActiveLimit(activeLimit, activeLimitConflict) {
	case ActiveLimitConflict, ActiveLimitMalformed:
		return UsageScopeResolution{}, "", false
	case ActiveLimitImage:
		return UsageScopeResolution{
			Scope:                ImageScope(),
			ProviderWindowPrefix: ImageProviderWindowPrefix,
		}, ImageInventoryScopeKey, true
	case ActiveLimitMain:
		return UsageScopeResolution{Scope: MainScope()}, MainInventoryScopeKey, true
	case ActiveLimitUnknown:
		modelScope := ResolveUsageScope(model, analyticsModel, requestedModel, resolvedModel)
		if IsSparkScope(modelScope.Scope) {
			return modelScope, MainInventoryScopeKey, true
		}
		featureKey := NormalizeFeatureKey(activeLimit)
		prefix := NormalizeProviderWindowPrefix(activeLimit)
		if featureKey == "" || prefix == "" {
			return UsageScopeResolution{}, "", false
		}
		if featureKey == CodeReviewScopeKey {
			return UsageScopeResolution{
				Scope:                CodeReviewScope(),
				ProviderWindowPrefix: "code-review",
			}, MainInventoryScopeKey, true
		}
		return UsageScopeResolution{
			Scope:                FeatureScope(featureKey),
			ProviderWindowPrefix: prefix,
		}, MainInventoryScopeKey, true
	default:
		// An unproven image-shaped request without X-Codex-Active-Limit must not
		// write authoritative main-pool or image-pool quota snapshots.
		if IsImagePath(path) ||
			IsImagePath(endpoint) ||
			IsImageModel(model) ||
			IsImageModel(analyticsModel) ||
			IsImageModel(requestedModel) ||
			IsImageModel(resolvedModel) {
			return UsageScopeResolution{}, "", false
		}
		return ResolveUsageScope(model, analyticsModel, requestedModel, resolvedModel), MainInventoryScopeKey, true
	}
}

// ClassifyEventQuotaPoolAttribution returns one of the bounded canonical quota
// pool attribution tokens using the exact #1666 cross-source ActiveLimit parser.
func ClassifyEventQuotaPoolAttribution(responseMetadataJSON, rawJSON, path, endpoint string) string {
	isImgPath := IsImagePath(path) || IsImagePath(endpoint)
	if strings.TrimSpace(responseMetadataJSON) == "" && strings.TrimSpace(rawJSON) == "" {
		if isImgPath {
			return QuotaAttributionMissingImagePath
		}
		return QuotaAttributionNone
	}
	activeLimit, conflict := usage.ResolveCodexEventActiveLimit(usage.Event{
		ResponseMetadataJSON: responseMetadataJSON,
		RawJSON:              rawJSON,
	})
	switch ClassifyActiveLimit(activeLimit, conflict) {
	case ActiveLimitConflict:
		return QuotaAttributionConflict
	case ActiveLimitMalformed:
		return QuotaAttributionMalformed
	case ActiveLimitImage:
		return QuotaAttributionImage
	case ActiveLimitMain:
		return QuotaAttributionMain
	case ActiveLimitUnknown:
		return QuotaAttributionUnknown
	default:
		if isImgPath {
			return QuotaAttributionMissingImagePath
		}
		return QuotaAttributionNone
	}
}

func usageScopeForModel(model string) UsageScopeResolution {
	if IsSparkModel(model) {
		return UsageScopeResolution{
			Scope:                SparkScope(),
			ProviderWindowPrefix: SparkProviderWindowPrefix,
		}
	}
	return UsageScopeResolution{Scope: MainScope()}
}

func firstNonEmptyModel(values ...string) string {
	for _, value := range values {
		if normalized := NormalizeModelID(value); normalized != "" {
			return normalized
		}
	}
	return ""
}

func IsSparkModel(value string) bool {
	return NormalizeModelID(value) == SparkModelID
}

func IsMainScope(kind, key string) bool {
	return strings.EqualFold(strings.TrimSpace(kind), "family") &&
		strings.EqualFold(strings.TrimSpace(key), MainScopeKey)
}

func IsMainProviderWindowID(providerWindowID string) bool {
	id := CanonicalProviderWindowID(providerWindowID)
	switch id {
	case "five-hour", "weekly", "monthly", "primary", "secondary":
		return true
	default:
		return strings.HasPrefix(id, "window-")
	}
}

func IsLegacyAllScopeReplacement(providerWindowID string, scope ModelScope) bool {
	scope = NormalizeScope(scope)
	if IsMainProviderWindowID(providerWindowID) {
		return false
	}
	return scope.Kind != "" && (scope.Kind != "all" || !scope.Complete)
}

func IsLegacyMainAllScopeMigration(providerWindowID string, scope ModelScope) bool {
	scope = NormalizeScope(scope)
	return scope.Complete && IsMainProviderWindowID(providerWindowID) && IsMainScope(scope.Kind, scope.Key)
}

func MatchMainUsage(requestModel, billingModel string) (matched bool, unmatched bool) {
	modelID := NormalizeModelID(billingModel)
	if modelID == "" {
		modelID = NormalizeModelID(requestModel)
	}
	if modelID == "" {
		return false, true
	}
	if IsSparkModel(modelID) {
		return false, false
	}
	return true, false
}

// MatchCodexPoolUsage matches one usage aggregate row against Codex main,
// imagegen_premium, or Spark scopes using normalized quota pool attribution.
// Explicit active_limit takes precedence over model/path; conflicts, malformed
// values, unknown non-Spark pools, and image-shaped events missing active_limit
// fail closed as unmatched so they stay in account-wide totals without
// contaminating either pool's window metrics or forecasts.
func MatchCodexPoolUsage(
	scope ModelScope,
	attribution string,
	requestModel, billingModel string,
) (matched bool, unmatched bool) {
	isMain := IsMainScope(scope.Kind, scope.Key)
	isImage := IsImageScope(scope.Kind, scope.Key)
	isSpark := IsSparkScope(scope)

	modelID := NormalizeModelID(billingModel)
	if modelID == "" {
		modelID = NormalizeModelID(requestModel)
	}
	sparkRow := modelID != "" && IsSparkModel(modelID)

	resolveStatus := func(raw string) (ActiveLimitStatus, bool) {
		switch raw {
		case QuotaAttributionArchivedMissing:
			return ActiveLimitConflict, false
		case QuotaAttributionConflict:
			return ActiveLimitConflict, false
		case QuotaAttributionMalformed:
			return ActiveLimitMalformed, false
		case QuotaAttributionImage:
			return ActiveLimitImage, false
		case QuotaAttributionMain:
			return ActiveLimitMain, false
		case QuotaAttributionUnknown:
			return ActiveLimitUnknown, false
		case QuotaAttributionMissingImagePath:
			return ActiveLimitMissing, true
		case QuotaAttributionNone:
			return ActiveLimitMissing, false
		default:
			return ClassifyActiveLimit(raw, false), false
		}
	}

	status, missingImagePath := resolveStatus(attribution)
	switch status {
	case ActiveLimitConflict, ActiveLimitMalformed:
		if isSpark {
			if sparkRow || modelID == "" {
				return false, true
			}
			return false, false
		}
		return false, true
	case ActiveLimitImage:
		if isImage {
			return true, false
		}
		return false, false
	case ActiveLimitMain:
		if isMain {
			if sparkRow {
				return false, false
			}
			return true, false
		}
		if isImage {
			return false, false
		}
		if isSpark {
			return MatchModelScope(requestModel, billingModel, scope.Models)
		}
		return false, false
	case ActiveLimitUnknown:
		if sparkRow {
			if isSpark {
				return true, false
			}
			return false, false
		}
		if isSpark {
			return false, false
		}
		return false, true
	case ActiveLimitMissing:
		if missingImagePath {
			if isSpark {
				return false, false
			}
			return false, true
		}
		if modelID == "" {
			return false, true
		}
		if sparkRow {
			if isSpark {
				return true, false
			}
			return false, false
		}
		if IsImageModel(billingModel) || IsImageModel(requestModel) {
			if isSpark {
				return false, false
			}
			return false, true
		}
		if isMain {
			return true, false
		}
		return false, false
	default:
		return false, true
	}
}

func MatchModelScope(rowModel, billingModel string, models []string) (matched bool, unmatched bool) {
	modelID := NormalizeModelID(billingModel)
	if modelID == "" {
		modelID = NormalizeModelID(rowModel)
	}
	if modelID == "" {
		return false, true
	}
	for _, candidate := range normalizedUniqueModels(models) {
		if modelID == candidate {
			return true, false
		}
	}
	return false, false
}

func CanonicalProviderWindowID(value string, windowKind ...string) string {
	id := strings.ToLower(strings.TrimSpace(value))
	normalizedWindowKind := ""
	if len(windowKind) > 0 {
		normalizedWindowKind = strings.ToLower(strings.TrimSpace(windowKind[0]))
		normalizedWindowKind = strings.ReplaceAll(normalizedWindowKind, "_", "-")
	}
	if id == "primary" {
		return "five-hour"
	}
	if id == "secondary" {
		if normalizedWindowKind == "monthly" {
			return "monthly"
		}
		return "weekly"
	}
	for _, prefix := range sparkProviderWindowPrefixes {
		if id == prefix {
			return SparkProviderWindowPrefix
		}
		if strings.HasPrefix(id, prefix+"-") {
			return SparkProviderWindowPrefix + strings.TrimPrefix(id, prefix)
		}
	}
	return id
}

// IsSparkScope reports whether a persisted/display scope is the verified Spark
// model scope. It is intentionally stricter than a label or provider-window
// prefix check.
func IsSparkScope(scope ModelScope) bool {
	scope = NormalizeScope(scope)
	return scope.Kind == "models" && scope.Complete && len(scope.Models) == 1 &&
		scope.Models[0] == SparkModelID
}

// CanonicalProviderWindowIDForScope canonicalizes legacy Spark identifiers
// only when the matching model scope is known. The raw legacy identifier is
// still retained by lifecycle alias queries so old rows can be suppressed.
func CanonicalProviderWindowIDForScope(value, windowKind string, scope ModelScope) string {
	canonical := CanonicalProviderWindowID(value, windowKind)
	if !IsSparkScope(scope) {
		return canonical
	}
	raw := strings.ToLower(strings.TrimSpace(value))
	for _, prefix := range append(append([]string{}, sparkProviderWindowPrefixes...), sparkLegacyProviderWindowPrefixes...) {
		if raw == prefix {
			return SparkProviderWindowPrefix
		}
		if strings.HasPrefix(raw, prefix+"-") {
			return SparkProviderWindowPrefix + strings.TrimPrefix(raw, prefix)
		}
	}
	return canonical
}

func ProviderWindowAliases(providerWindowID string, scope ModelScope, additional ...string) []string {
	canonical := CanonicalProviderWindowID(providerWindowID)
	aliases := append([]string{strings.ToLower(strings.TrimSpace(providerWindowID)), canonical}, additional...)
	if scope.Kind == "family" && IsMainScope(scope.Kind, scope.Key) {
		switch canonical {
		case "five-hour":
			// Older response-header observations used the provider's primary
			// name. Keep the raw alias so lifecycle reclassification can attach
			// new evidence to that existing logical window.
			aliases = append(aliases, "primary")
		case "weekly", "monthly":
			// Team accounts historically exposed the long window as
			// `secondary` too, so both long-window candidates can reconcile it.
			aliases = append(aliases, "secondary")
		}
	}
	if scope.Kind == "models" && len(scope.Models) == 1 && IsSparkModel(scope.Models[0]) &&
		(canonical == SparkProviderWindowPrefix || strings.HasPrefix(canonical, SparkProviderWindowPrefix+"-")) {
		suffix := strings.TrimPrefix(canonical, SparkProviderWindowPrefix)
		for _, prefix := range sparkProviderWindowPrefixes {
			aliases = append(aliases, prefix+suffix)
		}
		for _, prefix := range sparkLegacyProviderWindowPrefixes {
			aliases = append(aliases, prefix+suffix)
		}
	}
	return normalizedUniqueStrings(aliases)
}

func InferScopeFromProviderWindowID(providerWindowID string) ModelScope {
	if IsSparkProviderWindowID(providerWindowID) {
		return SparkScope()
	}
	id := CanonicalProviderWindowID(providerWindowID)
	if IsMainProviderWindowID(id) {
		return MainScope()
	}
	if id == SparkProviderWindowPrefix || strings.HasPrefix(id, SparkProviderWindowPrefix+"-") {
		return SparkScope()
	}
	if id == "code-review" || strings.HasPrefix(id, "code-review-") {
		return CodeReviewScope()
	}
	if id == ImageProviderWindowPrefix || strings.HasPrefix(id, ImageProviderWindowPrefix+"-") {
		return ImageScope()
	}
	return FeatureScope(additionalProviderWindowFamily(id))
}

func IsSparkProviderWindowID(providerWindowID string) bool {
	raw := strings.ToLower(strings.TrimSpace(providerWindowID))
	id := CanonicalProviderWindowID(raw)
	if id == SparkProviderWindowPrefix || strings.HasPrefix(id, SparkProviderWindowPrefix+"-") {
		return true
	}
	for _, prefix := range sparkLegacyProviderWindowPrefixes {
		if raw == prefix || strings.HasPrefix(raw, prefix+"-") {
			return true
		}
	}
	return false
}

func additionalProviderWindowFamily(providerWindowID string) string {
	for _, role := range []string{"five-hour", "weekly", "monthly"} {
		marker := "-" + role + "-"
		position := strings.LastIndex(providerWindowID, marker)
		if position <= 0 {
			continue
		}
		if _, err := strconv.Atoi(providerWindowID[position+len(marker):]); err == nil {
			return NormalizeFeatureKey(providerWindowID[:position])
		}
	}
	if position := strings.Index(providerWindowID, "-window-"); position > 0 {
		return NormalizeFeatureKey(providerWindowID[:position])
	}
	return NormalizeFeatureKey(providerWindowID)
}

func isSparkQuotaIdentifier(value string) bool {
	_, ok := sparkQuotaIdentifiers[value]
	return ok
}

func normalizedUniqueStrings(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	result := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.ToLower(strings.TrimSpace(value))
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	sort.Strings(result)
	return result
}

func normalizedUniqueModels(values []string) []string {
	normalized := make([]string, 0, len(values))
	for _, value := range values {
		normalized = append(normalized, NormalizeModelID(value))
	}
	return normalizedUniqueStrings(normalized)
}
