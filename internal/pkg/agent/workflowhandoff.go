package agent

import (
	"context"
	"errors"

	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxscope"
	"github.com/psyb0t/go-workflows/backend"
	"github.com/psyb0t/go-workflows/core"
	"github.com/psyb0t/peen/internal/pkg/db/models"
)

func (n *nativeWorkflowRunner) restoreWorkflowControls(
	ctx context.Context,
) error {
	if err := n.restoreRecoveryAdmission(ctx); err != nil {
		return ctxerrors.Wrap(err, "restore recovery admission")
	}

	if err := n.reconcileCancelledChildren(ctx); err != nil {
		return ctxerrors.Wrap(err, "restore native child cancellations")
	}

	return n.nudgeAdmittedExecutions(ctx)
}

// Restore the root queue before worker startup admits commands. SDK tasks
// may not run until later; their scheduling cannot reserve message order.
func (n *nativeWorkflowRunner) restoreRecoveryAdmission(
	ctx context.Context,
) error {
	runtime := n.dispatch.runtime
	if !runtime.resumeAfterCrash || runtime.store.IsActive(runtime.sessionID) {
		return nil
	}

	items, err := n.sessionExecutions(ctx, runtime.sessionID)
	if err != nil {
		return ctxerrors.Wrap(err, "read recovery admission roots")
	}

	for _, execution := range items {
		if execution.Kind != models.ExecutionKindRoot ||
			execution.State == models.ExecutionStatePaused {
			continue
		}

		input, err := retainedWorkflowSubmission(execution)
		if err != nil {
			return ctxerrors.Wrap(err, "read recovery admission context")
		}

		shared, err := n.dispatch.root.resolve(ctx, input)
		if err != nil {
			return ctxerrors.Wrap(err, "reserve recovery root turn")
		}

		shared.prepared.userMessages.deferUntilCompletion = true

		return nil
	}

	return nil
}

func (n *nativeWorkflowRunner) nudgeAdmittedExecutions(
	ctx context.Context,
) error {
	return n.handoffAdmittedExecutions(ctx, "")
}

// handoffAdmittedExecutions signals every admitted execution and, when none
// is a root, hands the idle session to deferred input and retained notices.
// finishedTurn is the state of the root turn that just ended, or empty when
// the caller is not a root finishing.
func (n *nativeWorkflowRunner) handoffAdmittedExecutions(
	ctx context.Context,
	finishedTurn models.TurnState,
) error {
	hasAdmittedRoot, err := n.nudgeUnpausedExecutions(ctx)
	if err != nil {
		return err
	}

	if hasAdmittedRoot {
		return nil
	}

	submitted, err := n.scheduleDeferredRoot(ctx)
	if err != nil {
		return ctxerrors.Wrap(err, "handoff retained deferred input")
	}

	runtime := n.dispatch.runtime

	// Waking retained questions is follow-up work for the session. A failure
	// there must not fail the turn that just finished or the worker start.
	if err := runtime.wakeRetainedQuestions(ctx); err != nil {
		ctxscope.GetLogger(ctx).Warn("retained agent notices not handed off",
			"reason", "handoff_notices_failed", "err", err)
	}

	// A notice published while the turn was ending degraded to queued, and
	// this worker's store never reports the turn as idle, so the re-check the
	// controller's store drives has no counterpart here. A cancelled or paused
	// turn is not re-checked, so stopping a session does not wake it again.
	if !submitted && isRecheckedTurnState(finishedTurn) &&
		!runtime.store.IsActive(runtime.sessionID) {
		runtime.recheckIdleWake(ctx, runtime.sessionID)
	}

	return nil
}

// nudgeUnpausedExecutions signals every execution that is not paused and
// reports whether one of them is a root.
func (n *nativeWorkflowRunner) nudgeUnpausedExecutions(
	ctx context.Context,
) (bool, error) {
	items, err := n.sessionExecutions(ctx, n.dispatch.runtime.sessionID)
	if err != nil {
		return false, ctxerrors.Wrap(err, "read admitted workflow handoff")
	}

	hasAdmittedRoot := false

	for _, execution := range items {
		if execution.State == models.ExecutionStatePaused {
			continue
		}

		if execution.Kind == models.ExecutionKindRoot {
			hasAdmittedRoot = true
		}

		// One execution that cannot be signalled is retried by the next
		// handoff. It must not fail the finished turn or the worker start.
		if err := n.nudgeExecution(ctx, execution); err != nil {
			ctxscope.GetLogger(ctx).Warn("admitted execution not signalled",
				"reason", "handoff_signal_failed",
				"execution_id", execution.ID.String(), "err", err)
		}
	}

	return hasAdmittedRoot, nil
}

func isRecheckedTurnState(state models.TurnState) bool {
	return state == models.TurnStateCompleted ||
		state == models.TurnStateFailed
}

func (n *nativeWorkflowRunner) nudgeExecution(
	ctx context.Context,
	execution *models.Execution,
) error {
	instance := nativeWorkflowInstance(execution.SessionID, execution.ID)
	instanceID := instance.InstanceID

	state, err := n.api.GetWorkflowInstanceState(ctx, instance)
	if errors.Is(err, backend.ErrInstanceNotFound) {
		if execution.WorkflowExecutionID == "" {
			return nil
		}

		waiting, err := n.waitingForRootBinding(ctx, execution)
		if err != nil {
			return ctxerrors.Wrap(err, "check root submission handoff")
		}

		if waiting {
			ctxscope.GetLogger(ctx).Debug("root submission binding pending",
				"execution_id", execution.ID, "reason", "caller_is_binding")

			return nil
		}

		if err := n.submitRetainedExecution(ctx, execution); err != nil {
			return ctxerrors.Wrap(err, "recover missing SDK submission")
		}

		return nil
	}

	if err != nil {
		return ctxerrors.Wrap(err, "read admitted SDK workflow")
	}

	if state == core.WorkflowInstanceStateFinished {
		return nil
	}

	if err := n.api.SignalWorkflow(ctx, instanceID, workflowResumeSignal,
		struct{}{}); err != nil {
		return ctxerrors.Wrap(err, "signal admitted SDK workflow")
	}

	ctxscope.GetLogger(ctx).Info("admitted workflow signaled",
		"execution_id", execution.ID, "session_id", execution.SessionID)

	return nil
}

func (n *nativeWorkflowRunner) waitingForRootBinding(
	ctx context.Context,
	execution *models.Execution,
) (bool, error) {
	if execution.Kind != models.ExecutionKindRoot ||
		!n.dispatch.runtime.store.IsActive(execution.SessionID) {
		return false, nil
	}

	callbacks := n.dispatch.root
	callbacks.mutex.Lock()
	slot := callbacks.slots[execution.ID]
	callbacks.mutex.Unlock()

	if slot == nil {
		return true, nil
	}

	release, err := slot.gate.acquire(ctx, false)
	if err != nil {
		return false, ctxerrors.Wrap(err, "inspect pending root binding")
	}
	defer release()

	return slot.current == nil, nil
}
