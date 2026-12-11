package control_test

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/peen/internal/pkg/agent"
	"github.com/psyb0t/peen/internal/pkg/control"
	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/psyb0t/peen/internal/pkg/session"
	"github.com/psyb0t/peen/internal/pkg/worker/protocol"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	// slowObserverRows is more feed pages than a subscriber's buffer holds,
	// so an observer that stalls on the first one is disconnected.
	slowObserverRows = 14
	// slowObserverBuffered is how many events the observer has seen once it
	// has read everything the first subscription buffered.
	slowObserverBuffered = 9
)

func waitPublishedRequestRows(
	t *testing.T,
	published *publishedEvents,
	requestID uuid.UUID,
	rows int,
) {
	t.Helper()

	require.Eventually(t, func() bool {
		count := 0

		for _, item := range published.snapshot() {
			if item.RequestID == requestID &&
				item.EventType == routedEventType {
				count++
			}
		}

		return count >= rows
	}, feedPumpWait, time.Millisecond)
}

// A caller whose observer stalls while the turn commits more pages than the
// feed subscription buffers is caught up from the durable feed. Its turn is
// neither failed nor cancelled.
func TestConversationCatchesUpAnObserverThatFellBehind(t *testing.T) {
	fixture := newRoutingFixture(t)

	var seen atomic.Int64

	committed := make(chan struct{})

	fixture.launcher.onTurn = func(
		ctx context.Context, w *routedWorker, request protocol.RunTurn,
	) (any, error) {
		lease, err := acquireConversationTurn(ctx, w, request)
		if err != nil {
			return nil, err
		}
		//nolint:contextcheck // Lease release carries no context.
		defer w.connection.Store().ReleaseTurn(lease)

		for row := 1; row <= slowObserverRows; row++ {
			err := w.connection.Store().AppendCheckpoint(ctx, lease, nil,
				[]session.EventInput{{
					ID:          uuid.New(),
					RequestID:   request.RequestID,
					EventType:   routedEventType,
					PayloadJSON: `{"text":"delta"}`,
				}})
			if err != nil {
				return nil, ctxerrors.Wrap(err, "append fixture row")
			}

			// One row per page: wait until the pump has delivered it.
			waitPublishedRequestRows(t, fixture.published, request.RequestID,
				row)
		}

		close(committed)

		// Hold the answer until the observer has read what the first
		// subscription buffered, so the closed feed is seen before it.
		require.Eventually(t, func() bool {
			return seen.Load() >= slowObserverBuffered
		}, feedPumpWait, time.Millisecond)

		err = w.connection.Store().FinalizeTurn(ctx, lease,
			session.FinalizeTurnInput{
				State: models.TurnStateCompleted,
				Events: []session.EventInput{{
					RequestID:   request.RequestID,
					EventType:   agent.EventTypeTurnCompleted,
					PayloadJSON: `{"model":"provider/model","text":"answer"}`,
				}},
			})
		if err != nil {
			return nil, ctxerrors.Wrap(err, "finish fixture turn")
		}

		return protocol.TurnResult{Text: routedAnswer}, nil
	}

	conversation, err := control.NewConversation(fixture.registry,
		fixture.router, fixture.feed)
	require.NoError(t, err)

	var observed []session.FeedItem

	result, err := conversation.Run(t.Context(), control.ConversationRequest{
		SessionID: fixture.sessionID,
		Message:   agent.MessageRequest{Message: routedMessage},
		OnEvent: func(item session.FeedItem) error {
			if len(observed) == 0 {
				<-committed
			}

			observed = append(observed, item)
			seen.Store(int64(len(observed)))

			return nil
		},
	})
	require.NoError(t, err)
	assert.EqualValues(t, models.TurnStateCompleted, result.State)

	deltas := 0

	for index, item := range observed {
		if index > 0 {
			assert.Greater(t, item.Sequence, observed[index-1].Sequence)
		}

		if strings.HasPrefix(item.EventType, "message.") {
			deltas++
		}
	}

	assert.Equal(t, slowObserverRows, deltas)
}
