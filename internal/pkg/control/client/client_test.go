package client_test

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/psyb0t/ctxerrors/commerr"
	controlclient "github.com/psyb0t/peen/internal/pkg/control/client"
	api "github.com/psyb0t/peen/internal/pkg/http/api"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testToken        = "test-token"
	testWorkspace    = "/srv/work/project"
	testAgentSpace   = "docker:go"
	testReadyTimeout = 2 * time.Second
)

// newTestClient points a client at a stub controller.
func newTestClient(t *testing.T, handler http.Handler) *controlclient.Client {
	t.Helper()

	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	client, err := controlclient.New(controlclient.Options{
		ListenAddress: strings.TrimPrefix(server.URL, "http://"),
		Token:         testToken,
		HTTPClient:    server.Client(),
	})
	require.NoError(t, err)

	return client
}

func TestNewRejectsAMissingAddress(t *testing.T) {
	t.Parallel()

	client, err := controlclient.New(controlclient.Options{})
	require.ErrorIs(t, err, commerr.ErrRequiredFieldNotSet)
	assert.Nil(t, client)
}

// Discovery is what tells a command whether a controller already runs.
func TestReachableReportsWhetherTheControllerAnswers(t *testing.T) {
	t.Parallel()

	t.Run("answering", func(t *testing.T) {
		t.Parallel()

		client := newTestClient(t, http.HandlerFunc(
			func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
			},
		))

		assert.True(t, client.Reachable(t.Context()))
	})

	t.Run("not answering", func(t *testing.T) {
		t.Parallel()

		client, err := controlclient.New(controlclient.Options{
			// Port zero is never listening, so this is a closed endpoint
			// rather than a slow one.
			ListenAddress: "127.0.0.1:0",
			HTTPClient:    &http.Client{Timeout: testReadyTimeout},
		})
		require.NoError(t, err)

		assert.False(t, client.Reachable(t.Context()))
	})
}

// The command sends the bearer token the deployment configured, so a
// token-protected controller accepts it.
func TestOpenSessionSendsTheConfiguredToken(t *testing.T) {
	t.Parallel()

	sessionID := uuid.New()

	var gotAuthorization string

	var gotBody string

	client := newTestClient(t, http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			gotAuthorization = r.Header.Get("Authorization")

			body := make([]byte, r.ContentLength)
			_, _ = r.Body.Read(body)
			gotBody = string(body)

			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(
				`{"created":true,"session":{"id":"` + sessionID.String() +
					`","createdAt":"2026-01-01T00:00:00Z",` +
					`"updatedAt":"2026-01-01T00:00:00Z","messageCount":0,` +
					`"completedTurnCount":0,"activeTurn":false,` +
					`"agent":"default","model":"m","workspace":"` +
					testWorkspace + `"}}`,
			))
		},
	))

	agentSpace := testAgentSpace

	opened, err := client.OpenSession(t.Context(), api.OpenSessionRequest{
		Workspace:  testWorkspace,
		AgentSpace: &agentSpace,
	})
	require.NoError(t, err)

	assert.Equal(t, "Bearer "+testToken, gotAuthorization)
	assert.Contains(t, gotBody, testWorkspace)
	assert.Contains(t, gotBody, testAgentSpace)
	assert.True(t, opened.Created)
	assert.Equal(t, sessionID, opened.Session.Id)
}

// A refusal has to reach the operator as the controller's own stable code, not
// a bare status number.
func TestOpenSessionReportsTheControllerErrorEnvelope(t *testing.T) {
	t.Parallel()

	client := newTestClient(t, http.HandlerFunc(
		func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(
				`{"code":"WORKSPACE_NOT_ALLOWED","message":"outside roots"}`,
			))
		},
	))

	_, err := client.OpenSession(
		t.Context(),
		api.OpenSessionRequest{Workspace: testWorkspace},
	)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "WORKSPACE_NOT_ALLOWED")
	assert.Contains(t, err.Error(), "outside roots")
}

