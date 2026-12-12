package session

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	agentRunDeltaKeptFirst  = "agent.run.tool.use"
	agentRunDeltaKeptSecond = "agent.run.assistant.message"
	agentRunDeltaPayload    = `{"text":"x"}`
)

func agentRunDeltaIsStreamed(eventType string) bool {
	return eventType == EventTypeAgentRunTextDelta ||
		eventType == EventTypeAgentRunThinkingDelta
}

// agentRunDeltaMixed interleaves two kept events with streamed fragments, and
// ends on fragments, so the run's last stored sequences are deleted ones.
func agentRunDeltaMixed() []string {
	return []string{
		agentRunDeltaKeptFirst,
		EventTypeAgentRunTextDelta,
		EventTypeAgentRunTextDelta,
		EventTypeAgentRunThinkingDelta,
		agentRunDeltaKeptSecond,
		EventTypeAgentRunTextDelta,
		EventTypeAgentRunThinkingDelta,
	}
}

func agentRunDeltaAppend(
	ctx context.Context,
	t *testing.T,
	store *Store,
	sessionID, runID uuid.UUID,
	eventTypes []string,
) {
	t.Helper()

	for _, eventType := range eventTypes {
		_, err := store.AppendAgentRunEvent(ctx, sessionID, runID,
			AgentRunEventInput{
				EventType: eventType, PayloadJSON: agentRunDeltaPayload,
			})
		require.NoError(t, err)
	}
}

func agentRunDeltaStored(
	ctx context.Context,
	t *testing.T,
	store *Store,
	runID uuid.UUID,
) []*models.AgentRunEvent {
	t.Helper()

	event := store.query.AgentRunEvent

	rows, err := event.WithContext(ctx).
		Where(event.AgentRunID.Eq(runID)).
		Order(event.Sequence).
		Find()
	require.NoError(t, err)

	return rows
}

func agentRunDeltaCount(
	ctx context.Context,
	t *testing.T,
	store *Store,
	runID uuid.UUID,
) (int, int) {
	t.Helper()

	streamed, kept := 0, 0

	for _, row := range agentRunDeltaStored(ctx, t, store, runID) {
		if agentRunDeltaIsStreamed(row.EventType) {
			streamed++

			continue
		}

		kept++
	}

	return streamed, kept
}

// agentRunDeltaLegacyRun is a run that ended before runs deleted their own
// fragments: its fragments are stored and its state is terminal.
func agentRunDeltaLegacyRun(
	ctx context.Context,
	t *testing.T,
	store *Store,
	sessionID, turnID uuid.UUID,
	state models.AgentRunState,
	eventTypes []string,
) *models.AgentRun {
	t.Helper()

	run := createAgentRunForTest(ctx, t, store, sessionID, turnID, 0)
	agentRunDeltaAppend(ctx, t, store, sessionID, run.ID, eventTypes)

	repository := store.query.AgentRun
	_, err := repository.WithContext(ctx).
		Where(repository.ID.Eq(run.ID)).
		UpdateSimple(repository.State.Value(string(state)))
	require.NoError(t, err)

	return run
}

