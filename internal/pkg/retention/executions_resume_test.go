package retention

import (
	"testing"

	"github.com/google/uuid"
	"github.com/psyb0t/go-workflows/backend"
	"github.com/psyb0t/go-workflows/core"
	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A root can finish while a child is still unfinished, and a stop then
// pauses the child alone. Retention judges each execution by its own state,
// so the root's data goes and the child keeps all of its own and resumes.
func TestPruneExecutionsKeepsAPausedChildOfACompletedRootResumable(
	t *testing.T,
) {
	t.Parallel()

	h := newHarness(t)
	root := h.newRoot()
	child := h.newChild(root)

	h.runSteps(root, 1)
	h.runSteps(child, 2)
	h.finish(root, models.ExecutionStateCompleted, h.oldFinish())

	changed, err := h.store.PauseExecution(t.Context(), root.sessionID,
		root.id(), "user stopped the work")
	require.NoError(t, err)
	require.Equal(t, []uuid.UUID{child.id()}, changed,
		"the finished root keeps its terminal state")

	rootChain := h.submitChain(root, 1)
	h.submitWaiting(child)

	childActivities, childEvents := h.rowCounts(child)
	require.Positive(t, childActivities)

	result, err := PruneExecutions(t.Context(), h.deps(), h.cutoff(), 10)
	require.NoError(t, err)
	assert.Equal(t, 1, result.Pruned)
	assert.Empty(t, result.Failed)
	assert.Empty(t, result.Skipped)

	for _, link := range rootChain {
		_, err := h.workflowState(link)
		require.ErrorIs(t, err, backend.ErrInstanceNotFound)
	}

	gotActivities, gotEvents := h.rowCounts(child)
	assert.Equal(t, childActivities, gotActivities)
	assert.Equal(t, childEvents, gotEvents)

	state, err := h.workflowState(child.initialInstance())
	require.NoError(t, err)
	assert.Equal(t, core.WorkflowInstanceStateActive, state,
		"the paused child's workflow is untouched")

	storedChild, err := h.store.GetExecution(t.Context(), child.sessionID,
		child.id())
	require.NoError(t, err)
	assert.Equal(t, models.ExecutionStatePaused, storedChild.State)

	h.assertReadable(root, models.ExecutionStateCompleted)

	// The explicit resume reaches the child through the pruned root.
	changed, err = h.store.ResumeExecution(t.Context(), root.sessionID,
		root.id())
	require.NoError(t, err)
	require.Equal(t, []uuid.UUID{child.id()}, changed)

	resumed, err := h.store.GetExecution(t.Context(), child.sessionID,
		child.id())
	require.NoError(t, err)
	assert.Equal(t, models.ExecutionStateRunning, resumed.State)

	// The resumed child carries on from its kept steps and finishes.
	h.runStepsFrom(child, 2, 1)
	h.finish(child, models.ExecutionStateCompleted, h.oldFinish())
	h.release(child)

	again, err := PruneExecutions(t.Context(), h.deps(), h.cutoff(), 10)
	require.NoError(t, err)
	assert.Equal(t, 1, again.Pruned)

	activities, events := h.rowCounts(child)
	assert.Zero(t, activities+events)
	h.assertReadable(child, models.ExecutionStateCompleted)
}

// A terminal child under a root that still runs is pruned on its own: no
// reader in the running root needs the child's activities or events.
func TestPruneExecutionsPrunesATerminalChildUnderARunningRoot(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	root := h.newRoot()
	child := h.newChild(root)

	h.runSteps(root, 1)
	h.runSteps(child, 1)
	h.finish(child, models.ExecutionStateCompleted, h.oldFinish())

	rootActivities, rootEvents := h.rowCounts(root)

	result, err := PruneExecutions(t.Context(), h.deps(), h.cutoff(), 10)
	require.NoError(t, err)
	assert.Equal(t, 1, result.Pruned)

	activities, events := h.rowCounts(child)
	assert.Zero(t, activities+events)

	gotActivities, gotEvents := h.rowCounts(root)
	assert.Equal(t, rootActivities, gotActivities)
	assert.Equal(t, rootEvents, gotEvents)

	// The running root still takes its next step.
	h.runStepsFrom(root, 1, 1)
}
