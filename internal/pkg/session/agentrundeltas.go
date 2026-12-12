package session

import (
	"context"
	"database/sql/driver"

	"github.com/google/uuid"
	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxscope"
	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/psyb0t/peen/internal/pkg/db/repositories"
)

// streamedAgentRunEventTypes are the fragments a child run streams while it
// runs. The run's assistant message events and messages hold the text they
// add up to, so they are deleted when the run ends.
func streamedAgentRunEventTypes() []string {
	return []string{
		EventTypeAgentRunTextDelta,
		EventTypeAgentRunThinkingDelta,
	}
}

// endedAgentRun names a child run that reached a state it does not leave.
type endedAgentRun struct {
	sessionID  uuid.UUID
	agentRunID uuid.UUID
}

// endedAgentRunOf reports whether run is in a state that keeps no streaming
// client. An interrupted run is not: a restart can resume it, and a resumed
// run streams again.
func endedAgentRunOf(run *models.AgentRun) (endedAgentRun, bool) {
	switch run.State {
	case models.AgentRunStateCompleted,
		models.AgentRunStateFailed,
		models.AgentRunStateCancelled:
		return endedAgentRun{
			sessionID:  run.SessionID,
			agentRunID: run.ID,
		}, true
	case models.AgentRunStateRunning, models.AgentRunStateInterrupted:
		return endedAgentRun{}, false
	}

	return endedAgentRun{}, false
}

// recordEndedAgentRun notes on the running feed transaction that the child
// run ended.
func recordEndedAgentRun(ctx context.Context, run *models.AgentRun) {
	collector := feedCollectorFromContext(ctx)
	if collector == nil {
		return
	}

	ended, isEnded := endedAgentRunOf(run)
	if !isEnded {
		return
	}

	collector.recordEndedAgentRun(ended)
}

// deleteEndedAgentRunStreams deletes the streamed fragments of child runs that
// just ended, after the transaction that ended them committed. It deletes at
// most streamedEventInlineRows per run so the caller does not wait on a huge
// run, and leaves the rest to PruneEndedAgentRunDeltas. It never fails the run
// end, which is already committed: a failure is logged and left to the prune.
func (s *Store) deleteEndedAgentRunStreams(
	ctx context.Context,
	runs []endedAgentRun,
) {
	for _, run := range runs {
		deleted, err := s.deleteAgentRunStreamRows(
			ctx, run.sessionID, run.agentRunID, streamedEventInlineRows,
		)
		if err != nil {
			ctxscope.GetLogger(ctx).Warn(
				"ended agent run streamed fragments left for the prune",
				"session_id", run.sessionID.String(),
				"agent_run_id", run.agentRunID.String(),
				"err", err,
			)
			s.agentRunStreamPrune.rearm()

			continue
		}

		if deleted >= streamedEventInlineRows {
			s.agentRunStreamPrune.rearm()
		}
	}
}

// deleteAgentRunStreamRows deletes up to maxRows of a run's streamed
// fragments in batches of streamedEventRowsPerBatch, one transaction each. It
// returns how many it deleted, which is below maxRows only when the run has
// none left.
func (s *Store) deleteAgentRunStreamRows(
	ctx context.Context,
	sessionID, agentRunID uuid.UUID,
	maxRows int,
) (int, error) {
	return deleteStreamRows(ctx, maxRows, func(rows int) (int, error) {
		return s.deleteAgentRunStreamBatch(ctx, sessionID, agentRunID, rows)
	})
}

// deleteAgentRunStreamBatch deletes up to rows of a run's streamed fragments.
// The agent_run_events_run_sequence_id_index finds them by run.
func (s *Store) deleteAgentRunStreamBatch(
	ctx context.Context,
	sessionID, agentRunID uuid.UUID,
	rows int,
) (int, error) {
	return deleteStreamBatch(s.query, streamBatch{
		find: func(tx *repositories.Query) ([]driver.Valuer, error) {
			return findAgentRunStreamIDs(ctx, tx, sessionID, agentRunID, rows)
		},
		remove: func(
			tx *repositories.Query,
			ids []driver.Valuer,
		) (int64, error) {
			return removeAgentRunStreamIDs(ctx, tx, sessionID, ids)
		},
	})
}

