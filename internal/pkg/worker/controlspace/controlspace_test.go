package controlspace

import (
	"bufio"
	"errors"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/peen/internal/pkg/worker"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	// testShell runs the fake worker. The launcher starts
	// `<binary> worker` in the workspace, so with a shell as the binary the
	// shell runs the script named `worker` that the test writes there.
	testShell            = "/bin/sh"
	testWorkerScript     = "env > worker.env\n"
	testWorkerEnvFile    = "worker.env"
	testScriptMode       = 0o600
	testAgentSpaceName   = "control"
	testCredential       = "control-launcher-test-credential"
	testSocketPath       = "/run/peen-test/worker.sock"
	testInheritedConfig  = "/inherited/config"
	testProviderKeyName  = "CONTROL_TEST_PROVIDER_KEY"
	testProviderKeyValue = "control-test-provider-key"
	// testPeenProviderKeyName is a provider credential whose name starts with
	// PEEN_, which an operator may choose with apiKeyEnv.
	testPeenProviderKeyName = "PEEN_CONTROL_TEST_PROVIDER_KEY"
	testOrdinaryName        = "CONTROL_TEST_ORDINARY"
	testOrdinaryValue       = "ordinary-value"
	testAllowedName         = "PEEN_DEFAULT_MODEL"
	testAllowedValue        = "provider/model"

	testShortGrace    = 200 * time.Millisecond
	testStopTimeout   = 10 * time.Second
	testPollInterval  = 20 * time.Millisecond
	testChildPIDFile  = "child.pid"
	testFailingExit   = 7
	testStartAttempts = 25
	testFDDirectory   = "/proc/self/fd"
)

const (
	// testStubbornLeaderScript ignores SIGTERM, so only SIGKILL ends it.
	testStubbornLeaderScript = "trap '' TERM\necho ready > ready\n" +
		"while :; do sleep 0.05; done\n"

	// testLingeringChildScript makes a child that ignores SIGTERM in the
	// worker's process group, while the worker itself exits on SIGTERM.
	testLingeringChildScript = "(trap '' TERM; exec sleep 60) &\n" +
		"echo $! > " + testChildPIDFile + "\n" +
		"trap 'exit 0' TERM\n" +
		"while :; do sleep 0.05; done\n"

	testFailingScript = "exit 7\n"
)

// A control worker inherits the controller's environment. It must not get the
// controller's API token, its state directory, its Docker authority, or any
// PEEN_ setting a worker does not read. It keeps the provider credentials its
// model calls need and the ordinary variables the agent's commands need.
func TestLaunchWithholdsControllerSettingsFromTheWorker(t *testing.T) {
	withheld := map[string]string{
		"PEEN_API_TOKEN":           "control-test-api-token",
		"PEEN_STATE_DIR":           "/controller/state",
		"PEEN_DOCKER_SOCKET":       "/controller/docker.sock",
		"DOCKER_HOST":              "unix:///controller/docker.sock",
		"PEEN_HTTP_LISTEN_ADDRESS": "127.0.0.1:1",
		"PEEN_NOT_A_WORKER_KEY":    "controller-only",
	}
	kept := map[string]string{
		testProviderKeyName:     testProviderKeyValue,
		testPeenProviderKeyName: testProviderKeyValue,
		testOrdinaryName:        testOrdinaryValue,
		testAllowedName:         testAllowedValue,
	}

	for key, value := range withheld {
		t.Setenv(key, value)
	}

	for key, value := range kept {
		t.Setenv(key, value)
	}

	t.Setenv("PEEN_CONFIG_DIR", testInheritedConfig)

	workspace := t.TempDir()
	configDirectory := t.TempDir()

	require.NoError(t, os.WriteFile(
		filepath.Join(workspace, worker.WorkerCommand),
		[]byte(testWorkerScript),
		testScriptMode,
	))

	launcher, err := New(Options{
		BinaryPath: testShell,
		ProviderCredentialKeys: []string{
			testProviderKeyName,
			testPeenProviderKeyName,
		},
	})
	require.NoError(t, err)

	process, err := launcher.Launch(t.Context(), worker.LaunchRequest{
		Document: worker.LaunchDocument{
			SessionID:       uuid.New(),
			GenerationID:    uuid.New(),
			Credential:      testCredential,
			SocketPath:      testSocketPath,
			Workspace:       workspace,
			ConfigDirectory: configDirectory,
			AgentSpace:      testAgentSpaceName,
		},
		AgentSpace: worker.AgentSpace{
			Name: testAgentSpaceName,
			Kind: worker.KindControl,
		},
	})
	require.NoError(t, err)

	exitCode, err := process.Wait()
	require.NoError(t, err)
	require.Zero(t, exitCode)

	environment := readWorkerEnvironment(
		t,
		filepath.Join(workspace, testWorkerEnvFile),
	)

	for key := range withheld {
		assert.NotContains(t, environment, key)
	}

	for key, value := range kept {
		assert.Equal(t, value, environment[key], key)
	}

	assert.NotEmpty(t, environment["PATH"])
	assert.Equal(t, configDirectory, environment["PEEN_CONFIG_DIR"])
}

