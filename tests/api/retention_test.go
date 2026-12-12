//go:build integration

package api_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	api "github.com/psyb0t/peen/internal/pkg/http/api"
	"github.com/psyb0t/peen/internal/pkg/session"
	"github.com/psyb0t/peen/tests/testinfra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

const (
	// The variant prunes every execution older than a second, and its first
	// pass runs one interval after the start, long enough that the test
	// finishes its setup first.
	retentionExecutionSetting = "1s"
	retentionIntervalSetting  = "75s"

	retentionTurnCount        = 3
	retentionTurnEndWait      = 5 * time.Second
	retentionTurnEndTick      = 100 * time.Millisecond
	retentionPassWait         = 4 * time.Minute
	retentionPassTick         = 3 * time.Second
	retentionLegacyDeltaCount = 300
	retentionStateDirectory   = "/var/tmp/peen-state"
	retentionPeenDatabase     = "peen.db"
	retentionWorkflowDatabase = "workflows.db"

	retentionTurnMessage = "retention turn %d"
	retentionTurnCommand = "echo retention-step-%d"
	retentionTurnPurpose = "leave a step for retention to prune"
	retentionTurnAnswer  = "retention turn %d is done"
	retentionNextMessage = "inspect the executions after the retention pass"
	retentionNextAnswer  = "the pruned executions were inspected"
	retentionPassRecord  = "retention pass"

	retentionFeedPageLimit = 50
)

// retentionInsertLegacyDeltas copies the first ended turn's identity into
// streamed frame rows, the way a database written before turns deleted their
// own frames holds them.
const retentionInsertLegacyDeltas = `
WITH RECURSIVE n(i) AS (
  SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < %d
), base AS (
  SELECT e.session_id, e.turn_id, e.request_id, e.created_at,
         (SELECT MAX(sequence) FROM events
          WHERE session_id = e.session_id) AS top_sequence,
         (SELECT MAX(feed_sequence) FROM events
          WHERE session_id = e.session_id) AS top_feed
  FROM events AS e
  WHERE e.turn_id = (SELECT id FROM turns WHERE state <> 'running'
                     ORDER BY id LIMIT 1)
  ORDER BY e.sequence LIMIT 1
)
INSERT INTO events (id, session_id, turn_id, sequence, feed_sequence,
                    request_id, event_type, payload_json, created_at)
SELECT lower(hex(randomblob(4)) || '-' || hex(randomblob(2)) || '-4' ||
             substr(hex(randomblob(2)), 2) || '-a' ||
             substr(hex(randomblob(2)), 2) || '-' || hex(randomblob(6))),
       base.session_id, base.turn_id,
       base.top_sequence + n.i, base.top_feed + n.i, base.request_id,
       'content_block_delta',
       '{"type":"content_block_delta","index":0,'
       || '"delta":{"type":"text_delta","text":"legacy delta text"}}',
       base.created_at
FROM base, n;`

// retentionState is what one consistent read of the variant's files shows.
type retentionState struct {
	activities         int
	executionEvents    int
	streamedFrames     int
	executions         int
	workflowInstances  int
	workflowHistory    int
	workflowAttributes int
	pages              int
	freePages          int
	fileBytes          int64
}

