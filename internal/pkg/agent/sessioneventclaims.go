package agent

import (
	"context"
	"sync"

	"github.com/google/uuid"
	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/peen/internal/pkg/events"
)

// peekPendingEvents reads the notices a session has pending without consuming
// them. The turn that reads them delivers them with the message that carries
// them, see noticeClaims.
func (r *Runtime) peekPendingEvents(
	ctx context.Context,
	sessionID uuid.UUID,
) (events.Batch, error) {
	notices, err := r.pendingSessionNotices(ctx, sessionID)
	if err != nil {
		return events.Batch{}, ctxerrors.Wrap(err, "peek session notices")
	}

	return events.Batch{Notices: notices}, nil
}

// noticeClaims tracks the pending session notices a turn has read for
// delivery but not yet stored. A notice stays pending in the store until the
// checkpoint that stores its message delivers it, so a failure before that
// leaves it for the next turn. Until then the claim keeps another call of the
// same round from reading it again.
type noticeClaims struct {
	mutex     sync.Mutex
	held      map[uuid.UUID]struct{}
	byContent map[string][]uuid.UUID
}

// claim returns the notices of batch no call has claimed, and claims them.
// content is the message that will carry them, or empty when none will.
// render builds that message from the unclaimed notices.
func (c *noticeClaims) claim(
	batch events.Batch,
	render func(events.Batch) string,
) (events.Batch, string) {
	if c == nil {
		c = &noticeClaims{}
	}

	c.mutex.Lock()
	defer c.mutex.Unlock()

	fresh := events.Batch{Dropped: batch.Dropped}

	for _, notice := range batch.Notices {
		if _, claimed := c.held[notice.ID]; !claimed {
			fresh.Notices = append(fresh.Notices, notice)
		}
	}

	if len(fresh.Notices) == 0 {
		return fresh, ""
	}

	if c.held == nil {
		c.held = map[uuid.UUID]struct{}{}
		c.byContent = map[string][]uuid.UUID{}
	}

	content := render(fresh)
	ids := noticeBatchIDs(fresh)

	for _, id := range ids {
		c.held[id] = struct{}{}
	}

	if content != "" {
		c.byContent[content] = ids
	}

	return fresh, content
}

// take returns the notices claimed for the message with this content, so the
// checkpoint that stores the message can deliver them.
func (c *noticeClaims) take(content string) []uuid.UUID {
	if c == nil {
		return nil
	}

	c.mutex.Lock()
	defer c.mutex.Unlock()

	ids := c.byContent[content]
	delete(c.byContent, content)

	return ids
}

// release forgets the claims of notices a stored message delivered.
func (c *noticeClaims) release(ids []uuid.UUID) {
	if c == nil {
		return
	}

	c.mutex.Lock()
	defer c.mutex.Unlock()

	for _, id := range ids {
		delete(c.held, id)
	}
}