// Stopping a session addresses one session through the session header, and
// reports whether a turn was actually running.
func TestCancelSessionAddressesTheNamedSession(t *testing.T) {
	t.Parallel()

	sessionID := uuid.New()

	var gotSessionID string

	var gotPath string

	client := newTestClient(t, http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			gotSessionID = r.Header.Get("X-Session-ID")
			gotPath = r.URL.Path

			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"cancelRequested":true}`))
		},
	))

	result, err := client.CancelSession(t.Context(), sessionID)
	require.NoError(t, err)

	assert.Equal(t, sessionID.String(), gotSessionID)
	assert.Equal(t, "/api/v1/session/cancel", gotPath)
	assert.True(t, result.CancelRequested)
}

// An idle session has nothing to cancel. That is a reported outcome, not an
// error, so a command can say so plainly.
func TestCancelSessionReportsAnIdleSession(t *testing.T) {
	t.Parallel()

	client := newTestClient(t, http.HandlerFunc(
		func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"cancelRequested":false}`))
		},
	))

	result, err := client.CancelSession(t.Context(), uuid.New())
	require.NoError(t, err)
	assert.False(t, result.CancelRequested)
}

// An unknown session must surface the controller's own code.
func TestCancelSessionReportsAnUnknownSession(t *testing.T) {
	t.Parallel()

	client := newTestClient(t, http.HandlerFunc(
		func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(
				`{"code":"SESSION_NOT_FOUND","message":"session not found"}`,
			))
		},
	))

	_, err := client.CancelSession(t.Context(), uuid.New())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "SESSION_NOT_FOUND")
}

// A reachable controller is used as it is. Starting a second one would be a
// duplicate supervisor.
func TestEnsureRunningDoesNotStartAReachableController(t *testing.T) {
	t.Parallel()

	client := newTestClient(t, http.HandlerFunc(
		func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		},
	))

	started := false

	require.NoError(t, client.EnsureRunning(
		t.Context(),
		controlclient.LaunchOptions{
			StateDirectory: t.TempDir(),
			ReadyTimeout:   testReadyTimeout,
			StartController: func(context.Context, string) error {
				started = true

				return nil
			},
		},
	))

	assert.False(t, started, "a reachable controller must not be started again")
}

// When nothing is listening the client starts one, then waits for it to answer.
func TestEnsureRunningStartsAndWaitsForReadiness(t *testing.T) {
	t.Parallel()

	var mutex sync.Mutex

	listening := false

	client := newTestClient(t, http.HandlerFunc(
		func(w http.ResponseWriter, _ *http.Request) {
			mutex.Lock()
			defer mutex.Unlock()

			if !listening {
				w.WriteHeader(http.StatusServiceUnavailable)

				return
			}

			w.WriteHeader(http.StatusOK)
		},
	))

	startCalls := 0

	require.NoError(t, client.EnsureRunning(
		t.Context(),
		controlclient.LaunchOptions{
			StateDirectory: t.TempDir(),
			ReadyTimeout:   testReadyTimeout,
			StartController: func(context.Context, string) error {
				startCalls++

				mutex.Lock()
				defer mutex.Unlock()

				listening = true

				return nil
			},
		},
	))

	assert.Equal(t, 1, startCalls)
}

// The lock is what keeps two racing clients from starting two controllers. The
// loser re-checks under the lock and finds the winner's controller.
func TestEnsureRunningStartsOneControllerUnderContention(t *testing.T) {
	t.Parallel()

	var mutex sync.Mutex

	listening := false
	startCalls := 0

	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mutex.Lock()
		defer mutex.Unlock()

		if !listening {
			w.WriteHeader(http.StatusServiceUnavailable)

			return
		}

		w.WriteHeader(http.StatusOK)
	})

	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	stateDirectory := t.TempDir()

	start := func(context.Context, string) error {
		mutex.Lock()
		defer mutex.Unlock()

		startCalls++
		listening = true

		return nil
	}

	const racers = 4

	var group sync.WaitGroup

	group.Add(racers)

	for range racers {
		go func() {
			defer group.Done()

			client, err := controlclient.New(controlclient.Options{
				ListenAddress: strings.TrimPrefix(server.URL, "http://"),
				HTTPClient:    server.Client(),
			})
			if err != nil {
				return
			}

			_ = client.EnsureRunning(
				context.Background(),
				controlclient.LaunchOptions{
					StateDirectory:  stateDirectory,
					ReadyTimeout:    testReadyTimeout,
					StartController: start,
				},
			)
		}()
	}

	group.Wait()

	mutex.Lock()
	defer mutex.Unlock()

	assert.Equal(
		t,
		1,
		startCalls,
		"the start lock must let only one client start a controller",
	)
}

