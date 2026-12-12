package session

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/peen/internal/pkg/contentblob"
	"github.com/psyb0t/peen/internal/pkg/db"
	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	finalOutputPhrase     = "uniqueFinalOutputPhrase"
	absentSearchPhrase    = "neverStoredAnywherePhrase"
	pausedReasonLabel     = "pausedReason"
	compactedSizeFraction = 4
)

// largeTestMessages is a message list whose assistant messages repeat one long
// text, the way a model run's response messages repeat the conversation.
func largeTestMessages(t *testing.T, label string) string {
	t.Helper()

	text := strings.Repeat(label+" long assistant text with <markup> & \"q\"\n",
		200)

	encoded, err := json.Marshal([]map[string]string{
		{"role": "assistant", "content": text},
		{"role": "assistant", "content": text},
	})
	require.NoError(t, err)

	return string(encoded)
}

func finalizeModelRunWithMessages(
	ctx context.Context,
	t *testing.T,
	store *Store,
	sessionID, runID uuid.UUID,
	messagesJSON string,
) *models.ModelRun {
	t.Helper()

	finalized, err := store.FinalizeModelRun(ctx, sessionID, runID,
		FinalizeModelRunInput{
			State:                  models.ModelRunStateCompleted,
			ResponseModelID:        "served-model",
			ResponseText:           "done",
			ResponseMessagesJSON:   messagesJSON,
			ResponseInjectionsJSON: `[]`,
			ResponseUsageJSON:      modelRunTestUsageJSON,
			FinishReason:           "stop",
		})
	require.NoError(t, err)

	return finalized
}

func storedRunMessages(
	t *testing.T,
	handle *db.Handle,
	runID uuid.UUID,
) string {
	t.Helper()

	return storedColumn(t, handle,
		"SELECT response_messages_json FROM model_runs WHERE id = ?", runID)
}

func storedEventPayload(
	t *testing.T,
	handle *db.Handle,
	executionID uuid.UUID,
	eventType ExecutionEventType,
) string {
	t.Helper()

	var value string

	require.NoError(t, handle.SQLDB().QueryRowContext(t.Context(),
		"SELECT payload_json FROM execution_events "+
			"WHERE execution_id = ? AND event_type = ?",
		executionID.String(), string(eventType)).Scan(&value))

	return value
}

func eventPayloadByType(
	t *testing.T,
	fixture executionFixture,
	eventType ExecutionEventType,
) string {
	t.Helper()

	page, err := fixture.store.ListExecutionEvents(t.Context(),
		fixture.sessionID, fixture.root.ID, ListEventsOptions{})
	require.NoError(t, err)

	for _, event := range page.Items {
		if event.EventType == string(eventType) {
			return event.PayloadJSON
		}
	}

	require.FailNow(t, "event not listed", string(eventType))

	return ""
}

func finishExecutionWithOutput(
	t *testing.T,
	fixture executionFixture,
	output json.RawMessage,
	state models.ExecutionState,
) {
	t.Helper()

	claim, err := fixture.store.BeginExecutionActivity(t.Context(),
		fixture.sessionID, fixture.root.ID, uuid.New(),
		finishActivityTestInput())
	require.NoError(t, err)

	result := finishActivityTestResult()
	result.Output = output
	result.Finish.State = state

	if state == models.ExecutionStateFailed {
		result.Finish.FailureDetail = "round budget exhausted"
	}

	_, err = fixture.store.CompleteExecutionActivity(t.Context(),
		fixture.sessionID, claim.Lease, result)
	require.NoError(t, err)
}

