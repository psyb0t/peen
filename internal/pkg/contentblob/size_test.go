package contentblob

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	builtinToolsFixture = "testdata/builtinTools.json"

	// maxInlineContextBytes is the most a saved copy of a short conversation
	// context may keep inline, whatever the tools and the output schema weigh.
	maxInlineContextBytes = 1 << 10

	// maxNewBytesPerAppend bounds the blob bytes one more round of messages
	// may add to a history of any length: the changed tail run of each level,
	// at worst a run cut by maxRunElements, and the one short blob that holds
	// the context's own fields.
	maxNewBytesPerAppend = 16 << 10

	// maxStaleBlobsPerAppend bounds how many blobs of the previous copy the
	// next copy no longer names: the tails that changed, one per level.
	maxStaleBlobsPerAppend = 8

	growthRounds = 200
)

var referenceHashPattern = regexp.MustCompile(
	`\\u003Cpeen-blob\\u003E":"([0-9a-f]{64})"`,
)

type realisticToolCall struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

type realisticMessage struct {
	Role       string              `json:"role"`
	Content    string              `json:"content,omitempty"`
	ToolCalls  []realisticToolCall `json:"toolCalls,omitempty"`
	ToolCallID string              `json:"toolCallId,omitempty"`
}

type realisticRoot struct {
	OutputSchema json.RawMessage `json:"outputSchema,omitempty"`
	Version      int             `json:"version"`
	SessionID    string          `json:"sessionId"`
	TurnID       string          `json:"turnId"`
	RootAgent    string          `json:"rootAgent"`
	Message      string          `json:"message"`
	Workspace    string          `json:"workspace"`
	Model        string          `json:"model"`
	SystemPrompt string          `json:"systemPrompt"`
}

type realisticObservation struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int    `json:"size"`
}

type realisticRuntime struct {
	Directory    map[string]string      `json:"directory"`
	Observations []realisticObservation `json:"observations"`
}

// realisticContext has the shape of the agent's saved workflow conversation:
// a few messages, the tool definitions as objects of short schema strings, the
// root bootstrap with its output schema, and the runtime state.
type realisticContext struct {
	ModelReference      string             `json:"modelReference"`
	SystemPrompt        string             `json:"systemPrompt"`
	Messages            []realisticMessage `json:"messages"`
	Tools               json.RawMessage    `json:"tools"`
	MaxContextTokens    int                `json:"maxContextTokens"`
	OutputReserveTokens int                `json:"outputReserveTokens"`
	ReasoningEffort     string             `json:"reasoningEffort"`
	Usage               map[string]int     `json:"usage"`
	Cost                float64            `json:"cost"`
	ReasoningParts      []string           `json:"reasoningParts,omitempty"`
	Runtime             *realisticRuntime  `json:"runtime,omitempty"`
	Root                *realisticRoot     `json:"root,omitempty"`
	Limits              map[string]int     `json:"limits,omitempty"`
}

const outputSchema = `{"type":"object","properties":{` +
	`"summary":{"type":"string","description":"One paragraph on what was done."},` +
	`"files":{"type":"array","items":{"type":"object","properties":{` +
	`"path":{"type":"string","description":"Path of a changed file."},` +
	`"change":{"type":"string","enum":["added","modified","removed"]}},` +
	`"required":["path","change"],"additionalProperties":false}},` +
	`"confidence":{"type":"number","description":"Between 0 and 1."},` +
	`"followUps":{"type":"array","items":{"type":"string"}}},` +
	`"required":["summary","files"],"additionalProperties":false}`

// hashesNamedIn finds the references in data with a pattern of its own, so a
// fault in the package's reference scanner cannot hide itself.
func hashesNamedIn(data []byte) []string {
	var (
		hashes []string
		seen   = map[string]bool{}
	)

	for _, match := range referenceHashPattern.FindAllSubmatch(data, -1) {
		hash := string(match[1])
		if seen[hash] {
			continue
		}

		seen[hash] = true

		hashes = append(hashes, hash)
	}

	return hashes
}

func builtinTools(t *testing.T) json.RawMessage {
	t.Helper()

	tools, err := os.ReadFile(builtinToolsFixture)
	require.NoError(t, err)

	tools = bytes.TrimSpace(tools)
	require.True(t, json.Valid(tools))

	return tools
}

