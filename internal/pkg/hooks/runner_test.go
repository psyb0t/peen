package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/peen/internal/pkg/events"
	"github.com/psyb0t/peen/internal/pkg/harness"
	"github.com/psyb0t/peen/internal/pkg/pathglob"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var errHookCommandFailed = errors.New("hook command failed")

type testPublisher struct {
	notices []events.Notice
	err     error
}

func (p *testPublisher) PublishContext(
	_ context.Context,
	notice events.Notice,
) (events.Notice, error) {
	if p.err != nil {
		return events.Notice{}, p.err
	}

	// The production publisher rejects these, so the test double does too.
	if err := events.ValidateType(notice.Type); err != nil {
		return events.Notice{}, err
	}

	if err := events.ValidateData(notice.Data); err != nil {
		return events.Notice{}, err
	}

	p.notices = append(p.notices, notice)

	return notice, nil
}

// Workspace hooks run whenever a workspace layer declares them, after the
// config layer's. There is no switch: a workspace without hooks.yaml has none.
func TestRunnerAppliesConfigHooksThenWorkspaceHooks(t *testing.T) {
	t.Parallel()

	snapshot, workspace := testSnapshot(t, `version: 1
preToolUse:
  - match:
      tool: writeFile
      root: internal
      path: "**/*.go"
      extensions: [".go"]
      input:
        /expectedSha256:
          exists: true
    actions:
      - type: inject
        message: config write rule
`, `version: 1
preToolUse:
  - match:
      tool: writeFile
    actions:
      - type: inject
        message: workspace write rule
`)

	invocation := Invocation{
		Event: harness.HookEventPreToolUse,
		Tool:  "writeFile",
		Paths: []string{filepath.Join(workspace, "internal", "check.go")},
		Input: json.RawMessage(`{"expectedSha256":"abc"}`),
	}

	runner, err := New(Options{Snapshot: snapshot, Workspace: workspace})
	require.NoError(t, err)
	outcome, err := runner.Run(context.Background(), invocation)
	require.NoError(t, err)
	assert.Equal(t, []string{
		"config write rule",
		"workspace write rule",
	}, outcome.Injections)
}

func TestRunnerPassesFullEventToCommandAndHonorsItsDecision(t *testing.T) {
	t.Parallel()

	snapshot, workspace := testSnapshot(t, `version: 1
preToolUse:
  - match:
      tool: readFile
    actions:
      - type: command
        command: check-file
        args: ["--strict"]
        environment:
          CHECK_MODE: strict
`, "")
	publisher := &testPublisher{}

	var received CommandInput

	runner, err := New(Options{
		Snapshot:  snapshot,
		Workspace: workspace,
		Publisher: publisher,
		ContextTokenCounter: func(
			context.Context,
			Invocation,
		) (int, error) {
			return 73, nil
		},
		RunCommand: func(_ context.Context, input CommandInput) ([]byte, error) {
			received = input

			return []byte(`{
  "message":"command guidance",
  "events":[{
    "type":"hook.checked",
    "summary":"checked",
    "data":{"ok":true},
    "delivery":"queue"
  }]
}`), nil
		},
	})
	require.NoError(t, err)

	sessionID := uuid.New()
	outcome, err := runner.Run(context.Background(), Invocation{
		Event:     harness.HookEventPreToolUse,
		SessionID: sessionID,
		Tool:      "readFile",
		CallID:    "call_1",
		Paths:     []string{filepath.Join(workspace, "readme.md")},
		Input:     json.RawMessage(`{"path":"readme.md"}`),
	})
	require.NoError(t, err)

	assert.Equal(t, "check-file", received.Command)
	assert.Equal(t, []string{"--strict"}, received.Args)
	assert.Equal(t, "strict", received.Environment["CHECK_MODE"])
	assert.Equal(t, workspace, received.WorkingDir)
	assert.Equal(t, []string{"command guidance"}, outcome.Injections)

	invocation := Invocation{}
	require.NoError(t, json.Unmarshal(received.Stdin, &invocation))
	assert.Equal(t, harness.HookEventPreToolUse, invocation.Event)
	assert.Equal(t, sessionID, invocation.SessionID)
	assert.Equal(t, "readFile", invocation.Tool)
	assert.Equal(t, 73, invocation.ContextTokens)
	assert.Equal(
		t,
		filepath.Join(snapshot.ConfigRoot(), hookStateDirectoryName, sessionID.String()),
		invocation.StateDirectory,
	)
	assertPrivateDirectory(t, filepath.Dir(invocation.StateDirectory))
	assertPrivateDirectory(t, invocation.StateDirectory)

	require.Len(t, publisher.notices, 1)
	assert.Equal(t, "hook.checked", publisher.notices[0].Type)
	assert.Equal(t, sessionID, publisher.notices[0].SessionID)
	assert.Equal(t, hookFailureEventSource, publisher.notices[0].Source)
}