func readWorkerEnvironment(t *testing.T, path string) map[string]string {
	t.Helper()

	file, err := os.Open(path)
	require.NoError(t, err)

	t.Cleanup(func() { assert.NoError(t, file.Close()) })

	environment := make(map[string]string)

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		key, value, found := strings.Cut(scanner.Text(), "=")
		if found {
			environment[key] = value
		}
	}

	require.NoError(t, scanner.Err())

	return environment
}

//nolint:ireturn // The Launcher contract returns a Process.
func launchScript(
	t *testing.T,
	launcher *Launcher,
	workspace, script string,
) worker.Process {
	t.Helper()

	require.NoError(t, os.WriteFile(
		filepath.Join(workspace, worker.WorkerCommand),
		[]byte(script),
		testScriptMode,
	))

	process, err := launcher.Launch(t.Context(), controlRequest(t, workspace))
	require.NoError(t, err)

	return process
}

func controlRequest(t *testing.T, workspace string) worker.LaunchRequest {
	t.Helper()

	return worker.LaunchRequest{
		Document: worker.LaunchDocument{
			SessionID:       uuid.New(),
			GenerationID:    uuid.New(),
			Credential:      testCredential,
			SocketPath:      testSocketPath,
			Workspace:       workspace,
			ConfigDirectory: t.TempDir(),
			AgentSpace:      testAgentSpaceName,
		},
		AgentSpace: worker.AgentSpace{
			Name: testAgentSpaceName,
			Kind: worker.KindControl,
		},
	}
}

func newTestLauncher(t *testing.T) *Launcher {
	t.Helper()

	launcher, err := New(Options{BinaryPath: testShell})
	require.NoError(t, err)

	launcher.terminateGrace = testShortGrace

	return launcher
}

func waitForFile(t *testing.T, path string) string {
	t.Helper()

	var content string

	require.Eventually(t, func() bool {
		raw, err := os.ReadFile(path)
		if err != nil || len(strings.TrimSpace(string(raw))) == 0 {
			return false
		}

		content = strings.TrimSpace(string(raw))

		return true
	}, testStopTimeout, testPollInterval)

	return content
}

// processGone reports whether a process no longer runs. A zombie that nothing
// reaped yet counts as gone.
func processGone(pid int) bool {
	if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
		return true
	}

	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return true
	}

	_, afterName, _ := strings.Cut(string(raw), ") ")

	return strings.HasPrefix(afterName, "Z")
}

func killLeftover(t *testing.T, pid int) {
	t.Helper()

	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
}

// A worker that ignores SIGTERM is killed once the grace period passes.
func TestStopKillsAWorkerThatIgnoresTerminate(t *testing.T) {
	workspace := t.TempDir()
	process := launchScript(
		t,
		newTestLauncher(t),
		workspace,
		testStubbornLeaderScript,
	)
	pid := process.Describe().ProcessID
	killLeftover(t, pid)

	waitForFile(t, filepath.Join(workspace, "ready"))

	started := time.Now()

	require.NoError(t, process.Stop(t.Context()))
	assert.GreaterOrEqual(t, time.Since(started), testShortGrace)
	assert.True(t, processGone(pid))

	exitCode, err := process.Wait()
	require.NoError(t, err)
	assert.NotZero(t, exitCode, "a killed worker has no clean exit code")
}

