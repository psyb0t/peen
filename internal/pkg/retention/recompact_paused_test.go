package retention

import (
	"testing"

	"github.com/google/uuid"
	"github.com/psyb0t/peen/internal/pkg/contentblob"
	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	recompactPausedColumns = 7
	recompactPausedBatch   = 10
	recompactWriterText    = `{"writer":"resume"}`
)

// recompactorFor builds the worker Recompact builds, so a test can stop
// between reading candidates and writing them.
func recompactorFor(f *blobFixture) *recompactor {
	return &recompactor{
		database: f.handle,
		state:    NewRecompactState(),
		cache:    contentblob.NewCache(recompactCacheBytes),
	}
}

func columnNamed(t *testing.T, name string) recompactColumn {
	t.Helper()

	for _, column := range recompactColumns() {
		if column.name == name {
			return column
		}
	}

	require.FailNow(t, "no such compacted column", name)

	return recompactColumn{}
}

// A paused execution is resumable, yet its old rows shrink and every reader
// still gets the saved bytes.
func TestRecompactRewritesRowsOfAPausedExecution(t *testing.T) {
	t.Parallel()

	f := newBlobFixture(t)
	old := loadOldDocument(t)
	f.setExecutionState(t.Context(), f.endedExecution,
		models.ExecutionStatePaused)

	rows := seedOldRows(f, old, f.endedExecution, f.endedTurn)

	result, err := Recompact(t.Context(), recompactDeps(f), recompactTestLimit)
	require.NoError(t, err)

	assert.Equal(t, recompactPausedColumns, result.Rewritten)
	assert.Zero(t, result.Skipped)

	for column, text := range f.storedColumns(rows) {
		assert.Less(t, len(text), len(old.compacted), column)
	}

	for column, text := range f.readBack(rows) {
		assert.Equal(t, old.original, text, column)
	}

	execution, err := f.store.GetExecution(t.Context(), f.sessionID,
		f.endedExecution)
	require.NoError(t, err)
	assert.Equal(t, old.original, execution.ContextJSON)
	assert.Equal(t, models.ExecutionStatePaused, execution.State)
}

// Only a paused or ended execution is rewritten. Work that can write its rows
// at any moment is not.
func TestRecompactRewritesOnlyPausedAndEndedExecutions(t *testing.T) {
	t.Parallel()

	rewritten := map[models.ExecutionState]bool{
		models.ExecutionStatePaused:      true,
		models.ExecutionStateCompleted:   true,
		models.ExecutionStateFailed:      true,
		models.ExecutionStateCancelled:   true,
		models.ExecutionStateRunning:     false,
		models.ExecutionStateQueued:      false,
		models.ExecutionStateReconciling: false,
	}

	for state, want := range rewritten {
		t.Run(string(state), func(t *testing.T) {
			t.Parallel()

			f := newBlobFixture(t)
			old := loadOldDocument(t)
			f.setExecutionState(t.Context(), f.endedExecution, state)

			f.putBlobs(old.blobs)
			activity := f.addActivity(f.endedExecution, "state-step",
				old.compacted, nil, `{}`)

			result, err := Recompact(t.Context(), recompactDeps(f),
				recompactTestLimit)
			require.NoError(t, err)

			if want {
				assert.Equal(t, 1, result.Rewritten)
				assert.Less(t, len(f.stored(columnActivityInput, activity)),
					len(old.compacted))

				return
			}

			assert.Zero(t, result.Examined)
			assert.Equal(t, old.compacted,
				f.stored(columnActivityInput, activity))
		})
	}
}

