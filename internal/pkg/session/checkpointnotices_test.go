package session

import (
	"testing"

	"github.com/google/uuid"
	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func checkpointNoticeState(
	t *testing.T,
	store *Store,
	sessionID, noticeID uuid.UUID,
) models.NoticeState {
	t.Helper()

	page, err := store.ListSessionNotices(t.Context(), sessionID,
		ListSessionNoticesOptions{ID: &noticeID})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)

	return page.Items[0].State
}

// A message that names notices consumes them in the checkpoint that stores
// it, so the notices are delivered exactly when their message is durable.
func TestCheckpointConsumesTheNoticesItsMessageNames(t *testing.T) {
	t.Parallel()

	store, sessionID, noticeID := openingNoticeFixture(t)

	lease, err := store.AcquireTurn(t.Context(), sessionID,
		StartTurnInput{RequestID: uuid.New(), Workspace: testWorkspace})
	require.NoError(t, err)
	t.Cleanup(func() { store.ReleaseTurn(lease) })

	require.Equal(t, models.NoticeStatePending,
		checkpointNoticeState(t, store, sessionID, noticeID))

	require.NoError(t, store.AppendCheckpoint(t.Context(), lease,
		[]MessageInput{{
			Role: models.MessageRoleUser, Content: "events",
			Injected: true, NoticeIDs: []uuid.UUID{noticeID},
		}}, nil))

	assert.Equal(t, models.NoticeStateDelivered,
		checkpointNoticeState(t, store, sessionID, noticeID))
}

// A notice that cannot be consumed fails the whole checkpoint, so no message
// is stored for notices someone else already took, and a good notice named
// beside a bad one stays pending.
func TestCheckpointStoresNothingWhenANoticeCannotBeConsumed(t *testing.T) {
	t.Parallel()

	store, sessionID, noticeID := openingNoticeFixture(t)

	lease, err := store.AcquireTurn(t.Context(), sessionID,
		StartTurnInput{RequestID: uuid.New(), Workspace: testWorkspace})
	require.NoError(t, err)
	t.Cleanup(func() { store.ReleaseTurn(lease) })

	before, err := store.ListMessages(t.Context(), sessionID,
		ListMessagesOptions{})
	require.NoError(t, err)

	err = store.AppendCheckpoint(t.Context(), lease,
		[]MessageInput{{
			Role: models.MessageRoleUser, Content: "events", Injected: true,
			NoticeIDs: []uuid.UUID{noticeID, uuid.New()},
		}}, nil)
	require.Error(t, err)

	after, err := store.ListMessages(t.Context(), sessionID,
		ListMessagesOptions{})
	require.NoError(t, err)
	assert.Len(t, after.Items, len(before.Items))
	assert.Equal(t, models.NoticeStatePending,
		checkpointNoticeState(t, store, sessionID, noticeID))

	_, err = store.DrainSessionNotices(t.Context(), sessionID)
	require.NoError(t, err)

	err = store.AppendCheckpoint(t.Context(), lease,
		[]MessageInput{{
			Role: models.MessageRoleUser, Content: "again", Injected: true,
			NoticeIDs: []uuid.UUID{noticeID},
		}}, nil)
	require.ErrorIs(t, err, commerr.ErrConflict)
}
