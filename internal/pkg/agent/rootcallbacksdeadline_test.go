package agent

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/psyb0t/elelem/elelemtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Rebuilding a root scope replaces the old one. The old scope's turn deadline
// timer must stop with it, or each rebuild leaves one armed timer behind.
func TestRootCallbacksRebuildStopsTheReplacedScopeDeadline(t *testing.T) {
	t.Parallel()

	fixture, _ := newRootModelWorkflowFixture(
		t, elelemtest.NewScriptedDriver(),
	)

	var conversation workflowConversation
	require.NoError(t, json.Unmarshal(fixture.input.Context, &conversation))
	require.NotNil(t, conversation.Root)

	conversation.Root.Deadline = time.Now().UTC().Add(time.Hour)

	encoded, err := json.Marshal(conversation)
	require.NoError(t, err)

	fixture.input.Context = encoded

	// Only a runtime with a native runner arms a restored turn's deadline.
	fixture.engine.options.Lifecycle = t.Context()
	fixture.base.runtime.workflowMutex.Lock()
	fixture.base.runtime.workflowRunner = &nativeWorkflowRunner{
		engine: fixture.engine,
	}
	fixture.base.runtime.workflowMutex.Unlock()

	callbacks := newRootWorkflowCallbacks(
		fixture.base.runtime, fixture.engine.options.GenerationID, nil,
	)
	callbacks.bind(&fixture.engine.options)

	before, err := callbacks.resolve(t.Context(), fixture.input)
	require.NoError(t, err)
	require.NotNil(t, before.prepared.deadline, "the turn must arm a deadline")

	t.Cleanup(func() {
		fixture.base.runtime.closeActiveUserMessageQueue(before.prepared)
	})

	_, err = fixture.base.store.PauseExecution(
		t.Context(), fixture.input.SessionID, fixture.input.ExecutionID,
		"rebuild the scope",
	)
	require.NoError(t, err)

	_, err = fixture.base.store.ResumeExecution(
		t.Context(), fixture.input.SessionID, fixture.input.ExecutionID,
	)
	require.NoError(t, err)

	after, err := callbacks.resolve(t.Context(), fixture.input)
	require.NoError(t, err)
	require.NotSame(t, before, after)

	t.Cleanup(func() {
		fixture.base.runtime.closeActiveUserMessageQueue(after.prepared)
	})

	assert.False(
		t,
		before.prepared.deadline.timer.Stop(),
		"the replaced scope's deadline timer must already be stopped",
	)
}
