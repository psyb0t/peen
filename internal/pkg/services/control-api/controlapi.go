// Package controlapi serves the control surface that control-core opened.
//
// It owns the REST listener, the global WebSocket hub, the metrics listener,
// and the readiness gate. It creates no durable state of its own.
package controlapi

import (
	"context"
	"errors"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxscope"
	"github.com/psyb0t/peen/internal/pkg/control"
	peenhttp "github.com/psyb0t/peen/internal/pkg/http/server"
	"github.com/psyb0t/peen/internal/pkg/metrics"
	"github.com/psyb0t/peen/internal/pkg/openaicompat"
	"github.com/psyb0t/peen/internal/pkg/session"
)

const (
	// ServiceName is the servicepack registration key and log scope.
	ServiceName = control.APIServiceName

	networkTCP       = "tcp"
	serveWorkerCount = 2

	// readinessProbeInterval bounds how often the service checks whether its
	// own listener is accepting connections.
	readinessProbeInterval = 20 * time.Millisecond

	// readinessSlowAfter is how long the probe runs before it logs that the
	// listener is slow. It keeps probing until the service stops.
	readinessSlowAfter = 2 * time.Second

	// readinessDialTimeout bounds one probe connection attempt.
	readinessDialTimeout = time.Second
)

type serviceDependencies struct {
	// readinessSlowAfter replaces readinessSlowAfter in tests.
	readinessSlowAfter time.Duration

	handoff   *control.Handoff
	inProcess *control.InProcessEndpoint
	listen    func(
		ctx context.Context,
		network string,
		address string,
	) (net.Listener, error)
	dial func(
		ctx context.Context,
		network string,
		address string,
	) (net.Conn, error)
}

// ControlAPI serves the control REST API, the global WebSocket feed, and the
// metrics endpoint over the state control-core owns.
type ControlAPI struct {
	dependencies serviceDependencies

	readyOnce sync.Once
	ready     chan struct{}
}

// New builds the service through servicepack's generated registration.
func New() (*ControlAPI, error) {
	return newControlAPI(serviceDependencies{}), nil
}

func newControlAPI(dependencies serviceDependencies) *ControlAPI {
	if dependencies.handoff == nil {
		dependencies.handoff = control.SharedHandoff()
	}

	if dependencies.inProcess == nil {
		dependencies.inProcess = control.SharedInProcessEndpoint()
	}

	if dependencies.listen == nil {
		dependencies.listen = (&net.ListenConfig{}).Listen
	}

	if dependencies.dial == nil {
		dependencies.dial = (&net.Dialer{}).DialContext
	}

	return &ControlAPI{
		dependencies: dependencies,
		ready:        make(chan struct{}),
	}
}

func (s *ControlAPI) Name() string {
	return ServiceName
}

// Dependencies orders this service after control-core, so the durable store
// and runtime exist before the API accepts a request.
func (s *ControlAPI) Dependencies() []string {
	return []string{control.CoreServiceName}
}

// Ready closes once the configured endpoint is accepting connections. A client
// that auto-starts the controller can then treat readiness as "the API answers"
// rather than "a goroutine was scheduled".
func (s *ControlAPI) Ready() <-chan struct{} {
	return s.ready
}

// Run serves the control API until the context ends.
func (s *ControlAPI) Run(ctx context.Context) error {
	ctx = ctxscope.Set(ctx, ctxscope.Attr("service", ServiceName))
	logger := ctxscope.GetLogger(ctx)

	// Holding the Core until serving has ended keeps control-core from closing
	// SQLite while requests still drain after the context is cancelled.
	core, release, err := s.dependencies.handoff.Acquire(ctx)
	defer release()

	if err != nil {
		return ctxerrors.Wrap(err, "await the control core")
	}

	server, err := newControlServer(ctx, core)
	if err != nil {
		return ctxerrors.Wrap(err, "create control API server")
	}

	// Registering the sink here is what connects a committed feed row to the
	// live feed. Until it happens the pump still reads; it simply has nowhere
	// to deliver yet.
	core.Feed.SetSink(func(
		ctx context.Context,
		sessionID uuid.UUID,
		items []session.FeedItem,
	) {
		server.BroadcastFeedItems(ctx, sessionID, items)
	})

	if listener := s.dependencies.inProcess.Listener(); listener != nil {
		return s.serveInProcess(ctx, server, listener)
	}

	metricsServer, err := metrics.NewServer(core.Metrics)
	if err != nil {
		return ctxerrors.Wrap(err, "create metrics server")
	}

	metricsListener, err := s.dependencies.listen(
		ctx,
		networkTCP,
		core.Config.MetricsListenAddress,
	)
	if err != nil {
		return ctxerrors.Wrap(err, "open metrics listener")
	}

	logger.Info(
		"control API initialized",
		"listen_address", core.Config.HTTPListenAddress,
		"metrics_listen_address", core.Config.MetricsListenAddress,
		"api_token_configured", core.Config.APIToken != "",
	)

	go s.signalReadyWhenListening(ctx, core.Config.HTTPListenAddress)

	return serveBoth(ctx, server, metricsServer, metricsListener)
}

