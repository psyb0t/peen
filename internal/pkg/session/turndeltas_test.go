package session

import (
	"context"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	streamTestKeptType     = "turn.checkpoint"
	streamTestDeltaPayload = `{"index":0,"delta":{"type":"text_delta","text":"x"}}`
	streamTestAppendChunk  = 1000
	streamTestFailedReason = "agentRun"
)

func streamTestEvent(eventType string) EventInput {
	payload := `{"index":0}`
	if eventType == eventTypeContentBlockDelta {
		payload = streamTestDeltaPayload
	}

	return EventInput{EventType: eventType, PayloadJSON: payload}
}

// streamTestBlock is one streamed block: a start, deltas, and a stop.
func streamTestBlock(deltas int) []EventInput {
	events := make([]EventInput, 0, deltas+2)
	events = append(events, streamTestEvent(eventTypeContentBlockStart))

	for range deltas {
		events = append(events, streamTestEvent(eventTypeContentBlockDelta))
	}

	return append(events, streamTestEvent(eventTypeContentBlockStop))
}

// streamTestMixedEvents interleaves two kept events with two streamed
// blocks, so the deleted rows sit between rows that stay.
func streamTestMixedEvents() []EventInput {
	kept := streamTestEvent(streamTestKeptType)

	events := make([]EventInput, 0, 15)
	events = append(events, kept)
	events = append(events, streamTestBlock(5)...)
	events = append(events, kept)

	return append(events, streamTestBlock(4)...)
}

func streamTestIsStreamed(eventType string) bool {
	switch eventType {
	case eventTypeContentBlockStart, eventTypeContentBlockDelta,
		eventTypeContentBlockStop:
		return true
	}

	return false
}

func streamTestStartTurn(
	ctx context.Context,
	t *testing.T,
	store *Store,
) (*models.Session, Lease) {
	t.Helper()

	owner := newTestSession(ctx, t, store)
	lease, err := store.AcquireTurn(ctx, owner.ID, StartTurnInput{
		RequestID: uuid.New(),
		Workspace: testWorkspace,
	})
	require.NoError(t, err)

	return owner, lease
}

// streamTestAppend stores events on the running turn in chunks, the way a
// worker checkpoints them.
func streamTestAppend(
	ctx context.Context,
	t *testing.T,
	store *Store,
	lease Lease,
	events []EventInput,
) {
	t.Helper()

	for start := 0; start < len(events); start += streamTestAppendChunk {
		end := min(start+streamTestAppendChunk, len(events))
		require.NoError(t, store.AppendCheckpoint(ctx, lease, nil,
			events[start:end]))
	}
}

func streamTestCount(
	ctx context.Context,
	t *testing.T,
	store *Store,
	turnID uuid.UUID,
) (int, int) {
	t.Helper()

	streamed, kept := 0, 0

	for _, event := range turnEvents(ctx, t, store, turnID) {
		if streamTestIsStreamed(event.EventType) {
			streamed++

			continue
		}

		kept++
	}

	return streamed, kept
}

// streamTestWalkFeed pages the feed from cursor with limit and returns every
// item and the pages' shape. It fails when the walk does not end.
func streamTestWalkFeed(
	ctx context.Context,
	t *testing.T,
	store *Store,
	sessionID uuid.UUID,
	cursor int64,
	limit int,
) ([]FeedItem, []*FeedPage) {
	t.Helper()

	var (
		items []FeedItem
		pages []*FeedPage
	)

	for range 1000 {
		page, err := store.ListFeed(ctx, sessionID, cursor, limit)
		require.NoError(t, err)

		items = append(items, page.Items...)
		pages = append(pages, page)

		require.GreaterOrEqual(t, page.NextCursor, cursor)

		if !page.HasMore {
			return items, pages
		}

		require.Greater(t, page.NextCursor, cursor,
			"a page with more rows must move the cursor")

		cursor = page.NextCursor
	}

	require.Fail(t, "the feed walk did not end")

	return nil, nil
}

type streamTestEnd struct {
	name      string
	end       func(context.Context, *Store, Lease) error
	wantAfter []string
}