// A controller with a short execution retention prunes what its runner finds
// on the first pass: the step data, events and workflow rows of finished
// executions and the streamed frames of ended turns. The executions stay
// readable, transcripts and the feed are intact, a new turn still runs, and
// the database file shrinks.
func TestAPIRetentionPassPrunesFinishedExecutionsAndShrinksTheFiles(
	t *testing.T,
) {
	variant := startAPIVariant(t, testinfra.VariantOptions{
		Environment: map[string]string{
			"PEEN_EXECUTION_RETENTION": retentionExecutionSetting,
			"PEEN_RETENTION_INTERVAL":  retentionIntervalSetting,
		},
	})
	logVariantOnFailure(t, variant)

	sessionID := openVariantSession(t, variant)
	connection := dialVariantSession(t, variant, sessionID)

	for turn := 1; turn <= retentionTurnCount; turn++ {
		runRetentionTurn(t, variant, connection, sessionID, turn)
	}

	// The turn end deletes the frames right after the client sees the
	// terminal frame, so the check waits a moment, far less than a pass.
	eventually(t, func() bool {
		return readRetentionState(t, variant).streamedFrames == 0
	}, retentionTurnEndWait, retentionTurnEndTick,
		"the ended turns left streamed frames")

	t.Logf("state after the turns: %+v", readRetentionState(t, variant))

	insertLegacyDeltas(t, variant)

	before := readRetentionState(t, variant)
	require.Positive(t, before.activities, "the turns left steps")
	require.Positive(t, before.executionEvents, "the turns left events")
	require.GreaterOrEqual(t, before.streamedFrames,
		retentionLegacyDeltaCount, "the legacy frames are in place")
	require.Positive(t, before.workflowInstances, "the turns left workflows")
	require.Positive(t, before.executions)
	requireNoRetentionPassYet(t, variant)

	var (
		after    retentionState
		reported retentionState
	)

	eventually(t, func() bool {
		after = readRetentionState(t, variant)

		if after != reported {
			t.Logf("state of the files: %+v", after)

			reported = after
		}

		return after.activities == 0 && after.executionEvents == 0 &&
			after.streamedFrames == 0 && after.workflowInstances == 0 &&
			after.freePages == 0
	}, retentionPassWait, retentionPassTick,
		"the retention pass did not clear the old executions")

	assert.Equal(t, before.executions, after.executions,
		"the executions rows stay")
	assert.Zero(t, after.workflowHistory)
	assert.Zero(t, after.workflowAttributes)
	assert.Less(t, after.pages, before.pages,
		"the freed pages left the file")
	assert.Less(t, after.fileBytes, before.fileBytes)

	assertRetentionReadsStillWork(t, variant, sessionID)
	assertRetentionMetrics(t, variant, before)
	assertRetentionPassLogged(t, variant)
}

func runRetentionTurn(
	t *testing.T,
	variant *testinfra.Infra,
	connection *websocket.Conn,
	sessionID uuid.UUID,
	turn int,
) {
	t.Helper()

	message := fmt.Sprintf(retentionTurnMessage, turn)

	variant.EnableScriptedToolTurn(testinfra.ScriptedToolTurn{
		UserMessage: message,
		Calls: []testinfra.ScriptedToolCall{{
			Name: "runCommand",
			Arguments: map[string]any{
				"command": fmt.Sprintf(retentionTurnCommand, turn),
				"purpose": retentionTurnPurpose,
			},
		}},
		FinalAnswer: fmt.Sprintf(retentionTurnAnswer, turn),
	})
	t.Cleanup(variant.DisableScriptedToolTurn)

	sendSessionMessage(t, connection, sessionID, message)
	readFramesUntilTurnCompleted(t, connection)
}

func insertLegacyDeltas(t *testing.T, variant *testinfra.Infra) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), requestTimeout)
	defer cancel()

	code, output, err := variant.App.Exec(ctx, []string{
		"sqlite3",
		retentionStateDirectory + "/" + retentionPeenDatabase,
		fmt.Sprintf(retentionInsertLegacyDeltas, retentionLegacyDeltaCount),
	})
	require.NoError(t, err)

	text, err := io.ReadAll(output)
	require.NoError(t, err)
	require.Zero(t, code, "inserting legacy frames failed: %s", text)
}

// retentionSnapshot opens a consistent copy of one of the variant's database
// files, read only.
func retentionSnapshot(
	t *testing.T,
	variant *testinfra.Infra,
	name string,
) (*sql.DB, int64) {
	t.Helper()

	directory := t.TempDir()

	ctx, cancel := context.WithTimeout(t.Context(), requestTimeout)
	defer cancel()

	require.NoError(t, variant.SnapshotStateDatabase(ctx, directory, name))

	file := filepath.Join(directory, name)

	info, err := os.Stat(file)
	require.NoError(t, err)

	database, err := sql.Open("sqlite", "file:"+file+"?mode=ro")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, database.Close()) })

	return database, info.Size()
}

