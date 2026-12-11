package agent

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/psyb0t/peen/internal/pkg/db/repositories"
	"github.com/psyb0t/peen/internal/pkg/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The scheduler starts a held-back message as a new root turn. That turn must
// get the configured turn deadline like any other, and none when no timeout
// is configured.
func TestDeferredSchedulingArmsTheTurnDeadline(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name    string
		timeout time.Duration
	}{
		{name: "timeout configured", timeout: time.Minute},
		{name: "no timeout"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			fixture, message, dispatch := deferredRootFixture(t)
			fixture.base.runtime.turnTimeout = tc.timeout
			native := &nativeWorkflowRunner{
				api:      newWorkflowClient(fixture.storage),
				engine:   fixture.engine,
				dispatch: dispatch,
			}

			before := time.Now().UTC()
			require.NoError(t, native.restoreWorkflowControls(t.Context()))
			after := time.Now().UTC()

			row, err := fixture.base.store.GetExecutionMessageByRequest(
				t.Context(), message.SessionID, message.ExecutionID,
				message.RequestID)
			require.NoError(t, err)
			require.NotNil(t, row.ForwardedExecutionID)

			forwarded, err := fixture.base.store.GetExecution(t.Context(),
				message.SessionID, *row.ForwardedExecutionID)
			require.NoError(t, err)

			var conversation workflowConversation
			require.NoError(t, json.Unmarshal(
				[]byte(forwarded.ContextJSON), &conversation))

			if tc.timeout == 0 {
				assert.True(t, conversation.Root.Deadline.IsZero())

				return
			}

			assert.WithinRange(t, conversation.Root.Deadline,
				before.Add(tc.timeout), after.Add(tc.timeout))
		})
	}
}

// One deferred message that cannot be prepared must not stop the worker from
// starting: the handoff runs at worker start, and an error there would repeat
// on every start while the message stays deferred.
func TestDeferredSchedulingRetainsInputThatCannotBePrepared(t *testing.T) {
	t.Parallel()

	fixture, message, dispatch := deferredRootFixture(t)
	repository := repositories.Use(fixture.base.handle.GormDB).
		ExecutionInboxMessage
	_, err := repository.WithContext(t.Context()).Where(
		repository.ID.Eq(message.ID),
	).UpdateSimple(repository.PartsJSON.Value(`[{}]`))
	require.NoError(t, err)

	native := &nativeWorkflowRunner{
		api:      newWorkflowClient(fixture.storage),
		engine:   fixture.engine,
		dispatch: dispatch,
	}
	require.NoError(t, native.restoreWorkflowControls(t.Context()))

	row, err := fixture.base.store.GetExecutionMessageByRequest(t.Context(),
		message.SessionID, message.ExecutionID, message.RequestID)
	require.NoError(t, err)
	assert.Equal(t, models.InboxMessageStateDeferred, row.State)
	assert.Nil(t, row.ForwardedExecutionID)
	assert.False(t, fixture.base.store.IsActive(message.SessionID))
}

func TestDeferredSchedulingRetainsStoppedAndBusyInput(t *testing.T) {
	t.Parallel()
	testCases := []struct {
		name    string
		stopped bool
	}{
		{name: "later stop", stopped: true}, {name: "unrelated active turn"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fixture, message, dispatch := deferredRootFixture(t)
			if tc.stopped {
				_, err := fixture.base.store.Cancel(t.Context(), message.SessionID)
				require.NoError(t, err)
			} else {
				lease, err := fixture.base.store.AcquireTurn(t.Context(), message.SessionID,
					session.StartTurnInput{RequestID: uuid.New(), Workspace: fixture.base.workspace})
				require.NoError(t, err)
				t.Cleanup(func() { fixture.base.store.ReleaseTurn(lease) })
			}
			native := &nativeWorkflowRunner{api: newWorkflowClient(fixture.storage), engine: fixture.engine, dispatch: dispatch}
			require.NoError(t, native.restoreWorkflowControls(t.Context()))
			row, err := fixture.base.store.GetExecutionMessageByRequest(t.Context(), message.SessionID, message.ExecutionID, message.RequestID)
			require.NoError(t, err)
			assert.Equal(t, models.InboxMessageStateDeferred, row.State)
			assert.Nil(t, row.ForwardedExecutionID)
			stats, err := fixture.storage.GetStats(t.Context())
			require.NoError(t, err)
			assert.Zero(t, stats.ActiveWorkflowInstances)
		})
	}
}
