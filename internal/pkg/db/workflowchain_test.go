package db

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/go-workflows/backend"
	"github.com/psyb0t/go-workflows/backend/history"
	"github.com/psyb0t/go-workflows/core"
	"github.com/psyb0t/go-workflows/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// chainStorage serves a fixed run of executions: every one but the last has
// continued as new into the next. Executions in missing are not found.
type chainStorage struct {
	executions []string
	last       core.WorkflowInstanceState
	missing    map[string]bool
}

func (s *chainStorage) index(executionID string) int {
	for index, candidate := range s.executions {
		if candidate == executionID {
			return index
		}
	}

	return -1
}

func (s *chainStorage) GetWorkflowInstanceState(
	_ context.Context,
	instance *workflow.Instance,
) (core.WorkflowInstanceState, error) {
	index := s.index(instance.ExecutionID)
	if index < 0 || s.missing[instance.ExecutionID] {
		return core.WorkflowInstanceStateActive,
			backend.ErrInstanceNotFound
	}

	if index < len(s.executions)-1 {
		return core.WorkflowInstanceStateContinuedAsNew, nil
	}

	return s.last, nil
}

func (s *chainStorage) GetWorkflowInstanceHistory(
	_ context.Context,
	instance *workflow.Instance,
	_ *int64,
) ([]*history.Event, error) {
	index := s.index(instance.ExecutionID)

	return []*history.Event{{
		Type: history.EventType_WorkflowExecutionContinuedAsNew,
		Attributes: &history.ExecutionContinuedAsNewAttributes{
			ContinuedExecutionID: s.executions[index+1],
		},
	}}, nil
}

func newChainStorage(
	links int,
	last core.WorkflowInstanceState,
) *chainStorage {
	storage := &chainStorage{last: last, missing: map[string]bool{}}
	for range links + 1 {
		storage.executions = append(storage.executions, uuid.NewString())
	}

	return storage
}

func TestFollowWorkflowChainListsEveryExecutionOldestFirst(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		links int
		last  core.WorkflowInstanceState
	}{
		{name: "single finished", last: core.WorkflowInstanceStateFinished},
		{
			name: "single active", last: core.WorkflowInstanceStateActive,
		},
		{
			name: "several links", links: 4,
			last: core.WorkflowInstanceStateFinished,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			storage := newChainStorage(tc.links, tc.last)
			chain, err := FollowWorkflowChain(t.Context(), storage,
				&workflow.Instance{
					InstanceID: "instance", ExecutionID: storage.executions[0],
				})
			require.NoError(t, err)

			assert.False(t, chain.Truncated)
			assert.Equal(t, tc.last, chain.State)
			require.Len(t, chain.Executions, tc.links+1)

			for index, link := range chain.Executions {
				assert.Equal(t, "instance", link.InstanceID)
				assert.Equal(t, storage.executions[index], link.ExecutionID)
			}

			assert.Equal(t, storage.executions[tc.links],
				chain.Current().ExecutionID)
		})
	}
}

func TestFollowWorkflowChainEndsAtAMissingSuccessor(t *testing.T) {
	t.Parallel()

	storage := newChainStorage(3, core.WorkflowInstanceStateFinished)
	storage.missing[storage.executions[2]] = true

	chain, err := FollowWorkflowChain(t.Context(), storage,
		&workflow.Instance{
			InstanceID: "instance", ExecutionID: storage.executions[0],
		})
	require.NoError(t, err)

	assert.True(t, chain.Truncated)
	assert.Equal(t, core.WorkflowInstanceStateContinuedAsNew, chain.State)
	require.Len(t, chain.Executions, 2)
	assert.Equal(t, storage.executions[1], chain.Current().ExecutionID)

	_, err = ResolveWorkflowExecution(t.Context(), &resolveOnly{chainStorage: storage},
		&workflow.Instance{
			InstanceID: "instance", ExecutionID: storage.executions[0],
		})
	require.ErrorIs(t, err, commerr.ErrInvalidState,
		"resolving still treats the missing successor as corruption")
}

func TestFollowWorkflowChainFailsWhenTheFirstExecutionIsMissing(t *testing.T) {
	t.Parallel()

	storage := newChainStorage(1, core.WorkflowInstanceStateFinished)
	storage.missing[storage.executions[0]] = true

	chain, err := FollowWorkflowChain(t.Context(), storage,
		&workflow.Instance{
			InstanceID: "instance", ExecutionID: storage.executions[0],
		})
	require.ErrorIs(t, err, backend.ErrInstanceNotFound)
	assert.Nil(t, chain)
}

// resolveOnly lets the chain storage stand in for a full backend.
type resolveOnly struct {
	backend.Backend
	*chainStorage
}

func (r *resolveOnly) GetWorkflowInstanceState(
	ctx context.Context,
	instance *workflow.Instance,
) (core.WorkflowInstanceState, error) {
	return r.chainStorage.GetWorkflowInstanceState(ctx, instance)
}

func (r *resolveOnly) GetWorkflowInstanceHistory(
	ctx context.Context,
	instance *workflow.Instance,
	after *int64,
) ([]*history.Event, error) {
	return r.chainStorage.GetWorkflowInstanceHistory(ctx, instance, after)
}
