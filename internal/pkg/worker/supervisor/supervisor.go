// Package supervisor owns the lifecycle of one controller's session workers.
//
// It is the only place a worker is created, so the agent space policy cannot be
// bypassed, no worker runs without a durable generation row, and no worker is
// accepted without the credential this controller issued for that exact
// generation.
package supervisor

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/ctxscope"
	"github.com/psyb0t/peen/internal/pkg/db"
	"github.com/psyb0t/peen/internal/pkg/harness"
	"github.com/psyb0t/peen/internal/pkg/metrics"
	"github.com/psyb0t/peen/internal/pkg/session"
	"github.com/psyb0t/peen/internal/pkg/worker"
	"github.com/psyb0t/peen/internal/pkg/worker/protocol"
)

const (
	// defaultReadyTimeout bounds how long a launch waits for the worker to
	// register. A worker that has not connected by then is treated as failed
	// and its generation is recorded that way.
	defaultReadyTimeout = 60 * time.Second
)

// DefaultStopTimeout bounds a graceful stop before the launcher is asked to
// end the worker outright. The controller's shutdown deadline is sized from
// it.
const DefaultStopTimeout = 20 * time.Second

// Options builds a supervisor.
type Options struct {
	Store       *session.Store
	Workflows   *db.WorkflowStorage
	AgentSpaces *worker.AgentSpaceSet

	// Metrics counts worker lifecycles and takes each worker's reports. Nil
	// disables both.
	Metrics *metrics.Metrics

	// Launchers holds one launcher per kind. A kind with no launcher cannot
	// run: a Docker agent space on a controller with no Docker socket is
	// refused rather than run somewhere else.
	Launchers map[worker.Kind]worker.Launcher

	// SocketRoot is the controller's private worker socket directory. It is
	// separate from the SQLite directory and from the public API.
	SocketRoot string

	// ConfigDirectory is the global Peen configuration every worker reads.
	ConfigDirectory string
	// WritableConfigDirectory mounts ConfigDirectory writable into Docker
	// workers instead of read-only.
	WritableConfigDirectory bool
	// LearnedDirectory is the global learned directory a Docker worker
	// mounts, or empty when auto-evolve is off. WritableLearnedDirectory
	// mounts it writable instead of read-only.
	LearnedDirectory         string
	WritableLearnedDirectory bool

	// SystemAgent allows a system session's worker to start. StateDirectory
	// is the path its instructions name.
	SystemAgent    bool
	StateDirectory string

	ReadyTimeout time.Duration
	StopTimeout  time.Duration

	// ResumeAfterCrash lets work a worker left unfinished when its connection
	// died continue in the next worker. False, the default, pauses it until a
	// turn resumes it.
	ResumeAfterCrash bool
}

// Supervisor holds one live worker per session.
type Supervisor struct {
	lifecycle *session.AdmissionGate
	options   Options

	mutex    sync.Mutex
	sessions map[uuid.UUID]*supervised
}

// supervised is one session's live worker and the machinery behind it.
type supervised struct {
	generationID uuid.UUID
	ready        chan struct{}
	readyOnce    sync.Once
	agentSpace   worker.AgentSpace

	// mutex guards listener and process. The entry is in the supervisor's map
	// before a launch sets them, and a caller outside the lifecycle gate may
	// read them meanwhile.
	mutex    sync.Mutex
	listener *protocol.Listener
	process  worker.Process
}

func (h *supervised) setListener(listener *protocol.Listener) {
	h.mutex.Lock()
	defer h.mutex.Unlock()

	h.listener = listener
}

func (h *supervised) currentListener() *protocol.Listener {
	h.mutex.Lock()
	defer h.mutex.Unlock()

	return h.listener
}

func (h *supervised) setProcess(process worker.Process) {
	h.mutex.Lock()
	defer h.mutex.Unlock()

	h.process = process
}

//nolint:ireturn // The Process contract is the held value.
func (h *supervised) currentProcess() worker.Process {
	h.mutex.Lock()
	defer h.mutex.Unlock()

	return h.process
}

