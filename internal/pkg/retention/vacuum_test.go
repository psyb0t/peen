package retention

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/peen/internal/pkg/contentblob"
	"github.com/psyb0t/peen/internal/pkg/db"
	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	vacuumTestBlobCount   = 400
	vacuumTestBlobBytes   = 6000
	vacuumTestPartialPage = 50
	vacuumTestRows        = 300
)

func vacuumPragma(t *testing.T, database *sql.DB, pragma string) int {
	t.Helper()

	var value int

	row := database.QueryRowContext( // nosemgrep // Test constant pragma name.
		t.Context(), "PRAGMA "+pragma)
	require.NoError(t, row.Scan(&value))

	return value
}

// vacuumRawFile opens a file the way an older Peen did: no auto_vacuum
// setting, so the mode is the SQLite default of none.
func vacuumRawFile(t *testing.T) *sql.DB {
	t.Helper()

	database, err := sql.Open("sqlite",
		"file:"+filepath.Join(t.TempDir(), "legacy.db"))
	require.NoError(t, err)
	database.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, database.Close()) })

	return database
}

func vacuumFill(t *testing.T, database *sql.DB) {
	t.Helper()

	_, err := database.ExecContext(t.Context(),
		"CREATE TABLE IF NOT EXISTS items (id INTEGER PRIMARY KEY, body TEXT)")
	require.NoError(t, err)

	body := strings.Repeat("x", vacuumTestBlobBytes)
	for index := range vacuumTestRows {
		_, err = database.ExecContext(t.Context(),
			"INSERT INTO items (id, body) VALUES (?, ?)", index, body)
		require.NoError(t, err)
	}
}

func TestNewDatabaseFilesUseIncrementalAutoVacuum(t *testing.T) {
	t.Parallel()

	directory := t.TempDir()
	config := db.Config{Directory: directory}

	handle, err := db.Open(t.Context(), config)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, handle.Close()) })

	workflows, err := db.OpenWorkflowStorage(t.Context(), config)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, workflows.Close()) })

	metrics, err := db.OpenMetricsStorage(t.Context(), config)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, metrics.Close()) })

	assert.Equal(t, autoVacuumIncremental,
		vacuumPragma(t, handle.SQLDB(), "auto_vacuum"), "peen.db")
	assert.Equal(t, autoVacuumIncremental,
		vacuumPragma(t, workflows.SQLDB(), "auto_vacuum"), "workflows.db")
	assert.Equal(t, autoVacuumIncremental,
		vacuumPragma(t, metrics.SQLDB(), "auto_vacuum"), "metrics.db")
}

func TestIncrementalVacuumReturnsFreedPagesToTheFile(t *testing.T) {
	t.Parallel()

	handle, err := db.Open(t.Context(), db.Config{Directory: t.TempDir()})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, handle.Close()) })

	database := handle.SQLDB()
	blobs := make([]*models.ContentBlob, 0, vacuumTestBlobCount)

	for index := range vacuumTestBlobCount {
		data := fmt.Appendf(nil, `"%d%s"`, index,
			strings.Repeat("y", vacuumTestBlobBytes))
		blobs = append(blobs, &models.ContentBlob{
			Hash: contentblob.Hash(data), Data: data,
		})
	}

	require.NoError(t, handle.GormDB.WithContext(t.Context()).
		CreateInBatches(blobs, 100).Error)

	_, err = database.ExecContext(t.Context(), "DELETE FROM content_blobs")
	require.NoError(t, err)

	freeBefore := vacuumPragma(t, database, "freelist_count")
	pagesBefore := vacuumPragma(t, database, "page_count")
	require.Greater(t, freeBefore, vacuumTestPartialPage)

	freed, err := IncrementalVacuum(t.Context(), database,
		vacuumTestPartialPage)
	require.NoError(t, err)
	assert.Equal(t, vacuumTestPartialPage, freed,
		"one call frees at most the pages it was given")
	assert.Equal(t, freeBefore-vacuumTestPartialPage,
		vacuumPragma(t, database, "freelist_count"))
	assert.Equal(t, pagesBefore-vacuumTestPartialPage,
		vacuumPragma(t, database, "page_count"))

	freed, err = IncrementalVacuum(t.Context(), database, pagesBefore)
	require.NoError(t, err)
	assert.Equal(t, freeBefore-vacuumTestPartialPage, freed)
	assert.Zero(t, vacuumPragma(t, database, "freelist_count"))

	freed, err = IncrementalVacuum(t.Context(), database, pagesBefore)
	require.NoError(t, err)
	assert.Zero(t, freed, "nothing is left to free")
}