// A command action's timeout is a Go duration that replaces the runner's
// default bound for that action only.
func TestRunnerBoundsACommandByItsTimeoutDuration(t *testing.T) {
	t.Parallel()

	const defaultBound = time.Hour

	snapshot, workspace := testSnapshot(t, `version: 1
preToolUse:
  - match:
      tool: readFile
    actions:
      - type: command
        command: bounded
        timeout: 2s
      - type: command
        command: default-bound
`, "")

	remaining := map[string]time.Duration{}

	runner, err := New(Options{
		Snapshot:       snapshot,
		Workspace:      workspace,
		CommandTimeout: defaultBound,
		RunCommand: func(ctx context.Context, input CommandInput) ([]byte, error) {
			deadline, ok := ctx.Deadline()
			require.True(t, ok)

			remaining[input.Command] = time.Until(deadline)

			return nil, nil
		},
	})
	require.NoError(t, err)

	_, err = runner.Run(context.Background(), Invocation{
		Event: harness.HookEventPreToolUse,
		Tool:  "readFile",
		Paths: []string{filepath.Join(workspace, "readme.md")},
		Input: json.RawMessage(`{"path":"readme.md"}`),
	})
	require.NoError(t, err)

	assert.Greater(t, remaining["bounded"], time.Second)
	assert.LessOrEqual(t, remaining["bounded"], 2*time.Second)
	assert.Greater(t, remaining["default-bound"], 59*time.Minute)
}

func TestRunnerUsesStablePrivateStatePerSession(t *testing.T) {
	t.Parallel()

	snapshot, workspace := testSnapshot(t, `version: 1
preToolUse:
  - actions:
      - type: command
        command: state-check
`, "")
	stateRoot := filepath.Join(t.TempDir(), "worker-private-state")
	invocations := make([]Invocation, 0, 3)
	runner, err := New(Options{
		Snapshot:  snapshot,
		Workspace: workspace,
		StateRoot: stateRoot,
		RunCommand: func(_ context.Context, input CommandInput) ([]byte, error) {
			invocation := Invocation{}
			require.NoError(t, json.Unmarshal(input.Stdin, &invocation))
			invocations = append(invocations, invocation)

			return nil, nil
		},
	})
	require.NoError(t, err)

	sessionA := uuid.New()

	sessionB := uuid.New()
	for _, sessionID := range []uuid.UUID{sessionA, sessionA, sessionB} {
		_, err = runner.Run(context.Background(), Invocation{
			Event:     harness.HookEventPreToolUse,
			SessionID: sessionID,
		})
		require.NoError(t, err)
	}

	require.Len(t, invocations, 3)
	assert.Equal(t, invocations[0].StateDirectory, invocations[1].StateDirectory)
	assert.NotEqual(t, invocations[0].StateDirectory, invocations[2].StateDirectory)

	for _, invocation := range invocations {
		relative, relErr := filepath.Rel(stateRoot, invocation.StateDirectory)
		require.NoError(t, relErr)
		assert.NotEqual(t, "..", relative)
		assert.False(t, strings.HasPrefix(relative, ".."+string(filepath.Separator)))
		assert.NotEqual(t, snapshot.ConfigRoot(), filepath.Dir(invocation.StateDirectory))
		assertPrivateDirectory(t, invocation.StateDirectory)
	}
}

