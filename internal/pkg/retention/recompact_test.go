package retention

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/peen/internal/pkg/contentblob"
	"github.com/psyb0t/peen/internal/pkg/db"
	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/psyb0t/peen/internal/pkg/db/repositories"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	recompactTestLimit    = 1000
	recompactTestActivity = 5
	recompactTestSavedMin = 100
	recompactTestStubborn = 3

	// recompactTestSequence numbers the seeded event after the ones the
	// store wrote.
	recompactTestSequence = 100
)

// oldRows are the rows of one execution that an older build wrote, one per
// compacted column.
type oldRows struct {
	execution uuid.UUID
	activity  uuid.UUID
	event     uuid.UUID
	run       uuid.UUID
	call      uuid.UUID
}

// seedOldRows fills every compacted column of the execution, its turn and a
// model run with the same old-form document.
func seedOldRows(
	f *blobFixture,
	old oldDocument,
	execution, turn uuid.UUID,
) oldRows {
	f.t.Helper()

	f.putBlobs(old.blobs)
	f.setExecutionContext(execution, old.compacted)

	output := old.compacted
	run := f.addModelRun(turn, models.ModelRunStateCompleted, old.compacted)

	return oldRows{
		execution: execution,
		activity: f.addActivity(execution, "step-"+uuid.NewString(),
			old.compacted, &output, old.compacted),
		event: f.addEvent(execution, recompactTestSequence, old.compacted),
		run:   run,
		call: f.addModelCall(run, 0, models.ModelCallStateCompleted,
			old.compacted),
	}
}

func (f *blobFixture) readBack(rows oldRows) map[string]string {
	f.t.Helper()

	ctx := f.t.Context()
	result := map[string]string{}

	execution, err := f.query.Execution.WithContext(ctx).
		Where(f.query.Execution.ID.Eq(rows.execution)).First()
	require.NoError(f.t, err)

	result[columnExecutionContext] = execution.ContextJSON

	activity, err := f.query.ExecutionActivity.WithContext(ctx).
		Where(f.query.ExecutionActivity.ID.Eq(rows.activity)).First()
	require.NoError(f.t, err)
	require.NotNil(f.t, activity.OutputJSON)

	result[columnActivityInput] = activity.InputJSON
	result[columnActivityOutput] = *activity.OutputJSON
	result[columnActivityContext] = activity.ContextJSON

	event, err := f.query.ExecutionEvent.WithContext(ctx).
		Where(f.query.ExecutionEvent.ID.Eq(rows.event)).First()
	require.NoError(f.t, err)

	result[columnEventPayload] = event.PayloadJSON

	run, err := f.query.ModelRun.WithContext(ctx).
		Where(f.query.ModelRun.ID.Eq(rows.run)).First()
	require.NoError(f.t, err)

	result[columnRunResponse] = run.ResponseMessagesJSON

	call, err := f.query.ModelCall.WithContext(ctx).
		Where(f.query.ModelCall.ID.Eq(rows.call)).First()
	require.NoError(f.t, err)

	result[columnCallRequest] = call.RequestMessagesJSON

	return result
}

func (f *blobFixture) storedColumns(rows oldRows) map[string]string {
	f.t.Helper()

	return map[string]string{
		columnExecutionContext: f.stored(columnExecutionContext,
			rows.execution),
		columnActivityInput:   f.stored(columnActivityInput, rows.activity),
		columnActivityOutput:  f.stored(columnActivityOutput, rows.activity),
		columnActivityContext: f.stored(columnActivityContext, rows.activity),
		columnEventPayload:    f.stored(columnEventPayload, rows.event),
		columnRunResponse:     f.stored(columnRunResponse, rows.run),
		columnCallRequest:     f.stored(columnCallRequest, rows.call),
	}
}

func recompactDeps(f *blobFixture) RecompactDeps {
	return RecompactDeps{Database: f.handle, State: NewRecompactState()}
}

