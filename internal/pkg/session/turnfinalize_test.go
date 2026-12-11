package session

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A finalize whose transaction fails releases the lease all the same, so the
// turn row must not stay running: nothing would ever end it, and the session
// would report a running turn no process owns.
func TestFinalizeTurnFailureStillEndsTheTurn(t *testing.T) {
	ctx := context.Background()
	store, handle := openTestStore(t)
	t.Cleanup(func() { require.NoError(t, handle.Close()) })
	owner := newTestSession(ctx, t, store)

	requestID := uuid.New()
	lease, err := store.AcquireTurn(ctx, owner.ID, StartTurnInput{
		RequestID: requestID,
		Workspace: testWorkspace,
	})
	require.NoError(t, err)

	err = store.FinalizeTurn(ctx, lease, FinalizeTurnInput{
		State: models.TurnStateCompleted,
		Messages: []MessageInput{{
			Role:    models.MessageRole("not-a-role"),
			Content: "tail",
		}},
	})
	require.ErrorIs(t, err, commerr.ErrValidationFailed)

	turn, err := store.GetTurnByRequest(ctx, owner.ID, requestID)
	require.NoError(t, err)
	assert.NotEqual(t, models.TurnStateRunning, turn.State)
	assert.Equal(t, models.TurnStateFailed, turn.State)
	assert.False(t, store.IsActive(owner.ID))

	next, err := store.AcquireTurn(ctx, owner.ID, StartTurnInput{
		RequestID: uuid.New(),
		Workspace: testWorkspace,
	})
	require.NoError(t, err)
	store.ReleaseTurn(next)
}
