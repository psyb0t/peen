package controlcore

import (
	"bytes"
	"database/sql"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	peenconfig "github.com/psyb0t/peen/internal/pkg/config"
	"github.com/psyb0t/peen/internal/pkg/db"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests do not call t.Parallel: they replace the process logger and open
// the durable store, which is process-global state.
const (
	retentionTestInterval    = 30 * time.Millisecond
	retentionTestWait        = 20 * time.Second
	retentionTestPassMessage = "retention pass"

	autoVacuumNone        = 0
	autoVacuumIncremental = 2
)

// lockedBuffer is a log destination the runner goroutine may write while a
// test reads.
type lockedBuffer struct {
	mutex  sync.Mutex
	buffer bytes.Buffer
}

func (b *lockedBuffer) Write(data []byte) (int, error) {
	b.mutex.Lock()
	defer b.mutex.Unlock()

	return b.buffer.Write(data)
}

func (b *lockedBuffer) count(text string) int {
	b.mutex.Lock()
	defer b.mutex.Unlock()

	return strings.Count(b.buffer.String(), text)
}

func captureProcessLogs(t *testing.T) *lockedBuffer {
	t.Helper()

	previous := slog.Default()
	buffer := &lockedBuffer{}

	slog.SetDefault(slog.New(slog.NewTextHandler(buffer, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	return buffer
}

func autoVacuumMode(t *testing.T, path string) int {
	t.Helper()

	database, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	require.NoError(t, err)

	defer func() { require.NoError(t, database.Close()) }()

	var mode int

	require.NoError(t, database.QueryRowContext(t.Context(),
		"PRAGMA auto_vacuum").Scan(&mode))

	return mode
}

// createLegacyState creates the three state files the way an older Peen did:
// the current schema and the default auto_vacuum mode.
func createLegacyState(t *testing.T, directory string) {
	t.Helper()

	config := db.Config{Directory: directory}

	handle, err := db.Open(t.Context(), config)
	require.NoError(t, err)

	workflows, err := db.OpenWorkflowStorage(t.Context(), config)
	require.NoError(t, err)

	metricsStorage, err := db.OpenMetricsStorage(t.Context(), config)
	require.NoError(t, err)

	require.NoError(t, workflows.Close())
	require.NoError(t, metricsStorage.Close())
	require.NoError(t, handle.Close())

	for _, path := range db.DatabaseFiles(directory) {
		database, err := sql.Open("sqlite", "file:"+path)
		require.NoError(t, err)

		_, err = database.ExecContext(t.Context(),
			"PRAGMA auto_vacuum = NONE")
		require.NoError(t, err)
		_, err = database.ExecContext(t.Context(), "VACUUM")
		require.NoError(t, err)
		require.NoError(t, database.Close())

		require.Equal(t, autoVacuumNone, autoVacuumMode(t, path), path)
	}
}

func TestControlCoreRunsTheRetentionRunnerUntilShutdown(t *testing.T) {
	logs := captureProcessLogs(t)
	fixture := newCoreFixtureWith(t, func(config *peenconfig.Config) {
		config.RetentionInterval = retentionTestInterval
	})
	stop := runCoreService(t, fixture)

	require.NotNil(t, fixture.service.retentionRunner)
	assert.Equal(t, retentionTestInterval,
		fixture.service.retentionRunner.FirstPassDelay())

	require.Eventually(t, func() bool {
		return logs.count(retentionTestPassMessage) >= 2
	}, retentionTestWait, retentionTestInterval,
		"the retention runner never completed a pass")

	stop()

	passes := logs.count(retentionTestPassMessage)

	time.Sleep(5 * retentionTestInterval)

	assert.Equal(t, passes, logs.count(retentionTestPassMessage),
		"a pass ran after the controller stopped")
	assert.Zero(t, logs.count("retention step failed"))
}

func TestControlCoreConvertsLegacyFilesWhenAskedAndOnlyThen(t *testing.T) {
	testCases := []struct {
		name         string
		vacuumOnBoot bool
		wantMode     int
	}{
		{"converted when asked", true, autoVacuumIncremental},
		{"left alone by default", false, autoVacuumNone},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			captureProcessLogs(t)

			fixture := newCoreFixtureWith(t,
				func(config *peenconfig.Config) {
					config.VacuumOnStart = tc.vacuumOnBoot
				})

			createLegacyState(t, fixture.config.StateDirectory)

			stop := runCoreService(t, fixture)
			stop()

			for name, path := range db.DatabaseFiles(
				fixture.config.StateDirectory) {
				assert.Equal(t, tc.wantMode, autoVacuumMode(t, path), name)
			}
		})
	}
}

func TestConvertOnStartRefusesWhenAFileCannotBeRebuilt(t *testing.T) {
	captureProcessLogs(t)

	directory := filepath.Join(t.TempDir(), "state")

	handle, err := db.Open(t.Context(), db.Config{Directory: directory})
	require.NoError(t, err)
	require.NoError(t, handle.Close())

	config := peenconfig.Config{StateDirectory: directory, VacuumOnStart: true}

	err = convertOnStart(t.Context(), config, handle)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "PEEN_VACUUM_ON_START")

	config.VacuumOnStart = false

	require.NoError(t, convertOnStart(t.Context(), config, handle),
		"without the setting nothing touches the files")
}
