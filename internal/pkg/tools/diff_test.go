package tools

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestUnifiedDiff_EmptySideHeaderCountsZeroLines(t *testing.T) {
	t.Parallel()

	added := "one\ntwo\n"

	tests := []struct {
		name     string
		oldText  string
		newText  string
		expected string
	}{
		{
			name:    "added file",
			oldText: "",
			newText: added,
			expected: "--- f\n+++ f\n@@ -0,0 +1,2 @@\n" +
				"+one\n+two\n",
		},
		{
			name:    "emptied file",
			oldText: added,
			newText: "",
			expected: "--- f\n+++ f\n@@ -1,2 +0,0 @@\n" +
				"-one\n-two\n",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			diff, truncated := unifiedDiff(
				"f",
				test.oldText,
				test.newText,
				[]replacement{{
					oldStart: 0,
					oldEnd:   len(test.oldText),
					newStart: 0,
					newEnd:   len(test.newText),
				}},
				0,
			)

			assert.False(t, truncated)
			assert.Equal(t, test.expected, diff)
		})
	}
}
