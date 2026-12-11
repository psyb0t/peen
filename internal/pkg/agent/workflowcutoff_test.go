package agent

import (
	"encoding/json"
	"testing"

	"github.com/psyb0t/elelem"
	"github.com/psyb0t/elelem/elelemtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A reply cut off at the output limit gets another round only when a round is
// left. On the last permitted round the turn ends with the partial reply.
func TestWorkflowModelRoundContinuesACutOffReplyOnlyWhenARoundIsLeft(
	t *testing.T,
) {
	t.Parallel()

	const maxRounds = 3

	testCases := []struct {
		name         string
		round        int
		wantContinue bool
		wantCutOff   int
	}{
		{name: "first round", round: 0, wantContinue: true, wantCutOff: 1},
		{
			name: "second to last", round: maxRounds - 2,
			wantContinue: true, wantCutOff: 1,
		},
		{name: "last round", round: maxRounds - 1},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			driver := elelemtest.NewScriptedDriver(elelemtest.Turn{
				Deltas: []elelem.Delta{{
					Text:         "half a rep",
					FinishReason: elelem.FinishReasonLength,
				}},
			})
			fixture := newExecutionLoopFixture(t, driver, true)

			input := fixture.input
			input.MaxRounds = maxRounds

			request, saved, err := workflowModelRequest(
				fixture.base.runtime.models,
				workflowRoundInput{Execution: input, Round: tc.round},
			)
			require.NoError(t, err)

			result, err := workflowRunModelRequest(
				t.Context(), request, saved,
			)
			require.NoError(t, err)

			assert.Equal(t, tc.wantContinue, result.Continue)
			assert.Equal(t, elelem.FinishReasonLength, result.FinishReason)

			var next workflowConversation
			require.NoError(t, json.Unmarshal(result.Context, &next))
			assert.Equal(t, tc.wantCutOff, next.CutOffRounds)
		})
	}
}
