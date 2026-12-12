package retention

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/ctxscope"
	"github.com/psyb0t/go-workflows/backend"
	"github.com/psyb0t/go-workflows/core"
	"github.com/psyb0t/go-workflows/workflow"
	"github.com/psyb0t/peen/internal/pkg/db"
	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/psyb0t/peen/internal/pkg/db/repositories"
	"gorm.io/gorm"
)

const (
	// executionCandidatePageSize bounds how many candidates one selection
	// query returns, so a pass never holds the whole backlog in memory.
	executionCandidatePageSize = 50
	// executionDeleteBatchSize bounds the rows one DELETE removes. Each
	// activity row holds a whole turn context, so a batch stays small enough
	// that the single writer connection is free again quickly.
	executionDeleteBatchSize = 100
)

// ExecutionSkipReason names why a pass left an execution untouched.
type ExecutionSkipReason string

const (
	// ExecutionSkipWorkflowActive marks a terminal execution whose workflow
	// instance is still active. Storage disagrees about it, so the pass
	// neither removes the instance nor deletes the rows, and selects the
	// execution again on the next pass.
	ExecutionSkipWorkflowActive ExecutionSkipReason = "workflowActive"
)

// WorkflowBackend is the part of the go-workflows backend a pass uses.
// *db.WorkflowStorage satisfies it.
type WorkflowBackend interface {
	db.WorkflowChainReader
	RemoveWorkflowInstance(
		ctx context.Context,
		instance *workflow.Instance,
	) error
}

// ExecutionDeps carries the two databases a pass prunes.
type ExecutionDeps struct {
	// Database is the open peen.db.
	Database *gorm.DB
	// Workflows is the backend over workflows.db. Nil skips the workflow
	// removal, for a runtime that has no workflow storage.
	Workflows WorkflowBackend
}

// NewExecutionDeps builds the dependencies from an open database handle.
// A handle without workflow storage yields a nil Workflows, not a typed nil.
func NewExecutionDeps(handle *db.Handle) ExecutionDeps {
	deps := ExecutionDeps{Database: handle.GormDB}
	if handle.Workflows != nil {
		deps.Workflows = handle.Workflows
	}

	return deps
}

// ExecutionSkip reports one execution a pass left alone on purpose.
type ExecutionSkip struct {
	SessionID   uuid.UUID
	ExecutionID uuid.UUID
	Reason      ExecutionSkipReason
}

// ExecutionFailure reports one execution a pass could not finish. Its rows
// are intact or partly deleted, and the next pass selects it again.
type ExecutionFailure struct {
	SessionID   uuid.UUID
	ExecutionID uuid.UUID
	Err         error
}

// ExecutionPruneResult counts what one PruneExecutions call did.
type ExecutionPruneResult struct {
	// Pruned counts executions whose workflow executions and rows are gone.
	Pruned int
	// WorkflowExecutionsRemoved counts go-workflows executions removed, one
	// per continue-as-new link.
	WorkflowExecutionsRemoved int
	ActivitiesDeleted         int64
	EventsDeleted             int64
	Skipped                   []ExecutionSkip
	Failed                    []ExecutionFailure
}

type executionPruner struct {
	query     *repositories.Query
	workflows WorkflowBackend
	pageSize  int
}

// executionCursor is the position after the last candidate a call examined.
type executionCursor struct {
	createdAt time.Time
	id        string
}

// PruneExecutions deletes the bulky per-step data of terminal executions
// whose last write is before the cutoff, oldest first, until limit
// executions are pruned or none is left. For each it removes every
// go-workflows execution of the instance "<sessionID>/<executionID>" and then
// deletes the execution's activity and event rows in bounded batches. The
// executions row stays, with its summary, state, and final context.
//
// An execution is judged on its own state: only completed, failed, and
// cancelled executions are touched, so a paused child of a finished root
// keeps everything and still resumes. Nothing in a running root reads the
// activities or events of a terminal child, so a child is pruned whatever
// state its root is in.
//
// The selection query returns only terminal executions that still hold an
// event or an activity no delivered inbox message points at, so a pruned
// execution is not selected again. Workflow storage is cleaned first and the
// rows second, so a failure in between leaves the execution selectable.
// Executions that could not be pruned are reported in the result and do not
// count toward limit, nor stop the pass. A cancelled context returns the
// partial result with the context error.
func PruneExecutions(
	ctx context.Context,
	deps ExecutionDeps,
	before time.Time,
	limit int,
) (ExecutionPruneResult, error) {
	var result ExecutionPruneResult

	if deps.Database == nil {
		return result, ctxerrors.Wrap(commerr.ErrRequiredFieldNotSet,
			"execution retention database")
	}

	if limit < 1 {
		return result, ctxerrors.Wrap(commerr.ErrValidationFailed,
			"execution retention limit")
	}

	pruner := executionPruner{
		query: repositories.Use(deps.Database), workflows: deps.Workflows,
		pageSize: executionCandidatePageSize,
	}

	err := pruner.run(ctx, before.UTC(), limit, &result)

	return result, err
}