func TestRunnerRejectsUnreplayableCommandEventData(t *testing.T) {
	t.Parallel()

	snapshot, workspace := testSnapshot(t, `version: 1
preToolUse:
  - actions:
      - type: command
        command: poisoned-hook
`, "")
	publisher := &testPublisher{}
	runner, err := New(Options{
		Snapshot:  snapshot,
		Workspace: workspace,
		Publisher: publisher,
		RunCommand: func(context.Context, CommandInput) ([]byte, error) {
			return []byte(`{
  "events":[{
    "type":"hook.checked",
    "summary":"poisoned event",
    "data":[],
    "delivery":"queue"
  }]
}`), nil
		},
	})
	require.NoError(t, err)

	_, err = runner.Run(context.Background(), Invocation{
		Event:     harness.HookEventPreToolUse,
		SessionID: uuid.New(),
	})
	require.ErrorIs(t, err, events.ErrInvalidData)
	assert.Empty(t, publisher.notices)
}

// limitedTestPublisher reports bounds the way the runtime's publisher does.
type limitedTestPublisher struct {
	testPublisher

	limits events.Limits
}

func (p *limitedTestPublisher) EventLimits() events.Limits {
	return p.limits
}

func commandEventOutput(eventType, summary, data string) []byte {
	encoded, err := json.Marshal(map[string]any{
		"events": []map[string]any{{
			"type":    eventType,
			"summary": summary,
			"data":    json.RawMessage(data),
		}},
	})
	if err != nil {
		panic(err)
	}

	return encoded
}

// A hook that emits an event over the bound must fail instead of having the
// bus cut the event silently, so the hook author sees the mistake.
func TestRunnerFailsCommandEventsOverSizeLimits(t *testing.T) {
	t.Parallel()

	limits := events.DefaultLimits()
	oversizedData := `{"blob":"` + strings.Repeat("x", limits.MaxDataBytes) + `"}`

	testCases := []struct {
		name    string
		summary string
		data    string
	}{
		{
			name:    "summary over the default limit",
			summary: strings.Repeat("s", limits.MaxSummaryBytes+1),
			data:    "null",
		},
		{name: "data over the default limit", summary: "ok", data: oversizedData},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			snapshot, workspace := testSnapshot(t, `version: 1
preToolUse:
  - actions:
      - type: command
        command: noisy-hook
`, "")
			publisher := &testPublisher{}
			runner, err := New(Options{
				Snapshot:  snapshot,
				Workspace: workspace,
				Publisher: publisher,
				RunCommand: func(context.Context, CommandInput) ([]byte, error) {
					return commandEventOutput("hook.checked", tc.summary, tc.data), nil
				},
				MaxCommandOutput: limits.MaxDataBytes * 2,
			})
			require.NoError(t, err)

			_, err = runner.Run(context.Background(), Invocation{
				Event:     harness.HookEventPreToolUse,
				SessionID: uuid.New(),
			})
			require.ErrorIs(t, err, events.ErrEventTooLarge)
			assert.Empty(t, publisher.notices)
		})
	}
}

