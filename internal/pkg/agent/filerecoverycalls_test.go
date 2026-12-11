package agent

import (
	"encoding/json"
	"testing"

	"github.com/psyb0t/elelem"
	"github.com/stretchr/testify/assert"
)

func TestFileRecoveryKeepsOnlyReadFileCallIDs(t *testing.T) {
	t.Parallel()

	recovery := &fileRecovery{readCalls: map[string]bool{}}
	pending := map[string]bool{}
	arguments := json.RawMessage(`{"path":"a.txt"}`)

	recovery.observeMessages([]elelem.Message{
		{
			Role: elelem.RoleAssistant,
			ToolCalls: []elelem.ToolCall{
				{ID: "read", Name: toolNameReadFile, Arguments: arguments},
				{ID: "run", Name: toolNameRunCommand, Arguments: arguments},
			},
		},
		{Role: elelem.RoleTool, ToolCallID: "run", Content: elelem.Text("x")},
		{Role: elelem.RoleTool, ToolCallID: "read", Content: elelem.Text("y")},
	}, pending)

	assert.Equal(t, map[string]bool{"read": true}, recovery.readCalls)
	assert.Empty(t, pending)
	assert.True(t, recovery.isReadResult(elelem.Message{
		Role: elelem.RoleTool, ToolCallID: "read",
	}))
	assert.False(t, recovery.isReadResult(elelem.Message{
		Role: elelem.RoleTool, ToolCallID: "run",
	}))
}
