// Package server exposes Peen's client-facing Serbewr HTTP API.
package server

import (
	"context"
	"errors"
	"net/http"
	"sync"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/psyb0t/aichteeteapee"
	"github.com/psyb0t/aichteeteapee/serbewr"
	"github.com/psyb0t/aichteeteapee/serbewr/dabluvee-es/wshub"
	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/peen/internal/pkg/agent"
	"github.com/psyb0t/peen/internal/pkg/config"
	"github.com/psyb0t/peen/internal/pkg/control"
	"github.com/psyb0t/peen/internal/pkg/harness"
	api "github.com/psyb0t/peen/internal/pkg/http/api"
	"github.com/psyb0t/peen/internal/pkg/metrics"
	"github.com/psyb0t/peen/internal/pkg/session"
)

// Dependencies are the transport-neutral operations required by the API.
type Dependencies struct {
	Cron                 control.CronReader
	MCPServer            *mcp.Server
	MCPPolicy            config.MCPServerPolicy
	OpenAIHandler        http.Handler
	MaxFileAPIBytes      int64
	WorkspaceFiles       control.WorkspaceFileService
	MaxOutputSchemaBytes int
	Runtime              agent.API

	// Sessions opens and lists workspace sessions. It is the control surface's
	// registry rather than the runtime, because opening a workspace is a
	// control operation bounded by deployment policy, not part of running a
	// turn.
	Sessions SessionRegistry

	// Turns dispatches an accepted client message to the session's worker. The
	// control plane routes work; it does not run the model loop.
	Turns TurnRouter

	APIToken       string
	ListenAddress  string
	Metrics        *metrics.Metrics
	ServiceContext func() context.Context

	// WebSocketReadLimit bounds one client frame. Zero keeps the hub's
	// default, which has no room for images.
	WebSocketReadLimit int64
}

// TurnRouter sends one accepted client message to its session's worker.
//
// It is an interface so the HTTP layer depends on dispatching a turn rather
// than on how a worker is found or launched.
type TurnRouter interface {
	// ReserveSessionMessage takes a message's place in its session's
	// admission line without waiting. The WebSocket runs each message on its
	// own goroutine, so it reserves while it still holds the receive order;
	// otherwise two messages sent back to back could reach the worker in
	// either order.
	ReserveSessionMessage(sessionID uuid.UUID) *session.AdmissionTicket

	// RunReservedSessionMessage runs the message once its reservation is
	// admitted and always releases the reservation.
	RunReservedSessionMessage(
		ctx context.Context,
		reservation *session.AdmissionTicket,
		request agent.MessageRequest,
		requestID uuid.UUID,
	) (*agent.MessageRunResult, error)

	// CancelSessionTurn reaches the worker process running the turn. The
	// controller records the request durably but cannot interrupt a model loop
	// that runs in another process, so cancellation has to travel the same
	// route the turn did.
	CancelSessionTurn(
		ctx context.Context,
		sessionID uuid.UUID,
	) (bool, error)

	// CancelSessionAgentRun reaches the worker running one child agent, for
	// the same reason CancelSessionTurn does.
	CancelSessionAgentRun(
		ctx context.Context,
		sessionID uuid.UUID,
		agentRunID uuid.UUID,
	) (bool, error)

	// SignalSessionJob reaches the worker whose process group holds the job. A
	// nil response means no live worker holds it, which the caller records
	// against the durable row instead.
	SignalSessionJob(
		ctx context.Context,
		sessionID uuid.UUID,
		jobID uuid.UUID,
		signal string,
	) (*api.JobSignalResponse, error)
}

