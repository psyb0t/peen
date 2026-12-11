package agent

import (
	"encoding/json"
	"testing"

	"github.com/psyb0t/elelem"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const acceptedPhaseSavedResult = "the result the tool really returned"

func acceptedPhaseInput(
	t *testing.T,
	phase workflowToolPhase,
	saved string,
) string {
	t.Helper()

	input := workflowToolPhaseInput{
		Phase: phase,
		State: workflowToolPhaseState{
			Outcome: workflowToolResult{
				Result: elelem.ToolResult{Content: saved},
			},
		},
	}

	encoded, err := json.Marshal(input)
	require.NoError(t, err)

	return string(encoded)
}

// Only the handler produces the tool result. Accepting an uncertain step
// before or after it keeps the saved result and needs no output from the
// agent.
func TestAcceptedToolPhaseOutputKeepsTheSavedResultOutsideTheHandler(
	t *testing.T,
) {
	t.Parallel()

	testCases := []struct {
		name   string
		phase  workflowToolPhase
		saved  string
		output json.RawMessage
	}{
		{
			name:  "outcome hook without output",
			phase: workflowToolPhaseOutcome,
			saved: acceptedPhaseSavedResult,
		},
		{
			name: "post hook without output", phase: workflowToolPhasePost,
			saved: acceptedPhaseSavedResult,
		},
		{
			name:   "post hook ignores a typed result",
			phase:  workflowToolPhasePost,
			saved:  acceptedPhaseSavedResult,
			output: json.RawMessage(`{"content":"something the agent typed"}`),
		},
		{
			name: "pre hook has no result yet", phase: workflowToolPhasePre,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			encoded, err := acceptedToolPhaseOutput(
				acceptedPhaseInput(t, tc.phase, tc.saved), tc.output,
			)
			require.NoError(t, err)

			var state workflowToolPhaseState
			require.NoError(t, json.Unmarshal(encoded, &state))

			assert.Equal(t, tc.phase, state.LastPhase)
			assert.Equal(t, tc.saved, state.Outcome.Result.Content)
		})
	}
}

func TestAcceptedToolPhaseOutputStillTakesTheHandlerResultFromTheAgent(
	t *testing.T,
) {
	t.Parallel()

	encoded, err := acceptedToolPhaseOutput(
		acceptedPhaseInput(t, workflowToolPhaseHandler, ""),
		json.RawMessage(`{"content":"what the inspected effect returned"}`),
	)
	require.NoError(t, err)

	var state workflowToolPhaseState
	require.NoError(t, json.Unmarshal(encoded, &state))

	assert.Equal(t, "what the inspected effect returned",
		state.Outcome.Result.Content)

	_, err = acceptedToolPhaseOutput(
		acceptedPhaseInput(t, workflowToolPhaseHandler, ""), nil,
	)
	require.Error(t, err)
}
