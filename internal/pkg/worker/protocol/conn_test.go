package protocol

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	connTestTimeout    = 30 * time.Second
	connTestChunkBytes = 64 << 10
)

// connTestFrame returns a call frame whose JSON encoding is exactly size
// bytes, without the newline.
func connTestFrame(t *testing.T, size int) Frame {
	t.Helper()

	frame := Frame{Kind: KindCall, ID: "frame", Method: "a"}

	encoded, err := json.Marshal(frame)
	require.NoError(t, err)

	frame.Method = strings.Repeat("a", size-len(encoded)+1)

	encoded, err = json.Marshal(frame)
	require.NoError(t, err)
	require.Len(t, encoded, size)

	return frame
}

func connTestEncode(t *testing.T, frame Frame) []byte {
	t.Helper()

	encoded, err := json.Marshal(frame)
	require.NoError(t, err)

	return append(encoded, '\n')
}

// connTestPipe returns a Conn reading from one end of an in-memory pipe and
// the other end for the test to write to.
func connTestPipe(t *testing.T) (*Conn, net.Conn) {
	t.Helper()

	local, remote := net.Pipe()
	conn := NewConn(local, nil)

	t.Cleanup(func() {
		conn.Close()
		assert.NoError(t, remote.Close())
	})

	return conn, remote
}

// connTestWriteAsync writes data to the peer in the background and reports
// how many bytes the reader took before the write ended.
func connTestWriteAsync(peer net.Conn, data []byte) <-chan int {
	written := make(chan int, 1)

	go func() {
		total := 0

		for start := 0; start < len(data); start += connTestChunkBytes {
			end := min(start+connTestChunkBytes, len(data))

			count, err := peer.Write(data[start:end])
			total += count

			if err != nil {
				break
			}
		}

		written <- total
	}()

	return written
}

type connTestReceived struct {
	frame Frame
	err   error
}

func connTestReceiveAsync(conn *Conn) <-chan connTestReceived {
	received := make(chan connTestReceived, 1)

	go func() {
		frame, err := conn.Receive()
		received <- connTestReceived{frame: frame, err: err}
	}()

	return received
}

//nolint:ireturn // Generic over what the awaited channel carries.
func connTestAwait[T any](t *testing.T, values <-chan T) T {
	t.Helper()

	select {
	case value := <-values:
		return value
	case <-time.After(connTestTimeout):
		require.FailNow(t, "timed out waiting on the connection")
	}

	var zero T

	return zero
}

func connTestRequireClosed(t *testing.T, conn *Conn) {
	t.Helper()

	select {
	case <-conn.Done():
	default:
		require.FailNow(t, "connection is still open")
	}
}

// A peer that never sends a newline must not make the reader hold more than
// one frame's worth of its bytes, and the connection must end, because the
// stream is no longer at a frame boundary.
func TestReceiveStopsReadingAnUnterminatedOversizeFrame(t *testing.T) {
	t.Parallel()

	conn, peer := connTestPipe(t)
	flood := []byte(strings.Repeat("a", 2*maxFrameBytes))

	written := connTestWriteAsync(peer, flood)
	received := connTestAwait(t, connTestReceiveAsync(conn))

	require.ErrorIs(t, received.err, errFrameTooLarge)
	connTestRequireClosed(t, conn)

	accepted := connTestAwait(t, written)
	assert.LessOrEqual(t, accepted, maxFrameBytes+2*bufio.MaxScanTokenSize)
}

func TestReceiveRefusesATerminatedFrameOneByteOverTheLimit(t *testing.T) {
	t.Parallel()

	conn, peer := connTestPipe(t)
	data := connTestEncode(t, connTestFrame(t, maxFrameBytes+1))

	connTestWriteAsync(peer, data)
	received := connTestAwait(t, connTestReceiveAsync(conn))

	require.ErrorIs(t, received.err, errFrameTooLarge)
	connTestRequireClosed(t, conn)
}

// Send accepts a frame of exactly maxFrameBytes, so Receive must accept the
// same frame. The newline is framing, not part of the limit.
func TestReceiveAcceptsTheLargestFrameSendAllows(t *testing.T) {
	t.Parallel()

	conn, peer := connTestPipe(t)
	sender := NewConn(peer, nil)
	frame := connTestFrame(t, maxFrameBytes)

	sent := make(chan error, 1)

	go func() {
		sent <- sender.Send(frame)
	}()

	received := connTestAwait(t, connTestReceiveAsync(conn))
	require.NoError(t, received.err)
	require.NoError(t, connTestAwait(t, sent))
	assert.Equal(t, frame, received.frame)
}

