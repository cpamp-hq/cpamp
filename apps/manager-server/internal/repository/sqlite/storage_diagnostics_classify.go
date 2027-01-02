package sqlite

import "strings"

const (
	StorageCategoryRawUsageEvents        = "raw_usage_events"
	StorageCategoryUsageProjection       = "usage_projection"
	StorageCategoryMonitoringRollups     = "monitoring_rollups"
	StorageCategoryPricingAndCost        = "pricing_and_cost"
	StorageCategoryFTSSearch             = "fts_search"
	StorageCategoryIdentityAndCredential = "identity_and_credentials"
	StorageCategoryQuotaAndPolicies      = "quota_and_policies"
	StorageCategoryArchiveMetadata       = "archive_metadata"
	StorageCategorySystemMetadata        = "system_metadata"
	StorageCategoryOtherUnclassified     = "other_unclassified"
)

const (
	StorageObjectKindTable       = "table"
	StorageObjectKindIndex       = "index"
	StorageObjectKindAutoIndex   = "auto_index"
	StorageObjectKindFTSShadow   = "fts_shadow"
	StorageObjectKindSystemTable = "system_table"
)

const (
	StorageDataRoleRaw         = "raw"
	StorageDataRoleDerived     = "derived"
	StorageDataRoleOperational = "operational"
)

