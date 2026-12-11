package agent

import (
	"context"
	"regexp"
	"testing"

	"github.com/google/uuid"
	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/elelem/elelemtest"
	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/psyb0t/peen/internal/pkg/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// failingChildTranscriptStore refuses to write a child's transcript.
type failingChildTranscriptStore struct {
	session.Storage
}

func (failingChildTranscriptStore) AppendAgentRunMessages(
	context.Context,
	uuid.UUID,
	uuid.UUID,
	[]session.AgentRunMessageInput,
) ([]*models.AgentRunMessage, error) {
	return nil, ctxerrors.New("child transcript write failed")
}

var launchRunIDPattern = regexp.MustCompile(
	`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`,
)

// A launch that fails after the run was registered ends that run, and its
// completion notice names the run. The failed launch result names it too, so
// the launcher can tell which run the notice belongs to.
func TestLaunchAgentFailureNamesTheRunItEnded(t *testing.T) {
	// The child never runs, so the root does not wait for it.
	driver := elelemtest.NewScriptedDriver(
		elelemtest.ToolCall(
			launchAgentCallID,
			toolNameLaunchAgent,
			launchAgentArguments(t, launchAgentInput{
				Task: "say hi", Agent: launchAgentChildName,
			}),
		),
		elelemtest.Text("done"),
	)
	fixture := newLaunchAgentFixture(t, driver, launchAgentFixtureOptions{
		AgentFiles: map[string]string{
			launchAgentChildName: launchAgentChildAgentFile,
		},
		Customize: func(options *RuntimeOptions) {
			options.Store = failingChildTranscriptStore{options.Store}
		},
	})

	events := make([]Event, 0)
	_, err := fixture.runtime.Run(context.Background(), TurnRequest{
		Message:   "launch the child",
		Workspace: fixture.workspace,
		OnEvent:   collectEvents(&events),
	})
	require.NoError(t, err)

	var launchResult string

	for _, event := range events {
		if event.Type == EventTypeToolResult {
			launchResult = string(event.Payload)

			break
		}
	}

	require.NotEmpty(t, launchResult)
	assert.Contains(t, launchResult, "child transcript write failed")
	assert.Regexp(t, launchRunIDPattern, launchResult)
}
