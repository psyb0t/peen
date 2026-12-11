package agent

import (
	"encoding/json"
	"testing"

	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/elelem"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// failingTokenCounter counts its calls and always fails.
type failingTokenCounter struct {
	calls int
}

func (c *failingTokenCounter) Count(
	[]elelem.Message,
	[]elelem.Tool,
) (int, error) {
	c.calls++

	return 0, ctxerrors.New("counter failed")
}

// With no hook for an event, a tool call neither counts the conversation nor
// can be refused because the count failed.
func TestToolHooksWithoutHooksDoNotCountTheConversation(t *testing.T) {
	t.Parallel()

	counter := &failingTokenCounter{}
	runtime := &toolHookRuntime{
		executor:     newToolTestExecutor(t),
		tokenCounter: counter,
		messages:     map[string][]string{},
		denials:      map[string]string{},
	}
	event := &elelem.ToolEvent{
		Tool:         elelem.Tool{Name: toolNameReadFile},
		CallID:       "call-1",
		RawArguments: json.RawMessage(`{"path":"note.txt"}`),
		Messages:     []elelem.Message{fitTestUser("hello")},
	}

	require.NoError(t, runtime.pre(t.Context(), event))
	assert.Zero(t, counter.calls)
	assert.Empty(t, runtime.denials)

	event.Result = &elelem.ToolResult{Content: "ok"}

	require.NoError(t, runtime.post(t.Context(), event))
	assert.Zero(t, counter.calls)
	assert.NotContains(t, event.Result.Content, "counter failed")
}
