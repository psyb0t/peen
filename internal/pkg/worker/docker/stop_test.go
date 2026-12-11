package docker_test

import (
	"context"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/peen/internal/pkg/worker"
	"github.com/psyb0t/peen/internal/pkg/worker/docker"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	stopTestConcurrentCallers = 8
	stopTestKilledExitCode    = 137
)

// stopTestLaunch starts an owned sandbox worker on a fresh fake daemon.
//
//nolint:ireturn // The launcher contract returns a Process.
func stopTestLaunch(t *testing.T) (*fakeDaemon, worker.Process) {
	t.Helper()

	sessionID := uuid.New()
	daemon := &fakeDaemon{
		labels:      worker.ContainerLabels(sessionID),
		repoDigests: []string{testImage},
	}

	launcher, err := docker.New(docker.Options{
		Client:   daemon,
		Identity: testIdentity(),
	})
	require.NoError(t, err)

	process, err := launcher.Launch(t.Context(), worker.LaunchRequest{
		Document:   testDocument(sessionID),
		AgentSpace: sandboxSpace(),
	})
	require.NoError(t, err)

	return daemon, process
}

// A container an operator already removed by hand is stopped as far as the
// session is concerned, so Stop succeeds and asks the daemon for nothing more.
func TestStopSucceedsWhenTheContainerIsAlreadyGone(t *testing.T) {
	t.Parallel()

	daemon, process := stopTestLaunch(t)
	daemon.gone = true

	require.NoError(t, process.Stop(t.Context()))
	assert.Empty(t, daemon.stopped)
	assert.Empty(t, daemon.removed)
}

// A container that disappears between the stop and the remove is gone, which
// is what the remove was for.
func TestStopSucceedsWhenTheContainerVanishesBeforeRemove(t *testing.T) {
	t.Parallel()

	daemon, process := stopTestLaunch(t)
	daemon.removeErr = commerr.ErrNotFound

	require.NoError(t, process.Stop(t.Context()))
	assert.Equal(t, []string{testContainerID}, daemon.stopped)
}

// One failed stop must not decide every later one: once the daemon recovers,
// the next Stop stops and removes the container.
func TestStopRetriesAfterADaemonFailure(t *testing.T) {
	t.Parallel()

	daemon, process := stopTestLaunch(t)
	daemon.stopErr = commerr.ErrFetchFailed

	require.ErrorIs(t, process.Stop(t.Context()), commerr.ErrFetchFailed)
	assert.Empty(t, daemon.removed)

	daemon.stopErr = nil

	require.NoError(t, process.Stop(t.Context()))
	assert.Equal(t, []string{testContainerID}, daemon.stopped)
	assert.Equal(t, []string{testContainerID}, daemon.removed)
}

func TestStopRetriesAfterARemoveFailure(t *testing.T) {
	t.Parallel()

	daemon, process := stopTestLaunch(t)
	daemon.removeErr = commerr.ErrFetchFailed

	require.ErrorIs(t, process.Stop(t.Context()), commerr.ErrFetchFailed)

	daemon.removeErr = nil

	require.NoError(t, process.Stop(t.Context()))
	assert.Equal(t, []string{testContainerID}, daemon.removed)
}

// A stop that ran on a cancelled request context is not the final answer.
func TestStopRetriesAfterACancelledContext(t *testing.T) {
	t.Parallel()

	daemon, process := stopTestLaunch(t)

	cancelled, cancel := context.WithCancel(t.Context())
	cancel()

	require.ErrorIs(t, process.Stop(cancelled), context.Canceled)
	assert.Empty(t, daemon.removed)

	require.NoError(t, process.Stop(t.Context()))
	assert.Equal(t, []string{testContainerID}, daemon.removed)
}

