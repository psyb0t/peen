package retention

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/go-workflows/backend"
	"github.com/psyb0t/go-workflows/core"
	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/psyb0t/peen/internal/pkg/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testChainLinks = 3
	testStepCount  = 3
)

func (h *harness) oldFinish() time.Time { return h.base.Add(time.Hour) }

func (h *harness) cutoff() time.Time { return h.base.Add(24 * time.Hour) }

func (h *harness) recentFinish() time.Time {
	return h.base.Add(48 * time.Hour)
}

// pointToCurrentExecution saves the last continue-as-new link as the
// execution's cached workflow pointer, as a read of a running execution
// repairs it.
func (h *harness) pointToCurrentExecution(target seeded, executionID string) {
	h.t.Helper()

	repo := h.query.Execution

	_, err := repo.WithContext(h.t.Context()).Where(
		repo.ID.Eq(target.id()),
	).UpdateColumnSimple(repo.WorkflowExecutionID.Value(executionID))
	require.NoError(h.t, err)
}

func TestPruneExecutionsRemovesChainAndRowsAndKeepsReads(t *testing.T) {
	t.Parallel()

	for _, state := range []models.ExecutionState{
		models.ExecutionStateCompleted, models.ExecutionStateFailed,
		models.ExecutionStateCancelled,
	} {
		t.Run(string(state), func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			root := h.finished(state, testStepCount, h.oldFinish())
			chain := h.submitChain(root, testChainLinks)
			h.pointToCurrentExecution(root,
				chain[len(chain)-1].ExecutionID)

			activities, events := h.rowCounts(root)
			require.GreaterOrEqual(t, activities, int64(testStepCount))
			require.Positive(t, events)

			result, err := PruneExecutions(t.Context(), h.deps(),
				h.cutoff(), 10)
			require.NoError(t, err)

			assert.Equal(t, 1, result.Pruned)
			assert.Equal(t, testChainLinks+1,
				result.WorkflowExecutionsRemoved)
			assert.Equal(t, activities, result.ActivitiesDeleted)
			assert.Equal(t, events, result.EventsDeleted)
			assert.Empty(t, result.Skipped)
			assert.Empty(t, result.Failed)

			for _, link := range chain {
				_, err := h.workflowState(link)
				require.ErrorIs(t, err, backend.ErrInstanceNotFound)
			}

			activities, events = h.rowCounts(root)
			assert.Zero(t, activities)
			assert.Zero(t, events)
			h.assertReadable(root, state)
		})
	}
}

func TestPruneExecutionsKeepsExecutionsNewerThanCutoff(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	old := h.finished(models.ExecutionStateCompleted, 1, h.oldFinish())
	recent := h.finished(models.ExecutionStateCompleted, 1, h.recentFinish())
	h.submitChain(old, 1)
	recentChain := h.submitChain(recent, 1)

	recentActivities, recentEvents := h.rowCounts(recent)

	result, err := PruneExecutions(t.Context(), h.deps(), h.cutoff(), 10)
	require.NoError(t, err)
	assert.Equal(t, 1, result.Pruned)

	activities, events := h.rowCounts(old)
	assert.Zero(t, activities)
	assert.Zero(t, events)

	activities, events = h.rowCounts(recent)
	assert.Equal(t, recentActivities, activities)
	assert.Equal(t, recentEvents, events)

	for _, link := range recentChain {
		_, err := h.workflowState(link)
		require.NoError(t, err)
	}
}

func TestPruneExecutionsSelectsOnTheTerminalWriteNotCreation(t *testing.T) {
	t.Parallel()

	h := newHarness(t)

	// Created long before the cutoff, finished after it.
	root := h.newRoot()
	h.runSteps(root, 1)
	h.finish(root, models.ExecutionStateCompleted, h.recentFinish())

	result, err := PruneExecutions(t.Context(), h.deps(), h.cutoff(), 10)
	require.NoError(t, err)
	assert.Zero(t, result.Pruned)

	activities, _ := h.rowCounts(root)
	assert.EqualValues(t, 2, activities)

	result, err = PruneExecutions(t.Context(), h.deps(),
		h.recentFinish().Add(time.Second), 10)
	require.NoError(t, err)
	assert.Equal(t, 1, result.Pruned)
}

