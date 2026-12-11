package tools

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const jobRetentionTestBound = 2

// A long session must not keep every finished job in memory. Once a new job
// starts and more than the bound have finished, the oldest finished jobs are
// dropped. A running job is never dropped, however old.
func TestJobRegistryDropsTheOldestFinishedJobs(t *testing.T) {
	t.Parallel()

	executor := newTestJobExecutor(t)
	executor.jobs.maxFinishedJobs = jobRetentionTestBound

	running, err := executor.RunCommand(context.Background(), RunCommandInput{
		Purpose:    jobToolsPurpose,
		Command:    "sleep 30",
		Background: true,
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		executor.jobs.Signal(context.Background(), running.JobID,
			JobSignalKill)
	})

	finished := make([]uuid.UUID, 0, jobRetentionTestBound+2)

	for range jobRetentionTestBound + 2 {
		out, err := executor.RunCommand(context.Background(),
			RunCommandInput{Purpose: jobToolsPurpose, Command: "true"})
		require.NoError(t, err)

		finished = append(finished, out.JobID)
	}

	latest, err := executor.RunCommand(context.Background(), RunCommandInput{
		Purpose: jobToolsPurpose, Command: "true",
	})
	require.NoError(t, err)

	_, found := executor.jobs.Get(running.JobID)
	assert.True(t, found, "a running job is never dropped")

	for index, id := range finished {
		_, found := executor.jobs.Get(id)
		wantKept := index >= len(finished)-jobRetentionTestBound
		assert.Equal(t, wantKept, found, "finished job %d", index)
	}

	_, found = executor.jobs.Get(latest.JobID)
	assert.True(t, found, "the job just started is kept")
}

// A registry under the bound keeps everything.
func TestJobRegistryKeepsFinishedJobsUnderTheBound(t *testing.T) {
	t.Parallel()

	executor := newTestJobExecutor(t)
	executor.jobs.maxFinishedJobs = jobRetentionTestBound

	ids := make([]uuid.UUID, 0, jobRetentionTestBound)

	for range jobRetentionTestBound {
		out, err := executor.RunCommand(context.Background(),
			RunCommandInput{Purpose: jobToolsPurpose, Command: "true"})
		require.NoError(t, err)

		ids = append(ids, out.JobID)
	}

	for _, id := range ids {
		_, found := executor.jobs.Get(id)
		assert.True(t, found)
	}
}

func jobOutputQueueTestRecord(index int) JobOutputRecord {
	return JobOutputRecord{
		Stream:  JobStreamStdout,
		Content: "line " + strconv.Itoa(index),
	}
}

// A job that prints faster than its output is stored must not grow memory
// without bound. The queue keeps the newest lines and leaves one marker that
// says how many were dropped.
func TestJobOutputQueueDropsTheOldestLinesOverItsBound(t *testing.T) {
	t.Parallel()

	queue := newJobOutputQueue()
	queue.maxLines = 3
	queue.maxBytes = 1 << 20

	for index := range 10 {
		queue.push(jobOutputQueueTestRecord(index))
	}

	held, open := queue.take()
	require.True(t, open)
	require.Len(t, held, 4)

	assert.Contains(t, held[0].Content, "7 lines")
	assert.Equal(t, JobStreamStdout, held[0].Stream)
	assert.Equal(t, "line 7", held[1].Content)
	assert.Equal(t, "line 8", held[2].Content)
	assert.Equal(t, "line 9", held[3].Content)
}

func TestJobOutputQueueBoundsItsBytes(t *testing.T) {
	t.Parallel()

	queue := newJobOutputQueue()
	queue.maxLines = 1000
	queue.maxBytes = 25

	long := strings.Repeat("x", 10)

	for range 5 {
		queue.push(JobOutputRecord{Stream: JobStreamStderr, Content: long})
	}

	held, open := queue.take()
	require.True(t, open)
	require.Len(t, held, 3)
	assert.Contains(t, held[0].Content, "3 lines")
	assert.Equal(t, JobStreamStderr, held[0].Stream)
}

// Under the bound nothing is dropped and no marker is added.
func TestJobOutputQueueKeepsEverythingUnderItsBound(t *testing.T) {
	t.Parallel()

	queue := newJobOutputQueue()
	queue.maxLines = 3
	queue.maxBytes = 1 << 20

	for index := range 3 {
		queue.push(jobOutputQueueTestRecord(index))
	}

	queue.close()

	held, open := queue.take()
	require.True(t, open)
	require.Len(t, held, 3)
	assert.Equal(t, "line 0", held[0].Content)

	_, open = queue.take()
	assert.False(t, open)
}