func TestModelRunResponseMessagesAreStoredCompactedAndReadBackExactly(
	t *testing.T,
) {
	t.Parallel()

	ctx := t.Context()
	store, handle := openTestStore(t)
	owner := newTestSession(ctx, t, store)
	lease := startAgentRunTestTurn(ctx, t, store, owner.ID)
	run := createModelRunForTest(ctx, t, store, owner.ID, lease.TurnID, 0)
	messages := largeTestMessages(t, "response")

	finalized := finalizeModelRunWithMessages(ctx, t, store, owner.ID, run.ID,
		messages)
	assert.Equal(t, messages, finalized.ResponseMessagesJSON,
		"the finalized run holds the messages as sent")

	stored := storedRunMessages(t, handle, run.ID)
	assert.True(t, contentblob.IsCompacted([]byte(stored)))
	assert.Less(t, len(stored), len(messages)/compactedSizeFraction)

	read, err := store.GetModelRun(ctx, owner.ID, run.ID)
	require.NoError(t, err)
	assert.Equal(t, messages, read.ResponseMessagesJSON)

	page, err := store.ListModelRuns(ctx, owner.ID, ListModelRunsOptions{})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	assert.Equal(t, messages, page.Items[0].ResponseMessagesJSON)
}

func TestModelRunListingMixesCompactedAndOldUncompactedRows(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	store, handle := openTestStore(t)
	owner := newTestSession(ctx, t, store)
	lease := startAgentRunTestTurn(ctx, t, store, owner.ID)
	oldRun := createModelRunForTest(ctx, t, store, owner.ID, lease.TurnID, 0)
	newRun := createModelRunForTest(ctx, t, store, owner.ID, lease.TurnID, 1)
	oldMessages := largeTestMessages(t, "old")
	newMessages := largeTestMessages(t, "new")

	finalizeModelRunWithMessages(ctx, t, store, owner.ID, oldRun.ID,
		oldMessages)
	finalizeModelRunWithMessages(ctx, t, store, owner.ID, newRun.ID,
		newMessages)

	// A row written before compaction existed holds the document itself.
	_, err := handle.SQLDB().ExecContext(ctx,
		"UPDATE model_runs SET response_messages_json = ? WHERE id = ?",
		oldMessages, oldRun.ID.String())
	require.NoError(t, err)

	assert.False(t, contentblob.IsCompacted(
		[]byte(storedRunMessages(t, handle, oldRun.ID))))
	assert.True(t, contentblob.IsCompacted(
		[]byte(storedRunMessages(t, handle, newRun.ID))))

	page, err := store.ListModelRuns(ctx, owner.ID, ListModelRunsOptions{})
	require.NoError(t, err)

	found := make(map[uuid.UUID]string, len(page.Items))
	for _, item := range page.Items {
		found[item.ID] = item.ResponseMessagesJSON
	}

	assert.Equal(t, map[uuid.UUID]string{
		oldRun.ID: oldMessages, newRun.ID: newMessages,
	}, found)
}

func TestModelRunReadFailsWhenAMessageBlobIsMissing(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	store, handle := openTestStore(t)
	owner := newTestSession(ctx, t, store)
	lease := startAgentRunTestTurn(ctx, t, store, owner.ID)
	run := createModelRunForTest(ctx, t, store, owner.ID, lease.TurnID, 0)

	finalizeModelRunWithMessages(ctx, t, store, owner.ID, run.ID,
		largeTestMessages(t, "response"))

	_, err := handle.SQLDB().ExecContext(ctx, "DELETE FROM content_blobs")
	require.NoError(t, err)

	read, err := store.GetModelRun(ctx, owner.ID, run.ID)
	require.ErrorIs(t, err, commerr.ErrNotFound)
	assert.Nil(t, read)

	page, err := store.ListModelRuns(ctx, owner.ID, ListModelRunsOptions{})
	require.ErrorIs(t, err, commerr.ErrNotFound)
	assert.Nil(t, page)
}

