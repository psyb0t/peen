package agent

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/psyb0t/elelem/elelemtest"
	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/psyb0t/peen/internal/pkg/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A first turn that failed before it started leaves a failed turn row, and
// the next turn is still the session's first, so sessionStart still runs.
func TestIsFirstTurnIgnoresATurnThatFailedBeforeItStarted(t *testing.T) {
	t.Parallel()

	fixture := newRuntimeFixture(t, elelemtest.NewScriptedDriver(
		elelemtest.Text("done"),
	))
	ctx := context.Background()

	opened, err := fixture.store.CreateOrResume(
		ctx,
		nil,
		session.OpenSessionOptions{
			RootAgent: runtimeTestAgentName,
			ModelID:   runtimeTestModelReference,
		},
	)
	require.NoError(t, err)

	sessionID := opened.Session.ID

	first, err := fixture.runtime.isFirstTurn(ctx, sessionID)
	require.NoError(t, err)
	assert.True(t, first, "a session with no turn is at its first")

	lease, err := fixture.store.AcquireTurn(
		ctx,
		sessionID,
		session.StartTurnInput{
			RequestID: uuid.New(), Workspace: fixture.workspace,
		},
	)
	require.NoError(t, err)

	first, err = fixture.runtime.isFirstTurn(ctx, sessionID)
	require.NoError(t, err)
	assert.False(t, first, "a running turn is a turn")

	require.NoError(t, fixture.store.FinalizeTurn(
		ctx,
		lease,
		session.FinalizeTurnInput{
			State:                 models.TurnStateFailed,
			FailureClassification: "internal",
		},
	))

	first, err = fixture.runtime.isFirstTurn(ctx, sessionID)
	require.NoError(t, err)
	assert.True(t, first, "a turn that failed before it started does not count")
}

func TestIsFirstTurnIsFalseOnceATurnHasStarted(t *testing.T) {
	t.Parallel()

	fixture := newRuntimeFixture(t, elelemtest.NewScriptedDriver(
		elelemtest.Text("done"),
	))
	ctx := context.Background()

	result, err := fixture.runtime.Run(ctx, TurnRequest{
		Message:   "start the session",
		Workspace: fixture.workspace,
	})
	require.NoError(t, err)

	first, err := fixture.runtime.isFirstTurn(ctx, result.SessionID)
	require.NoError(t, err)
	assert.False(t, first)
}
