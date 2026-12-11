package testinfra

import (
	"encoding/json"
	"strconv"
	"strings"
)

const (
	scriptedCallIDPrefix = "call-scripted-call-"
	jsonNullLiteral      = "null"
)

// ProviderMessage is one message of a completion request the provider mock
// received. Content is the message text as sent, or the raw JSON when the
// content is not a plain string.
type ProviderMessage struct {
	Role       string
	Content    string
	ToolCallID string
}

// ScriptedToolCall is one tool call a ScriptedToolTurn issues in Calls mode.
// ArgumentsFrom, when set, builds the arguments from the content of the tool
// results the turn already holds, oldest first, and wins over Arguments.
type ScriptedToolCall struct {
	Name          string
	Arguments     map[string]any
	ArgumentsFrom func(results []string) map[string]any
}

// ScriptedCallID is the tool call ID the provider mock gives the call at
// index in a ScriptedToolTurn's Calls.
func ScriptedCallID(index int) string {
	return scriptedCallIDPrefix + strconv.Itoa(index)
}

// ProviderRequests returns every completion request the provider mock has
// received, oldest first, each as its full message list. A test notes the
// length before it acts and reads the requests after that index.
func (i *Infra) ProviderRequests() [][]ProviderMessage {
	if i == nil || i.provider == nil {
		return nil
	}

	return i.provider.recordedRequests()
}

func (m *openAIModelsMock) recordRequest(request providerCompletionRequest) {
	messages := make([]ProviderMessage, 0, len(request.Messages))

	for _, message := range request.Messages {
		messages = append(messages, ProviderMessage{
			Role:       message.Role,
			Content:    message.contentText(),
			ToolCallID: message.ToolCallID,
		})
	}

	m.requestsMu.Lock()
	defer m.requestsMu.Unlock()

	m.requests = append(m.requests, messages)
	m.requestPrompts = append(m.requestPrompts, request.systemPrompt())
	m.requestEfforts = append(m.requestEfforts, request.ReasoningEffort)
}

// ProviderRequestsFor returns the completion requests whose user messages
// contain userMessage, oldest first. The mock serves every conversation of the
// controller, so a test that reads the requests of its own message cannot be
// disturbed by a turn another test left running.
func (i *Infra) ProviderRequestsFor(userMessage string) [][]ProviderMessage {
	return i.ProviderRequestsForAny(userMessage)
}

// ProviderRequestsForAny is ProviderRequestsFor for a conversation that spans
// several messages no single one of which every request carries, such as an
// interrupted task and the task that resumes it. A request matches when it
// holds any of the messages.
func (i *Infra) ProviderRequestsForAny(
	userMessages ...string,
) [][]ProviderMessage {
	if i == nil || i.provider == nil {
		return nil
	}

	return i.provider.requestsFor(userMessages)
}

// SystemPromptFor returns the system prompt of the latest completion request
// whose user messages contain userMessage, or "" when there is none.
func (i *Infra) SystemPromptFor(userMessage string) string {
	if i == nil || i.provider == nil {
		return ""
	}

	return i.provider.latestFor(userMessage, func(index int) string {
		return i.provider.requestPrompts[index]
	})
}

// ReasoningEffortFor returns the reasoning_effort of the latest completion
// request whose user messages contain userMessage, or "" when the request
// carried none or there is none.
func (i *Infra) ReasoningEffortFor(userMessage string) string {
	if i == nil || i.provider == nil {
		return ""
	}

	return i.provider.latestFor(userMessage, func(index int) string {
		return i.provider.requestEfforts[index]
	})
}

func requestHasUserMessage(request []ProviderMessage, texts ...string) bool {
	for _, message := range request {
		if message.Role != providerRoleUser {
			continue
		}

		for _, text := range texts {
			if strings.Contains(message.Content, text) {
				return true
			}
		}
	}

	return false
}

func (m *openAIModelsMock) requestsFor(
	userMessages []string,
) [][]ProviderMessage {
	m.requestsMu.Lock()
	defer m.requestsMu.Unlock()

	matching := make([][]ProviderMessage, 0)

	for _, request := range m.requests {
		if requestHasUserMessage(request, userMessages...) {
			matching = append(matching, request)
		}
	}

	return matching
}

// latestFor reads one per-request value of the latest request that holds
// userMessage. The read runs under the same lock that guards the log.
func (m *openAIModelsMock) latestFor(
	userMessage string,
	value func(index int) string,
) string {
	m.requestsMu.Lock()
	defer m.requestsMu.Unlock()

	for index := len(m.requests) - 1; index >= 0; index-- {
		if requestHasUserMessage(m.requests[index], userMessage) {
			return value(index)
		}
	}

	return ""
}

func (m *openAIModelsMock) recordedRequests() [][]ProviderMessage {
	m.requestsMu.Lock()
	defer m.requestsMu.Unlock()

	return append([][]ProviderMessage(nil), m.requests...)
}

func (m providerCompletionMessage) contentText() string {
	var text string
	if err := json.Unmarshal(m.Content, &text); err == nil {
		return text
	}

	raw := string(m.Content)
	if raw == jsonNullLiteral {
		return ""
	}

	return raw
}
