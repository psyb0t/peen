package db

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewFileAutoVacuumPragmaAppliesOnlyToAnEmptyFile(t *testing.T) {
	t.Parallel()

	directory := t.TempDir()
	empty := filepath.Join(directory, "empty.db")
	used := filepath.Join(directory, "used.db")

	require.NoError(t, os.WriteFile(empty, nil, sqliteFileMode))
	require.NoError(t, os.WriteFile(used, []byte("SQLite format 3"),
		sqliteFileMode))

	assert.Equal(t, "_pragma=auto_vacuum(2)&", newFileAutoVacuumPragma(empty))
	assert.Empty(t, newFileAutoVacuumPragma(used),
		"a pragma on every connection would take a write lock on each")
	assert.Empty(t, newFileAutoVacuumPragma(filepath.Join(directory, "no.db")))
	assert.Empty(t, newFileAutoVacuumPragma(sqliteMemoryPath))
}

func TestReopenedDatabaseKeepsIncrementalAutoVacuumWithoutThePragma(
	t *testing.T,
) {
	t.Parallel()

	directory := t.TempDir()

	first, err := OpenWorkflowStorage(t.Context(), Config{Directory: directory})
	require.NoError(t, err)
	require.NoError(t, first.Close())

	second, err := OpenWorkflowStorage(t.Context(), Config{Directory: directory})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, second.Close()) })

	var mode int

	require.NoError(t, second.SQLDB().QueryRowContext(t.Context(),
		"PRAGMA auto_vacuum").Scan(&mode))
	assert.Equal(t, sqliteAutoVacuumIncremental, mode)
}
