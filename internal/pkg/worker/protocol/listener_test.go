package protocol

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	listenerTestShortHello = 300 * time.Millisecond
	listenerTestLongHello  = time.Minute
	listenerTestOpenProbe  = 100 * time.Millisecond
	listenerTestCloseWait  = 10 * time.Second
	listenerTestPoll       = 10 * time.Millisecond
	listenerTestSocketName = "w.sock"
)

// listenerTestRegistrar accepts every hello for its listener's session.
type listenerTestRegistrar struct{}

func (listenerTestRegistrar) AcceptWorker(
	_ context.Context,
	hello Hello,
) (HelloAck, error) {
	return HelloAck{SessionID: hello.SessionID}, nil
}

func (listenerTestRegistrar) WorkerConnected(uuid.UUID, uuid.UUID) {}

// listenerTestListen serves one session's socket with the given hello
// deadline. The socket lives in a short temporary directory because a Unix
// socket path is limited to about a hundred bytes.
func listenerTestListen(t *testing.T, helloTimeout time.Duration) *Listener {
	t.Helper()

	return listenerTestListenWith(
		t, listenerTestRegistrar{}, helloTimeout, nil,
	)
}

// listenerTestListenWith serves with the given registrar. prepare may set a
// test seam on the listener before it serves.
func listenerTestListenWith(
	t *testing.T,
	registrar Registrar,
	helloTimeout time.Duration,
	prepare func(*Listener),
) *Listener {
	t.Helper()

	directory, err := os.MkdirTemp("", "pl")
	require.NoError(t, err)

	t.Cleanup(func() { assert.NoError(t, os.RemoveAll(directory)) })

	listener, err := Listen(
		t.Context(),
		filepath.Join(directory, "s", listenerTestSocketName),
		uuid.New(),
		registrar,
		nil,
	)
	require.NoError(t, err)

	listener.helloTimeout = helloTimeout

	if prepare != nil {
		prepare(listener)
	}

	served := make(chan error, 1)

	go func() {
		served <- listener.Serve(t.Context())
	}()

	t.Cleanup(func() {
		listener.Close()
		assert.NoError(t, <-served)
	})

	return listener
}

func listenerTestDial(t *testing.T, listener *Listener) net.Conn {
	t.Helper()

	dialer := net.Dialer{}

	socket, err := dialer.DialContext(t.Context(), "unix", listener.Path())
	require.NoError(t, err)

	t.Cleanup(func() {
		if err := socket.Close(); err != nil && !isClosed(err) {
			assert.NoError(t, err)
		}
	})

	return socket
}

// listenerTestRequireClosed waits for the controller to close the socket.
func listenerTestRequireClosed(t *testing.T, socket net.Conn) {
	t.Helper()

	require.NoError(t, socket.SetReadDeadline(
		time.Now().Add(listenerTestCloseWait)))

	_, err := io.ReadAll(socket)
	require.NoError(t, err, "the controller closes the socket cleanly")
}

// listenerTestRequireOpen checks the controller has not closed the socket.
func listenerTestRequireOpen(t *testing.T, socket net.Conn) {
	t.Helper()

	require.NoError(t, socket.SetReadDeadline(
		time.Now().Add(listenerTestOpenProbe)))

	_, err := socket.Read(make([]byte, 1))
	require.ErrorIs(t, err, os.ErrDeadlineExceeded)
	require.NoError(t, socket.SetReadDeadline(time.Time{}))
}

func listenerTestRegister(
	t *testing.T,
	listener *Listener,
	socket net.Conn,
) {
	t.Helper()

	payload, err := json.Marshal(Hello{SessionID: listener.sessionID})
	require.NoError(t, err)

	encoded, err := json.Marshal(Frame{Kind: KindHello, Payload: payload})
	require.NoError(t, err)

	_, err = socket.Write(append(encoded, '\n'))
	require.NoError(t, err)

	line, err := bufio.NewReader(socket).ReadBytes('\n')
	require.NoError(t, err)

	ack := Frame{}
	require.NoError(t, json.Unmarshal(line, &ack))
	require.Equal(t, KindHelloAck, ack.Kind)
	require.Nil(t, ack.Error)
}

