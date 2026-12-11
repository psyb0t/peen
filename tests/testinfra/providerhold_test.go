package testinfra

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func completionRequestWith(
	t *testing.T,
	userMessages ...string,
) providerCompletionRequest {
	t.Helper()

	request := providerCompletionRequest{Model: providerModel}
	for _, text := range userMessages {
		content, err := json.Marshal(text)
		require.NoError(t, err)

		request.Messages = append(request.Messages, providerCompletionMessage{
			Role: providerRoleUser, Content: content,
		})
	}

	return request
}

func TestReleasingAnUntakenHoldWithdrawsIt(t *testing.T) {
	t.Parallel()

	mock := &openAIModelsMock{}

	hold, err := mock.HoldNextCompletion()
	require.NoError(t, err)
	hold.Release()

	// The released hold was never taken, so it must not stall the next
	// request or block the next test's hold.
	assert.Nil(t, mock.takeNextCompletionHold(completionRequestWith(t, "any")))

	again, err := mock.HoldNextCompletion()
	require.NoError(t, err)
	again.Release()
}

func TestMatchingHoldIsTakenOnlyByItsConversation(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name     string
		messages []string
		taken    bool
	}{
		{name: "other conversation", messages: []string{"scheduled work"}},
		{name: "no user message"},
		{
			name:     "matching message",
			messages: []string{"earlier", "browser needle message"},
			taken:    true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			mock := &openAIModelsMock{}

			hold, err := mock.HoldNextCompletionMatching("needle")
			require.NoError(t, err)
			t.Cleanup(hold.Release)

			taken := mock.takeNextCompletionHold(
				completionRequestWith(t, tc.messages...))
			assert.Equal(t, tc.taken, taken != nil)

			if tc.taken {
				return
			}

			// A request the hold does not match leaves it installed for the
			// conversation it waits for.
			assert.NotNil(t, mock.takeNextCompletionHold(
				completionRequestWith(t, "needle")))
		})
	}
}

func TestReleaseAfterTheHoldWasTakenKeepsOtherHolds(t *testing.T) {
	t.Parallel()

	mock := &openAIModelsMock{}

	first, err := mock.HoldNextCompletion()
	require.NoError(t, err)
	require.NotNil(t, mock.takeNextCompletionHold(completionRequestWith(t)))

	second, err := mock.HoldNextCompletion()
	require.NoError(t, err)
	t.Cleanup(second.Release)

	// Releasing the taken first hold must not withdraw the second one.
	first.Release()

	assert.NotNil(t, mock.takeNextCompletionHold(completionRequestWith(t)))
}
