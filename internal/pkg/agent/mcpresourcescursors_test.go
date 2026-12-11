package agent

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// Each cursor continues its own list. With both set, both lists continue.
func TestListMCPResourcesCursorsSelectWhichListsContinue(t *testing.T) {
	t.Parallel()

	runtime := mcpFeatureRuntime(t)
	tools := runtime.mcpTools(nil)

	testCases := []struct {
		name          string
		arguments     string
		wantResources bool
		wantTemplates bool
	}{
		{
			name:          "no cursor lists both",
			arguments:     `{"server":"notes"}`,
			wantResources: true, wantTemplates: true,
		},
		{
			name:          "resources cursor lists resources",
			arguments:     `{"server":"notes","cursor":"a"}`,
			wantResources: true,
		},
		{
			name:          "templates cursor lists templates",
			arguments:     `{"server":"notes","templatesCursor":"b"}`,
			wantTemplates: true,
		},
		{
			name: "both cursors list both",
			arguments: `{"server":"notes",` +
				`"cursor":"a","templatesCursor":"b"}`,
			wantResources: true, wantTemplates: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			result := callMCPFeatureTool(
				t, tools, toolNameListMCPResources, tc.arguments,
			)

			assert.False(t, result.IsError)
			assert.Equal(
				t, tc.wantResources,
				strings.Contains(result.Content, `"uri":"note://one"`),
			)
			assert.Equal(
				t, tc.wantTemplates,
				strings.Contains(
					result.Content, `"uriTemplate":"note://{name}"`,
				),
			)
		})
	}
}
