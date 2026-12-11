package run

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	shutdownStepJobs = "jobs"
	shutdownStepStop = "stop"
)

// shutdownRecorder records the order of a worker's shutdown steps and the
// context its jobs were stopped with.
type shutdownRecorder struct {
	mutex sync.Mutex
	steps []string

	// jobsCtxErr and jobsBounded describe the context the jobs were stopped
	// with, read while the stop runs.
	jobsCtxErr  error
	jobsBounded bool
}

func (r *shutdownRecorder) record(step string) {
	r.mutex.Lock()
	defer r.mutex.Unlock()

	r.steps = append(r.steps, step)
}

// shutdownTestServe runs serve for a handler whose job shutdown answers with
// jobsErr, and returns what serve returned.
func shutdownTestServe(
	ctx context.Context,
	t *testing.T,
	recorder *shutdownRecorder,
	jobsErr error,
	trigger func(*commandHandler),
) error {
	t.Helper()

	handler := newCommandHandler()
	handler.shutdownJobs = func(jobsCtx context.Context) error {
		recorder.mutex.Lock()
		recorder.jobsCtxErr = jobsCtx.Err()
		_, recorder.jobsBounded = jobsCtx.Deadline()
		recorder.mutex.Unlock()
		recorder.record(shutdownStepJobs)

		return jobsErr
	}

	served := make(chan error, 1)
	stop := func() {
		recorder.record(shutdownStepStop)
		served <- nil
	}

	trigger(handler)

	return serve(ctx, stop, handler, served)
}

// A stopping worker ends the jobs it started while the connection is still
// open, so each job's end is recorded before the read loop stops.
func TestServeStopsJobsBeforeTheConnection(t *testing.T) {
	t.Parallel()

	recorder := &shutdownRecorder{}

	err := shutdownTestServe(t.Context(), t, recorder, nil,
		func(handler *commandHandler) { handler.stop() })
	require.NoError(t, err)

	assert.Equal(t,
		[]string{shutdownStepJobs, shutdownStepStop},
		recorder.steps,
	)
}

// The controller cancelling the worker's context is a shutdown too, and the
// jobs still get a live, bounded context to stop in.
func TestServeStopsJobsWhenTheContextEnds(t *testing.T) {
	t.Parallel()

	recorder := &shutdownRecorder{}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	err := shutdownTestServe(ctx, t, recorder, nil,
		func(*commandHandler) {})
	require.NoError(t, err)

	require.Equal(t,
		[]string{shutdownStepJobs, shutdownStepStop},
		recorder.steps,
	)
	require.NoError(t, recorder.jobsCtxErr)
	assert.True(t, recorder.jobsBounded)
}

// A job that cannot be stopped is reported but does not keep the worker
// from exiting.
func TestServeExitsWhenStoppingJobsFails(t *testing.T) {
	t.Parallel()

	recorder := &shutdownRecorder{}

	err := shutdownTestServe(t.Context(), t, recorder, commerr.ErrExecFailed,
		func(handler *commandHandler) { handler.stop() })
	require.NoError(t, err)

	assert.Equal(t,
		[]string{shutdownStepJobs, shutdownStepStop},
		recorder.steps,
	)
}

// A worker whose connection ended still exits, and a job in its own process
// group would outlive it, so the jobs are stopped on this path too.
func TestServeStopsJobsWhenTheConnectionEndsFirst(t *testing.T) {
	t.Parallel()

	recorder := &shutdownRecorder{}
	handler := newCommandHandler()
	handler.shutdownJobs = func(context.Context) error {
		recorder.record(shutdownStepJobs)

		return nil
	}

	served := make(chan error, 1)
	served <- nil

	require.NoError(t, serve(t.Context(), func() {}, handler, served))
	assert.Equal(t, []string{shutdownStepJobs}, recorder.steps)
}

// The workflow worker stops once, on whichever shutdown path reaches it first,
// and its failure is reported once.
func TestServeSessionStopsWorkflowsOnce(t *testing.T) {
	t.Parallel()

	var stops int

	handler := newCommandHandler()
	handler.shutdownJobs = func(context.Context) error { return nil }
	handler.stopWorkflows = func() error {
		stops++

		return ctxerrors.New("workflow drain failed")
	}
	handler.stop()

	served := make(chan error, 1)
	stop := func() { served <- nil }

	err := handler.serveSession(t.Context(), stop, served, "/workspace")
	require.Error(t, err)

	assert.Equal(t, 1, stops, "the workflow worker is stopped once")
	assert.Equal(t, 1, strings.Count(err.Error(), "workflow drain failed"),
		"the drain failure is reported once")
}

// A connection that ends first still stops the workflow worker.
func TestServeSessionStopsWorkflowsWhenTheConnectionEndsFirst(t *testing.T) {
	t.Parallel()

	var stops int

	handler := newCommandHandler()
	handler.shutdownJobs = func(context.Context) error { return nil }
	handler.stopWorkflows = func() error {
		stops++

		return nil
	}

	served := make(chan error, 1)
	served <- nil

	err := handler.serveSession(t.Context(), func() {}, served, "/workspace")
	require.NoError(t, err)
	assert.Equal(t, 1, stops)
}
