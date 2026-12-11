package agent

import (
	"context"
	"testing"
	"time"

	"github.com/psyb0t/elelem"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const phaseTimeoutTestLimit = 30 * time.Millisecond

// A tool that runs past its own time limit is a tool failure the model can
// read, and the error hook still runs. It is not a Peen failure.
func TestPhaseExecutionReportsAToolTimeoutAsAToolResult(t *testing.T) {
	t.Parallel()

	phases := []string{}
	hook := func(_ context.Context, event *elelem.ToolEvent) error {
		phases = append(phases, event.Phase)

		return nil
	}

	state := runPhaseExecutionTest(t, elelem.Tool{
		Name:      workflowToolTestName,
		Timeout:   phaseTimeoutTestLimit,
		OnSuccess: hook,
		OnError:   hook,
		Handler: func(ctx context.Context, _ elelem.ToolInput) (
			elelem.ToolResult, error,
		) {
			<-ctx.Done()

			return elelem.ToolResult{}, ctx.Err()
		},
	})

	assert.True(t, state.Outcome.Result.IsError)
	assert.Contains(t, state.Outcome.Result.Content, "time limit")
	assert.NotContains(t, state.Outcome.Result.Content, "Peen failed")
	assert.Equal(t, []string{elelem.ToolPhaseOnError}, phases)
}

// The time limit bounds the handler. A pause after the handler finished does
// not turn its saved result into a failure.
func TestPhaseExecutionKeepsTheHandlerResultAfterTheDeadlinePasses(
	t *testing.T,
) {
	t.Parallel()

	input := phaseExecutionTestInput(t)
	tool := elelem.Tool{
		Name:    workflowToolTestName,
		Timeout: time.Minute,
		Handler: func(context.Context, elelem.ToolInput) (
			elelem.ToolResult, error,
		) {
			return elelem.ToolResult{Content: "original"}, nil
		},
	}
	set := elelem.NewToolSet(tool)

	for _, phase := range []workflowToolPhase{
		workflowToolPhasePre, workflowToolPhaseHandler,
	} {
		input.Phase = phase

		state, err := runWorkflowToolPhase(
			t.Context(), set, input, workflowPhaseExecutionOptions{},
		)
		require.NoError(t, err)

		input.State = state
	}

	require.Equal(t, "original", input.State.Outcome.Result.Content)

	// The work stayed paused past the tool's time limit.
	input.State.Deadline = time.Now().Add(-time.Hour)

	for _, phase := range []workflowToolPhase{
		workflowToolPhaseOutcome, workflowToolPhasePost,
	} {
		input.Phase = phase

		state, err := runWorkflowToolPhase(
			t.Context(), set, input, workflowPhaseExecutionOptions{},
		)
		require.NoError(t, err, "phase %s", phase)

		input.State = state
	}

	assert.Equal(t, "original", input.State.Outcome.Result.Content)
	assert.False(t, input.State.Outcome.Result.IsError)
}
