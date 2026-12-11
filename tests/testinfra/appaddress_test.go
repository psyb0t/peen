package testinfra

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReserveLoopbackAddressPairReturnsDistinctAddresses(t *testing.T) {
	t.Parallel()

	for range 20 {
		first, second, err := reserveLoopbackAddressPair(t.Context())
		require.NoError(t, err)
		assert.NotEmpty(t, first)
		assert.NotEqual(t, first, second)
	}
}