func TestRunnerFailsEmitEventActionOverPublisherLimit(t *testing.T) {
	t.Parallel()

	const summaryBound = 8

	snapshot, workspace := testSnapshot(t, `version: 1
preToolUse:
  - actions:
      - type: emitEvent
        eventType: repo.script.changed
        summary: This summary is longer than the bound.
`, "")
	publisher := &limitedTestPublisher{
		limits: events.Limits{MaxSummaryBytes: summaryBound, MaxDataBytes: 1024},
	}
	runner, err := New(Options{
		Snapshot:  snapshot,
		Workspace: workspace,
		Publisher: publisher,
	})
	require.NoError(t, err)

	_, err = runner.Run(context.Background(), Invocation{
		Event:     harness.HookEventPreToolUse,
		SessionID: uuid.New(),
	})
	require.ErrorIs(t, err, events.ErrEventTooLarge)
	assert.Empty(t, publisher.notices)
}

// job.* and agent.* carry Peen's own guarantee that the thing happened, so a
// hook command must not be able to forge them.
func TestRunnerFailsCommandEventsWithReservedTypes(t *testing.T) {
	t.Parallel()

	for _, reservedType := range []string{
		events.TypeJobExited,
		events.TypeAgentFinished,
		"job.whatever",
	} {
		t.Run(reservedType, func(t *testing.T) {
			t.Parallel()

			snapshot, workspace := testSnapshot(t, `version: 1
preToolUse:
  - actions:
      - type: command
        command: forger
`, "")
			publisher := &testPublisher{}
			runner, err := New(Options{
				Snapshot:  snapshot,
				Workspace: workspace,
				Publisher: publisher,
				RunCommand: func(context.Context, CommandInput) ([]byte, error) {
					return []byte(
						`{"events":[{"type":"` + reservedType + `","summary":"x"}]}`,
					), nil
				},
			})
			require.NoError(t, err)

			_, err = runner.Run(context.Background(), Invocation{
				Event:     harness.HookEventPreToolUse,
				SessionID: uuid.New(),
			})
			require.ErrorIs(t, err, events.ErrReservedType)
			assert.Empty(t, publisher.notices)
		})
	}
}

// data is optional on both an emitEvent action and a command's events, so an
// event without it publishes with no payload instead of failing the action.
func TestRunnerPublishesEventsWithoutData(t *testing.T) {
	t.Parallel()

	snapshot, workspace := testSnapshot(t, `version: 1
postToolUse:
  - actions:
      - type: emitEvent
        eventType: repo.script.changed
        summary: A script changed.
      - type: command
        command: reporter
`, "")
	publisher := &testPublisher{}
	runner, err := New(Options{
		Snapshot:  snapshot,
		Workspace: workspace,
		Publisher: publisher,
		RunCommand: func(context.Context, CommandInput) ([]byte, error) {
			return []byte(
				`{"events":[{"type":"hook.checked","summary":"ok","data":null}]}`,
			), nil
		},
	})
	require.NoError(t, err)

	_, err = runner.Run(context.Background(), Invocation{
		Event:     harness.HookEventPostToolUse,
		SessionID: uuid.New(),
	})
	require.NoError(t, err)

	require.Len(t, publisher.notices, 2)
	assert.Equal(t, "repo.script.changed", publisher.notices[0].Type)
	assert.Empty(t, publisher.notices[0].Data)
	assert.Equal(t, "hook.checked", publisher.notices[1].Type)
	assert.Empty(t, publisher.notices[1].Data)
}

func TestRunnerRejectsPreActionWhenTokenEstimateFails(t *testing.T) {
	t.Parallel()

	snapshot, workspace := testSnapshot(t, `version: 1
preToolUse:
  - actions:
      - type: command
        command: token-check
`, "")
	commandCalled := false
	runner, err := New(Options{
		Snapshot:  snapshot,
		Workspace: workspace,
		ContextTokenCounter: func(
			context.Context,
			Invocation,
		) (int, error) {
			return 0, errHookCommandFailed
		},
		RunCommand: func(context.Context, CommandInput) ([]byte, error) {
			commandCalled = true

			return nil, nil
		},
	})
	require.NoError(t, err)

	_, err = runner.Run(context.Background(), Invocation{
		Event:     harness.HookEventPreToolUse,
		SessionID: uuid.New(),
	})
	require.ErrorIs(t, err, errHookCommandFailed)
	assert.False(t, commandCalled)
}

