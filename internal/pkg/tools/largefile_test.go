package tools

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	largeFileWriteLimit = 16
	largeFileBytes      = 4 * largeFileWriteLimit
)

// newLargeFileFixture returns an executor whose MaxWriteBytes is far below
// the size of a file it has read, so the file's hash was recorded the way
// readFile records it.
func newLargeFileFixture(t *testing.T) (*Executor, string, string) {
	t.Helper()

	exec := newTestExecutorWithLimits(t, Limits{
		MaxWriteBytes: largeFileWriteLimit,
	})
	path := filepath.Join(exec.Workspace(), "large.txt")
	content := make([]byte, largeFileBytes)

	for index := range content {
		content[index] = 'x'
	}

	require.NoError(t, os.WriteFile(path, content, newFileMode))

	hash := hashBytes(content)
	exec.observeContent(path, hash)

	return exec, path, hash
}

func TestLargeFile_ReplaceMoveRemoveHashItWithoutTheWriteLimit(t *testing.T) {
	t.Parallel()

	t.Run("replace", func(t *testing.T) {
		t.Parallel()

		exec, path, hash := newLargeFileFixture(t)

		_, err := exec.WriteFile(context.Background(), WriteFileInput{
			Path:           path,
			Content:        "small",
			ExpectedSHA256: hash,
		})
		require.NoError(t, err)

		updated, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, "small", string(updated))
	})

	t.Run("move", func(t *testing.T) {
		t.Parallel()

		exec, path, _ := newLargeFileFixture(t)
		destination := filepath.Join(exec.Workspace(), "moved.txt")

		_, err := exec.MovePath(context.Background(), MovePathInput{
			Source:      path,
			Destination: destination,
		})
		require.NoError(t, err)
		assert.FileExists(t, destination)
	})

	t.Run("remove", func(t *testing.T) {
		t.Parallel()

		exec, path, hash := newLargeFileFixture(t)

		_, err := exec.RemovePath(context.Background(), RemovePathInput{
			Path:           path,
			ExpectedSHA256: hash,
		})
		require.NoError(t, err)
		assert.NoFileExists(t, path)
	})

	t.Run("stale hash is still refused", func(t *testing.T) {
		t.Parallel()

		exec, path, _ := newLargeFileFixture(t)

		_, err := exec.RemovePath(context.Background(), RemovePathInput{
			Path:           path,
			ExpectedSHA256: hashBytes([]byte("other")),
		})
		require.ErrorIs(t, err, ErrStaleHash)
		assert.FileExists(t, path)
	})

	t.Run("changed content is refused", func(t *testing.T) {
		t.Parallel()

		exec, path, hash := newLargeFileFixture(t)
		require.NoError(t, os.WriteFile(path, []byte("changed"), newFileMode))

		_, err := exec.RemovePath(context.Background(), RemovePathInput{
			Path:           path,
			ExpectedSHA256: hash,
		})
		require.ErrorIs(t, err, ErrStaleHash)
	})
}
