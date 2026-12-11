package events

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestTruncateToRuneBoundary(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name     string
		text     string
		maxBytes int
		want     string
	}{
		{name: "fits", text: "abc", maxBytes: 3, want: "abc"},
		{name: "cuts ascii", text: "abcd", maxBytes: 2, want: "ab"},
		{name: "backs off a split rune", text: "aé", maxBytes: 2, want: "a"},
		{name: "zero bytes", text: "abc", maxBytes: 0, want: ""},
		{name: "negative bytes", text: "abc", maxBytes: -1, want: ""},
		{name: "negative bytes, empty text", text: "", maxBytes: -1, want: ""},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			assert.NotPanics(t, func() {
				assert.Equal(
					t,
					testCase.want,
					TruncateToRuneBoundary(testCase.text, testCase.maxBytes),
				)
			})
		})
	}
}
