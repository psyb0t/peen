package testinfra

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func scriptedRequest(
	t *testing.T,
	messages ...providerCompletionMessage,
) providerCompletionRequest {
	t.Helper()

	return providerCompletionRequest{Model: providerModel, Messages: messages}
}

func scriptedMessage(
	t *testing.T,
	role string,
	text string,
) providerCompletionMessage {
	t.Helper()

	content, err := json.Marshal(text)
	require.NoError(t, err)

	return providerCompletionMessage{Role: role, Content: content}
}

func TestToolOutputTextUnwrapsOnlyAWrappedResult(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name    string
		content string
		want    string
	}{
		{
			name:    "wrapped",
			content: "<toolOutput tool=\"runCommand\">\nhello\n</toolOutput>\n",
			want:    "hello",
		},
		{name: "plain", content: "hello", want: "hello"},
		{
			name:    "unterminated wrapper",
			content: "<toolOutput tool=\"runCommand\">\nhello",
			want:    "<toolOutput tool=\"runCommand\">\nhello",
		},
		{name: "empty", content: "", want: ""},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tc.want, ToolOutputText(tc.content))
		})
	}
}

func TestToolResultsAfterCountsOnlyResultsPastTheScriptsMessage(t *testing.T) {
	t.Parallel()

	request := scriptedRequest(t,
		scriptedMessage(t, providerRoleUser, "earlier task"),
		scriptedMessage(t, providerRoleTool, "old result"),
		scriptedMessage(t, providerRoleUser, "my task"),
		scriptedMessage(t, providerRoleAssistant, ""),
		scriptedMessage(t, providerRoleTool,
			"<toolOutput tool=\"a\">\nfirst\n</toolOutput>\n"),
		scriptedMessage(t, providerRoleTool, "second"),
	)

	results, anchored := request.toolResultsAfter("my task")
	assert.True(t, anchored)
	assert.Equal(t, []string{"first", "second"}, results)

	results, anchored = request.toolResultsAfter("absent task")
	assert.False(t, anchored)
	assert.Empty(t, results)
}

func TestToolResultsAfterUsesTheLatestOccurrenceOfTheMessage(t *testing.T) {
	t.Parallel()

	request := scriptedRequest(t,
		scriptedMessage(t, providerRoleUser, "my task"),
		scriptedMessage(t, providerRoleTool, "from the first run"),
		scriptedMessage(t, providerRoleUser, "my task"),
		scriptedMessage(t, providerRoleTool, "from the second run"),
	)

	results, anchored := request.toolResultsAfter("my task")
	assert.True(t, anchored)
	assert.Equal(t, []string{"from the second run"}, results)
}

func TestToolResultsAfterMatchesATaggedChildTask(t *testing.T) {
	t.Parallel()

	request := scriptedRequest(t,
		scriptedMessage(t, providerRoleUser,
			"<message from=\"parent\">\nchild task\n</message>"),
		scriptedMessage(t, providerRoleTool, "done"),
	)

	results, anchored := request.toolResultsAfter("child task")
	assert.True(t, anchored)
	assert.Equal(t, []string{"done"}, results)

	_, anchored = request.toolResultsAfter("other task")
	assert.False(t, anchored)
}

func TestScriptedCallsPickTheRoundFromTheToolResultCount(t *testing.T) {
	t.Parallel()

	mock := &openAIModelsMock{}
	script := &ScriptedToolTurn{
		UserMessage: "my task",
		Calls: []ScriptedToolCall{
			{Name: "firstTool", Arguments: map[string]any{"a": "1"}},
			{
				Name: "secondTool",
				ArgumentsFrom: func(results []string) map[string]any {
					return map[string]any{"seen": results[0]}
				},
			},
		},
		FinalAnswer: "all finished",
	}

	testCases := []struct {
		name     string
		messages []providerCompletionMessage
		want     string
		absent   string
	}{
		{
			name: "first round",
			messages: []providerCompletionMessage{
				scriptedMessage(t, providerRoleUser, "my task"),
			},
			want: "firstTool",
		},
		{
			name: "second round reads the first result",
			messages: []providerCompletionMessage{
				scriptedMessage(t, providerRoleUser, "my task"),
				scriptedMessage(t, providerRoleTool, "result one"),
			},
			want: "result one",
		},
		{
			name: "after the last call",
			messages: []providerCompletionMessage{
				scriptedMessage(t, providerRoleUser, "my task"),
				scriptedMessage(t, providerRoleTool, "result one"),
				scriptedMessage(t, providerRoleTool, "result two"),
			},
			want:   "all finished",
			absent: "firstTool",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			recorder := httptest.NewRecorder()
			mock.writeScriptedCalls(
				recorder, scriptedRequest(t, tc.messages...), script)

			assert.Equal(t, 200, recorder.Code)
			assert.Contains(t, recorder.Body.String(), tc.want)

			if tc.absent != "" {
				assert.NotContains(t, recorder.Body.String(), tc.absent)
			}
		})
	}
}

func TestScriptedCallsFollowTheChildScriptWhoseTaskTheRequestCarries(
	t *testing.T,
) {
	t.Parallel()

	mock := &openAIModelsMock{}
	script := &ScriptedToolTurn{
		UserMessage: "parent task",
		Children: []ScriptedToolTurn{{
			UserMessage: "child task",
			Calls:       []ScriptedToolCall{{Name: "childTool"}},
		}},
	}

	recorder := httptest.NewRecorder()
	mock.writeScriptedCalls(recorder, scriptedRequest(t,
		scriptedMessage(t, providerRoleUser,
			"<message from=\"parent\">\nchild task\n</message>"),
	), script)

	assert.Contains(t, recorder.Body.String(), "childTool")

	// A request that carries neither script gets the default completion.
	recorder = httptest.NewRecorder()
	mock.writeScriptedCalls(recorder, scriptedRequest(t,
		scriptedMessage(t, providerRoleUser, "unrelated"),
	), script)

	assert.Equal(t, 200, recorder.Code)
	assert.NotContains(t, recorder.Body.String(), "childTool")
}
