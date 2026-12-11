package supervisor_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/peen/internal/pkg/db"
	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/psyb0t/peen/internal/pkg/session"
	"github.com/psyb0t/peen/internal/pkg/worker"
	"github.com/psyb0t/peen/internal/pkg/worker/protocol"
	"github.com/psyb0t/peen/internal/pkg/worker/supervisor"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testSpaceControl = worker.AgentSpaceControl
	testSpaceDocker  = "docker:sandbox"
	testSpaceUnknown = "docker:never-defined"
	testDockerImage  = "psyb0t/peen@sha256:" +
		"1111111111111111111111111111111111111111111111111111111111111111"
	testSocketRootMode os.FileMode = 0o700
	testWrittenMessage             = "written through the worker protocol"
	testRelaunchCount              = 200
	// testEventuallyTimeout bounds positive waits. Coverage and -race
	// instrumentation under CI's CPU cap make a short window flake.
	testEventuallyTimeout = time.Minute
)

// fakeWorker is a worker that dials its controller in process. It proves the
// protocol and the supervisor without spawning anything, so these tests need
// no binary and no daemon.
type fakeWorker struct {
	connection *protocol.Connection
	document   worker.LaunchDocument
}

func (w *fakeWorker) HandleCall(
	context.Context,
	string,
	json.RawMessage,
) (any, error) {
	return nil, commerr.ErrNotImplemented
}

func (w *fakeWorker) HandleCommand(
	_ context.Context,
	command protocol.Command,
	_ json.RawMessage,
) (any, error) {
	switch command {
	case protocol.CommandRunTurn:
		return protocol.TurnResult{Text: "done"}, nil
	case protocol.CommandCancel, protocol.CommandCancelAgentRun:
		return protocol.CancelResult{CancelRequested: true}, nil
	case protocol.CommandCancelTurn:
		return protocol.CancelResult{}, nil
	case protocol.CommandSignalJob:
		return protocol.SignalJobResult{Handled: true, Signalled: true}, nil
	case protocol.CommandShutdown:
		return protocol.Ack{}, nil
	default:
		return nil, commerr.ErrNotImplemented
	}
}

// fakeLauncher captures the launch document and connects a fake worker, which
// is what makes the supervisor's readiness path observable.
type fakeLauncher struct {
	kind    worker.Kind
	workers []*fakeWorker
	// connect false leaves the worker unconnected, so a test can watch a
	// launch that never registers.
	connect bool
	// background registers the worker after Launch returns, the way a real
	// child process does, instead of before it.
	background bool
	launched   int
	mutex      sync.Mutex
	t          *testing.T

	// stopErr fails every Stop of a process this launcher started while it
	// is set, as a container the daemon cannot stop does.
	stopErr error

	// waitCode is the exit code every process of this launcher reports.
	waitCode int

	// stopDelay makes every Stop take this long, as a container that takes
	// its time to exit does.
	stopDelay time.Duration
}

// failStops makes every Stop fail with err until it is called with nil.
func (l *fakeLauncher) failStops(err error) {
	l.mutex.Lock()
	defer l.mutex.Unlock()

	l.stopErr = err
}

func (l *fakeLauncher) currentStopErr() error {
	l.mutex.Lock()
	defer l.mutex.Unlock()

	return l.stopErr
}

func (l *fakeLauncher) currentStopDelay() time.Duration {
	l.mutex.Lock()
	defer l.mutex.Unlock()

	return l.stopDelay
}

func (l *fakeLauncher) Kind() worker.Kind {
	return l.kind
}

//nolint:ireturn // The Launcher contract is returning a Process.
func (l *fakeLauncher) Launch(
	ctx context.Context,
	request worker.LaunchRequest,
) (worker.Process, error) {
	l.launched++

	if !l.connect {
		return &fakeProcess{launcher: l}, nil
	}

	process := &fakeProcess{launcher: l}

	if !l.background {
		if err := l.register(ctx, request.Document, process); err != nil {
			return nil, err
		}

		return process, nil
	}

	go func() {
		if err := l.register(ctx, request.Document, process); err != nil {
			l.t.Logf("fake worker failed to register: %v", err)
		}
	}()

	return process, nil
}

