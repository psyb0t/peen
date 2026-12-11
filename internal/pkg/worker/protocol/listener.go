package protocol

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/ctxscope"
	"github.com/psyb0t/peen/internal/pkg/db"
	"github.com/psyb0t/peen/internal/pkg/metrics"
	"github.com/psyb0t/peen/internal/pkg/session"
)

const (
	// socketDirectoryMode keeps the worker socket root private to the
	// controller's own account. A socket another account could connect to
	// would make the credential the only barrier.
	socketDirectoryMode os.FileMode = 0o700

	// socketMode keeps one session's socket private for the same reason.
	socketMode os.FileMode = 0o600

	// helloTimeout bounds how long an accepted connection may take to send
	// its hello. A launched worker dials and says hello at once.
	helloTimeout = 30 * time.Second

	// maxPendingRegistrations caps the connections waiting for their hello
	// at once. One session has one worker, so a few is plenty, and a process
	// that opens more cannot exhaust the controller's file descriptors.
	maxPendingRegistrations = 4
)

// Registrar verifies one worker's registration.
//
// The supervisor implements it against the durable generation record, so a
// worker is accepted only when the controller itself recorded that session,
// that generation, and that credential hash.
type Registrar interface {
	AcceptWorker(ctx context.Context, hello Hello) (HelloAck, error)

	// WorkerConnected reports an accepted worker once Connected returns it
	// and its hello ack is sent. AcceptWorker runs before the listener
	// installs the worker, so it cannot be the readiness signal.
	WorkerConnected(sessionID, generationID uuid.UUID)
}

type disconnectObserver interface {
	WorkerDisconnected(ctx context.Context, sessionID, generationID uuid.UUID)
}

// Listener is one session's private worker socket.
//
// It accepts exactly the worker its controller launched. A second connection
// on the same socket is refused while one is live, because one generation is
// one process.
type Listener struct {
	socketPath string
	sessionID  uuid.UUID
	registrar  Registrar
	store      *session.Store
	workflows  *db.WorkflowStorage
	metrics    *metrics.Metrics
	net        net.Listener

	// readsAllMetrics marks the system worker's listener.
	readsAllMetrics bool

	mutex     sync.Mutex
	connected *Worker

	// registering is true while one hello is being accepted, so a second
	// hello is refused before the first worker is published.
	registering bool

	closed    chan struct{}
	closeOnce sync.Once

	// helloTimeout is the hello deadline, helloTimeout unless a test
	// shortens it. pending holds one token per connection still registering.
	helloTimeout time.Duration
	pending      chan struct{}

	// beforeAck runs just before a hello ack is written, with the listener's
	// mutex held. Only tests set it.
	beforeAck func()
}

// Worker is a registered worker as the controller holds it.
type Worker struct {
	conn         *Conn
	SessionID    uuid.UUID
	GenerationID uuid.UUID
	metrics      *metrics.WorkerIngest
}

type ListenerOption func(*Listener)

// WithMetrics sends authenticated workers' reports to the controller's
// registry.
func WithMetrics(collector *metrics.Metrics) ListenerOption {
	return func(listener *Listener) { listener.metrics = collector }
}

// workerIngest binds metrics to the identity this connection authenticated.
func (l *Listener) workerIngest(hello Hello) *metrics.WorkerIngest {
	if l.metrics == nil {
		return nil
	}

	ingest := l.metrics.NewWorkerIngest(hello.SessionID, hello.GenerationID)
	if l.readsAllMetrics {
		ingest.ReadAllSessions()
	}

	return ingest
}

// WithAllSessionMetrics lets this listener's worker read every session's
// metrics. The supervisor sets it for the system worker alone.
func WithAllSessionMetrics(enabled bool) ListenerOption {
	return func(listener *Listener) { listener.readsAllMetrics = enabled }
}

// WithWorkflowStorage lends controller storage to authenticated generations.
// The listener never closes the storage.
func WithWorkflowStorage(storage *db.WorkflowStorage) ListenerOption {
	return func(listener *Listener) { listener.workflows = storage }
}

