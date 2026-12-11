package session

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/psyb0t/peen/internal/pkg/db"
	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestListModelRunsFiltersByAgentRun(t *testing.T) {
	ctx := context.Background()
	handle, err := db.Open(ctx, db.Config{
		Directory: filepath.Join(t.TempDir(), "state"),
	})
	require.NoError(t, err)

	store := newTestStore(t, handle)
	owner := newTestSession(ctx, t, store)
	lease := startAgentRunTestTurn(ctx, t, store, owner.ID)
	first := createAgentRunForTest(ctx, t, store, owner.ID, lease.TurnID, 0)
	second := createAgentRunForTest(ctx, t, store, owner.ID, lease.TurnID, 1)

	create := func(agentRunID *uuid.UUID, stage models.ModelRunStage) uuid.UUID {
		run, createErr := store.CreateModelRun(ctx, owner.ID, CreateModelRunInput{
			ID:                  uuid.New(),
			TurnID:              lease.TurnID,
			AgentRunID:          agentRunID,
			Stage:               stage,
			ModelReference:      modelRunTestReference,
			ConnectionName:      "gateway",
			RequestedModelID:    "test-model",
			RequestSettingsJSON: modelRunTestSettingsJSON,
		})
		require.NoError(t, createErr)

		return run.ID
	}

	firstChild := create(&first.ID, models.ModelRunStageChild)
	firstCompaction := create(&first.ID, models.ModelRunStageCompaction)
	secondChild := create(&second.ID, models.ModelRunStageChild)
	turnRun := create(nil, models.ModelRunStageTurn)

	ids := func(options ListModelRunsOptions) []uuid.UUID {
		page, listErr := store.ListModelRuns(ctx, owner.ID, options)
		require.NoError(t, listErr)

		found := make([]uuid.UUID, 0, len(page.Items))
		for _, item := range page.Items {
			found = append(found, item.ID)
		}

		return found
	}

	stage := models.ModelRunStageChild

	assert.ElementsMatch(t, []uuid.UUID{firstChild, firstCompaction},
		ids(ListModelRunsOptions{AgentRunID: &first.ID}))
	assert.Equal(t, []uuid.UUID{firstChild},
		ids(ListModelRunsOptions{AgentRunID: &first.ID, Stage: &stage}))
	assert.Equal(t, []uuid.UUID{secondChild},
		ids(ListModelRunsOptions{AgentRunID: &second.ID}))
	assert.Empty(t, ids(ListModelRunsOptions{AgentRunID: new(uuid.New())}))
	assert.Len(t, ids(ListModelRunsOptions{}), 4,
		"no filter lists every run, the turn's included: %s", turnRun)
}
