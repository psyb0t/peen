package retention

import (
	"testing"

	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/go-workflows/backend"
	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The runner over the production operations prunes an old execution of a real
// peen.db and workflows.db, leaves a recent one, and counts both.
func TestRunnerPassPrunesOverRealStorage(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	old := h.finished(models.ExecutionStateCompleted, testStepCount,
		h.oldFinish())
	recent := h.finished(models.ExecutionStateCompleted, testStepCount,
		h.recentFinish())
	chain := h.submitChain(old, testChainLinks)

	oldActivities, oldEvents := h.rowCounts(old)
	recentActivities, recentEvents := h.rowCounts(recent)
	require.Positive(t, oldActivities)
	require.Positive(t, oldEvents)
	require.Positive(t, recentActivities)

	operations, err := NewOperations(h.handle, h.store)
	require.NoError(t, err)

	fixture := newRunnerFixture(t, operations, nil)
	fixture.clock.now = h.cutoff().Add(runnerTestRetention)

	summary := fixture.runner.Pass(t.Context())

	assert.Empty(t, summary.FailedSteps)
	assert.Equal(t, 1, summary.Executions)
	assert.Equal(t, testChainLinks+1, summary.WorkflowExecutions)
	assert.Equal(t, oldActivities, summary.Activities)
	assert.Equal(t, oldEvents, summary.Events)

	activities, events := h.rowCounts(old)
	assert.Zero(t, activities)
	assert.Zero(t, events)

	for _, instance := range chain {
		_, err := h.workflowState(instance)
		require.ErrorIs(t, err, backend.ErrInstanceNotFound)
	}

	keptActivities, keptEvents := h.rowCounts(recent)
	assert.Equal(t, recentActivities, keptActivities)
	assert.Equal(t, recentEvents, keptEvents)

	h.assertReadable(old, models.ExecutionStateCompleted)
	h.assertReadable(recent, models.ExecutionStateCompleted)

	assert.Equal(t, map[string]float64{
		"execution":         1,
		"workflowExecution": float64(testChainLinks + 1),
		"activity":          float64(oldActivities),
		"event":             float64(oldEvents),
	}, retentionCounters(t, fixture.metrics))
}

func TestRunnerPassWithZeroRetentionKeepsEveryExecution(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	old := h.finished(models.ExecutionStateCompleted, testStepCount,
		h.oldFinish())
	activities, events := h.rowCounts(old)

	operations, err := NewOperations(h.handle, h.store)
	require.NoError(t, err)

	fixture := newRunnerFixture(t, operations,
		func(options *RunnerOptions) { options.Retention = 0 })
	fixture.clock.now = h.cutoff().Add(1000 * runnerTestRetention)

	summary := fixture.runner.Pass(t.Context())

	assert.Zero(t, summary.Executions)

	keptActivities, keptEvents := h.rowCounts(old)
	assert.Equal(t, activities, keptActivities)
	assert.Equal(t, events, keptEvents)
}

func TestNewOperationsWithoutWorkflowStorageSkipsTheSweepAndItsVacuum(
	t *testing.T,
) {
	t.Parallel()

	h := newHarness(t)
	h.handle.Workflows = nil

	// The handle closes the workflow storage the harness opened.
	t.Cleanup(func() { h.handle.Workflows = h.workflows })

	operations, err := NewOperations(h.handle, h.store)
	require.NoError(t, err)

	assert.Nil(t, operations.SweepBlobs)
	require.Len(t, operations.Vacuum, 1)
	assert.Equal(t, "sessions", operations.Vacuum[0].Name)
	assert.NotNil(t, operations.PruneExecutions)
}

func TestNewOperationsRefusesAMissingHandle(t *testing.T) {
	t.Parallel()

	_, err := NewOperations(nil, nil)

	require.ErrorIs(t, err, commerr.ErrRequiredFieldNotSet)
}