// New validates the supervisor's dependencies.
func New(options Options) (*Supervisor, error) {
	if options.Store == nil || options.AgentSpaces == nil {
		return nil, ctxerrors.Wrap(
			commerr.ErrRequiredFieldNotSet,
			"worker supervisor dependency",
		)
	}

	if options.SocketRoot == "" || options.ConfigDirectory == "" {
		return nil, ctxerrors.Wrap(
			commerr.ErrRequiredFieldNotSet,
			"worker supervisor socket root and configuration directory",
		)
	}

	if err := worker.ValidateSocketRoot(options.SocketRoot); err != nil {
		return nil, ctxerrors.Wrap(err, "validate the worker socket root")
	}

	if options.ReadyTimeout <= 0 {
		options.ReadyTimeout = defaultReadyTimeout
	}

	if options.StopTimeout <= 0 {
		options.StopTimeout = DefaultStopTimeout
	}

	if options.Launchers == nil {
		options.Launchers = map[worker.Kind]worker.Launcher{}
	}

	return &Supervisor{
		lifecycle: session.NewAdmissionGate(),
		options:   options,
		sessions:  map[uuid.UUID]*supervised{},
	}, nil
}

// AgentSpaces exposes the deployment's allowed agent spaces for reporting.
func (s *Supervisor) AgentSpaces() *worker.AgentSpaceSet {
	return s.options.AgentSpaces
}

// EnsureRequest asks for one session's live worker.
type EnsureRequest struct {
	SessionID      uuid.UUID
	Workspace      string
	AgentSpaceName string

	// system is set from the session row, never by a caller.
	system bool
}

// Ensure returns the session's registered worker, launching one when the
// session has none.
//
// A session keeps its worker across turns. A worker whose connection ended is
// replaced by a new generation rather than reused, and the replacement is
// recorded before it runs.
func (s *Supervisor) Ensure(
	ctx context.Context,
	request EnsureRequest,
) (*protocol.Worker, error) {
	if request.SessionID == uuid.Nil {
		return nil, ctxerrors.Wrap(
			commerr.ErrRequiredFieldNotSet,
			"worker session",
		)
	}

	release, err := s.lifecycle.Acquire(ctx, request.SessionID)
	if err != nil {
		return nil, ctxerrors.Wrap(err, "serialize worker startup")
	}
	defer release()

	live, found, err := s.liveInRequestedSpace(ctx, request)
	if err != nil {
		return nil, err
	}

	if found {
		return live, nil
	}

	err = s.settleDisconnectedWorker(ctx, request.SessionID, uuid.Nil)
	if err != nil {
		return nil, ctxerrors.Wrap(
			err, "settle disconnected worker before replacement",
		)
	}

	agentSpace, system, err := s.agentSpaceFor(ctx, request)
	if err != nil {
		return nil, err
	}

	request.system = system

	launcher, err := s.launcherFor(agentSpace)
	if err != nil {
		return nil, err
	}

	return s.launch(ctx, request, agentSpace, launcher)
}

// agentSpaceFor picks where the session's worker runs. The session row decides
// it here, on every launch, so a turn, a wake-up, and crash recovery all treat
// a system session the same way. The system session runs in the control agent
// space whether or not this deployment offers that space to clients.
func (s *Supervisor) agentSpaceFor(
	ctx context.Context,
	request EnsureRequest,
) (worker.AgentSpace, bool, error) {
	stored, err := s.options.Store.Get(ctx, request.SessionID)
	if err != nil {
		return worker.AgentSpace{}, false, ctxerrors.Wrap(
			err, "load the session",
		)
	}

	if stored.RootAgent == harness.SystemAgentName {
		if !s.options.SystemAgent {
			return worker.AgentSpace{}, false, ctxerrors.Wrap(
				commerr.ErrPermissionDenied, "the system agent is off",
			)
		}

		return worker.AgentSpace{
			Name: worker.AgentSpaceControl,
			Kind: worker.KindControl,
		}, true, nil
	}

	agentSpace, err := s.options.AgentSpaces.Select(request.AgentSpaceName)
	if err != nil {
		return worker.AgentSpace{}, false, ctxerrors.Wrap(
			err, "select the agent space",
		)
	}

	return agentSpace, false, nil
}

