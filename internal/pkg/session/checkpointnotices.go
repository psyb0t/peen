package session

import (
	"context"

	"github.com/google/uuid"
	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/peen/internal/pkg/db/repositories"
)

// consumeCheckpointNotices marks delivered the pending notices the checkpoint's
// messages name, in the transaction that stores those messages. A notice that
// is missing, owned by another session, or already consumed fails the
// checkpoint, so a message never stands for notices another reader took.
func (s *Store) consumeCheckpointNotices(
	ctx context.Context,
	tx *repositories.Query,
	lease Lease,
	messages []MessageInput,
) error {
	var ids []uuid.UUID

	for _, message := range messages {
		ids = append(ids, message.NoticeIDs...)
	}

	if len(ids) == 0 {
		return nil
	}

	notices, err := pendingOpeningNotices(ctx, tx, lease.SessionID, ids)
	if err != nil {
		return ctxerrors.Wrap(err, "select checkpoint notices")
	}

	if err := s.deliverPendingNotices(ctx, tx, lease.SessionID,
		notices); err != nil {
		return ctxerrors.Wrap(err, "consume checkpoint notices")
	}

	return nil
}