func findAgentRunStreamIDs(
	ctx context.Context,
	tx *repositories.Query,
	sessionID, agentRunID uuid.UUID,
	rows int,
) ([]driver.Valuer, error) {
	event := tx.AgentRunEvent

	found, err := event.WithContext(ctx).
		Select(event.ID).
		Where(
			event.SessionID.Eq(sessionID),
			event.AgentRunID.Eq(agentRunID),
			event.EventType.In(streamedAgentRunEventTypes()...),
		).
		Order(event.Sequence.Asc()).
		Limit(rows).
		Find()
	if err != nil {
		return nil, ctxerrors.Wrap(err, "find agent run streamed fragments")
	}

	return streamIDs(found, func(row *models.AgentRunEvent) driver.Valuer {
		return row.ID
	}), nil
}

func removeAgentRunStreamIDs(
	ctx context.Context,
	tx *repositories.Query,
	sessionID uuid.UUID,
	ids []driver.Valuer,
) (int64, error) {
	event := tx.AgentRunEvent

	result, err := event.WithContext(ctx).
		Where(event.SessionID.Eq(sessionID), event.ID.In(ids...)).
		Delete()
	if err != nil {
		return 0, ctxerrors.Wrap(err, "delete agent run streamed fragments")
	}

	return result.RowsAffected, nil
}

// PruneEndedAgentRunDeltas deletes the streamed fragments
// (agent.run.text.delta, agent.run.thinking.delta) of child runs that ended,
// at most limit rows per call, in batches of streamedEventRowsPerBatch. Runs
// delete their own fragments when they end, so this removes what runs that
// ended before that change left behind and what a run end could not finish. A
// running or interrupted run is never touched, because a client that
// reconnects mid-run replays its fragments and a restart can resume it. It
// returns how many rows it deleted. Successive calls walk the ended runs in ID
// order like PruneEndedTurnDeltas, and once a whole walk finds nothing, calls
// return 0 without reading until a run end leaves rows behind.
func (s *Store) PruneEndedAgentRunDeltas(
	ctx context.Context,
	limit int,
) (int, error) {
	return pruneEndedStreams(limit, streamWalk{
		state: &s.agentRunStreamPrune,
		listEnded: func(after uuid.UUID) ([]streamOwner, error) {
			return s.listEndedAgentRunOwners(ctx, after)
		},
		deleteRows: func(owner streamOwner, maxRows int) (int, error) {
			return s.deleteAgentRunStreamRows(
				ctx, owner.sessionID, owner.id, maxRows,
			)
		},
	})
}

// listEndedAgentRunOwners returns the next page of ended child runs after the
// given ID, in ID order.
func (s *Store) listEndedAgentRunOwners(
	ctx context.Context,
	after uuid.UUID,
) ([]streamOwner, error) {
	run := s.query.AgentRun

	query := run.WithContext(ctx).Where(run.State.In(
		string(models.AgentRunStateCompleted),
		string(models.AgentRunStateFailed),
		string(models.AgentRunStateCancelled),
	))
	if after != uuid.Nil {
		query = query.Where(run.ID.Gt(after))
	}

	runs, err := query.Order(run.ID).
		Limit(endedAgentRunPruneRunsPerPage).
		Find()
	if err != nil {
		return nil, ctxerrors.Wrap(err, "list ended agent runs to prune")
	}

	owners := make([]streamOwner, 0, len(runs))
	for _, ended := range runs {
		owners = append(owners, streamOwner{
			sessionID: ended.SessionID, id: ended.ID,
		})
	}

	return owners, nil
}