func shortConversation(rounds int) []realisticMessage {
	messages := make([]realisticMessage, 0, 1+2*rounds)
	messages = append(messages, realisticMessage{
		Role: "user", Content: "Rename the helper and run the tests.",
	})

	for round := range rounds {
		messages = append(messages,
			realisticMessage{
				Role: "assistant", Content: fmt.Sprintf("Step %d.", round),
				ToolCalls: []realisticToolCall{{
					ID:   fmt.Sprintf("call_%03d", round),
					Name: "readFile",
					Arguments: json.RawMessage(fmt.Sprintf(
						`{"path":"pkg/file%03d.go","offset":%d}`,
						round, round)),
				}},
			},
			realisticMessage{
				Role:       "tool",
				ToolCallID: fmt.Sprintf("call_%03d", round),
				Content: fmt.Sprintf("file %03d: %s", round,
					strings.Repeat("x", round%5*60)),
			},
		)
	}

	return messages
}

func buildContext(
	t *testing.T,
	tools json.RawMessage,
	messages []realisticMessage,
) []byte {
	t.Helper()

	return encode(t, realisticContext{
		ModelReference:      "provider/model-name",
		SystemPrompt:        "You work inside one workspace. Keep answers short.",
		Messages:            messages,
		Tools:               tools,
		MaxContextTokens:    200000,
		OutputReserveTokens: 8192,
		ReasoningEffort:     "medium",
		Usage:               map[string]int{"inputTokens": 12345, "outputTokens": 678},
		Cost:                0.0123,
		ReasoningParts:      []string{"plan the rename", "check the tests"},
		Runtime: &realisticRuntime{
			Directory: map[string]string{"path": "/workspace/project"},
			Observations: []realisticObservation{
				{Path: "/workspace/project/main.go", SHA256: strings.Repeat("ab", 32), Size: 1234},
				{Path: "/workspace/project/util.go", SHA256: strings.Repeat("cd", 32), Size: 987},
			},
		},
		Root: &realisticRoot{
			OutputSchema: json.RawMessage(outputSchema),
			Version:      3,
			SessionID:    "5f0c1c64-0000-4000-8000-000000000001",
			TurnID:       "5f0c1c64-0000-4000-8000-000000000002",
			RootAgent:    "coder",
			Message:      "Rename the helper and run the tests.",
			Workspace:    "/workspace/project",
			Model:        "provider/model-name",
			SystemPrompt: "You work inside one workspace. Keep answers short.",
		},
		Limits: map[string]int{"maxRounds": 200, "maxChildren": 8},
	})
}

// A saved step carries the whole conversation context, a few messages with the
// tool definitions and the output schema. Those are objects of short strings,
// which the compactor used to leave inline in every copy.
func TestCompactShrinksARealisticContextToAReference(t *testing.T) {
	t.Parallel()

	tools := builtinTools(t)
	raw := buildContext(t, tools, shortConversation(2))
	require.Greater(t, len(raw), 16<<10, "the tools alone are about 17 KiB")

	compacted, stored := roundTrip(t, raw)

	blobBytes := 0
	for _, data := range stored {
		blobBytes += len(data)
	}

	t.Logf("raw %d bytes, compacted %d bytes inline, %d blobs of %d bytes",
		len(raw), len(compacted), len(stored), blobBytes)

	assert.Less(t, len(compacted), maxInlineContextBytes,
		"a copy of a short context must be a reference or two")
	assert.NotEmpty(t, References(compacted))
}

// The same context saved twice, as the input, the output and the context of
// one step, costs the second copy only its reference.
func TestCompactStoresACopyOfAContextOnce(t *testing.T) {
	t.Parallel()

	raw := buildContext(t, builtinTools(t), shortConversation(2))

	first, firstBlobs := Compact(raw)
	second, secondBlobs := Compact(raw)

	assert.Equal(t, string(first), string(second))
	assert.Equal(t, firstBlobs, secondBlobs)

	known := map[string]bool{}
	for _, blob := range firstBlobs {
		known[blob.Hash] = true
	}

	for _, blob := range secondBlobs {
		assert.True(t, known[blob.Hash], "no blob the first copy lacked")
	}
}

type growthStep struct {
	inline   int
	newBytes int
	newBlobs int
	stale    int
}

