package agent

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/psyb0t/peen/internal/pkg/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pagedModelRunsStore records the model runs each listing returned.
type pagedModelRunsStore struct {
	session.Storage
	returned []*models.ModelRun
}

func (s *pagedModelRunsStore) ListModelRuns(
	ctx context.Context,
	sessionID uuid.UUID,
	options session.ListModelRunsOptions,
) (*session.ModelRunPage, error) {
	page, err := s.Storage.ListModelRuns(ctx, sessionID, options)
	if err != nil {
		return page, err
	}

	s.returned = append(s.returned, page.Items...)

	return page, nil
}

// Counting one child's spent rounds reads only that child's model runs, not
// every child model run of the session.
func TestChildRoundsUsedReadsOnlyTheChildsModelRuns(t *testing.T) {
	t.Parallel()

	fixture, run, _ := recoveryFixture(t)
	ctx := context.Background()

	other, err := fixture.store.CreateAgentRun(ctx, run.SessionID,
		session.StartAgentRunInput{
			ParentTurnID: run.ParentTurnID, RequestID: uuid.New(),
			Name: "other-child", Definition: models.AgentRunDefinitionAdHoc,
			Depth: 1, Workspace: fixture.otherWorkspace,
			ModelReference: runtimeTestModelReference,
			ModelID:        runtimeTestModelID, Task: "other task",
			Instructions: "instructions", AllowedToolsJSON: `[]`,
			SystemPrompt: "prompt",
		})
	require.NoError(t, err)

	for _, owner := range []*models.AgentRun{run, other, other} {
		_, err = fixture.store.CreateModelRun(ctx, run.SessionID,
			session.CreateModelRunInput{
				TurnID: run.ParentTurnID, AgentRunID: &owner.ID,
				Stage:               models.ModelRunStageChild,
				ModelReference:      runtimeTestModelReference,
				ConnectionName:      "test",
				RequestedModelID:    runtimeTestModelID,
				RequestSettingsJSON: `{"maxRounds":4}`,
			})
		require.NoError(t, err)
	}

	recorder := &pagedModelRunsStore{Storage: fixture.store}
	fixture.runtime.store = recorder

	budget, err := fixture.runtime.childRoundsUsed(ctx, run.SessionID, run.ID)
	require.NoError(t, err)
	assert.Equal(t, 4, budget.maximum)

	require.NotEmpty(t, recorder.returned)

	for _, segment := range recorder.returned {
		require.NotNil(t, segment.AgentRunID)
		assert.Equal(t, run.ID, *segment.AgentRunID,
			"the store returned another child's model run")
	}
}