func newControlServer(
	ctx context.Context,
	core *control.Core,
) (*peenhttp.Server, error) {
	openAI, err := openAIHandler(core)
	if err != nil {
		return nil, err
	}

	protocol, err := mcpServer(core)
	if err != nil {
		return nil, err
	}

	policy, err := core.Config.MCPServerPolicy()
	if err != nil {
		return nil, ctxerrors.Wrap(err, "build MCP HTTP policy")
	}

	server, err := peenhttp.New(peenhttp.Dependencies{
		Cron:                 core.Cron,
		MCPServer:            protocol,
		MCPPolicy:            policy,
		OpenAIHandler:        openAI,
		MaxOutputSchemaBytes: core.Config.MaxOutputSchemaBytes,
		MaxFileAPIBytes:      core.Config.MaxFileAPIBytes,
		WorkspaceFiles:       core.Sessions,
		Runtime:              core.Runtime,
		Sessions:             core.Sessions,
		Turns:                core.Turns,
		APIToken:             core.Config.APIToken,
		ListenAddress:        core.Config.HTTPListenAddress,
		// A message.send may carry images, so the hub reads frames as large
		// as the deployment's message, prompt, and image bounds allow.
		WebSocketReadLimit: core.Config.WebSocketReadLimit(),
		Metrics:            core.Metrics,
		ServiceContext:     func() context.Context { return ctx },
	})
	if err != nil {
		return nil, ctxerrors.Wrap(err, "build control HTTP dependencies")
	}

	return server, nil
}

func openAIHandler(core *control.Core) (http.Handler, error) {
	if !core.Config.OpenAIAPI {
		return nil, nil //nolint:nilnil // Nil disables the optional protocol.
	}

	conversation, err := control.NewConversation(core.Sessions,
		core.Turns, core.Feed)
	if err != nil {
		return nil, ctxerrors.Wrap(err, "create OpenAI conversation runner")
	}

	handler, err := openaicompat.New(openaicompat.Dependencies{
		Runner: conversation, Models: core.Runtime,
		DefaultModel:         core.Config.DefaultModel,
		DefaultWorkspace:     core.Config.OpenAIWorkspace,
		MaxRequestBytes:      core.Config.WebSocketReadLimit(),
		MaxImages:            core.Config.MaxImagesPerMessage,
		MaxImageBytes:        core.Config.MaxImageBytes,
		MaxOutputSchemaBytes: core.Config.MaxOutputSchemaBytes,
	})
	if err != nil {
		return nil, ctxerrors.Wrap(err, "create OpenAI protocol handler")
	}

	return handler, nil
}

// signalReadyWhenListening closes the ready channel once the API endpoint
// answers a connection, which is what a dependent service and an auto-starting
// client actually need to know.
func (s *ControlAPI) signalReadyWhenListening(
	ctx context.Context,
	listenAddress string,
) {
	address := control.DialableAddress(listenAddress)

	slowAfter := s.dependencies.readinessSlowAfter
	if slowAfter <= 0 {
		slowAfter = readinessSlowAfter
	}

	slow := time.NewTimer(slowAfter)
	defer slow.Stop()

	ticker := time.NewTicker(readinessProbeInterval)
	defer ticker.Stop()

	for {
		dialCtx, cancel := context.WithTimeout(ctx, readinessDialTimeout)
		connection, err := s.dependencies.dial(dialCtx, networkTCP, address)

		cancel()

		if err == nil {
			if closeErr := connection.Close(); closeErr != nil {
				ctxscope.GetLogger(ctx).Warn(
					"closing the readiness probe connection failed",
					"err", closeErr,
				)
			}

			s.readyOnce.Do(func() { close(s.ready) })

			return
		}

		select {
		case <-ticker.C:
		case <-slow.C:
			// The probe keeps going: a slow start is not a failed one, and
			// readiness is what the service manager waits for.
			ctxscope.GetLogger(ctx).Warn(
				"control API listener is slow to accept connections",
				"reason", "listener_not_accepting",
				"listen_address", listenAddress,
				"err", err,
			)
		case <-ctx.Done():
			return
		}
	}
}

// serveInProcess serves the API on an in-process listener and opens no network
// listener at all, metrics included. The listener accepts as soon as it
// exists, so the service is ready before serving starts.
func (s *ControlAPI) serveInProcess(
	ctx context.Context,
	server *peenhttp.Server,
	listener net.Listener,
) error {
	ctxscope.GetLogger(ctx).Info(
		"control API initialized",
		"listen_address", listener.Addr().String(),
		"metrics_enabled", false,
	)

	s.readyOnce.Do(func() { close(s.ready) })

	if err := server.ServeListener(ctx, listener); err != nil {
		return ctxerrors.Wrap(err, "serve the control API in process")
	}

	return nil
}

func serveBoth(
	ctx context.Context,
	apiServer *peenhttp.Server,
	metricsServer *metrics.Server,
	metricsListener net.Listener,
) error {
	serveCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	serveErrors := make(chan error, serveWorkerCount)
	go func() {
		serveErrors <- apiServer.Serve(serveCtx)
	}()
	go func() {
		serveErrors <- metricsServer.ServeListener(serveCtx, metricsListener)
	}()

	firstErr := <-serveErrors

	cancel()

	secondErr := <-serveErrors

	return errors.Join(firstErr, secondErr)
}

func (s *ControlAPI) Stop(ctx context.Context) error {
	serviceCtx := ctxscope.Set(ctx, ctxscope.Attr("service", ServiceName))

	ctxscope.GetLogger(serviceCtx).Info("stopping control API")

	return nil
}
