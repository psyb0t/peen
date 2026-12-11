package agent

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/google/uuid"
	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/ctxscope"
	"github.com/psyb0t/elelem"
	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/psyb0t/peen/internal/pkg/harness"
	"github.com/psyb0t/peen/internal/pkg/session"
)

// sealRootCompletion records the root's completion boundary before turnStop
// runs. From then on a user message waits for the next turn and a late child
// report stays queued instead of forcing another round. It reports false when
// queued input requires another round. A root the store cannot seal, such as
// one with an unfinished activity, finishes without a seal, as it did before
// sealing existed.
func sealRootCompletion(
	ctx context.Context,
	prepared *preparedTurn,
	sessionID uuid.UUID,
) (bool, error) {
	if prepared.userMessages == nil {
		return true, nil
	}

	value := ctx.Value(workflowActivityLeaseContextKey{})

	lease, ok := value.(session.ActivityLease)
	if !ok {
		return false, ctxerrors.Wrap(commerr.ErrRequiredFieldNotSet,
			"terminal hook activity lease")
	}

	sealed, err := prepared.userMessages.sealCompletion(ctx, sessionID, lease)
	if err != nil {
		if errors.Is(err, commerr.ErrConflict) &&
			!errors.Is(err, session.ErrExecutionInboxPending) {
			ctxscope.GetLogger(ctx).Warn("root completion not sealed",
				"session_id", sessionID.String(),
				"reason", "completion_seal_refused", "err", err)

			return true, nil
		}

		return false, ctxerrors.Wrap(err, "seal root completion")
	}

	return sealed, nil
}

func (c *rootWorkflowCallbacks) terminalHooks(
	ctx context.Context,
	input workflowFinishInput,
) (workflowFinishInput, error) {
	if input.Result.Finish.State != models.ExecutionStateCompleted {
		return input, nil
	}

	input.Execution.Context = input.Result.Result.Context

	shared, release, err := c.acquire(ctx, input.Execution, true)
	if err != nil {
		return input, ctxerrors.Wrap(err, "acquire terminal hook callbacks")
	}
	defer release()

	if err := c.refresh(ctx, shared, input.Execution); err != nil {
		return input, ctxerrors.Wrap(err, "restore terminal hook context")
	}

	input.Result.Result = shared.prepared.withWorkflowInboxContinuation(
		input.Result.Result)
	if input.Result.Result.Continue {
		return input, nil
	}

	sealed, err := sealRootCompletion(ctx, shared.prepared,
		input.Execution.SessionID)
	if err != nil {
		return input, err
	}

	if !sealed {
		input.Result.Result.Continue = true

		return input, nil
	}

	var conversation workflowConversation
	if err := json.Unmarshal(input.Result.Result.Context,
		&conversation); err != nil {
		return input, ctxerrors.Wrap(err, "decode terminal hook response")
	}

	response := &elelem.Response{FinishReason: conversation.FinishReason}
	if err := shared.prepared.runLifecycleHook(ctx, c.runtime,
		harness.HookEventTurnStop,
		turnStopHookInput(shared.prepared, response)); err != nil {
		return input, ctxerrors.Wrap(err, "run native turn-stop hooks")
	}

	return input, nil
}
