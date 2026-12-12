package contentblob

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const oldFormatFixture = "testdata/oldFormatDocument.json"

// oldFormat is a document the compactor wrote before objects and the last run
// of an array were moved out, with the blobs it stored: documents like it are
// in databases written by older builds and must still be read.
type oldFormat struct {
	Compacted string            `json:"compacted"`
	Blobs     map[string]string `json:"blobs"`
}

func loadOldFormat(t *testing.T) (oldFormat, map[string][]byte) {
	t.Helper()

	encoded, err := os.ReadFile(oldFormatFixture)
	require.NoError(t, err)

	var fixture oldFormat
	require.NoError(t, json.Unmarshal(encoded, &fixture))

	stored := make(map[string][]byte, len(fixture.Blobs))
	for hash, data := range fixture.Blobs {
		stored[hash] = []byte(data)
	}

	return fixture, stored
}

// oldFormatOriginal rebuilds the document the fixture was compacted from.
func oldFormatOriginal(t *testing.T) []byte {
	t.Helper()

	messages := make([]map[string]string, 0, 80)
	for index := range 80 {
		messages = append(messages, map[string]string{
			"role":       "tool",
			"content":    fmt.Sprintf("result %03d: earlier tool output", index),
			"toolCallId": fmt.Sprintf("call_%03d", index),
		})
	}

	return encode(t, map[string]any{
		"systemPrompt": strings.Repeat("system <tag> & \"quoted\" \\ é\n", 40),
		"messages":     messages,
		"arguments":    json.RawMessage(`{"path":"a.txt",  "mode":"r"}`),
	})
}

func TestExpandReadsADocumentCompactedByTheOlderAlgorithm(t *testing.T) {
	t.Parallel()

	fixture, stored := loadOldFormat(t)
	compacted := []byte(fixture.Compacted)

	require.True(t, IsCompacted(compacted))
	require.NotEmpty(t, References(compacted))
	require.Greater(t, len(stored), 3, "nested runs, not a lone blob")

	for hash, data := range stored {
		require.True(t, ValidBlob(hash, data), "the fixture's blobs are valid")
	}

	expanded, err := Expand(compacted,
		CachedFetch(NewCache(DefaultCacheBytes), memoryFetch(stored)))
	require.NoError(t, err)
	assert.Equal(t, string(oldFormatOriginal(t)), string(expanded))
}

func TestExpandRefusesAnOlderDocumentWhoseBlobIsGone(t *testing.T) {
	t.Parallel()

	fixture, stored := loadOldFormat(t)
	compacted := []byte(fixture.Compacted)

	for _, hash := range References(compacted) {
		partial := map[string][]byte{}

		for key, data := range stored {
			if key != hash {
				partial[key] = data
			}
		}

		_, err := Expand(compacted, memoryFetch(partial))
		require.ErrorIs(t, err, commerr.ErrNotFound)
	}
}

// The same document compacted now is smaller than the older form and reads
// back to the same bytes, so rewriting an old row loses nothing.
func TestCompactRewritesAnOlderDocumentToTheSameBytes(t *testing.T) {
	t.Parallel()

	fixture, _ := loadOldFormat(t)
	original := oldFormatOriginal(t)

	compacted, _ := roundTrip(t, original)

	assert.Less(t, len(compacted), len(fixture.Compacted),
		"the older form kept more of the document inline")
	assert.Less(t, len(compacted), maxInlineContextBytes)
}
