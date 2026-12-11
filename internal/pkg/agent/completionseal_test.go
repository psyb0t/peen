package agent

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/elelem/elelemtest"
	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/psyb0t/peen/internal/pkg/harness"
	"github.com/psyb0t/peen/internal/pkg/hooks"
	"github.com/psyb0t/peen/internal/pkg/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	sealTestFirstAnswer  = "first answer"
	sealTestSecondAnswer = "second answer"
	sealTestLateMessage  = "late message"
)

// rootExecutionEvents returns the event types of the session's first root
// execution.
func rootExecutionEvents(
	t *testing.T,
	base runtimeFixture,
	sessionID uuid.UUID,
) []string {
	t.Helper()

	page, err := base.store.SearchExecutions(t.Context(), sessionID,
		session.SearchExecutionsOptions{})
	require.NoError(t, err)
	require.NotEmpty(t, page.Items)

	root := page.Items[len(page.Items)-1]
	events, err := base.store.ListExecutionEvents(t.Context(), sessionID,
		root.ID, session.ListEventsOptions{})
	require.NoError(t, err)

	types := make([]string, 0, len(events.Items))
	for _, event := range events.Items {
		types = append(types, event.EventType)
	}

	return types
}

func TestCompletedRootRecordsTheCompletionSeal(t *testing.T) {
	t.Parallel()

	base := newNativeRunnerFixture(t,
		elelemtest.NewScriptedDriver(elelemtest.Text(sealTestFirstAnswer)))

	result, err := base.runtime.Run(t.Context(), TurnRequest{
		RequestID: uuid.New(), Message: "finish sealed work",
	})
	require.NoError(t, err)
	assert.Equal(t, sealTestFirstAnswer, result.Text)
	assert.Contains(t, rootExecutionEvents(t, base, result.SessionID),
		string(session.ExecutionEventTypeCompletionSealed))
}

func TestMessageDuringTurnStopRunsAsTheNextTurn(t *testing.T) {
	t.Parallel()

	base := newNativeRunnerFixture(t, elelemtest.NewScriptedDriver(
		elelemtest.Text(sealTestFirstAnswer),
		elelemtest.Text(sealTestSecondAnswer),
	))

	var sent atomic.Bool

	late := make(chan error, 1)
	base.runtime.hookCallback = func(
		ctx context.Context,
		input hooks.Invocation,
	) (hooks.Outcome, error) {
		if input.Event != harness.HookEventTurnStop || sent.Swap(true) {
			return hooks.Outcome{}, nil
		}

		// The completion is sealed before turnStop runs, so this message
		// belongs to the next turn, not to the one that is finishing.
		queued, err := base.runtime.Run(context.WithoutCancel(ctx),
			TurnRequest{RequestID: uuid.New(), Message: sealTestLateMessage})
		if err == nil && !queued.Queued {
			err = ctxerrors.Wrap(commerr.ErrInvalidState,
				"late message was not queued")
		}

		late <- err

		return hooks.Outcome{}, nil
	}

	result, err := base.runtime.Run(t.Context(), TurnRequest{
		RequestID: uuid.New(), Message: "finish before the late message",
	})
	require.NoError(t, err)
	require.NoError(t, <-late)
	assert.Equal(t, sealTestFirstAnswer, result.Text,
		"the finishing turn does not take the late message")

	require.Eventually(t, func() bool {
		messages, listErr := base.store.ListMessages(t.Context(),
			result.SessionID,
			session.ListMessagesOptions{Order: session.PageOrderAscending})

		return listErr == nil &&
			containsContent(messages, sealTestLateMessage) &&
			containsContent(messages, sealTestSecondAnswer)
	}, wakeTestTimeout, wakeTestPoll,
		"the late message ran as its own turn")

	turns, err := base.store.ListTurns(t.Context(), result.SessionID,
		session.ListTurnsOptions{})
	require.NoError(t, err)
	assert.Len(t, turns.Items, 2)
}

func TestMessageDuringRefusingTurnStopStillRunsNext(t *testing.T) {
	t.Parallel()

	base := newNativeRunnerFixture(t, elelemtest.NewScriptedDriver(
		elelemtest.Text(sealTestFirstAnswer),
		elelemtest.Text(sealTestSecondAnswer),
	))

	var sent atomic.Bool

	late := make(chan error, 1)
	base.runtime.hookCallback = func(
		ctx context.Context,
		input hooks.Invocation,
	) (hooks.Outcome, error) {
		if input.Event != harness.HookEventTurnStop {
			return hooks.Outcome{}, nil
		}

		if !sent.Swap(true) {
			_, err := base.runtime.Run(context.WithoutCancel(ctx),
				TurnRequest{RequestID: uuid.New(), Message: sealTestLateMessage})
			late <- err
		}

		// Every turnStop call refuses, after the message was deferred behind
		// the finishing turn, so the message must still run.
		return hooks.Outcome{}, &hooks.DenialError{Reason: "example refusal"}
	}

	sessionID := base.runtime.SessionID()

	result, err := base.runtime.Run(t.Context(), TurnRequest{
		RequestID: uuid.New(), Message: "finish, then fail in turnStop",
	})
	if err == nil {
		sessionID = result.SessionID
	}

	require.NoError(t, <-late)

	require.Eventually(t, func() bool {
		messages, listErr := base.store.ListMessages(t.Context(), sessionID,
			session.ListMessagesOptions{Order: session.PageOrderAscending})

		return listErr == nil &&
			containsContent(messages, sealTestLateMessage) &&
			containsContent(messages, sealTestSecondAnswer)
	}, wakeTestTimeout, wakeTestPoll,
		"the late message ran after the denied turn")

	turns, err := base.store.ListTurns(t.Context(), sessionID,
		session.ListTurnsOptions{})
	require.NoError(t, err)
	require.Len(t, turns.Items, 2)

	// Turns are listed newest first. A terminal hook step that fails is
	// settled as a failed hook and leaves the turn's result as it was.
	assert.Equal(t, models.TurnStateCompleted, turns.Items[1].State)
}
