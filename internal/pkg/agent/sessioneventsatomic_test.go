package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/elelem/elelemtest"
	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/psyb0t/peen/internal/pkg/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// failInjectedEventsStore refuses the checkpoint that stores the message
// carrying delivered session events.
type failInjectedEventsStore struct {
	*session.Store
}

func (s *failInjectedEventsStore) AppendCheckpoint(
	ctx context.Context,
	lease session.Lease,
	messages []session.MessageInput,
	events []session.EventInput,
) error {
	if carriesInjectedEvents(messages) {
		return ctxerrors.Wrap(commerr.ErrFetchFailed, "checkpoint refused")
	}

	return s.Store.AppendCheckpoint(ctx, lease, messages, events)
}

// FinalizeTurn refuses the same message, because a failed turn writes the
// messages it still holds when it ends.
func (s *failInjectedEventsStore) FinalizeTurn(
	ctx context.Context,
	lease session.Lease,
	input session.FinalizeTurnInput,
) error {
	if carriesInjectedEvents(input.Messages) {
		return ctxerrors.Wrap(commerr.ErrFetchFailed, "finalize refused")
	}

	return s.Store.FinalizeTurn(ctx, lease, input)
}

func carriesInjectedEvents(messages []session.MessageInput) bool {
	for _, message := range messages {
		if message.Injected &&
			strings.Contains(message.Content, sessionEventsOpenTag) {
			return true
		}
	}

	return false
}

func sessionNoticeStates(
	t *testing.T,
	store *session.Store,
	sessionID uuid.UUID,
) map[uuid.UUID]models.NoticeState {
	t.Helper()

	page, err := store.ListSessionNotices(t.Context(), sessionID,
		session.ListSessionNoticesOptions{})
	require.NoError(t, err)

	states := make(map[uuid.UUID]models.NoticeState, len(page.Items))
	for _, notice := range page.Items {
		states[notice.ID] = notice.State
	}

	return states
}

// A notice taken at a tool boundary is delivered only when the message that
// tells the model about it is stored. If that write fails, the notice is still
// pending and the next turn tells the model.
func TestMidTurnNoticeStaysPendingWhenItsMessageIsNotStored(t *testing.T) {
	t.Parallel()

	fixture := newRuntimeFixture(t, elelemtest.NewScriptedDriver(
		elelemtest.ToolCall(runtimeToolCallID, toolNameListFiles,
			`{"path":"."}`),
		elelemtest.ToolCall("call_second", toolNameListFiles,
			`{"path":"."}`),
		elelemtest.Text(runtimeToolFinalText),
	))
	fixture.runtime.store = &failInjectedEventsStore{Store: fixture.store}

	var sessionID uuid.UUID

	published := false
	noticeID := uuid.New()

	sink := func(event Event) error {
		if event.Type != EventTypeTurnStarted || published {
			return nil
		}

		started := turnStartedPayload{}
		if err := json.Unmarshal(event.Payload, &started); err != nil {
			return ctxerrors.Wrap(err, "decode turn started")
		}

		parsed, err := uuid.Parse(started.SessionID)
		if err != nil {
			return ctxerrors.Wrap(err, "parse session id")
		}

		sessionID, published = parsed, true

		notice := eventTestNotice(eventTestSummary)
		notice.ID, notice.SessionID = noticeID, parsed
		_, err = fixture.runtime.PublishEvent(context.Background(), notice)

		return err
	}

	_, err := fixture.runtime.Run(context.Background(), TurnRequest{
		Message:   "do the thing",
		Workspace: fixture.workspace,
		OnEvent:   sink,
	})
	require.Error(t, err)
	require.True(t, published)

	assert.Equal(t, models.NoticeStatePending,
		sessionNoticeStates(t, fixture.store, sessionID)[noticeID],
		"a notice whose message was never stored is not delivered")
}

// Calls of one round reach the boundary together. The second must not read the
// notices the first already took, and the notices are delivered when the
// message that carries them is stored.
func TestSessionEventInjectionClaimsNoticesUntilTheirMessageIsStored(
	t *testing.T,
) {
	t.Parallel()

	fixture := newRuntimeFixture(t, elelemtest.NewScriptedDriver(
		elelemtest.Text("unused response")))
	prepared, err := fixture.runtime.prepareTurn(t.Context(), TurnRequest{
		RequestID: uuid.New(), Workspace: fixture.workspace, Message: "start",
	})
	require.NoError(t, err)
	t.Cleanup(func() { fixture.store.ReleaseTurn(prepared.lease) })

	sessionID := prepared.lease.SessionID
	notice := eventTestNotice(eventTestSummary)
	notice.SessionID = sessionID

	_, err = fixture.runtime.PublishEvent(t.Context(), notice)
	require.NoError(t, err)

	first, err := prepared.injectSessionEvents(t.Context(), nil)
	require.NoError(t, err)
	require.NotNil(t, first)
	assert.Contains(t, first.Content, notice.ID.String())

	second, err := prepared.injectSessionEvents(t.Context(), nil)
	require.NoError(t, err)
	assert.Nil(t, second, "the claimed notice is not injected twice")

	assert.Equal(t, models.NoticeStatePending,
		sessionNoticeStates(t, fixture.store, sessionID)[notice.ID],
		"taking the notice does not deliver it")

	require.NoError(t, prepared.onMessageInjection(t.Context(), *first))

	assert.Equal(t, models.NoticeStateDelivered,
		sessionNoticeStates(t, fixture.store, sessionID)[notice.ID],
		"storing the message delivers the notice")
}
