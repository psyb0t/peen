package session

import (
	"context"
	"database/sql/driver"
	"sync"

	"github.com/google/uuid"
	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/ctxscope"
	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/psyb0t/peen/internal/pkg/db/repositories"
)

// streamedEventTypes are the frames a model streams while a turn runs. The
// turn's messages hold the text they add up to, so they are deleted when the
// turn ends.
func streamedEventTypes() []string {
	return []string{
		eventTypeContentBlockStart,
		eventTypeContentBlockDelta,
		eventTypeContentBlockStop,
	}
}

// streamPruneState tracks PruneEndedTurnDeltas across calls: where its walk
// over the ended turns stands, and whether a full walk found nothing left.
type streamPruneState struct {
	// mu lets one prune run at a time and guards after and lapDeleted.
	mu sync.Mutex
	// after is the last ended turn the walk finished, in ID order.
	after uuid.UUID
	// lapDeleted counts the rows the current walk has deleted so far.
	lapDeleted int

	// flagMu guards settled and dirty, apart from mu so a failed delete can
	// re-arm the prune while a walk is running.
	flagMu sync.Mutex
	// settled is set once a whole walk deleted nothing. New turns delete
	// their own frames, so later calls return at once until a delete fails.
	settled bool
	// dirty is set when a delete failed or stopped short during a walk, so
	// that walk does not mark the prune settled.
	dirty bool
}

func (p *streamPruneState) isSettled() bool {
	p.flagMu.Lock()
	defer p.flagMu.Unlock()

	return p.settled
}

// rearm makes the next PruneEndedTurnDeltas look for rows again.
func (p *streamPruneState) rearm() {
	p.flagMu.Lock()
	defer p.flagMu.Unlock()

	p.settled = false
	p.dirty = true
}

// endWalk closes a walk over every ended turn. The prune settles only when the
// walk found nothing to delete and no delete failed or stopped short during
// it. Otherwise the next call walks again to confirm.
func (p *streamPruneState) endWalk(found bool) {
	p.flagMu.Lock()
	defer p.flagMu.Unlock()

	if found || p.dirty {
		p.dirty = false

		return
	}

	p.settled = true
}

// recordEndedTurn notes on the running feed transaction that the turn ended.
func recordEndedTurn(ctx context.Context, sessionID, turnID uuid.UUID) {
	collector := feedCollectorFromContext(ctx)
	if collector == nil {
		return
	}

	collector.recordEndedTurn(sessionID, turnID)
}

// deleteEndedTurnStreams deletes the streamed frames of turns that just
// ended, after the transaction that ended them committed. It deletes at most
// streamedEventInlineRows per turn so the caller does not wait on a huge turn,
// and leaves the rest to PruneEndedTurnDeltas. It never fails the turn end,
// which is already committed: a failure is logged and left to the prune.
func (s *Store) deleteEndedTurnStreams(
	ctx context.Context,
	turns []endedTurn,
) {
	for _, turn := range turns {
		deleted, err := s.deleteTurnStreamRows(
			ctx, turn.sessionID, turn.turnID, streamedEventInlineRows,
		)
		if err != nil {
			ctxscope.GetLogger(ctx).Warn(
				"ended turn streamed frames left for the prune",
				"session_id", turn.sessionID.String(),
				"turn_id", turn.turnID.String(),
				"err", err,
			)
			s.streamPrune.rearm()

			continue
		}

		if deleted >= streamedEventInlineRows {
			s.streamPrune.rearm()
		}
	}
}

// deleteTurnStreamRows deletes up to maxRows of a turn's streamed frames in
// batches of streamedEventRowsPerBatch, one transaction each, so no batch
// holds the writer connection for long. It returns how many it deleted, which
// is below maxRows only when the turn has none left.
func (s *Store) deleteTurnStreamRows(
	ctx context.Context,
	sessionID, turnID uuid.UUID,
	maxRows int,
) (int, error) {
	return deleteStreamRows(ctx, maxRows, func(rows int) (int, error) {
		return s.deleteTurnStreamBatch(ctx, sessionID, turnID, rows)
	})
}