// agentRunDeltaWalk pages the run's events from cursor with limit one row at
// a time and returns every item with the pages' shape. It fails when the walk
// does not end.
func agentRunDeltaWalk(
	ctx context.Context,
	t *testing.T,
	store *Store,
	sessionID, runID uuid.UUID,
	cursor int64,
	limit int,
) ([]*models.AgentRunEvent, []*AgentRunEventPage) {
	t.Helper()

	var (
		items []*models.AgentRunEvent
		pages []*AgentRunEventPage
	)

	for range 1000 {
		page, err := store.ListAgentRunEvents(ctx, sessionID, runID,
			ListAgentRunEventsOptions{Cursor: cursor, Limit: limit})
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

	require.Fail(t, "the agent run event walk did not end")

	return nil, nil
}

type agentRunDeltaEnd struct {
	name string
	end  func(context.Context, *testing.T, *Store, uuid.UUID, uuid.UUID)
}

func agentRunDeltaEnds() []agentRunDeltaEnd {
	finalize := func(state models.AgentRunState) func(
		context.Context, *testing.T, *Store, uuid.UUID, uuid.UUID,
	) {
		return func(
			ctx context.Context,
			t *testing.T,
			store *Store,
			sessionID, runID uuid.UUID,
		) {
			t.Helper()

			_, err := store.FinalizeAgentRun(ctx, sessionID, runID,
				FinalizeAgentRunInput{
					State: state, ResponseMessagesJSON: `[]`,
				})
			require.NoError(t, err)
		}
	}

	return []agentRunDeltaEnd{
		{name: "completed", end: finalize(models.AgentRunStateCompleted)},
		{name: "failed", end: finalize(models.AgentRunStateFailed)},
		{name: "cancelled", end: finalize(models.AgentRunStateCancelled)},
	}
}

// A run that ended in any way keeps every event except its streamed
// fragments, pages across the rows that are gone, and gives the terminal event
// it records next a sequence nothing used before.
func TestEndedAgentRunDeletesItsStreamedFragmentsOnly(t *testing.T) {
	t.Parallel()

	for _, tc := range agentRunDeltaEnds() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx := context.Background()
			store, handle := openTestStore(t)
			t.Cleanup(func() { require.NoError(t, handle.Close()) })

			owner := newTestSession(ctx, t, store)
			lease := startAgentRunTestTurn(ctx, t, store, owner.ID)
			run := createAgentRunForTest(ctx, t, store, owner.ID,
				lease.TurnID, 0)
			agentRunDeltaAppend(ctx, t, store, owner.ID, run.ID,
				agentRunDeltaMixed())

			streamed, kept := agentRunDeltaCount(ctx, t, store, run.ID)
			require.Equal(t, 5, streamed)
			require.Equal(t, 2, kept)

			tc.end(ctx, t, store, owner.ID, run.ID)

			streamed, kept = agentRunDeltaCount(ctx, t, store, run.ID)
			assert.Zero(t, streamed)
			assert.Equal(t, 2, kept)

			stored := agentRunDeltaStored(ctx, t, store, run.ID)
			assert.Equal(t, []int64{1, 5}, agentRunEventSequences(stored))

			// One row per page crosses every gap with the right hasMore, and
			// the last page's cursor reaches the run's last sequence even
			// though the rows at the end are gone.
			items, pages := agentRunDeltaWalk(ctx, t, store, owner.ID,
				run.ID, 0, 1)
			assert.Equal(t, []int64{1, 5}, agentRunEventSequences(items))
			require.Len(t, pages, 2)
			assert.True(t, pages[0].HasMore)
			assert.Equal(t, int64(1), pages[0].NextCursor)
			assert.False(t, pages[1].HasMore)
			assert.Equal(t, int64(7), pages[1].NextCursor)

			// One page holds everything and still ends at the last sequence.
			all, err := store.ListAgentRunEvents(ctx, owner.ID, run.ID,
				ListAgentRunEventsOptions{Limit: MaximumPageLimit})
			require.NoError(t, err)
			assert.Equal(t, []int64{1, 5}, agentRunEventSequences(all.Items))
			assert.False(t, all.HasMore)
			assert.Equal(t, int64(7), all.NextCursor)

			// A reader inside the deleted range resumes past it, and one at
			// the end gets an empty page that stays at the end.
			resumed, err := store.ListAgentRunEvents(ctx, owner.ID, run.ID,
				ListAgentRunEventsOptions{Cursor: 2})
			require.NoError(t, err)
			assert.Equal(t, []int64{5}, agentRunEventSequences(resumed.Items))

			tail, err := store.ListAgentRunEvents(ctx, owner.ID, run.ID,
				ListAgentRunEventsOptions{Cursor: 5})
			require.NoError(t, err)
			assert.Empty(t, tail.Items)
			assert.Equal(t, int64(7), tail.NextCursor)

			// The terminal event that follows the end takes the next
			// sequence, never one a deleted fragment held.
			terminal, err := store.AppendAgentRunEvent(ctx, owner.ID, run.ID,
				AgentRunEventInput{
					EventType:   EventTypeAgentRunCompleted,
					PayloadJSON: `{}`,
				})
			require.NoError(t, err)
			assert.Equal(t, int64(8), terminal.Sequence)

			after, err := store.ListAgentRunEvents(ctx, owner.ID, run.ID,
				ListAgentRunEventsOptions{Cursor: 7})
			require.NoError(t, err)
			assert.Equal(t, []int64{8}, agentRunEventSequences(after.Items))
			assert.Equal(t, int64(8), after.NextCursor)
		})
	}
}

