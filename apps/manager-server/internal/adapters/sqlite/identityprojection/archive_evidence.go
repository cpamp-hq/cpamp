package identityprojection

import (
	"context"
	"database/sql"
	"fmt"

	appidentity "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/application/identityprojection"
	ports "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/ports/identityprojection"
)

// Cache only within a batch: both tables may change between transactions.
type batchBindings struct {
	tx                *sql.Tx
	keys, credentials map[string][]appidentity.SourceBindingRecord
}

func newBatchBindings(tx *sql.Tx) batchBindings {
	return batchBindings{tx, make(map[string][]appidentity.SourceBindingRecord), make(map[string][]appidentity.SourceBindingRecord)}
}

func (b batchBindings) lookup(ctx context.Context, hash, authID string) ([]appidentity.SourceBindingRecord, []appidentity.SourceBindingRecord, error) {
	keys, err := b.load(ctx, b.keys, hash, `SELECT api_key_id, runtime_identity, first_seen_at_ms, COALESCE(retired_at_ms,0)
 FROM gateway_api_key_source_bindings WHERE api_key_hash = ?`)
	if err != nil {
		return nil, nil, err
	}
	creds, err := b.load(ctx, b.credentials, authID, `SELECT credential_id, runtime_identity, first_seen_at_ms, COALESCE(retired_at_ms,0)
 FROM gateway_credential_source_bindings WHERE source_auth_id = ?`)
	return keys, creds, err
}

