package harness

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testHookDocument = `version: 1
preToolUse:
  - name: go-write-gate
    match:
      tool: writeFile
      path: "**/*.go"
      extensions: [".go"]
      root: internal
      input:
        /expectedSha256:
          exists: true
    actions:
      - name: go-rule
        type: inject
        message: Read the Go instructions.
      - type: command
        command: scripts/check-go
        args: ["--strict"]
        environment:
          CHECK_MODE: strict
        timeout: 30s
      - type: emitEvent
        eventType: hook.write.checked
        summary: Go write checked
        data:
          language: go
        delivery: queue
  - match:
      tool: writeFile
    actions:
      - type: deny
        reason: This fixture blocks writes.
postReadFile:
  - actions:
      - type: inject
        message: File read complete.
        when:
          path: "**/*_test.go"
`

func TestResolverDiscoversAdditiveLayeredHooks(t *testing.T) {
	t.Parallel()

	fixture := newResolverFixture(t)
	fixture.writeHook(t, fixture.configRoot, testHookDocument)
	fixture.writeHook(t, fixture.workspace, `version: 1
preToolUse:
  - match:
      tool: writeFile
    actions:
      - type: inject
        message: Workspace hook.
`)

	snapshot := resolveFixture(t, fixture)
	hooks := snapshot.Hooks()

	require.Len(t, hooks, 4)
	assert.Equal(t, HookEventPostReadFile, hooks[0].Event)
	assert.Equal(t, HookEventPreToolUse, hooks[1].Event)
	assert.Equal(t, HookEventPreToolUse, hooks[2].Event)
	assert.Equal(t, HookEventPreToolUse, hooks[3].Event)
	assert.True(t, hooks[0].ConfigLayer)
	assert.True(t, hooks[1].ConfigLayer)
	assert.True(t, hooks[2].ConfigLayer)
	assert.False(t, hooks[3].ConfigLayer)
	assert.Equal(t, 0, hooks[0].Priority)
	assert.Less(t, hooks[1].Priority, hooks[3].Priority)

	firstWrite := hooks[1]
	assert.Equal(t, "go-write-gate", firstWrite.Name)
	assert.Equal(t, "writeFile", firstWrite.Match.Tool)
	assert.Equal(t, "**/*.go", firstWrite.Match.Path)
	assert.Equal(t, []string{".go"}, firstWrite.Match.Extensions)
	assert.Equal(t, "internal", firstWrite.Match.Root)
	require.Contains(t, firstWrite.Match.Input, "/expectedSha256")
	require.NotNil(t, firstWrite.Match.Input["/expectedSha256"].Exists)
	assert.True(t, *firstWrite.Match.Input["/expectedSha256"].Exists)
	require.Len(t, firstWrite.Actions, 3)
	assert.Equal(t, HookActionInject, firstWrite.Actions[0].Type)
	assert.Equal(t, "go-rule", firstWrite.Actions[0].Name)
	assert.Equal(t, HookActionCommand, firstWrite.Actions[1].Type)
	assert.Equal(t, HookActionEmitEvent, firstWrite.Actions[2].Type)
	assert.Equal(t, "scripts/check-go", firstWrite.Actions[1].Command)
	assert.Equal(t, []string{"--strict"}, firstWrite.Actions[1].Args)
	assert.Equal(t, "strict", firstWrite.Actions[1].Environment["CHECK_MODE"])
	assert.Equal(t, "30s", firstWrite.Actions[1].Timeout)

	timeout, err := firstWrite.Actions[1].CommandTimeout()
	require.NoError(t, err)
	assert.Equal(t, 30*time.Second, timeout)
	assert.Equal(t, "hook.write.checked", firstWrite.Actions[2].EventType)
	assert.Equal(t, "go", firstWrite.Actions[2].Data["language"])
	assert.Equal(t, "postReadFile-1", hooks[0].Name)
	assert.Equal(t, "inject-1", hooks[0].Actions[0].Name)

	assert.Contains(t, manifestKinds(snapshot.Manifest()), SourceKindHook)
}