// growHistory saves the context after each round of one assistant and one tool
// message and reports, per round, what that copy cost on top of what earlier
// copies had already stored.
func growHistory(t *testing.T, rounds int) []growthStep {
	t.Helper()

	tools := builtinTools(t)
	stored := map[string][]byte{}
	steps := make([]growthStep, 0, rounds)

	var previous map[string]bool

	for round := 1; round <= rounds; round++ {
		raw := buildContext(t, tools, shortConversation(round))

		compacted, blobs := Compact(raw)
		step := growthStep{inline: len(compacted)}
		current := map[string]bool{}

		for _, blob := range blobs {
			current[blob.Hash] = true

			if _, known := stored[blob.Hash]; known {
				continue
			}

			step.newBytes += len(blob.Data)
			step.newBlobs++
		}

		for hash := range previous {
			if !current[hash] {
				step.stale++
			}
		}

		storeBlobs(stored, blobs)

		expanded, err := Expand(compacted, memoryFetch(stored))
		require.NoError(t, err)
		require.Equal(t, string(raw), string(expanded))

		previous = current
		steps = append(steps, step)
	}

	return steps
}

// Appending messages to the end of a history must add only the changed tail:
// a few small blobs per round, however long the history already is, with every
// earlier run of messages shared with the previous copy.
func TestCompactAddsOnlyABoundedTailPerAppendedRound(t *testing.T) {
	t.Parallel()

	steps := growHistory(t, growthRounds)

	var (
		earlyBytes, lateBytes   int
		mostNewBytes, mostStale int
		mostNewBlobs            int
		mostInline              int
	)

	for index, step := range steps {
		mostInline = max(mostInline, step.inline)

		// The first rounds have no earlier copy to share with.
		if index < growthRounds/10 {
			continue
		}

		mostNewBytes = max(mostNewBytes, step.newBytes)
		mostNewBlobs = max(mostNewBlobs, step.newBlobs)
		mostStale = max(mostStale, step.stale)

		switch {
		case index < growthRounds/2:
			earlyBytes += step.newBytes
		default:
			lateBytes += step.newBytes
		}
	}

	t.Logf("most new bytes per round %d, most new blobs %d, "+
		"most stale blobs %d, most inline %d",
		mostNewBytes, mostNewBlobs, mostStale, mostInline)

	assert.Less(t, mostInline, maxInlineContextBytes)
	assert.Less(t, mostNewBytes, maxNewBytesPerAppend)
	assert.LessOrEqual(t, mostStale, maxStaleBlobsPerAppend,
		"only the tail of each level changes when a round is appended")

	// Early rounds cover 10 to 100 messages and late rounds 100 to 200 of
	// them, so a cost that grew with the history would double.
	earlyAverage := earlyBytes / (growthRounds/2 - growthRounds/10)
	lateAverage := lateBytes / (growthRounds / 2)

	assert.Less(t, lateAverage, earlyAverage*3/2,
		"the bytes a round adds must not grow with the history")
}

// A history that grew by one round names the same blobs as before for every
// closed run of its messages.
func TestCompactReusesEveryClosedRunOfAGrowingHistory(t *testing.T) {
	t.Parallel()

	tools := builtinTools(t)

	hashesAt := func(rounds int) map[string]bool {
		_, blobs := Compact(buildContext(t, tools, shortConversation(rounds)))

		hashes := make(map[string]bool, len(blobs))
		for _, blob := range blobs {
			hashes[blob.Hash] = true
		}

		return hashes
	}

	before := hashesAt(150)
	after := hashesAt(151)

	shared := 0

	for hash := range before {
		if after[hash] {
			shared++
		}
	}

	assert.Greater(t, shared, len(before)-maxStaleBlobsPerAppend-1)
	assert.Greater(t, len(before), 20, "the history is stored as many runs")
}

// References names every hash the compacted document holds directly, and
// every stored blob is reachable from them.
func TestReferencesNamesEveryDirectHashAndReachesEveryBlob(t *testing.T) {
	t.Parallel()

	raw := buildContext(t, builtinTools(t), shortConversation(60))
	compacted, blobs := Compact(raw)

	direct := References(compacted)
	require.NotEmpty(t, direct)

	assert.Equal(t, hashesNamedIn(compacted), direct)

	byHash := map[string][]byte{}
	for _, blob := range blobs {
		byHash[blob.Hash] = blob.Data
	}

	reached := map[string]bool{}
	queue := append([]string(nil), direct...)

	for len(queue) > 0 {
		hash := queue[0]
		queue = queue[1:]

		if reached[hash] {
			continue
		}

		reached[hash] = true

		data, stored := byHash[hash]
		require.True(t, stored, "a named hash is a blob Compact returned")

		queue = append(queue, hashesNamedIn(data)...)
	}

	assert.Len(t, reached, len(byHash), "no blob is stored without a name")
}
