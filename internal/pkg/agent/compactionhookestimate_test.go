package agent

import (
	"context"
	"testing"

	"github.com/psyb0t/elelem/elelemtest"
	"github.com/psyb0t/peen/internal/pkg/harness"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Both compaction hooks report the size of the request that went over the
// budget, not the size of a candidate the compactor counted along the way or
// of the request after the summary replaced its prefix.
func TestCompactionHooksReportTheSizeThatWentOverBudget(t *testing.T) {
	driver := elelemtest.NewScriptedDriver(
		compactionScriptedTurns(compactionTurnsBeforeFirstTrigger + 1)...,
	).WithTokenCounter(compactionTokenCounter{
		perMessage: compactionTestTokensPerMessage,
	})
	fixture := newStandardCompactionFixture(t, driver)
	stub := newCompactionSummarizeStub(compactionScenarioSummaryText)
	fixture.runtime.compactionOptions.Summarize = stub.summarize

	payloads := make(map[harness.HookEvent]compactionHookPayload, 2)
	fixture.runtime.compactionOptions.Hook = func(
		_ context.Context,
		event harness.HookEvent,
		payload compactionHookPayload,
	) error {
		payloads[event] = payload

		return nil
	}

	_, _ = runCompactionTurns(
		t,
		fixture,
		nil,
		1,
		compactionTurnsBeforeFirstTrigger+1,
	)

	pre, post := payloads[harness.HookEventPreCompact],
		payloads[harness.HookEventPostCompact]
	require.NotZero(t, pre.BudgetTokens)
	assert.Greater(t, pre.EstimatedTokens, pre.BudgetTokens)
	assert.Equal(t, pre.EstimatedTokens, post.EstimatedTokens)
}
