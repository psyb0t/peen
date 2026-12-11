package testinfra

import (
	"context"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	tcexec "github.com/testcontainers/testcontainers-go/exec"
)

var errFakeCopy = errors.New("fake copy failure")

// fakeStateContainer answers only what the state-file helpers call. Any other
// method panics on the nil embedded Container, which a test would show.
type fakeStateContainer struct {
	testcontainers.Container

	files       map[string]string
	copyErr     error
	existsCode  int
	backupCode  int
	backupFiles map[string]string
	execs       [][]string
}

func (f *fakeStateContainer) CopyFileFromContainer(
	_ context.Context,
	filePath string,
) (io.ReadCloser, error) {
	if f.copyErr != nil {
		return nil, f.copyErr
	}

	content, found := f.files[filePath]
	if !found {
		return nil, errFakeCopy
	}

	return io.NopCloser(strings.NewReader(content)), nil
}

func (f *fakeStateContainer) Exec(
	_ context.Context,
	command []string,
	_ ...tcexec.ProcessOption,
) (int, io.Reader, error) {
	f.execs = append(f.execs, command)

	switch command[0] {
	case "test":
		return f.existsCode, strings.NewReader(""), nil
	case "sqlite3":
		if f.backupCode == 0 {
			maps.Copy(f.files, f.backupFiles)
		}

		return f.backupCode, strings.NewReader("backup failed"), nil
	default:
		return 0, strings.NewReader(""), nil
	}
}

func TestCopyStateFilesReturnsAFailedCopyOfAFileThatExists(t *testing.T) {
	t.Parallel()

	infra := &Infra{App: &fakeStateContainer{copyErr: errFakeCopy}}

	err := infra.CopyStateFiles(t.Context(), t.TempDir(), "metrics.db")

	require.Error(t, err, "a copy error for a file that exists must surface")
	require.ErrorIs(t, err, errFakeCopy)
}

func TestCopyStateFilesSkipsAFileThatDoesNotExist(t *testing.T) {
	t.Parallel()

	infra := &Infra{App: &fakeStateContainer{
		copyErr: errFakeCopy, existsCode: 1,
	}}
	directory := t.TempDir()

	require.NoError(t, infra.CopyStateFiles(
		t.Context(), directory, "metrics.db-wal"))
	assert.NoFileExists(t, filepath.Join(directory, "metrics.db-wal"))
}

func TestCopyStateFilesWritesWhatTheContainerHolds(t *testing.T) {
	t.Parallel()

	infra := &Infra{App: &fakeStateContainer{files: map[string]string{
		appStateDirectory + "/metrics.db": "database bytes",
	}}}
	directory := t.TempDir()

	require.NoError(t, infra.CopyStateFiles(
		t.Context(), directory, "metrics.db"))

	content, err := os.ReadFile(filepath.Join(directory, "metrics.db"))
	require.NoError(t, err)
	assert.Equal(t, "database bytes", string(content))
}

func TestSnapshotStateDatabaseCopiesOneBackupFile(t *testing.T) {
	t.Parallel()

	snapshot := appStateDirectory + "/metrics.db" + stateSnapshotSuffix
	container := &fakeStateContainer{
		files:       map[string]string{},
		backupFiles: map[string]string{snapshot: "consistent bytes"},
	}
	infra := &Infra{App: container}
	directory := t.TempDir()

	require.NoError(t, infra.SnapshotStateDatabase(
		t.Context(), directory, "metrics.db"))

	content, err := os.ReadFile(filepath.Join(directory, "metrics.db"))
	require.NoError(t, err)
	assert.Equal(t, "consistent bytes", string(content))
	assert.NoFileExists(t, filepath.Join(directory, "metrics.db-wal"))
	assert.NoFileExists(t, filepath.Join(directory, "metrics.db"+stateSnapshotSuffix))

	commands := make([]string, 0, len(container.execs))
	for _, command := range container.execs {
		commands = append(commands, command[0])
	}

	assert.Equal(t, []string{"sqlite3", "rm"}, commands,
		"the backup runs once and the scratch file is removed")
}

func TestSnapshotStateDatabaseReportsAFailedBackup(t *testing.T) {
	t.Parallel()

	infra := &Infra{App: &fakeStateContainer{
		files: map[string]string{}, backupCode: 1,
	}}

	err := infra.SnapshotStateDatabase(t.Context(), t.TempDir(), "metrics.db")

	require.Error(t, err)
	assert.Contains(t, err.Error(), "backup failed")
}