// While a run runs, its fragments are stored and a reader that comes back
// mid-run reads them.
func TestRunningAgentRunKeepsItsStreamedFragmentsForReplay(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, handle := openTestStore(t)
	t.Cleanup(func() { require.NoError(t, handle.Close()) })

	owner := newTestSession(ctx, t, store)
	lease := startAgentRunTestTurn(ctx, t, store, owner.ID)
	run := createAgentRunForTest(ctx, t, store, owner.ID, lease.TurnID, 0)
	agentRunDeltaAppend(ctx, t, store, owner.ID, run.ID, agentRunDeltaMixed())

	streamed, kept := agentRunDeltaCount(ctx, t, store, run.ID)
	assert.Equal(t, 5, streamed)
	assert.Equal(t, 2, kept)

	items, pages := agentRunDeltaWalk(ctx, t, store, owner.ID, run.ID, 2, 2)
	assert.Equal(t, []int64{3, 4, 5, 6, 7}, agentRunEventSequences(items))
	assert.Equal(t, int64(7), pages[len(pages)-1].NextCursor)
}

// Ending one run leaves the fragments of a run that is still running, of
// another session's run, and of an interrupted run alone.
func TestEndingAnAgentRunLeavesOtherRunsFragmentsAlone(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, handle := openTestStore(t)
	t.Cleanup(func() { require.NoError(t, handle.Close()) })

	owner := newTestSession(ctx, t, store)
	lease := startAgentRunTestTurn(ctx, t, store, owner.ID)
	ending := createAgentRunForTest(ctx, t, store, owner.ID, lease.TurnID, 0)
	running := createAgentRunForTest(ctx, t, store, owner.ID, lease.TurnID, 1)

	for _, run := range []*models.AgentRun{ending, running} {
		agentRunDeltaAppend(ctx, t, store, owner.ID, run.ID,
			agentRunDeltaMixed())
	}

	_, err := store.FinalizeAgentRun(ctx, owner.ID, ending.ID,
		FinalizeAgentRunInput{
			State:                models.AgentRunStateCompleted,
			ResponseMessagesJSON: `[]`,
		})
	require.NoError(t, err)

	streamed, _ := agentRunDeltaCount(ctx, t, store, ending.ID)
	assert.Zero(t, streamed)

	streamed, kept := agentRunDeltaCount(ctx, t, store, running.ID)
	assert.Equal(t, 5, streamed)
	assert.Equal(t, 2, kept)

	// A restart interrupts the running one. It can resume, so it keeps them.
	recovered, err := store.RecoverInterruptedAgentRuns(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, recovered)

	interrupted, err := store.GetAgentRun(ctx, owner.ID, running.ID)
	require.NoError(t, err)
	require.Equal(t, models.AgentRunStateInterrupted, interrupted.State)

	streamed, _ = agentRunDeltaCount(ctx, t, store, running.ID)
	assert.Equal(t, 5, streamed)

	deleted, err := store.PruneEndedAgentRunDeltas(ctx, 100)
	require.NoError(t, err)
	assert.Zero(t, deleted)

	streamed, _ = agentRunDeltaCount(ctx, t, store, running.ID)
	assert.Equal(t, 5, streamed)
}

// A delete that cannot finish never fails the run's end, which is committed.
// The fragments stay for the prune, and the next prune call deletes them.
func TestAgentRunEndSurvivesAFailedFragmentDelete(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, handle := openTestStore(t)
	t.Cleanup(func() { require.NoError(t, handle.Close()) })

	owner := newTestSession(ctx, t, store)
	lease := startAgentRunTestTurn(ctx, t, store, owner.ID)

	// The prune settles first, so only a failed end can make it look again.
	deleted, err := store.PruneEndedAgentRunDeltas(ctx, 100)
	require.NoError(t, err)
	require.Zero(t, deleted)

	legacy := agentRunDeltaLegacyRun(ctx, t, store, owner.ID, lease.TurnID,
		models.AgentRunStateFailed, agentRunDeltaMixed())

	deleted, err = store.PruneEndedAgentRunDeltas(ctx, 100)
	require.NoError(t, err)
	require.Zero(t, deleted, "a settled prune reads nothing")

	cancelled, cancel := context.WithCancel(ctx)
	cancel()

	store.deleteEndedAgentRunStreams(cancelled, []endedAgentRun{{
		sessionID: owner.ID, agentRunID: legacy.ID,
	}})

	stored, err := store.GetAgentRun(ctx, owner.ID, legacy.ID)
	require.NoError(t, err)
	require.Equal(t, models.AgentRunStateFailed, stored.State)

	streamed, _ := agentRunDeltaCount(ctx, t, store, legacy.ID)
	require.Equal(t, 5, streamed)

	deleted, err = store.PruneEndedAgentRunDeltas(ctx, 100)
	require.NoError(t, err)
	assert.Equal(t, 5, deleted)

	streamed, kept := agentRunDeltaCount(ctx, t, store, legacy.ID)
	assert.Zero(t, streamed)
	assert.Equal(t, 2, kept)
}

