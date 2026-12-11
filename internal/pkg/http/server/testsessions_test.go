package server

import (
	"context"
	"sync"

	"github.com/google/uuid"
	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/peen/internal/pkg/agent"
	"github.com/psyb0t/peen/internal/pkg/harness"
	"github.com/psyb0t/peen/internal/pkg/http/api"
	"github.com/psyb0t/peen/internal/pkg/session"
)

// testSessionRegistry is the control-surface double the handler tests wire in.
// Its zero value refuses every open, so a test that cares about opening a
// workspace sets the field it needs rather than inheriting a permissive stub.
type testSessionRegistry struct {
	opened   api.OpenedSession
	openErr  error
	page     api.SessionPage
	listErr  error
	requests []string

	// agentSpaces records the agent space name each open carried, so a routing
	// test can assert the client's choice reached the registry.
	agentSpaces []string

	agentSpaceList api.AgentSpaceList
	rootList       api.WorkspaceRootList
	workerPage     api.WorkerGenerationPage
	workersErr     error

	decision        api.SessionAgentSpaceDecision
	decisionErr     error
	decisionPage    api.SessionAgentSpaceDecisionPage
	decisionListErr error

	// reconfigured records every agent space change the handler asked for, so
	// a test can assert the request body reached the registry unchanged.
	reconfigured []api.ReconfigureSessionRequest

	learnedList    api.LearnedFileList
	learnedContent api.LearnedFileContent
	learnedErr     error
	// learnedReferences records every learned file the handler named.
	learnedReferences []harness.LearnedFileReference

	mcpReport api.MCPStatusReport
	mcpErr    error
}

func (r *testSessionRegistry) MCPStatus(
	_ context.Context,
	_ uuid.UUID,
) (api.MCPStatusReport, error) {
	if r.mcpErr != nil {
		return api.MCPStatusReport{}, r.mcpErr
	}

	return r.mcpReport, nil
}

func (r *testSessionRegistry) ListLearnedFiles(
	_ context.Context,
	_ uuid.UUID,
) (api.LearnedFileList, error) {
	if r.learnedErr != nil {
		return api.LearnedFileList{}, r.learnedErr
	}

	return r.learnedList, nil
}

func (r *testSessionRegistry) ReadLearnedFile(
	_ context.Context,
	_ uuid.UUID,
	reference harness.LearnedFileReference,
) (api.LearnedFileContent, error) {
	r.learnedReferences = append(r.learnedReferences, reference)

	if r.learnedErr != nil {
		return api.LearnedFileContent{}, r.learnedErr
	}

	return r.learnedContent, nil
}

func (r *testSessionRegistry) DeleteLearnedFile(
	_ context.Context,
	_ uuid.UUID,
	reference harness.LearnedFileReference,
) error {
	r.learnedReferences = append(r.learnedReferences, reference)

	return r.learnedErr
}

func (r *testSessionRegistry) OpenWorkspaceSession(
	_ context.Context,
	workspace string,
	agentSpace string,
) (api.OpenedSession, error) {
	r.requests = append(r.requests, workspace)
	r.agentSpaces = append(r.agentSpaces, agentSpace)

	if r.openErr != nil {
		return api.OpenedSession{}, r.openErr
	}

	return r.opened, nil
}

func (r *testSessionRegistry) OpenSystemSession(
	_ context.Context,
) (api.OpenedSession, error) {
	if r.openErr != nil {
		return api.OpenedSession{}, r.openErr
	}

	return r.opened, nil
}

func (r *testSessionRegistry) AgentSpaces() api.AgentSpaceList {
	return r.agentSpaceList
}

func (r *testSessionRegistry) WorkspaceRoots() api.WorkspaceRootList {
	return r.rootList
}

func (r *testSessionRegistry) ListWorkerGenerations(
	_ context.Context,
	_ uuid.UUID,
	_ api.ListSessionWorkersParams,
) (api.WorkerGenerationPage, error) {
	if r.workersErr != nil {
		return api.WorkerGenerationPage{}, r.workersErr
	}

	return r.workerPage, nil
}

func (r *testSessionRegistry) ReconfigureSession(
	_ context.Context,
	_ uuid.UUID,
	request api.ReconfigureSessionRequest,
) (api.SessionAgentSpaceDecision, error) {
	r.reconfigured = append(r.reconfigured, request)

	if r.decisionErr != nil {
		return api.SessionAgentSpaceDecision{}, r.decisionErr
	}

	return r.decision, nil
}

func (r *testSessionRegistry) ListAgentSpaceDecisions(
	_ context.Context,
	_ uuid.UUID,
	_ api.ListSessionAgentSpaceDecisionsParams,
) (api.SessionAgentSpaceDecisionPage, error) {
	if r.decisionListErr != nil {
		return api.SessionAgentSpaceDecisionPage{}, r.decisionListErr
	}

	return r.decisionPage, nil
}

