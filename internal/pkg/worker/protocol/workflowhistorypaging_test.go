package protocol

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/psyb0t/go-workflows/backend/history"
	"github.com/psyb0t/go-workflows/diag"
	"github.com/psyb0t/go-workflows/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// historyReadCounter counts how often the controller loads history from
// storage.
type historyReadCounter struct {
	diag.Backend

	reads atomic.Int64
}

func (b *historyReadCounter) GetWorkflowInstanceHistory(
	ctx context.Context,
	instance *workflow.Instance,
	lastSequenceID *int64,
) ([]*history.Event, error) {
	b.reads.Add(1)

	return b.Backend.GetWorkflowInstanceHistory(ctx, instance, lastSequenceID)
}

// Each page of one read used to load every remaining event from storage again,
// so a history of N pages cost N reads that shrank by one page each. One read
// loop now loads the history once.
func TestWorkflowHistoryPagesLoadStorageOnce(t *testing.T) {
	t.Parallel()

	fixture := newWorkflowRPCFixture(t)
	fixture.controller.workflows.historyPageBytes = testHistoryPageBytes

	instance := runGrowingWorkflow(t, fixture)

	stored, err := fixture.storage.GetWorkflowInstanceHistory(
		t.Context(), instance, nil,
	)
	require.NoError(t, err)

	counter := &historyReadCounter{
		Backend: fixture.controller.workflows.backend,
	}
	fixture.controller.workflows.backend = counter

	remote, err := fixture.remote.GetWorkflowInstanceHistory(
		t.Context(), instance, nil,
	)
	require.NoError(t, err)
	require.Len(t, remote, len(stored))

	assert.Equal(t, int64(1), counter.reads.Load(),
		"a multi-page read must load storage once")

	// A read that begins again must see the history as it is now, not the
	// snapshot the finished read held.
	again, err := fixture.remote.GetWorkflowInstanceHistory(
		t.Context(), instance, nil,
	)
	require.NoError(t, err)
	require.Len(t, again, len(stored))
	assert.Equal(t, int64(2), counter.reads.Load())
}

// A request that does not continue where the last page stopped never reads
// the held tail.
func TestWorkflowHistoryTailIsUsedOnlyByTheContinuingRequest(t *testing.T) {
	t.Parallel()

	fixture := newWorkflowRPCFixture(t)
	fixture.controller.workflows.historyPageBytes = testHistoryPageBytes

	instance := runGrowingWorkflow(t, fixture)

	counter := &historyReadCounter{
		Backend: fixture.controller.workflows.backend,
	}
	fixture.controller.workflows.backend = counter

	first, err := workflowCall[workflowHistoryPage](
		t.Context(), fixture.remote, workflowRequest{
			Operation: workflowGetHistory, Instance: instance,
		},
	)
	require.NoError(t, err)
	require.True(t, first.More)

	// Asking for the same first page again is not a continuation.
	repeat, err := workflowCall[workflowHistoryPage](
		t.Context(), fixture.remote, workflowRequest{
			Operation: workflowGetHistory, Instance: instance,
		},
	)
	require.NoError(t, err)
	assert.Equal(t, len(first.Events), len(repeat.Events))
	assert.Equal(t, int64(2), counter.reads.Load())

	// A continuation from a cursor other than the held one reads storage.
	elsewhere := first.Events[0].SequenceID

	_, err = workflowCall[workflowHistoryPage](
		t.Context(), fixture.remote, workflowRequest{
			Operation: workflowGetHistory, Instance: instance,
			LastSequenceID: &elsewhere,
		},
	)
	require.NoError(t, err)
	assert.Equal(t, int64(3), counter.reads.Load())
}