// register dials the controller as the worker and serves the connection.
func (l *fakeLauncher) register(
	ctx context.Context,
	document worker.LaunchDocument,
	process *fakeProcess,
) error {
	built := &fakeWorker{document: document}

	connection, err := protocol.Dial(ctx, document, built)
	if err != nil {
		return err
	}

	built.connection = connection
	process.attach(connection)

	l.mutex.Lock()
	l.workers = append(l.workers, built)
	l.mutex.Unlock()

	serveCtx := context.WithoutCancel(ctx)

	go func() {
		if err := connection.Serve(serveCtx); err != nil {
			l.t.Logf("fake worker stopped serving: %v", err)
		}
	}()

	return nil
}

type fakeProcess struct {
	mutex      sync.Mutex
	connection *protocol.Connection
	launcher   *fakeLauncher
}

func (p *fakeProcess) attach(connection *protocol.Connection) {
	p.mutex.Lock()
	defer p.mutex.Unlock()

	p.connection = connection
}

func (p *fakeProcess) Describe() worker.Descriptor {
	return worker.Descriptor{ProcessID: testProcessID}
}

func (p *fakeProcess) Stop(context.Context) error {
	p.mutex.Lock()
	defer p.mutex.Unlock()

	if err := p.launcher.currentStopErr(); err != nil {
		return err
	}

	time.Sleep(p.launcher.currentStopDelay())

	if p.connection != nil {
		p.connection.Close()
	}

	return nil
}

func (p *fakeProcess) Wait() (int, error) {
	return p.launcher.waitCode, nil
}

const testProcessID = 4242

type fixture struct {
	supervisor *supervisor.Supervisor
	store      *session.Store
	launcher   *fakeLauncher
	sessionID  uuid.UUID
	workspace  string
}

// newFixture builds a supervisor over a real store and a real socket.
//
// These tests do not call t.Parallel. db.Open installs the generated
// repositories as a package default, which is process-global state, so two
// fixtures opening a database at once race.
func newFixture(
	t *testing.T,
	connect bool,
	configure ...func(*supervisor.Options),
) fixture {
	t.Helper()

	handle, err := db.Open(t.Context(), db.Config{Directory: t.TempDir()})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, handle.Close()) })

	store, err := session.NewStore(handle, session.Options{})
	require.NoError(t, err)

	opened, err := store.OpenWorkspace(
		t.Context(),
		t.TempDir(),
		session.OpenSessionOptions{
			RootAgent:  "peen",
			ModelID:    "provider/model",
			AgentSpace: testSpaceControl,
		},
	)
	require.NoError(t, err)

	agentSpaces, err := worker.NewAgentSpaceSet(
		[]worker.AgentSpace{
			{Name: testSpaceControl, Kind: worker.KindControl, Revision: 1},
			{
				Name:     testSpaceDocker,
				Kind:     worker.KindDocker,
				Revision: 2,
				Image:    testDockerImage,
				Docker:   worker.DockerAccessNone,
				Network:  worker.NetworkModeBridge,
			},
		},
		testSpaceControl,
	)
	require.NoError(t, err)

	launcher := &fakeLauncher{
		kind:    worker.KindControl,
		connect: connect,
		t:       t,
	}

	options := supervisor.Options{
		Store:       store,
		AgentSpaces: agentSpaces,
		Launchers: map[worker.Kind]worker.Launcher{
			worker.KindControl: launcher,
		},
		SocketRoot:      socketRoot(t),
		ConfigDirectory: t.TempDir(),
		ReadyTimeout:    5 * time.Second,
		StopTimeout:     2 * time.Second,
	}
	for _, apply := range configure {
		apply(&options)
	}

	supervised, err := supervisor.New(options)
	require.NoError(t, err)

	t.Cleanup(func() {
		require.NoError(t, supervised.StopAll(context.Background()))
	})

	return fixture{
		supervisor: supervised,
		store:      store,
		launcher:   launcher,
		sessionID:  opened.Session.ID,
		workspace:  opened.Session.Workspace,
	}
}

func (f fixture) ensure(t *testing.T) *protocol.Worker {
	t.Helper()

	registered, err := f.supervisor.Ensure(
		t.Context(),
		supervisor.EnsureRequest{
			SessionID:      f.sessionID,
			Workspace:      f.workspace,
			AgentSpaceName: testSpaceControl,
		},
	)
	require.NoError(t, err)

	return registered
}

