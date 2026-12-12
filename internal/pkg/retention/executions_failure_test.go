package retention

import (
	"context"
	"errors"
	"testing"

	"github.com/psyb0t/go-workflows/backend"
	"github.com/psyb0t/go-workflows/core"
	"github.com/psyb0t/go-workflows/workflow"
	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/psyb0t/peen/internal/pkg/db/repositories"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var errInjected = errors.New("injected workflow storage failure")

// faultyWorkflows fails the reads or removals of one instance.
type faultyWorkflows struct {
	WorkflowBackend
	instanceID   string
	failRemoval  bool
	failState    bool
	onRemoveCall func()
}

func (f faultyWorkflows) GetWorkflowInstanceState(
	ctx context.Context,
	instance *workflow.Instance,
) (core.WorkflowInstanceState, error) {
	if f.failState && instance.InstanceID == f.instanceID {
		return core.WorkflowInstanceStateActive, errInjected
	}

	return f.WorkflowBackend.GetWorkflowInstanceState(ctx, instance)
}

func (f faultyWorkflows) RemoveWorkflowInstance(
	ctx context.Context,
	instance *workflow.Instance,
) error {
	if f.onRemoveCall != nil {
		f.onRemoveCall()
	}

	if f.failRemoval && instance.InstanceID == f.instanceID {
		return errInjected
	}

	return f.WorkflowBackend.RemoveWorkflowInstance(ctx, instance)
}

func TestPruneExecutionsReportsAnActiveWorkflowAndSelectsItAgain(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	root := h.finished(models.ExecutionStateCompleted, 2, h.oldFinish())
	h.submitWaiting(root)

	activities, events := h.rowCounts(root)

	result, err := PruneExecutions(t.Context(), h.deps(), h.cutoff(), 10)
	require.NoError(t, err)

	assert.Zero(t, result.Pruned)
	assert.Zero(t, result.WorkflowExecutionsRemoved)
	assert.Empty(t, result.Failed)
	require.Equal(t, []ExecutionSkip{{
		SessionID: root.sessionID, ExecutionID: root.id(),
		Reason: ExecutionSkipWorkflowActive,
	}}, result.Skipped)

	gotActivities, gotEvents := h.rowCounts(root)
	assert.Equal(t, activities, gotActivities)
	assert.Equal(t, events, gotEvents)

	state, err := h.workflowState(root.initialInstance())
	require.NoError(t, err)
	assert.Equal(t, core.WorkflowInstanceStateActive, state,
		"an active instance is never forced")

	h.release(root)

	result, err = PruneExecutions(t.Context(), h.deps(), h.cutoff(), 10)
	require.NoError(t, err)
	assert.Equal(t, 1, result.Pruned)
	assert.Empty(t, result.Skipped)

	_, err = h.workflowState(root.initialInstance())
	require.ErrorIs(t, err, backend.ErrInstanceNotFound)
}

func TestPruneExecutionsContinuesPastAFailingExecution(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		fault func(instanceID string) faultyWorkflows
	}{
		{
			name: "removal",
			fault: func(id string) faultyWorkflows {
				return faultyWorkflows{instanceID: id, failRemoval: true}
			},
		},
		{
			name: "state read",
			fault: func(id string) faultyWorkflows {
				return faultyWorkflows{instanceID: id, failState: true}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			first := h.finished(models.ExecutionStateCompleted, 1,
				h.oldFinish())
			broken := h.finished(models.ExecutionStateFailed, 1,
				h.oldFinish())
			last := h.finished(models.ExecutionStateCancelled, 1,
				h.oldFinish())

			for _, root := range []seeded{first, broken, last} {
				h.submitChain(root, 1)
			}

			fault := tc.fault(broken.instanceID())
			fault.WorkflowBackend = h.workflows
			deps := ExecutionDeps{Database: h.handle.GormDB, Workflows: fault}

			brokenActivities, brokenEvents := h.rowCounts(broken)

			result, err := PruneExecutions(t.Context(), deps, h.cutoff(), 10)
			require.NoError(t, err)

			assert.Equal(t, 2, result.Pruned)
			assert.Empty(t, result.Skipped)
			require.Len(t, result.Failed, 1)
			assert.Equal(t, broken.id(), result.Failed[0].ExecutionID)
			assert.Equal(t, broken.sessionID, result.Failed[0].SessionID)
			require.ErrorIs(t, result.Failed[0].Err, errInjected)

			for _, root := range []seeded{first, last} {
				activities, events := h.rowCounts(root)
				assert.Zero(t, activities+events)
			}

			activities, events := h.rowCounts(broken)
			assert.Equal(t, brokenActivities, activities)
			assert.Equal(t, brokenEvents, events, "rows stay while the "+
				"workflow rows could not be removed")

			// The failed execution is selected again and finishes once
			// storage works.
			retry, err := PruneExecutions(t.Context(), h.deps(),
				h.cutoff(), 10)
			require.NoError(t, err)
			assert.Equal(t, 1, retry.Pruned)
			assert.Empty(t, retry.Failed)
		})
	}
}