// launcherFor resolves the launcher an agent space needs, refusing plainly
// when the controller lacks the authority that agent space requires.
//
//nolint:ireturn // Selecting between launch forms is the point.
func (s *Supervisor) launcherFor(
	agentSpace worker.AgentSpace,
) (worker.Launcher, error) {
	launcher, found := s.options.Launchers[agentSpace.Kind]
	if found {
		return launcher, nil
	}

	if agentSpace.RequiresDockerAuthority() {
		return nil, ctxerrors.Wrapf(
			worker.ErrDockerAuthorityUnavailable,
			"agent space %q requires a controller Docker socket",
			agentSpace.Name,
		)
	}

	return nil, ctxerrors.Wrapf(
		commerr.ErrNotImplemented,
		"no launcher is registered for %q workers",
		agentSpace.Kind,
	)
}

// launch records the generation, opens its socket, starts the worker, and
// waits for it to register.
func (s *Supervisor) launch(
	ctx context.Context,
	request EnsureRequest,
	agentSpace worker.AgentSpace,
	launcher worker.Launcher,
) (*protocol.Worker, error) {
	document, err := s.recordGeneration(ctx, request, agentSpace)
	if err != nil {
		return nil, err
	}

	held := &supervised{
		generationID: document.GenerationID,
		ready:        make(chan struct{}),
		agentSpace:   agentSpace,
	}

	s.mutex.Lock()
	s.sessions[request.SessionID] = held
	s.mutex.Unlock()

	startedAt := time.Now()

	registered, err := s.start(
		ctx,
		request,
		agentSpace,
		launcher,
		held,
		document,
	)
	s.observeWorkerStart(request, held, time.Since(startedAt), err)

	if err != nil {
		s.abandon(ctx, request.SessionID, held, err)

		return nil, err
	}

	return registered, nil
}

func (s *Supervisor) observeWorkerStart(
	request EnsureRequest,
	held *supervised,
	duration time.Duration,
	startErr error,
) {
	outcome := metrics.OutcomeSuccess
	if startErr != nil {
		outcome = metrics.OutcomeError
	}

	s.options.Metrics.Record(metrics.Observation{
		Kind:               metrics.KindWorkerStarted,
		SessionID:          request.SessionID.String(),
		WorkerGenerationID: held.generationID.String(),
		Name:               string(held.agentSpace.Kind),
		Outcome:            outcome,
		DurationMS:         duration.Milliseconds(),
	})
}

func (s *Supervisor) observeWorkerExit(held *supervised, exitCode *int) {
	outcome := metrics.OutcomeError
	if exitCode != nil && *exitCode == 0 {
		outcome = metrics.OutcomeSuccess
	}

	s.options.Metrics.Record(metrics.Observation{
		Kind:               metrics.KindWorkerExited,
		WorkerGenerationID: held.generationID.String(),
		Name:               string(held.agentSpace.Kind),
		Outcome:            outcome,
	})
}