// workerStore is the durable surface the connected fake worker holds.
func (f fixture) workerStore(t *testing.T) *protocol.Store {
	t.Helper()

	require.NotEmpty(t, f.launcher.workers)

	return f.launcher.workers[0].connection.Store()
}

// A launch records the generation before anything starts, then marks it ready
// only once the worker has registered with its credential.
func TestSupervisorRecordsAGenerationThenMarksItReady(t *testing.T) {
	fixture := newFixture(t, true)

	require.NotNil(t, fixture.ensure(t))

	current, err := fixture.store.CurrentWorkerGeneration(
		t.Context(),
		fixture.sessionID,
	)
	require.NoError(t, err)

	assert.Equal(t, string(worker.StateReady), current.State)
	assert.Equal(t, testSpaceControl, current.AgentSpace)
	assert.Equal(t, int64(1), current.AgentSpaceRevision)
	assert.Equal(t, string(worker.KindControl), current.Kind)
	assert.Equal(t, testProcessID, current.ProcessID)
	require.NotNil(t, current.StartedAt)

	// The raw credential is never stored, only its verification hash.
	issued := string(fixture.launcher.workers[0].document.Credential)

	assert.NotEmpty(t, current.CredentialHash)
	assert.NotEqual(t, issued, current.CredentialHash)
}

// A real worker process registers after Launch has returned. Every such launch
// must come up ready, however soon after its registration the supervisor looks
// for the connection.
func TestSupervisorReadiesAWorkerThatRegistersAfterLaunchReturns(t *testing.T) {
	fixture := newFixture(t, true)
	fixture.launcher.background = true

	for attempt := range testRelaunchCount {
		registered, err := fixture.supervisor.Ensure(
			t.Context(),
			supervisor.EnsureRequest{
				SessionID:      fixture.sessionID,
				Workspace:      fixture.workspace,
				AgentSpaceName: testSpaceControl,
			},
		)
		require.NoError(t, err, "launch %d", attempt)
		require.NotNil(t, registered, "launch %d", attempt)

		current, err := fixture.store.CurrentWorkerGeneration(
			t.Context(),
			fixture.sessionID,
		)
		require.NoError(t, err)
		assert.Equal(t, string(worker.StateReady), current.State)

		require.NoError(t, fixture.supervisor.Stop(t.Context(), fixture.sessionID))
	}

	assert.Equal(t, testRelaunchCount, fixture.launcher.launched)
}

// A session keeps one worker across turns rather than launching another.
func TestSupervisorReusesOneWorkerPerSession(t *testing.T) {
	fixture := newFixture(t, true)

	first := fixture.ensure(t)
	second := fixture.ensure(t)

	assert.Same(t, first, second)
	assert.Equal(t, 1, fixture.launcher.launched)
}

// A session moved to another agent space must not keep running in the worker
// it had. When that worker was not stopped at the move, the next Ensure
// replaces it with one in the agent space the session now names.
func TestSupervisorReplacesAWorkerInTheOldAgentSpace(t *testing.T) {
	dockerLauncher := &fakeLauncher{kind: worker.KindDocker, connect: true}
	fixture := newFixture(t, true, func(options *supervisor.Options) {
		options.Launchers[worker.KindDocker] = dockerLauncher
	})
	dockerLauncher.t = t

	first := fixture.ensure(t)

	moved, err := fixture.supervisor.Ensure(t.Context(),
		supervisor.EnsureRequest{
			SessionID:      fixture.sessionID,
			Workspace:      fixture.workspace,
			AgentSpaceName: testSpaceDocker,
		})
	require.NoError(t, err)

	assert.NotEqual(t, first.GenerationID, moved.GenerationID)
	assert.Equal(t, 1, dockerLauncher.launched)

	old, err := fixture.store.GetWorkerGeneration(t.Context(),
		fixture.sessionID, first.GenerationID)
	require.NoError(t, err)
	assert.NotEqual(t, string(worker.StateReady), old.State)

	current, found := fixture.supervisor.Current(fixture.sessionID)
	require.True(t, found)
	assert.Equal(t, moved.GenerationID, current.GenerationID)
}

