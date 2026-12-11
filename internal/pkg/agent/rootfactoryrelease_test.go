package agent

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/peen/internal/pkg/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// claimThenFailStore reads the execution inbox with an error once a restored
// turn has claimed its lease.
type claimThenFailStore struct {
	*session.Store

	claimed atomic.Bool
}

func (s *claimThenFailStore) RestoreExecutionTurn(
	ctx context.Context,
	sessionID, executionID uuid.UUID,
	input session.RestoreExecutionTurnInput,
) (session.Lease, error) {
	lease, err := s.Store.RestoreExecutionTurn(
		ctx, sessionID, executionID, input,
	)
	if err == nil {
		s.claimed.Store(true)
	}

	return lease, err
}

func (s *claimThenFailStore) ListExecutionMessages(
	ctx context.Context,
	sessionID, executionID uuid.UUID,
	options session.ListExecutionInboxOptions,
) (*session.ExecutionInboxPage, error) {
	if s.claimed.Load() {
		return nil, ctxerrors.Wrap(commerr.ErrFetchFailed, "read inbox")
	}

	page, err := s.Store.ListExecutionMessages(
		ctx, sessionID, executionID, options,
	)
	if err != nil {
		return nil, ctxerrors.Wrap(err, "list execution messages")
	}

	return page, nil
}

// A restoration that fails after it claimed the turn lease gives the lease
// back, so the session does not stay busy with no scope behind it.
func TestRootFactoryReleasesTheClaimedLeaseWhenTheInboxCannotBind(
	t *testing.T,
) {
	t.Parallel()

	fixture, original, input := rootFactoryFixture(t)
	fixture.base.store.ReleaseTurn(original.lease)

	fixture.base.runtime.store = &claimThenFailStore{
		Store: fixture.base.store,
	}

	_, _, err := fixture.base.runtime.restoreRootWorkflowTurn(
		t.Context(),
		input,
		session.RestoreExecutionTurnInput{OwnerGenerationID: uuid.New()},
		nil,
	)
	require.ErrorIs(t, err, commerr.ErrFetchFailed)

	other, err := fixture.base.store.AcquireTurn(
		t.Context(),
		input.SessionID,
		session.StartTurnInput{
			RequestID: uuid.New(), Workspace: fixture.base.workspace,
		},
	)
	require.NoError(t, err, "the failed restoration must not hold the session")
	assert.NotEqual(t, original.lease.ID, other.ID)

	t.Cleanup(func() { fixture.base.store.ReleaseTurn(other) })
}