func TestSendRefusesAFrameOneByteOverTheLimit(t *testing.T) {
	t.Parallel()

	_, peer := connTestPipe(t)
	sender := NewConn(peer, nil)

	err := sender.Send(connTestFrame(t, maxFrameBytes+1))
	require.ErrorIs(t, err, errFrameTooLarge)
}

// A frame longer than the reader's buffer arrives in several pieces. They
// must be joined, and the next frame must not overwrite the first.
func TestReceiveJoinsAFrameLongerThanTheReadBuffer(t *testing.T) {
	t.Parallel()

	conn, peer := connTestPipe(t)
	first := connTestFrame(t, 5*bufio.MaxScanTokenSize+17)
	second := Frame{Kind: KindResult, ID: "second"}

	data := connTestEncode(t, first)
	data = append(data, connTestEncode(t, second)...)
	connTestWriteAsync(peer, data)

	received := connTestAwait(t, connTestReceiveAsync(conn))
	require.NoError(t, received.err)

	next := connTestAwait(t, connTestReceiveAsync(conn))
	require.NoError(t, next.err)

	assert.Equal(t, first, received.frame)
	assert.Equal(t, second, next.frame)
}

// A peer that closes right after its last frame, without a newline, still
// delivers that frame.
func TestReceiveDecodesAnUnterminatedFrameAtTheEndOfTheStream(t *testing.T) {
	t.Parallel()

	conn, peer := connTestPipe(t)
	last := Frame{Kind: KindResult, ID: "last"}
	encoded := connTestEncode(t, last)
	written := connTestWriteAsync(peer, encoded[:len(encoded)-1])

	go func() {
		<-written
		assert.NoError(t, peer.Close())
	}()

	received := connTestAwait(t, connTestReceiveAsync(conn))
	require.NoError(t, received.err)
	assert.Equal(t, last, received.frame)
}

func TestReceiveReportsTheEndOfAnEmptyStream(t *testing.T) {
	t.Parallel()

	conn, peer := connTestPipe(t)
	require.NoError(t, peer.Close())

	received := connTestAwait(t, connTestReceiveAsync(conn))
	require.ErrorIs(t, received.err, io.EOF)
}

func TestReceiveRefusesALineThatIsNotAFrame(t *testing.T) {
	t.Parallel()

	conn, peer := connTestPipe(t)
	connTestWriteAsync(peer, []byte("not json\n"))

	received := connTestAwait(t, connTestReceiveAsync(conn))
	require.Error(t, received.err)
	assert.NotErrorIs(t, received.err, errFrameTooLarge)
}

// The read loop must report an oversize frame as a failure, not as the
// ordinary end of a connection.
func TestServeFailsOnAnOversizeFrame(t *testing.T) {
	t.Parallel()

	conn, peer := connTestPipe(t)
	connTestWriteAsync(peer, []byte(strings.Repeat("a", maxFrameBytes+1)))

	served := make(chan error, 1)

	go func() {
		served <- conn.Serve(context.Background())
	}()

	require.ErrorIs(t, connTestAwait(t, served), errFrameTooLarge)
	connTestRequireClosed(t, conn)
}

type connTestPanicHandler struct{}

func (connTestPanicHandler) HandleCall(
	context.Context,
	string,
	json.RawMessage,
) (any, error) {
	panic("handler failure")
}

func (connTestPanicHandler) HandleCommand(
	context.Context,
	Command,
	json.RawMessage,
) (any, error) {
	panic("handler failure")
}

// A panic in a handler fails that one call and leaves the connection serving.
func TestAHandlerPanicFailsOnlyItsCall(t *testing.T) {
	t.Parallel()

	local, remote := net.Pipe()
	controller := NewConn(local, connTestPanicHandler{})
	worker := NewConn(remote, nil)

	for _, conn := range []*Conn{controller, worker} {
		go func() { _ = conn.Serve(t.Context()) }()

		t.Cleanup(conn.Close)
	}

	_, err := worker.Call(t.Context(), KindCall, "job.get", nil)
	require.Error(t, err)

	select {
	case <-controller.Done():
		require.FailNow(t, "a handler panic closed the connection")
	default:
	}

	_, err = worker.Call(t.Context(), KindCall, "job.get", nil)
	require.Error(t, err)
}

// A call still waiting when the connection closes fails instead of waiting
// for its context.
func TestAPendingCallFailsWhenTheConnectionCloses(t *testing.T) {
	t.Parallel()

	conn, peer := connTestPipe(t)

	go func() {
		_, _ = bufio.NewReader(peer).ReadBytes('\n')

		conn.Close()
	}()

	_, err := conn.Call(t.Context(), KindCall, "job.get", nil)
	require.ErrorIs(t, err, commerr.ErrFetchFailed)
}