func TestFinalizeModelRunRejectsInvalidMessagesBeforeStoringBlobs(
	t *testing.T,
) {
	t.Parallel()

	ctx := t.Context()
	store, handle := openTestStore(t)
	owner := newTestSession(ctx, t, store)
	lease := startAgentRunTestTurn(ctx, t, store, owner.ID)
	run := createModelRunForTest(ctx, t, store, owner.ID, lease.TurnID, 0)

	_, err := store.FinalizeModelRun(ctx, owner.ID, run.ID,
		FinalizeModelRunInput{
			State:                  models.ModelRunStateCompleted,
			ResponseMessagesJSON:   `{"unterminated":"` + strings.Repeat("x", 900),
			ResponseInjectionsJSON: `[]`,
			ResponseUsageJSON:      `{}`,
		})
	require.ErrorIs(t, err, commerr.ErrValidationFailed)

	assert.Equal(t, defaultModelRunResponseMessagesJSON,
		storedRunMessages(t, handle, run.ID))

	var blobs int

	require.NoError(t, handle.SQLDB().QueryRowContext(ctx,
		"SELECT count(*) FROM content_blobs").Scan(&blobs))
	assert.Zero(t, blobs)
}

func TestExecutionCompletedEventIsStoredCompactedAndReadBackExactly(
	t *testing.T,
) {
	t.Parallel()

	fixture := newExecutionFixture(t)
	output := largeTestDocument(t, "completed")

	finishExecutionWithOutput(t, fixture, output,
		models.ExecutionStateCompleted)

	stored := storedEventPayload(t, fixture.handle, fixture.root.ID,
		ExecutionEventTypeCompleted)
	assert.True(t, contentblob.IsCompacted([]byte(stored)))
	assert.Less(t, len(stored), len(output)/compactedSizeFraction)

	assert.Equal(t, string(output),
		eventPayloadByType(t, fixture, ExecutionEventTypeCompleted))
}

func TestExecutionFailedAndPausedEventsAreStoredCompactedAndReadBack(
	t *testing.T,
) {
	t.Parallel()

	testCases := []struct {
		name      string
		eventType ExecutionEventType
		produce   func(*testing.T, executionFixture) string
	}{
		{
			name:      "failed",
			eventType: ExecutionEventTypeFailed,
			produce: func(t *testing.T, fixture executionFixture) string {
				t.Helper()

				output := largeTestDocument(t, "failed")
				finishExecutionWithOutput(t, fixture, output,
					models.ExecutionStateFailed)

				return string(output)
			},
		},
		{
			name:      "paused",
			eventType: ExecutionEventTypePaused,
			produce: func(t *testing.T, fixture executionFixture) string {
				t.Helper()

				reason := strings.Repeat(pausedReasonLabel+" saved text\n", 200)
				_, err := fixture.store.PauseExecution(t.Context(),
					fixture.sessionID, fixture.root.ID, reason)
				require.NoError(t, err)

				encoded, err := json.Marshal(struct {
					Reason string `json:"reason"`
				}{Reason: reason})
				require.NoError(t, err)

				return string(encoded)
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			fixture := newExecutionFixture(t)
			want := tc.produce(t, fixture)

			stored := storedEventPayload(t, fixture.handle, fixture.root.ID,
				tc.eventType)
			assert.True(t, contentblob.IsCompacted([]byte(stored)))
			assert.Less(t, len(stored), len(want)/compactedSizeFraction)

			assert.Equal(t, want, eventPayloadByType(t, fixture, tc.eventType))
		})
	}
}

