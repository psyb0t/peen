package session

import (
	"context"

	"github.com/google/uuid"
	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/psyb0t/peen/internal/pkg/db/repositories"
)

// ListDeferredExecutionMessages reads pending input from roots that completed
// or failed.
// Reading never claims input, resumes a source or starts a turn.
func (s *Store) ListDeferredExecutionMessages(
	ctx context.Context,
	sessionID uuid.UUID,
	options ListEventsOptions,
) (*ExecutionInboxPage, error) {
	page, err := normalizeReadPage(options.Limit, options.Offset)
	if err != nil {
		return nil, ctxerrors.Wrap(err, "normalize deferred inbox page")
	}

	if _, err := s.findSession(ctx, sessionID); err != nil {
		return nil, ctxerrors.Wrap(err, "find deferred inbox session")
	}

	items, hasMore, err := listReadPage(page,
		func(offset, limit int) ([]*models.ExecutionInboxMessage, error) {
			return s.query.ExecutionInboxMessage.WithContext(ctx).Deferred(
				sessionID, string(models.InboxMessageStateDeferred),
				string(models.ExecutionStateCompleted),
				string(models.ExecutionStateFailed),
				string(models.ExecutionKindRoot), limit, offset)
		}, "read deferred inbox", "probe deferred inbox page")
	if err != nil {
		return nil, ctxerrors.Wrap(err, "list deferred execution messages")
	}

	return &ExecutionInboxPage{
		Items: items, Limit: page.limit, Offset: page.offset, HasMore: hasMore,
	}, nil
}

// validateDeferredSource checks that a root's deferred input may run now. The
// root must have ended: input deferred behind a root that failed runs the
// same as input behind one that completed, because neither root runs it
// itself. A completed root's completion seal is checked too.
func validateDeferredSource(
	ctx context.Context,
	query *repositories.Query,
	source *models.Execution,
) error {
	if source.Kind != models.ExecutionKindRoot ||
		(source.State != models.ExecutionStateCompleted &&
			source.State != models.ExecutionStateFailed) {
		return ctxerrors.Wrap(commerr.ErrConflict,
			"deferred input source has not ended")
	}

	if source.State != models.ExecutionStateCompleted {
		return nil
	}

	if _, err := completedHookInboxWatermark(ctx, query, source); err != nil {
		return ctxerrors.Wrap(err, "validate deferred source completion")
	}

	return nil
}