// A refused stop stays refused on every retry: a foreign container is never
// treated as stopped.
func TestStopKeepsRefusingAForeignContainer(t *testing.T) {
	t.Parallel()

	daemon, process := stopTestLaunch(t)
	daemon.labels = map[string]string{
		worker.LabelManaged: worker.LabelManagedValue,
		worker.LabelSession: uuid.NewString(),
	}

	require.ErrorIs(t, process.Stop(t.Context()), commerr.ErrPermissionDenied)
	require.ErrorIs(t, process.Stop(t.Context()), commerr.ErrPermissionDenied)
	assert.Empty(t, daemon.stopped)
	assert.Empty(t, daemon.removed)
}

// Once stopped, a worker stays stopped: a second Stop asks the daemon for
// nothing and reports success.
func TestStopAfterASuccessfulStopDoesNothing(t *testing.T) {
	t.Parallel()

	daemon, process := stopTestLaunch(t)

	require.NoError(t, process.Stop(t.Context()))

	daemon.stopErr = commerr.ErrFetchFailed

	require.NoError(t, process.Stop(t.Context()))
	assert.Equal(t, []string{testContainerID}, daemon.removed)
}

func TestConcurrentStopsRemoveTheContainerOnce(t *testing.T) {
	t.Parallel()

	daemon, process := stopTestLaunch(t)

	var wg sync.WaitGroup

	for range stopTestConcurrentCallers {
		wg.Go(func() {
			assert.NoError(t, process.Stop(t.Context()))
		})
	}

	wg.Wait()

	assert.Equal(t, []string{testContainerID}, daemon.removed)
}

// The readonly proxy closes on the first attempt, failed or not, and is never
// closed twice by a retry.
func TestStopClosesTheReadonlyProxyOnceAcrossRetries(t *testing.T) {
	t.Parallel()

	sessionID := uuid.New()
	daemon := &fakeDaemon{
		labels:      worker.ContainerLabels(sessionID),
		repoDigests: []string{testImage},
	}
	started := []proxyStart{}
	launcher := readonlyLauncher(t, daemon, &started, nil, nil)

	process, err := launcher.Launch(t.Context(), worker.LaunchRequest{
		Document:   testDocument(sessionID),
		AgentSpace: readonlySpace(),
	})
	require.NoError(t, err)

	daemon.stopErr = commerr.ErrFetchFailed
	require.ErrorIs(t, process.Stop(t.Context()), commerr.ErrFetchFailed)

	daemon.stopErr = nil
	require.NoError(t, process.Stop(t.Context()))

	assert.Equal(
		t,
		[]string{callProxyStart, callCreate, callProxyClose, callRemove},
		daemon.calls,
	)
}

// Wait reports the exit code the daemon gave once Stop ended the container.
func TestWaitReportsTheExitCodeStopRead(t *testing.T) {
	t.Parallel()

	daemon, process := stopTestLaunch(t)
	daemon.exitCode = stopTestKilledExitCode

	require.NoError(t, process.Stop(t.Context()))

	exitCode, err := process.Wait()
	require.NoError(t, err)
	assert.Equal(t, stopTestKilledExitCode, exitCode)
}

// An exit code nobody read must not be reported as a clean exit.
func TestWaitReportsAnUnknownExitStatus(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name  string
		setup func(*fakeDaemon)
		stop  bool
	}{
		{name: "before any stop", setup: func(*fakeDaemon) {}},
		{
			name: "when the stop call failed",
			setup: func(d *fakeDaemon) {
				d.stopErr = commerr.ErrFetchFailed
			},
			stop: true,
		},
		{
			name: "when the ownership check refused",
			setup: func(d *fakeDaemon) {
				d.labels = map[string]string{}
			},
			stop: true,
		},
		{
			name: "when the container was already gone",
			setup: func(d *fakeDaemon) {
				d.gone = true
			},
			stop: true,
		},
		{
			name: "when the exit inspect failed",
			setup: func(d *fakeDaemon) {
				d.exitInspectErr = commerr.ErrFetchFailed
			},
			stop: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			daemon, process := stopTestLaunch(t)
			tc.setup(daemon)

			if tc.stop {
				_ = process.Stop(t.Context())
			}

			_, err := process.Wait()
			require.ErrorIs(t, err, docker.ErrExitStatusUnknown)
		})
	}
}