func TestRecompactRewritesOldRowsAndReadsBackByteForByte(t *testing.T) {
	t.Parallel()

	f := newBlobFixture(t)
	old := loadOldDocument(t)
	rows := seedOldRows(f, old, f.endedExecution, f.endedTurn)

	// A row that was never compacted at all.
	plain := longDocument("plain")
	plainActivity := f.addActivity(f.endedExecution, "plain-step", plain,
		nil, `{}`)

	result, err := Recompact(t.Context(), recompactDeps(f), recompactTestLimit)
	require.NoError(t, err)

	assert.Equal(t, 8, result.Rewritten, "seven columns and the plain input")
	assert.Equal(t, 8, result.Examined)
	assert.Zero(t, result.Skipped)
	assert.False(t, result.More)
	assert.Greater(t, result.SavedBytes, int64(recompactTestSavedMin))

	for column, text := range f.storedColumns(rows) {
		assert.Less(t, len(text), len(old.compacted), column)
		assert.True(t, contentblob.IsCompacted([]byte(text)), column)
	}

	assert.Less(t, len(f.stored(columnActivityInput, plainActivity)),
		len(plain))

	for column, text := range f.readBack(rows) {
		assert.Equal(t, old.original, text, column)
	}

	activity, err := f.query.ExecutionActivity.WithContext(t.Context()).
		Where(f.query.ExecutionActivity.ID.Eq(plainActivity)).First()
	require.NoError(t, err)
	assert.Equal(t, plain, activity.InputJSON)

	execution, err := f.store.GetExecution(t.Context(), f.sessionID,
		f.endedExecution)
	require.NoError(t, err)
	assert.Equal(t, old.original, execution.ContextJSON)
}

func TestRecompactSkipsRowsInTheCurrentForm(t *testing.T) {
	t.Parallel()

	f := newBlobFixture(t)
	compacted, blobs := contentblob.Compact([]byte(longDocument("current")))
	require.NotEmpty(t, blobs)
	f.putBlobs(blobs)
	f.setExecutionContext(f.endedExecution, string(compacted))

	result, err := Recompact(t.Context(), recompactDeps(f), recompactTestLimit)
	require.NoError(t, err)
	assert.Zero(t, result)
	assert.Equal(t, string(compacted),
		f.stored(columnExecutionContext, f.endedExecution))
}

func TestRecompactTerminates(t *testing.T) {
	t.Parallel()

	f := newBlobFixture(t)
	old := loadOldDocument(t)
	rows := seedOldRows(f, old, f.endedExecution, f.endedTurn)
	deps := recompactDeps(f)

	first, err := Recompact(t.Context(), deps, recompactTestLimit)
	require.NoError(t, err)
	require.Equal(t, 7, first.Rewritten)

	after := f.storedColumns(rows)

	again, err := Recompact(t.Context(), deps, recompactTestLimit)
	require.NoError(t, err)
	assert.Zero(t, again, "the same state has nothing left to read")

	fresh, err := Recompact(t.Context(), recompactDeps(f), recompactTestLimit)
	require.NoError(t, err)
	assert.Zero(t, fresh.Rewritten, "a restart rewrites nothing either")
	assert.Zero(t, fresh.Examined, "rewritten rows are no longer candidates")
	assert.Equal(t, after, f.storedColumns(rows))
}

// A document that holds the marker text is never compacted, so recompacting
// it gains nothing. It must be left alone and must not be rewritten forever.
func TestRecompactLeavesARowThatCannotShrink(t *testing.T) {
	t.Parallel()

	f := newBlobFixture(t)
	// The compactor never touches a document that holds its marker text.
	marker := "\\" + "u003Cpeen-blob"
	stubborn := `{"note":"` + marker + `","text":"` +
		strings.Repeat("padding text ", fixtureLongRepeat) + `"}`
	require.Greater(t, len(stubborn), contentblob.MinBlobBytes)

	compacted, blobs := contentblob.Compact([]byte(stubborn))
	require.Empty(t, blobs, "the compactor leaves this document alone")
	require.Equal(t, stubborn, string(compacted))

	f.setExecutionContext(f.endedExecution, stubborn)

	deps := recompactDeps(f)

	first, err := Recompact(t.Context(), deps, recompactTestLimit)
	require.NoError(t, err)
	assert.Equal(t, 1, first.Examined)
	assert.Equal(t, 1, first.Skipped)
	assert.Zero(t, first.Rewritten)

	second, err := Recompact(t.Context(), deps, recompactTestLimit)
	require.NoError(t, err)
	assert.Zero(t, second.Examined, "a finished column is not read again")

	fresh, err := Recompact(t.Context(), recompactDeps(f), recompactTestLimit)
	require.NoError(t, err)
	assert.Zero(t, fresh.Rewritten)
}

