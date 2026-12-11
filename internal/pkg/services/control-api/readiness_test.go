package controlapi

import (
	"context"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	readinessTestSlowAfter  = 30 * time.Millisecond
	readinessTestListenAt   = 150 * time.Millisecond
	readinessTestWait       = 10 * time.Second
	readinessTestQuietAfter = 100 * time.Millisecond
)

// A listener that starts accepting after the slow-start warning is still a
// listener that started, so the service becomes ready when it does.
func TestReadinessProbeKeepsProbingPastTheSlowStartWarning(t *testing.T) {
	var attempts atomic.Int32

	listening := time.Now().Add(readinessTestListenAt)

	service := newControlAPI(serviceDependencies{
		readinessSlowAfter: readinessTestSlowAfter,
		dial: func(
			context.Context, string, string,
		) (net.Conn, error) {
			attempts.Add(1)

			if time.Now().Before(listening) {
				return nil, commerr.ErrUnavailable
			}

			client, server := net.Pipe()
			require.NoError(t, server.Close())

			return client, nil
		},
	})

	go service.signalReadyWhenListening(t.Context(), "127.0.0.1:1")

	select {
	case <-service.Ready():
	case <-time.After(readinessTestWait):
		t.Fatal("the service never became ready")
	}

	assert.Greater(t, attempts.Load(), int32(1))
}

// The probe ends with the service and never reports a listener that did not
// answer.
func TestReadinessProbeStopsWhenTheServiceStops(t *testing.T) {
	service := newControlAPI(serviceDependencies{
		readinessSlowAfter: readinessTestSlowAfter,
		dial: func(context.Context, string, string) (net.Conn, error) {
			return nil, commerr.ErrUnavailable
		},
	})

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})

	go func() {
		defer close(done)

		service.signalReadyWhenListening(ctx, "127.0.0.1:1")
	}()

	time.Sleep(readinessTestQuietAfter)
	cancel()

	select {
	case <-done:
	case <-time.After(readinessTestWait):
		t.Fatal("the probe outlived its service")
	}

	select {
	case <-service.Ready():
		t.Fatal("a listener that never answered was reported ready")
	default:
	}
}