func TestPruneExecutionsNeverTouchesUnfinishedExecutions(t *testing.T) {
	t.Parallel()

	for _, state := range []models.ExecutionState{
		models.ExecutionStateQueued, models.ExecutionStateRunning,
		models.ExecutionStatePaused, models.ExecutionStateReconciling,
	} {
		t.Run(string(state), func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			root := h.finished(models.ExecutionStateCompleted, 2,
				h.oldFinish())
			chain := h.submitChain(root, 1)
			h.setState(root, state)

			activities, events := h.rowCounts(root)

			result, err := PruneExecutions(t.Context(), h.deps(),
				h.cutoff(), 10)
			require.NoError(t, err)
			assert.Equal(t, ExecutionPruneResult{}, result)

			gotActivities, gotEvents := h.rowCounts(root)
			assert.Equal(t, activities, gotActivities)
			assert.Equal(t, events, gotEvents)

			for index, link := range chain {
				workflowState, err := h.workflowState(link)
				require.NoError(t, err)

				want := core.WorkflowInstanceStateContinuedAsNew
				if index == len(chain)-1 {
					want = core.WorkflowInstanceStateFinished
				}

				assert.Equal(t, want, workflowState)
			}
		})
	}
}

func TestPruneExecutionsRespectsLimitAndMakesProgress(t *testing.T) {
	t.Parallel()

	h := newHarness(t)

	const total = 5

	roots := make([]seeded, 0, total)

	for index := range total {
		h.clock.set(h.base.Add(time.Duration(index) * time.Minute))

		root := h.newRoot()
		h.runSteps(root, 1)
		h.finish(root, models.ExecutionStateCompleted,
			h.oldFinish().Add(time.Duration(index)*time.Minute))
		h.submitChain(root, 1)

		roots = append(roots, root)
	}

	wantPruned := []int{2, 2, 1, 0}
	prunedSoFar := 0

	for call, want := range wantPruned {
		result, err := PruneExecutions(t.Context(), h.deps(),
			h.cutoff(), 2)
		require.NoError(t, err, "call %d", call)
		assert.Equal(t, want, result.Pruned, "call %d", call)

		prunedSoFar += want

		// Oldest first: exactly the first prunedSoFar roots are empty.
		for index, root := range roots {
			activities, events := h.rowCounts(root)
			if index < prunedSoFar {
				assert.Zero(t, activities+events, "root %d", index)

				continue
			}

			assert.Positive(t, activities, "root %d", index)
		}
	}
}

func TestPruneExecutionsSelectsAnExecutionOnlyOnce(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	root := h.finished(models.ExecutionStateCompleted, 2, h.oldFinish())
	h.submitChain(root, 1)

	first, err := PruneExecutions(t.Context(), h.deps(), h.cutoff(), 10)
	require.NoError(t, err)
	require.Equal(t, 1, first.Pruned)

	second, err := PruneExecutions(t.Context(), h.deps(), h.cutoff(), 10)
	require.NoError(t, err)
	assert.Equal(t, ExecutionPruneResult{}, second)

	h.assertReadable(root, models.ExecutionStateCompleted)
}

func TestPruneExecutionsPrunesAnExecutionThatHasNoWorkflow(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	root := h.finished(models.ExecutionStateCompleted, 1, h.oldFinish())

	result, err := PruneExecutions(t.Context(), h.deps(), h.cutoff(), 10)
	require.NoError(t, err)
	assert.Equal(t, 1, result.Pruned)
	assert.Zero(t, result.WorkflowExecutionsRemoved)
	assert.Empty(t, result.Failed)

	activities, events := h.rowCounts(root)
	assert.Zero(t, activities+events)
}

func TestPruneExecutionsWithoutWorkflowStorageDeletesRows(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	root := h.finished(models.ExecutionStateCompleted, 1, h.oldFinish())

	result, err := PruneExecutions(t.Context(),
		ExecutionDeps{Database: h.handle.GormDB}, h.cutoff(), 10)
	require.NoError(t, err)
	assert.Equal(t, 1, result.Pruned)

	activities, events := h.rowCounts(root)
	assert.Zero(t, activities+events)
}

