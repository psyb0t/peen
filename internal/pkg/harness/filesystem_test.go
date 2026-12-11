package harness

import (
	"io/fs"
	"testing"
	"testing/fstest"

	"github.com/psyb0t/peen/internal/pkg/workspacefs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type malformedCanonicalReader struct {
	workspacefs.Reader
	canonical string
}

type plainVirtualFile struct {
	fs.File
}

type unreadableDirectoryReader struct {
	workspacefs.Reader
}

func (r unreadableDirectoryReader) Open(name string) (fs.File, error) {
	file, err := r.Reader.Open(name)
	if err != nil {
		return nil, err
	}

	return plainVirtualFile{File: file}, nil
}

func (unreadableDirectoryReader) ReadDir(string) ([]fs.DirEntry, error) {
	return nil, fs.ErrPermission
}

func (r malformedCanonicalReader) RealPath(string) (string, error) {
	return r.canonical, nil
}

func (r malformedCanonicalReader) Stat(string) (fs.FileInfo, error) {
	return r.Reader.Stat(".")
}

// unopenableFileReader refuses to open one file, as a file the worker has no
// permission to read does.
type unopenableFileReader struct {
	workspacefs.Reader

	unopenable string
}

func (r unopenableFileReader) Open(name string) (fs.File, error) {
	if name == r.unopenable {
		return nil, fs.ErrPermission
	}

	return r.Reader.Open(name)
}

func (r unopenableFileReader) ReadFile(name string) ([]byte, error) {
	if name == r.unopenable {
		return nil, fs.ErrPermission
	}

	return r.Reader.ReadFile(name)
}

// In a virtual workspace an optional harness file that cannot be used is a
// warning, as it is on the host, and the rest of the harness still loads.
func TestVirtualWorkspaceWarnsAboutAnUnusableOptionalFile(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name   string
		files  map[string]string
		reader func(workspacefs.Reader) workspacefs.Reader
	}{
		{
			name: "directory with a harness file name",
			files: map[string]string{
				"AGENTS.md/note.txt": "not an instruction file",
				"sub/AGENTS.md":      "child instructions",
			},
			reader: func(reader workspacefs.Reader) workspacefs.Reader {
				return reader
			},
		},
		{
			name: "file that cannot be opened",
			files: map[string]string{
				"AGENTS.md":     "root instructions",
				"sub/AGENTS.md": "child instructions",
			},
			reader: func(reader workspacefs.Reader) workspacefs.Reader {
				return unopenableFileReader{
					Reader: reader, unopenable: "AGENTS.md",
				}
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			memory, err := workspacefs.NewMemory(tc.files)
			require.NoError(t, err)

			resolver, err := NewResolver(t.TempDir(), Limits{},
				WithWorkspaceFilesystem(
					tc.reader(workspacefs.ReadOnly{Source: memory}), true))
			require.NoError(t, err)

			snapshot, err := resolver.ResolveDirectory("sub")
			require.NoError(t, err)
			assert.NotEmpty(t, snapshot.Warnings())

			contents := make([]string, 0, len(snapshot.Instructions()))
			for _, instruction := range snapshot.Instructions() {
				contents = append(contents, instruction.Content)
			}

			assert.Contains(t, contents, "child instructions")
		})
	}
}

func TestCanonicalDirectoryRejectsMalformedVirtualAliases(t *testing.T) {
	t.Parallel()
	testCases := []struct{ name, canonical string }{
		{name: "absolute", canonical: "/absolute"},
		{name: "parent", canonical: ".."},
		{name: "escape", canonical: "../outside"},
		{name: "unclean", canonical: "a/../b"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			state := newResolutionState(Limits{})
			state.reader = malformedCanonicalReader{
				Reader:    workspacefs.ReadOnly{Source: fstest.MapFS{}},
				canonical: tc.canonical,
			}
			directory, err := state.canonicalDirectory("alias")
			require.ErrorIs(t, err, fs.ErrInvalid)
			assert.Empty(t, directory)
		})
	}
}

func TestRequireReadableLayerUsesReaderWhenOpenFileCannotReadDirectories(
	t *testing.T,
) {
	t.Parallel()
	state := newResolutionState(Limits{})
	state.reader = unreadableDirectoryReader{
		Reader: workspacefs.ReadOnly{Source: fstest.MapFS{}},
	}

	err := state.requireReadableLayer(".")
	require.ErrorIs(t, err, fs.ErrPermission)
}
