# installer_test

The installer suite runs `install.sh` and the installed `peen` command end to end against real Docker: an image built from this checkout, a local registry with a token-checking proxy in front, a local "latest release" server, and a mock model provider in a container. It covers the four control space and agent space combinations, the configuration, doctor, one-shot, system agent, upgrade, and uninstall commands, the system install, and the refusals. It does not test the controller's API in depth (that is `tests/api`) or the worker entrypoint (that is `tests/dockerworker`).

## Where it sits

Import path `github.com/psyb0t/peen/tests/installer`, package `installer_test`, build tag `installer`. Nothing imports it. It uses no Peen package: it drives `install.sh`, `scripts/peen.sh`, the image, and the HTTP and WebSocket API as an outside user would. It does not use `tests/testinfra`. The [`mockprovider`](mockprovider) subdirectory is a separate `main` package that this suite builds and runs in a container.

## How it works

### Suite setup

`TestMain` calls `setupSuite` once (25 minute limit) and `teardown` on every exit path, including a failed setup. The steps, in order:

1. `prepareDirectories` finds the repository root, picks a random four character run ID, creates `.testing/installer-run-<id>/`, and reads `install.sh` into memory.
2. `readSocketGroup` records the group ID of `/var/run/docker.sock`.
3. `buildImage` runs `docker build --provenance=false` on `Dockerfile` and tags the result `peen-itest-image-<id>`.
4. `startRegistry` starts the digest-pinned `registry:2.8.3` image on a random loopback port and waits for `/v2/`.
5. `pushReleases` tags and pushes the image as `psyb0t/peen:v0.20.0`, `:v0.20.1`, and `:latest`, removing each local tag after the push.
6. `pushIndexRelease` publishes `v0.20.2` as a multi-platform OCI index shaped like a buildx release: an attestation entry with an unknown platform, a decoy image for the other architecture that holds no binary, then the real manifest for this architecture. A wrong pick fails the host binary download.
7. `startProxy` starts an `httptest` server in front of the registry. It answers `/token` with a fixed token and counts the requests that come from curl, challenges any request without that bearer with a Docker Hub style `WWW-Authenticate` header, redirects blob downloads to the registry's own address as Docker Hub redirects to a CDN, and forwards the rest.
8. `startProvider` builds `./tests/installer/mockprovider` with `CGO_ENABLED=0`, and runs it in a container from the suite image on the default bridge with the binary bind-mounted. Controller containers, worker containers, and host processes all reach the container's bridge address.
9. `writeSources` lays out `scripts/peen.sh` under `<run dir>/src/<ref>/scripts/peen.sh` for `v0.20.0`, `v0.20.1`, `v0.20.2`, and `main`. Every copy except `v0.20.0` gets a trailing `# installer-test-release <ref>` line, so a test can tell which wrapper an install or upgrade wrote. `PEEN_INSTALL_SOURCE_URL` points at this tree with a `file://` URL.
10. `startLatestServer` answers `/releases/latest` with a redirect to `/releases/tag/<tag>`. `setLatest` changes the tag and returns a function that restores it.

`teardown` closes the two servers, removes the provider container, removes every image reference the suite recorded through `imageReference` plus the four release references, removes the registry container and its volume, removes the built image, and removes the run directory only when nothing failed.

### One installation

`newInstall` creates `.testing/i<3 hex>/` with `h` (HOME), `p` (PEEN_HOME), `w/proj` (workspace root and project), and `o` (a directory outside the root), reserves two free ports with `freePortPair`, and names the controller container `peen-itest-<run id>-<id>`. The names are short and under `.testing/` on purpose: controller and worker containers bind these paths through the host daemon, and the DIND Make target mounts the repository at its literal host path.

Every command runs through `install.run` with a fixed environment from `install.environment`: `HOME`, `USER`, `LOGNAME`, a minimal `PATH` (with or without `~/.local/bin`), `PEEN_HOME`, the three `PEEN_INSTALL_*_URL` overrides, and `PEEN_NO_BROWSER=1`. With a `runner` set, the command runs through `docker exec` in a throwaway container instead of the test process. `TestHostControlSpaceWithControlAgents` and `TestSystemInstall` use that, because the test process reaches Docker and the wrapper refuses host control with control agents beside a daemon.

`install.configure` points the installation at the mock provider and sets the API token through `peen config set`. It also moves `PEEN_WORKER_SOCKET_DIR` to `<dir>/s` when the default root would exceed the socket path limit in a deep checkout.

`install.cleanup` runs for every installation. It removes the controller container only when its `peen.install` label names this `PEEN_HOME`, the `-run` foreground container, the worker containers of sessions the test recorded (by `peen.session` label), the runner container, or else kills a host controller whose `/proc/<pid>/cmdline` starts with this installation's binary. It deletes the directory unless the test failed, in which case it logs the path and keeps it.

The tests run one at a time. They share release tags that upgrade and uninstall remove from the local image store, and no test calls `t.Parallel()`.

## Main types and functions

