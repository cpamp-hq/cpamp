package credentiallineage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	domain "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/credentiallineage"
)

// LoadActiveLineageGraph reads an active-link snapshot, optionally restricted
// to the given providers. Databases predating the lineage table have no links.
func (r *Repository) LoadActiveLineageGraph(ctx context.Context, providers ...string) (*domain.ActiveLineageGraph, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("credential lineage repository is not initialized")
	}
	query := lineageSelectBase + " where status = 'active'"
	var args []any
	if len(providers) != 0 {
		seen := make(map[string]struct{}, len(providers))
		var placeholders []string
		for _, raw := range providers {
			for _, provider := range domain.EquivalentProviderQueryValues(raw) {
				if _, ok := seen[provider]; ok {
					continue
				}
				seen[provider] = struct{}{}
				args = append(args, provider)
				placeholders = append(placeholders, "?")
			}
		}
		if len(args) == 0 {
			return domain.BuildActiveLineageGraph(nil), nil
		}
		const normalizedProvider = "lower(replace(trim(provider), '_', '-'))"
		query += " and (" + normalizedProvider + " in (" + strings.Join(placeholders, ", ") + ")"
		if _, ok := seen["openai-compatibility"]; ok {
			query += " or " + normalizedProvider + " like 'openai-compatible-%'"
		}
		query += ")"
	}
	query += " order by valid_until_ms desc, created_at_ms desc, id desc"

	links, err := r.loadActiveGraphLinks(ctx, query, args)
	if err != nil {
		return nil, err
	}
	return domain.BuildActiveLineageGraph(links), nil
}

func (r *Repository) loadActiveGraphLinks(ctx context.Context, query string, args []any) ([]domain.LineageLink, error) {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("begin load active lineage graph tx: %w", err)
	}
	defer tx.Rollback()

	var tablePresent bool
	if err := tx.QueryRowContext(ctx, `select exists(
		select 1 from sqlite_master where type = 'table' and name = 'upgrade_credential_lineage_links'
	)`).Scan(&tablePresent); err != nil {
		return nil, fmt.Errorf("check lineage schema: %w", err)
	}
	if !tablePresent {
		return nil, nil
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query active lineage graph links: %w", err)
	}
	defer rows.Close()
	return scanLineageLinks(rows)
}
