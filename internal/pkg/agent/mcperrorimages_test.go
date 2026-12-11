package agent

import (
	"testing"

	"github.com/psyb0t/elelem"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An error result carries no image, and says so for each one it drops.
func TestMCPErrorResultNotesEveryDroppedImage(t *testing.T) {
	t.Parallel()

	png := []byte(testPNGBytes)
	handler := (&Runtime{
		maxImageBytes: len(png), maxImagesPerMessage: 4,
	}).mcpToolHandler(mcpTestToolName, mcpTestHandler(elelem.ToolResult{
		Content: "failed", IsError: true,
		Images: []elelem.ImageSource{
			{Data: png, MediaType: elelem.MediaTypePNG},
			{Data: png, MediaType: elelem.MediaTypePNG},
		},
	}, nil))

	result, err := handler(contextWithImageInput(t.Context(), true),
		elelem.ToolInput{})
	require.NoError(t, err)
	assert.True(t, result.IsError)
	assert.Empty(t, result.Images)
	assert.Contains(t, result.Content, "[image 1 of 2 not shown")
	assert.Contains(t, result.Content, "[image 2 of 2 not shown")
}
