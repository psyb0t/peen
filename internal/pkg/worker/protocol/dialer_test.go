package protocol

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/psyb0t/peen/internal/pkg/worker"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	dialerTestLaunchValue = "dialer-test-credential"
	dialerTestAgentSpace  = "control"
	dialerTestWorkspace   = "/workspace"
	dialerTestConfig      = "/config"
)

type dialerTestHandler struct{}

func (dialerTestHandler) HandleCall(
	context.Context,
	string,
	json.RawMessage,
) (any, error) {
	return nil, nil //nolint:nilnil // The test handler answers nothing.
}

func (dialerTestHandler) HandleCommand(
	context.Context,
	Command,
	json.RawMessage,
) (any, error) {
	return nil, nil //nolint:nilnil // The test handler answers nothing.
}

func dialerTestDocument(
	listener *Listener,
	sessionID uuid.UUID,
) worker.LaunchDocument {
	return worker.LaunchDocument{
		SessionID:       sessionID,
		GenerationID:    uuid.New(),
		Credential:      dialerTestLaunchValue,
		SocketPath:      listener.Path(),
		Workspace:       dialerTestWorkspace,
		ConfigDirectory: dialerTestConfig,
		AgentSpace:      dialerTestAgentSpace,
	}
}

// Dial registers a worker over a real socket, and the controller then shows it
// as live.
func TestDialRegistersWithTheListener(t *testing.T) {
	t.Parallel()

	listener := listenerTestListen(t, listenerTestLongHello)

	connection, err := Dial(
		t.Context(),
		dialerTestDocument(listener, listener.sessionID),
		dialerTestHandler{},
	)
	require.NoError(t, err)
	t.Cleanup(connection.Close)

	_, connected := listener.Connected()
	assert.True(t, connected)
}

// A controller refusal ends the dial with ErrWorkerRejected, which tells the
// worker to exit rather than retry.
func TestDialReportsARefusedRegistration(t *testing.T) {
	t.Parallel()

	listener := listenerTestListen(t, listenerTestLongHello)

	_, err := Dial(
		t.Context(),
		dialerTestDocument(listener, uuid.New()),
		dialerTestHandler{},
	)
	require.ErrorIs(t, err, ErrWorkerRejected)
}

// An invalid launch document never reaches the socket.
func TestDialRefusesAnInvalidLaunchDocument(t *testing.T) {
	t.Parallel()

	_, err := Dial(
		t.Context(),
		worker.LaunchDocument{},
		dialerTestHandler{},
	)
	require.Error(t, err)
}