func TestExecutionEventListingMixesCompactedAndOldUncompactedRows(
	t *testing.T,
) {
	t.Parallel()

	fixture := newExecutionFixture(t)
	output := largeTestDocument(t, "completed")
	reason := strings.Repeat(pausedReasonLabel+" saved text\n", 200)

	_, err := fixture.store.PauseExecution(t.Context(), fixture.sessionID,
		fixture.root.ID, reason)
	require.NoError(t, err)

	_, err = fixture.store.ResumeExecution(t.Context(), fixture.sessionID,
		fixture.root.ID)
	require.NoError(t, err)

	finishExecutionWithOutput(t, fixture, output,
		models.ExecutionStateCompleted)

	for _, eventType := range []ExecutionEventType{
		ExecutionEventTypePaused, ExecutionEventTypeCompleted,
	} {
		assert.True(t, contentblob.IsCompacted([]byte(storedEventPayload(t,
			fixture.handle, fixture.root.ID, eventType))), eventType)
	}

	before, err := fixture.store.ListExecutionEvents(t.Context(),
		fixture.sessionID, fixture.root.ID, ListEventsOptions{})
	require.NoError(t, err)

	// Rewriting the pause as a row from before compaction leaves one old row
	// among compacted ones. The listing must not change.
	_, err = fixture.handle.SQLDB().ExecContext(t.Context(),
		"UPDATE execution_events SET payload_json = ? "+
			"WHERE execution_id = ? AND event_type = ?",
		eventPayloadByType(t, fixture, ExecutionEventTypePaused),
		fixture.root.ID.String(), string(ExecutionEventTypePaused))
	require.NoError(t, err)

	assert.False(t, contentblob.IsCompacted([]byte(storedEventPayload(t,
		fixture.handle, fixture.root.ID, ExecutionEventTypePaused))))
	assert.True(t, contentblob.IsCompacted([]byte(storedEventPayload(t,
		fixture.handle, fixture.root.ID, ExecutionEventTypeCompleted))))

	after, err := fixture.store.ListExecutionEvents(t.Context(),
		fixture.sessionID, fixture.root.ID, ListEventsOptions{})
	require.NoError(t, err)
	assert.Equal(t, before.Items, after.Items)
}

func TestExecutionSearchFindsTextThatMovedIntoAnEventBlob(t *testing.T) {
	t.Parallel()

	fixture := newExecutionFixture(t)

	search := func(text string) []*models.Execution {
		t.Helper()

		page, err := fixture.store.SearchExecutions(t.Context(),
			fixture.sessionID, SearchExecutionsOptions{Text: text})
		require.NoError(t, err)

		return page.Items
	}

	assert.Empty(t, search(finalOutputPhrase), "before the event exists")

	output := largeTestDocument(t, finalOutputPhrase)
	finishExecutionWithOutput(t, fixture, output,
		models.ExecutionStateCompleted)

	stored := storedEventPayload(t, fixture.handle, fixture.root.ID,
		ExecutionEventTypeCompleted)
	require.True(t, contentblob.IsCompacted([]byte(stored)))
	require.NotContains(t, stored, finalOutputPhrase,
		"the phrase lives in a blob, not in the event row")

	found := search(strings.ToUpper(finalOutputPhrase))
	require.Len(t, found, 1)
	assert.Equal(t, fixture.root.ID, found[0].ID)
	assert.Empty(t, search(absentSearchPhrase))

	// An old row holds the phrase inline, and the search still finds it.
	_, err := fixture.handle.SQLDB().ExecContext(t.Context(),
		"UPDATE execution_events SET payload_json = ? "+
			"WHERE execution_id = ? AND event_type = ?",
		string(output), fixture.root.ID.String(),
		string(ExecutionEventTypeCompleted))
	require.NoError(t, err)
	assert.Len(t, search(finalOutputPhrase), 1)
}

func TestExecutionEventReadFailsWhenAPayloadBlobIsMissing(t *testing.T) {
	t.Parallel()

	fixture := newExecutionFixture(t)

	finishExecutionWithOutput(t, fixture, largeTestDocument(t, "completed"),
		models.ExecutionStateCompleted)

	_, err := fixture.handle.SQLDB().ExecContext(t.Context(),
		"DELETE FROM content_blobs")
	require.NoError(t, err)

	page, err := fixture.store.ListExecutionEvents(t.Context(),
		fixture.sessionID, fixture.root.ID, ListEventsOptions{})
	require.ErrorIs(t, err, commerr.ErrNotFound)
	assert.Nil(t, page)
}

const (
	oldFormatFixturePath = "../contentblob/testdata/oldFormatDocument.json"
	oldFormatSearchText  = "result 004: earlier tool output"
	deepMessageCount     = 400
	deepMessageIndex     = 137
)

type oldFormatFixture struct {
	Compacted string            `json:"compacted"`
	Blobs     map[string]string `json:"blobs"`
}

