package testinfra

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/container"
	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeProbe struct {
	state    *container.State
	stateErr error
	logs     string
	logsErr  error
}

func (p fakeProbe) State(context.Context) (*container.State, error) {
	return p.state, p.stateErr
}

func (p fakeProbe) Logs(context.Context) (io.ReadCloser, error) {
	if p.logsErr != nil {
		return nil, p.logsErr
	}

	return io.NopCloser(strings.NewReader(p.logs)), nil
}

func TestStoppedContainerErrorReportsOnlyAStoppedContainer(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name    string
		probe   fakeProbe
		stopped bool
	}{
		{
			name:  "running",
			probe: fakeProbe{state: &container.State{Running: true}},
		},
		{
			name: "state unavailable",
			probe: fakeProbe{stateErr: ctxerrors.Wrap(commerr.ErrFetchFailed,
				"inspect")},
		},
		{name: "no state", probe: fakeProbe{}},
		{
			name: "exited",
			probe: fakeProbe{state: &container.State{
				Status: container.StateExited, ExitCode: 3,
			}},
			stopped: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := stoppedContainerError(t.Context(), tc.probe)
			if !tc.stopped {
				assert.NoError(t, err)

				return
			}

			require.ErrorIs(t, err, commerr.ErrInvalidState)
			assert.Contains(t, err.Error(), "exit code 3")
			assert.Contains(t, err.Error(), string(container.StateExited))
		})
	}
}

func TestContainerLogTailKeepsTheEnd(t *testing.T) {
	t.Parallel()

	refusal := "startup refused: example reason"
	long := strings.Repeat("x", 2*maxContainerLogTailBytes) + refusal

	testCases := []struct {
		name     string
		probe    fakeProbe
		contains string
		maxBytes int
	}{
		{
			name:     "short log",
			probe:    fakeProbe{logs: refusal},
			contains: refusal, maxBytes: len(refusal),
		},
		{
			name:     "long log",
			probe:    fakeProbe{logs: long},
			contains: refusal, maxBytes: maxContainerLogTailBytes,
		},
		{
			name: "logs unavailable",
			probe: fakeProbe{logsErr: ctxerrors.Wrap(commerr.ErrFetchFailed,
				"logs")},
			contains: "container logs unavailable",
			maxBytes: maxContainerLogTailBytes,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			tail := containerLogTail(t.Context(), tc.probe)
			assert.Contains(t, tail, tc.contains)
			assert.LessOrEqual(t, len(tail), tc.maxBytes)
		})
	}
}
