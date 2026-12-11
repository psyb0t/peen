package agent

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/psyb0t/elelem/elelemtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Notices pending when a turn starts reach a live client once, not once at
// the emit and again when the turn replays its opening events.
func TestRuntimePublishesPendingNoticesOnceAtTurnStart(t *testing.T) {
	t.Parallel()

	fixture := newRuntimeFixture(t, elelemtest.NewScriptedDriver(
		elelemtest.Text("session open"),
		elelemtest.Text("carried on"),
	))

	firstResult, err := fixture.runtime.Run(context.Background(), TurnRequest{
		Message:   "start a session",
		Workspace: fixture.workspace,
	})
	require.NoError(t, err)

	notice := eventTestNotice(eventTestSummary)
	notice.SessionID = firstResult.SessionID
	notice.Data = json.RawMessage(`{"status":500}`)

	_, err = fixture.runtime.PublishEvent(context.Background(), notice)
	require.NoError(t, err)
	require.Equal(t, 1, fixture.eventBus.Pending(firstResult.SessionID))

	sessionID := firstResult.SessionID
	live := make([]Event, 0)

	_, err = fixture.runtime.Run(context.Background(), TurnRequest{
		SessionID: &sessionID,
		Message:   "carry on",
		Workspace: fixture.workspace,
		OnEvent:   collectEvents(&live),
	})
	require.NoError(t, err)

	count := 0

	for _, eventType := range harnessEventTypes(live) {
		if eventType == EventTypeSessionEvents {
			count++
		}
	}

	assert.Equal(t, 1, count, "the live stream carries the notices once")
}