// deleteStreamRows runs deleteBatch until it has deleted maxRows rows or a
// batch deletes fewer than it was asked to. It returns how many rows it
// deleted, which is below maxRows only when the owner has none left.
func deleteStreamRows(
	ctx context.Context,
	maxRows int,
	deleteBatch func(rows int) (int, error),
) (int, error) {
	total := 0

	for total < maxRows {
		if err := ctx.Err(); err != nil {
			return total, ctxerrors.Wrap(err, "delete streamed frames")
		}

		batch := min(streamedEventRowsPerBatch, maxRows-total)

		deleted, err := deleteBatch(batch)
		if err != nil {
			return total, err
		}

		total += deleted

		if deleted < batch {
			break
		}
	}

	return total, nil
}

// deleteTurnStreamBatch deletes up to rows of a turn's streamed frames. The
// events_session_turn_feed_sequence_index finds them by session and turn.
func (s *Store) deleteTurnStreamBatch(
	ctx context.Context,
	sessionID, turnID uuid.UUID,
	rows int,
) (int, error) {
	return deleteStreamBatch(s.query, streamBatch{
		find: func(tx *repositories.Query) ([]driver.Valuer, error) {
			return findTurnStreamIDs(ctx, tx, sessionID, turnID, rows)
		},
		remove: func(
			tx *repositories.Query,
			ids []driver.Valuer,
		) (int64, error) {
			return removeTurnStreamIDs(ctx, tx, sessionID, ids)
		},
	})
}

func findTurnStreamIDs(
	ctx context.Context,
	tx *repositories.Query,
	sessionID, turnID uuid.UUID,
	rows int,
) ([]driver.Valuer, error) {
	event := tx.Event

	found, err := event.WithContext(ctx).
		Select(event.ID).
		Where(
			event.SessionID.Eq(sessionID),
			event.TurnID.Eq(turnID),
			event.EventType.In(streamedEventTypes()...),
		).
		Order(event.FeedSequence.Asc()).
		Limit(rows).
		Find()
	if err != nil {
		return nil, ctxerrors.Wrap(err, "find turn streamed frames")
	}

	return streamIDs(found, func(row *models.Event) driver.Valuer {
		return row.ID
	}), nil
}

func removeTurnStreamIDs(
	ctx context.Context,
	tx *repositories.Query,
	sessionID uuid.UUID,
	ids []driver.Valuer,
) (int64, error) {
	event := tx.Event

	result, err := event.WithContext(ctx).
		Where(event.SessionID.Eq(sessionID), event.ID.In(ids...)).
		Delete()
	if err != nil {
		return 0, ctxerrors.Wrap(err, "delete turn streamed frames")
	}

	return result.RowsAffected, nil
}

// streamIDs lists the IDs of the rows a batch found.
func streamIDs[Row any](
	rows []*Row,
	identify func(*Row) driver.Valuer,
) []driver.Valuer {
	ids := make([]driver.Valuer, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, identify(row))
	}

	return ids
}

// streamBatch is one batch of streamed rows: the IDs find selects, and the
// delete of those IDs.
type streamBatch struct {
	find   func(tx *repositories.Query) ([]driver.Valuer, error)
	remove func(tx *repositories.Query, ids []driver.Valuer) (int64, error)
}

// deleteStreamBatch finds and deletes one batch in a transaction of its own
// and returns how many rows it deleted.
func deleteStreamBatch(
	query *repositories.Query,
	batch streamBatch,
) (int, error) {
	deleted := 0

	err := query.Transaction(func(tx *repositories.Query) error {
		ids, err := batch.find(tx)
		if err != nil {
			return err
		}

		if len(ids) == 0 {
			return nil
		}

		affected, err := batch.remove(tx, ids)
		if err != nil {
			return err
		}

		deleted = int(affected)

		return nil
	})
	if err != nil {
		return 0, ctxerrors.Wrap(err, "delete streamed frame batch")
	}

	return deleted, nil
}