// Listen opens one session's private socket.
//
// A stale socket file from a controller that died is removed first, because a
// Unix socket is not cleaned up by the kernel and the new controller owns this
// path by construction: it is named for the session and lives under the
// controller's own private root.
func Listen(
	ctx context.Context,
	socketPath string,
	sessionID uuid.UUID,
	registrar Registrar,
	store *session.Store,
	options ...ListenerOption,
) (*Listener, error) {
	if err := os.MkdirAll(
		filepath.Dir(socketPath),
		socketDirectoryMode,
	); err != nil {
		return nil, ctxerrors.Wrap(err, "create the worker socket root")
	}

	if err := os.Remove(socketPath); err != nil && !os.IsNotExist(err) {
		return nil, ctxerrors.Wrap(err, "remove a stale worker socket")
	}

	config := net.ListenConfig{}

	socket, err := config.Listen(ctx, "unix", socketPath)
	if err != nil {
		return nil, ctxerrors.Wrap(err, "listen on the worker socket")
	}

	if err := os.Chmod(socketPath, socketMode); err != nil {
		return nil, ctxerrors.Wrap(
			err,
			"restrict the worker socket permissions",
		)
	}

	listener := &Listener{
		closed:       make(chan struct{}),
		socketPath:   socketPath,
		sessionID:    sessionID,
		registrar:    registrar,
		store:        store,
		net:          socket,
		helloTimeout: helloTimeout,
		pending:      make(chan struct{}, maxPendingRegistrations),
	}
	for _, option := range options {
		option(listener)
	}

	return listener, nil
}

// Path is the socket a worker launch document points at.
func (l *Listener) Path() string {
	return l.socketPath
}

// Serve accepts worker connections until the context ends or the listener is
// closed.
func (l *Listener) Serve(ctx context.Context) error {
	go func() {
		select {
		case <-ctx.Done():
			l.Close()
		case <-l.closed:
		}
	}()

	for {
		socket, err := l.net.Accept()
		if err != nil {
			// A closed listener is the ordinary end of serving, not a
			// failure to report.
			//nolint:nilerr // A closed listener ends serving cleanly.
			if ctx.Err() != nil || isClosed(err) {
				return nil
			}

			return ctxerrors.Wrap(err, "accept a worker connection")
		}

		select {
		case l.pending <- struct{}{}:
			go l.serveConnection(ctx, socket)
		default:
			l.refuseOverLimit(ctx, socket)
		}
	}
}

// refuseOverLimit closes a connection that arrived while
// maxPendingRegistrations others were still registering.
func (l *Listener) refuseOverLimit(ctx context.Context, socket net.Conn) {
	logger := ctxscope.GetLogger(ctx)

	logger.Warn(
		"worker connection refused",
		"reason", "too_many_pending_registrations",
		"session_id", l.sessionID.String(),
	)

	if err := socket.Close(); err != nil {
		logger.Debug("closing a refused worker socket failed", "err", err)
	}
}

// serveConnection registers one worker and serves it until it disconnects.
// Its pending slot is given back once registration ends, before a refused
// socket closes, so the next connection finds the slot free.
func (l *Listener) serveConnection(ctx context.Context, socket net.Conn) {
	logger := ctxscope.GetLogger(ctx)

	registered, conn, err := l.register(ctx, socket)
	<-l.pending

	if err != nil {
		logger.Warn(
			"worker registration refused",
			"reason", "worker_registration_refused",
			"session_id", l.sessionID.String(),
			"err", err,
		)

		if closeErr := socket.Close(); closeErr != nil {
			logger.Debug("closing a refused worker socket failed",
				"err", closeErr)
		}

		return
	}

	defer l.disconnect(ctx, registered)

	if err := conn.Serve(ctx); err != nil {
		logger.Warn(
			"worker connection ended with an error",
			"session_id", registered.SessionID.String(),
			"generation_id", registered.GenerationID.String(),
			"err", err,
		)
	}
}

// receiveHello reads a connection's first frame within helloTimeout, then
// lifts the deadline so a registered worker may stay idle.
func (l *Listener) receiveHello(socket net.Conn, conn *Conn) (Frame, error) {
	if err := socket.SetReadDeadline(
		time.Now().Add(l.helloTimeout),
	); err != nil {
		return Frame{}, ctxerrors.Wrap(err, "set the worker hello deadline")
	}

	frame, err := conn.Receive()
	if err != nil {
		return Frame{}, ctxerrors.Wrap(err, "read the worker hello")
	}

	if err := socket.SetReadDeadline(time.Time{}); err != nil {
		return Frame{}, ctxerrors.Wrap(err, "clear the worker hello deadline")
	}

	return frame, nil
}