// A connection that never says hello must not hold a goroutine and a file
// descriptor for as long as the listener lives.
func TestListenerClosesAConnectionThatNeverSaysHello(t *testing.T) {
	t.Parallel()

	listener := listenerTestListen(t, listenerTestShortHello)
	socket := listenerTestDial(t, listener)

	listenerTestRequireClosed(t, socket)
}

// Only a few connections may wait for their hello at once. The next one is
// closed at once instead of waiting for a slot.
func TestListenerRefusesConnectionsBeyondThePendingLimit(t *testing.T) {
	t.Parallel()

	listener := listenerTestListen(t, listenerTestLongHello)
	waiting := make([]net.Conn, 0, maxPendingRegistrations)

	for range maxPendingRegistrations {
		waiting = append(waiting, listenerTestDial(t, listener))
	}

	extra := listenerTestDial(t, listener)
	listenerTestRequireClosed(t, extra)

	for _, socket := range waiting {
		listenerTestRequireOpen(t, socket)
	}
}

// A connection that timed out gives its slot back, so the worker the
// controller launched can still register after an intruder gave up.
func TestListenerFreesAPendingSlotWhenAHelloTimesOut(t *testing.T) {
	t.Parallel()

	listener := listenerTestListen(t, listenerTestShortHello)

	for range maxPendingRegistrations {
		listenerTestRequireClosed(t, listenerTestDial(t, listener))
	}

	socket := listenerTestDial(t, listener)
	listenerTestRegister(t, listener, socket)

	_, connected := listener.Connected()
	assert.True(t, connected)
}

// The hello deadline covers only the hello. A registered worker that is idle
// for longer must stay connected.
func TestListenerKeepsARegisteredWorkerPastTheHelloDeadline(t *testing.T) {
	t.Parallel()

	listener := listenerTestListen(t, listenerTestShortHello)
	socket := listenerTestDial(t, listener)

	listenerTestRegister(t, listener, socket)

	assert.Never(t, func() bool {
		_, connected := listener.Connected()

		return !connected
	}, 3*listenerTestShortHello, listenerTestPoll)
}

// listenerSignalRegistrar tells a test each time a hello reached the
// registrar, which happens just before the listener installs the worker.
type listenerSignalRegistrar struct {
	listenerTestRegistrar

	accepted chan struct{}
}

func (r listenerSignalRegistrar) AcceptWorker(
	ctx context.Context,
	hello Hello,
) (HelloAck, error) {
	r.accepted <- struct{}{}

	return r.listenerTestRegistrar.AcceptWorker(ctx, hello)
}

// listenerTestSendHello writes a hello and does not read the answer.
func listenerTestSendHello(
	t *testing.T,
	listener *Listener,
	socket net.Conn,
) {
	t.Helper()

	payload, err := json.Marshal(Hello{SessionID: listener.sessionID})
	require.NoError(t, err)

	encoded, err := json.Marshal(Frame{Kind: KindHello, Payload: payload})
	require.NoError(t, err)

	_, err = socket.Write(append(encoded, '\n'))
	require.NoError(t, err)
}

// A worker that goes away before its hello ack is written must not leave a
// dead worker installed: the session's next worker has to register.
func TestListenerForgetsAWorkerWhoseAckFailed(t *testing.T) {
	t.Parallel()

	registrar := listenerSignalRegistrar{accepted: make(chan struct{}, 4)}
	listener := listenerTestListenWith(
		t, registrar, listenerTestLongHello, nil,
	)

	gone := listenerTestDial(t, listener)
	listenerTestSendHello(t, listener, gone)
	require.NoError(t, gone.Close())

	select {
	case <-registrar.accepted:
	case <-time.After(listenerTestCloseWait):
		require.FailNow(t, "the hello never reached the registrar")
	}

	require.Eventually(t, func() bool {
		return len(listener.pending) == 0
	}, listenerTestCloseWait, listenerTestPoll)

	_, connected := listener.Connected()
	assert.False(t, connected, "a worker that never got its ack is not live")

	replacement := listenerTestDial(t, listener)
	listenerTestRegister(t, listener, replacement)

	_, connected = listener.Connected()
	assert.True(t, connected)
}

