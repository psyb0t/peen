package control

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	handoffTestWait  = 5 * time.Second
	handoffTestProbe = 50 * time.Millisecond
)

// handoffTestPublished returns a handoff holding a Core, without the checks
// Publish makes on a real one.
func handoffTestPublished() *Handoff {
	handoff := NewHandoff()
	handoff.core = &Core{}
	close(handoff.published)

	return handoff
}

func handoffTestDrainAsync(
	ctx context.Context,
	handoff *Handoff,
) <-chan error {
	drained := make(chan error, 1)

	go func() { drained <- handoff.Drain(ctx) }()

	return drained
}

// control-core closes SQLite only after the services that use the Core are
// done with it. With nobody using it, that wait is immediate.
func TestHandoffDrainWithoutUsersReturnsAtOnce(t *testing.T) {
	t.Parallel()

	handoff := handoffTestPublished()

	require.NoError(t, handoff.Drain(t.Context()))
}

// Drain waits for every user, and a release called twice counts once.
func TestHandoffDrainWaitsForEveryUser(t *testing.T) {
	t.Parallel()

	handoff := handoffTestPublished()

	_, releaseAPI, err := handoff.Acquire(t.Context())
	require.NoError(t, err)

	_, releaseCron, err := handoff.Acquire(t.Context())
	require.NoError(t, err)

	drained := handoffTestDrainAsync(t.Context(), handoff)

	releaseAPI()
	releaseAPI()

	select {
	case err := <-drained:
		t.Fatalf("drained while a user still held the core: %v", err)
	case <-time.After(handoffTestProbe):
	}

	releaseCron()

	select {
	case err := <-drained:
		require.NoError(t, err)
	case <-time.After(handoffTestWait):
		t.Fatal("drain did not return after the last release")
	}
}

// A user that never lets go must not hold shutdown forever: the wait ends
// with the caller's context.
func TestHandoffDrainStopsAtItsContext(t *testing.T) {
	t.Parallel()

	handoff := handoffTestPublished()

	_, release, err := handoff.Acquire(t.Context())
	require.NoError(t, err)
	t.Cleanup(release)

	ctx, cancel := context.WithTimeout(t.Context(), handoffTestProbe)
	t.Cleanup(cancel)

	require.ErrorIs(t, handoff.Drain(ctx), context.DeadlineExceeded)
}

// A user that gave up waiting for the Core holds nothing.
func TestHandoffAcquireThatFailsHoldsNothing(t *testing.T) {
	t.Parallel()

	handoff := NewHandoff()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, release, err := handoff.Acquire(ctx)
	require.ErrorIs(t, err, context.Canceled)
	assert.NotNil(t, release)

	release()
	require.NoError(t, handoff.Drain(t.Context()))
}