func retentionCount(t *testing.T, database *sql.DB, query string) int {
	t.Helper()

	var count int

	require.NoError(t, database.QueryRowContext(t.Context(), query).
		Scan(&count), query)

	return count
}

func readRetentionState(
	t *testing.T,
	variant *testinfra.Infra,
) retentionState {
	t.Helper()

	sessions, size := retentionSnapshot(t, variant, retentionPeenDatabase)
	workflows, _ := retentionSnapshot(t, variant, retentionWorkflowDatabase)

	return retentionState{
		activities: retentionCount(t, sessions,
			"SELECT COUNT(*) FROM execution_activities"),
		executionEvents: retentionCount(t, sessions,
			"SELECT COUNT(*) FROM execution_events"),
		streamedFrames: retentionCount(t, sessions,
			"SELECT COUNT(*) FROM events WHERE event_type IN "+
				"('content_block_start','content_block_delta',"+
				"'content_block_stop')"),
		executions: retentionCount(t, sessions,
			"SELECT COUNT(*) FROM executions"),
		workflowInstances: retentionCount(t, workflows,
			"SELECT COUNT(*) FROM instances"),
		workflowHistory: retentionCount(t, workflows,
			"SELECT COUNT(*) FROM history"),
		workflowAttributes: retentionCount(t, workflows,
			"SELECT COUNT(*) FROM attributes"),
		pages:     retentionCount(t, sessions, "PRAGMA page_count"),
		freePages: retentionCount(t, sessions, "PRAGMA freelist_count"),
		fileBytes: size,
	}
}

// requireNoRetentionPassYet fails the test, with the reason, when the first
// pass ran before the legacy frames were in place.
func requireNoRetentionPassYet(t *testing.T, variant *testinfra.Infra) {
	t.Helper()

	logs, err := variant.AppLogs(t.Context())
	require.NoError(t, err)
	require.NotContains(t, logs, retentionPassRecord,
		"the first pass ran before the test set up its data: raise the "+
			"interval or speed up the turns")
}

func assertRetentionPassLogged(t *testing.T, variant *testinfra.Infra) {
	t.Helper()

	logs, err := variant.AppLogs(t.Context())
	require.NoError(t, err)

	assert.Contains(t, logs, retentionPassRecord)
	assert.NotContains(t, logs, "retention step failed")
}

// assertRetentionReadsStillWork reads what the pass must leave readable:
// the transcript, the feed across the deleted frames, the execution read
// tools, and a new turn.
func assertRetentionReadsStillWork(
	t *testing.T,
	variant *testinfra.Infra,
	sessionID uuid.UUID,
) {
	t.Helper()

	messages := variantMessages(t, variant, sessionID)
	contents := userMessageContents(messages)

	for turn := 1; turn <= retentionTurnCount; turn++ {
		assert.Contains(t, contents, fmt.Sprintf(retentionTurnMessage, turn))
	}

	assertRetentionFeedPages(t, variant, sessionID)
	runRetentionInspectionTurn(t, variant, sessionID)
}

func assertRetentionFeedPages(
	t *testing.T,
	variant *testinfra.Infra,
	sessionID uuid.UUID,
) {
	t.Helper()

	var (
		cursor int64
		last   int64
		seen   int
	)

	for {
		response := variantSessionRequest(t, variant,
			sessionFeedPath+"?cursor="+strconv.FormatInt(cursor, 10)+
				"&limit="+strconv.Itoa(retentionFeedPageLimit), sessionID)
		requireVariantStatus(t, variant, response, http.StatusOK)

		page := decodeResponse[api.FeedPage](t, response)

		for _, frame := range page.Items {
			assert.Greater(t, frame.Sequence, last,
				"the feed stays ordered across the deleted frames")
			assert.NotContains(t, frame.Type, "content_block_")

			last = frame.Sequence
			seen++
		}

		if !page.HasMore {
			break
		}

		cursor = page.NextCursor
	}

	assert.Positive(t, seen, "the feed still holds the turns' other frames")
}