func TestIncrementalVacuumLeavesAFileInTheOldModeAlone(t *testing.T) {
	t.Parallel()

	database := vacuumRawFile(t)
	vacuumFill(t, database)

	_, err := database.ExecContext(t.Context(), "DELETE FROM items")
	require.NoError(t, err)

	free := vacuumPragma(t, database, "freelist_count")
	require.Positive(t, free)

	freed, err := IncrementalVacuum(t.Context(), database, free)
	require.NoError(t, err)
	assert.Zero(t, freed)
	assert.Equal(t, free, vacuumPragma(t, database, "freelist_count"))
}

func TestConvertToIncrementalVacuumKeepsEveryRow(t *testing.T) {
	t.Parallel()

	database := vacuumRawFile(t)
	vacuumFill(t, database)

	_, err := database.ExecContext(t.Context(),
		"DELETE FROM items WHERE id % 2 = 0")
	require.NoError(t, err)

	require.Zero(t, vacuumPragma(t, database, "auto_vacuum"))
	require.Positive(t, vacuumPragma(t, database, "freelist_count"))

	converted, err := ConvertToIncrementalVacuum(t.Context(), database)
	require.NoError(t, err)
	assert.True(t, converted)
	assert.Equal(t, autoVacuumIncremental,
		vacuumPragma(t, database, "auto_vacuum"))
	assert.Zero(t, vacuumPragma(t, database, "freelist_count"),
		"the rebuild leaves no free pages")

	var count, odd int

	require.NoError(t, database.QueryRowContext(t.Context(),
		"SELECT COUNT(*), SUM(id % 2) FROM items").Scan(&count, &odd))
	assert.Equal(t, vacuumTestRows/2, count)
	assert.Equal(t, vacuumTestRows/2, odd, "only the odd ids remain")

	var body string

	require.NoError(t, database.QueryRowContext(t.Context(),
		"SELECT body FROM items WHERE id = 1").Scan(&body))
	assert.Equal(t, strings.Repeat("x", vacuumTestBlobBytes), body)

	again, err := ConvertToIncrementalVacuum(t.Context(), database)
	require.NoError(t, err)
	assert.False(t, again, "a converted file is left alone")
}

func TestConvertToIncrementalVacuumSkipsAFileCreatedIncremental(t *testing.T) {
	t.Parallel()

	handle, err := db.Open(t.Context(), db.Config{Directory: t.TempDir()})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, handle.Close()) })

	converted, err := ConvertToIncrementalVacuum(t.Context(), handle.SQLDB())
	require.NoError(t, err)
	assert.False(t, converted)
}

func TestVacuumRefusesBadArgumentsAndACancelledContext(t *testing.T) {
	t.Parallel()

	database := vacuumRawFile(t)

	_, err := IncrementalVacuum(t.Context(), nil, 1)
	require.ErrorIs(t, err, commerr.ErrRequiredFieldNotSet)

	_, err = IncrementalVacuum(t.Context(), database, 0)
	require.ErrorIs(t, err, commerr.ErrInvalidArgument)

	_, err = ConvertToIncrementalVacuum(t.Context(), nil)
	require.ErrorIs(t, err, commerr.ErrRequiredFieldNotSet)

	cancelled, cancel := context.WithCancel(t.Context())
	cancel()

	_, err = IncrementalVacuum(cancelled, database, 1)
	require.ErrorIs(t, err, context.Canceled)

	converted, err := ConvertToIncrementalVacuum(cancelled, database)
	require.ErrorIs(t, err, context.Canceled)
	assert.False(t, converted)
	assert.Zero(t, vacuumPragma(t, database, "auto_vacuum"),
		"a cancelled conversion changes nothing")
}
