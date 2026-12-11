package tools

import (
	"context"
	"errors"
	"io/fs"
	"strings"

	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxerrors/commerr"
)

const (
	// removedOne is the count reported for a single-node removal: one
	// regular file, one symlink, or one already-empty directory.
	removedOne = 1
	rootPath   = "/"
)

// RemovePath removes a file, symlink, or directory. A regular file requires
// a matching ExpectedSHA256, a symlink is removed as itself and never
// follows its target, and a non-empty directory requires Recursive and is
// bounded by MaxRemoveEntries.
func (e *Executor) RemovePath(
	ctx context.Context,
	input RemovePathInput,
) (RemovePathOutput, error) {
	if err := ctx.Err(); err != nil {
		return RemovePathOutput{}, ctxerrors.Wrap(err, "remove path canceled")
	}

	if strings.TrimSpace(input.Path) == "" {
		return RemovePathOutput{}, ctxerrors.Wrap(
			commerr.ErrValidationFailed,
			"remove path is required",
		)
	}

	path, err := e.resolvePath(input.Path)
	if err != nil {
		return RemovePathOutput{}, ctxerrors.Wrap(err, "resolve remove path")
	}

	if e.isProtectedRoot(path) {
		return RemovePathOutput{}, ctxerrors.Wrap(
			commerr.ErrValidationFailed,
			"refusing to remove the workspace root or filesystem root",
		)
	}

	e.mutation.Lock()
	defer e.mutation.Unlock()

	return e.removePathLocked(ctx, path, input)
}

// isProtectedRoot reports the workspace, the protected session directory, or
// the filesystem root, none of which removePath or movePath may take away.
func (e *Executor) isProtectedRoot(path string) bool {
	return path == e.Workspace() || path == e.protectedDirectory ||
		path == rootPath
}

func (e *Executor) removePathLocked(
	ctx context.Context,
	path string,
	input RemovePathInput,
) (RemovePathOutput, error) {
	info, err := e.filesystem.Lstat(path)
	if err != nil {
		return RemovePathOutput{}, wrapPathError(err, "stat remove path")
	}

	if err := e.requireObserved(path); err != nil {
		return RemovePathOutput{}, err
	}

	switch entryTypeOf(info.Mode()) {
	case EntryTypeDirectory:
		return e.removeDirectory(ctx, path, input)
	case EntryTypeFile:
		return e.removeFile(path, input)
	case EntryTypeSymlink, EntryTypeOther:
		return e.removeLink(path)
	}

	return RemovePathOutput{}, ctxerrors.Wrap(ErrNotRegularFile, path)
}

// removeFile removes a regular file after checking its current content
// hashes to ExpectedSHA256.
func (e *Executor) removeFile(
	path string,
	input RemovePathInput,
) (RemovePathOutput, error) {
	if input.ExpectedSHA256 == "" {
		return RemovePathOutput{}, ctxerrors.Wrap(ErrHashRequired, path)
	}

	currentHash, _, err := e.hashRegularFile(path)
	if err != nil {
		return RemovePathOutput{}, err
	}

	if err := e.requireObservedHash(path, currentHash); err != nil {
		return RemovePathOutput{}, err
	}

	if currentHash != input.ExpectedSHA256 {
		return RemovePathOutput{}, ctxerrors.Wrap(ErrStaleHash, path)
	}

	if err := e.filesystem.Remove(path); err != nil {
		return RemovePathOutput{}, wrapPathError(err, "remove file")
	}

	return RemovePathOutput{Path: path, Removed: removedOne}, nil
}

// removeLink removes a symlink or other non-regular node as itself, never
// following it, and requires no content hash.
func (e *Executor) removeLink(path string) (RemovePathOutput, error) {
	if err := e.filesystem.Remove(path); err != nil {
		return RemovePathOutput{}, wrapPathError(err, "remove link")
	}

	return RemovePathOutput{Path: path, Removed: removedOne}, nil
}

// removeDirectory removes an empty directory outright, or a non-empty one
// only when Recursive is set and its entry count fits MaxRemoveEntries.
func (e *Executor) removeDirectory(
	ctx context.Context,
	path string,
	input RemovePathInput,
) (RemovePathOutput, error) {
	if input.ExpectedSHA256 != "" {
		return RemovePathOutput{}, ctxerrors.Wrap(
			commerr.ErrValidationFailed,
			"directory removal does not take a content hash",
		)
	}

	if !input.Recursive {
		return e.removeEmptyDirectory(path)
	}

	return e.removeDirectoryTree(ctx, path)
}

func (e *Executor) removeEmptyDirectory(path string) (RemovePathOutput, error) {
	entries, err := e.filesystem.ReadDir(path)
	if err != nil {
		return RemovePathOutput{}, wrapPathError(err, "read directory")
	}

	if len(entries) > 0 {
		return RemovePathOutput{}, ctxerrors.Wrap(ErrDirectoryNotEmpty, path)
	}

	if err := e.filesystem.Remove(path); err != nil {
		return RemovePathOutput{}, wrapPathError(err, "remove empty directory")
	}

	return RemovePathOutput{Path: path, Removed: removedOne}, nil
}

func (e *Executor) removeDirectoryTree(
	ctx context.Context,
	path string,
) (RemovePathOutput, error) {
	limit := e.Limits().MaxRemoveEntries

	total, err := e.countTreeEntries(ctx, path, limit)
	if err != nil {
		return RemovePathOutput{}, err
	}

	if total > limit {
		return RemovePathOutput{}, ctxerrors.Wrap(
			ErrLimitExceeded,
			"too many entries to remove",
		)
	}

	if err := e.filesystem.RemoveAll(path); err != nil {
		return RemovePathOutput{}, wrapPathError(err, "remove directory tree")
	}

	return RemovePathOutput{Path: path, Removed: total}, nil
}

// countTreeEntries counts every filesystem node under root, root included,
// so the reported total matches what a subsequent RemoveAll deletes. The walk
// stops as soon as the count passes limit, and the returned count is then
// limit+1: the caller only needs to know the tree is too large. A canceled
// ctx stops the walk.
func (e *Executor) countTreeEntries(
	ctx context.Context,
	root string,
	limit int,
) (int, error) {
	count := 0

	err := e.walkDir(
		root,
		func(_ string, _ fs.DirEntry, err error) error {
			if err != nil {
				return err
			}

			if err := ctx.Err(); err != nil {
				return ctxerrors.Wrap(err, "count directory tree canceled")
			}

			count++
			if count > limit {
				return errTreeTooLarge
			}

			return nil
		},
	)
	if errors.Is(err, errTreeTooLarge) {
		return count, nil
	}

	if err != nil {
		return 0, wrapPathError(err, "walk directory tree")
	}

	return count, nil
}
