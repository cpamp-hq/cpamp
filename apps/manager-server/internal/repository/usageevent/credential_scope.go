package usageevent

import (
	"encoding/json"
	"strings"
)

// CredentialScopeLocator matches one file/index tuple, optionally restricted
// to a provider and an inclusive time range.
type CredentialScopeLocator struct {
	Provider          string `json:"provider,omitempty"`
	AuthFile          string `json:"file"`
	AuthIndex         string `json:"index"`
	MinTimestampMS    *int64 `json:"min_ms,omitempty"`
	MaxTimestampMS    *int64 `json:"max_ms,omitempty"`
	MatchLegacySource bool   `json:"legacy_source,omitempty"`
}

// CredentialScopeFilter replaces independent file/index filters with exact tuples.
type CredentialScopeFilter []CredentialScopeLocator

// AppendEventConditions applies the same tuple predicate to raw and projected
// events. EXISTS implements the disjunction without expanding SQLite bind or
// expression limits and without duplicating events matched by multiple tuples.
func (scopes CredentialScopeFilter) AppendEventConditions(prefix string, conditions []string, args []any) ([]string, []any) {
	normalized := make(CredentialScopeFilter, 0, len(scopes))
	for _, locator := range scopes {
		locator.Provider = normalizeLatestRequestProvider(locator.Provider)
		locator.AuthFile = strings.TrimSpace(locator.AuthFile)
		locator.AuthIndex = strings.ToLower(strings.TrimSpace(locator.AuthIndex))
		if locator.AuthFile != "" && locator.AuthIndex != "" {
			normalized = append(normalized, locator)
		}
	}
	if len(normalized) == 0 {
		return append(conditions, "1 = 0"), args
	}
	encoded, _ := json.Marshal(normalized) // Locators contain only JSON primitives.
	column := func(name string) string { return prefix + name }
	provider := NormalizedEventProviderSQL(prefix)
	return append(conditions, `exists (
		select 1 from json_each(?) as credential_scope
		where (coalesce(`+column("auth_file_snapshot")+`, '') = credential_scope.value ->> '$.file'
			or (credential_scope.value ->> '$.legacy_source' = 1
				and coalesce(`+column("auth_file_snapshot")+`, '') = ''
				and `+column("source")+` = credential_scope.value ->> '$.file'))
		and lower(trim(coalesce(`+column("auth_index")+`, ''))) = credential_scope.value ->> '$.index'
		and (credential_scope.value ->> '$.provider' is null or `+provider+` = credential_scope.value ->> '$.provider')
		and (credential_scope.value ->> '$.min_ms' is null or `+column("timestamp_ms")+` >= credential_scope.value ->> '$.min_ms')
		and (credential_scope.value ->> '$.max_ms' is null or `+column("timestamp_ms")+` <= credential_scope.value ->> '$.max_ms')
	)`), append(args, string(encoded))
}