// recordGeneration mints the credential and writes the generation row before
// anything launches, so a controller that dies mid-launch still leaves a
// generation an operator can reconcile.
func (s *Supervisor) recordGeneration(
	ctx context.Context,
	request EnsureRequest,
	agentSpace worker.AgentSpace,
) (worker.LaunchDocument, error) {
	credential, err := worker.NewCredential()
	if err != nil {
		return worker.LaunchDocument{}, ctxerrors.Wrap(
			err,
			"mint the worker credential",
		)
	}

	generationID := uuid.New()
	socketPath := worker.SocketPathFor(
		s.options.SocketRoot,
		request.SessionID,
	)

	if _, err := s.options.Store.CreateWorkerGeneration(
		ctx,
		request.SessionID,
		session.CreateWorkerGenerationInput{
			ID:                 generationID,
			Kind:               string(agentSpace.Kind),
			AgentSpace:         agentSpace.Name,
			AgentSpaceRevision: agentSpace.Revision,
			State:              string(worker.StateRequested),
			Workspace:          request.Workspace,
			SocketPath:         socketPath,
			CredentialHash:     credential.Hash(),
		},
	); err != nil {
		return worker.LaunchDocument{}, ctxerrors.Wrap(
			err,
			"record the worker generation",
		)
	}

	document := worker.LaunchDocument{
		SessionID:       request.SessionID,
		GenerationID:    generationID,
		Credential:      credential,
		SocketPath:      socketPath,
		Workspace:       request.Workspace,
		ConfigDirectory: s.options.ConfigDirectory,
		AgentSpace:      agentSpace.Name,

		WritableConfigDirectory:  s.options.WritableConfigDirectory,
		LearnedDirectory:         s.options.LearnedDirectory,
		WritableLearnedDirectory: s.options.WritableLearnedDirectory,
	}

	if request.system {
		document.System = &worker.SystemLaunch{
			ConfigDirectory: s.options.ConfigDirectory,
			StateDirectory:  s.options.StateDirectory,
		}
	}

	return document, nil
}

// start opens the socket, launches the worker, and waits for registration.
func (s *Supervisor) start(
	ctx context.Context,
	request EnsureRequest,
	agentSpace worker.AgentSpace,
	launcher worker.Launcher,
	held *supervised,
	document worker.LaunchDocument,
) (*protocol.Worker, error) {
	listener, err := protocol.Listen(
		ctx,
		document.SocketPath,
		request.SessionID,
		s,
		s.options.Store,
		protocol.WithWorkflowStorage(s.options.Workflows),
		protocol.WithMetrics(s.options.Metrics),
		protocol.WithAllSessionMetrics(request.system),
	)
	if err != nil {
		return nil, ctxerrors.Wrap(err, "open the worker socket")
	}

	held.setListener(listener)

	serveCtx := context.WithoutCancel(ctx)

	go func() {
		if err := listener.Serve(serveCtx); err != nil {
			ctxscope.GetLogger(serveCtx).Error(
				"worker socket stopped serving",
				"session_id", request.SessionID.String(),
				"err", err,
			)
		}
	}()

	if err := s.options.Store.UpdateWorkerGenerationState(
		ctx,
		held.generationID,
		string(worker.StateStarting),
		"",
	); err != nil {
		return nil, ctxerrors.Wrap(err, "mark the worker generation starting")
	}

	process, err := s.runLauncher(ctx, launcher, document, agentSpace)
	if err != nil {
		return nil, err
	}

	held.setProcess(process)

	if err := s.recordIdentity(ctx, held, process.Describe()); err != nil {
		return nil, err
	}

	return s.awaitRegistration(ctx, request.SessionID, held)
}

// runLauncher starts the worker.
//
// Every launch form hands the document to the worker over a pipe, so the
// supervisor never writes a credential to disk for either one.
//
//nolint:ireturn // The Launcher contract is returning a Process.
func (s *Supervisor) runLauncher(
	ctx context.Context,
	launcher worker.Launcher,
	document worker.LaunchDocument,
	agentSpace worker.AgentSpace,
) (worker.Process, error) {
	process, err := launcher.Launch(ctx, worker.LaunchRequest{
		Document:   document,
		AgentSpace: agentSpace,
	})
	if err != nil {
		return nil, ctxerrors.Wrap(err, "launch the session worker")
	}

	return process, nil
}

func (s *Supervisor) recordIdentity(
	ctx context.Context,
	held *supervised,
	descriptor worker.Descriptor,
) error {
	if descriptor.ProcessID != 0 {
		if err := s.options.Store.RecordWorkerProcess(
			ctx,
			held.generationID,
			descriptor.ProcessID,
		); err != nil {
			return ctxerrors.Wrap(err, "record the worker process")
		}
	}

	if descriptor.ContainerID == "" {
		return nil
	}

	if err := s.options.Store.RecordWorkerContainer(
		ctx,
		held.generationID,
		descriptor.ContainerID,
		descriptor.ImageDigest,
	); err != nil {
		return ctxerrors.Wrap(err, "record the worker container")
	}

	return nil
}

