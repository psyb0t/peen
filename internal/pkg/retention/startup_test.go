package retention

import (
	"bytes"
	"database/sql"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// legacyFile creates a database file the way an older Peen did, with the
// default auto_vacuum mode and free pages from deleted rows.
func legacyFile(t *testing.T, name string) ConvertTarget {
	t.Helper()

	path := filepath.Join(t.TempDir(), name+".db")

	database, err := sql.Open("sqlite", "file:"+path)
	require.NoError(t, err)
	database.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, database.Close()) })

	vacuumFill(t, database)

	_, err = database.ExecContext(t.Context(),
		"DELETE FROM items WHERE id % 2 = 0")
	require.NoError(t, err)

	require.Zero(t, vacuumPragma(t, database, "auto_vacuum"))

	return ConvertTarget{Name: name, Path: path, Database: database}
}

// captureLogs replaces the process logger for one test. A test that calls it
// must not run in parallel.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()

	previous := slog.Default()
	buffer := &bytes.Buffer{}

	slog.SetDefault(slog.New(slog.NewTextHandler(buffer, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	return buffer
}

func TestConvertOnStartConvertsEveryTargetAndLogsTheSizes(t *testing.T) {
	logs := captureLogs(t)
	sessions := legacyFile(t, "sessions")
	workflows := legacyFile(t, "workflows")

	sizeBefore := fileBytes(sessions.Path)
	require.Positive(t, sizeBefore)

	err := ConvertOnStart(t.Context(), []ConvertTarget{sessions, workflows})
	require.NoError(t, err)

	for _, target := range []ConvertTarget{sessions, workflows} {
		assert.Equal(t, autoVacuumIncremental,
			vacuumPragma(t, target.Database, "auto_vacuum"), target.Name)
	}

	assert.Less(t, fileBytes(sessions.Path), sizeBefore,
		"the rebuild drops the free pages")
	assert.Contains(t, logs.String(), "converted database to incremental")
	assert.Contains(t, logs.String(), "database=sessions")
	assert.Contains(t, logs.String(), "bytes_before=")
	assert.Contains(t, logs.String(), "bytes_after=")
}

func TestConvertOnStartLeavesAConvertedFileAlone(t *testing.T) {
	logs := captureLogs(t)
	target := legacyFile(t, "sessions")

	require.NoError(t, ConvertOnStart(t.Context(), []ConvertTarget{target}))
	logs.Reset()

	require.NoError(t, ConvertOnStart(t.Context(), []ConvertTarget{target}))
	assert.Contains(t, logs.String(), "already uses incremental")
	assert.NotContains(t, logs.String(), "converted database")
}

func TestConvertOnStartStopsAtTheFirstFailedVacuum(t *testing.T) {
	logs := captureLogs(t)
	first := legacyFile(t, "sessions")

	// A read-only connection cannot rebuild its file.
	readOnly, err := sql.Open("sqlite", "file:"+first.Path+"?mode=ro")
	require.NoError(t, err)
	readOnly.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, readOnly.Close()) })

	broken := ConvertTarget{
		Name: "sessions", Path: first.Path, Database: readOnly,
	}
	after := legacyFile(t, "workflows")

	err = ConvertOnStart(t.Context(), []ConvertTarget{broken, after})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "PEEN_VACUUM_ON_START")
	assert.Contains(t, err.Error(), "sessions.db")
	assert.Zero(t, vacuumPragma(t, after.Database, "auto_vacuum"),
		"no file after the failed one is touched")
	assert.Zero(t, vacuumPragma(t, first.Database, "auto_vacuum"),
		"a failed rebuild leaves the file as it was")
	assert.NotContains(t, logs.String(), "converted database")
}

// A writer holding the file stops the rebuild. The conversion reports it and
// the file keeps its mode, so the controller can refuse to start.
func TestConvertOnStartFailsWhileAnotherWriterHoldsTheFile(t *testing.T) {
	captureLogs(t)
	target := legacyFile(t, "sessions")

	holder, err := sql.Open("sqlite", "file:"+target.Path)
	require.NoError(t, err)
	holder.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, holder.Close()) })

	transaction, err := holder.BeginTx(t.Context(), nil)
	require.NoError(t, err)

	_, err = transaction.ExecContext(t.Context(),
		"INSERT INTO items (id, body) VALUES (-1, 'held')")
	require.NoError(t, err)

	err = ConvertOnStart(t.Context(), []ConvertTarget{target})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "PEEN_VACUUM_ON_START")
	require.NoError(t, transaction.Rollback())
	assert.Zero(t, vacuumPragma(t, target.Database, "auto_vacuum"))
}

func TestConvertOnStartRefusesAMissingDatabase(t *testing.T) {
	captureLogs(t)

	err := ConvertOnStart(t.Context(), []ConvertTarget{{Name: "sessions"}})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "PEEN_VACUUM_ON_START")
}

func TestConvertOnStartWithNoTargetsDoesNothing(t *testing.T) {
	captureLogs(t)

	require.NoError(t, ConvertOnStart(t.Context(), nil))
}