// Until its ack is written, a worker cannot be reached through Connected, so
// no command arrives while the worker still waits for its registration
// answer.
func TestListenerShowsAWorkerOnlyAfterItsAck(t *testing.T) {
	t.Parallel()

	type lookup struct{ found bool }

	lookups := make(chan lookup, 1)

	listener := listenerTestListenWith(
		t, listenerTestRegistrar{}, listenerTestLongHello,
		func(listener *Listener) {
			listener.beforeAck = func() {
				go func() {
					_, found := listener.Connected()
					lookups <- lookup{found: found}
				}()

				// Give an unguarded Connected the time to answer.
				time.Sleep(listenerTestOpenProbe)

				select {
				case early := <-lookups:
					assert.False(t, early.found,
						"the worker was visible before its ack was written")
				default:
				}
			}
		},
	)

	listenerTestRegister(t, listener, listenerTestDial(t, listener))

	select {
	case later := <-lookups:
		assert.True(t, later.found, "the worker is visible once acked")
	case <-time.After(listenerTestCloseWait):
		require.FailNow(t, "Connected never answered")
	}
}

// A second hello for a session that already has a worker is refused, and the
// first worker stays.
func TestListenerRefusesASecondWorkerWhileOneIsLive(t *testing.T) {
	t.Parallel()

	listener := listenerTestListen(t, listenerTestLongHello)

	first := listenerTestDial(t, listener)
	listenerTestRegister(t, listener, first)

	second := listenerTestDial(t, listener)
	listenerTestSendHello(t, listener, second)

	line, err := bufio.NewReader(second).ReadBytes('\n')
	require.NoError(t, err)

	ack := Frame{}
	require.NoError(t, json.Unmarshal(line, &ack))
	require.NotNil(t, ack.Error)

	_, connected := listener.Connected()
	assert.True(t, connected)
}

// listenerTestReadAck reads the one frame the controller answers a hello
// with.
func listenerTestReadAck(t *testing.T, socket net.Conn) Frame {
	t.Helper()

	require.NoError(t, socket.SetReadDeadline(
		time.Now().Add(listenerTestCloseWait)))

	line, err := bufio.NewReader(socket).ReadBytes('\n')
	require.NoError(t, err)

	ack := Frame{}
	require.NoError(t, json.Unmarshal(line, &ack))

	return ack
}

// The first frame must be a hello. Anything else is answered with a refusal
// and the session stays without a worker.
func TestListenerRefusesAFirstFrameThatIsNotAHello(t *testing.T) {
	t.Parallel()

	listener := listenerTestListen(t, listenerTestLongHello)
	socket := listenerTestDial(t, listener)

	encoded, err := json.Marshal(Frame{
		Kind: KindCall, ID: uuid.NewString(), Method: "job.get",
	})
	require.NoError(t, err)

	_, err = socket.Write(append(encoded, '\n'))
	require.NoError(t, err)

	ack := listenerTestReadAck(t, socket)
	assert.Equal(t, KindHelloAck, ack.Kind)
	assert.NotNil(t, ack.Error)

	_, connected := listener.Connected()
	assert.False(t, connected)
}

// A hello naming another session is refused, because the socket binds one
// session.
func TestListenerRefusesAHelloForAnotherSession(t *testing.T) {
	t.Parallel()

	listener := listenerTestListen(t, listenerTestLongHello)
	socket := listenerTestDial(t, listener)

	payload, err := json.Marshal(Hello{SessionID: uuid.New()})
	require.NoError(t, err)

	encoded, err := json.Marshal(Frame{Kind: KindHello, Payload: payload})
	require.NoError(t, err)

	_, err = socket.Write(append(encoded, '\n'))
	require.NoError(t, err)

	ack := listenerTestReadAck(t, socket)
	require.NotNil(t, ack.Error)

	_, connected := listener.Connected()
	assert.False(t, connected)
}

// The socket and its directory are private to the controller's account.
func TestListenerSocketModesArePrivate(t *testing.T) {
	t.Parallel()

	listener := listenerTestListen(t, listenerTestLongHello)

	info, err := os.Stat(listener.Path())
	require.NoError(t, err)
	assert.Equal(t, socketMode, info.Mode().Perm())

	directory, err := os.Stat(filepath.Dir(listener.Path()))
	require.NoError(t, err)
	assert.Equal(t, socketDirectoryMode, directory.Mode().Perm())
}
