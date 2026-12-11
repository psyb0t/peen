package agent

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/elelem/elelemtest"
	"github.com/psyb0t/peen/internal/pkg/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A runtime without a workflow runner refuses a request that needs one before
// it creates a turn, so no failed turn or user message is stored for it.
func TestRunRefusesNativeWorkflowSettingsBeforeCreatingATurn(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name    string
		request func(workspace string) TurnRequest
	}{
		{
			name: "output schema",
			request: func(workspace string) TurnRequest {
				return TurnRequest{
					Message:      "answer in the schema",
					Workspace:    workspace,
					OutputSchema: json.RawMessage(testOutputSchema),
				}
			},
		},
		{
			name: "deadline",
			request: func(workspace string) TurnRequest {
				return TurnRequest{
					Message:   "finish soon",
					Workspace: workspace,
					Deadline:  time.Now().Add(time.Hour),
				}
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			fixture := newRuntimeFixture(t, elelemtest.NewScriptedDriver())
			ctx := context.Background()

			_, err := fixture.runtime.Run(ctx, tc.request(fixture.workspace))
			require.ErrorIs(t, err, commerr.ErrInvalidState)

			turns, err := fixture.store.ListTurns(
				ctx,
				fixture.runtime.SessionID(),
				session.ListTurnsOptions{},
			)
			require.NoError(t, err)
			assert.Empty(t, turns.Items)
		})
	}
}
