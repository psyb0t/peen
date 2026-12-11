# dockerworker_test

The Docker worker suite is the image-entrypoint contract test. It creates a real container from the worker image with the request the production builder writes, replaces only the program the Peen entrypoint finally execs with a fixed shell probe, and checks from inside what the dropped process is and what it can reach. It runs no agent, no model, no provider, no worker protocol, and no controller database. Routing, turns, and durable state are covered by the other suites.

## Where it sits

Import path `github.com/psyb0t/peen/tests/dockerworker`, package `dockerworker_test`, build tag `dockerworker`. Nothing imports it. It depends on:

- `internal/pkg/worker` for `LaunchDocument`, `AgentSpace`, `NewCredential`, `SocketPathFor`, `SessionSocketDirectory`, `ValidateSocketRoot`, `ContainerLabels`, and `OwnedBy`;
- `internal/pkg/worker/docker` for `BuildCreateRequest`, `LaunchSpec`, `NewDaemonClient`, `CurrentHostIdentityWithOverride`, `SocketGID`, and `ReadonlyProxySocketPath`;
- `internal/pkg/worker/dockerproxy` for `Start`, `RefusalPrefix`, and `RedactedValue`.

It does not use `tests/testinfra` and has no `TestMain`.

## How it works

Each test follows the same steps:

1. `requireOptIn` fails the test unless `PEEN_DOCKER_WORKER_TEST=true`. The build tag alone never creates a container. It fails instead of skipping so a run that did nothing is visible.
2. `requireNonRootIdentity` builds the host identity the entrypoint must drop to, with an explicit username and home, because the DIND dev container runs under the host UID with no passwd entry for it.
3. `newDisposableRoot` creates `.testing/dw-<8 hex>` in the repository with `config/` (an `AGENTS.md` and a learned rule under `.agents/learned/rules/`), `state/` (a stand-in secret file), `workspace/`, and `w/` (the worker socket root). It is under the repository because `make test-docker-worker*` binds the checkout at its literal host path, so a bind source there is the same directory for the test and for the host daemon. A path under `/tmp` would not be. The names are short because a session socket under the root has to fit the 107 byte Unix socket limit.
4. `launchDocument` writes a valid `worker.LaunchDocument` for a fresh session and creates that session's socket directory.
5. `docker.BuildCreateRequest` builds the real create request for the agent space under test. `assertSealedRequest` or `assertReadonlyRequest` checks it before anything is created: user `0:0`, `NoNewPrivileges`, no groups, no `PEEN_WORKER_ALLOW_SUDO`, and the exact list of mount targets.
6. `probeRequest` or `readonlyProbeRequest` keeps that request and changes only the entrypoint to `tini -- peen-entrypoint /bin/bash` and the command to `-c <probe script>`, and adds the `PEEN_PROBE_*` variables that carry the paths. In the source-image run it also swaps the image to the one the Make target built.
7. The test creates the container, registers teardown, attaches and closes stdin as a real launch does, starts the container, and polls with `awaitContainerExit` (90 s limit) until it stops.
8. The probe wrote one JSON object into the bind-mounted workspace. The test reads it and asserts.

The probe scripts in `probes_test.go` are fixed text. Every path reaches them through the environment, so nothing is interpolated into shell source. They do not use `set -e`, because most commands in them are expected to fail and the failure is the result.

Cleanup runs in reverse order of registration: `registerOwnedTeardown` inspects the exact container ID and stops and removes it only while `worker.OwnedBy` still reports it as this session's worker, then the readonly proxy closes, then the disposable root is removed. The suite never selects containers by name pattern or label and never prunes.

### The three tests

| Test | Agent space | What the probe proves |
| --- | --- | --- |
| `TestDockerWorkerEntrypointDropsToTheHostAccount` | sealed: no Docker, no network, no sudo, learned directory read-only | Runs as the host UID, GID, and username. `sudo -n true` fails. No `/var/run/docker.sock`. No TCP connection out. Config readable and not writable. Learned rule readable and not writable. The state secret is not visible. Its own session socket directory is visible, the other session's socket is not, and the socket root holds one entry. A file it creates in the workspace is owned by the host UID and GID. |
| `TestDockerWorkerWritableLearnedDirectory` | sealed with `WritableLearnedDirectory` | The learned directory is writable while the rest of the config directory is not. |
| `TestDockerWorkerReadonlyReachesOnlyTheProxy` | sealed plus `docker: readonly` | `DOCKER_HOST` names the proxy socket in the session socket directory. Through it `_ping`, container list, and inspect answer 200, create answers 403 with `dockerproxy.RefusalPrefix`, every environment value in the inspect output is redacted, and no Docker socket is mounted. The test starts the proxy itself with `dockerproxy.Start`, as the launcher would. |

