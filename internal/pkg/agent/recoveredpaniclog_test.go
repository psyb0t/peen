package agent

import (
	"bytes"
	"context"
	"log/slog"
	"testing"

	"github.com/google/uuid"
	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/psyb0t/peen/internal/pkg/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const recoveredPanicMarker = "panic-marker-value"

// captureDefaultLogger swaps the process default logger, so the tests that
// use it do not run in parallel.
func captureDefaultLogger(t *testing.T) *bytes.Buffer {
	t.Helper()

	var captured bytes.Buffer

	previous := slog.Default()

	slog.SetDefault(slog.New(slog.NewJSONHandler(&captured, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	return &captured
}

func TestWorkflowActivityPanicLogKeepsTheValueAndStack(t *testing.T) {
	captured := captureDefaultLogger(t)

	_, err := invokeWorkflowPhase(t.Context(),
		func(context.Context) (struct{}, error) {
			panic(recoveredPanicMarker)
		})
	require.Error(t, err)

	assert.Contains(t, captured.String(), recoveredPanicMarker)
	assert.Contains(t, captured.String(), `"stack"`)
}

func TestRecoveredChildPanicLogKeepsTheValueAndStack(t *testing.T) {
	captured := captureDefaultLogger(t)

	registry, err := NewAgentRunRegistry(uuid.New(), nil, AgentRunLimits{})
	require.NoError(t, err)

	run, runCtx, err := registry.Start(t.Context(), StartAgentRunInput{
		Name: "child", Definition: AgentRunDefinitionStored, Depth: 1,
	})
	require.NoError(t, err)

	// An ended run needs no cleanup after the panic.
	registry.Finish(t.Context(), run,
		AgentRunResult{State: AgentRunStateFailed})

	child := recoveredChild{
		run: run, ctx: runCtx, stored: &models.AgentRun{},
	}

	// A runtime with no store panics when the budget is read.
	assert.NotPanics(t, func() {
		(&Runtime{}).superviseRecoveredChild(child)
	})

	assert.Contains(t, captured.String(), "child recovery panicked")
	assert.Contains(t, captured.String(), `"panic"`)
	assert.Contains(t, captured.String(), `"stack"`)
}

func TestTurnDeadlinePanicLogKeepsTheValueAndStack(t *testing.T) {
	captured := captureDefaultLogger(t)

	// A runtime with no admissions panics on the first use of them.
	assert.NotPanics(t, func() {
		(&Runtime{}).expireTurn(t.Context(), session.Lease{}, &turnDeadline{})
	})

	assert.Contains(t, captured.String(), "turn deadline callback panicked")
	assert.Contains(t, captured.String(), `"panic"`)
	assert.Contains(t, captured.String(), `"stack"`)
}
