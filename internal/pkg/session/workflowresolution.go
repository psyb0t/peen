package session

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/ctxscope"
	"github.com/psyb0t/go-workflows/backend"
	"github.com/psyb0t/go-workflows/workflow"
	"github.com/psyb0t/peen/internal/pkg/db"
	"github.com/psyb0t/peen/internal/pkg/db/models"
)

// isRemovedWorkflow reports a resolution that failed because an execution of
// the instance, or its successor, is gone from workflow storage.
func isRemovedWorkflow(err error) bool {
	return errors.Is(err, backend.ErrInstanceNotFound) ||
		errors.Is(err, commerr.ErrInvalidState)
}

// resolutionFailure decides whether a failed resolution is an error. initial
// is the execution ID the runtime submits the instance under.
func resolutionFailure(
	execution *models.Execution,
	initial string,
	err error,
) error {
	switch {
	case errors.Is(err, backend.ErrInstanceNotFound) &&
		execution.WorkflowExecutionID == initial:
		// The record is written before its initial SDK submission.
		return nil
	case isExecutionTerminal(execution.State) && isRemovedWorkflow(err):
		// Retention removes a terminal execution's workflow instances, so
		// the pointer stays as saved. Nothing reads a terminal execution
		// through it.
		return nil
	case errors.Is(err, backend.ErrInstanceNotFound):
		return ctxerrors.Wrap(commerr.ErrInvalidState,
			"cached workflow successor is missing")
	}

	return ctxerrors.Wrap(err, "resolve session workflow execution")
}

func (s *Store) resolveWorkflowExecution(
	ctx context.Context,
	execution *models.Execution,
) error {
	if s.workflowHandle.Workflows == nil ||
		execution.WorkflowExecutionID == "" {
		return nil
	}

	previous := execution.WorkflowExecutionID
	instanceID := fmt.Sprintf("%s/%s", execution.SessionID, execution.ID)
	initial := uuid.NewSHA1(uuid.NameSpaceOID, []byte(instanceID)).String()

	instance, err := db.ResolveWorkflowExecution(ctx,
		s.workflowHandle.Workflows, &workflow.Instance{
			InstanceID:  instanceID,
			ExecutionID: previous,
		})
	if err != nil {
		return resolutionFailure(execution, initial, err)
	}

	if instance.ExecutionID == previous {
		return nil
	}

	repo := s.query.Execution

	_, err = repo.WithContext(ctx).Where(
		repo.SessionID.Eq(execution.SessionID), repo.ID.Eq(execution.ID),
		repo.WorkflowExecutionID.Eq(previous),
	).UpdateColumnSimple(repo.WorkflowExecutionID.Value(instance.ExecutionID))
	if err != nil {
		ctxscope.GetLogger(ctx).Warn("workflow pointer repair failed",
			"execution_id", execution.ID, "err", err)
	}

	execution.WorkflowExecutionID = instance.ExecutionID

	return nil
}