var storageTableCategoryMap = map[string]string{
	// Raw usage events & dead letters
	"usage_events":       StorageCategoryRawUsageEvents,
	"dead_letter_events": StorageCategoryRawUsageEvents,

	// Usage projection
	"usage_monitoring_event_projection_v1":     StorageCategoryUsageProjection,
	"gateway_usage_identity_projection_v1":     StorageCategoryUsageProjection,
	"gateway_usage_identity_projection_state":  StorageCategoryUsageProjection,

	// FTS search metadata (shadow tables are also matched dynamically)
	"usage_monitoring_event_search_v1":    StorageCategoryFTSSearch,
	"usage_monitoring_search_index_state": StorageCategoryFTSSearch,

	// Monitoring & statistics rollups
	"usage_hourly_aggregate_v1":                    StorageCategoryMonitoringRollups,
	"usage_hourly_aggregate_state":                 StorageCategoryMonitoringRollups,
	"usage_analytics_hourly_cube_v1":               StorageCategoryMonitoringRollups,
	"usage_analytics_cube_state":                   StorageCategoryMonitoringRollups,
	"usage_dashboard_hourly_rollups":               StorageCategoryMonitoringRollups,
	"usage_account_model_rollups":                  StorageCategoryMonitoringRollups,
	"usage_monitoring_account_daily_rollups_v1":    StorageCategoryMonitoringRollups,
	"usage_monitoring_api_key_daily_rollups_v1":    StorageCategoryMonitoringRollups,
	"usage_monitoring_selector_daily_rollups_v1":   StorageCategoryMonitoringRollups,
	"usage_monitoring_header_latest_v1":            StorageCategoryMonitoringRollups,
	"usage_monitoring_rollup_state":                StorageCategoryMonitoringRollups,
	"usage_rollup_checkpoints":                     StorageCategoryMonitoringRollups,
	"usage_rollup_rebuild_state":                   StorageCategoryMonitoringRollups,
	"usage_coverage_incomplete_days":               StorageCategoryMonitoringRollups,

	// Pricing & cost derivations
	"model_prices":                       StorageCategoryPricingAndCost,
	"model_price_context_tiers":          StorageCategoryPricingAndCost,
	"model_price_service_tiers":          StorageCategoryPricingAndCost,
	"usage_pricing_hourly_rollups_v1":    StorageCategoryPricingAndCost,
	"usage_pricing_account_rollups_v1":   StorageCategoryPricingAndCost,
	"usage_pricing_rollup_state":         StorageCategoryPricingAndCost,
	"usage_cache_accounting_v2_changes":  StorageCategoryPricingAndCost,

	// Identity, API keys & credential history
	"usage_event_identity_ledger":                StorageCategoryIdentityAndCredential,
	"usage_codex_legacy_identity_evidence_v1":    StorageCategoryIdentityAndCredential,
	"api_key_aliases":                            StorageCategoryIdentityAndCredential,
	"account_action_candidates":                  StorageCategoryIdentityAndCredential,
	"codex_inspection_runs":                      StorageCategoryIdentityAndCredential,
	"codex_inspection_leases":                    StorageCategoryIdentityAndCredential,
	"codex_inspection_results":                   StorageCategoryIdentityAndCredential,
	"codex_inspection_logs":                      StorageCategoryIdentityAndCredential,
	"codex_inspection_disable_ownership":         StorageCategoryIdentityAndCredential,
	"codex_inspection_disable_ownership_v2":      StorageCategoryIdentityAndCredential,
	"gateway_api_key_identities":                 StorageCategoryIdentityAndCredential,
	"gateway_api_key_source_bindings":            StorageCategoryIdentityAndCredential,
	"gateway_api_key_mutation_intents":           StorageCategoryIdentityAndCredential,
	"gateway_api_key_policy_bindings":            StorageCategoryIdentityAndCredential,
	"gateway_credential_identities":              StorageCategoryIdentityAndCredential,
	"gateway_credential_source_bindings":         StorageCategoryIdentityAndCredential,
	"gateway_credential_delete_intents":          StorageCategoryIdentityAndCredential,
	"gateway_credential_delete_intent_items":     StorageCategoryIdentityAndCredential,
	"gateway_source_binding_revision":            StorageCategoryIdentityAndCredential,
	"fresh_client_api_keys":                      StorageCategoryIdentityAndCredential,
	"fresh_client_api_keys_adopted":              StorageCategoryIdentityAndCredential,
	"fresh_client_api_key_rotations":             StorageCategoryIdentityAndCredential,
	"fresh_client_api_key_secret_history":        StorageCategoryIdentityAndCredential,
	"upgrade_source_credential_captures":         StorageCategoryIdentityAndCredential,
	"upgrade_source_credential_inventory":        StorageCategoryIdentityAndCredential,
	"upgrade_credential_lineage_links":           StorageCategoryIdentityAndCredential,
	"upgrade_credential_runtime_rebinds":         StorageCategoryIdentityAndCredential,
	"upgrade_credential_runtime_rebind_runs":     StorageCategoryIdentityAndCredential,
	"upgrade_credential_autolink_candidates":     StorageCategoryIdentityAndCredential,
	"upgrade_credential_autolink_runs":           StorageCategoryIdentityAndCredential,
	"upgrade_credential_history_links":           StorageCategoryIdentityAndCredential,

	// Quota snapshots, windows & policies
	"quota_cooldowns":                     StorageCategoryQuotaAndPolicies,
	"account_quota_observations":          StorageCategoryQuotaAndPolicies,
	"account_quota_windows":               StorageCategoryQuotaAndPolicies,
	"account_quota_window_activations":    StorageCategoryQuotaAndPolicies,
	"account_quota_cycles":                StorageCategoryQuotaAndPolicies,
	"account_quota_snapshots":             StorageCategoryQuotaAndPolicies,
	"gateway_quota_policies":              StorageCategoryQuotaAndPolicies,
	"gateway_quota_policy_rules":          StorageCategoryQuotaAndPolicies,
	"gateway_quota_decision_events_v1":    StorageCategoryQuotaAndPolicies,

	// Archive index & retention metadata
	"usage_archive_runs":                   StorageCategoryArchiveMetadata,
	"usage_archive_segments":               StorageCategoryArchiveMetadata,
	"usage_archive_event_refs":             StorageCategoryArchiveMetadata,
	"usage_archive_deleted_coverage_daily":      StorageCategoryArchiveMetadata,
	"usage_maintenance_locks":                   StorageCategoryArchiveMetadata,
	"gateway_usage_identity_legacy_archive_gap": StorageCategoryArchiveMetadata,

	// System & upgrade metadata
	"settings":                       StorageCategorySystemMetadata,
	"usage_data_migrations":          StorageCategorySystemMetadata,
	"usage_derived_cleanup_cursors":  StorageCategorySystemMetadata,
	"usage_derived_cleanup_jobs":     StorageCategorySystemMetadata,
	"usage_derived_deferred_indexes": StorageCategorySystemMetadata,
	"upgrade_operations":          StorageCategorySystemMetadata,
	"upgrade_external_connect":    StorageCategorySystemMetadata,
	"upgrade_historical_backfill": StorageCategorySystemMetadata,
	"upgrade_schema_meta":         StorageCategorySystemMetadata,
	"sqlite_schema":               StorageCategorySystemMetadata,
	"sqlite_master":               StorageCategorySystemMetadata,
	"sqlite_sequence":             StorageCategorySystemMetadata,
	"sqlite_stat1":                StorageCategorySystemMetadata,
	"sqlite_stat4":                StorageCategorySystemMetadata,
}

var ftsShadowSuffixes = []string{
	"_data",
	"_idx",
	"_content",
	"_docsize",
	"_config",
}

// IsFTSVirtualTableSQL reports whether a sqlite_master CREATE statement defines
// an FTS virtual table.
func IsFTSVirtualTableSQL(createSQL string) bool {
	normalized := strings.Join(strings.Fields(strings.ToLower(createSQL)), " ")
	if !strings.HasPrefix(normalized, "create virtual table ") {
		return false
	}
	return strings.Contains(normalized, " using fts5") ||
		strings.Contains(normalized, " using fts4") ||
		strings.Contains(normalized, " using fts3")
}