func (p *executionPruner) run(
	ctx context.Context,
	before time.Time,
	limit int,
	result *ExecutionPruneResult,
) error {
	var cursor executionCursor

	for result.Pruned < limit {
		if err := ctx.Err(); err != nil {
			return ctxerrors.Wrap(err, "prune executions")
		}

		page, err := p.query.Execution.WithContext(ctx).PrunableExecutions(
			before, cursor.createdAt, cursor.id, p.pageSize)
		if err != nil {
			return ctxerrors.Wrap(err, "select prunable executions")
		}

		for _, candidate := range page {
			if result.Pruned >= limit {
				return nil
			}

			if err := p.pruneCandidate(ctx, candidate, result); err != nil {
				return err
			}
		}

		if len(page) < p.pageSize {
			return nil
		}

		last := page[len(page)-1]
		cursor = executionCursor{
			createdAt: last.CreatedAt.UTC(), id: last.ID.String(),
		}
	}

	return nil
}

// pruneCandidate prunes one execution. It returns an error only when the
// context ended; a failure of the execution itself goes into the result.
func (p *executionPruner) pruneCandidate(
	ctx context.Context,
	candidate *models.Execution,
	result *ExecutionPruneResult,
) error {
	if err := ctx.Err(); err != nil {
		return ctxerrors.Wrap(err, "prune executions")
	}

	removal, err := p.removeWorkflowExecutions(ctx, candidate)
	result.WorkflowExecutionsRemoved += removal.removed

	if err == nil && removal.active {
		result.Skipped = append(result.Skipped, ExecutionSkip{
			SessionID: candidate.SessionID, ExecutionID: candidate.ID,
			Reason: ExecutionSkipWorkflowActive,
		})

		ctxscope.GetLogger(ctx).Warn("execution retention skipped",
			"session_id", candidate.SessionID,
			"execution_id", candidate.ID,
			"reason", string(ExecutionSkipWorkflowActive))

		return nil
	}

	if err == nil {
		err = p.deleteRows(ctx, candidate, result)
	}

	if err == nil {
		result.Pruned++

		return nil
	}

	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxerrors.Wrap(ctxErr, "prune executions")
	}

	result.Failed = append(result.Failed, ExecutionFailure{
		SessionID: candidate.SessionID, ExecutionID: candidate.ID, Err: err,
	})

	ctxscope.GetLogger(ctx).Warn("execution retention failed",
		"session_id", candidate.SessionID,
		"execution_id", candidate.ID, "err", err)

	return nil
}

// workflowRemoval reports what removing an execution's workflow instance did.
type workflowRemoval struct {
	// removed counts the go-workflows executions deleted.
	removed int
	// active reports an instance that is still active, with nothing removed
	// after it was seen.
	active bool
}

// removeWorkflowExecutions removes every go-workflows execution of the
// candidate's instance, newest first. A crash part way then leaves a prefix
// of the continue-as-new chain, which the next pass still walks from the
// first execution. An instance already gone counts as removed.
func (p *executionPruner) removeWorkflowExecutions(
	ctx context.Context,
	candidate *models.Execution,
) (workflowRemoval, error) {
	if p.workflows == nil {
		return workflowRemoval{}, nil
	}

	chain, err := db.FollowWorkflowChain(ctx, p.workflows,
		initialWorkflowInstance(candidate))
	if errors.Is(err, backend.ErrInstanceNotFound) {
		return workflowRemoval{}, nil
	}

	if err != nil {
		return workflowRemoval{}, ctxerrors.Wrap(err, "read workflow chain")
	}

	if chain.State == core.WorkflowInstanceStateActive {
		return workflowRemoval{active: true}, nil
	}

	var removal workflowRemoval

	for index := len(chain.Executions) - 1; index >= 0; index-- {
		removeErr := p.workflows.RemoveWorkflowInstance(ctx,
			chain.Executions[index])

		switch {
		case removeErr == nil:
			removal.removed++
		case errors.Is(removeErr, backend.ErrInstanceNotFound):
			continue
		case errors.Is(removeErr, backend.ErrInstanceNotFinished):
			removal.active = true

			return removal, nil
		default:
			return removal, ctxerrors.Wrap(removeErr,
				"remove workflow execution")
		}
	}

	return removal, nil
}

