package peen

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/psyb0t/elelem/elelemtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A Close that fails after SQLite is closed must be finishable by calling it
// again. The retry skips the shutdown and the database close, which need the
// database, and completes the cleanup that failed.
func TestCloseRetryFinishesCleanupAfterStateIsClosed(t *testing.T) {
	t.Parallel()

	runtime, err := New(
		workflowEmbeddingOptions(t, elelemtest.NewScriptedDriver()),
	)
	require.NoError(t, err)

	healthy := runtime.temporaryState
	blocker := filepath.Join(t.TempDir(), "blocker")
	require.NoError(t, os.WriteFile(blocker, nil, 0o600))

	// RemoveAll cannot reach a path beneath a regular file.
	runtime.temporaryState = filepath.Join(blocker, "state")

	require.Error(t, runtime.Close(context.Background()))
	assert.False(t, runtime.closed.Load(), "a failed close is not final")

	runtime.temporaryState = healthy

	require.NoError(t, runtime.Close(context.Background()))
	assert.True(t, runtime.closed.Load())
	require.NoError(t, runtime.Close(context.Background()), "closing again")
}
