package control_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/psyb0t/peen/internal/pkg/control"
	"github.com/psyb0t/peen/internal/pkg/db"
	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/psyb0t/peen/internal/pkg/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	gapTestWorkspace = "/workspace/project"
	gapTestKept      = "turn.checkpoint"
	gapTestStart     = "content_block_start"
	gapTestDelta     = "content_block_delta"
	gapTestStop      = "content_block_stop"
)

func gapTestEvent(eventType string) session.EventInput {
	return session.EventInput{EventType: eventType, PayloadJSON: `{"index":0}`}
}

type gapTestFixture struct {
	store   *session.Store
	pump    *control.FeedPump
	sink    *recordingSink
	session uuid.UUID
}

// newGapTestFixture wires a real store to a pump the way control-core does:
// the store signals the pump after every commit.
func newGapTestFixture(t *testing.T) gapTestFixture {
	t.Helper()

	handle, err := db.Open(t.Context(), db.Config{Directory: t.TempDir()})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, handle.Close()) })

	store, err := session.NewStore(handle, session.Options{})
	require.NoError(t, err)

	pump := control.NewFeedPump(t.Context(), store)
	sink := &recordingSink{}
	pump.SetSink(sink.deliver)
	store.SetFeedSignal(pump.Signal)

	opened, err := store.CreateOrResume(t.Context(), nil,
		session.OpenSessionOptions{
			RootAgent: testRootAgent, ModelID: testDefaultModel,
		})
	require.NoError(t, err)

	return gapTestFixture{
		store: store, pump: pump, sink: sink, session: opened.Session.ID,
	}
}

func (f gapTestFixture) deliveredTypes(t *testing.T) []string {
	t.Helper()

	f.sink.mu.Lock()
	defer f.sink.mu.Unlock()

	types := make([]string, 0, len(f.sink.pages))

	for _, page := range f.sink.pages {
		for _, item := range page.items {
			types = append(types, item.EventType)
		}
	}

	return types
}

func (f gapTestFixture) waitForDeliveredCount(t *testing.T, count int) {
	t.Helper()

	require.Eventually(t, func() bool {
		return len(f.deliveredTypes(t)) >= count
	}, feedPumpWait, 5*time.Millisecond)
}

// The pump delivers a turn's streamed frames while it runs, then keeps
// delivering across the gap their deletion leaves when the turn ends: no row
// twice, none skipped, and no stall.
func TestFeedPumpDeliversAcrossTheGapAnEndedTurnLeaves(t *testing.T) {
	fixture := newGapTestFixture(t)
	ctx := t.Context()

	lease, err := fixture.store.AcquireTurn(ctx, fixture.session,
		session.StartTurnInput{
			RequestID: uuid.New(), Workspace: gapTestWorkspace,
		})
	require.NoError(t, err)

	require.NoError(t, fixture.store.AppendCheckpoint(ctx, lease, nil,
		[]session.EventInput{
			gapTestEvent(gapTestKept),
			gapTestEvent(gapTestStart),
			gapTestEvent(gapTestDelta),
			gapTestEvent(gapTestDelta),
		}))

	// While the turn runs the live feed carries its deltas.
	fixture.waitForDeliveredCount(t, 4)
	assert.Equal(t,
		[]string{gapTestKept, gapTestStart, gapTestDelta, gapTestDelta},
		fixture.deliveredTypes(t))

	require.NoError(t, fixture.store.FinalizeTurn(ctx, lease,
		session.FinalizeTurnInput{
			State: models.TurnStateCompleted,
			Events: []session.EventInput{
				gapTestEvent(gapTestDelta), gapTestEvent(gapTestStop),
			},
		}))

	next, err := fixture.store.AcquireTurn(ctx, fixture.session,
		session.StartTurnInput{
			RequestID: uuid.New(), Workspace: gapTestWorkspace,
		})
	require.NoError(t, err)

	require.NoError(t, fixture.store.AppendCheckpoint(ctx, next, nil,
		[]session.EventInput{gapTestEvent(gapTestKept)}))

	// The next turn's row arrives after the gap, exactly once. The two frames
	// the finalize wrote may or may not reach the pump before they are
	// deleted, so only the rows that stay are counted.
	require.Eventually(t, func() bool {
		types := fixture.deliveredTypes(t)

		return len(types) > 0 && types[len(types)-1] == gapTestKept
	}, feedPumpWait, 5*time.Millisecond)

	// Let a late duplicate show up if there is one.
	time.Sleep(feedPumpQuiet)

	sequences := fixture.sink.sequences(t)
	for index := 1; index < len(sequences); index++ {
		assert.Greater(t, sequences[index], sequences[index-1])
	}

	kept := 0

	for _, eventType := range fixture.deliveredTypes(t) {
		if eventType == gapTestKept {
			kept++
		}
	}

	assert.Equal(t, 2, kept)
	assert.LessOrEqual(t, len(sequences), 7)
}

// A pump that starts reading after the turn ended, such as one signalled for
// the first time then, delivers what is stored and stops at the head.
func TestFeedPumpReadsAnEndedTurnWithoutItsStreamedFrames(t *testing.T) {
	fixture := newGapTestFixture(t)
	ctx := t.Context()

	// Without the signal the pump only reads once it is told, after the end.
	fixture.store.SetFeedSignal(nil)

	lease, err := fixture.store.AcquireTurn(ctx, fixture.session,
		session.StartTurnInput{
			RequestID: uuid.New(), Workspace: gapTestWorkspace,
		})
	require.NoError(t, err)

	require.NoError(t, fixture.store.AppendCheckpoint(ctx, lease, nil,
		[]session.EventInput{
			gapTestEvent(gapTestKept),
			gapTestEvent(gapTestStart),
			gapTestEvent(gapTestDelta),
			gapTestEvent(gapTestKept),
			gapTestEvent(gapTestDelta),
		}))
	require.NoError(t, fixture.store.FinalizeTurn(ctx, lease,
		session.FinalizeTurnInput{
			State:  models.TurnStateCompleted,
			Events: []session.EventInput{gapTestEvent(gapTestStop)},
		}))

	// Signal from the first row, as a pump that missed the writes would.
	fixture.pump.Signal(fixture.session, 1)

	fixture.waitForDeliveredCount(t, 2)
	time.Sleep(feedPumpQuiet)

	assert.Equal(t, []string{gapTestKept, gapTestKept},
		fixture.deliveredTypes(t))

	head, err := fixture.store.FeedHead(context.Background(), fixture.session)
	require.NoError(t, err)

	page, err := fixture.store.ListFeed(ctx, fixture.session, 0,
		session.MaximumFeedLimit)
	require.NoError(t, err)
	assert.Equal(t, head, page.NextCursor)
	assert.False(t, page.HasMore)
}
