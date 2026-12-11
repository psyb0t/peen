package testinfra

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func recordFor(
	t *testing.T,
	mock *openAIModelsMock,
	system string,
	effort string,
	userMessages ...string,
) {
	t.Helper()

	request := completionRequestWith(t, userMessages...)
	request.ReasoningEffort = effort
	request.Messages = append(
		[]providerCompletionMessage{
			scriptedMessage(t, providerRoleSystem, system),
		},
		request.Messages...,
	)
	mock.recordRequest(request)
}

func TestProviderRequestsForKeepsOnlyTheConversationsOwnRequests(t *testing.T) {
	t.Parallel()

	mock := &openAIModelsMock{}
	recordFor(t, mock, "prompt A", "high", "task A")
	recordFor(t, mock, "prompt B", "", "task B")
	recordFor(t, mock, "prompt A2", "low", "task A", "follow up")
	infra := &Infra{provider: mock}

	assert.Len(t, infra.ProviderRequestsFor("task A"), 2)
	assert.Len(t, infra.ProviderRequestsFor("task B"), 1)
	assert.Empty(t, infra.ProviderRequestsFor("task C"))
	assert.Len(t, infra.ProviderRequests(), 3, "the full log is unchanged")
	assert.Len(t, infra.ProviderRequestsForAny("task A", "task B"), 3,
		"a request matches when it holds any of the messages")
}

func TestLatestValuesComeFromTheConversationsOwnLatestRequest(t *testing.T) {
	t.Parallel()

	mock := &openAIModelsMock{}
	recordFor(t, mock, "prompt A", "high", "task A")
	recordFor(t, mock, "prompt B", "", "task B")
	recordFor(t, mock, "prompt A2", "low", "task A", "follow up")
	recordFor(t, mock, "prompt other", "medium", "task other")
	infra := &Infra{provider: mock}

	assert.Equal(t, "prompt A2", infra.SystemPromptFor("task A"))
	assert.Equal(t, "low", infra.ReasoningEffortFor("task A"))
	assert.Equal(t, "prompt B", infra.SystemPromptFor("task B"))
	assert.Empty(t, infra.ReasoningEffortFor("task B"))
	assert.Empty(t, infra.SystemPromptFor("task C"))
	require.NotEqual(t, "prompt other", infra.SystemPromptFor("task A"),
		"another conversation's later request must not be read as this one's")
}
