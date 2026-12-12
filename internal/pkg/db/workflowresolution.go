package db

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/go-workflows/backend"
	"github.com/psyb0t/go-workflows/backend/history"
	"github.com/psyb0t/go-workflows/core"
	"github.com/psyb0t/go-workflows/workflow"
)

// WorkflowChainReader reads the state and history of one workflow execution.
// Every backend.Backend satisfies it.
type WorkflowChainReader interface {
	GetWorkflowInstanceState(
		ctx context.Context,
		instance *workflow.Instance,
	) (core.WorkflowInstanceState, error)
	GetWorkflowInstanceHistory(
		ctx context.Context,
		instance *workflow.Instance,
		lastSequenceID *int64,
	) ([]*history.Event, error)
}

// WorkflowChain is the run of executions one workflow instance produced
// through continue-as-new handoffs.
type WorkflowChain struct {
	// Executions lists every execution storage still holds, oldest first.
	Executions []*workflow.Instance
	// State is the state of the last entry of Executions.
	State core.WorkflowInstanceState
	// Truncated reports that the last entry names a successor storage no
	// longer holds, so the chain is cut and State is ContinuedAsNew.
	Truncated bool
}

// Current returns the execution a finished chain ends in.
func (c *WorkflowChain) Current() *workflow.Instance {
	return c.Executions[len(c.Executions)-1]
}

// FollowWorkflowChain walks the committed handoffs from instance. The first
// execution must exist. A later one that storage no longer holds ends the
// walk with Truncated set, so a caller can still act on the part that is
// left.
func FollowWorkflowChain(
	ctx context.Context,
	storage WorkflowChainReader,
	instance *workflow.Instance,
) (*WorkflowChain, error) {
	current := *instance
	chain := &WorkflowChain{}

	for depth := 0; depth <= WorkflowContinuationLimit; depth++ {
		state, err := storage.GetWorkflowInstanceState(ctx, &current)
		if err != nil {
			if depth > 0 && errors.Is(err, backend.ErrInstanceNotFound) {
				chain.Truncated = true

				return chain, nil
			}

			return nil, ctxerrors.Wrap(err, "read current workflow execution")
		}

		link := current
		chain.Executions = append(chain.Executions, &link)
		chain.State = state

		if state != core.WorkflowInstanceStateContinuedAsNew {
			return chain, nil
		}

		if depth == WorkflowContinuationLimit {
			break
		}

		events, err := storage.GetWorkflowInstanceHistory(ctx, &current, nil)
		if err != nil {
			return nil, ctxerrors.Wrap(err,
				"read workflow continuation history")
		}

		next, err := continuedWorkflowExecution(events)
		if err != nil {
			return nil, err
		}

		current.ExecutionID = next
	}

	return nil, ctxerrors.Wrapf(commerr.ErrInvalidState,
		"workflow continuation chain exceeds %d handoffs",
		WorkflowContinuationLimit)
}

// ResolveWorkflowExecution follows committed handoffs. A missing successor
// is corruption, never permission to submit the initial workflow again.
func ResolveWorkflowExecution(
	ctx context.Context,
	storage backend.Backend,
	instance *workflow.Instance,
) (*workflow.Instance, error) {
	chain, err := FollowWorkflowChain(ctx, storage, instance)
	if err != nil {
		return nil, err
	}

	if chain.Truncated {
		return nil, ctxerrors.Wrap(commerr.ErrInvalidState,
			"workflow continuation successor unavailable")
	}

	return chain.Current(), nil
}

func continuedWorkflowExecution(events []*history.Event) (string, error) {
	for _, event := range events {
		if event.Type != history.EventType_WorkflowExecutionContinuedAsNew {
			continue
		}

		value := event.Attributes

		attributes, ok := value.(*history.ExecutionContinuedAsNewAttributes)
		if ok && attributes != nil {
			id, err := uuid.Parse(attributes.ContinuedExecutionID)
			if err == nil && id != uuid.Nil {
				return attributes.ContinuedExecutionID, nil
			}
		}

		break
	}

	return "", ctxerrors.Wrap(commerr.ErrInvalidState,
		"workflow continuation has no valid successor")
}