func TestPruneExecutionsPagesPastAnExecutionItCannotPrune(t *testing.T) {
	t.Parallel()

	h := newHarness(t)

	const total = 5

	roots := make([]seeded, 0, total)

	for range total {
		root := h.finished(models.ExecutionStateCompleted, 1, h.oldFinish())
		h.submitChain(root, 1)

		roots = append(roots, root)
	}

	// The oldest created row fails every pass, so only a cursor keeps it
	// from filling the front of every page.
	oldest, err := h.query.Execution.WithContext(t.Context()).
		Order(h.query.Execution.CreatedAt, h.query.Execution.ID).First()
	require.NoError(t, err)

	fault := faultyWorkflows{
		WorkflowBackend: h.workflows, failRemoval: true,
		instanceID: oldest.SessionID.String() + "/" + oldest.ID.String(),
	}
	pruner := executionPruner{
		query: repositories.Use(h.handle.GormDB), workflows: fault,
		pageSize: 2,
	}

	var result ExecutionPruneResult

	require.NoError(t, pruner.run(t.Context(), h.cutoff(), total, &result))

	assert.Equal(t, total-1, result.Pruned)
	require.Len(t, result.Failed, 1)
	assert.Equal(t, oldest.ID, result.Failed[0].ExecutionID)

	for _, root := range roots {
		activities, events := h.rowCounts(root)
		if root.id() == oldest.ID {
			assert.Positive(t, activities)

			continue
		}

		assert.Zero(t, activities+events)
	}
}

func TestPruneExecutionsStopsOnACancelledContext(t *testing.T) {
	t.Parallel()

	t.Run("before the pass", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		root := h.finished(models.ExecutionStateCompleted, 1, h.oldFinish())

		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		result, err := PruneExecutions(ctx, h.deps(), h.cutoff(), 10)
		require.ErrorIs(t, err, context.Canceled)
		assert.Equal(t, ExecutionPruneResult{}, result)

		activities, events := h.rowCounts(root)
		assert.Positive(t, activities)
		assert.Positive(t, events)
	})

	t.Run("during the pass", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		first := h.finished(models.ExecutionStateCompleted, 1, h.oldFinish())
		second := h.finished(models.ExecutionStateCompleted, 1, h.oldFinish())

		for _, root := range []seeded{first, second} {
			h.submitChain(root, 1)
		}

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		fault := faultyWorkflows{
			WorkflowBackend: h.workflows, onRemoveCall: cancel,
		}
		deps := ExecutionDeps{Database: h.handle.GormDB, Workflows: fault}

		result, err := PruneExecutions(ctx, deps, h.cutoff(), 10)
		require.ErrorIs(t, err, context.Canceled)
		assert.Zero(t, result.Pruned)
		assert.Empty(t, result.Failed, "a cancelled pass is not a failure")

		// Nothing was lost: a pass with a live context finishes the work.
		rest, err := PruneExecutions(t.Context(), h.deps(), h.cutoff(), 10)
		require.NoError(t, err)
		assert.Equal(t, 2, rest.Pruned)
	})
}