func TestResolverIgnoresMalformedOptionalHookDocuments(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name     string
		document string
	}{
		{
			name: "unknown event",
			document: `version: 1
unknownEvent:
  - actions:
      - type: inject
        message: no
`,
		},
		{
			name: "event is not an action list",
			document: `version: 1
preToolUse:
  actions:
    - type: inject
      message: no
`,
		},
		{
			name: "action has unknown field",
			document: `version: 1
preToolUse:
  - actions:
      - type: inject
        message: no
        surprise: true
`,
		},
		{
			name: "empty action list",
			document: `version: 1
preToolUse:
  - actions: []
`,
		},
		{
			name: "invalid action predicate",
			document: `version: 1
preToolUse:
  - actions:
      - type: inject
        message: no
        when:
          input:
            path:
              exists: true
`,
		},
		{
			name: "invalid regex in a group matcher",
			document: `version: 1
preToolUse:
  - match:
      input:
        /command:
          regex: "rm (-rf"
    actions:
      - type: deny
        reason: Blocked.
`,
		},
		{
			name: "invalid regex in an action predicate",
			document: `version: 1
preToolUse:
  - actions:
      - type: deny
        reason: Blocked.
        when:
          input:
            /command:
              regex: "[unclosed"
`,
		},
		{
			name: "negative command timeout",
			document: `version: 1
preToolUse:
  - actions:
      - type: command
        command: check
        timeout: -1s
`,
		},
		{
			name: "zero command timeout",
			document: `version: 1
preToolUse:
  - actions:
      - type: command
        command: check
        timeout: 0s
`,
		},
		{
			name: "unparsable command timeout",
			document: `version: 1
preToolUse:
  - actions:
      - type: command
        command: check
        timeout: soon
`,
		},
		{
			name: "command timeout without a unit",
			document: `version: 1
preToolUse:
  - actions:
      - type: command
        command: check
        timeout: 30
`,
		},
		{
			name: "emitEvent with a reserved job type",
			document: `version: 1
postToolUse:
  - actions:
      - type: emitEvent
        eventType: job.exited
        summary: forged
`,
		},
		{
			name: "emitEvent with a reserved agent type",
			document: `version: 1
postToolUse:
  - actions:
      - type: emitEvent
        eventType: agent.finished
        summary: forged
`,
		},
		{
			name: "wrong version",
			document: `version: 2
preToolUse:
  - actions:
      - type: inject
        message: no
`,
		},
		{
			name: "inject with message and messageFile",
			document: `version: 1
postReadFile:
  - actions:
      - type: inject
        message: no
        messageFile: rule.md
`,
		},
		{
			name: "inject with neither message nor messageFile",
			document: `version: 1
postReadFile:
  - actions:
      - type: inject
`,
		},
		{
			name: "inject messageFile that is missing",
			document: `version: 1
postReadFile:
  - actions:
      - type: inject
        messageFile: missing.md
`,
		},
		{
			name: "inject messageFile that is empty",
			document: `version: 1
postReadFile:
  - actions:
      - type: inject
        messageFile: empty.md
`,
		},
		{
			name: "path matcher that is not a glob",
			document: `version: 1
postReadFile:
  - match:
      path: "photos [2024/**"
    actions:
      - type: inject
        message: no
`,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			fixture := newResolverFixture(t)
			writeFile(t, filepath.Join(
				fixture.configRoot,
				agentsDirectoryName,
				"empty.md",
			), " \n")
			fixture.writeHook(t, fixture.configRoot, tc.document)

			resolver, err := NewResolver(fixture.configRoot, Limits{})
			require.NoError(t, err)

			snapshot, resolveErr := resolver.Resolve(fixture.workspace)
			require.NoError(t, resolveErr)
			require.Len(t, snapshot.Warnings(), 1)
			assert.Equal(t, SourceKindHook, snapshot.Warnings()[0].Kind)
		})
	}
}

func TestInvalidHookCommandTimeoutWarningNamesTheTimeout(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name    string
		timeout string
		want    string
	}{
		{
			name:    "negative",
			timeout: "-1s",
			want:    `command timeout "-1s" must be positive`,
		},
		{
			name:    "zero",
			timeout: "0s",
			want:    `command timeout "0s" must be positive`,
		},
		{
			name:    "not a duration",
			timeout: "soon",
			want:    `command timeout "soon" must be a Go duration`,
		},
		{
			name:    "no unit",
			timeout: "30",
			want:    `command timeout "30" must be a Go duration`,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			fixture := newResolverFixture(t)
			fixture.writeHook(t, fixture.configRoot, `version: 1
preToolUse:
  - actions:
      - type: command
        command: check
        timeout: `+tc.timeout+`
`)

			resolver, err := NewResolver(fixture.configRoot, Limits{})
			require.NoError(t, err)

			snapshot, resolveErr := resolver.Resolve(fixture.workspace)
			require.NoError(t, resolveErr)

			require.Len(t, snapshot.Warnings(), 1)
			assert.Empty(t, snapshot.Hooks())
			assert.Contains(t, snapshot.Warnings()[0].Reason, tc.want)
		})
	}
}

func TestHookChangeChangesSnapshotHashAndSnapshotRemainsImmutable(t *testing.T) {
	t.Parallel()

	fixture := newResolverFixture(t)
	fixture.writeHook(t, fixture.configRoot, `version: 1
preToolUse:
  - actions:
      - type: inject
        message: First.
`)

	first := resolveFixture(t, fixture)
	mutated := first.Hooks()
	mutated[0].Actions[0].Message = "Mutated."
	assert.Equal(t, "First.", first.Hooks()[0].Actions[0].Message)

	fixture.writeHook(t, fixture.configRoot, `version: 1
preToolUse:
  - actions:
      - type: inject
        message: Second.
`)
	second := resolveFixture(t, fixture)
	assert.NotEqual(t, first.Hash(), second.Hash())
}