func TestRecompactLeavesRowsOfRunningWorkAlone(t *testing.T) {
	t.Parallel()

	f := newBlobFixture(t)
	old := loadOldDocument(t)
	running := seedOldRows(f, old, f.runningExecution, f.runningTurn)

	// A run that is still running, on a turn that already ended.
	openRun := f.addModelRun(f.endedTurn, models.ModelRunStateRunning,
		old.compacted)
	openCall := f.addModelCall(openRun, 0, models.ModelCallStateRunning,
		old.compacted)

	before := f.storedColumns(running)

	result, err := Recompact(t.Context(), recompactDeps(f), recompactTestLimit)
	require.NoError(t, err)

	assert.Zero(t, result.Examined)
	assert.Equal(t, before, f.storedColumns(running))
	assert.Equal(t, old.compacted, f.stored(columnRunResponse, openRun))
	assert.Equal(t, old.compacted, f.stored(columnCallRequest, openCall))
}

func TestRecompactLimitBoundsEachCallAndResumes(t *testing.T) {
	t.Parallel()

	f := newBlobFixture(t)
	old := loadOldDocument(t)
	f.putBlobs(old.blobs)

	ids := make([]uuid.UUID, 0, recompactTestActivity)
	for index := range recompactTestActivity {
		ids = append(ids, f.addActivity(f.endedExecution,
			"step-"+string(rune('a'+index)), old.compacted, nil, `{}`))
	}

	deps := recompactDeps(f)
	rewritten := make([]int, 0, 3)

	for range 3 {
		result, err := Recompact(t.Context(), deps, 2)
		require.NoError(t, err)

		rewritten = append(rewritten, result.Rewritten)
		assert.LessOrEqual(t, result.Examined, 2)
	}

	assert.Equal(t, []int{2, 2, 1}, rewritten)

	for _, id := range ids {
		assert.Less(t, len(f.stored(columnActivityInput, id)),
			len(old.compacted))
	}
}

// Rows that cannot shrink stay candidates. The cursor moves past them, so
// every call reads rows it has not read, and the rows behind them are reached.
func TestRecompactCursorMovesPastRowsThatCannotShrink(t *testing.T) {
	t.Parallel()

	f := newBlobFixture(t)
	old := loadOldDocument(t)
	f.putBlobs(old.blobs)

	marker := "\\" + "u003Cpeen-blob"
	stubborn := `{"note":"` + marker + `","text":"` +
		strings.Repeat("padding text ", fixtureLongRepeat) + `"}`

	for index := range recompactTestStubborn {
		f.addActivity(f.endedExecution, "stubborn-"+string(rune('a'+index)),
			stubborn, nil, `{}`)
	}

	shrinking := make([]uuid.UUID, 0, 2)
	for index := range 2 {
		shrinking = append(shrinking, f.addActivity(f.endedExecution,
			"old-"+string(rune('a'+index)), old.compacted, nil, `{}`))
	}

	deps := recompactDeps(f)
	examined, rewritten := 0, 0

	for range 3 {
		result, err := Recompact(t.Context(), deps, 2)
		require.NoError(t, err)

		examined += result.Examined
		rewritten += result.Rewritten
	}

	assert.Equal(t, recompactTestStubborn+2, examined,
		"each candidate is read once")
	assert.Equal(t, 2, rewritten)

	for _, id := range shrinking {
		assert.Less(t, len(f.stored(columnActivityInput, id)),
			len(old.compacted))
	}
}

func TestRecompactSetsMoreWhileTheLimitStopsIt(t *testing.T) {
	t.Parallel()

	f := newBlobFixture(t)
	old := loadOldDocument(t)
	f.putBlobs(old.blobs)

	for index := range recompactTestActivity {
		f.addActivity(f.endedExecution, "more-"+string(rune('a'+index)),
			old.compacted, nil, `{}`)
	}

	result, err := Recompact(t.Context(), recompactDeps(f), 2)
	require.NoError(t, err)
	assert.True(t, result.More)
}

func TestRecompactKeepsAnExecutionsUpdatedAt(t *testing.T) {
	t.Parallel()

	f := newBlobFixture(t)
	old := loadOldDocument(t)
	f.putBlobs(old.blobs)
	f.setExecutionContext(f.endedExecution, old.compacted)

	past := time.Date(2020, 5, 6, 7, 8, 9, 0, time.UTC)
	repository := f.query.Execution
	_, err := repository.WithContext(t.Context()).
		Where(repository.ID.Eq(f.endedExecution)).
		UpdateColumnSimple(repository.UpdatedAt.Value(past))
	require.NoError(t, err)

	result, err := Recompact(t.Context(), recompactDeps(f), recompactTestLimit)
	require.NoError(t, err)
	require.Equal(t, 1, result.Rewritten)

	execution, err := repository.WithContext(t.Context()).
		Where(repository.ID.Eq(f.endedExecution)).First()
	require.NoError(t, err)
	assert.True(t, past.Equal(execution.UpdatedAt),
		"recompaction is not an update of the execution")
}

