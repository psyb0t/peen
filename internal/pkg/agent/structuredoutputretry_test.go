package agent

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/psyb0t/elelem"
	"github.com/psyb0t/elelem/elelemtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStructuredOutputRetryShowsTheRejectedAnswer(t *testing.T) {
	t.Parallel()

	const rejected = `{"answer":"wrong"}`

	driver := elelemtest.NewScriptedDriver(
		elelemtest.Text("ordinary final text"),
		elelemtest.Text(rejected),
		elelemtest.Text(`{"answer":7}`),
	)
	base := newNativeRunnerFixtureWithOptions(t, driver,
		func(*RuntimeOptions) {})

	result, err := base.runtime.RunMessage(t.Context(), MessageRequest{
		Message:      "produce the requested answer",
		OutputSchema: json.RawMessage(testOutputSchema),
	}, uuid.New(), nil)
	require.NoError(t, err)
	assert.JSONEq(t, `{"answer":7}`, string(result.Output))

	requests := driver.Requests()
	require.Len(t, requests, 3)

	retry := requests[2].Messages
	require.GreaterOrEqual(t, len(retry), 2)

	rejectedAt := -1

	for index, message := range retry {
		if message.Role == elelem.RoleAssistant &&
			message.Text() == rejected {
			rejectedAt = index
		}
	}

	require.GreaterOrEqual(t, rejectedAt, 0,
		"the retry request must carry the rejected answer")
	assert.Equal(t, elelem.RoleUser, retry[len(retry)-1].Role,
		"the correction note follows the rejected answer")
	assert.Less(t, rejectedAt, len(retry)-1)
}