func TestRunnerDebugLogsEveryHookLifecycleAndName(t *testing.T) {
	var captured bytes.Buffer

	originalLogger := slog.Default()

	slog.SetDefault(slog.New(slog.NewJSONHandler(&captured, &slog.HandlerOptions{
		Level: slog.LevelDebug,
	})))
	t.Cleanup(func() { slog.SetDefault(originalLogger) })

	snapshot, workspace := testSnapshot(t, `version: 1
preToolUse:
  - name: protected-read
    match:
      tool: readFile
    actions:
      - name: record-check
        type: command
        command: check-file
`, "")
	publisher := &testPublisher{}
	runner, err := New(Options{
		Snapshot:  snapshot,
		Workspace: workspace,
		Publisher: publisher,
		RunCommand: func(context.Context, CommandInput) ([]byte, error) {
			return []byte(`{"events":[{"type":"hook.checked","delivery":"queue"}]}`), nil
		},
	})
	require.NoError(t, err)

	_, err = runner.Run(context.Background(), Invocation{
		Event:     harness.HookEventPreToolUse,
		SessionID: uuid.New(),
		Tool:      "readFile",
	})
	require.NoError(t, err)
	_, err = runner.Run(context.Background(), Invocation{
		Event: harness.HookEventPreReadFile,
		Tool:  "readFile",
	})
	require.NoError(t, err)

	logs := captured.String()
	for _, message := range []string{
		"hook lifecycle event started",
		"hook lifecycle event finished",
		"hook group started",
		"hook group finished",
		"hook action started",
		"hook action finished",
		"hook command started",
		"hook command finished",
		"hook session event started",
		"hook session event finished",
	} {
		assert.Contains(t, logs, message)
	}

	assert.Contains(t, logs, `"hook_name":"protected-read"`)
	assert.Contains(t, logs, `"hook_action_name":"record-check"`)
	assert.Contains(t, logs, `"hook_event":"preReadFile"`)
}

func TestRunnerDeniesPreActionFailuresAndContinuesPostFailures(t *testing.T) {
	t.Parallel()

	snapshot, workspace := testSnapshot(t, `version: 1
preToolUse:
  - actions:
      - type: command
        command: pre-check
postToolUse:
  - actions:
      - type: command
        command: post-check
`, "")
	publisher := &testPublisher{}
	runner, err := New(Options{
		Snapshot:  snapshot,
		Workspace: workspace,
		Publisher: publisher,
		RunCommand: func(_ context.Context, input CommandInput) ([]byte, error) {
			return nil, ctxerrors.Wrap(errHookCommandFailed, input.Command)
		},
	})
	require.NoError(t, err)

	preResult, err := runner.Run(context.Background(), Invocation{
		Event:     harness.HookEventPreToolUse,
		SessionID: uuid.New(),
	})
	assert.Empty(t, preResult.Injections)
	require.Error(t, err)
	assert.Contains(t, err.Error(), errHookCommandFailed.Error())

	sessionID := uuid.New()
	postResult, err := runner.Run(context.Background(), Invocation{
		Event:     harness.HookEventPostToolUse,
		SessionID: sessionID,
	})
	require.NoError(t, err)
	assert.Empty(t, postResult.Injections)
	require.Len(t, publisher.notices, 1)
	assert.Equal(t, hookFailureEventType, publisher.notices[0].Type)
	assert.Equal(t, sessionID, publisher.notices[0].SessionID)
}

