package session

import (
	"testing"

	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A root turn that an execution's finish activity ends deletes its streamed
// frames like any other ended turn, the ones it checkpointed while it ran and
// the ones in its final write, and keeps the rows that are not frames.
func TestExecutionFinishDeletesRootTurnStreamedFrames(t *testing.T) {
	t.Parallel()
	fixture := newExecutionFixture(t)
	lease := inboxTestLease(t, fixture)
	holder, err := fixture.store.GetExecutionTurnLease(t.Context(),
		fixture.sessionID, fixture.root.ID)
	require.NoError(t, err)
	claim, err := fixture.store.BeginExecutionActivity(t.Context(),
		fixture.sessionID, fixture.root.ID, holder.OwnerGenerationID,
		finishActivityTestInput())
	require.NoError(t, err)

	require.NoError(t, fixture.store.AppendCheckpoint(t.Context(), lease,
		nil, streamTestBlock(3)))

	input := finishActivityTestResult()
	input.Finish.RootHolder = &ExecutionFinishHolder{LeaseID: lease.ID}
	input.Finish.Turn = &FinalizeTurnInput{
		State: models.TurnStateCompleted,
		Events: append(streamTestBlock(2),
			streamTestEvent(streamTestKeptType)),
	}

	_, err = fixture.store.CompleteExecutionActivity(t.Context(),
		fixture.sessionID, claim.Lease, input)
	require.NoError(t, err)

	streamed, kept := streamTestCount(t.Context(), t, fixture.store,
		lease.TurnID)
	assert.Zero(t, streamed, "the ended root turn left streamed frames")
	assert.Equal(t, 1, kept)
}

// A finish that fails rolls back, so the turn keeps running and keeps the
// frames a reconnecting client replays.
func TestExecutionFinishFailureKeepsRootTurnStreamedFrames(t *testing.T) {
	t.Parallel()
	fixture := newExecutionFixture(t)
	lease := inboxTestLease(t, fixture)
	holder, err := fixture.store.GetExecutionTurnLease(t.Context(),
		fixture.sessionID, fixture.root.ID)
	require.NoError(t, err)
	claim, err := fixture.store.BeginExecutionActivity(t.Context(),
		fixture.sessionID, fixture.root.ID, holder.OwnerGenerationID,
		finishActivityTestInput())
	require.NoError(t, err)

	require.NoError(t, fixture.store.AppendCheckpoint(t.Context(), lease,
		nil, streamTestBlock(3)))

	input := finishActivityTestResult()
	input.Finish.RootHolder = &ExecutionFinishHolder{LeaseID: lease.ID}
	input.Finish.Turn = &FinalizeTurnInput{
		State:  models.TurnStateCompleted,
		Events: []EventInput{{PayloadJSON: "invalid JSON"}},
	}

	_, err = fixture.store.CompleteExecutionActivity(t.Context(),
		fixture.sessionID, claim.Lease, input)
	require.ErrorIs(t, err, commerr.ErrValidationFailed)

	streamed, _ := streamTestCount(t.Context(), t, fixture.store,
		lease.TurnID)
	assert.Equal(t, 5, streamed, "a running turn keeps its frames")
}
