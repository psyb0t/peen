package testinfra

import (
	"context"
	"io"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxerrors/commerr"
)

const (
	// readinessStateCheckInterval is how often a readiness wait asks Docker
	// whether the controller still runs. The readiness poll itself runs much
	// more often, and asking Docker that often would slow every test.
	readinessStateCheckInterval = 500 * time.Millisecond

	// maxContainerLogReadBytes bounds how much of a failed container's log
	// is read, and maxContainerLogTailBytes how much of its end goes into
	// the setup error. A startup refusal is at the end.
	maxContainerLogReadBytes = 8 << 20
	maxContainerLogTailBytes = 16 << 10
)

// containerProbe is what a readiness wait and a failed setup need from a
// container. testcontainers.Container provides both methods.
type containerProbe interface {
	State(ctx context.Context) (*container.State, error)
	Logs(ctx context.Context) (io.ReadCloser, error)
}

// stoppedContainerError returns an error naming the exit code when the
// container is no longer running. It returns nil while the container runs,
// and also when Docker cannot report the state, so the readiness wait keeps
// polling until its own deadline.
func stoppedContainerError(ctx context.Context, probe containerProbe) error {
	state, err := probe.State(ctx)
	if err != nil {
		//nolint:nilerr // An unreadable state is not a stopped container.
		return nil
	}

	if state == nil || state.Running {
		return nil
	}

	return ctxerrors.Wrapf(commerr.ErrInvalidState,
		"app container stopped before it was ready, status %s, exit code %d",
		state.Status, state.ExitCode)
}

// containerLogTail returns the end of the container's log, so a setup error
// shows why the controller refused to start.
func containerLogTail(ctx context.Context, probe containerProbe) string {
	reader, err := probe.Logs(ctx)
	if err != nil {
		return "container logs unavailable: " + err.Error()
	}

	data, readErr := io.ReadAll(io.LimitReader(reader,
		maxContainerLogReadBytes))
	closeErr := reader.Close()

	if len(data) > maxContainerLogTailBytes {
		data = data[len(data)-maxContainerLogTailBytes:]
	}

	tail := string(data)
	if readErr != nil {
		tail += "\ncontainer logs cut short: " + readErr.Error()
	}

	if closeErr != nil {
		tail += "\ncontainer logs not closed: " + closeErr.Error()
	}

	return tail
}
