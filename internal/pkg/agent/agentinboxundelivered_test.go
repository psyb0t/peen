package agent

import (
	"testing"

	"github.com/psyb0t/elelem"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A round drains the queue before its start hook records the messages. A run
// that ends in that window still owes its senders an undelivered record.
func TestAgentInboxCloseReportsMessagesDrainedBeforeTheirCheckpoint(
	t *testing.T,
) {
	t.Parallel()

	fixture := inboxTestFixture(t)
	sessionID, turnID := inboxSession(t, fixture)
	run, ctx := startInboxRun(t, fixture, sessionID, turnID, "child", nil)

	require.NoError(t, run.inbox.deliver(ctx, "first"))
	require.NoError(t, run.inbox.deliver(ctx, "second"))

	drained, err := elelem.NewUserMessageQueue(defaultMaxQueuedUserMessages)
	require.NoError(t, err)

	run.inbox.queue = drained

	assert.Len(t, run.inbox.unreadAcceptanceIDs(), 2)
	assert.Equal(t, []string{"first", "second"}, run.inbox.close())
}

func TestAgentInboxCloseReportsNothingOnceMessagesAreCheckpointed(
	t *testing.T,
) {
	t.Parallel()

	fixture := inboxTestFixture(t)
	sessionID, turnID := inboxSession(t, fixture)
	run, ctx := startInboxRun(t, fixture, sessionID, turnID, "child", nil)

	require.NoError(t, run.inbox.deliver(ctx, "first"))
	require.NoError(t, run.inbox.checkpointDelivered(ctx, []elelem.Message{
		{Role: elelem.RoleUser, Content: elelem.Text("first")},
	}))

	assert.Empty(t, run.inbox.unreadAcceptanceIDs())
	assert.Empty(t, run.inbox.close())
}