// register reads the hello frame, verifies it, and answers.
func (l *Listener) register(
	ctx context.Context,
	socket net.Conn,
) (*Worker, *Conn, error) {
	conn := NewConn(socket, nil)

	frame, err := l.receiveHello(socket, conn)
	if err != nil {
		return nil, nil, err
	}

	if frame.Kind != KindHello {
		refusal := ctxerrors.Wrapf(
			commerr.ErrValidationFailed,
			"a worker must register before sending %q",
			frame.Kind,
		)
		l.refuse(conn, refusal)

		return nil, nil, refusal
	}

	hello, err := decode[Hello](frame.Payload)
	if err != nil {
		l.refuse(conn, err)

		return nil, nil, err
	}

	// The socket already binds one session. A hello naming another is a worker
	// reaching for a session it was not launched for. Answering rather than
	// dropping the connection means that worker exits with a reason instead of
	// treating a silent close as a transport fault worth retrying.
	if hello.SessionID != l.sessionID {
		refusal := ctxerrors.Wrap(
			commerr.ErrPermissionDenied,
			"a worker may only register for the session it was launched for",
		)
		l.refuse(conn, refusal)

		return nil, nil, refusal
	}

	ack, err := l.registrar.AcceptWorker(ctx, hello)
	if err != nil {
		refusal := ctxerrors.Wrap(err, "accept the worker registration")
		l.refuse(conn, refusal)

		return nil, nil, refusal
	}

	registered, err := l.accept(ctx, conn, hello, ack)
	if err != nil {
		return nil, nil, err
	}

	l.registrar.WorkerConnected(hello.SessionID, hello.GenerationID)

	return registered, conn, nil
}

// accept installs the per-session handler and confirms registration.
//
// The worker becomes visible through Connected only once its hello ack is
// written, so no command can reach a worker still reading its registration
// answer. Until then a reservation keeps a second hello out. A failed ack
// gives the reservation back and releases what the registration created, so
// the session can register again.
func (l *Listener) accept(
	ctx context.Context,
	conn *Conn,
	hello Hello,
	ack HelloAck,
) (*Worker, error) {
	if err := l.reserve(conn); err != nil {
		return nil, err
	}

	registered, err := l.install(ctx, conn, hello, ack)
	if err != nil {
		l.mutex.Lock()
		l.registering = false
		l.mutex.Unlock()

		return nil, err
	}

	return registered, nil
}

// reserve claims the session's one worker slot, or refuses the registration.
func (l *Listener) reserve(conn *Conn) error {
	l.mutex.Lock()
	defer l.mutex.Unlock()

	if l.connected != nil || l.registering {
		refusal := ctxerrors.Wrap(
			commerr.ErrConflict,
			"this session already has a live worker",
		)
		l.refuse(conn, refusal)

		return refusal
	}

	l.registering = true

	return nil
}

// install builds the worker's handler, writes the hello ack, and publishes the
// worker. On failure it closes the connection and the metrics ingest.
func (l *Listener) install(
	ctx context.Context,
	conn *Conn,
	hello Hello,
	ack HelloAck,
) (*Worker, error) {
	controller := NewController(
		l.store, hello.SessionID, hello.GenerationID,
	)
	if l.workflows != nil {
		if err := controller.BindWorkflows(ctx, l.workflows); err != nil {
			return nil, ctxerrors.Wrap(err, "bind registered workflow worker")
		}
	}

	controller.metrics = l.workerIngest(hello)

	registered := &Worker{
		conn:         conn,
		SessionID:    hello.SessionID,
		GenerationID: hello.GenerationID,
		metrics:      controller.metrics,
	}
	conn.handler = controller

	if err := l.publish(conn, registered, ack); err != nil {
		controller.metrics.Close()
		controller.releaseWorkflows()
		conn.Close()

		return nil, err
	}

	return registered, nil
}

// publish writes the hello ack and then makes the worker visible, both under
// the listener's mutex. A caller of Connected waits for the mutex, so it sees
// the worker only after the ack is on the wire.
func (l *Listener) publish(
	conn *Conn,
	registered *Worker,
	ack HelloAck,
) error {
	payload, err := json.Marshal(ack)
	if err != nil {
		return ctxerrors.Wrap(err, "encode the worker hello ack")
	}

	l.mutex.Lock()
	defer l.mutex.Unlock()

	if l.beforeAck != nil {
		l.beforeAck()
	}

	if err := conn.Send(Frame{
		Kind:    KindHelloAck,
		Payload: payload,
	}); err != nil {
		return err
	}

	l.connected = registered
	l.registering = false

	return nil
}

// refuse answers a rejected registration so the worker exits with a reason
// instead of retrying against a controller that will never accept it.
func (l *Listener) refuse(conn *Conn, cause error) {
	if err := conn.Send(Frame{
		Kind:  KindHelloAck,
		Error: NewError(cause),
	}); err != nil {
		conn.Close()
	}
}

