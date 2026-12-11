package workspacefs

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	rootTestFileMode = fs.FileMode(0o644)
	rootTestDirMode  = fs.FileMode(0o755)
)

func newRootFixture(t *testing.T) (Root, string) {
	t.Helper()

	directory := t.TempDir()
	handle, err := os.OpenRoot(directory)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, handle.Close()) })

	return Root{Handle: handle}, directory
}

func TestRootRealPath(t *testing.T) {
	t.Parallel()

	root, directory := newRootFixture(t)
	require.NoError(t, os.WriteFile(
		filepath.Join(directory, "target.txt"), []byte("t"), rootTestFileMode))
	require.NoError(t, os.Mkdir(filepath.Join(directory, "sub"), rootTestDirMode))

	links := map[string]string{
		"relative":  "target.txt",
		"chain":     "relative",
		"sub/up":    "../target.txt",
		"climb":     "../outside",
		"absolute":  filepath.Join(directory, "target.txt"),
		"loopA":     "loopB",
		"loopB":     "loopA",
		"dangling":  "missing.txt",
		"sub/climb": "../../outside",
	}
	for name, target := range links {
		require.NoError(t, os.Symlink(target, filepath.Join(directory, name)))
	}

	tests := []struct {
		name    string
		input   string
		want    string
		wantErr error
	}{
		{name: "plain file", input: "target.txt", want: "target.txt"},
		{name: "relative link", input: "relative", want: "target.txt"},
		{name: "chained links", input: "chain", want: "target.txt"},
		{name: "link that climbs within the root", input: "sub/up", want: "target.txt"},
		{name: "link that climbs out", input: "climb", wantErr: fs.ErrInvalid},
		{name: "nested link that climbs out", input: "sub/climb", wantErr: fs.ErrInvalid},
		{name: "absolute link", input: "absolute", wantErr: fs.ErrPermission},
		{name: "loop", input: "loopA", wantErr: fs.ErrInvalid},
		{name: "missing leaf", input: "nothing.txt", wantErr: fs.ErrNotExist},
		{name: "dangling link", input: "dangling", wantErr: fs.ErrNotExist},
		{name: "invalid path", input: "../x", wantErr: fs.ErrInvalid},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got, err := root.RealPath(test.input)
			if test.wantErr != nil {
				require.ErrorIs(t, err, test.wantErr)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, test.want, got)
		})
	}
}

func TestRootCreateExclusiveRefusesAnExistingFile(t *testing.T) {
	t.Parallel()

	root, directory := newRootFixture(t)
	require.NoError(t, root.CreateExclusive("a.txt", []byte("first"), rootTestFileMode))

	err := root.CreateExclusive("a.txt", []byte("second"), rootTestFileMode)
	require.ErrorIs(t, err, fs.ErrExist)

	content, err := os.ReadFile(filepath.Join(directory, "a.txt"))
	require.NoError(t, err)
	assert.Equal(t, "first", string(content))

	entries, err := os.ReadDir(directory)
	require.NoError(t, err)
	assert.Len(t, entries, 1, "no temporary file is left behind")
}

func TestRootWriteFileAtomicWritesThroughASymlink(t *testing.T) {
	t.Parallel()

	root, directory := newRootFixture(t)
	require.NoError(t, os.WriteFile(
		filepath.Join(directory, "real.txt"), []byte("old"), rootTestFileMode))
	require.NoError(t, os.Symlink("real.txt", filepath.Join(directory, "link.txt")))

	require.NoError(t, root.WriteFileAtomic("link.txt", []byte("new"), rootTestFileMode))

	content, err := os.ReadFile(filepath.Join(directory, "real.txt"))
	require.NoError(t, err)
	assert.Equal(t, "new", string(content))

	info, err := os.Lstat(filepath.Join(directory, "link.txt"))
	require.NoError(t, err)
	assert.NotZero(t, info.Mode()&fs.ModeSymlink, "the link itself is kept")
}

func TestRootRenameNoReplace(t *testing.T) {
	t.Parallel()

	root, directory := newRootFixture(t)
	require.NoError(t, os.WriteFile(filepath.Join(directory, "a"), []byte("a"), rootTestFileMode))
	require.NoError(t, os.WriteFile(filepath.Join(directory, "b"), []byte("b"), rootTestFileMode))

	require.ErrorIs(t, root.RenameNoReplace("a", "b"), fs.ErrExist)
	require.NoError(t, root.RenameNoReplace("a", "c"))
	assert.NoFileExists(t, filepath.Join(directory, "a"))
	assert.FileExists(t, filepath.Join(directory, "c"))
	require.Error(t, root.RenameNoReplace("c", "../escaped"))
}

func TestHostFilesystem(t *testing.T) {
	t.Parallel()

	directory := t.TempDir()
	host := Host{Directory: directory}

	require.NoError(t, host.CreateExclusive("a.txt", []byte("one"), rootTestFileMode))
	require.ErrorIs(t, host.CreateExclusive("a.txt", []byte("two"), rootTestFileMode), fs.ErrExist)

	require.NoError(t, os.Symlink("a.txt", filepath.Join(directory, "link.txt")))
	require.NoError(t, host.WriteFileAtomic("link.txt", []byte("three"), rootTestFileMode))

	content, err := host.ReadFile("a.txt")
	require.NoError(t, err)
	assert.Equal(t, "three", string(content))

	resolved, err := host.RealPath("link.txt")
	require.NoError(t, err)
	realDirectory, err := filepath.EvalSymlinks(directory)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(realDirectory, "a.txt"), resolved)

	require.ErrorIs(t, host.RenameNoReplace("a.txt", "link.txt"), fs.ErrExist)
	require.NoError(t, host.RenameNoReplace("a.txt", "b.txt"))

	_, err = host.Stat("a.txt")
	require.ErrorIs(t, err, fs.ErrNotExist)
}

type failingLstatReader struct {
	Reader

	err error
}

func (r failingLstatReader) Lstat(string) (fs.FileInfo, error) {
	return nil, r.err
}

func TestWalkDirReportsALstatFailureToTheCallback(t *testing.T) {
	t.Parallel()

	reader := failingLstatReader{Reader: ReadOnly{}, err: fs.ErrNotExist}

	var seen error

	err := WalkDir(reader, "missing", func(_ string, _ fs.DirEntry, err error) error {
		seen = err

		return err
	})

	require.ErrorIs(t, err, fs.ErrNotExist)
	require.ErrorIs(t, seen, fs.ErrNotExist)

	err = WalkDir(reader, "missing", func(_ string, _ fs.DirEntry, _ error) error {
		return fs.SkipDir
	})
	require.ErrorIs(t, err, fs.SkipDir)
}
