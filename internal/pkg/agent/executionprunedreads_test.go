package agent

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/psyb0t/elelem/elelemtest"
	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/psyb0t/peen/internal/pkg/db/repositories"
	"github.com/psyb0t/peen/internal/pkg/retention"
	"github.com/psyb0t/peen/internal/pkg/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Retention deletes a finished execution's activities and events and keeps
// its row. The retained-work tools must still answer for it.
func TestExecutionToolsReadAnExecutionRetentionPruned(t *testing.T) {
	t.Parallel()
	fixture := newExecutionLoopFixture(t, elelemtest.NewScriptedDriver(), false)
	store := fixture.base.store
	sessionID, executionID := fixture.input.SessionID, fixture.input.ExecutionID

	claim, err := store.BeginExecutionActivity(t.Context(), sessionID, executionID, uuid.New(),
		session.ScheduleActivityInput{
			StepID: "prunedStep", Name: "toolStep", Kind: models.ActivityKindTool,
			ReplayPolicy: models.ActivityReplayPolicyRetry, Input: json.RawMessage(`{"step":"input"}`),
		})
	require.NoError(t, err)
	_, err = store.CompleteExecutionActivity(t.Context(), sessionID, claim.Lease, session.CompleteActivityInput{
		Output: json.RawMessage(`{"step":"output"}`), Context: json.RawMessage(`{"step":"context"}`),
	})
	require.NoError(t, err)

	repository := repositories.Use(fixture.base.handle.GormDB).Execution
	_, err = repository.WithContext(t.Context()).Where(repository.ID.Eq(executionID)).UpdateSimple(
		repository.State.Value(string(models.ExecutionStateCompleted)),
		repository.UpdatedAt.Value(time.Now().UTC().Add(-time.Hour)),
	)
	require.NoError(t, err)
	saved, err := store.GetExecution(t.Context(), sessionID, executionID)
	require.NoError(t, err)

	result, err := retention.PruneExecutions(t.Context(),
		retention.ExecutionDeps{Database: fixture.base.handle.GormDB}, time.Now().UTC(), 10)
	require.NoError(t, err)
	require.Equal(t, 1, result.Pruned)
	assert.Positive(t, result.ActivitiesDeleted)
	assert.Positive(t, result.EventsDeleted)

	read := retainedExecutionTool(t, fixture, "readExecution")
	search := retainedExecutionTool(t, fixture, "searchExecutions")

	for _, part := range []string{"", "execution", "context", "activities", "events", "inbox"} {
		answer := callRetainedExecutionTool(t, read, map[string]any{"executionId": executionID, "part": part})
		require.False(t, answer.IsError, "part %q: %s", part, answer.Content)

		var output executionReadOutput
		require.NoError(t, json.Unmarshal([]byte(answer.Content), &output))

		switch part {
		case "", "execution":
			require.NotNil(t, output.Execution)
			assert.Equal(t, models.ExecutionStateCompleted, output.Execution.State)
		case "context":
			require.NotNil(t, output.Context)
			assert.JSONEq(t, saved.ContextJSON, output.Context.Content)
		case "activities":
			require.NotNil(t, output.Activities)
			assert.Empty(t, output.Activities.Items)
			assert.False(t, output.Activities.HasMore)
		case "events":
			require.NotNil(t, output.Events)
			assert.Empty(t, output.Events.Items)
			assert.False(t, output.Events.HasMore)
		}
	}

	answer := callRetainedExecutionTool(t, search, map[string]any{"id": executionID})
	require.False(t, answer.IsError, "%s", answer.Content)

	var page session.ExecutionPage
	require.NoError(t, json.Unmarshal([]byte(answer.Content), &page))
	require.Len(t, page.Items, 1)
	assert.Equal(t, models.ExecutionStateCompleted, page.Items[0].State)

	// A step the pruning deleted reads as an error result the model can
	// act on, not a failed tool call.
	answer = callRetainedExecutionTool(t, read, map[string]any{
		"executionId": executionID, "activityId": claim.Activity.ID, "part": "input",
	})
	assert.True(t, answer.IsError)
	assert.Contains(t, answer.Content, "not found")
}