// awaitRegistration waits for the worker to connect and prove its credential.
func (s *Supervisor) awaitRegistration(
	ctx context.Context,
	sessionID uuid.UUID,
	held *supervised,
) (*protocol.Worker, error) {
	timer := time.NewTimer(s.options.ReadyTimeout)
	defer timer.Stop()

	select {
	case <-held.ready:
	case <-timer.C:
		return nil, ctxerrors.Wrapf(
			worker.ErrWorkerLaunchFailed,
			"the worker did not register within %s",
			s.options.ReadyTimeout,
		)
	case <-ctx.Done():
		return nil, ctxerrors.Wrap(ctx.Err(), "await worker registration")
	}

	registered, found := held.currentListener().Connected()
	if !found {
		return nil, ctxerrors.Wrap(
			worker.ErrWorkerLaunchFailed,
			"the worker disconnected before it could run work",
		)
	}

	if err := s.options.Store.UpdateWorkerGenerationState(
		ctx,
		held.generationID,
		string(worker.StateReady),
		"",
	); err != nil {
		return nil, ctxerrors.Wrap(err, "mark the worker generation ready")
	}

	ctxscope.GetLogger(ctx).Info(
		"session worker ready",
		"session_id", sessionID.String(),
		"generation_id", held.generationID.String(),
		"agent_space", held.agentSpace.Name,
		"kind", string(held.agentSpace.Kind),
	)

	return registered, nil
}

// AcceptWorker verifies one registration against the durable generation.
//
// A worker is accepted only when this controller recorded that session, that
// generation, and that credential hash, and the generation has not already
// ended. It is what stops a worker replaying another generation's credential.
func (s *Supervisor) AcceptWorker(
	ctx context.Context,
	hello protocol.Hello,
) (protocol.HelloAck, error) {
	generation, err := s.options.Store.GetWorkerGeneration(
		ctx,
		hello.SessionID,
		hello.GenerationID,
	)
	if err != nil {
		return protocol.HelloAck{}, ctxerrors.Wrap(
			commerr.ErrPermissionDenied,
			"no such worker generation for this session",
		)
	}

	if worker.State(generation.State).Terminal() {
		return protocol.HelloAck{}, ctxerrors.Wrap(
			commerr.ErrPermissionDenied,
			"this worker generation has already ended",
		)
	}

	if !hello.Credential.Matches(generation.CredentialHash) {
		return protocol.HelloAck{}, ctxerrors.Wrap(
			commerr.ErrPermissionDenied,
			"the worker credential does not match this generation",
		)
	}

	stored, err := s.options.Store.Get(ctx, hello.SessionID)
	if err != nil {
		return protocol.HelloAck{}, ctxerrors.Wrap(
			err,
			"load the session for worker registration",
		)
	}

	return protocol.HelloAck{
		SessionID:  stored.ID,
		Workspace:  stored.Workspace,
		AgentSpace: generation.AgentSpace,
	}, nil
}

// WorkerConnected releases the launch that is waiting for this generation.
// The listener calls it only after the worker is installed, so the launch
// always finds the connection it was released for.
func (s *Supervisor) WorkerConnected(sessionID, generationID uuid.UUID) {
	s.mutex.Lock()
	held, found := s.sessions[sessionID]
	s.mutex.Unlock()

	if !found || held.generationID != generationID {
		return
	}

	held.readyOnce.Do(func() { close(held.ready) })
}

// live returns a session's worker when one is still connected.
func (s *Supervisor) live(sessionID uuid.UUID) (*protocol.Worker, bool) {
	s.mutex.Lock()
	held, found := s.sessions[sessionID]
	s.mutex.Unlock()

	if !found {
		return nil, false
	}

	listener := held.currentListener()
	if listener == nil {
		return nil, false
	}

	return listener.Connected()
}

