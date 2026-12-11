package agent

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/psyb0t/elelem"
	"github.com/psyb0t/elelem/elelemtest"
	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/psyb0t/peen/internal/pkg/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newModelAuditRoundsRecorder(
	t *testing.T,
	model elelem.Model,
) (*modelAuditRecorder, runtimeFixture, uuid.UUID) {
	t.Helper()

	ctx := context.Background()
	fixture := newRuntimeFixture(t, elelemtest.NewScriptedDriver())

	opened, err := fixture.store.CreateOrResume(
		ctx,
		nil,
		session.OpenSessionOptions{
			RootAgent: runtimeTestAgentName,
			ModelID:   modelAuditTestReference,
		},
	)
	require.NoError(t, err)

	lease, err := fixture.store.AcquireTurn(
		ctx,
		opened.Session.ID,
		session.StartTurnInput{
			RequestID: uuid.New(),
			Workspace: fixture.workspace,
			Messages: []session.MessageInput{{
				Role:    models.MessageRoleUser,
				Content: "audit rounds",
			}},
		},
	)
	require.NoError(t, err)

	settings, err := newModelAuditSettings(
		model,
		true,
		7,
		4096,
		1024,
		3,
		15*time.Second,
		2048,
		2*time.Minute,
	)
	require.NoError(t, err)

	audit, err := newModelAuditRecorder(ctx, modelAuditOptions{
		Store:               fixture.store,
		SessionID:           opened.Session.ID,
		TurnID:              lease.TurnID,
		Stage:               models.ModelRunStageTurn,
		ModelReference:      modelAuditTestReference,
		Model:               model,
		RequestSettingsJSON: settings,
		Now:                 time.Now,
	})
	require.NoError(t, err)

	return audit, fixture, opened.Session.ID
}

func modelAuditRoundUsage(prompt, completion int64) elelem.Usage {
	return elelem.Usage{
		TokenCounts: elelem.TokenCounts{
			Prompt:     prompt,
			Completion: completion,
			Total:      prompt + completion,
		},
		Model:        "audit-model-served",
		FinishReason: elelem.FinishReasonStop,
	}
}

func startAndEndModelAuditRound(
	t *testing.T,
	audit *modelAuditRecorder,
	round int,
	usage elelem.Usage,
) {
	t.Helper()

	ctx := context.Background()

	require.NoError(t, audit.onRoundStart(ctx, &elelem.RoundEvent{
		Round: round,
		Messages: []elelem.Message{{
			Role:    elelem.RoleUser,
			Content: elelem.Text("audit rounds"),
		}},
	}))
	require.NoError(t, audit.onRoundEnd(ctx, &elelem.RoundEvent{
		Round: round,
		Usage: usage,
	}))
}

func modelAuditStoredRun(
	t *testing.T,
	fixture runtimeFixture,
	sessionID uuid.UUID,
) (*models.ModelRun, []*models.ModelCall) {
	t.Helper()

	ctx := context.Background()

	runs, err := fixture.store.ListModelRuns(
		ctx,
		sessionID,
		session.ListModelRunsOptions{Limit: 1},
	)
	require.NoError(t, err)
	require.Len(t, runs.Items, 1)

	calls, err := fixture.store.ListModelCalls(
		ctx,
		sessionID,
		runs.Items[0].ID,
		session.ListModelCallsOptions{Limit: 10},
	)
	require.NoError(t, err)

	return runs.Items[0], calls.Items
}

// A round the run ends in is recorded with its own tokens, not the total of
// the rounds that came before it.
func TestModelAuditFinishRecordsTheInterruptedRoundWithItsOwnUsage(
	t *testing.T,
) {
	t.Parallel()

	audit, fixture, sessionID := newModelAuditRoundsRecorder(
		t,
		elelem.Model{ID: modelAuditTestModelID},
	)

	startAndEndModelAuditRound(t, audit, 0, modelAuditRoundUsage(10, 5))
	require.NoError(t, audit.onRoundStart(
		context.Background(),
		&elelem.RoundEvent{Round: 1},
	))

	runTotal := modelAuditRoundUsage(25, 12)
	require.NoError(t, audit.finish(
		context.Background(),
		&elelem.Response{Usage: runTotal},
		context.Canceled,
	))

	run, calls := modelAuditStoredRun(t, fixture, sessionID)
	require.Len(t, calls, 2)

	assert.Equal(t, int64(10), calls[0].PromptTokens)
	assert.Equal(t, int64(15), calls[1].PromptTokens)
	assert.Equal(t, int64(7), calls[1].CompletionTokens)
	assert.Equal(t, int64(22), calls[1].TotalTokens)
	assert.Equal(t, models.ModelRunStateCancelled, run.State)
}

// The long-context rate depends on one call's prompt size, so the run's cost
// is the sum of its calls' costs, not the cost of their summed tokens.
func TestModelAuditRunCostSumsTheCostOfEachCall(t *testing.T) {
	t.Parallel()

	model := elelem.Model{
		ID: modelAuditTestModelID,
		Pricing: elelem.ModelPricing{
			InputPerToken:             0.001,
			OutputPerToken:            0.002,
			LongContextThreshold:      20,
			LongContextInputPerToken:  0.01,
			LongContextOutputPerToken: 0.02,
		},
	}
	audit, fixture, sessionID := newModelAuditRoundsRecorder(t, model)

	first := modelAuditRoundUsage(15, 1)
	second := modelAuditRoundUsage(15, 1)

	startAndEndModelAuditRound(t, audit, 0, first)
	startAndEndModelAuditRound(t, audit, 1, second)

	total := modelAuditRoundUsage(30, 2)
	require.NoError(t, audit.finish(
		context.Background(),
		&elelem.Response{Usage: total},
		nil,
	))

	run, calls := modelAuditStoredRun(t, fixture, sessionID)
	require.Len(t, calls, 2)

	assert.Equal(t, "0.017", calls[0].ResponseCostAmount)
	assert.Equal(t, "0.017", calls[1].ResponseCostAmount)
	assert.Equal(t, "0.034", run.ResponseCostAmount)
	assert.Equal(t, "0.034", run.BilledCostAmount)
	assert.True(t, run.CostKnown)
}