func streamTestEnds() []streamTestEnd {
	return []streamTestEnd{
		{
			name: "completed",
			end: func(ctx context.Context, store *Store, lease Lease) error {
				return store.FinalizeTurn(ctx, lease, FinalizeTurnInput{
					State: models.TurnStateCompleted,
					// The last rows of the feed are streamed ones, so the
					// feed ends in a gap.
					Events: streamTestBlock(3),
				})
			},
			wantAfter: []string{streamTestKeptType, streamTestKeptType},
		},
		{
			name: "failed",
			end: func(ctx context.Context, store *Store, lease Lease) error {
				return store.FinalizeTurn(ctx, lease, FinalizeTurnInput{
					State:                 models.TurnStateFailed,
					FailureClassification: streamTestFailedReason,
					Events:                streamTestBlock(2),
				})
			},
			wantAfter: []string{streamTestKeptType, streamTestKeptType},
		},
		{
			name: "cancelled",
			end: func(ctx context.Context, store *Store, lease Lease) error {
				_, err := store.EndRunningTurn(ctx, lease.SessionID,
					lease.TurnID, CancelledTurnEnd())

				return err
			},
			wantAfter: []string{
				streamTestKeptType, streamTestKeptType, EventTypeTurnCancelled,
			},
		},
		{
			name: "interrupted",
			end: func(ctx context.Context, store *Store, lease Lease) error {
				_, err := store.EndRunningTurn(ctx, lease.SessionID,
					lease.TurnID, interruptedTurnEnd())

				return err
			},
			wantAfter: []string{
				streamTestKeptType, streamTestKeptType, EventTypeTurnFailed,
			},
		},
	}
}

// A turn that ended in any way keeps every event except its streamed frames,
// and the feed pages across the rows that are gone.
func TestEndedTurnDeletesItsStreamedFramesOnly(t *testing.T) {
	t.Parallel()

	for _, tc := range streamTestEnds() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx := context.Background()
			store, handle := openTestStore(t)
			t.Cleanup(func() { require.NoError(t, handle.Close()) })

			owner, lease := streamTestStartTurn(ctx, t, store)
			streamTestAppend(ctx, t, store, lease, streamTestMixedEvents())

			streamed, kept := streamTestCount(ctx, t, store, lease.TurnID)
			require.Equal(t, 13, streamed)
			require.Equal(t, 2, kept)

			require.NoError(t, tc.end(ctx, store, lease))

			streamed, _ = streamTestCount(ctx, t, store, lease.TurnID)
			assert.Zero(t, streamed)

			stored := turnEvents(ctx, t, store, lease.TurnID)
			got := make([]string, 0, len(stored))

			for _, event := range stored {
				got = append(got, event.EventType)
			}

			assert.Equal(t, tc.wantAfter, got)

			head, err := store.FeedHead(ctx, owner.ID)
			require.NoError(t, err)

			// One page holds everything that is left, and its cursor reaches
			// the head even when the last rows were deleted.
			all, err := store.ListFeed(ctx, owner.ID, 0, MaximumFeedLimit)
			require.NoError(t, err)
			assert.False(t, all.HasMore)
			assert.Equal(t, head, all.NextCursor)
			assert.Equal(t, head, all.Head)

			// One row per page crosses every gap with the right hasMore.
			items, pages := streamTestWalkFeed(ctx, t, store, owner.ID, 0, 1)
			require.Len(t, items, len(all.Items))
			require.Len(t, pages, len(all.Items))

			for index, page := range pages {
				assert.Equal(t, index < len(pages)-1, page.HasMore)
				assert.Equal(t, all.Items[index].ID, items[index].ID)
				assert.False(t, streamTestIsStreamed(items[index].EventType))
			}

			assert.Equal(t, head, pages[len(pages)-1].NextCursor)

			// A reader that stopped inside the deleted range resumes past it.
			resumed, err := store.ListFeed(ctx, owner.ID,
				all.Items[0].Sequence+1, MaximumFeedLimit)
			require.NoError(t, err)
			assert.Equal(t, len(all.Items)-1, len(resumed.Items))
		})
	}
}