// A hook's input conditions must survive the copies Snapshot.Hooks returns.
// Losing them turns a narrow matcher into one that matches every call.
func TestHooksKeepInputConditionsAcrossCopies(t *testing.T) {
	t.Parallel()

	fixture := newResolverFixture(t)
	fixture.writeHook(t, fixture.configRoot, `version: 1
preToolUse:
  - name: no-rm-rf
    match:
      tool: runCommand
      input:
        /command:
          regex: "rm -rf"
    actions:
      - name: block
        type: deny
        reason: Blocked.
        when:
          input:
            /purpose:
              equals: cleanup
`)

	snapshot := resolveFixture(t, fixture)
	hooks := snapshot.Hooks()
	require.Len(t, hooks, 1)

	condition, found := hooks[0].Match.Input["/command"]
	require.True(t, found)
	assert.Equal(t, "rm -rf", condition.Regex)

	when, found := hooks[0].Actions[0].When.Input["/purpose"]
	require.True(t, found)
	assert.Equal(t, "cleanup", when.Equals)

	hooks[0].Match.Input["/command"] = HookInputMatch{Regex: "mutated"}
	assert.Equal(t, "rm -rf", snapshot.Hooks()[0].Match.Input["/command"].Regex)
}

func TestResolverBoundsHookGroups(t *testing.T) {
	t.Parallel()

	fixture := newResolverFixture(t)
	fixture.writeHook(t, fixture.configRoot, `version: 1
preToolUse:
  - actions:
      - type: inject
        message: first
  - actions:
      - type: inject
        message: second
`)

	limits := defaultLimits()
	limits.MaxHooks = 1
	resolver, err := NewResolver(fixture.configRoot, limits)
	require.NoError(t, err)

	_, err = resolver.Resolve(fixture.workspace)
	require.ErrorIs(t, err, ErrResourceLimit)
}

// Users copy the hooks.yaml examples in docs/hooks.md as written, so every
// one has to be a valid hook document.
func TestHooksDocumentExamplesParse(t *testing.T) {
	t.Parallel()

	const (
		hooksDocument = "../../../docs/hooks.md"
		yamlFence     = "```yaml\n"
		fenceEnd      = "```"
		documentStart = "version: 1"
	)

	content, err := os.ReadFile(hooksDocument)
	require.NoError(t, err)

	examples := 0

	for _, block := range strings.Split(string(content), yamlFence)[1:] {
		example, _, closed := strings.Cut(block, fenceEnd)
		require.True(t, closed)

		if !strings.HasPrefix(example, documentStart) {
			continue
		}

		_, err := parseHookDocument(example)
		require.NoError(t, err, example)

		examples++
	}

	assert.Positive(t, examples)
}

func TestInjectMessageFileLoadsIntoTheMessage(t *testing.T) {
	t.Parallel()

	fixture := newResolverFixture(t)
	writeFile(t, filepath.Join(
		fixture.workspace,
		agentsDirectoryName,
		"messages",
		"go.md",
	), "\nUse gofmt.\n")
	absolute := filepath.Join(fixture.root, "shared.md")
	writeFile(t, absolute, "Shared text.")
	fixture.writeHook(t, fixture.workspace, `version: 1
postReadFile:
  - match:
      extensions: [".go"]
    actions:
      - name: relative
        type: inject
        messageFile: messages/go.md
      - name: absolute
        type: inject
        messageFile: `+absolute+`
`)

	snapshot := resolveFixture(t, fixture)
	require.Empty(t, snapshot.Warnings())

	hooks := snapshot.Hooks()
	require.Len(t, hooks, 1)
	require.Len(t, hooks[0].Actions, 2)
	assert.Equal(t, "Use gofmt.", hooks[0].Actions[0].Message)
	assert.Equal(t, "messages/go.md", hooks[0].Actions[0].MessageFile)
	assert.Equal(t, "Shared text.", hooks[0].Actions[1].Message)

	writeFile(t, filepath.Join(
		fixture.workspace,
		agentsDirectoryName,
		"messages",
		"go.md",
	), "Use gofmt and go vet.")

	changed := resolveFixture(t, fixture)
	assert.NotEqual(t, snapshot.Hash(), changed.Hash())
	assert.Equal(t, "Use gofmt and go vet.",
		changed.Hooks()[0].Actions[0].Message)
}

func (f resolverFixture) writeHook(
	t *testing.T,
	directory string,
	content string,
) {
	t.Helper()

	writeFile(
		t,
		filepath.Join(directory, agentsDirectoryName, hooksFileName),
		content,
	)
}
