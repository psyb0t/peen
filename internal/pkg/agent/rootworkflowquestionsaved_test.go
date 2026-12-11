package agent

import (
	"encoding/json"
	"testing"

	"github.com/psyb0t/elelem"
	"github.com/stretchr/testify/assert"
)

// The saved timeout of an older ask call is ignored, whatever it holds, so a
// value that is not a positive duration cannot fail the phase validation.
func TestValidRootWorkflowQuestionIgnoresTheSavedTimeout(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name      string
		arguments string
		want      bool
	}{
		{name: "no timeout", arguments: `{"question":"Continue?"}`, want: true},
		{
			name:      "positive timeout",
			arguments: `{"question":"Continue?","timeout":"1s"}`,
			want:      true,
		},
		{
			name:      "zero timeout",
			arguments: `{"question":"Continue?","timeout":"0s"}`,
			want:      true,
		},
		{
			name:      "negative timeout",
			arguments: `{"question":"Continue?","timeout":"-5m"}`,
			want:      true,
		},
		{
			name:      "unparsable timeout",
			arguments: `{"question":"Continue?","timeout":"soon"}`,
			want:      true,
		},
		{
			name:      "different question",
			arguments: `{"question":"Other?","timeout":"0s"}`,
		},
		{name: "unknown field", arguments: `{"question":"Continue?","x":1}`},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			input := workflowToolPhaseInput{
				Phase: workflowToolPhaseHandler,
				Tool: workflowToolInput{Call: elelem.ToolCall{
					Name:      toolNameAsk,
					Arguments: json.RawMessage(tc.arguments),
				}},
				State: workflowToolPhaseState{
					Wait: &workflowPassiveWait{Question: "Continue?"},
				},
			}

			assert.Equal(t, tc.want, validRootWorkflowQuestion(input))
		})
	}
}
