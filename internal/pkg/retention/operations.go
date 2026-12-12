package retention

import (
	"context"
	"time"

	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/peen/internal/pkg/db"
	"github.com/psyb0t/peen/internal/pkg/session"
)

const (
	vacuumTargetSessions  = "sessions"
	vacuumTargetWorkflows = "workflows"
)

// NewOperations builds the production steps over one open store. It holds a
// single RecompactState, so the Operations value lives as long as the process
// and a column that reached its end is not read again. A handle without
// workflow storage gets no blob sweep and no workflows.db vacuum, and
// execution pruning then removes rows only.
func NewOperations(
	handle *db.Handle,
	store *session.Store,
) (Operations, error) {
	if handle == nil || handle.GormDB == nil {
		return Operations{}, ctxerrors.Wrap(
			commerr.ErrRequiredFieldNotSet, "retention database handle")
	}

	state := NewRecompactState()
	executions := NewExecutionDeps(handle)

	operations := Operations{
		PruneExecutions: func(
			ctx context.Context,
			before time.Time,
			limit int,
		) (ExecutionPruneResult, error) {
			return PruneExecutions(ctx, executions, before, limit)
		},
		Recompact: func(
			ctx context.Context,
			limit int,
		) (RecompactResult, error) {
			return Recompact(ctx,
				RecompactDeps{Database: handle, State: state}, limit)
		},
		Vacuum: []VacuumTarget{{
			Name: vacuumTargetSessions,
			Run: func(ctx context.Context, pages int) (int, error) {
				return IncrementalVacuum(ctx, handle.SQLDB(), pages)
			},
		}},
	}

	if store != nil {
		operations.PruneTurnDeltas = store.PruneEndedTurnDeltas
		operations.PruneAgentRunDeltas = store.PruneEndedAgentRunDeltas
	}

	if handle.Workflows == nil {
		return operations, nil
	}

	workflows := handle.Workflows

	operations.SweepBlobs = func(
		ctx context.Context,
		limit int,
	) (SweepResult, error) {
		return SweepBlobs(ctx,
			SweepDeps{Database: handle, Workflows: workflows}, limit)
	}
	operations.Vacuum = append(operations.Vacuum, VacuumTarget{
		Name: vacuumTargetWorkflows,
		Run: func(ctx context.Context, pages int) (int, error) {
			return IncrementalVacuum(ctx, workflows.SQLDB(), pages)
		},
	})

	return operations, nil
}
