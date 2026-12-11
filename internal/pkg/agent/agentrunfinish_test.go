package agent

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A run that ends releases its context, so nothing derived from it outlives
// the run.
func TestAgentRunRegistryFinishReleasesTheRunContext(t *testing.T) {
	t.Parallel()

	registry, err := NewAgentRunRegistry(uuid.New(), nil, AgentRunLimits{})
	require.NoError(t, err)

	run, runCtx, err := registry.Start(t.Context(), StartAgentRunInput{
		Name:       "child",
		Definition: AgentRunDefinitionStored,
		Depth:      1,
	})
	require.NoError(t, err)
	require.NoError(t, runCtx.Err())

	registry.Finish(context.Background(), run,
		AgentRunResult{State: AgentRunStateCompleted})

	assert.ErrorIs(t, runCtx.Err(), context.Canceled)
}