// liveInRequestedSpace returns the session's live worker when it runs in the
// agent space the session now names. A worker left in another space, because
// the session moved and the stop at the move did not happen, is stopped here
// so the caller launches one in the right space. The caller holds the
// session's lifecycle admission.
func (s *Supervisor) liveInRequestedSpace(
	ctx context.Context,
	request EnsureRequest,
) (*protocol.Worker, bool, error) {
	live, found := s.live(request.SessionID)
	if !found {
		return nil, false, nil
	}

	wanted, _, err := s.agentSpaceFor(ctx, request)
	if err != nil {
		return nil, false, err
	}

	s.mutex.Lock()
	held := s.sessions[request.SessionID]
	s.mutex.Unlock()

	if held == nil || (held.agentSpace.Name == wanted.Name &&
		held.agentSpace.Revision == wanted.Revision) {
		return live, true, nil
	}

	s.mutex.Lock()
	if s.sessions[request.SessionID] == held {
		delete(s.sessions, request.SessionID)
	}
	s.mutex.Unlock()

	ctxscope.GetLogger(ctx).Info("replacing a worker in another agent space",
		"session_id", request.SessionID.String(),
		"from_agent_space", held.agentSpace.Name,
		"to_agent_space", wanted.Name,
	)

	if err := s.stopHeld(ctx, request.SessionID, held); err != nil {
		ctxscope.GetLogger(ctx).Warn(
			"stopping the worker in the old agent space failed",
			"reason", "agent_space_replacement_stop_failed",
			"session_id", request.SessionID.String(),
			"err", err,
		)
	}

	return nil, false, nil
}

// Current reports a session's live worker without launching one.
func (s *Supervisor) Current(sessionID uuid.UUID) (*protocol.Worker, bool) {
	return s.live(sessionID)
}

// EnsureSessionWorker is Ensure in the shape the control surface routes with.
//
// The workspace and agent space come from the stored session, so a client
// naming a session cannot also choose where it runs or what it may do.
func (s *Supervisor) EnsureSessionWorker(
	ctx context.Context,
	sessionID uuid.UUID,
	workspace string,
	agentSpaceName string,
) (*protocol.Worker, error) {
	return s.Ensure(ctx, EnsureRequest{
		SessionID:      sessionID,
		Workspace:      workspace,
		AgentSpaceName: agentSpaceName,
	})
}

// abandon records a failed launch and releases everything it opened.
func (s *Supervisor) abandon(
	ctx context.Context,
	sessionID uuid.UUID,
	held *supervised,
	cause error,
) {
	logger := ctxscope.GetLogger(ctx)

	s.mutex.Lock()

	if s.sessions[sessionID] == held {
		delete(s.sessions, sessionID)
	}

	s.mutex.Unlock()

	if process := held.currentProcess(); process != nil {
		stopCtx, cancel := context.WithTimeout(
			context.WithoutCancel(ctx),
			s.options.StopTimeout,
		)
		defer cancel()

		if err := process.Stop(stopCtx); err != nil {
			logger.Warn(
				"stopping a failed worker did not succeed",
				"reason", "worker_stop_failed",
				"session_id", sessionID.String(),
				"err", err,
			)
		}
	}

	if listener := held.currentListener(); listener != nil {
		listener.Close()
	}

	if err := s.options.Store.UpdateWorkerGenerationState(
		context.WithoutCancel(ctx),
		held.generationID,
		string(worker.StateFailed),
		cause.Error(),
	); err != nil {
		logger.Error(
			"recording a failed worker generation failed",
			"session_id", sessionID.String(),
			"generation_id", held.generationID.String(),
			"err", err,
		)
	}
}

// Stop ends one session's worker and records the transition. Stopping a
// session that has none is not an error.
func (s *Supervisor) Stop(ctx context.Context, sessionID uuid.UUID) error {
	release, err := s.lifecycle.Acquire(ctx, sessionID)
	if err != nil {
		return ctxerrors.Wrap(err, "serialize worker shutdown")
	}
	defer release()

	s.mutex.Lock()
	held, found := s.sessions[sessionID]

	if found {
		delete(s.sessions, sessionID)
	}

	s.mutex.Unlock()

	if !found {
		return nil
	}

	return s.stopHeld(ctx, sessionID, held)
}

