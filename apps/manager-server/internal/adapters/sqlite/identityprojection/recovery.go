package identityprojection

import (
	"context"
	"database/sql"
	"fmt"
	"log"

	ports "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/ports/identityprojection"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/sqliteutil"
)

type recoveryPhase int

const (
	verifyArchive recoveryPhase = iota
	verifyProjections
	replayRetained
)

// Only the final transaction publishes a new checkpoint. This cursor is a
// disposable optimization: on restart repeat both proofs and idempotent writes.
type recoveryProgress struct {
	revision, previous, checkpoint, target int64
	phase                                  recoveryPhase
	fullRebuild                            bool
	hasRefCursor, hasRowCursor             bool
	refCursor                              string
	rowCursor, rawCursor                   int64
	archived, verified, processed          int64
}

func (p recoveryProgress) matches(s ports.State, previous, current int64) bool {
	return p.revision == current && p.previous == previous && p.checkpoint == s.LastProcessedEventID
}

// CatchUp acquired a write lock before reading the revision and checkpoint.
// Each page therefore runs against that revision through commit. The old
// revision stays in SQLite until the final batch commits, preventing archive
// deletion and cross-revision reads while status is pending or backfilling.
func (r *repository) recoverBatch(ctx context.Context, tx *sql.Tx, p recoveryProgress, s ports.State, limit int, nowMS int64) (result ports.CatchUpResult, err error) {
	defer func() {
		if err != nil && !sqliteutil.IsBusyError(err) {
			r.recovery = nil
		}
	}()
	if !p.fullRebuild && (p.previous < 0 || p.checkpoint <= 0 || s.ProcessedEvents <= 0) {
		return result, fmt.Errorf("%w: no trusted identity checkpoint", ports.ErrArchiveEvidence)
	}
	if p.target == 0 {
		if err = tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(id),0) FROM usage_events`).Scan(&p.target); err != nil {
			return result, err
		}
		p.target = max(p.target, p.checkpoint)
		if !p.fullRebuild {
			log.Printf("[canonical-projection] preserved replay started: previous_revision=%d target_revision=%d target_event_id=%d", p.previous, p.revision, p.target)
		}
	}
	remaining := limit
	status := "pending"
	for remaining > 0 {
		switch p.phase {
		case verifyArchive:
			if err = p.verifyRefs(ctx, tx, &remaining); err != nil {
				return result, err
			}
		case verifyProjections:
			if err = p.verifyRows(ctx, tx, &remaining); err != nil {
				return result, err
			}
		case replayRetained:
			status = "backfilling"
			batch, readErr := readEvents(ctx, tx, p.rawCursor, p.target, remaining+1)
			if readErr != nil {
				return result, readErr
			}
			hasMore := len(batch) > remaining
			if hasMore {
				batch = batch[:remaining]
			}
			if len(batch) > 0 {
				if err = projectBatch(ctx, tx, batch, nowMS); err != nil {
					return result, err
				}
				p.rawCursor = batch[len(batch)-1].UsageEventID
				p.processed += int64(len(batch))
				result.Processed += len(batch)
				remaining -= len(batch)
			}
			if !hasMore {
				var latest int64
				if err = tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(id),0) FROM usage_events`).Scan(&latest); err != nil {
					return result, err
				}
				s.LastProcessedEventID = p.target
				s.TargetEventID = max(p.target, latest)
				s.ProcessedEvents = p.processed + p.verified
				result.Rebuilt = true
				result, err = finishBatch(ctx, tx, s, p.revision, latest, nowMS, result)
				if err == nil {
					r.recovery = nil
					if !p.fullRebuild {
						log.Printf("[canonical-projection] preserved replay completed: verified=%d retained=%d pending=%t", p.verified, p.processed, result.Pending)
					}
				}
				return result, err
			}
			remaining = 0
		}
	}
	// Keep an existing error status and last_error intact while pure evidence
	// verification is still running so multi-batch periodic retries of a large
	// failing archive never flap error -> pending -> error.
	if status == "pending" && s.Status == "error" {
		if _, err = tx.ExecContext(ctx, `UPDATE gateway_usage_identity_projection_state
		SET updated_at_ms=? WHERE state_name=? AND schema_version=?`, nowMS, StateName, CurrentSchemaVersion); err != nil {
			return result, err
		}
	} else {
		if _, err = tx.ExecContext(ctx, `UPDATE gateway_usage_identity_projection_state
		SET status=?,updated_at_ms=?,finished_at_ms=NULL,last_error=NULL WHERE state_name=? AND schema_version=?`, status, nowMS, StateName, CurrentSchemaVersion); err != nil {
			return result, err
		}
	}
	if err = tx.Commit(); err != nil {
		return ports.CatchUpResult{}, err
	}
	r.recovery = &p
	if p.fullRebuild {
		result.LastProcessedEventID = p.rawCursor
		result.Rebuilt = true
	} else {
		result.LastProcessedEventID = p.checkpoint
	}
	result.TargetEventID = p.target
	result.Pending = true
	return result, nil
}
