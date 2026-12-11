package agent

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/psyb0t/elelem/elelemtest"
	"github.com/psyb0t/peen/internal/pkg/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A caller that leaves the request ID unset gets one generated ID, and the
// pre-user-message hook sees the same ID the stored turn carries.
func TestPreUserMessageHookSeesTheGeneratedRequestID(t *testing.T) {
	t.Parallel()

	fixture := newRuntimeFixture(t, elelemtest.NewScriptedDriver(
		elelemtest.Text("done"),
	))

	captured := filepath.Join(t.TempDir(), "pre-user-message.json")

	writeChildHarnessHooks(t, fixture, `version: 1
preUserMessage:
  - name: capture-pre-user-message
    actions:
      - type: command
        command: `+writeCaptureScript(t, t.TempDir(), "pre", captured)+`
`)

	ctx := context.Background()

	result, err := fixture.runtime.Run(ctx, TurnRequest{
		Message:   "hello",
		Workspace: fixture.workspace,
	})
	require.NoError(t, err)

	invocation := readCapturedInvocation(t, captured)
	assert.NotEqual(t, uuid.Nil, invocation.RequestID)

	turns, err := fixture.store.ListTurns(
		ctx, result.SessionID, session.ListTurnsOptions{},
	)
	require.NoError(t, err)
	require.Len(t, turns.Items, 1)
	assert.Equal(t, turns.Items[0].RequestID, invocation.RequestID)
}