func (s *Supervisor) stopHeld(
	ctx context.Context,
	sessionID uuid.UUID,
	held *supervised,
) error {
	logger := ctxscope.GetLogger(ctx)

	if err := s.options.Store.UpdateWorkerGenerationState(
		ctx,
		held.generationID,
		string(worker.StateStopping),
		"",
	); err != nil {
		logger.Warn(
			"marking a worker generation stopping failed",
			"reason", "worker_state_write_failed",
			"session_id", sessionID.String(),
			"err", err,
		)
	}

	stopCtx, cancel := context.WithTimeout(ctx, s.options.StopTimeout)
	defer cancel()

	// Asking the worker to finish over the protocol comes first, so it can
	// release its turn and record a final transition before the process ends.
	listener := held.currentListener()

	if registered, connected := listener.Connected(); connected {
		if err := registered.Shutdown(stopCtx); err != nil {
			logger.Debug(
				"the worker did not answer the shutdown command",
				"session_id", sessionID.String(),
				"err", err,
			)
		}
	}

	var stopErr error

	if process := held.currentProcess(); process != nil {
		if err := process.Stop(stopCtx); err != nil {
			stopErr = ctxerrors.Wrap(err, "stop the session worker")
		} else {
			s.recordExit(ctx, held)
		}
	}

	listener.Close()

	return s.markStopped(ctx, held, stopErr)
}

// markStopped records how a stop ended. A worker that could not be stopped may
// still be running, so its generation is failed with the reason rather than
// recorded as a clean stop with an exit code nobody read.
func (s *Supervisor) markStopped(
	ctx context.Context,
	held *supervised,
	stopErr error,
) error {
	endState, detail := worker.StateStopped, ""
	if stopErr != nil {
		endState, detail = worker.StateFailed, stopErr.Error()
	}

	if err := s.options.Store.UpdateWorkerGenerationState(
		ctx,
		held.generationID,
		string(endState),
		detail,
	); err != nil {
		return errors.Join(
			stopErr,
			ctxerrors.Wrapf(err, "mark the worker generation %s", endState),
		)
	}

	return stopErr
}

func (s *Supervisor) recordExit(ctx context.Context, held *supervised) {
	code, err := held.currentProcess().Wait()
	if err != nil {
		ctxscope.GetLogger(ctx).Debug(
			"reading the worker exit status failed",
			"generation_id", held.generationID.String(),
			"err", err,
		)
		s.observeWorkerExit(held, nil)

		return
	}

	s.observeWorkerExit(held, &code)

	if err := s.options.Store.RecordWorkerExit(
		ctx,
		held.generationID,
		code,
	); err != nil {
		ctxscope.GetLogger(ctx).Warn(
			"recording the worker exit status failed",
			"reason", "worker_exit_write_failed",
			"generation_id", held.generationID.String(),
			"err", err,
		)
	}
}

// StopAll ends every supervised worker, reporting the first failure while
// still stopping the rest.
func (s *Supervisor) StopAll(ctx context.Context) error {
	s.mutex.Lock()
	sessions := make([]uuid.UUID, 0, len(s.sessions))

	for sessionID := range s.sessions {
		sessions = append(sessions, sessionID)
	}

	s.mutex.Unlock()

	// Workers stop side by side, so shutdown takes as long as the slowest
	// worker rather than the sum of all of them, and fits the process's
	// shutdown deadline.
	var (
		wg       sync.WaitGroup
		errMutex sync.Mutex
		firstErr error
	)

	for _, sessionID := range sessions {
		wg.Go(func() {
			err := s.Stop(ctx, sessionID)
			if err == nil {
				return
			}

			ctxscope.GetLogger(ctx).Warn(
				"stopping a session worker failed, continuing",
				"reason", "shutdown_continues",
				"session_id", sessionID.String(),
				"err", err,
			)

			errMutex.Lock()
			if firstErr == nil {
				firstErr = err
			}
			errMutex.Unlock()
		})
	}

	wg.Wait()

	return firstErr
}