func (l *Listener) disconnect(ctx context.Context, registered *Worker) {
	l.mutex.Lock()
	if l.connected != registered {
		l.mutex.Unlock()

		return
	}

	l.connected = nil
	l.mutex.Unlock()

	registered.metrics.Close()

	if observer, found := l.registrar.(disconnectObserver); found {
		observer.WorkerDisconnected(
			ctx, registered.SessionID, registered.GenerationID,
		)
	}
}

// Connected returns the live worker, if one has registered.
func (l *Listener) Connected() (*Worker, bool) {
	l.mutex.Lock()
	defer l.mutex.Unlock()

	if l.connected == nil {
		return nil, false
	}

	select {
	case <-l.connected.conn.Done():
		return nil, false
	default:
		return l.connected, true
	}
}

// Close stops accepting and removes the socket file.
func (l *Listener) Close() {
	l.closeOnce.Do(func() {
		defer close(l.closed)

		if err := l.net.Close(); err != nil && !isClosed(err) {
			return
		}

		if registered, connected := l.Connected(); connected {
			registered.Disconnect()
		}

		if err := os.Remove(l.socketPath); err != nil && !os.IsNotExist(err) {
			return
		}
	})
}

// RunTurn hands one accepted user message to the worker and waits for its
// answer.
func (w *Worker) RunTurn(
	ctx context.Context,
	request RunTurn,
) (TurnResult, error) {
	payload, err := w.conn.Call(
		ctx,
		KindCommand,
		string(CommandRunTurn),
		request,
	)
	if err != nil {
		return TurnResult{}, ctxerrors.Wrap(err, "run a turn in the worker")
	}

	result := TurnResult{}
	if err := json.Unmarshal(payload, &result); err != nil {
		return TurnResult{}, ctxerrors.Wrap(err, "decode the turn result")
	}

	return result, nil
}

// Cancel asks the worker to cancel its session's active turn.
func (w *Worker) Cancel(ctx context.Context) (bool, error) {
	payload, err := w.conn.Call(
		ctx,
		KindCommand,
		string(CommandCancel),
		nil,
	)
	if err != nil {
		return false, ctxerrors.Wrap(err, "cancel the worker turn")
	}

	result := CancelResult{}
	if err := json.Unmarshal(payload, &result); err != nil {
		return false, ctxerrors.Wrap(err, "decode the cancel result")
	}

	return result.CancelRequested, nil
}

// CancelAgentRun asks the worker to stop one running child agent. False means
// this worker holds no such running child.
func (w *Worker) CancelAgentRun(
	ctx context.Context,
	agentRunID uuid.UUID,
) (bool, error) {
	payload, err := w.conn.Call(
		ctx,
		KindCommand,
		string(CommandCancelAgentRun),
		CancelAgentRun{AgentRunID: agentRunID},
	)
	if err != nil {
		return false, ctxerrors.Wrap(err, "cancel the worker agent run")
	}

	result := CancelResult{}
	if err := json.Unmarshal(payload, &result); err != nil {
		return false, ctxerrors.Wrap(err, "decode the agent run cancel result")
	}

	return result.CancelRequested, nil
}

// SignalJob asks the worker to signal one of its running jobs.
//
// A worker that no longer holds the job answers Handled false rather than an
// error, because the job may have exited between the caller's read and this
// command.
func (w *Worker) SignalJob(
	ctx context.Context,
	jobID uuid.UUID,
	signal string,
) (SignalJobResult, error) {
	payload, err := w.conn.Call(
		ctx,
		KindCommand,
		string(CommandSignalJob),
		SignalJob{JobID: jobID, Signal: signal},
	)
	if err != nil {
		return SignalJobResult{}, ctxerrors.Wrap(err, "signal the worker job")
	}

	result := SignalJobResult{}
	if err := json.Unmarshal(payload, &result); err != nil {
		return SignalJobResult{}, ctxerrors.Wrap(
			err,
			"decode the signalJob result",
		)
	}

	return result, nil
}

// Shutdown asks the worker to finish and exit.
func (w *Worker) Shutdown(ctx context.Context) error {
	if _, err := w.conn.Call(
		ctx,
		KindCommand,
		string(CommandShutdown),
		nil,
	); err != nil {
		return ctxerrors.Wrap(err, "ask the worker to shut down")
	}

	return nil
}

// Done closes when the worker's connection ends.
func (w *Worker) Done() <-chan struct{} {
	return w.conn.Done()
}

// Disconnect drops the connection without waiting for the worker.
func (w *Worker) Disconnect() {
	w.conn.Close()
}
