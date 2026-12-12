package agent

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/psyb0t/elelem/elelemtest"
	"github.com/psyb0t/peen/internal/pkg/contentblob"
	api "github.com/psyb0t/peen/internal/pkg/http/api"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	longReplyLine         = "a long reply line the model wrote in full\n"
	longReplyRepeats      = 300
	compactedSizeFraction = 4
)

// A turn's model run is written through the production audit path with its
// response messages compacted, and the model run listing the REST API serves
// returns the reply whole.
func TestModelRunListingServesCompactedResponseMessagesWhole(t *testing.T) {
	t.Parallel()

	reply := strings.Repeat(longReplyLine, longReplyRepeats)
	fixture := newRuntimeFixture(t,
		elelemtest.NewScriptedDriver(elelemtest.Text(reply)))

	turn, err := fixture.runtime.Run(t.Context(), TurnRequest{
		Message:   "answer at length",
		Workspace: fixture.workspace,
	})
	require.NoError(t, err)

	var stored string

	require.NoError(t, fixture.handle.SQLDB().QueryRowContext(t.Context(),
		"SELECT response_messages_json FROM model_runs WHERE session_id = ?",
		turn.SessionID.String()).Scan(&stored))
	assert.True(t, contentblob.IsCompacted([]byte(stored)))
	assert.Less(t, len(stored), len(reply)/compactedSizeFraction)

	page, err := fixture.runtime.ListSessionModelRuns(t.Context(),
		api.ListSessionModelRunsParams{XSessionID: turn.SessionID})
	require.NoError(t, err)
	require.Len(t, page.ModelRuns, 1)

	encoded, err := json.Marshal(page.ModelRuns[0].ResponseMessages)
	require.NoError(t, err)

	assert.Contains(t, string(encoded), strings.ReplaceAll(reply, "\n", `\n`))
}
