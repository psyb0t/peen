package agent

import (
	"context"
)

func (e *workflowExecution) deliverToolPhase(
	ctx context.Context,
	input workflowToolPhaseInput,
	result workflowActivityResult[workflowToolPhaseState],
) (workflowActivityResult[workflowToolPhaseState], error) {
	if e.options.AfterToolPhase == nil {
		return result, nil
	}

	return deliverCommittedWorkflowResult(ctx, e, input.Tool.Round.Execution,
		result,
		func(ctx context.Context, output workflowToolPhaseState) error {
			return e.options.AfterToolPhase(ctx, input, output)
		})
}