func TestEnsureRunningRequiresAStateDirectory(t *testing.T) {
	t.Parallel()

	client, err := controlclient.New(controlclient.Options{
		ListenAddress: "127.0.0.1:0",
		HTTPClient:    &http.Client{Timeout: testReadyTimeout},
	})
	require.NoError(t, err)

	err = client.EnsureRunning(t.Context(), controlclient.LaunchOptions{
		ReadyTimeout: testReadyTimeout,
	})
	require.ErrorIs(t, err, commerr.ErrRequiredFieldNotSet)
}

// An unset readiness timeout is a caller mistake. It is refused before a
// controller is started, not after.
func TestEnsureRunningValidatesTheReadyTimeoutBeforeStarting(t *testing.T) {
	t.Parallel()

	client := newTestClient(t, http.HandlerFunc(
		func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		},
	))

	started := false

	err := client.EnsureRunning(t.Context(), controlclient.LaunchOptions{
		StateDirectory: t.TempDir(),
		StartController: func(context.Context, string) error {
			started = true

			return nil
		},
	})
	require.ErrorIs(t, err, commerr.ErrValidationFailed)
	assert.False(t, started, "no controller may start for an invalid call")
}

// A command waiting on another command's start attempt can be cancelled.
func TestEnsureRunningStopsWaitingForTheStartLockWhenTheContextEnds(
	t *testing.T,
) {
	t.Parallel()

	client := newTestClient(t, http.HandlerFunc(
		func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		},
	))
	stateDirectory := t.TempDir()
	entered := make(chan struct{})
	release := make(chan struct{})
	holderDone := make(chan struct{})

	t.Cleanup(func() {
		close(release)
		<-holderDone
	})

	go func() {
		defer close(holderDone)

		_ = client.EnsureRunning(context.Background(),
			controlclient.LaunchOptions{
				StateDirectory: stateDirectory,
				ReadyTimeout:   testReadyTimeout,
				StartController: func(context.Context, string) error {
					close(entered)
					<-release

					return commerr.ErrCancelled
				},
			})
	}()

	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the first start attempt did not begin")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()

	waiter := make(chan error, 1)

	go func() {
		waiter <- client.EnsureRunning(ctx, controlclient.LaunchOptions{
			StateDirectory: stateDirectory,
			ReadyTimeout:   testReadyTimeout,
			StartController: func(context.Context, string) error {
				t.Error("the waiting command must not start a controller")

				return commerr.ErrCancelled
			},
		})
	}()

	select {
	case err := <-waiter:
		require.ErrorIs(t, err, context.DeadlineExceeded)
	case <-time.After(5 * time.Second):
		t.Fatal("the lock wait ignored the context")
	}
}

func writeControllerScript(t *testing.T, body string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "peen")
	//nolint:gosec // The test runs this file, so it must be executable.
	require.NoError(t, os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o700))

	return path
}

// A controller that refuses to start says why on its stderr. The command that
// started it reports that, not a readiness timeout.
func TestEnsureRunningReportsAControllerThatExitsBeforeItIsReady(
	t *testing.T,
) {
	t.Parallel()

	client := newTestClient(t, http.HandlerFunc(
		func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		},
	))
	executable := writeControllerScript(t,
		"echo 'refusing to start: bad setting' >&2\nexit 3\n")
	started := time.Now()

	err := client.EnsureRunning(t.Context(), controlclient.LaunchOptions{
		StateDirectory: t.TempDir(),
		ReadyTimeout:   20 * time.Second,
		Executable:     executable,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "refusing to start: bad setting")
	assert.NotErrorIs(t, err, context.DeadlineExceeded)
	assert.Less(t, time.Since(started), 10*time.Second)
}