func (r *testSessionRegistry) ListSessions(
	_ context.Context,
	_ api.ListSessionsParams,
) (api.SessionPage, error) {
	if r.listErr != nil {
		return api.SessionPage{}, r.listErr
	}

	return r.page, nil
}

// testTurnRouter stands in for the control plane's worker routing.
//
// Production routes a turn to the session's worker over the private protocol.
// A transport test cares only that the routed session and request reached the
// router, so this records them and answers from the test runtime.
type testTurnRouter struct {
	cancelMu sync.Mutex
	runtime  *testRuntime
	runErr   error

	// hold, when set, blocks every routed message until it is closed.
	hold chan struct{}

	// sessions records the session each routed turn named, so a routing test
	// can assert the transport chose it rather than the message body.
	sessions []uuid.UUID

	// cancelledSessions records the sessions whose worker was asked to stop, so
	// a test can prove the cancel endpoint reached the worker rather than only
	// writing the durable flag.
	cancelledSessions []uuid.UUID

	// cancelRouted is what the worker reports back for a cancel.
	cancelRouted bool

	// cancelErr fails the routed cancel.
	cancelErr error

	// cancelledAgentRuns records the child agents whose worker was asked to
	// stop them.
	cancelledAgentRuns []uuid.UUID

	// signalledJobs records the jobs whose worker was asked to signal them, so
	// a test can prove the endpoint reached the worker holding the process
	// group rather than only writing the durable request.
	signalledJobs []uuid.UUID

	// signalSignal is the signal name the worker was asked for.
	signalSignal string

	// signalResponse is what the worker reports. Nil stands for a session with
	// no live worker.
	signalResponse *api.JobSignalResponse

	// signalErr fails the routed signal.
	signalErr error
}

func (r *testTurnRouter) ReserveSessionMessage(
	sessionID uuid.UUID,
) *session.AdmissionTicket {
	return session.NewAdmissionGate().Reserve(sessionID)
}

func (r *testTurnRouter) RunReservedSessionMessage(
	ctx context.Context,
	reservation *session.AdmissionTicket,
	request agent.MessageRequest,
	requestID uuid.UUID,
) (*agent.MessageRunResult, error) {
	defer reservation.Release()

	r.cancelMu.Lock()
	r.sessions = append(r.sessions, reservation.SessionID())
	r.cancelMu.Unlock()

	if r.runErr != nil {
		return nil, r.runErr
	}

	// A router with a hold keeps every message in flight until the test
	// closes it, and answers without touching the runtime.
	if r.hold != nil {
		<-r.hold

		return &agent.MessageRunResult{}, nil
	}

	return r.runtime.RunMessage(ctx, request, requestID, nil)
}

func (r *testTurnRouter) SignalSessionJob(
	_ context.Context,
	_ uuid.UUID,
	jobID uuid.UUID,
	signal string,
) (*api.JobSignalResponse, error) {
	r.signalledJobs = append(r.signalledJobs, jobID)

	if r.signalErr != nil {
		return nil, r.signalErr
	}

	if r.signalResponse == nil {
		return nil, nil //nolint:nilnil // Stands for no live worker.
	}

	r.signalResponse.JobId = jobID
	r.signalSignal = signal

	return r.signalResponse, nil
}

func (r *testTurnRouter) CancelSessionTurn(
	_ context.Context,
	sessionID uuid.UUID,
) (bool, error) {
	r.cancelMu.Lock()
	defer r.cancelMu.Unlock()

	r.cancelledSessions = append(r.cancelledSessions, sessionID)

	if r.cancelErr != nil {
		return false, r.cancelErr
	}

	return r.cancelRouted, nil
}

func (r *testTurnRouter) CancelSessionAgentRun(
	_ context.Context,
	_ uuid.UUID,
	agentRunID uuid.UUID,
) (bool, error) {
	r.cancelledAgentRuns = append(r.cancelledAgentRuns, agentRunID)

	if r.cancelErr != nil {
		return false, r.cancelErr
	}

	return r.cancelRouted, nil
}

// newTestServer builds a server for a handler test, supplying the control
// registry, turn router, and workspace file service when the test does not
// care about them. Production New requires every one of them, so these
// defaults never reach a deployment.
func newTestServer(deps Dependencies) (*Server, error) {
	if deps.Sessions == nil {
		deps.Sessions = &testSessionRegistry{
			openErr: ctxerrors.Wrap(
				commerr.ErrPermissionDenied,
				"test registry refuses every workspace by default",
			),
		}
	}

	if deps.Turns == nil {
		deps.Turns = &testTurnRouter{}

		runtime, isTestRuntime := deps.Runtime.(*testRuntime)
		if isTestRuntime {
			deps.Turns = &testTurnRouter{runtime: runtime}
		}
	}

	if deps.WorkspaceFiles == nil {
		deps.WorkspaceFiles = testWorkspaceFileService{}
	}

	return New(deps)
}