// While the turn runs, its streamed frames are stored and a reader that comes
// back mid-turn reads them from the feed.
func TestRunningTurnKeepsItsStreamedFramesForReplay(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, handle := openTestStore(t)
	t.Cleanup(func() { require.NoError(t, handle.Close()) })

	owner, lease := streamTestStartTurn(ctx, t, store)
	streamTestAppend(ctx, t, store, lease, streamTestMixedEvents())

	streamed, kept := streamTestCount(ctx, t, store, lease.TurnID)
	assert.Equal(t, 13, streamed)
	assert.Equal(t, 2, kept)

	first, found, err := store.TurnFeedStart(ctx, owner.ID, lease.TurnID)
	require.NoError(t, err)
	require.True(t, found)

	items, _ := streamTestWalkFeed(ctx, t, store, owner.ID, first-1, 4)
	assert.Len(t, items, 15)

	// A reader that already saw the first rows gets the rest, deltas included.
	mid, _ := streamTestWalkFeed(ctx, t, store, owner.ID, first+2, 4)
	require.Len(t, mid, 12)
	assert.Equal(t, eventTypeContentBlockDelta, mid[0].EventType)

	// More frames arrive and the reader sees them from its cursor.
	streamTestAppend(ctx, t, store, lease, streamTestBlock(2))

	later, _ := streamTestWalkFeed(ctx, t, store, owner.ID,
		items[len(items)-1].Sequence, 4)
	assert.Len(t, later, 4)
}

// Ending one turn leaves the streamed frames of a turn that is still running
// alone, and ending that turn later deletes its own.
func TestEndingATurnLeavesAnotherRunningTurnsFramesAlone(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, handle := openTestStore(t)
	t.Cleanup(func() { require.NoError(t, handle.Close()) })

	endingSession, ending := streamTestStartTurn(ctx, t, store)
	_, running := streamTestStartTurn(ctx, t, store)

	streamTestAppend(ctx, t, store, ending, streamTestMixedEvents())
	streamTestAppend(ctx, t, store, running, streamTestMixedEvents())

	require.NoError(t, store.FinalizeTurn(ctx, ending, FinalizeTurnInput{
		State: models.TurnStateCompleted,
	}))

	streamed, kept := streamTestCount(ctx, t, store, ending.TurnID)
	assert.Zero(t, streamed)
	assert.Equal(t, 2, kept)

	streamed, kept = streamTestCount(ctx, t, store, running.TurnID)
	assert.Equal(t, 13, streamed)
	assert.Equal(t, 2, kept)

	// A later turn of the ended turn's session starts clean.
	next, err := store.AcquireTurn(ctx, endingSession.ID, StartTurnInput{
		RequestID: uuid.New(), Workspace: testWorkspace,
	})
	require.NoError(t, err)

	streamTestAppend(ctx, t, store, next, streamTestBlock(3))
	streamed, _ = streamTestCount(ctx, t, store, next.TurnID)
	assert.Equal(t, 5, streamed)

	streamed, _ = streamTestCount(ctx, t, store, ending.TurnID)
	assert.Zero(t, streamed)

	require.NoError(t, store.FinalizeTurn(ctx, running, FinalizeTurnInput{
		State: models.TurnStateCompleted,
	}))

	streamed, kept = streamTestCount(ctx, t, store, running.TurnID)
	assert.Zero(t, streamed)
	assert.Equal(t, 2, kept)

	streamed, _ = streamTestCount(ctx, t, store, next.TurnID)
	assert.Equal(t, 5, streamed)
}