// PruneEndedTurnDeltas deletes the streamed frames (content_block_start,
// content_block_delta, content_block_stop) of turns that ended, at most limit
// rows per call, in batches of streamedEventRowsPerBatch. Turns delete their
// own frames when they end, so this removes what turns that ended before that
// change left behind and what a turn end could not finish. A running turn is
// never touched, because a client that reconnects mid-turn replays its frames.
// It returns how many rows it deleted. Successive calls walk the ended turns
// in ID order, examining at most endedTurnPruneMaxPages pages of turns per
// call, and start over after the last one. Once a whole walk finds
// nothing, calls return 0 without reading until a turn end leaves rows behind.
func (s *Store) PruneEndedTurnDeltas(
	ctx context.Context,
	limit int,
) (int, error) {
	return pruneEndedStreams(limit, streamWalk{
		state: &s.streamPrune,
		listEnded: func(after uuid.UUID) ([]streamOwner, error) {
			return s.listEndedTurnOwners(ctx, after)
		},
		deleteRows: func(owner streamOwner, maxRows int) (int, error) {
			return s.deleteTurnStreamRows(
				ctx, owner.sessionID, owner.id, maxRows,
			)
		},
	})
}

// streamOwner is a turn or a child run that ended and may still own streamed
// frames.
type streamOwner struct {
	sessionID uuid.UUID
	id        uuid.UUID
}

// streamWalk is what pruneEndedStreams needs to walk one kind of ended owner.
type streamWalk struct {
	// state is the walk's position and settled flag.
	state *streamPruneState
	// listEnded returns the next page of ended owners with an ID after the
	// given one, in ID order. An empty page ends the walk.
	listEnded func(after uuid.UUID) ([]streamOwner, error)
	// deleteRows deletes up to maxRows streamed frames of one owner.
	deleteRows func(owner streamOwner, maxRows int) (int, error)
}

// pruneEndedStreams deletes the streamed frames of ended owners, at most limit
// rows per call. See PruneEndedTurnDeltas for how successive calls walk.
func pruneEndedStreams(
	limit int,
	walk streamWalk,
) (int, error) {
	if limit < 1 {
		return 0, ctxerrors.Wrap(commerr.ErrValidationFailed, "prune limit")
	}

	state := walk.state

	state.mu.Lock()
	defer state.mu.Unlock()

	if state.isSettled() {
		return 0, nil
	}

	deleted := 0

	for range endedTurnPruneMaxPages {
		if deleted >= limit {
			break
		}

		finished, err := pruneEndedStreamPage(limit, &deleted, walk)
		if err != nil {
			state.rearm()

			return deleted, err
		}

		if finished {
			break
		}
	}

	return deleted, nil
}

// pruneEndedStreamPage prunes the next page of ended owners, adding what it
// deletes to *deleted. It reports true when the budget is spent or the walk
// ended. The caller holds the walk state's mu.
func pruneEndedStreamPage(
	limit int,
	deleted *int,
	walk streamWalk,
) (bool, error) {
	state := walk.state

	owners, err := walk.listEnded(state.after)
	if err != nil {
		return false, err
	}

	if len(owners) == 0 {
		state.endWalk(state.lapDeleted > 0)
		state.after = uuid.Nil
		state.lapDeleted = 0

		return true, nil
	}

	for _, ended := range owners {
		count, err := walk.deleteRows(ended, limit-*deleted)
		*deleted += count
		state.lapDeleted += count

		if err != nil {
			return false, err
		}

		// An owner that used the whole budget may have rows left, so the walk
		// stays on it until a call finds fewer than the budget.
		if *deleted >= limit {
			return true, nil
		}

		state.after = ended.id
	}

	return false, nil
}

// listEndedTurnOwners returns the next page of ended turns after the given
// ID, in ID order.
func (s *Store) listEndedTurnOwners(
	ctx context.Context,
	after uuid.UUID,
) ([]streamOwner, error) {
	turn := s.query.Turn

	query := turn.WithContext(ctx).
		Where(turn.State.Neq(string(models.TurnStateRunning)))
	if after != uuid.Nil {
		query = query.Where(turn.ID.Gt(after))
	}

	turns, err := query.Order(turn.ID).Limit(endedTurnPruneTurnsPerPage).Find()
	if err != nil {
		return nil, ctxerrors.Wrap(err, "list ended turns to prune")
	}

	owners := make([]streamOwner, 0, len(turns))
	for _, ended := range turns {
		owners = append(owners, streamOwner{
			sessionID: ended.SessionID, id: ended.ID,
		})
	}

	return owners, nil
}
