# worker

Package `worker` holds the shared vocabulary of the controller to worker boundary: agent spaces and their validation, the launch document and its credential, the `Launcher` and `Process` interfaces, worker kinds and generation states, Docker container naming and ownership labels, and worker image references. It launches nothing and speaks no protocol itself. Launching lives in `controlspace` and `docker`, the socket protocol in `protocol`, the lifecycle in `supervisor`, and the `peen worker` command in `run`.

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/worker`.

It imports nothing else from Peen. Its only dependencies are `ctxerrors`, `commerr`, and `google/uuid`.

Importers:

- `internal/pkg/config` (`agentspaces.go`, `envtemplate/envtemplate.go`) builds `AgentSpace` values and the `AgentSpaceSet` from deployment configuration.
- `internal/pkg/control` (`agentspaces.go`, `core.go`, `registry.go`, `systemsession.go`) selects agent spaces and reports their capability warnings.
- `internal/pkg/http/server/sessions.go`, `internal/pkg/oneshot`, `cmd/commands.go`, and `internal/pkg/services/control-core` use the agent space names, errors, `WorkerCommand`, and `ImageForBuildVersion`.
- `internal/pkg/worker/controlspace` and `internal/pkg/worker/docker` implement `Launcher` and `Process`.
- `internal/pkg/worker/supervisor` validates the socket root, builds launch documents, mints credentials, and reads `State`.
- `internal/pkg/worker/protocol` and `internal/pkg/worker/run` use `LaunchDocument` and `Credential`.
- `tests/dockerworker` uses the container labels and `OwnedBy`.

## How it works

### Agent spaces

An `AgentSpace` is one place a session's agent can run. The `control` space runs the worker as a child process of the controller. A `docker:<profile>` space runs it in a container shaped by a Docker profile: image, extra mounts, Docker access, network mode, sudo, environment, and Git identity.

`AgentSpace.Validate` checks the name, kind, and revision, then branches by kind:

1. A control space must be named exactly `control` and may carry no Docker profile setting at all (`validateControl`, `hasDockerConfiguration`).
2. A Docker space must be named `docker:<profile>`, where the profile is 1 to 64 ASCII letters, digits, dots, underscores, and hyphens and starts with a letter or digit (`validProfileName`).
3. `Docker` must be `none`, `readonly`, or `full`, and `Network` must be `none`, `bridge`, or `host`. Empty values are refused (`validateGrants`).
4. The profile environment holds at most 128 entries. A key is at most 256 bytes, matches `[A-Za-z_][A-Za-z0-9_]*`, and is not reserved. A value is at most 32768 bytes and contains no NUL, carriage return, or line feed. `GitName` and `GitEmail` follow the same value rule with a 256 byte limit.
5. Every mount source is absolute, and a mount target is absolute when set (`validateMounts`).

Reserved environment keys (`profileEnvironmentReserved`) are every key starting with `PEEN_`, `LD_`, `GIT_AUTHOR_`, or `GIT_COMMITTER_`, plus `PATH`, `HOME`, `USER`, `LOGNAME`, `DOCKER_HOST`, `BASH_ENV`, `ENV`, `BASHOPTS`, `SHELLOPTS`, `PS4`, and `GCONV_PATH`. Profile values reach the container's root bootstrap, so these keys must not let workspace code run before the worker drops its identity. A validation error names the key but never the value.

`NewAgentSpaceSet` validates every space, refuses duplicates, and requires a default that is defined. `Select` resolves a requested name, takes the default for an empty name, and refuses an undefined name with `commerr.ErrPermissionDenied` joined with `ErrAgentSpaceNotAllowed`. Naming a space is the only worker choice a client gets.

### Launch document and credential

`NewCredential` reads 32 bytes from `crypto/rand` and encodes them as unpadded URL-safe base64. `Hash` is the hex SHA-256 the controller stores. `Matches` compares hashes with `subtle.ConstantTimeCompare` and refuses an empty stored hash.

A `LaunchDocument` is everything a worker is told at launch: session, generation, credential, socket path, workspace, configuration directory, the optional learned directory, the agent space name, and `System` for the system worker. `Validate` requires non-nil IDs, a credential, absolute socket, workspace, and configuration paths, an absolute learned directory when one is set, and an agent space name. `Encode` and `DecodeLaunchDocument` are the JSON round trip, and decoding validates.

### Socket paths

Each session has its own directory beneath the socket root (`SessionSocketDirectory`), and its socket is `worker.sock` inside it (`SocketPathFor`). A Docker worker mounts only that one directory. `ValidateSocketRoot` computes the longest path the root can produce and refuses it when it is over 107 bytes, the limit of a Unix socket address. The supervisor calls it at startup.

### Docker identity and images

`ContainerName` is `peen-worker-<session ID>`. `ContainerLabels` sets `peen.managed=true` and `peen.session=<session ID>`, and `OwnedBy` checks both. The Docker launcher acts only on containers `OwnedBy` accepts.

`ImageForBuildVersion` returns `psyb0t/peen:<version>` using the build version verbatim, or an empty string for an empty version. `ImageRepositoryOf` strips a Docker Hub host prefix (and the `library/` namespace of an official image after it), a trailing tag, and a digest, and `ImageDigestOf` returns the digest part of a reference. The Docker launcher uses both to match a daemon's repository digest against the configured image.

The package has no goroutines, locks, or persistence. `AgentSpaceSet` is read-only after construction.

## Main types and functions

| Name | What it is |
| --- | --- |
| `AgentSpace`, `Mount` | One place an agent can run, and one extra path a Docker worker sees. |
| `AgentSpace.Validate` | Rejects a space a deployment cannot run. |
| `AgentSpace.CapabilityWarnings`, `HostRootEquivalent` | One sentence per risky grant (`docker: full`, `docker: readonly`, `network: host`, `sudo: true`), and whether the space is host root, which only `docker: full` is. |
| `AgentSpace.RequiresDockerAuthority` | True for every Docker space. |
| `AgentSpace.Resolved` | The mounts with empty targets filled from their sources. |
| `AgentSpace.DockerProfile`, `DockerSpaceName` | Convert between a profile name and its `docker:<profile>` space name. |
| `AgentSpaceSet`, `NewAgentSpaceSet`, `Select`, `Default`, `Names`, `All` | The deployment's allowed agent spaces, in a stable sorted order. |
| `Kind`, `DockerAccess`, `NetworkMode`, `State` | String enums. `Kind`, `DockerAccess`, and `NetworkMode` have `Valid`. `State.Terminal` is true for `stopped` and `failed`. |
| `Credential`, `NewCredential`, `Hash`, `Matches` | The per-generation worker credential. |
| `LaunchDocument`, `SystemLaunch`, `DecodeLaunchDocument` | The worker's launch contract. |
| `Launcher`, `LaunchRequest`, `Process`, `Descriptor` | The interface a launch form implements and what it returns. |
| `SessionSocketDirectory`, `SocketPathFor`, `ValidateSocketRoot` | Socket path derivation and the startup length check. |
| `WorkerCommand` | The `worker` subcommand both launch forms run. |
| `ContainerName`, `ContainerLabels`, `OwnedBy`, `LabelManaged`, `LabelSession` | Docker worker identity. |
| `ImageRepository`, `ImageForBuildVersion`, `ImageRepositoryOf`, `ImageDigestOf` | Worker image references. |
| `ErrDockerAuthorityUnavailable`, `ErrAgentSpaceNotAllowed`, `ErrWorkerLaunchFailed` | Sentinel errors. |

## Files

| File | What is in it |
| --- | --- |
| `types.go` | Package comment, `Kind`, `DockerAccess`, `NetworkMode`, `State`. |
| `agentspace.go` | `AgentSpace`, `Mount`, validation, capability warnings, `AgentSpaceSet`. |
| `launch.go` | `Credential`, `LaunchDocument`, `SystemLaunch`, socket path helpers, `ValidateSocketRoot`. |
| `launcher.go` | `Launcher`, `LaunchRequest`, `Process`, `Descriptor`. |
| `constants.go` | `WorkerCommand`, container name prefix, labels, `OwnedBy`. |
| `image.go` | Image repository, tag, and digest helpers. |
| `errors.go` | The three sentinel errors. |
| `agentspace_test.go`, `profileenvironment_test.go` | Agent space validation, warnings, set selection, and the profile environment and Git identity rules. |
| `image_test.go`, `launch_test.go` | Image reference helpers, the socket root limit, session-scoped socket paths, credential matching, and the launch document round trip. |

## Rules for changing it

- Read [`.agents/rule-details/security.md`](../../../.agents/rule-details/security.md) first. This package defines the isolation vocabulary the rest of the boundary enforces.
- Nothing here may accept a launch detail from model output or a client request. A client names an agent space and nothing else.
- Keep the control space free of Docker settings. A grant on it would promise isolation it cannot give.
- A new environment key that could run code before the worker drops root, or that carries Peen's own configuration, goes into `profileEnvironmentReserved` with a test case in `profileenvironment_test.go`.
- Validation errors never include an environment value. The tests assert this.
- The credential is generated with `crypto/rand`, stored only as its SHA-256 hash, and compared in constant time. It never goes on a command line, into an environment variable, a label, or a log.
- `ContainerLabels` are the only labels a worker container carries, and `OwnedBy` is the check that keeps the controller from touching a container it did not create. Changing either changes which containers get stopped and removed.
- `socketFileName` and `maxSocketPathBytes` together decide what `ValidateSocketRoot` accepts. The Docker launcher's read-only proxy socket name is the same length as `worker.sock` so the same check covers it.
- The JSON field names of `LaunchDocument` are the contract between a controller and the worker binary it starts. [`.agents/rule-details/naming.md`](../../../.agents/rule-details/naming.md) covers new names, and [`.agents/rule-details/constants.md`](../../../.agents/rule-details/constants.md) covers `constants.go`, `errors.go`, and `types.go`.
- `make test-unit` runs this package's tests. `make lint` must be clean.