// A Docker agent space on a controller with no Docker socket is refused
// outright. It never falls back to a control worker.
func TestSupervisorRefusesADockerSpaceWithoutDockerAuthority(t *testing.T) {
	fixture := newFixture(t, true)

	_, err := fixture.supervisor.Ensure(
		t.Context(),
		supervisor.EnsureRequest{
			SessionID:      fixture.sessionID,
			Workspace:      fixture.workspace,
			AgentSpaceName: testSpaceDocker,
		},
	)

	require.ErrorIs(t, err, worker.ErrDockerAuthorityUnavailable)
	assert.Zero(
		t,
		fixture.launcher.launched,
		"a refused Docker agent space must not launch a control worker instead",
	)

	_, err = fixture.store.CurrentWorkerGeneration(
		t.Context(),
		fixture.sessionID,
	)
	require.ErrorIs(
		t,
		err,
		commerr.ErrNotFound,
		"a refused agent space must not record a generation",
	)
}

// An agent space the deployment never offered is refused before anything is
// recorded.
func TestSupervisorRefusesAnUndefinedAgentSpace(t *testing.T) {
	fixture := newFixture(t, true)

	_, err := fixture.supervisor.Ensure(
		t.Context(),
		supervisor.EnsureRequest{
			SessionID:      fixture.sessionID,
			Workspace:      fixture.workspace,
			AgentSpaceName: testSpaceUnknown,
		},
	)

	require.ErrorIs(t, err, commerr.ErrPermissionDenied)
	assert.Zero(t, fixture.launcher.launched)
}

// A worker that never connects is recorded as failed rather than left pending.
func TestSupervisorFailsAGenerationThatNeverRegisters(t *testing.T) {
	fixture := newFixture(t, false)

	_, err := fixture.supervisor.Ensure(
		t.Context(),
		supervisor.EnsureRequest{
			SessionID:      fixture.sessionID,
			Workspace:      fixture.workspace,
			AgentSpaceName: testSpaceControl,
		},
	)
	require.ErrorIs(t, err, worker.ErrWorkerLaunchFailed)

	current, err := fixture.store.CurrentWorkerGeneration(
		t.Context(),
		fixture.sessionID,
	)
	require.NoError(t, err)

	assert.Equal(t, string(worker.StateFailed), current.State)
	assert.NotEmpty(t, current.FailureDetail)
	require.NotNil(t, current.EndedAt)
}

// A worker cannot register with a credential the controller did not issue for
// that generation, and it cannot register for another session.
func TestRegistrationRefusesForgedLaunchDocuments(t *testing.T) {
	testCases := []struct {
		name   string
		mutate func(worker.LaunchDocument) worker.LaunchDocument
	}{
		{
			name: "replayed credential",
			mutate: func(
				document worker.LaunchDocument,
			) worker.LaunchDocument {
				document.Credential = worker.Credential("not-the-issued-one")

				return document
			},
		},
		{
			name: "another session",
			mutate: func(
				document worker.LaunchDocument,
			) worker.LaunchDocument {
				document.SessionID = uuid.New()

				return document
			},
		},
		{
			name: "another generation",
			mutate: func(
				document worker.LaunchDocument,
			) worker.LaunchDocument {
				document.GenerationID = uuid.New()

				return document
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newFixture(t, true)

			fixture.ensure(t)

			forged := tc.mutate(fixture.launcher.workers[0].document)

			_, err := protocol.Dial(t.Context(), forged, &fakeWorker{})

			require.ErrorIs(t, err, protocol.ErrWorkerRejected)
		})
	}
}

// A registered worker cannot reach another session's durable records. Its
// socket binds one session and every frame is checked against it.
func TestWorkerCannotReachAnotherSession(t *testing.T) {
	fixture := newFixture(t, true)

	fixture.ensure(t)

	store := fixture.workerStore(t)
	foreign := uuid.New()

	_, readErr := store.Get(t.Context(), foreign)
	require.ErrorIs(t, readErr, commerr.ErrPermissionDenied)

	_, writeErr := store.CreateSessionNotice(
		t.Context(),
		foreign,
		session.CreateSessionNoticeInput{},
	)
	require.ErrorIs(t, writeErr, commerr.ErrPermissionDenied)
}

