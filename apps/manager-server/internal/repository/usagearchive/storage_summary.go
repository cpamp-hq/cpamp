package usagearchive

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// ArchiveRunTotals holds O(1) SQL-aggregated metadata across all persisted
// usage_archive_runs rows without loading every row into memory.
type ArchiveRunTotals struct {
	RunCount          int64
	DeletedEventCount int64
	CompressedBytes   int64
	UncompressedBytes int64
}

// ReadArchiveRunTotals computes aggregate counts and byte totals across
// usage_archive_runs in one lightweight SQL query.
func (r *Repository) ReadArchiveRunTotals(ctx context.Context) (ArchiveRunTotals, error) {
	if r == nil || r.db == nil {
		return ArchiveRunTotals{}, errors.New("usage archive repository is not initialized")
	}
	var totals ArchiveRunTotals
	err := r.db.QueryRowContext(ctx, `
		select
			count(*),
			coalesce(sum(deleted_event_count), 0),
			coalesce(sum(archived_compressed_bytes), 0),
			coalesce(sum(archived_uncompressed_bytes), 0)
		from usage_archive_runs
	`).Scan(
		&totals.RunCount,
		&totals.DeletedEventCount,
		&totals.CompressedBytes,
		&totals.UncompressedBytes,
	)
	if err != nil {
		return ArchiveRunTotals{}, err
	}
	return totals, nil
}

// ReadArchiveRunStatusesByIDs looks up persisted statuses ONLY for the bounded
// set of run IDs encountered during a filesystem walk (chunked to stay well
// below SQLite bind-parameter limits).
func (r *Repository) ReadArchiveRunStatusesByIDs(ctx context.Context, runIDs []string) (map[string]string, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("usage archive repository is not initialized")
	}
	statuses := make(map[string]string, len(runIDs))
	if len(runIDs) == 0 {
		return statuses, nil
	}
	const chunkSize = 200
	for start := 0; start < len(runIDs); start += chunkSize {
		if err := ctx.Err(); err != nil {
			return statuses, err
		}
		end := start + chunkSize
		if end > len(runIDs) {
			end = len(runIDs)
		}
		chunk := runIDs[start:end]
		placeholders := strings.TrimRight(strings.Repeat("?,", len(chunk)), ",")
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		rows, err := r.db.QueryContext(
			ctx,
			`select id, status from usage_archive_runs where id in (`+placeholders+`)`,
			args...,
		)
		if err != nil {
			return statuses, err
		}
		for rows.Next() {
			var id, status string
			if scanErr := rows.Scan(&id, &status); scanErr != nil {
				_ = rows.Close()
				return statuses, scanErr
			}
			statuses[id] = status
		}
		if rowErr := rows.Err(); rowErr != nil {
			_ = rows.Close()
			return statuses, rowErr
		}
		if closeErr := rows.Close(); closeErr != nil {
			return statuses, closeErr
		}
	}
	return statuses, nil
}

// HasActiveRunRow checks whether any row in usage_archive_runs is in an active
// mutating stage (archiving/verifying/deleting).
func (r *Repository) HasActiveRunRow(ctx context.Context) (bool, error) {
	if r == nil || r.db == nil {
		return false, errors.New("usage archive repository is not initialized")
	}
	var exists int
	err := r.db.QueryRowContext(
		ctx,
		`select exists (select 1 from usage_archive_runs where status in ('archiving', 'verifying', 'deleting'))`,
	).Scan(&exists)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	return exists == 1, nil
}