func (b batchBindings) load(ctx context.Context, cache map[string][]appidentity.SourceBindingRecord, key, query string) ([]appidentity.SourceBindingRecord, error) {
	if records, ok := cache[key]; key == "" || ok {
		return records, nil
	}
	rows, err := b.tx.QueryContext(ctx, query, key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var records []appidentity.SourceBindingRecord
	for rows.Next() {
		var record appidentity.SourceBindingRecord
		if err := rows.Scan(&record.CanonicalID, &record.RuntimeIdentity, &record.FirstSeenAtMS, &record.RetiredAtMS); err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	cache[key] = records
	return records, nil
}

// A source ID is unique only within an archive run. Walk the event_hash primary
// key, including undeleted refs in the page limit to bound sparse scans.
func (p *recoveryProgress) verifyRefs(ctx context.Context, tx *sql.Tx, remaining *int) error {
	pageLimit := *remaining
	var (
		rows *sql.Rows
		err  error
	)
	if p.hasRefCursor {
		rows, err = tx.QueryContext(ctx, `SELECT a.event_hash, a.raw_deleted_at_ms IS NOT NULL,
			p.usage_event_id IS NOT NULL, l.event_hash IS NOT NULL AND l.raw_event_id IS NULL,
			u.id IS NULL AND by_hash.id IS NULL
		FROM usage_archive_event_refs a
		LEFT JOIN gateway_usage_identity_projection_v1 p ON p.usage_event_id=a.raw_event_id
			AND p.event_hash=a.event_hash AND p.evidence_timestamp_ms=a.timestamp_ms AND p.schema_version=?
		LEFT JOIN usage_event_identity_ledger l ON l.event_hash=a.event_hash AND l.timestamp_ms=a.timestamp_ms
		LEFT JOIN usage_events u ON u.id=a.raw_event_id
		LEFT JOIN usage_events by_hash ON by_hash.event_hash=a.event_hash
		WHERE a.event_hash > ? ORDER BY a.event_hash LIMIT ?`, CurrentSchemaVersion, p.refCursor, pageLimit+1)
	} else {
		rows, err = tx.QueryContext(ctx, `SELECT a.event_hash, a.raw_deleted_at_ms IS NOT NULL,
			p.usage_event_id IS NOT NULL, l.event_hash IS NOT NULL AND l.raw_event_id IS NULL,
			u.id IS NULL AND by_hash.id IS NULL
		FROM usage_archive_event_refs a
		LEFT JOIN gateway_usage_identity_projection_v1 p ON p.usage_event_id=a.raw_event_id
			AND p.event_hash=a.event_hash AND p.evidence_timestamp_ms=a.timestamp_ms AND p.schema_version=?
		LEFT JOIN usage_event_identity_ledger l ON l.event_hash=a.event_hash AND l.timestamp_ms=a.timestamp_ms
		LEFT JOIN usage_events u ON u.id=a.raw_event_id
		LEFT JOIN usage_events by_hash ON by_hash.event_hash=a.event_hash
		ORDER BY a.event_hash LIMIT ?`, CurrentSchemaVersion, pageLimit+1)
	}
	if err != nil {
		return err
	}
	defer rows.Close()
	n := 0
	hasMore := false
	for rows.Next() {
		var hash string
		var deleted, projected, detached, absent bool
		if err := rows.Scan(&hash, &deleted, &projected, &detached, &absent); err != nil {
			return err
		}
		if n == pageLimit {
			hasMore = true
			break
		}
		n++
		p.refCursor = hash
		p.hasRefCursor = true
		if !deleted {
			continue
		}
		if !projected {
			return fmt.Errorf("%w: archived_projection_missing_or_mismatched", ports.ErrArchiveEvidence)
		}
		if !detached || !absent {
			return fmt.Errorf("%w: archive_evidence_mismatch", ports.ErrArchiveEvidence)
		}
		p.archived++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	*remaining -= n
	if !hasMore {
		if p.archived == 0 {
			return fmt.Errorf("%w: archive_evidence_missing", ports.ErrArchiveEvidence)
		}
		p.phase = verifyProjections
	}
	return nil
}

// Reverse check. Every deleted ref matched a distinct projection above. The
// number of projections with no raw source must be exactly that count. No
// deleted source may be beyond the last trusted checkpoint.
func (p *recoveryProgress) verifyRows(ctx context.Context, tx *sql.Tx, remaining *int) error {
	pageLimit := *remaining
	var (
		rows *sql.Rows
		err  error
	)
	if p.hasRowCursor {
		rows, err = tx.QueryContext(ctx, `SELECT p.usage_event_id,p.event_hash,p.request_id,p.evidence_timestamp_ms,
			p.api_key_state,p.api_key_id,p.api_key_source_hash,p.credential_state,p.credential_id,p.credential_source_auth_id,
			p.schema_version,p.projected_at_ms,u.id IS NULL,u.event_hash IS p.event_hash AND u.timestamp_ms IS p.evidence_timestamp_ms
		FROM gateway_usage_identity_projection_v1 p LEFT JOIN usage_events u ON u.id=p.usage_event_id
		WHERE p.usage_event_id > ? ORDER BY p.usage_event_id LIMIT ?`, p.rowCursor, pageLimit+1)
	} else {
		rows, err = tx.QueryContext(ctx, `SELECT p.usage_event_id,p.event_hash,p.request_id,p.evidence_timestamp_ms,
			p.api_key_state,p.api_key_id,p.api_key_source_hash,p.credential_state,p.credential_id,p.credential_source_auth_id,
			p.schema_version,p.projected_at_ms,u.id IS NULL,u.event_hash IS p.event_hash AND u.timestamp_ms IS p.evidence_timestamp_ms
		FROM gateway_usage_identity_projection_v1 p LEFT JOIN usage_events u ON u.id=p.usage_event_id
		ORDER BY p.usage_event_id LIMIT ?`, pageLimit+1)
	}
	if err != nil {
		return err
	}
	type scannedRow struct {
		proj    ports.UsageIdentityProjection
		deleted bool
		same    bool
	}
	batch := make([]scannedRow, 0, pageLimit)
	hasMore := false
	for rows.Next() {
		var item scannedRow
		if err := rows.Scan(&item.proj.UsageEventID, &item.proj.EventHash, &item.proj.RequestID, &item.proj.EvidenceTimestampMS,
			&item.proj.APIKeyState, &item.proj.APIKeyID, &item.proj.APIKeySourceHash, &item.proj.CredentialState, &item.proj.CredentialID, &item.proj.CredentialSourceAuthID,
			&item.proj.SchemaVersion, &item.proj.ProjectedAtMS, &item.deleted, &item.same); err != nil {
			rows.Close()
			return err
		}
		if len(batch) == pageLimit {
			hasMore = true
			break
		}
		batch = append(batch, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	bindings := newBatchBindings(tx)
	for _, item := range batch {
		row := item.proj
		p.rowCursor = row.UsageEventID
		p.hasRowCursor = true
		if !item.deleted {
			if !item.same || row.UsageEventID > p.target {
				return fmt.Errorf("%w: retained_projection_mismatch", ports.ErrArchiveEvidence)
			}
			continue
		}
		if row.UsageEventID > p.checkpoint {
			return fmt.Errorf("%w: archived_projection_beyond_checkpoint", ports.ErrArchiveEvidence)
		}
		keys, creds, err := bindings.lookup(ctx, row.APIKeySourceHash, row.CredentialSourceAuthID)
		if err != nil {
			return err
		}
		if err := appidentity.CheckArchivedMapping(row, keys, creds); err != nil {
			return fmt.Errorf("%w: %w", ports.ErrArchiveEvidence, err)
		}
		p.verified++
	}
	*remaining -= len(batch)
	if !hasMore {
		if p.archived != p.verified {
			return fmt.Errorf("%w: archive_evidence_missing", ports.ErrArchiveEvidence)
		}
		p.phase = replayRetained
	}
	return nil
}