// A turn after the pass runs, and the execution tools read the pruned
// executions: they are still listed, and reading their events returns an empty
// page instead of an error.
func runRetentionInspectionTurn(
	t *testing.T,
	variant *testinfra.Infra,
	sessionID uuid.UUID,
) {
	t.Helper()

	connection := dialVariantSession(t, variant, sessionID)

	pickExecution := func(results []string) map[string]any {
		var page session.ExecutionPage

		target := uuid.Nil
		if len(results) > 0 {
			err := json.Unmarshal([]byte(results[0]), &page)
			if err == nil && len(page.Items) > 0 {
				target = page.Items[0].ID
			}
		}

		return map[string]any{
			"executionId": target, "part": "events", "limit": 5,
		}
	}

	variant.EnableScriptedToolTurn(testinfra.ScriptedToolTurn{
		UserMessage: retentionNextMessage, FinalAnswer: retentionNextAnswer,
		Calls: []testinfra.ScriptedToolCall{
			{
				Name: "searchExecutions",
				Arguments: map[string]any{
					"state": "completed", "limit": retentionTurnCount,
				},
			},
			{Name: "readExecution", ArgumentsFrom: pickExecution},
		},
	})
	t.Cleanup(variant.DisableScriptedToolTurn)

	sendSessionMessage(t, connection, sessionID, retentionNextMessage)
	readFramesUntilTurnCompleted(t, connection)

	results := map[string]api.Message{}

	for _, message := range variantMessages(t, variant, sessionID) {
		if message.Role == api.MessageRoleTool && message.ToolCallId != nil {
			results[*message.ToolCallId] = message
		}
	}

	search, found := results[testinfra.ScriptedCallID(0)]
	require.True(t, found, "the search result was stored")
	assert.False(t, search.IsError != nil && *search.IsError, search.Content)

	var page session.ExecutionPage

	require.NoError(t, json.Unmarshal(
		[]byte(toolOutputText(t, search.Content)), &page))
	assert.NotEmpty(t, page.Items, "the pruned executions are still listed")

	read, found := results[testinfra.ScriptedCallID(1)]
	require.True(t, found, "the read result was stored")
	assert.False(t, read.IsError != nil && *read.IsError, read.Content)

	assert.Contains(t, userMessageContents(
		variantMessages(t, variant, sessionID)), retentionNextMessage)
}

var retentionMetricPattern = regexp.MustCompile(
	`peen_retention_removed_total\{[^}]*kind="([A-Za-z]+)"[^}]*\} ([0-9.e+]+)`)

// assertRetentionMetrics scrapes the variant's counters, which count what the
// pass removed.
func assertRetentionMetrics(
	t *testing.T,
	variant *testinfra.Infra,
	before retentionState,
) {
	t.Helper()

	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
		variant.MetricsURL("/metrics"), nil)
	require.NoError(t, err)

	response, err := variant.HTTPClient().Do(request)
	require.NoError(t, err)

	defer func() { require.NoError(t, response.Body.Close()) }()

	scraped, err := io.ReadAll(response.Body)
	require.NoError(t, err)

	counted := map[string]float64{}

	for _, match := range retentionMetricPattern.FindAllStringSubmatch(
		string(scraped), -1) {
		value, err := strconv.ParseFloat(match[2], 64)
		require.NoError(t, err)

		counted[match[1]] = value
	}

	assert.GreaterOrEqual(t, counted["turnDelta"],
		float64(retentionLegacyDeltaCount))
	assert.GreaterOrEqual(t, counted["execution"], float64(before.executions))
	assert.GreaterOrEqual(t, counted["activity"], float64(before.activities))
	assert.GreaterOrEqual(t, counted["event"], float64(before.executionEvents))
	assert.Positive(t, counted["workflowExecution"])
	assert.Positive(t, counted["vacuumPage"])
	assert.Contains(t, string(scraped),
		`peen_database_file_bytes{file="sessions"}`)
}