// A turn that ended with more streamed rows than ending it deletes inline
// leaves the rest to the prune, and the prune removes them in bounded calls.
func TestHugeEndedTurnLeavesItsRemainderToThePrune(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, handle := openTestStore(t)
	t.Cleanup(func() { require.NoError(t, handle.Close()) })

	owner, lease := streamTestStartTurn(ctx, t, store)
	_, other := streamTestStartTurn(ctx, t, store)

	const remainder = 1500

	total := streamedEventInlineRows + remainder
	streamTestAppend(ctx, t, store, lease, streamTestBlock(total-2))
	streamTestAppend(ctx, t, store, other, streamTestBlock(48))
	streamTestAppend(ctx, t, store, lease,
		[]EventInput{streamTestEvent(streamTestKeptType)})

	require.NoError(t, store.FinalizeTurn(ctx, lease, FinalizeTurnInput{
		State: models.TurnStateCompleted,
	}))

	streamed, kept := streamTestCount(ctx, t, store, lease.TurnID)
	assert.Equal(t, remainder, streamed)
	assert.Equal(t, 1, kept)

	for _, want := range []int{600, 600, 300, 0} {
		deleted, err := store.PruneEndedTurnDeltas(ctx, 600)
		require.NoError(t, err)
		assert.Equal(t, want, deleted)
	}

	streamed, kept = streamTestCount(ctx, t, store, lease.TurnID)
	assert.Zero(t, streamed)
	assert.Equal(t, 1, kept)

	// The turn that is still running keeps its frames.
	streamed, _ = streamTestCount(ctx, t, store, other.TurnID)
	assert.Equal(t, 50, streamed)

	items, _ := streamTestWalkFeed(ctx, t, store, owner.ID, 0, 50)
	assert.Len(t, items, 1)
}

// streamTestLegacyTurn leaves an ended turn whose streamed frames were kept,
// the way a turn that ended before they were deleted looks.
func streamTestLegacyTurn(
	ctx context.Context,
	t *testing.T,
	store *Store,
	deltas int,
) Lease {
	t.Helper()

	_, lease := streamTestStartTurn(ctx, t, store)
	streamTestAppend(ctx, t, store, lease, streamTestMixedEvents())
	streamTestAppend(ctx, t, store, lease, streamTestBlock(deltas))

	turn := store.query.Turn
	_, err := turn.WithContext(ctx).
		Where(turn.ID.Eq(lease.TurnID)).
		UpdateSimple(turn.State.Value(string(models.TurnStateCompleted)))
	require.NoError(t, err)

	store.ReleaseTurn(lease)

	return lease
}

func TestPruneEndedTurnDeltasWorksThroughTurnsInBoundedCalls(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, handle := openTestStore(t)
	t.Cleanup(func() { require.NoError(t, handle.Close()) })

	big := streamTestLegacyTurn(ctx, t, store, 1498)
	small := streamTestLegacyTurn(ctx, t, store, 298)
	_, running := streamTestStartTurn(ctx, t, store)
	streamTestAppend(ctx, t, store, running, streamTestMixedEvents())

	// 13 mixed frames plus the block's start, deltas, and stop per turn.
	const (
		bigStreamed   = 13 + 1500
		smallStreamed = 13 + 300
	)

	streamed, kept := streamTestCount(ctx, t, store, big.TurnID)
	require.Equal(t, bigStreamed, streamed)
	require.Equal(t, 2, kept)

	total := 0
	calls := 0

	for range 20 {
		deleted, err := store.PruneEndedTurnDeltas(ctx, 700)
		require.NoError(t, err)
		assert.LessOrEqual(t, deleted, 700)

		calls++
		total += deleted

		if deleted == 0 {
			break
		}
	}

	assert.Equal(t, bigStreamed+smallStreamed, total)
	assert.Equal(t, 4, calls)

	for _, lease := range []Lease{big, small} {
		streamed, kept = streamTestCount(ctx, t, store, lease.TurnID)
		assert.Zero(t, streamed)
		assert.Equal(t, 2, kept)
	}

	streamed, kept = streamTestCount(ctx, t, store, running.TurnID)
	assert.Equal(t, 13, streamed)
	assert.Equal(t, 2, kept)

	// The running turn ends later and its own end deletes its frames.
	require.NoError(t, store.FinalizeTurn(ctx, running, FinalizeTurnInput{
		State:                 models.TurnStateFailed,
		FailureClassification: streamTestFailedReason,
	}))

	streamed, _ = streamTestCount(ctx, t, store, running.TurnID)
	assert.Zero(t, streamed)
}