// A worker cannot claim a generation other than its own for a turn, which is
// what stops it relabelling work as having run somewhere it did not.
func TestWorkerCannotClaimAnotherGeneration(t *testing.T) {
	fixture := newFixture(t, true)

	fixture.ensure(t)

	store := fixture.workerStore(t)

	lease, err := store.AcquireTurn(
		t.Context(),
		fixture.sessionID,
		session.StartTurnInput{
			RequestID: uuid.New(),
			Workspace: fixture.workspace,
		},
	)
	require.NoError(t, err)

	t.Cleanup(func() { store.ReleaseTurn(lease) })

	err = store.RecordTurnWorkerGeneration(t.Context(), lease, uuid.New())

	require.ErrorIs(t, err, commerr.ErrPermissionDenied)
}

// A worker may not perform a control-plane operation even over its own socket.
func TestWorkerCannotPerformControlPlaneOperations(t *testing.T) {
	fixture := newFixture(t, true)

	fixture.ensure(t)

	store := fixture.workerStore(t)

	_, openErr := store.OpenWorkspace(
		t.Context(),
		fixture.workspace,
		session.OpenSessionOptions{},
	)
	require.ErrorIs(t, openErr, commerr.ErrPermissionDenied)

	_, generationErr := store.CreateWorkerGeneration(
		t.Context(),
		fixture.sessionID,
		session.CreateWorkerGenerationInput{},
	)
	require.ErrorIs(t, generationErr, commerr.ErrPermissionDenied)

	_, recoverErr := store.RecoverInterrupted(t.Context())
	require.ErrorIs(t, recoverErr, commerr.ErrPermissionDenied)
}

// A worker's durable writes land in the controller's database, which is the
// whole point of the protocol: the worker holds no handle of its own.
func TestWorkerWritesReachTheControllerDatabase(t *testing.T) {
	fixture := newFixture(t, true)

	fixture.ensure(t)

	store := fixture.workerStore(t)

	lease, err := store.AcquireTurn(
		t.Context(),
		fixture.sessionID,
		session.StartTurnInput{
			RequestID: uuid.New(),
			Workspace: fixture.workspace,
		},
	)
	require.NoError(t, err)

	require.NoError(t, store.AppendCheckpoint(
		t.Context(),
		lease,
		[]session.MessageInput{{
			ID:        uuid.New(),
			Workspace: fixture.workspace,
			Role:      models.MessageRoleAssistant,
			Content:   testWrittenMessage,
			ModelID:   "provider/model",
		}},
		nil,
	))

	store.ReleaseTurn(lease)

	// Read it back through the controller's own store, not the worker's.
	page, err := fixture.store.ListMessages(
		t.Context(),
		fixture.sessionID,
		session.ListMessagesOptions{},
	)
	require.NoError(t, err)

	found := false

	for _, stored := range page.Items {
		if stored.Content == testWrittenMessage {
			found = true
		}
	}

	assert.True(t, found, "the worker's message must be in the controller DB")
}

// Releasing a turn frees the controller's lease, so the next turn is not
// refused as busy.
func TestWorkerTurnLeaseReleasesOnTheController(t *testing.T) {
	fixture := newFixture(t, true)

	fixture.ensure(t)

	store := fixture.workerStore(t)

	first, err := store.AcquireTurn(
		t.Context(),
		fixture.sessionID,
		session.StartTurnInput{
			RequestID: uuid.New(),
			Workspace: fixture.workspace,
		},
	)
	require.NoError(t, err)

	assert.True(t, fixture.store.IsActive(fixture.sessionID))

	store.ReleaseTurn(first)

	assert.False(t, fixture.store.IsActive(fixture.sessionID))

	second, err := store.AcquireTurn(
		t.Context(),
		fixture.sessionID,
		session.StartTurnInput{
			RequestID: uuid.New(),
			Workspace: fixture.workspace,
		},
	)
	require.NoError(t, err)

	store.ReleaseTurn(second)
}

// Stopping a worker records the terminal transition and releases the socket.
func TestSupervisorStopRecordsTheTerminalState(t *testing.T) {
	fixture := newFixture(t, true)

	fixture.ensure(t)

	require.NoError(t, fixture.supervisor.Stop(t.Context(), fixture.sessionID))

	current, err := fixture.store.CurrentWorkerGeneration(
		t.Context(),
		fixture.sessionID,
	)
	require.NoError(t, err)

	assert.Equal(t, string(worker.StateStopped), current.State)
	require.NotNil(t, current.EndedAt)

	_, held := fixture.supervisor.Current(fixture.sessionID)
	assert.False(t, held)
}