// A controller that is still running but not answering is a timeout, and the
// error names the file its output goes to.
func TestEnsureRunningNamesTheControllerLogOnATimeout(t *testing.T) {
	t.Parallel()

	client := newTestClient(t, http.HandlerFunc(
		func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		},
	))
	executable := writeControllerScript(t, "sleep 3\n")
	stateDirectory := t.TempDir()

	err := client.EnsureRunning(t.Context(), controlclient.LaunchOptions{
		StateDirectory: stateDirectory,
		ReadyTimeout:   300 * time.Millisecond,
		Executable:     executable,
	})
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Contains(t, err.Error(),
		filepath.Join(stateDirectory, "controller.log"))
}

// ListSessions follows the pages to the end, so a command that prints the
// list or counts it sees every session.
func TestListSessionsFollowsEveryPage(t *testing.T) {
	t.Parallel()

	const (
		total    = 5
		pageSize = 2
	)

	var requests atomic.Int32

	client := newTestClient(t, http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)

			offset, err := strconv.Atoi(r.URL.Query().Get("offset"))
			if err != nil {
				offset = 0
			}

			end := min(offset+pageSize, total)
			items := make([]api.Session, 0, pageSize)

			for index := offset; index < end; index++ {
				items = append(items, api.Session{Id: uuid.New()})
			}

			//nolint:gosec // The test pages hold a handful of rows.
			writeJSON(t, w, api.SessionPage{
				Items: items, Limit: pageSize, Offset: int32(offset),
				HasMore: end < total,
			})
		},
	))

	page, err := client.ListSessions(t.Context())
	require.NoError(t, err)
	assert.Len(t, page.Items, total)
	assert.False(t, page.HasMore)
	assert.EqualValues(t, 3, requests.Load())
}

func TestReconfigureSessionSendsTheSessionAndDecision(t *testing.T) {
	t.Parallel()
	sessionID := uuid.New()
	request := api.ReconfigureSessionRequest{
		AgentSpace: testAgentSpace,
		Reason:     "requested by CLI",
	}
	client := newTestClient(t, http.HandlerFunc(func(
		w http.ResponseWriter,
		r *http.Request,
	) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/api/v1/session/reconfigure", r.URL.Path)
		assert.Equal(t, sessionID.String(), r.Header.Get("X-Session-ID"))
		assert.Equal(t, "Bearer "+testToken, r.Header.Get("Authorization"))
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
		got := api.ReconfigureSessionRequest{}
		require.NoError(t, json.NewDecoder(r.Body).Decode(&got))
		assert.Equal(t, request, got)
		writeJSON(t, w, api.SessionAgentSpaceDecision{
			SessionId:    sessionID,
			ToAgentSpace: testAgentSpace,
			Reason:       request.Reason,
		})
	}))
	decision, err := client.ReconfigureSession(t.Context(), sessionID, request)
	require.NoError(t, err)
	assert.Equal(t, sessionID, decision.SessionId)
	assert.Equal(t, testAgentSpace, decision.ToAgentSpace)
	assert.Equal(t, request.Reason, decision.Reason)
}

func TestReconfigureSessionReportsTheControllerStatus(t *testing.T) {
	t.Parallel()
	client := newTestClient(t, http.HandlerFunc(func(
		w http.ResponseWriter,
		_ *http.Request,
	) {
		w.WriteHeader(http.StatusConflict)
		writeJSON(t, w, api.Error{
			Code:    "SESSION_BUSY",
			Message: "a turn is running",
		})
	}))
	_, err := client.ReconfigureSession(
		t.Context(),
		uuid.New(),
		api.ReconfigureSessionRequest{
			AgentSpace: testAgentSpace,
			Reason:     "requested by CLI",
		},
	)
	require.ErrorIs(t, err, commerr.ErrFetchFailed)
	assert.Contains(t, err.Error(), "409 SESSION_BUSY")
}

func TestClientUsesTheDialOptionForREST(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(
		w http.ResponseWriter,
		r *http.Request,
	) {
		assert.Equal(t, "/ready", r.URL.Path)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)
	var calls atomic.Int32
	client, err := controlclient.New(controlclient.Options{
		ListenAddress: "in-process.invalid:80",
		Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
			calls.Add(1)

			return (&net.Dialer{}).DialContext(
				ctx,
				"tcp",
				strings.TrimPrefix(server.URL, "http://"),
			)
		},
	})
	require.NoError(t, err)
	assert.True(t, client.Reachable(t.Context()))
	assert.EqualValues(t, 1, calls.Load())
}