// A payload the previous compactor wrote, with blobs nested under blobs, is
// read back whole and found by the text search.
func TestExecutionEventWrittenByTheOldCompactorReadsAndSearches(t *testing.T) {
	t.Parallel()

	raw, err := os.ReadFile(oldFormatFixturePath)
	require.NoError(t, err)

	var fixture oldFormatFixture

	require.NoError(t, json.Unmarshal(raw, &fixture))

	blobs := make([]contentblob.Blob, 0, len(fixture.Blobs))
	stored := make(map[string][]byte, len(fixture.Blobs))

	for hash, data := range fixture.Blobs {
		blobs = append(blobs, contentblob.Blob{Hash: hash, Data: []byte(data)})
		stored[hash] = []byte(data)
	}

	// Expand may ask only for blobs the fixture holds, so a reference the
	// fixture does not carry fails here and not as a silent gap.
	want, err := contentblob.Expand([]byte(fixture.Compacted),
		func(hashes []string) (map[string][]byte, error) {
			found := make(map[string][]byte, len(hashes))

			for _, hash := range hashes {
				data, ok := stored[hash]
				if !ok {
					return nil, ctxerrors.Wrapf(commerr.ErrNotFound,
						"fixture blob %s", hash)
				}

				found[hash] = data
			}

			return found, nil
		})
	require.NoError(t, err)

	fixtureTest := newExecutionFixture(t)
	require.NoError(t, fixtureTest.store.PutContentBlobs(t.Context(), blobs))

	_, err = fixtureTest.handle.SQLDB().ExecContext(t.Context(),
		"UPDATE execution_events SET payload_json = ? "+
			"WHERE execution_id = ? AND event_type = ?",
		fixture.Compacted, fixtureTest.root.ID.String(),
		string(ExecutionEventTypeCreated))
	require.NoError(t, err)

	assert.Equal(t, string(want),
		eventPayloadByType(t, fixtureTest, ExecutionEventTypeCreated))

	page, err := fixtureTest.store.SearchExecutions(t.Context(),
		fixtureTest.sessionID,
		SearchExecutionsOptions{Text: oldFormatSearchText})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	assert.Equal(t, fixtureTest.root.ID, page.Items[0].ID)
}

// A long message list compacts into blobs nested several levels deep, so no
// searched text stays inline. The search still reaches it through the chain.
func TestExecutionSearchFindsTextInDeeplyNestedEventBlobs(t *testing.T) {
	t.Parallel()

	fixture := newExecutionFixture(t)
	messages := make([]map[string]string, 0, deepMessageCount)

	for index := range deepMessageCount {
		messages = append(messages, map[string]string{
			"role": "assistant",
			"content": fmt.Sprintf("deepMarker%03d ", index) +
				strings.Repeat("filler text for this message ", 20),
		})
	}

	output, err := json.Marshal(map[string]any{"messages": messages})
	require.NoError(t, err)

	finishExecutionWithOutput(t, fixture, output,
		models.ExecutionStateCompleted)

	stored := storedEventPayload(t, fixture.handle, fixture.root.ID,
		ExecutionEventTypeCompleted)
	require.True(t, contentblob.IsCompacted([]byte(stored)))
	require.NotContains(t, stored, "deepMarker")

	assert.Equal(t, string(output),
		eventPayloadByType(t, fixture, ExecutionEventTypeCompleted))

	search := func(text string) int {
		page, searchErr := fixture.store.SearchExecutions(t.Context(),
			fixture.sessionID, SearchExecutionsOptions{Text: text})
		require.NoError(t, searchErr)

		return len(page.Items)
	}

	assert.Equal(t, 1, search(fmt.Sprintf("deepMarker%03d", deepMessageIndex)))
	assert.Equal(t, 1, search(fmt.Sprintf("deepMarker%03d", 0)))
	assert.Equal(t, 1, search(fmt.Sprintf("deepMarker%03d", deepMessageCount-1)))
	assert.Zero(t, search(fmt.Sprintf("deepMarker%03d", deepMessageCount)))
}
