package control

import (
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/peen/internal/pkg/workspacefs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// vanishingReader lists a real directory and then reports the named entry as
// gone when it is inspected, as an entry the agent removes between the two
// calls would be.
type vanishingReader struct {
	workspacefs.Reader

	directory string
	vanished  string
	failure   error
}

func (r vanishingReader) ReadDir(string) ([]fs.DirEntry, error) {
	return os.ReadDir(r.directory)
}

func (r vanishingReader) Lstat(name string) (fs.FileInfo, error) {
	if name == r.vanished {
		return nil, r.failure
	}

	return os.Lstat(filepath.Join(r.directory, name))
}

func TestListWorkspaceEntriesSkipsAnEntryRemovedDuringTheListing(
	t *testing.T,
) {
	directory := t.TempDir()

	for _, name := range []string{"a.txt", "gone.tmp", "z.txt"} {
		require.NoError(t, os.WriteFile(filepath.Join(directory, name),
			[]byte("x"), workspaceFileMode))
	}

	reader := vanishingReader{
		directory: directory, vanished: "gone.tmp",
		failure: &fs.PathError{
			Op: "lstat", Path: "gone.tmp", Err: fs.ErrNotExist,
		},
	}

	entries, err := listWorkspaceEntries(t.Context(), reader, ".")
	require.NoError(t, err)

	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name)
	}

	assert.Equal(t, []string{"a.txt", "z.txt"}, names)
}

func TestListWorkspaceEntriesStillFailsOnOtherInspectionErrors(t *testing.T) {
	directory := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(directory, "a.txt"),
		[]byte("x"), workspaceFileMode))

	reader := vanishingReader{
		directory: directory, vanished: "a.txt",
		failure: &fs.PathError{
			Op: "lstat", Path: "a.txt", Err: syscall.EACCES,
		},
	}

	_, err := listWorkspaceEntries(t.Context(), reader, ".")
	require.ErrorIs(t, err, commerr.ErrPermissionDenied)
}
