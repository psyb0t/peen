package tools

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	lowFixesWaitTimeout  = "50ms"
	lowFixesJobSeconds   = "0.6"
	lowFixesJobFinishMax = 10 * time.Second
	lowFixesTreeFiles    = 20
)

func TestMovePath_RefusesTheWorkspaceAndProtectedRoots(t *testing.T) {
	t.Parallel()

	protected := filepath.Join(t.TempDir(), "session")
	require.NoError(t, os.MkdirAll(protected, newDirectoryMode))

	exec, err := NewExecutor(Options{
		Workspace:          t.TempDir(),
		ProtectedDirectory: protected,
	})
	require.NoError(t, err)

	tests := []struct {
		name   string
		source string
	}{
		{name: "dot", source: "."},
		{name: "workspace path", source: exec.Workspace()},
		{name: "protected directory", source: protected},
		{name: "filesystem root", source: rootPath},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			_, err := exec.MovePath(context.Background(), MovePathInput{
				Source:      test.source,
				Destination: filepath.Join(exec.Workspace(), "elsewhere"),
			})

			require.ErrorIs(t, err, commerr.ErrValidationFailed)
			assert.DirExists(t, exec.Workspace())
		})
	}
}

func TestWaitJob_TimeoutLeavesTheForegroundOwnerInPlace(t *testing.T) {
	t.Parallel()

	publisher := &stubPublisher{}
	executor := newTestJobExecutorWithPublisher(t, publisher, Limits{})

	job, err := executor.jobs.Start(context.Background(), StartJobInput{
		Command:   "sleep " + lowFixesJobSeconds,
		Directory: executor.Workspace(),
		Purpose:   commandTestPurpose,
		Awaited:   true,
	})
	require.NoError(t, err)

	_, err = executor.WaitJob(context.Background(), WaitJobInput{
		JobID:   job.ID,
		Timeout: lowFixesWaitTimeout,
	})
	require.NoError(t, err)

	select {
	case <-job.Done():
	case <-time.After(lowFixesJobFinishMax):
		t.Fatal("job never finished")
	}

	assert.Empty(t, publisher.all(),
		"the awaiting caller reports the result, so no event is published")
}

func TestJobRegistry_StartKeepsTheLaunchCause(t *testing.T) {
	t.Parallel()

	registry := newTestRegistry(t, nil)
	missing := filepath.Join(t.TempDir(), "no-such-directory")

	_, err := registry.Start(context.Background(), StartJobInput{
		Command:   "true",
		Directory: missing,
		Purpose:   jobTestPurpose,
	})

	require.ErrorIs(t, err, ErrCommandStartFailed)
	assert.Contains(t, err.Error(), "no such file or directory")
}

func TestCountTreeEntries_StopsPastTheLimitAndHonoursCancellation(
	t *testing.T,
) {
	t.Parallel()

	exec := newTestExecutor(t)
	root := filepath.Join(exec.Workspace(), "tree")
	require.NoError(t, os.MkdirAll(root, newDirectoryMode))

	for index := range lowFixesTreeFiles {
		name := filepath.Join(root, "file-"+strconv.Itoa(index))
		require.NoError(t, os.WriteFile(name, nil, newFileMode))
	}

	t.Run("stops once the count passes the limit", func(t *testing.T) {
		t.Parallel()

		total, err := exec.countTreeEntries(context.Background(), root, 3)
		require.NoError(t, err)
		assert.Equal(t, 4, total)
	})

	t.Run("counts the whole tree under the limit", func(t *testing.T) {
		t.Parallel()

		total, err := exec.countTreeEntries(
			context.Background(), root, 1000,
		)
		require.NoError(t, err)
		assert.Equal(t, lowFixesTreeFiles+1, total)
	})

	t.Run("a canceled context stops the walk", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		_, err := exec.countTreeEntries(ctx, root, 1000)
		require.ErrorIs(t, err, context.Canceled)
	})
}

func TestPDFText_CanceledContextStopsExtraction(t *testing.T) {
	t.Parallel()

	content := buildTestPDF(t, "First page words", "Second page words")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, _, err := pdfText(ctx, content)
	require.ErrorIs(t, err, context.Canceled)

	text, pages, err := pdfText(context.Background(), content)
	require.NoError(t, err)
	assert.Equal(t, 2, pages)
	assert.Contains(t, text, "First page words")
}
