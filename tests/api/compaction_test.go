//go:build integration

package api_test

import (
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	api "github.com/psyb0t/peen/internal/pkg/http/api"
	"github.com/psyb0t/peen/tests/testinfra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	compactionNotesFile      = "compaction-notes.md"
	compactionNotesLineCount = 1500
	compactionContextTokens  = "20000"
	compactionOutputTokens   = "800"
	compactionLargeFirst     = "read the notes file and say one thing about it"
	compactionSmall          = "reply with a short acknowledgement"
	compactionLargeSecond    = "read the notes file again and say another thing"
	compactionWait           = 30 * time.Second
	compactionPoll           = 500 * time.Millisecond
)

func compactionNotesDocument() string {
	var notes strings.Builder

	notes.WriteString("# Notes\n\n")

	for index := range compactionNotesLineCount {
		notes.WriteString("- note " + strconv.Itoa(index) +
			": the fixture service records status label history.\n")
	}

	return notes.String()
}

// A session whose transcript outgrows its context budget gets a stored
// summary of its oldest turns. The record is listed, read by ID, and the model
// run that wrote it is recorded under the compaction stage.
func TestAPICompactsALongSessionAndServesTheRecord(t *testing.T) {
	variant := startAPIVariant(t, testinfra.VariantOptions{
		Environment: map[string]string{
			"PEEN_MAX_CONTEXT_TOKENS":           compactionContextTokens,
			"PEEN_COMPACTION_MAX_OUTPUT_TOKENS": compactionOutputTokens,
			"PEEN_COMPACTION_MODE":              "summarize",
		},
	})
	require.NoError(t, variant.WriteWorkspaceFile(
		t.Context(), compactionNotesFile, []byte(compactionNotesDocument())))

	notesPath := testinfra.ContainerWorkingDirectory + "/" + compactionNotesFile
	sessionID := openVariantSession(t, variant)
	connection := dialVariantSession(t, variant, sessionID)

	readNotes := func(message string) {
		variant.EnableScriptedToolTurn(testinfra.ScriptedToolTurn{
			UserMessage: message,
			Calls: []testinfra.ScriptedToolCall{{
				Name:      "readFile",
				Arguments: map[string]any{"path": notesPath},
			}},
			FinalAnswer: "noted",
		})
	}

	t.Cleanup(variant.DisableScriptedToolTurn)

	readNotes(compactionLargeFirst)
	sendSessionMessage(t, connection, sessionID, compactionLargeFirst)
	readFramesUntilTurnCompleted(t, connection)

	variant.DisableScriptedToolTurn()
	sendSessionMessage(t, connection, sessionID, compactionSmall)
	readFramesUntilTurnCompleted(t, connection)

	readNotes(compactionLargeSecond)
	sendSessionMessage(t, connection, sessionID, compactionLargeSecond)
	readFramesUntilTurnCompleted(t, connection)

	var page api.CompactionPage

	eventually(t, func() bool {
		response := variantSessionRequest(t, variant,
			sessionPath+"/compactions?limit=50", sessionID)
		requireVariantStatus(t, variant, response, http.StatusOK)

		page = decodeResponse[api.CompactionPage](t, response)

		return len(page.Compactions) > 0
	}, compactionWait, compactionPoll,
		"a session over its context budget must compact")

	compaction := page.Compactions[0]
	assert.Equal(t, sessionID, compaction.SessionId)
	assert.NotEmpty(t, compaction.Summary)
	assert.NotEmpty(t, compaction.Model)
	assert.Positive(t, compaction.SourceMessageCount)
	assert.GreaterOrEqual(t, compaction.ToSequence, compaction.FromSequence)

	single := variantSessionRequest(t, variant,
		sessionPath+"/compactions/"+compaction.Id.String(), sessionID)
	requireVariantStatus(t, variant, single, http.StatusOK)
	assert.Equal(t, compaction.Summary,
		decodeResponse[api.Compaction](t, single).Summary)

	runs := variantSessionRequest(t, variant,
		modelRunsPath+"?limit=200&stage=compaction", sessionID)
	requireVariantStatus(t, variant, runs, http.StatusOK)
	assert.NotEmpty(t, decodeResponse[api.ModelRunPage](t, runs).ModelRuns)
}