func TestPruneExecutionsCompletesARemovalACrashLeftHalfDone(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	root := h.finished(models.ExecutionStateCompleted, 1, h.oldFinish())
	chain := h.submitChain(root, testChainLinks)

	// The newest link goes first, so a crash leaves a prefix of the chain.
	require.NoError(t, h.workflows.RemoveWorkflowInstance(t.Context(),
		chain[len(chain)-1]))

	result, err := PruneExecutions(t.Context(), h.deps(), h.cutoff(), 10)
	require.NoError(t, err)
	assert.Equal(t, 1, result.Pruned)
	assert.Equal(t, testChainLinks, result.WorkflowExecutionsRemoved)

	for _, link := range chain {
		_, err := h.workflowState(link)
		require.ErrorIs(t, err, backend.ErrInstanceNotFound)
	}
}

func TestPruneExecutionsKeepsAnActivityADeliveredMessagePointsAt(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	root := h.finished(models.ExecutionStateCompleted, 2, h.oldFinish())

	activityRepo := h.query.ExecutionActivity

	kept, err := activityRepo.WithContext(t.Context()).Where(
		activityRepo.ExecutionID.Eq(root.id()),
		activityRepo.StepID.Eq("step-1"),
	).First()
	require.NoError(t, err)

	deliveredAt := h.base
	inbox := &models.ExecutionInboxMessage{
		ID: uuid.New(), SessionID: root.sessionID,
		ExecutionID: root.id(), TurnID: root.turnID,
		RequestID: uuid.New(), Sequence: 1,
		WorkingDirectory: testWorkspace, Message: "steer the work",
		PartsJSON: `[]`, ImagesJSON: `[]`,
		State:               models.InboxMessageStateDelivered,
		DeliveredActivityID: &kept.ID, CreatedAt: h.base,
		DeliveredAt: &deliveredAt,
	}
	require.NoError(t, h.query.ExecutionInboxMessage.WithContext(
		t.Context()).Create(inbox))

	result, err := PruneExecutions(t.Context(), h.deps(), h.cutoff(), 10)
	require.NoError(t, err)
	require.Empty(t, result.Failed)
	assert.Equal(t, 1, result.Pruned)
	// Two steps and the finishing activity, less the one a message names.
	assert.EqualValues(t, 2, result.ActivitiesDeleted)

	activities, events := h.rowCounts(root)
	assert.EqualValues(t, 1, activities)
	assert.Zero(t, events)

	again, err := PruneExecutions(t.Context(), h.deps(), h.cutoff(), 10)
	require.NoError(t, err)
	assert.Equal(t, ExecutionPruneResult{}, again,
		"the kept activity does not make the execution selectable again")

	page, err := h.store.ListExecutionMessages(t.Context(), root.sessionID,
		root.id(), session.ListExecutionInboxOptions{})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	assert.Equal(t, kept.ID, *page.Items[0].DeliveredActivityID)
}

func TestPruneExecutionsRejectsInvalidArguments(t *testing.T) {
	t.Parallel()

	h := newHarness(t)

	_, err := PruneExecutions(t.Context(), ExecutionDeps{}, h.cutoff(), 1)
	require.ErrorIs(t, err, commerr.ErrRequiredFieldNotSet)

	for _, limit := range []int{0, -1} {
		_, err = PruneExecutions(t.Context(), h.deps(), h.cutoff(), limit)
		require.ErrorIs(t, err, commerr.ErrValidationFailed)
	}
}

func TestReadsToleratePrunedWorkflowsOnlyForTerminalExecutions(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	root := h.finished(models.ExecutionStateCompleted, 1, h.oldFinish())
	chain := h.submitChain(root, 2)

	// A read repaired the pointer to the middle link, then a pass that
	// crashed removed the newest link only.
	h.pointToCurrentExecution(root, chain[1].ExecutionID)
	require.NoError(t, h.workflows.RemoveWorkflowInstance(t.Context(),
		chain[2]))
	h.assertReadable(root, models.ExecutionStateCompleted)

	// Work that may still run keeps the strict check: a missing successor
	// there is corruption.
	h.setState(root, models.ExecutionStatePaused)

	_, err := h.store.GetExecution(t.Context(), root.sessionID, root.id())
	require.ErrorIs(t, err, commerr.ErrInvalidState)
}
