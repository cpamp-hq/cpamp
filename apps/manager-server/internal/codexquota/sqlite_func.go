package codexquota

import (
	"database/sql/driver"
	"sync"

	"modernc.org/sqlite"
)

const CodexQuotaPoolAttrSQLFunc = "cpamp_codex_quota_pool_attr"

var registerCodexQuotaPoolAttrFuncOnce sync.Once

func init() {
	RegisterCodexQuotaPoolAttrSQLFunc()
}

// RegisterCodexQuotaPoolAttrSQLFunc registers the deterministic SQLite scalar
// function used to classify Codex quota pool attribution using the exact same
// #1666 cross-source ActiveLimit parser as Go callers.
func RegisterCodexQuotaPoolAttrSQLFunc() {
	registerCodexQuotaPoolAttrFuncOnce.Do(func() {
		_ = sqlite.RegisterDeterministicScalarFunction(
			CodexQuotaPoolAttrSQLFunc,
			4,
			func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
				meta := sqliteDriverValueString(args[0])
				raw := sqliteDriverValueString(args[1])
				path := sqliteDriverValueString(args[2])
				endpoint := sqliteDriverValueString(args[3])
				return ClassifyEventQuotaPoolAttribution(meta, raw, path, endpoint), nil
			},
		)
	})
}

// QuotaPoolAttributionSQLExpr returns the bounded SQLite expression backed by
// the deterministic Go scalar function and #1666 cross-source ActiveLimit parser.
func QuotaPoolAttributionSQLExpr(alias string) string {
	prefix := ""
	if alias != "" {
		prefix = alias + "."
	}
	return CodexQuotaPoolAttrSQLFunc + `(coalesce(` + prefix + `response_metadata_json, ''), coalesce(` + prefix + `raw_json, ''), coalesce(` + prefix + `path, ''), coalesce(` + prefix + `endpoint, ''))`
}

func sqliteDriverValueString(v driver.Value) string {
	switch val := v.(type) {
	case string:
		return val
	case []byte:
		return string(val)
	default:
		return ""
	}
}