## Main types and functions

| Name | File | What it does |
| --- | --- | --- |
| `disposableRoot` | `disposableroot_test.go` | The run's directories, plus `writeForeignSocketSentinel`, `launchDocument`, `readProbeResult`, and path helpers. |
| `runEntrypointProbe` | `entrypoint_test.go` | Steps 3 to 8 for the sealed space, returning the paths and the `probeResult`. |
| `sealedSpace`, `readonlySpace` | `entrypoint_test.go`, `readonly_test.go` | The only two agent spaces the suite launches. |
| `assertSealedRequest`, `assertReadonlyRequest` | same | Checks on the production create request before a container exists. |
| `assertHostOwnership` | `entrypoint_test.go` | Stats a file the probe created and compares UID and GID. |
| `assertRedactedInspect`, `readJSONFile` | `readonly_test.go` | Read what the readonly probe saved from the Docker API. |
| `probeScript`, `readonlyProbeScript`, `probeResult`, `readonlyProbeResult` | `probes_test.go` | The probes and the JSON they write. |
| `requireOptIn`, `requireNonRootIdentity`, `workerImage`, `sourceWorkerImage`, `daemonSocket`, `repositoryPath`, `registerOwnedTeardown`, `awaitContainerExit` | `helpers_test.go` | Environment gates, image selection, teardown, and the exit poll. |

## Files

| File | What is in it |
| --- | --- |
| `helpers_test.go` | The package comment with the containment rules, opt-in and identity gates, image and socket selection, owned teardown, exit poll. |
| `constants_test.go` | Environment variable names, file and directory names, modes, timeouts, probe variable names. |
| `disposableroot_test.go` | The disposable root under `.testing/` and the launch document. |
| `probes_test.go` | Both probe scripts and their result types. |
| `entrypoint_test.go` | The sealed-space tests, the probe request, the sealed request checks. |
| `readonly_test.go` | The `docker: readonly` test, its request checks, and the inspect redaction check. |

## What it needs to run

| Variable | Meaning |
| --- | --- |
| `PEEN_DOCKER_WORKER_TEST` | Must be `true`. Set by both Make targets. |
| `PEEN_DOCKER_WORKER_TEST_IMAGE` | A published worker image reference. Required by `make test-docker-worker`. There is no default. |
| `PEEN_DOCKER_WORKER_TEST_LOCAL_IMAGE` | Set only by `make test-docker-worker-source` to the temporary `peen-dockerworker-source-<uuid>` tag it built. The agent space then names the local tag `peen-dockerworker-contract:local` to prove the builder accepts a local tag, and the probe request runs the built image. |
| `PEEN_DOCKER_WORKER_TEST_SOCKET` | The daemon socket, default `/var/run/docker.sock`. It must be a socket. |

It also needs a non-root account, a Docker daemon, and a checkout path short enough that `.testing/dw-xxxxxxxx/w` passes `worker.ValidateSocketRoot`.

## Adding a test

1. Add or reuse an agent space builder that starts from `sealedSpace` and changes one thing.
2. Build the request with `docker.BuildCreateRequest` and assert on it before creating anything.
3. Add what you need to observe to a probe script as a new JSON field, pass paths through `create.Env`, and add the field to the result type.
4. Create one container, call `registerOwnedTeardown` right after `CreateContainer`, and wait with `awaitContainerExit`.
5. Keep all files inside the `disposableRoot`.

## Rules for changing it

- Read `.agents/rule-details/go-tests.md`, `.agents/rule-details/security.md`, and `.agents/rule-details/docker.md` first. This suite is the runtime proof of the worker isolation boundary.
- Never replace the image entrypoint in a probe request. The privilege drop under test happens there.
- Never use `t.TempDir()` or `os.MkdirTemp("")` for anything a container mounts.
- Keep the opt-in a failure, not a skip.
- Teardown acts on the exact container ID and only after the ownership check. Do not add name or label based cleanup.
- A new mount in `BuildCreateRequest` must be added to the expected target list in `assertSealedRequest` or `assertReadonlyRequest`, which is the point of those lists.
- Run it with `make test-docker-worker-source` for this checkout's `Dockerfile` and `docker/entrypoint.sh`, or `make test-docker-worker PEEN_DOCKER_WORKER_TEST_IMAGE=<reference>` for a published image.