// SessionRegistry is the control-surface operation set the session endpoints
// need. It is an interface so the HTTP layer depends on the operations rather
// than the registry's construction.
type SessionRegistry interface {
	OpenWorkspaceSession(
		ctx context.Context,
		workspace string,
		agentSpace string,
	) (api.OpenedSession, error)
	OpenSystemSession(ctx context.Context) (api.OpenedSession, error)
	ListSessions(
		ctx context.Context,
		params api.ListSessionsParams,
	) (api.SessionPage, error)
	WorkspaceRoots() api.WorkspaceRootList
	AgentSpaces() api.AgentSpaceList
	ListWorkerGenerations(
		ctx context.Context,
		sessionID uuid.UUID,
		params api.ListSessionWorkersParams,
	) (api.WorkerGenerationPage, error)
	ReconfigureSession(
		ctx context.Context,
		sessionID uuid.UUID,
		request api.ReconfigureSessionRequest,
	) (api.SessionAgentSpaceDecision, error)
	ListAgentSpaceDecisions(
		ctx context.Context,
		sessionID uuid.UUID,
		params api.ListSessionAgentSpaceDecisionsParams,
	) (api.SessionAgentSpaceDecisionPage, error)
	SessionHarnessReader
}

// SessionHarnessReader is the part of the registry that reads what a
// session's harness loads: its learned files and its MCP servers.
type SessionHarnessReader interface {
	MCPStatus(
		ctx context.Context,
		sessionID uuid.UUID,
	) (api.MCPStatusReport, error)
	ListLearnedFiles(
		ctx context.Context,
		sessionID uuid.UUID,
	) (api.LearnedFileList, error)
	ReadLearnedFile(
		ctx context.Context,
		sessionID uuid.UUID,
		reference harness.LearnedFileReference,
	) (api.LearnedFileContent, error)
	DeleteLearnedFile(
		ctx context.Context,
		sessionID uuid.UUID,
		reference harness.LearnedFileReference,
	) error
}

// Server owns Peen's Serbewr listener and its generated OpenAPI handler.
type Server struct {
	deps                    Dependencies
	router                  *serbewr.Router
	httpServer              *serbewr.Server
	mcpHTTPHandler          http.Handler
	inProcessHandler        http.Handler
	webSocketHub            wshub.Hub
	webSocketUpgradeHandler http.Handler
	webSocketFilterMutex    sync.Mutex
	webSocketFilters        map[uuid.UUID]webSocketSessionFilterEntry
	pendingMessages         pendingMessages
}

var _ api.StrictServerInterface = (*Server)(nil)

// New constructs a fully-wired HTTP server without opening a listener.
func New(deps Dependencies) (*Server, error) {
	if err := prepareDependencies(&deps); err != nil {
		return nil, err
	}

	instance := &Server{deps: deps}
	if err := instance.configureMCPHandler(); err != nil {
		return nil, err
	}

	instance.configureWebSocketHub()

	if err := deps.Metrics.WatchWebSocketClients(func() int {
		return len(instance.webSocketHub.GetAllClients())
	}); err != nil {
		instance.webSocketHub.Close()

		return nil, ctxerrors.Wrap(err, "watch WebSocket clients")
	}

	if err := instance.configureHandlers(); err != nil {
		instance.webSocketHub.Close()

		return nil, err
	}

	if err := instance.configureHTTPServer(); err != nil {
		instance.webSocketHub.Close()

		return nil, err
	}

	return instance, nil
}

func prepareDependencies(deps *Dependencies) error {
	if deps.Runtime == nil {
		return ctxerrors.Wrap(ErrMissingDependency, "agent runtime")
	}

	if deps.Sessions == nil {
		return ctxerrors.Wrap(ErrMissingDependency, "session registry")
	}

	// Handlers and the WebSocket read loop call both without a nil check.
	if deps.Turns == nil {
		return ctxerrors.Wrap(ErrMissingDependency, "turn router")
	}

	if deps.WorkspaceFiles == nil {
		return ctxerrors.Wrap(ErrMissingDependency, "workspace file service")
	}

	if deps.ListenAddress == "" {
		deps.ListenAddress = aichteeteapee.DefaultHTTPServerListenAddress
	}

	if deps.Metrics == nil {
		deps.Metrics = metrics.New()
	}

	if deps.ServiceContext == nil {
		deps.ServiceContext = context.Background
	}

	return nil
}