func TestPruneEndedTurnDeltasRejectsAnEmptyBudget(t *testing.T) {
	t.Parallel()

	store, handle := openTestStore(t)
	t.Cleanup(func() { require.NoError(t, handle.Close()) })

	for _, limit := range []int{0, -1} {
		t.Run(fmt.Sprintf("limit %d", limit), func(t *testing.T) {
			t.Parallel()

			deleted, err := store.PruneEndedTurnDeltas(t.Context(), limit)
			require.ErrorIs(t, err, commerr.ErrValidationFailed)
			assert.Zero(t, deleted)
		})
	}
}

func TestPruneEndedTurnDeltasStopsOnACancelledContext(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, handle := openTestStore(t)
	t.Cleanup(func() { require.NoError(t, handle.Close()) })

	legacy := streamTestLegacyTurn(ctx, t, store, 10)

	cancelled, cancel := context.WithCancel(ctx)
	cancel()

	deleted, err := store.PruneEndedTurnDeltas(cancelled, 100)
	require.Error(t, err)
	assert.Zero(t, deleted)

	streamed, _ := streamTestCount(ctx, t, store, legacy.TurnID)
	assert.Equal(t, 25, streamed)

	// The failure does not lose the work: the next call deletes the rows.
	deleted, err = store.PruneEndedTurnDeltas(ctx, 100)
	require.NoError(t, err)
	assert.Equal(t, 25, deleted)
}

// Once a whole walk finds nothing the prune stops reading, and a turn end that
// could not delete its frames makes it look again.
func TestPruneEndedTurnDeltasLooksAgainAfterAFailedTurnEndDelete(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, handle := openTestStore(t)
	t.Cleanup(func() { require.NoError(t, handle.Close()) })

	deleted, err := store.PruneEndedTurnDeltas(ctx, 100)
	require.NoError(t, err)
	assert.Zero(t, deleted)

	legacy := streamTestLegacyTurn(ctx, t, store, 10)

	// The prune settled, so it does not look for rows nobody told it about.
	deleted, err = store.PruneEndedTurnDeltas(ctx, 100)
	require.NoError(t, err)
	assert.Zero(t, deleted)

	cancelled, cancel := context.WithCancel(ctx)
	cancel()

	store.deleteEndedTurnStreams(cancelled, []endedTurn{{
		sessionID: legacy.SessionID, turnID: legacy.TurnID,
	}})

	streamed, _ := streamTestCount(ctx, t, store, legacy.TurnID)
	require.Equal(t, 25, streamed)

	deleted, err = store.PruneEndedTurnDeltas(ctx, 100)
	require.NoError(t, err)
	assert.Equal(t, 25, deleted)

	streamed, kept := streamTestCount(ctx, t, store, legacy.TurnID)
	assert.Zero(t, streamed)
	assert.Equal(t, 2, kept)
}

// A finalize that fails ends the turn as failed in a transaction of its own,
// and that end deletes the streamed frames.
func TestFailedFinalizeStillDeletesStreamedFrames(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, handle := openTestStore(t)
	t.Cleanup(func() { require.NoError(t, handle.Close()) })

	_, lease := streamTestStartTurn(ctx, t, store)
	streamTestAppend(ctx, t, store, lease, streamTestMixedEvents())

	err := store.FinalizeTurn(ctx, lease, FinalizeTurnInput{
		State: models.TurnStateCompleted,
		Messages: []MessageInput{{
			Role: models.MessageRole("not-a-role"), Content: "tail",
		}},
	})
	require.ErrorIs(t, err, commerr.ErrValidationFailed)

	turns := store.query.Turn
	turn, err := turns.WithContext(ctx).Where(turns.ID.Eq(lease.TurnID)).First()
	require.NoError(t, err)
	require.Equal(t, models.TurnStateFailed, turn.State)

	streamed, kept := streamTestCount(ctx, t, store, lease.TurnID)
	assert.Zero(t, streamed)
	assert.Equal(t, 3, kept)
}