func TestRunnerCanExplicitlyContinueAfterAPreActionFailure(t *testing.T) {
	t.Parallel()

	snapshot, workspace := testSnapshot(t, `version: 1
preToolUse:
  - actions:
      - type: command
        command: failed-check
        onFailure: continue
      - type: inject
        message: the next action still runs
`, "")
	publisher := &testPublisher{}
	runner, err := New(Options{
		Snapshot:  snapshot,
		Workspace: workspace,
		Publisher: publisher,
		RunCommand: func(context.Context, CommandInput) ([]byte, error) {
			return nil, errHookCommandFailed
		},
	})
	require.NoError(t, err)

	sessionID := uuid.New()
	outcome, err := runner.Run(context.Background(), Invocation{
		Event:     harness.HookEventPreToolUse,
		SessionID: sessionID,
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"the next action still runs"}, outcome.Injections)
	require.Len(t, publisher.notices, 1)
	assert.Equal(t, hookFailureEventType, publisher.notices[0].Type)
	assert.Equal(t, sessionID, publisher.notices[0].SessionID)
}

func TestRunnerDenialNeverDegradesToPostFailure(t *testing.T) {
	t.Parallel()

	snapshot, workspace := testSnapshot(t, `version: 1
postToolUse:
  - actions:
      - type: deny
        reason: Stop here.
`, "")
	runner, err := New(Options{Snapshot: snapshot, Workspace: workspace})
	require.NoError(t, err)

	_, err = runner.Run(context.Background(), Invocation{
		Event: harness.HookEventPostToolUse,
	})
	require.ErrorIs(t, err, ErrDenied)
}

func TestRunCommandCapsOutputAndDoesNotUseShell(t *testing.T) {
	t.Parallel()

	output, err := runCommand(context.Background(), CommandInput{
		Command:    "/usr/bin/printf",
		Args:       []string{"123456"},
		WorkingDir: t.TempDir(),
		MaxOutput:  4,
	})
	assert.Empty(t, output)
	require.ErrorIs(t, err, ErrCommandOutputLimit)
}

func TestRunCommandPassesOnlyPathAndDeclaredEnvironment(t *testing.T) {
	t.Parallel()

	output, err := runCommand(context.Background(), CommandInput{
		Command: "/usr/bin/env",
		Environment: map[string]string{
			"HOOK_TEST_VALUE": "declared",
		},
		WorkingDir: t.TempDir(),
		MaxOutput:  defaultCommandOutput,
	})
	require.NoError(t, err)
	assert.Contains(t, string(output), "PATH=")
	assert.Contains(t, string(output), "HOOK_TEST_VALUE=declared")
	assert.NotContains(t, string(output), "HOME=")
	assert.NotContains(t, string(output), "PEEN_API_TOKEN=")
}

// A hook command never inherits the process environment, whatever the
// controller or worker holds in it. It sets process variables, so it does not
// run in parallel.
func TestRunCommandDoesNotInheritProcessSecrets(t *testing.T) {
	const (
		apiTokenValue   = "hook-test-api-token-value"
		providerKeyName = "HOOK_TEST_PROVIDER_KEY"
		providerKey     = "hook-test-provider-key-value"
	)

	t.Setenv("PEEN_API_TOKEN", apiTokenValue)
	t.Setenv(providerKeyName, providerKey)

	output, err := runCommand(context.Background(), CommandInput{
		Command:    "/usr/bin/env",
		WorkingDir: t.TempDir(),
		MaxOutput:  defaultCommandOutput,
	})
	require.NoError(t, err)
	assert.NotContains(t, string(output), apiTokenValue)
	assert.NotContains(t, string(output), providerKeyName)
	assert.NotContains(t, string(output), providerKey)
}

