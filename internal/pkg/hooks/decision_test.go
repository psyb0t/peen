package hooks

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/psyb0t/peen/internal/pkg/events"
	"github.com/psyb0t/peen/internal/pkg/harness"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const commandHookDocument = `version: 1
preToolUse:
  - match:
      tool: readFile
    actions:
      - type: command
        command: check-file
`

var errCallbackFailed = errors.New("callback failed")

func TestDecodeCommandDecision(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		output    string
		wantFound bool
		wantDeny  bool
		wantErr   error
		wantAny   bool
	}{
		{name: "empty output", output: ""},
		{name: "whitespace only", output: " \n\t"},
		{name: "plain text has no effect", output: "all good\n"},
		{name: "text then a deny object has no effect", output: "progress\n{\"decision\":\"deny\"}"},
		{name: "allow", output: `{"decision":"allow"}`, wantFound: true},
		{name: "empty decision", output: `{"message":"hi"}`, wantFound: true},
		{name: "deny", output: `{"decision":"deny","reason":"no"}`, wantFound: true, wantDeny: true},
		{name: "invalid decision value", output: `{"decision":"maybe"}`, wantErr: ErrDenied},
		{name: "unknown field", output: `{"decision":"deny","extra":1}`, wantAny: true},
		{name: "bare number", output: `5`, wantAny: true},
		{name: "bare string", output: `"deny"`, wantAny: true},
		{name: "bare array", output: `[]`, wantAny: true},
		{name: "truncated deny object", output: `{"decision":"deny","reason":"no"`, wantAny: true},
		{name: "deny object then more output", output: "{\"decision\":\"deny\"}\nextra line\n", wantAny: true},
		{name: "two objects", output: `{"decision":"allow"}{"decision":"deny"}`, wantAny: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			decision, found, err := decodeCommandDecision([]byte(test.output))

			if test.wantErr != nil {
				require.ErrorIs(t, err, test.wantErr)

				return
			}

			if test.wantAny {
				require.Error(t, err)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, test.wantFound, found)
			assert.Equal(t, test.wantDeny, decision.Decision == commandDecisionDeny)
		})
	}
}

func runCommandHook(
	t *testing.T,
	output string,
) (Outcome, error) {
	t.Helper()

	snapshot, workspace := testSnapshot(t, commandHookDocument, "")

	runner, err := New(Options{
		Snapshot:  snapshot,
		Workspace: workspace,
		RunCommand: func(context.Context, CommandInput) ([]byte, error) {
			return []byte(output), nil
		},
	})
	require.NoError(t, err)

	return runner.Run(context.Background(), Invocation{
		Event: harness.HookEventPreToolUse,
		Tool:  "readFile",
		Paths: []string{filepath.Join(workspace, "a.md")},
		Input: json.RawMessage(`{"path":"a.md"}`),
	})
}

func TestRunnerCommandDenyDecision(t *testing.T) {
	t.Parallel()

	t.Run("with a reason", func(t *testing.T) {
		t.Parallel()

		_, err := runCommandHook(t, `{"decision":"deny","reason":"not here"}`)
		require.ErrorIs(t, err, ErrDenied)

		var denial *DenialError

		require.ErrorAs(t, err, &denial)
		assert.Equal(t, "not here", denial.Reason)
	})

	t.Run("without a reason", func(t *testing.T) {
		t.Parallel()

		_, err := runCommandHook(t, `{"decision":"deny"}`)

		var denial *DenialError

		require.ErrorAs(t, err, &denial)
		assert.Equal(t, "hook command denied operation", denial.Reason)
	})

	t.Run("deny with extra output is not allowed through", func(t *testing.T) {
		t.Parallel()

		outcome, err := runCommandHook(t, "{\"decision\":\"deny\"}\nextra\n")

		require.Error(t, err)
		assert.Empty(t, outcome.Injections)
	})

	t.Run("plain text has no effect", func(t *testing.T) {
		t.Parallel()

		outcome, err := runCommandHook(t, "checked 3 files\n")

		require.NoError(t, err)
		assert.Empty(t, outcome.Injections)
	})
}

func TestRunnerRunsTheGoCallbackAfterTheActions(t *testing.T) {
	t.Parallel()

	snapshot, workspace := testSnapshot(t, `version: 1
preToolUse:
  - match:
      tool: readFile
    actions:
      - type: inject
        message: from file
`, "")
	publisher := &testPublisher{}

	runner, err := New(Options{
		Snapshot:  snapshot,
		Workspace: workspace,
		Publisher: publisher,
		Callback: func(_ context.Context, _ Invocation) (Outcome, error) {
			return Outcome{
				Injections: []string{"from callback"},
				Events: []events.Notice{{
					Type:     "hook.callback",
					Summary:  "ran",
					Data:     json.RawMessage(`{"ok":true}`),
					Delivery: "queue",
				}},
			}, nil
		},
	})
	require.NoError(t, err)

	outcome, err := runner.Run(context.Background(), Invocation{
		Event:     harness.HookEventPreToolUse,
		SessionID: uuid.New(),
		Tool:      "readFile",
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"from file", "from callback"}, outcome.Injections)
	require.Len(t, publisher.notices, 1)
	assert.Equal(t, "hook.callback", publisher.notices[0].Type)
}

func TestRunnerReturnsTheGoCallbackError(t *testing.T) {
	t.Parallel()

	snapshot, workspace := testSnapshot(t, "", "")

	runner, err := New(Options{
		Snapshot:  snapshot,
		Workspace: workspace,
		Callback: func(context.Context, Invocation) (Outcome, error) {
			return Outcome{}, errCallbackFailed
		},
	})
	require.NoError(t, err)

	_, err = runner.Run(context.Background(), Invocation{
		Event: harness.HookEventTurnStart,
	})
	require.ErrorIs(t, err, errCallbackFailed)
}

func TestMatchesInputExistsPointerEscapesAndMissingPaths(t *testing.T) {
	t.Parallel()

	no := false
	yes := true
	input := json.RawMessage(`{"a/b":{"c~d":1},"name":"x"}`)

	tests := []struct {
		name       string
		conditions map[string]harness.HookInputMatch
		want       bool
	}{
		{
			name: "exists false on a missing field",
			conditions: map[string]harness.HookInputMatch{
				"/missing": {Exists: &no},
			},
			want: true,
		},
		{
			name: "exists false on a present field",
			conditions: map[string]harness.HookInputMatch{
				"/name": {Exists: &no},
			},
		},
		{
			name: "exists true on a missing field",
			conditions: map[string]harness.HookInputMatch{
				"/missing": {Exists: &yes},
			},
		},
		{
			name: "slash and tilde escapes",
			conditions: map[string]harness.HookInputMatch{
				"/a~1b/c~0d": {Equals: float64(1)},
			},
			want: true,
		},
		{
			name: "path through a non-object",
			conditions: map[string]harness.HookInputMatch{
				"/name/deeper": {Exists: &yes},
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, test.want, matchesInput(test.conditions, input))
		})
	}
}
