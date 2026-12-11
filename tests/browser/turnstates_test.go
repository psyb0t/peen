//go:build browser

package browser_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	browserStopWorkspaceName   = "stop-turn"
	browserStopMessage         = "hold this turn until the stop control ends it"
	browserStopSelector        = "header.chat-header .header-actions button:first-child:not(:disabled)"
	browserStopCancelledLabel  = "turn was cancelled"
	browserStopWorkingLabel    = "Working"
	browserStopScreenshot      = "stop-turn"
	browserFailedWorkspaceName = "failed-turn"
	browserFailedMessage       = "start this with :no-such-skill in it"
	browserFailedCardSelector  = "article.failure-card"
	browserFailedCode          = "VALIDATION_FAILED"
	browserFailedText          = `unknown skill "no-such-skill"`
	browserFailedScreenshot    = "failed-turn"
)

// The Stop control posts the session cancel and the running provider request
// is cancelled with it, so the turn does not keep calling the model.
func TestControlSurfaceStopsARunningTurn(t *testing.T) {
	ctx := t.Context()
	prepareBrowserTest(t)

	openBrowserWorkspace(ctx, t, browserStopWorkspaceName)

	hold := holdNextProviderCompletion(t)
	sendBrowserMessage(ctx, t, browserStopMessage)
	awaitProviderCompletionHold(t, hold)

	waitForBrowserElement(ctx, t, browserStopSelector)
	clickBrowserElement(ctx, t, browserStopSelector)

	select {
	case <-hold.Cancelled:
	case <-time.After(browserRequestTimeout):
		t.Fatal("the stop control never cancelled the provider request")
	}

	waitForBrowserText(ctx, t, browserStopCancelledLabel)
	assert.NotContains(t, browserText(ctx, t), browserStopWorkingLabel,
		"a stopped turn no longer shows as working")
	requireNamedScreenshot(ctx, t, browserStopScreenshot)
}

// A message the controller refuses shows as an alert card with its code and
// its message, not as a silent absence of a reply.
func TestControlSurfaceShowsAFailedMessage(t *testing.T) {
	ctx := t.Context()
	prepareBrowserTest(t)

	openBrowserWorkspace(ctx, t, browserFailedWorkspaceName)
	sendBrowserMessage(ctx, t, browserFailedMessage)

	waitForBrowserElement(ctx, t, browserFailedCardSelector)
	waitForBrowserText(ctx, t, browserFailedText)

	card := browserElement(ctx, t, browserFailedCardSelector)
	require.Contains(t, card, browserFailedCode)
	requireNamedScreenshot(ctx, t, browserFailedScreenshot)
}