// A command the worker started that ignores SIGTERM must not outlive the stop
// of a worker that exited on its own after the signal.
func TestStopKillsTheGroupAfterTheWorkerExited(t *testing.T) {
	workspace := t.TempDir()
	process := launchScript(
		t,
		newTestLauncher(t),
		workspace,
		testLingeringChildScript,
	)
	killLeftover(t, process.Describe().ProcessID)

	childPID, err := strconv.Atoi(
		waitForFile(t, filepath.Join(workspace, testChildPIDFile)),
	)
	require.NoError(t, err)
	killLeftover(t, childPID)

	require.NoError(t, process.Stop(t.Context()))

	assert.Eventually(
		t,
		func() bool { return processGone(childPID) },
		testStopTimeout,
		testPollInterval,
		"the child that ignored SIGTERM survived the stop",
	)
}

// Stop on a worker that already ended returns and Wait still reports its exit.
func TestStopAfterTheWorkerExited(t *testing.T) {
	process := launchScript(
		t,
		newTestLauncher(t),
		t.TempDir(),
		testFailingScript,
	)

	exitCode, err := process.Wait()
	require.NoError(t, err)
	assert.Equal(t, testFailingExit, exitCode)

	require.NoError(t, process.Stop(t.Context()))
	require.NoError(t, process.Stop(t.Context()))
}

// Stop and Wait may run at once, and both see the same exit.
func TestStopAndWaitRunConcurrently(t *testing.T) {
	workspace := t.TempDir()
	process := launchScript(
		t,
		newTestLauncher(t),
		workspace,
		testStubbornLeaderScript,
	)
	killLeftover(t, process.Describe().ProcessID)
	waitForFile(t, filepath.Join(workspace, "ready"))

	type result struct {
		code int
		err  error
	}

	waited := make(chan result, 1)

	go func() {
		code, err := process.Wait()
		waited <- result{code: code, err: err}
	}()

	require.NoError(t, process.Stop(t.Context()))

	select {
	case got := <-waited:
		require.NoError(t, got.err)
		assert.NotZero(t, got.code)
	case <-time.After(testStopTimeout):
		require.FailNow(t, "Wait did not return after Stop")
	}
}

// A worker that exits non-zero reports its code and no error.
func TestWaitReportsANonZeroExit(t *testing.T) {
	process := launchScript(
		t,
		newTestLauncher(t),
		t.TempDir(),
		testFailingScript,
	)

	exitCode, err := process.Wait()
	require.NoError(t, err)
	assert.Equal(t, testFailingExit, exitCode)
}

// The control launcher never starts a worker for another agent space kind.
func TestLaunchRefusesAnotherAgentSpaceKind(t *testing.T) {
	request := controlRequest(t, t.TempDir())
	request.AgentSpace.Kind = worker.KindDocker

	process, err := newTestLauncher(t).Launch(t.Context(), request)
	require.ErrorIs(t, err, commerr.ErrValidationFailed)
	assert.Nil(t, process)
}

// A launch that fails to start leaves no descriptor behind. The launch
// document pipe holds the credential, so it is closed with the launch rather
// than whenever the garbage collector runs.
func TestFailedLaunchesDoNotLeakDescriptors(t *testing.T) {
	launcher, err := New(Options{
		BinaryPath: filepath.Join(t.TempDir(), "missing-binary"),
	})
	require.NoError(t, err)

	request := controlRequest(t, t.TempDir())

	// A finalizer would close a leaked descriptor at the next collection and
	// hide the leak, so collection stays off for the test.
	previous := debug.SetGCPercent(-1)

	t.Cleanup(func() { debug.SetGCPercent(previous) })

	before := countOpenDescriptors(t)

	for range testStartAttempts {
		_, err := launcher.Launch(t.Context(), request)
		require.Error(t, err)
	}

	// The writer goroutine of each launch closes its own end a moment later.
	assert.Eventually(t, func() bool {
		return countOpenDescriptors(t) <= before
	}, testStopTimeout, testPollInterval)
}

func countOpenDescriptors(t *testing.T) int {
	t.Helper()

	entries, err := os.ReadDir(testFDDirectory)
	require.NoError(t, err)

	return len(entries)
}