// Shutdown stops every session's worker, and the whole of it has to fit the
// process's shutdown deadline. Workers stop side by side, so the time is that
// of the slowest worker, not the sum of all of them.
func TestSupervisorStopAllStopsWorkersConcurrently(t *testing.T) {
	const (
		sessions  = 4
		stopDelay = 400 * time.Millisecond
	)

	fixture := newFixture(t, true)
	fixture.ensure(t)

	for range sessions - 1 {
		opened, err := fixture.store.OpenWorkspace(t.Context(), t.TempDir(),
			session.OpenSessionOptions{
				RootAgent:  "peen",
				ModelID:    "provider/model",
				AgentSpace: testSpaceControl,
			})
		require.NoError(t, err)

		_, err = fixture.supervisor.Ensure(t.Context(),
			supervisor.EnsureRequest{
				SessionID:      opened.Session.ID,
				Workspace:      opened.Session.Workspace,
				AgentSpaceName: testSpaceControl,
			})
		require.NoError(t, err)
	}

	fixture.launcher.mutex.Lock()
	fixture.launcher.stopDelay = stopDelay
	fixture.launcher.mutex.Unlock()

	started := time.Now()
	require.NoError(t, fixture.supervisor.StopAll(t.Context()))
	assert.Less(t, time.Since(started), 2*stopDelay)

	_, held := fixture.supervisor.Current(fixture.sessionID)
	assert.False(t, held)
}

// socketRoot keeps a session socket inside the platform's sockaddr length
// limit, which a nested temporary directory would overrun.
func socketRoot(t *testing.T) string {
	t.Helper()

	root := filepath.Join(os.TempDir(), "peen-"+uuid.NewString()[:8])
	require.NoError(t, os.MkdirAll(root, testSocketRootMode))
	t.Cleanup(func() {
		require.NoError(t, os.RemoveAll(root))
	})

	return root
}

const testWaitExitCode = 137

// A worker that could not be stopped may still be running. Its generation is
// failed with the reason, and the exit code its Wait reports is not recorded
// as if the worker had ended.
func TestStopFailureFailsTheGenerationWithoutRecordingAnExit(t *testing.T) {
	fixture := newFixture(t, true)
	fixture.launcher.waitCode = testWaitExitCode

	registered := fixture.ensure(t)

	fixture.launcher.failStops(commerr.ErrFetchFailed)
	t.Cleanup(func() { fixture.launcher.failStops(nil) })

	err := fixture.supervisor.Stop(t.Context(), fixture.sessionID)
	require.ErrorIs(t, err, commerr.ErrFetchFailed)

	generation, err := fixture.store.GetWorkerGeneration(
		t.Context(), fixture.sessionID, registered.GenerationID,
	)
	require.NoError(t, err)

	assert.Equal(t, string(worker.StateFailed), generation.State)
	assert.NotEmpty(t, generation.FailureDetail)
	assert.Zero(t, generation.ExitCode, "no exit was read from the worker")
}

// A clean stop still records the exit code and a stopped generation.
func TestCleanStopRecordsTheExitCode(t *testing.T) {
	fixture := newFixture(t, true)
	fixture.launcher.waitCode = testWaitExitCode

	registered := fixture.ensure(t)

	require.NoError(t, fixture.supervisor.Stop(t.Context(), fixture.sessionID))

	generation, err := fixture.store.GetWorkerGeneration(
		t.Context(), fixture.sessionID, registered.GenerationID,
	)
	require.NoError(t, err)

	assert.Equal(t, string(worker.StateStopped), generation.State)
	assert.Equal(t, testWaitExitCode, generation.ExitCode)
}

// Current may run while the same session's worker is launching. It reads the
// entry the launch is still filling in, which the race detector checks.
func TestCurrentDuringALaunchIsRaceFree(t *testing.T) {
	fixture := newFixture(t, true)
	fixture.launcher.background = true

	var polling sync.WaitGroup

	done := make(chan struct{})

	for range 4 {
		polling.Go(func() {
			for {
				select {
				case <-done:
					return
				default:
					fixture.supervisor.Current(fixture.sessionID)
				}
			}
		})
	}

	registered := fixture.ensure(t)
	require.NotNil(t, registered)

	close(done)
	polling.Wait()
}
