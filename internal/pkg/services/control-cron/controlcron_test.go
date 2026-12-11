package controlcron

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/psyb0t/peen/internal/pkg/control"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const controlCronTestWait = 5 * time.Second

// The controller `peen exec` starts lives for one turn. It must not run
// scheduled jobs: it never even waits for the core's scheduler, and it
// returns cleanly once its context ends.
//
// This test does not call t.Parallel: the in-process endpoint is process-wide.
func TestControlCronStaysIdleInsideTheInProcessController(t *testing.T) {
	listener, err := (&net.ListenConfig{}).Listen(
		t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, listener.Close()) })

	control.SharedInProcessEndpoint().Set(listener)
	t.Cleanup(control.SharedInProcessEndpoint().Clear)

	service := &ControlCron{handoff: control.NewHandoff()}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)

	go func() { done <- service.Run(ctx) }()

	cancel()

	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(controlCronTestWait):
		t.Fatal("the cron service did not stop")
	}
}
