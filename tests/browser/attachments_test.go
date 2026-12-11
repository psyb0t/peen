//go:build browser

package browser_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	browserAttachmentWorkspaceName = "image-attachment"
	browserAttachmentMessage       = "describe the attached picture"
	browserAttachmentName          = "tiny.png"
	browserAttachmentListSelector  = "ul.attachments"
	browserAttachmentRemoveSel     = `ul.attachments button[aria-label="Remove tiny.png"]`
	browserAttachmentScreenshot    = "image-attachment"

	// browserAttachmentPNG is a valid 1x1 PNG.
	browserAttachmentPNG = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="

	// browserEvalAttachImage hands the composer's file input one image the way
	// the file chooser would, since the test cannot drive a native dialog.
	browserEvalAttachImage = `(() => {
		const input = document.querySelector("form.composer input[type=file]");
		if (!input) {
			return "no file input";
		}
		const binary = atob("` + browserAttachmentPNG + `");
		const bytes = Uint8Array.from(binary, (char) => char.charCodeAt(0));
		const transfer = new DataTransfer();
		transfer.items.add(new File([bytes], "` + browserAttachmentName + `", { type: "image/png" }));
		input.files = transfer.files;
		input.dispatchEvent(new Event("change", { bubbles: true }));
		return "attached";
	})()`

	browserImageDataURLPrefix = "data:image/png;base64,"
)

// An image chosen in the composer is listed, can be removed, and reaches the
// model as image content of the message that sends it.
func TestControlSurfaceAttachesAnImageToAMessage(t *testing.T) {
	ctx := t.Context()
	prepareBrowserTest(t)

	openBrowserWorkspace(ctx, t, browserAttachmentWorkspaceName)

	require.Equal(t, "attached",
		browserEvalStringResult(ctx, t, browserEvalAttachImage))
	waitForBrowserElement(ctx, t, browserAttachmentListSelector)
	assert.Contains(t, browserElement(ctx, t, browserAttachmentListSelector),
		browserAttachmentName)

	// Removing the only attachment leaves nothing to send, so it is attached
	// again for the message.
	clickBrowserElement(ctx, t, browserAttachmentRemoveSel)
	require.Equal(t, "attached",
		browserEvalStringResult(ctx, t, browserEvalAttachImage))
	waitForBrowserElement(ctx, t, browserAttachmentListSelector)

	sendBrowserMessage(ctx, t, browserAttachmentMessage)
	waitForBrowserText(ctx, t, browserCompletionPrefix)

	sent := false

	for _, request := range integrationInfra.ProviderRequestsFor(
		browserAttachmentMessage,
	) {
		for _, message := range request {
			if message.Role == "user" &&
				strings.Contains(message.Content,
					browserImageDataURLPrefix+browserAttachmentPNG) {
				sent = true
			}
		}
	}

	assert.True(t, sent, "the model never received the attached image")
	requireNamedScreenshot(ctx, t, browserAttachmentScreenshot)
}
