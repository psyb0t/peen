package agent

import (
	"context"
	"testing"

	"github.com/psyb0t/elelem"
	"github.com/psyb0t/elelem/elelemtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Two calls in one round match the same rule, and the later one leaves the
// rule to the earlier one. A hook that denies the earlier call must not make
// the round go without the rule.
func TestScopedRuleIsDeliveredWhenTheClaimingCallWasDenied(t *testing.T) {
	driver := elelemtest.NewScriptedDriver(
		twoToolCalls(
			elelem.ToolCallDelta{
				ID: "read-main", Name: toolNameReadFile,
				Arguments: runtimeToolArguments(t, "main.go"),
			},
			elelem.ToolCallDelta{
				Index: 1, ID: "read-util", Name: toolNameReadFile,
				Arguments: runtimeToolArguments(t, "pkg/util.go"),
			},
		),
		elelemtest.Text("done"),
	)
	fixture := newRuntimeFixture(t, driver)
	writeScopedRuleWorkspace(t, fixture.workspace)
	writeChildHarnessHooks(t, fixture, `version: 1
preReadFile:
  - name: deny-main
    match:
      path: "main.go"
    actions:
      - type: deny
        reason: not this file yet
`)

	_, err := fixture.runtime.Run(context.Background(), TurnRequest{
		Message:   "read the files",
		Workspace: fixture.workspace,
	})
	require.NoError(t, err)

	requests := driver.Requests()
	require.Len(t, requests, 2)

	assert.Equal(t, 1, ruleBlockCount(requests[1].Messages),
		"the round still receives the rule once")
}
