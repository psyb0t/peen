package agent

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSmallestCompactionSummaryRoomIsTheLastRoomTried(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name       string
		configured int
		want       int
	}{
		{name: "halves stop above the minimum", configured: 3000, want: 750},
		{name: "a power of two reaches the minimum", configured: 2048, want: 512},
		{name: "a room below the minimum", configured: 50, want: 50},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tc.want, smallestCompactionSummaryRoom(tc.configured))
		})
	}
}