func TestRecompactLeavesARowWhoseBlobIsMissing(t *testing.T) {
	t.Parallel()

	f := newBlobFixture(t)
	old := loadOldDocument(t)

	// The document names blobs that were never stored.
	f.setExecutionContext(f.endedExecution, old.compacted)

	result, err := Recompact(t.Context(), recompactDeps(f), recompactTestLimit)
	require.NoError(t, err, "a damaged row does not stop the pass")
	assert.Equal(t, 1, result.Skipped)
	assert.Zero(t, result.Rewritten)
	assert.Equal(t, old.compacted,
		f.stored(columnExecutionContext, f.endedExecution))
}

func TestRecompactStopsWhenTheContextIsCancelled(t *testing.T) {
	t.Parallel()

	f := newBlobFixture(t)
	old := loadOldDocument(t)
	rows := seedOldRows(f, old, f.endedExecution, f.endedTurn)
	before := f.storedColumns(rows)

	cancelled, cancel := context.WithCancel(t.Context())
	cancel()

	result, err := Recompact(cancelled, recompactDeps(f), recompactTestLimit)
	require.ErrorIs(t, err, context.Canceled)
	assert.Zero(t, result.Rewritten)
	assert.Equal(t, before, f.storedColumns(rows))
}

// The swap names the text it read. A row that a writer changed since is left
// as that writer saved it.
func TestRecompactSwapRefusesARowThatChanged(t *testing.T) {
	t.Parallel()

	f := newBlobFixture(t)
	old := loadOldDocument(t)
	rows := seedOldRows(f, old, f.endedExecution, f.endedTurn)
	updates := map[string]updateFunc{
		columnExecutionContext: updateExecution,
		columnActivityInput:    updateActivityInput,
		columnActivityOutput:   updateActivityOutput,
		columnActivityContext:  updateActivityContext,
		columnEventPayload:     updateExecutionEvent,
		columnRunResponse:      updateModelRun,
		columnCallRequest:      updateModelCall,
	}
	ids := map[string]uuid.UUID{
		columnExecutionContext: rows.execution,
		columnActivityInput:    rows.activity,
		columnActivityOutput:   rows.activity,
		columnActivityContext:  rows.activity,
		columnEventPayload:     rows.event,
		columnRunResponse:      rows.run,
		columnCallRequest:      rows.call,
	}

	for _, column := range recompactColumns() {
		swap := updates[column.name]
		require.NotNil(t, swap, column.name)

		err := repositories.Use(f.handle.GormDB).Transaction(
			func(tx *repositories.Query) error {
				changed, err := swap(t.Context(), tx, ids[column.name],
					"not the stored text", "replacement")
				require.NoError(t, err)
				assert.Zero(t, changed, column.name)

				changed, err = swap(t.Context(), tx, ids[column.name],
					old.compacted, "{}")
				require.NoError(t, err)
				assert.EqualValues(t, 1, changed, column.name)

				return nil
			})
		require.NoError(t, err)
		assert.Equal(t, "{}", f.stored(column.name, ids[column.name]))
	}
}

func TestRecompactRefusesBadArguments(t *testing.T) {
	t.Parallel()

	f := newBlobFixture(t)

	_, err := Recompact(t.Context(), RecompactDeps{}, 1)
	require.ErrorIs(t, err, commerr.ErrRequiredFieldNotSet)

	_, err = Recompact(t.Context(), recompactDeps(f), 0)
	require.ErrorIs(t, err, commerr.ErrInvalidArgument)
}

func TestRecompactReportsAClosedDatabase(t *testing.T) {
	t.Parallel()

	closed, err := db.Open(t.Context(), db.Config{Directory: t.TempDir()})
	require.NoError(t, err)
	require.NoError(t, closed.Close())

	_, err = Recompact(t.Context(),
		RecompactDeps{Database: closed, State: NewRecompactState()},
		recompactTestLimit)
	require.Error(t, err)
}
