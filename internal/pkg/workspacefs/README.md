# workspacefs

`workspacefs` is the filesystem boundary that the file tools and harness discovery share. It defines two interfaces, `Reader` and `FS`, and four implementations: the host filesystem, a directory jail built on `os.Root`, a read-only adapter over any `io/fs` tree, and an in-memory tree of fixed files. It is not used for Peen's own storage. SQLite, logs, worker sockets, and hook state stay plain host files.

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/workspacefs`.

- `internal/pkg/tools` (`executor.go`, `filesystem.go`, `observations.go`, `types.go`, `workingdirectory.go`) runs the file tools through an `FS`. `NewExecutor` falls back to `Host{}` when no filesystem is given.
- `internal/pkg/harness` (`core.go`, `filesystem.go`, `resolver.go`) reads `AGENTS.md`, rules, skills, and agents through a `Reader` when one is set, and through the `os` package otherwise.
- `internal/pkg/agent` (`runtime.go`, `systemprompt.go`, `types.go`) carries the filesystem in its runtime options.
- `internal/pkg/control/workspacefiles.go` opens a `Root` on the session's workspace for the workspace file API.
- `pkg/peen` (`filesystem.go`, `harness.go`, `assembly.go`) wraps the implementations as the public `HostFS`, `RootedFS`, and `ReadOnlyFS` types and builds harness layers from `NewMemory`.

It depends on nothing inside Peen. It uses `ctxerrors`, `github.com/google/uuid`, and `golang.org/x/sys/unix`. `host.go` and `root.go` call `unix.Renameat2` without a build tag, so the package builds only on Linux.

## How it works

### The interfaces

`Reader` is what prompts and harness discovery need: `Stat`, `Lstat`, `ReadDir`, `Open`, `ReadFile`, and `RealPath`. `FS` adds the mutations the file tools use: `CreateExclusive`, `WriteFileAtomic`, `MkdirAll`, `Remove`, `RemoveAll`, `RenameNoReplace`, and `Chmod`.

`ValidPath` is the shared path check for the confined implementations. An empty name means the root and becomes `.`. Anything `fs.ValidPath` refuses, which covers absolute paths, `..` elements, and unclean paths, fails with `fs.ErrInvalid`.

### Host

`Host{Directory}` gives the process account's full host access. A relative name resolves against `Directory`, and an absolute name is used as is. It does not call `ValidPath` and confines nothing.

### Root

`Root{Handle *os.Root}` confines every operation through `os.Root`, so a `..` element or a symlink cannot leave the directory. Every method validates the name with `ValidPath` first.

`RealPath` resolves symlinks itself, lexically, without leaving the root. For each prefix of the path it calls `Lstat`. When it finds a symlink it reads the target, refuses an absolute target with `fs.ErrPermission`, joins the target onto the link's parent, validates the result, and starts again. It gives up with `fs.ErrInvalid` after 40 rounds. A component that does not exist fails with an error that matches `fs.ErrNotExist`.

`RenameNoReplace` opens both parent directories through the root and calls `renameat2` with `RENAME_NOREPLACE` on those descriptors, so a swapped ancestor cannot redirect the rename outside the jail and an existing destination is never overwritten.

`RemoveAll(".")` is refused with `fs.ErrPermission`.

### Atomic writes

`Host` and `Root` write files the same way. They create a temporary file named `.peen-fs-<uuid>` beside the target with `O_CREATE|O_EXCL`, write the data, set the mode with `Chmod` so the umask does not apply, `Sync`, close, and rename onto the target. `CreateExclusive` renames with `RenameNoReplace`, so it fails when the target exists. `WriteFileAtomic` first resolves the target with `RealPath`, so writing through a symlink replaces the file the link points to and keeps the link. A target that does not exist yet is written at the given name. On any failure the temporary file is removed and the removal error is joined to the write error.

### ReadOnly

`ReadOnly{Source fs.FS}` adapts any `io/fs` tree. Reads validate the name and go to the source. `Lstat` is `Stat`, and `RealPath` returns the validated name unchanged, so it does not resolve symlinks. Every mutation fails with `fs.ErrPermission`.

### Memory

`NewMemory(files)` copies a map of path to content into an immutable `fs.FS`. It adds the parent directories, refuses an invalid path, a file at the root name, and a path whose parent is also a file, all with `fs.ErrInvalid`. Files report mode `0444` and a zero modification time. `Memory` implements only `fs.FS`, so callers wrap it in `ReadOnly`.

### WalkDir

`WalkDir(reader, root, visit)` visits a tree in lexical order through a `Reader`. It decides what is a directory from `Lstat` on the root and from the entry type below it, so it does not descend into a symlink to a directory. It follows the `fs.WalkDirFunc` contract for `fs.SkipDir` and `fs.SkipAll`.

None of the types hold locks. `Host`, `Root`, and `ReadOnly` are value types with no state of their own, and a `Memory` is never changed after `NewMemory` returns.

## Main types and functions

- `Reader`, `FS`: the two interfaces.
- `ValidPath(name string) (string, error)`: the path check for confined filesystems.
- `WalkDir(reader Reader, root string, visit fs.WalkDirFunc) error`: an ordered walk over a `Reader`.
- `Host`: the unconfined host filesystem.
- `Root`: the `os.Root` jail. The caller owns and closes the handle.
- `ReadOnly`: the read-only adapter over an `fs.FS`.
- `Memory`, `NewMemory(files map[string]string) (*Memory, error)`: the in-memory tree.
- `writeAtomic` on `Host` and `Root`, `finishFile`, `removeIfPresent`: the atomic write path.
- `temporaryPrefix` (`.peen-fs-`), `maximumSymlinkDepth` (40), `memoryFileMode` (`0444`).

## Files

| File | What is in it |
| --- | --- |
| `fs.go` | The interfaces, `ValidPath`, and `WalkDir`. |
| `host.go` | `Host`, the shared `finishFile` and `removeIfPresent`, and the temporary file prefix. |
| `root.go` | `Root`, including `RealPath` and the descriptor-based `RenameNoReplace`. |
| `readonly.go` | `ReadOnly`. |
| `memory.go` | `Memory`, its entries, and its directory file. |
| `memory_test.go` | `Memory` against `fstest.TestFS`, copy-on-create, paged `ReadDir`, refused paths, and `WalkDir` skipping. `Host` and `Root` have no test in this directory. They are exercised from `pkg/peen/filesystem_test.go`, `internal/pkg/tools`, and `internal/pkg/control/workspacefiles_test.go`. |

## Rules for changing it

- `Root` is an isolation boundary for embedders and for the workspace file API. Every `Root` method must call `ValidPath` before it touches the handle, and no method may fall back to the `os` package with a joined path. Read `.agents/rule-details/security.md` first.
- `Root.RealPath` must never return a path outside the root and must keep refusing absolute symlink targets. Callers in `internal/pkg/control/workspacefiles.go`, `internal/pkg/tools`, and `internal/pkg/harness` use its result to decide what a path really names.
- Keep writes atomic and keep `CreateExclusive` on `RENAME_NOREPLACE`. The file tools rely on a write never leaving a half-written file and on a create never overwriting.
- A temporary file starts with `.peen-fs-`. Code that lists directories may need to know that prefix.
- A new `FS` method needs an implementation in `Host`, `Root`, and `ReadOnly`, and in the adapter in `pkg/peen/filesystem.go`.
- Read `.agents/rule-details/go.md` and `.agents/rule-details/go-tests.md`. `make test-unit` runs the tests.