// An execution that is resumed after its rows were read must not be touched:
// the write checks its state again inside the transaction.
func TestRecompactSkipsAnExecutionResumedMidBatch(t *testing.T) {
	t.Parallel()

	f := newBlobFixture(t)
	old := loadOldDocument(t)
	f.setExecutionState(t.Context(), f.endedExecution,
		models.ExecutionStatePaused)

	f.putBlobs(old.blobs)

	ids := make([]uuid.UUID, 0, 2)
	for _, step := range []string{"flip-a", "flip-b"} {
		ids = append(ids, f.addActivity(f.endedExecution, step, old.compacted,
			nil, `{}`))
	}

	blobsBefore := f.blobCount()
	column := columnNamed(t, columnActivityInput)
	worker := recompactorFor(f)

	candidates, err := worker.read(t.Context(), column, recompactPausedBatch)
	require.NoError(t, err)
	require.Len(t, candidates, 2)

	// The execution resumes after the read and before the write.
	f.setExecutionState(t.Context(), f.endedExecution,
		models.ExecutionStateRunning)

	var result RecompactResult

	require.NoError(t, worker.rewrite(t.Context(), column, candidates,
		&result))

	assert.Zero(t, result.Rewritten)
	assert.Equal(t, 2, result.Skipped)
	assert.Equal(t, blobsBefore, f.blobCount(),
		"a skipped batch stores no blob")

	for _, id := range ids {
		assert.Equal(t, old.compacted, f.stored(columnActivityInput, id))
	}
}

// Rows of two executions in one batch: the one that resumed is skipped and
// the one that stayed paused is rewritten.
func TestRecompactBatchSkipsOnlyTheResumedExecution(t *testing.T) {
	t.Parallel()

	f := newBlobFixture(t)
	old := loadOldDocument(t)

	f.setExecutionState(t.Context(), f.endedExecution,
		models.ExecutionStatePaused)
	f.setExecutionState(t.Context(), f.runningExecution,
		models.ExecutionStatePaused)

	f.putBlobs(old.blobs)

	stays := f.addActivity(f.endedExecution, "stays", old.compacted, nil, `{}`)
	resumes := f.addActivity(f.runningExecution, "resumes", old.compacted, nil,
		`{}`)

	column := columnNamed(t, columnActivityInput)
	worker := recompactorFor(f)

	candidates, err := worker.read(t.Context(), column, recompactPausedBatch)
	require.NoError(t, err)
	require.Len(t, candidates, 2)

	f.setExecutionState(t.Context(), f.runningExecution,
		models.ExecutionStateRunning)

	var result RecompactResult

	require.NoError(t, worker.rewrite(t.Context(), column, candidates,
		&result))

	assert.Equal(t, 1, result.Rewritten)
	assert.Equal(t, 1, result.Skipped)
	assert.Less(t, len(f.stored(columnActivityInput, stays)),
		len(old.compacted))
	assert.Equal(t, old.compacted, f.stored(columnActivityInput, resumes))
}

// A resume that writes a row of a paused execution between the read and the
// write wins: the swap names the text that was read.
func TestRecompactKeepsAWriteThatLandedAfterTheRead(t *testing.T) {
	t.Parallel()

	f := newBlobFixture(t)
	old := loadOldDocument(t)
	f.setExecutionState(t.Context(), f.endedExecution,
		models.ExecutionStatePaused)

	f.putBlobs(old.blobs)

	activity := f.addActivity(f.endedExecution, "raced", old.compacted, nil,
		`{}`)
	column := columnNamed(t, columnActivityInput)
	worker := recompactorFor(f)

	candidates, err := worker.read(t.Context(), column, recompactPausedBatch)
	require.NoError(t, err)
	require.Len(t, candidates, 1)

	repository := f.query.ExecutionActivity
	_, err = repository.WithContext(t.Context()).
		Where(repository.ID.Eq(activity)).
		UpdateColumnSimple(repository.InputJSON.Value(recompactWriterText))
	require.NoError(t, err)

	var result RecompactResult

	require.NoError(t, worker.rewrite(t.Context(), column, candidates,
		&result))

	assert.Zero(t, result.Rewritten)
	assert.Equal(t, 1, result.Skipped)
	assert.Equal(t, recompactWriterText,
		f.stored(columnActivityInput, activity),
		"the resumed writer's text is not overwritten")
}