func (s *Server) configureHandlers() error {
	validator, err := specValidator()
	if err != nil {
		return ctxerrors.Wrap(err, "create OpenAPI specification validator")
	}

	apiHandler := s.newAPIHandler()

	spaHandler, err := newSPAHandler()
	if err != nil {
		return ctxerrors.Wrap(err, "create static control-surface handler")
	}

	s.router = newRouter(s, apiHandler, validator, spaHandler)
	s.inProcessHandler = newInProcessHandler(
		s,
		apiHandler,
		validator,
		spaHandler,
	)

	return nil
}

func (s *Server) configureHTTPServer() error {
	httpServer, err := serbewr.NewWithConfig(
		serbewr.Config{
			ListenAddress:       s.deps.ListenAddress,
			ReadTimeout:         aichteeteapee.DefaultHTTPServerReadTimeout,
			ReadHeaderTimeout:   defaultReadHeaderTimeout,
			WriteTimeout:        aichteeteapee.DefaultHTTPServerWriteTimeout,
			IdleTimeout:         aichteeteapee.DefaultHTTPServerIdleTimeout,
			MaxHeaderBytes:      aichteeteapee.DefaultHTTPServerMaxHeaderBytes,
			ShutdownTimeout:     aichteeteapee.DefaultHTTPServerShutdownTimeout,
			ServiceName:         serviceName,
			FileUploadMaxMemory: aichteeteapee.DefaultFileUploadMaxMemory,
		},
	)
	if err != nil {
		return ctxerrors.Wrap(err, "create Serbewr HTTP server")
	}

	s.httpServer = httpServer

	return nil
}

func (s *Server) configureWebSocketHub() {
	s.webSocketHub = wshub.NewHub(webSocketHubName)
	s.webSocketFilters = make(map[uuid.UUID]webSocketSessionFilterEntry)
	s.webSocketHub.RegisterEventHandler(
		webSocketMessageSendEventType,
		s.handleWebSocketMessage,
	)

	clientOptions := []wshub.ClientOption{
		wshub.WithInvalidEventHandler(s.handleInvalidWebSocketFrame),
	}
	if s.deps.WebSocketReadLimit > 0 {
		clientOptions = append(clientOptions,
			wshub.WithReadLimit(s.deps.WebSocketReadLimit))
	}

	s.webSocketUpgradeHandler = wshub.UpgradeHandler(
		s.webSocketHub,
		wshub.WithUpgradeHandlerSubprotocols(webSocketSubprotocol),
		wshub.WithUpgradeHandlerClientOptions(clientOptions...),
	)
}

func (s *Server) newAPIHandler() http.Handler {
	strictHandler := api.NewStrictHandlerWithOptions(
		s,
		nil,
		api.StrictHTTPServerOptions{
			RequestErrorHandlerFunc:  s.handleRequestError,
			ResponseErrorHandlerFunc: s.handleResponseError,
		},
	)

	return api.HandlerWithOptions(
		strictHandler,
		api.StdHTTPServerOptions{
			BaseURL:          apiBaseURL,
			ErrorHandlerFunc: s.handleRequestError,
		},
	)
}

//nolint:lll // The upstream constant name is part of the direct Serbewr configuration.
const defaultReadHeaderTimeout = aichteeteapee.DefaultHTTPServerReadHeaderTimeout

// Serve listens until the service context is cancelled or the listener fails.
func (s *Server) Serve(ctx context.Context) error {
	defer s.webSocketHub.Close()

	if err := s.httpServer.Start(ctx, s.router); err != nil {
		if errors.Is(err, context.Canceled) && ctx.Err() != nil {
			return nil
		}

		return ctxerrors.Wrap(err, "serve HTTP requests")
	}

	return nil
}

// Stop shuts down Serbewr. It is safe to call after Serve has already
// stopped because Serbewr's shutdown is idempotent.
func (s *Server) Stop(ctx context.Context) error {
	s.webSocketHub.Close()

	if err := s.httpServer.Stop(ctx); err != nil {
		return ctxerrors.Wrap(err, "stop HTTP server")
	}

	return nil
}