// initialWorkflowInstance names the first go-workflows execution of an
// execution the way the runtime submits it.
func initialWorkflowInstance(execution *models.Execution) *workflow.Instance {
	instanceID := fmt.Sprintf("%s/%s", execution.SessionID, execution.ID)

	return &workflow.Instance{
		InstanceID: instanceID,
		ExecutionID: uuid.NewSHA1(uuid.NameSpaceOID,
			[]byte(instanceID)).String(),
	}
}

// deleteRows deletes the execution's activities and events. The executions
// row stays. Activities a delivered inbox message points at stay too,
// because the message keeps a foreign key to the step that consumed it.
func (p *executionPruner) deleteRows(
	ctx context.Context,
	candidate *models.Execution,
	result *ExecutionPruneResult,
) error {
	retained, err := p.retainedActivityIDs(ctx, candidate)
	if err != nil {
		return err
	}

	activities, err := p.deleteActivities(ctx, candidate, retained)
	result.ActivitiesDeleted += activities

	if err != nil {
		return err
	}

	events, err := p.deleteEvents(ctx, candidate)
	result.EventsDeleted += events

	return err
}

func (p *executionPruner) retainedActivityIDs(
	ctx context.Context,
	candidate *models.Execution,
) (map[uuid.UUID]bool, error) {
	inbox := p.query.ExecutionInboxMessage

	messages, err := inbox.WithContext(ctx).Select(inbox.DeliveredActivityID).
		Where(
			inbox.SessionID.Eq(candidate.SessionID),
			inbox.ExecutionID.Eq(candidate.ID),
			inbox.DeliveredActivityID.IsNotNull(),
		).Find()
	if err != nil {
		return nil, ctxerrors.Wrap(err, "read delivered inbox activities")
	}

	retained := make(map[uuid.UUID]bool, len(messages))
	for _, message := range messages {
		retained[*message.DeliveredActivityID] = true
	}

	return retained, nil
}

// deleteActivities deletes in batches. Each window it reads is wide enough
// to hold a full batch beyond the retained rows, so an empty remainder after
// filtering means nothing deletable is left.
func (p *executionPruner) deleteActivities(
	ctx context.Context,
	candidate *models.Execution,
	retained map[uuid.UUID]bool,
) (int64, error) {
	repo := p.query.ExecutionActivity

	var total int64

	for {
		if err := ctx.Err(); err != nil {
			return total, ctxerrors.Wrap(err, "delete execution activities")
		}

		rows, err := repo.WithContext(ctx).Select(repo.ID).Where(
			repo.SessionID.Eq(candidate.SessionID),
			repo.ExecutionID.Eq(candidate.ID),
		).Limit(executionDeleteBatchSize + len(retained)).Find()
		if err != nil {
			return total, ctxerrors.Wrap(err, "find execution activities")
		}

		ids := make([]driver.Valuer, 0, len(rows))

		for _, row := range rows {
			if !retained[row.ID] {
				ids = append(ids, row.ID)
			}
		}

		if len(ids) == 0 {
			return total, nil
		}

		info, err := repo.WithContext(ctx).Where(
			repo.SessionID.Eq(candidate.SessionID), repo.ID.In(ids...),
		).Delete()
		if err != nil {
			return total, ctxerrors.Wrap(err, "delete execution activities")
		}

		if info.RowsAffected == 0 {
			return total, ctxerrors.Wrap(commerr.ErrInvalidState,
				"execution activities were not deleted")
		}

		total += info.RowsAffected
	}
}

func (p *executionPruner) deleteEvents(
	ctx context.Context,
	candidate *models.Execution,
) (int64, error) {
	repo := p.query.ExecutionEvent

	var total int64

	for {
		if err := ctx.Err(); err != nil {
			return total, ctxerrors.Wrap(err, "delete execution events")
		}

		rows, err := repo.WithContext(ctx).Select(repo.ID).Where(
			repo.SessionID.Eq(candidate.SessionID),
			repo.ExecutionID.Eq(candidate.ID),
		).Limit(executionDeleteBatchSize).Find()
		if err != nil {
			return total, ctxerrors.Wrap(err, "find execution events")
		}

		if len(rows) == 0 {
			return total, nil
		}

		ids := make([]driver.Valuer, 0, len(rows))
		for _, row := range rows {
			ids = append(ids, row.ID)
		}

		info, err := repo.WithContext(ctx).Where(
			repo.SessionID.Eq(candidate.SessionID), repo.ID.In(ids...),
		).Delete()
		if err != nil {
			return total, ctxerrors.Wrap(err, "delete execution events")
		}

		if info.RowsAffected == 0 {
			return total, ctxerrors.Wrap(commerr.ErrInvalidState,
				"execution events were not deleted")
		}

		total += info.RowsAffected
	}
}