| Name | File | What it does |
| --- | --- | --- |
| `installerSuite`, `setupSuite`, `teardown` | `infra_test.go` | The shared infrastructure and its lifecycle. |
| `imageReference`, `setLatest`, `latestURL` | `infra_test.go` | The image reference the wrapper pins for a tag (recorded for teardown), and the latest-release control. |
| `docker`, `waitForStatus`, `closeBody`, `randomHex`, `repositoryRoot` | `infra_test.go` | Small shared utilities. `docker` runs the CLI and returns trimmed combined output. |
| `startRegistry`, `pushReleases`, `pushIndexRelease`, `pushDecoyImage`, `putBlob`, `putManifest` | `registry_test.go` | The registry and the hand-built index release. |
| `mockProvider`, `startMockProvider`, `completions` | `provider_test.go` | The provider container and its `/stats` counter. |
| `install`, `installOptions`, `runner`, `result` | `instance_test.go` | One isolated installation and the outcome of one command. |
| `installer`, `installerPiped`, `peen`, `peenIn`, `mustPeen`, `mustInstall`, `setupFlags`, `configure`, `readEnv`, `startForeground` | `instance_test.go` | Running the installer (from a file, or on stdin as `curl ... | bash -s --` does) and the wrapper. `readEnv` parses `.env` with Docker `--env-file` rules, independently of the wrapper's parser. |
| `waitHealthy`, `healthStatus`, `apiCall`, `defaultAgentSpace`, `sessionAgentSpace`, `openedSession`, `sendTurn` | `helpers_test.go` | Reaching a running controller. `sendTurn` runs a turn over the WebSocket and checks the provider's completion counter rose. |
| `inspectContainer`, `imagePresent`, `sessionWorkerImages`, `removeSessionWorkers`, `startRunnerContainer`, `freePortPair`, `requireManagedWrapper`, `fileMode`, `waitExit` | `helpers_test.go` | Docker and filesystem checks. |
| `runCombination`, `assertLayout`, `assertControllerContainer`, `controllerIdentity`, `assertStopped`, `runForeground` | `controlspaces_test.go` | The shared scenario for one control space and agent space pair. |
| `assertOneShotJSONL` | `oneshot_test.go` | Parses one-shot JSONL output and records the sessions it names. |
| `assertPinned` | `upgrade_test.go` | `PEEN_IMAGE` and `PEEN_WORKER_IMAGE` both name the image. |

## Files

| File | What is in it |
| --- | --- |
| `main_test.go` | `TestMain`, the system install constants, shared message fragments, `canonical`. |
| `infra_test.go` | The package comment with the containment rules, suite setup and teardown, the registry proxy, wrapper sources, the latest-release server. |
| `registry_test.go` | The local registry, release pushes, the index release and decoy image. |
| `provider_test.go` | Building and running the mock provider container. |
| `instance_test.go` | The `install` type: directories, environment, command runners, configuration, cleanup. |
| `helpers_test.go` | API, WebSocket, Docker inspect, and port helpers. |
| `install_test.go` | Installer refusals, the unmanaged command refusal, setup refusals, the piped user install, the system install. |
| `controlspaces_test.go` | The four combinations, foreground `peen run`, and the host controller's environment. |
| `commands_test.go` | `peen config` and `peen doctor`. |
| `directories_test.go` | The inherited setgid bit, a worker socket root that is too long, a moved worker socket directory. |
| `oneshot_test.go` | `peen --prompt` without a managed controller, in both control spaces. |
| `systemagent_test.go` | `peen system` off and on, in both control spaces. |
| `upgrade_test.go` | `peen upgrade` to a release and to rolling, in both control spaces. |
| `uninstall_test.go` | `peen uninstall` with and without data, and the foreign container that is never touched. |
| `mockprovider/` | The provider program. See its README. |

## What it needs to run

- The Docker socket at `/var/run/docker.sock` and the `docker` CLI, to build, push, and run the image. `make test-installer` uses the DIND dev container, which mounts the repository at its literal host path.
- The Go toolchain, to build the mock provider.
- A non-root account: the `--system needs root` refusal expects it.
- Network access to pull the pinned registry image and the image's base layers.

## Adding a test

1. Start with `newInstall(t, installOptions{})`. It registers cleanup.
2. Install with `mustInstall(t, control, agent)` or `installer(t, flags...)`, then `configure(t)` if the test starts a controller or runs a turn.
3. Run commands with `peen`, `peenIn`, or `mustPeen`, and assert on `result.code`, `stdout`, and `stderr`.
4. Get a session ID from `openedSession` or `assertOneShotJSONL`, so its worker containers are recorded and removed.
5. Refer to an image with `suite.imageReference(tag)`, so teardown removes it.
6. Change the latest release with `t.Cleanup(suite.setLatest(tag))`.
7. Put the test in the file that owns its subject. Do not call `t.Parallel()`.

## Rules for changing it

- Read `.agents/rule-details/go-tests.md` and `.agents/rule-details/shell.md` first. A change to `install.sh` or `scripts/peen.sh` output can need a matching change to the message fragments the tests expect.
- Every home, configuration, and workspace stays under `.testing/`. A path elsewhere is a different directory for the host daemon.
- Remove containers only by the exact names this suite generated or by the session labels of sessions a test opened, and images only by exact reference. No prune, no name pattern.
- Keep the registry image pinned by digest.
- The suite must never contact Docker Hub, GitHub, or a real provider for the code under test: the three `PEEN_INSTALL_*_URL` overrides and the mock provider exist for that.
- Run it with `make test-installer`.
