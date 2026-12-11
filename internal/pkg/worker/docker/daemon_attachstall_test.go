package docker_test

import (
	"context"
	"net"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/psyb0t/peen/internal/pkg/worker/docker"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	attachStallCancelAfter = 100 * time.Millisecond
	attachStallDeadline    = 150 * time.Millisecond
	attachStallBound       = 5 * time.Second
)

// stalledDaemon accepts connections and never answers, as a wedged daemon
// does.
func stalledDaemon(ctx context.Context, t *testing.T) string {
	t.Helper()

	socketPath := filepath.Join(t.TempDir(), "d.sock")
	listenConfig := net.ListenConfig{}

	listener, err := listenConfig.Listen(
		ctx,
		"unix",
		socketPath,
	)
	require.NoError(t, err)

	var (
		mutex sync.Mutex
		held  []net.Conn
	)

	t.Cleanup(func() {
		assert.NoError(t, listener.Close())

		mutex.Lock()
		defer mutex.Unlock()

		for _, conn := range held {
			_ = conn.Close()
		}
	})

	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}

			mutex.Lock()
			held = append(held, conn)
			mutex.Unlock()
		}
	}()

	return socketPath
}

func attachAgainstStalledDaemon(
	ctx context.Context,
	t *testing.T,
) error {
	t.Helper()

	client, err := docker.NewDaemonClient(stalledDaemon(ctx, t))
	require.NoError(t, err)

	result := make(chan error, 1)

	go func() {
		result <- client.AttachStdin(ctx, "container", []byte("document"))
	}()

	select {
	case err := <-result:
		return err
	case <-time.After(attachStallBound):
		require.FailNow(t, "AttachStdin did not return on a stalled daemon")

		return nil
	}
}

// Cancelling the launch context frees a launch stuck on a daemon that
// accepted the attach connection and went silent.
func TestAttachStdinStopsWhenTheContextIsCancelled(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())

	time.AfterFunc(attachStallCancelAfter, cancel)

	require.Error(t, attachAgainstStalledDaemon(ctx, t))
}

// A context deadline bounds the same stall.
func TestAttachStdinStopsAtTheContextDeadline(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), attachStallDeadline)
	defer cancel()

	require.Error(t, attachAgainstStalledDaemon(ctx, t))
}