// MatchFTSShadowOwner checks whether tableName is an FTS shadow table belonging
// to one of the known FTS virtual tables.
func MatchFTSShadowOwner(tableName string, ftsVirtualTables map[string]struct{}) (string, bool) {
	lowerName := strings.ToLower(strings.TrimSpace(tableName))
	if lowerName == "" {
		return "", false
	}
	for vtab := range ftsVirtualTables {
		lowerVtab := strings.ToLower(strings.TrimSpace(vtab))
		if lowerVtab == "" {
			continue
		}
		for _, suffix := range ftsShadowSuffixes {
			if lowerName == lowerVtab+suffix {
				return vtab, true
			}
		}
	}
	return "", false
}

// ClassifyStorageObject determines the structural kind, owning logical table,
// and business category of a SQLite B-tree object from sqlite_master metadata.
// Ordinary indexes and auto-indexes always inherit their owning table's
// business category; FTS shadow tables are attributed to fts_search under their
// FTS virtual table owner. Unknown tables/indexes fall back to
// other_unclassified so no storage space is silently dropped.
func ClassifyStorageObject(
	objectType string,
	name string,
	tblName string,
	ftsVirtualTables map[string]struct{},
) (kind string, ownerTable string, category string) {
	trimmedName := strings.TrimSpace(name)
	trimmedTable := strings.TrimSpace(tblName)
	lowerType := strings.ToLower(strings.TrimSpace(objectType))
	lowerName := strings.ToLower(trimmedName)

	if lowerName == "sqlite_schema" || lowerName == "sqlite_master" ||
		lowerName == "sqlite_sequence" || lowerName == "sqlite_stat1" || lowerName == "sqlite_stat4" {
		return StorageObjectKindSystemTable, trimmedName, StorageCategorySystemMetadata
	}

	if lowerType == "index" {
		owner := trimmedTable
		if owner == "" {
			owner = trimmedName
		}
		if ftsOwner, isShadow := MatchFTSShadowOwner(owner, ftsVirtualTables); isShadow {
			return StorageObjectKindFTSShadow, ftsOwner, StorageCategoryFTSSearch
		}
		if strings.HasPrefix(lowerName, "sqlite_autoindex_") {
			return StorageObjectKindAutoIndex, owner, ClassifyStorageTableCategory(owner, ftsVirtualTables)
		}
		return StorageObjectKindIndex, owner, ClassifyStorageTableCategory(owner, ftsVirtualTables)
	}

	if ftsOwner, isShadow := MatchFTSShadowOwner(trimmedName, ftsVirtualTables); isShadow {
		return StorageObjectKindFTSShadow, ftsOwner, StorageCategoryFTSSearch
	}
	return StorageObjectKindTable, trimmedName, ClassifyStorageTableCategory(trimmedName, ftsVirtualTables)
}

// ClassifyStorageTableCategory maps a logical table name to a business category.
func ClassifyStorageTableCategory(tableName string, ftsVirtualTables map[string]struct{}) string {
	lower := strings.ToLower(strings.TrimSpace(tableName))
	if lower == "" {
		return StorageCategoryOtherUnclassified
	}
	if category, ok := storageTableCategoryMap[lower]; ok {
		return category
	}
	if _, isFTS := ftsVirtualTables[tableName]; isFTS {
		return StorageCategoryFTSSearch
	}
	if _, isShadow := MatchFTSShadowOwner(tableName, ftsVirtualTables); isShadow {
		return StorageCategoryFTSSearch
	}
	// Fallback prefix matching for versioned future tables in known domains.
	switch {
	case strings.HasPrefix(lower, "usage_monitoring_event_search_"):
		return StorageCategoryFTSSearch
	case strings.HasPrefix(lower, "usage_monitoring_event_projection_"),
		strings.HasPrefix(lower, "gateway_usage_identity_projection_"):
		return StorageCategoryUsageProjection
	case strings.HasPrefix(lower, "usage_pricing_"),
		strings.HasPrefix(lower, "model_price_"):
		return StorageCategoryPricingAndCost
	case strings.HasPrefix(lower, "usage_archive_"):
		return StorageCategoryArchiveMetadata
	case strings.HasPrefix(lower, "usage_monitoring_"),
		strings.HasPrefix(lower, "usage_analytics_"),
		strings.HasPrefix(lower, "usage_hourly_aggregate_"),
		strings.HasPrefix(lower, "usage_rollup_"),
		strings.HasPrefix(lower, "usage_dashboard_"):
		return StorageCategoryMonitoringRollups
	case strings.HasPrefix(lower, "account_quota_"),
		strings.HasPrefix(lower, "gateway_quota_"):
		return StorageCategoryQuotaAndPolicies
	default:
		return StorageCategoryOtherUnclassified
	}
}

// StorageCategoryDataRole groups each business category into the high-level
// raw vs derived vs operational split without overlap.
func StorageCategoryDataRole(category string) string {
	switch category {
	case StorageCategoryRawUsageEvents:
		return StorageDataRoleRaw
	case StorageCategoryUsageProjection,
		StorageCategoryMonitoringRollups,
		StorageCategoryPricingAndCost,
		StorageCategoryFTSSearch:
		return StorageDataRoleDerived
	default:
		return StorageDataRoleOperational
	}
}
