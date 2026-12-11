package agent

import (
	"encoding/json"
	"testing"

	"github.com/psyb0t/elelem"
	"github.com/psyb0t/elelem/elelemtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCutOffNoteStatesTheLimitOnlyWhenOneWasSent(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name      string
		reserve   int
		wantLimit string
	}{
		{name: "a saved reserve", reserve: 2048, wantLimit: "2048 tokens"},
		{name: "no saved reserve", reserve: 0},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			driver := elelemtest.NewScriptedDriver(elelemtest.Turn{
				Deltas: []elelem.Delta{{
					Reasoning:    "still thinking",
					FinishReason: elelem.FinishReasonLength,
				}},
			})
			fixture := newExecutionLoopFixture(t, driver, true)
			input := withWorkflowConversation(t, fixture.input,
				func(conversation *workflowConversation) {
					conversation.OutputReserveTokens = tc.reserve
				})
			request, saved, err := workflowModelRequest(
				fixture.base.runtime.models,
				workflowRoundInput{Execution: input})
			require.NoError(t, err)

			result, err := workflowRunModelRequest(t.Context(), request, saved)
			require.NoError(t, err)
			require.True(t, result.Continue)

			var conversation workflowConversation
			require.NoError(t, json.Unmarshal(result.Context, &conversation))

			note := conversation.Messages[len(conversation.Messages)-1].Text()
			assert.Contains(t, note, "output limit")
			assert.NotContains(t, note, "limit of 0 tokens")

			if tc.wantLimit != "" {
				assert.Contains(t, note, tc.wantLimit)
			}
		})
	}
}
