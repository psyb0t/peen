package agent

import (
	"testing"

	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRecoveredChildDefinitionReadsStoredEmptyToolListAsUnrestricted(
	t *testing.T,
) {
	t.Parallel()

	testCases := []struct {
		name   string
		stored string
		want   []string
	}{
		{name: "unrestricted child", stored: `[]`, want: nil},
		{name: "null", stored: `null`, want: nil},
		{
			name:   "named tools",
			stored: `["readFile","searchText"]`,
			want:   []string{"readFile", "searchText"},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			definition, err := recoveredChildDefinition(
				&models.AgentRun{AllowedToolsJSON: tc.stored, Depth: 1},
				3,
			)
			require.NoError(t, err)

			if tc.want == nil {
				assert.Nil(t, definition.allowedTools)

				return
			}

			assert.Equal(t, tc.want, definition.allowedTools)
		})
	}
}