// A run end that rolls back keeps the run running and its fragments stored.
func TestRolledBackAgentRunEndKeepsItsFragments(t *testing.T) {
	t.Parallel()

	fixture := newExecutionFixture(t)
	child := executionChildForTest(t, fixture, fixture.root)

	agentRunDeltaAppend(t.Context(), t, fixture.store, fixture.sessionID,
		*child.AgentRunID, agentRunDeltaMixed())

	_, err := fixture.store.AcceptChildExecutionMessage(t.Context(),
		fixture.sessionID, child.ID, inboxTestInput())
	require.NoError(t, err)

	claim, err := fixture.store.BeginExecutionActivity(t.Context(),
		fixture.sessionID, child.ID, uuid.New(), finishActivityTestInput())
	require.NoError(t, err)

	streamedBefore, keptBefore := agentRunDeltaCount(t.Context(), t,
		fixture.store, *child.AgentRunID)
	require.Equal(t, 5, streamedBefore)

	input := finishActivityTestResult()
	input.Finish.Child = &ExecutionFinishChild{
		State: models.AgentRunStateCompleted, ResponseText: "child response",
	}

	_, err = fixture.store.CompleteExecutionActivity(t.Context(),
		fixture.sessionID, claim.Lease, input)
	require.ErrorIs(t, err, ErrExecutionInboxPending)

	run, err := fixture.store.GetAgentRun(t.Context(), fixture.sessionID,
		*child.AgentRunID)
	require.NoError(t, err)
	require.Equal(t, models.AgentRunStateRunning, run.State)

	streamed, kept := agentRunDeltaCount(t.Context(), t, fixture.store,
		*child.AgentRunID)
	assert.Equal(t, streamedBefore, streamed)
	assert.Equal(t, keptBefore, kept)
}

// A child that a workflow execution finishes or cancels deletes its fragments
// when that transaction commits.
func TestNativeChildEndDeletesItsStreamedFragments(t *testing.T) {
	t.Parallel()

	t.Run("finished", func(t *testing.T) {
		t.Parallel()

		fixture := newExecutionFixture(t)
		child := executionChildForTest(t, fixture, fixture.root)
		runID := *child.AgentRunID

		agentRunDeltaAppend(t.Context(), t, fixture.store, fixture.sessionID,
			runID, agentRunDeltaMixed())

		claim, err := fixture.store.BeginExecutionActivity(t.Context(),
			fixture.sessionID, child.ID, uuid.New(),
			finishActivityTestInput())
		require.NoError(t, err)

		input := finishActivityTestResult()
		input.Finish.Child = &ExecutionFinishChild{
			State: models.AgentRunStateCompleted, ResponseText: "done",
			ResponseMessagesJSON: `[]`,
		}

		_, err = fixture.store.CompleteExecutionActivity(t.Context(),
			fixture.sessionID, claim.Lease, input)
		require.NoError(t, err)

		streamed, kept := agentRunDeltaCount(t.Context(), t, fixture.store,
			runID)
		assert.Zero(t, streamed)
		assert.Equal(t, 3, kept, "two kept events and the terminal event")
	})

	t.Run("cancelled with its descendants", func(t *testing.T) {
		t.Parallel()

		fixture := newExecutionFixture(t)
		child := executionChildForTest(t, fixture, fixture.root)
		grandchild := executionChildForTest(t, fixture, child)
		sibling := executionChildForTest(t, fixture, fixture.root)

		for _, item := range []*models.Execution{child, grandchild, sibling} {
			agentRunDeltaAppend(t.Context(), t, fixture.store,
				fixture.sessionID, *item.AgentRunID, agentRunDeltaMixed())
		}

		_, requested, err := fixture.store.RequestAgentRunCancellation(
			t.Context(), fixture.sessionID, *child.AgentRunID)
		require.NoError(t, err)
		require.True(t, requested)

		for _, item := range []*models.Execution{child, grandchild} {
			streamed, kept := agentRunDeltaCount(t.Context(), t, fixture.store,
				*item.AgentRunID)
			assert.Zero(t, streamed)
			assert.Greater(t, kept, 2,
				"the two kept events and what the cancellation recorded")
		}

		streamed, kept := agentRunDeltaCount(t.Context(), t, fixture.store,
			*sibling.AgentRunID)
		assert.Equal(t, 5, streamed)
		assert.Equal(t, 2, kept)
	})
}