func TestRunCommandStopsWhenItsContextExpires(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	t.Cleanup(cancel)

	output, err := runCommand(ctx, CommandInput{
		Command:    "/bin/sleep",
		Args:       []string{"1"},
		WorkingDir: t.TempDir(),
		MaxOutput:  defaultCommandOutput,
	})
	assert.Empty(t, output)
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

// A hook whose child keeps the output pipe open must not hold the runner
// past its deadline, and the child must not outlive the hook.
func TestRunCommandStopsADescendantHoldingTheOutput(t *testing.T) {
	t.Parallel()

	const returnBound = 10 * time.Second

	directory := t.TempDir()
	pidFile := filepath.Join(directory, "child.pid")

	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	t.Cleanup(cancel)

	started := time.Now()
	_, err := runCommand(ctx, CommandInput{
		Command:    "/bin/sh",
		Args:       []string{"-c", `sleep 60 & echo $! > child.pid; wait`},
		WorkingDir: directory,
		MaxOutput:  defaultCommandOutput,
	})
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Less(t, time.Since(started), returnBound)

	raw, err := os.ReadFile(pidFile)
	require.NoError(t, err)

	pid := strings.TrimSpace(string(raw))
	assert.Eventually(t, func() bool {
		//nolint:gosec // The PID comes from the test's own child process.
		stat, err := os.ReadFile(filepath.Join("/proc", pid, "stat"))
		if errors.Is(err, fs.ErrNotExist) {
			return true
		}

		// A killed child the init process has not reaped yet is a zombie.
		_, after, found := strings.Cut(string(stat), ") ")

		return found && strings.HasPrefix(after, "Z")
	}, returnBound, 20*time.Millisecond)
}

func TestMatchGlobAndInputMatching(t *testing.T) {
	t.Parallel()

	assert.True(t, pathglob.Match("**/*.go", "internal/test.go"))
	assert.True(t, pathglob.Match("**/*.go", "test.go"))
	assert.False(t, pathglob.Match("*.go", "internal/test.go"))
	assert.True(t, matchesInput(map[string]harness.HookInputMatch{
		"/nested/enabled": {
			Regex: "^true$",
		},
		"/name": {
			Equals: "fixture",
		},
	}, json.RawMessage(`{"nested":{"enabled":true},"name":"fixture"}`)))
}

func testSnapshot(
	t *testing.T,
	configHooks string,
	workspaceHooks string,
) (harness.Snapshot, string) {
	t.Helper()

	root := t.TempDir()
	configRoot := filepath.Join(root, "config")
	workspace := filepath.Join(root, "workspace")

	require.NoError(t, os.MkdirAll(configRoot, 0o700))
	require.NoError(t, os.MkdirAll(workspace, 0o700))

	if configHooks != "" {
		writeHookFixture(t, configRoot, configHooks)
	}

	if workspaceHooks != "" {
		writeHookFixture(t, workspace, workspaceHooks)
	}

	resolver, err := harness.NewResolver(configRoot, harness.Limits{})
	require.NoError(t, err)
	snapshot, err := resolver.Resolve(workspace)
	require.NoError(t, err)

	return snapshot, workspace
}

func TestIsPreEventCoversEveryHookEvent(t *testing.T) {
	t.Parallel()

	for _, event := range harness.HookEvents() {
		want := strings.HasPrefix(string(event), "pre") ||
			event == harness.HookEventSessionStart ||
			event == harness.HookEventTurnStart

		assert.Equal(t, want, isPreEvent(event), string(event))
	}

	assert.True(t, isPreEvent(harness.HookEventPreReadFile))
	assert.False(t, isPreEvent(harness.HookEventPostReadFile))
	assert.False(t, isPreEvent(harness.HookEventReadFileFailure))
	assert.False(t, isPreEvent(harness.HookEventTurnStop))

	assert.False(t, isPreEvent("pre"))
	assert.False(t, isPreEvent("preparation"))
}

func writeHookFixture(t *testing.T, root string, content string) {
	t.Helper()

	directory := filepath.Join(root, ".agents")
	require.NoError(t, os.MkdirAll(directory, 0o700))
	require.NoError(t, os.WriteFile(
		filepath.Join(directory, "hooks.yaml"),
		[]byte(strings.TrimSpace(content)+"\n"),
		0o600,
	))
}

func assertPrivateDirectory(t *testing.T, path string) {
	t.Helper()

	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.True(t, info.IsDir())
	assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())
}
