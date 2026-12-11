package agent

import (
	"testing"

	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/elelem/elelemtest"
	"github.com/psyb0t/go-workflows/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A failure of Peen's own work in the model activity, such as a missing image
// blob, is not the provider's answer, even when it wraps the same sentinel.
// The same sentinel is a refusal when the provider call returned it.
func TestOnlyProviderCallFailuresAreProviderRefusals(t *testing.T) {
	t.Parallel()

	for _, sentinel := range []error{
		commerr.ErrNotFound, commerr.ErrValidationFailed,
		commerr.ErrInvalidArgument,
	} {
		local := ctxerrors.Wrap(sentinel, "resolve image reference")

		assert.False(t, isProviderRefusal(local), sentinel.Error())
		assert.Equal(t, local, permanentModelFailure(local))
		assert.True(t, workflow.CanRetry(permanentModelFailure(local)))

		called := ctxerrors.Wrap(markProviderCall(sentinel), "model round")

		assert.True(t, isProviderRefusal(called), sentinel.Error())
		assert.False(t, workflow.CanRetry(permanentModelFailure(called)))
	}

	assert.NoError(t, markProviderCall(nil))
}

func TestProviderNotFoundIsTaggedWhereTheRequestRuns(t *testing.T) {
	t.Parallel()

	driver := elelemtest.NewScriptedDriver(
		elelemtest.Turn{Err: commerr.ErrNotFound},
	)
	fixture := newExecutionLoopFixture(t, driver, true)

	request, saved, err := workflowModelRequest(
		fixture.base.runtime.models,
		workflowRoundInput{Execution: fixture.input},
	)
	require.NoError(t, err)

	_, err = workflowRunModelRequest(t.Context(), request, saved)
	require.ErrorIs(t, err, commerr.ErrNotFound)

	var call *providerCallError

	require.ErrorAs(t, err, &call)
	assert.True(t, isProviderRefusal(err))
}

func TestProviderReplayTagsTheProviderFailure(t *testing.T) {
	t.Parallel()

	driver := elelemtest.NewScriptedDriver(
		elelemtest.Turn{Err: commerr.ErrNotFound},
	)
	fixture := newExecutionLoopFixture(t, driver, true)

	request, _, err := workflowModelRequest(
		fixture.base.runtime.models,
		workflowRoundInput{Execution: fixture.input},
	)
	require.NoError(t, err)

	_, err = runProviderReplay(t.Context(), request, 0, nil, nil)
	require.ErrorIs(t, err, commerr.ErrNotFound)

	var call *providerCallError

	require.ErrorAs(t, err, &call)
	assert.True(t, isProviderRefusal(err))
}