func TestPruneEndedAgentRunDeltasWorksThroughRunsInBoundedCalls(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, handle := openTestStore(t)
	t.Cleanup(func() { require.NoError(t, handle.Close()) })

	owner := newTestSession(ctx, t, store)
	lease := startAgentRunTestTurn(ctx, t, store, owner.ID)

	ended := make([]*models.AgentRun, 0, 3)

	for index, state := range []models.AgentRunState{
		models.AgentRunStateCompleted,
		models.AgentRunStateFailed,
		models.AgentRunStateCancelled,
	} {
		run := createAgentRunForTest(ctx, t, store, owner.ID, lease.TurnID,
			index)
		agentRunDeltaAppend(ctx, t, store, owner.ID, run.ID,
			agentRunDeltaMixed())

		repository := store.query.AgentRun
		_, err := repository.WithContext(ctx).
			Where(repository.ID.Eq(run.ID)).
			UpdateSimple(repository.State.Value(string(state)))
		require.NoError(t, err)

		ended = append(ended, run)
	}

	running := createAgentRunForTest(ctx, t, store, owner.ID, lease.TurnID, 3)
	agentRunDeltaAppend(ctx, t, store, owner.ID, running.ID,
		agentRunDeltaMixed())

	// Five fragments per ended run, so a budget of 4 never spans a run and a
	// call never deletes more than it was given.
	total := 0

	for range 20 {
		deleted, err := store.PruneEndedAgentRunDeltas(ctx, 4)
		require.NoError(t, err)
		require.LessOrEqual(t, deleted, 4)

		total += deleted
	}

	assert.Equal(t, 15, total)

	for _, run := range ended {
		streamed, kept := agentRunDeltaCount(ctx, t, store, run.ID)
		assert.Zero(t, streamed)
		assert.Equal(t, 2, kept)
	}

	streamed, kept := agentRunDeltaCount(ctx, t, store, running.ID)
	assert.Equal(t, 5, streamed, "a running run keeps its fragments")
	assert.Equal(t, 2, kept)

	// The walk found nothing, so the next call returns at once.
	deleted, err := store.PruneEndedAgentRunDeltas(ctx, 100)
	require.NoError(t, err)
	assert.Zero(t, deleted)
}

func TestPruneEndedAgentRunDeltasRejectsAnEmptyBudget(t *testing.T) {
	t.Parallel()

	store, handle := openTestStore(t)
	t.Cleanup(func() { require.NoError(t, handle.Close()) })

	for _, limit := range []int{0, -1} {
		deleted, err := store.PruneEndedAgentRunDeltas(t.Context(), limit)
		require.Error(t, err)
		assert.Zero(t, deleted)
	}
}

// Fragments an older version stored stay readable until the prune removes
// them, and a reader pages through them like any other events.
func TestLegacyEndedAgentRunPagesBeforeThePruneRuns(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, handle := openTestStore(t)
	t.Cleanup(func() { require.NoError(t, handle.Close()) })

	owner := newTestSession(ctx, t, store)
	lease := startAgentRunTestTurn(ctx, t, store, owner.ID)
	legacy := agentRunDeltaLegacyRun(ctx, t, store, owner.ID, lease.TurnID,
		models.AgentRunStateCompleted, agentRunDeltaMixed())

	items, _ := agentRunDeltaWalk(ctx, t, store, owner.ID, legacy.ID, 0, 3)
	assert.Equal(t, []int64{1, 2, 3, 4, 5, 6, 7}, agentRunEventSequences(items))

	deleted, err := store.PruneEndedAgentRunDeltas(ctx, 100)
	require.NoError(t, err)
	assert.Equal(t, 5, deleted)

	items, pages := agentRunDeltaWalk(ctx, t, store, owner.ID, legacy.ID, 0, 3)
	assert.Equal(t, []int64{1, 5}, agentRunEventSequences(items))
	assert.Equal(t, int64(7), pages[len(pages)-1].NextCursor)
}
