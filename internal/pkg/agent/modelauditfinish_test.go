package agent

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/elelem"
	"github.com/psyb0t/elelem/elelemtest"
	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/psyb0t/peen/internal/pkg/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// failingCallFinalizeStore refuses to finalize a model call.
type failingCallFinalizeStore struct {
	session.Storage
}

func (failingCallFinalizeStore) FinalizeModelCall(
	context.Context,
	uuid.UUID,
	uuid.UUID,
	uuid.UUID,
	session.FinalizeModelCallInput,
) (*models.ModelCall, error) {
	return nil, ctxerrors.New("call write failed")
}

func TestModelAuditFinishFinalizesTheRunWhenTheActiveRoundCannotBeClosed(
	t *testing.T,
) {
	ctx := context.Background()
	fixture := newRuntimeFixture(t, elelemtest.NewScriptedDriver())
	opened, err := fixture.store.CreateOrResume(ctx, nil, session.OpenSessionOptions{
		RootAgent: runtimeTestAgentName,
		ModelID:   modelAuditTestReference,
	})
	require.NoError(t, err)
	lease, err := fixture.store.AcquireTurn(ctx, opened.Session.ID, session.StartTurnInput{
		RequestID: uuid.New(),
		Workspace: fixture.workspace,
		Messages: []session.MessageInput{{
			Role:    models.MessageRoleUser,
			Content: "audit",
		}},
	})
	require.NoError(t, err)

	settings, err := newModelAuditSettings(
		elelem.Model{ID: modelAuditTestModelID},
		true, 7, 4096, 1024, 3, 15*time.Second, 2048, 2*time.Minute,
	)
	require.NoError(t, err)
	audit, err := newModelAuditRecorder(ctx, modelAuditOptions{
		Store:               failingCallFinalizeStore{fixture.store},
		SessionID:           opened.Session.ID,
		TurnID:              lease.TurnID,
		Stage:               models.ModelRunStageTurn,
		ModelReference:      modelAuditTestReference,
		Model:               elelem.Model{ID: modelAuditTestModelID},
		RequestSettingsJSON: settings,
		Now:                 time.Now,
	})
	require.NoError(t, err)
	require.NoError(t, audit.onRoundStart(ctx, &elelem.RoundEvent{
		Round: 0,
		Messages: []elelem.Message{{
			Role:    elelem.RoleUser,
			Content: elelem.Text("audit"),
		}},
	}))

	err = audit.finish(ctx, nil, ctxerrors.New("provider failed"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "call write failed")

	runs, err := fixture.store.ListModelRuns(
		ctx,
		opened.Session.ID,
		session.ListModelRunsOptions{Limit: 1},
	)
	require.NoError(t, err)
	require.Len(t, runs.Items, 1)
	assert.NotEqual(t, models.ModelRunStateRunning, runs.Items[0].State)
}
