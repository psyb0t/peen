//go:build integration

package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	api "github.com/psyb0t/peen/internal/pkg/http/api"
	"github.com/psyb0t/peen/tests/testinfra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	freshWorkspaceFixtureFile    = "README.md"
	freshWorkspaceFixtureContent = "a workspace only this test opens"

	apiTestFrameSkillInjected = "skill.injected"

	// variantMessagesPageLimit is the largest page GET /messages serves.
	variantMessagesPageLimit = 200
)

const apiTestToolOutputOpen = "<toolOutput tool="

// toolOutputText returns the result text inside the <toolOutput> wrapper Peen
// puts around a tool result, and fails the test when it is missing.
func toolOutputText(t *testing.T, content string) string {
	t.Helper()

	require.True(t, strings.HasPrefix(content, apiTestToolOutputOpen), content)

	return testinfra.ToolOutputText(content)
}

// freshWorkspace is a workspace directory only one test opens, so its session,
// harness files, jobs, and notices cannot be touched by any other test.
type freshWorkspace struct {
	sessionID uuid.UUID
	directory string
	// fixturePath is an absolute path to a file the workspace holds, which a
	// scripted readFile call can read.
	fixturePath string
}

// openFreshWorkspace writes files below a new workspace directory, then opens
// a session on it. The keys of files are paths relative to the workspace.
func openFreshWorkspace(
	t *testing.T,
	prefix string,
	files map[string]string,
) freshWorkspace {
	t.Helper()

	directory := prefix + uuid.NewString()

	all := map[string]string{
		freshWorkspaceFixtureFile: freshWorkspaceFixtureContent,
	}
	for name, content := range files {
		all[name] = content
	}

	for name, content := range all {
		require.NoError(t, integrationInfra.WriteWorkspaceFile(
			t.Context(),
			path.Join(directory, name),
			[]byte(content),
		))
	}

	absolute := path.Join(testinfra.ContainerWorkingDirectory, directory)

	return freshWorkspace{
		sessionID:   openAPIWorkspaceSessionAt(t, absolute),
		directory:   absolute,
		fixturePath: path.Join(absolute, freshWorkspaceFixtureFile),
	}
}

// apiTestFrame is one WebSocket frame a turn produced.
type apiTestFrame struct {
	Type      string
	Data      json.RawMessage
	RequestID uuid.UUID
	// Sequence is the frame's feed sequence. Only meaningful when HasSequence
	// is true: message.completed and message.failed carry none.
	Sequence    int64
	HasSequence bool
}

// openSessionConnection dials the WebSocket filtered to one session.
func openSessionConnection(
	t *testing.T,
	sessionID uuid.UUID,
) *websocket.Conn {
	t.Helper()

	connection := dialAPIWebSocket(t, &sessionID)
	t.Cleanup(func() { require.NoError(t, connection.Close()) })

	return connection
}

func sendSessionMessage(
	t *testing.T,
	connection *websocket.Conn,
	sessionID uuid.UUID,
	message string,
) {
	t.Helper()

	require.NoError(t, writeAPIWebSocketSessionMessage(
		t,
		connection,
		sessionID,
		map[string]string{"message": message},
	))
}

// readFramesUntilTurnCompleted reads every frame up to and including the
// message.completed of a message that ran as a turn, not a queued one. It
// fails the test on a message.failed.
func readFramesUntilTurnCompleted(
	t *testing.T,
	connection *websocket.Conn,
) []apiTestFrame {
	t.Helper()

	return readFrames(t, connection, false)
}

// readFramesIncludingFailures is readFramesUntilTurnCompleted for a test that
// expects a message.failed in the stream. Every client of a session receives
// the failures of every message sent to it.
func readFramesIncludingFailures(
	t *testing.T,
	connection *websocket.Conn,
) []apiTestFrame {
	t.Helper()

	return readFrames(t, connection, true)
}

func readFrames(
	t *testing.T,
	connection *websocket.Conn,
	allowFailure bool,
) []apiTestFrame {
	t.Helper()

	frames := make([]apiTestFrame, 0)

	for {
		received := readWebSocketEvent(t, connection)
		frame := apiTestFrame{
			Type: string(received.Type),
			Data: received.Data,
		}

		if received.Metadata != nil {
			if value, found := received.Metadata.Get(
				apiTestWebSocketMetadataRequestID,
			); found {
				text, _ := value.(string)
				frame.RequestID, _ = uuid.Parse(text)
			}
		}

		frame.Sequence, frame.HasSequence = apiTestFrameSequence(received)

		frames = append(frames, frame)

		if frame.Type == apiTestWebSocketMessageFailed && !allowFailure {
			t.Fatalf("WebSocket message failed: %s", frame.Data)
		}

		if frame.Type != apiTestWebSocketMessageCompleted {
			continue
		}

		result := apiTestWebSocketResult{}
		require.NoError(t, json.Unmarshal(frame.Data, &result))

		if !result.Queued {
			return frames
		}
	}
}

func framesOfType(frames []apiTestFrame, frameType string) []apiTestFrame {
	matching := make([]apiTestFrame, 0)

	for _, frame := range frames {
		if frame.Type == frameType {
			matching = append(matching, frame)
		}
	}

	return matching
}

// providerRequestCount counts the base provider mock's completion requests
// whose user messages contain userMessage. The mock serves every conversation
// of the controller, so a test counts and reads only requests of its own
// message and a turn another test left running cannot change them.
func providerRequestCount(userMessage string) int {
	return len(integrationInfra.ProviderRequestsFor(userMessage))
}

// providerRequestsSince returns the requests of userMessage's conversation
// after the first `before` of them.
func providerRequestsSince(
	userMessage string,
	before int,
) [][]testinfra.ProviderMessage {
	return integrationInfra.ProviderRequestsFor(userMessage)[before:]
}

// providerRequestsSinceAny is providerRequestsSince for a conversation that
// spans several messages, such as a task that was interrupted and the task
// that resumes it. Their requests share no single user message.
func providerRequestsSinceAny(
	before int,
	userMessages ...string,
) [][]testinfra.ProviderMessage {
	return integrationInfra.ProviderRequestsForAny(userMessages...)[before:]
}

// providerRequestsAfter returns every request the base provider mock received
// after the first `before` of the whole log. A child agent's request carries
// no user message of its parent's turn, so those tests read the unscoped log
// and pick the requests they want by content.
func providerRequestsAfter(before int) [][]testinfra.ProviderMessage {
	return integrationInfra.ProviderRequests()[before:]
}

// nonSystemMessages drops the system prompt, which every request starts with.
func nonSystemMessages(
	t *testing.T,
	messages []testinfra.ProviderMessage,
) []testinfra.ProviderMessage {
	t.Helper()
	require.NotEmpty(t, messages)
	require.Equal(t, "system", messages[0].Role)

	return messages[1:]
}

// storedMessages returns the session's durable messages, oldest first.
func storedMessages(t *testing.T, sessionID uuid.UUID) []api.Message {
	t.Helper()

	return collectAllMessages(t, sessionID)
}

// variantSessionRequest sends a body-less GET for one session to a variant
// controller.
func variantSessionRequest(
	t *testing.T,
	variant *testinfra.Infra,
	requestPath string,
	sessionID uuid.UUID,
) *apiResponse {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), requestTimeout)
	defer cancel()

	request, err := http.NewRequestWithContext(ctx, http.MethodGet,
		variant.APIURL(requestPath), nil)
	require.NoError(t, err)

	for name, value := range authenticatedHeaders() {
		if name == headerContentType {
			continue
		}

		request.Header.Set(name, value)
	}

	request.Header.Set(headerSessionID, sessionID.String())

	response, err := variant.HTTPClient().Do(request)
	require.NoError(t, err)

	defer func() { require.NoError(t, response.Body.Close()) }()

	return readAPIResponse(t, response)
}

// variantMessages returns a variant session's stored messages, oldest first.
func variantMessages(
	t *testing.T,
	variant *testinfra.Infra,
	sessionID uuid.UUID,
) []api.Message {
	t.Helper()

	messages := make([]api.Message, 0)

	for {
		response := variantSessionRequest(t, variant,
			messagesPath+"?limit="+strconv.Itoa(variantMessagesPageLimit)+
				"&order=asc&offset="+strconv.Itoa(len(messages)), sessionID)
		requireVariantStatus(t, variant, response, http.StatusOK)
		page := decodeResponse[api.MessagePage](t, response)
		messages = append(messages, page.Items...)

		if !page.HasMore {
			return messages
		}
	}
}

// userMessageContents keeps the messages a person or a client wrote: user
// messages Peen did not inject itself.
func userMessageContents(messages []api.Message) []string {
	contents := make([]string, 0, len(messages))

	for _, message := range messages {
		if message.Role != api.MessageRoleUser ||
			(message.Injected != nil && *message.Injected) {
			continue
		}

		contents = append(contents, message.Content)
	}

	return contents
}

// hostToolsContainerPath places a scenario fixture under the app's immutable
// tool workspace, so a relative tool path would resolve here too.
func hostToolsContainerPath(name string) string {
	return path.Join(testinfra.ContainerWorkingDirectory, name)
}

// seedContainerFile writes content to containerPath through the running
// app container's own shell, via a quoted heredoc so no shell metacharacter
// in content is ever interpreted. That makes the file's owner the app's own
// runtime user, matching a file the app wrote itself.
func seedContainerFile(t *testing.T, containerPath, content string) {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()

	script := "cat > " + shellSingleQuote(containerPath) + " <<'" +
		hostToolsFixtureHeredoc + "'\n" + content + hostToolsFixtureHeredoc + "\n"

	exitCode, output, err := integrationInfra.App.Exec(
		ctx,
		[]string{"sh", "-c", script},
	)
	require.NoError(t, err)

	outputBytes, readErr := io.ReadAll(output)
	require.NoError(t, readErr)
	require.Equal(t, 0, exitCode, "seed fixture file: %s", outputBytes)
}

// shellSingleQuote wraps value for safe use as one POSIX shell word.
func shellSingleQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

func readContainerFile(t *testing.T, containerPath string) string {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()

	reader, err := integrationInfra.App.CopyFileFromContainer(ctx, containerPath)
	require.NoError(t, err)
	defer func() {
		assert.NoError(t, reader.Close())
	}()

	data, err := io.ReadAll(reader)
	require.NoError(t, err)

	return string(data)
}

// collectAllMessages walks every page of a session's message list with a
// page size smaller than the total, rather than trusting page one alone.
func collectAllMessages(t *testing.T, sessionID uuid.UUID) []api.Message {
	t.Helper()

	messages := make([]api.Message, 0)
	offset := 0

	for {
		page := listMessages(t, sessionID, allMessagesPageLimit, offset, "asc")
		messages = append(messages, page.Items...)
		offset += len(page.Items)

		if !page.HasMore {
			break
		}
	}

	return messages
}

func awaitFixtureCommand(t *testing.T, command ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), requestTimeout)
	defer cancel()
	ticker := time.NewTicker(fixtureCommandPoll)
	defer ticker.Stop()
	for {
		code, reader, err := integrationInfra.App.Exec(ctx, command)
		require.NoError(t, err)
		_, err = io.Copy(io.Discard, reader)
		require.NoError(t, err)
		if code == 0 {
			return
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatalf("fixture command did not succeed: %v", command)
		}
	}
}

func toolMessages(t *testing.T, sessionID uuid.UUID) []api.Message {
	t.Helper()

	tools := make([]api.Message, 0)

	for _, message := range storedMessages(t, sessionID) {
		if message.Role == api.MessageRoleTool {
			tools = append(tools, message)
		}
	}

	return tools
}

func toolFailed(message api.Message) bool {
	return message.IsError != nil && *message.IsError
}

const (
	// allMessagesPageLimit is a page size small enough that collecting one
	// transcript walks several pages.
	allMessagesPageLimit = 3
	// fixtureCommandPoll is the gap between checks of a fixture command.
	fixtureCommandPoll = 200 * time.Millisecond
)

// logVariantOnFailure prints a variant controller's log when the test failed,
// because the variant's cleanup removes it and its log holds the cause.
func logVariantOnFailure(t *testing.T, variant *testinfra.Infra) {
	t.Helper()

	t.Cleanup(func() {
		if !t.Failed() {
			return
		}

		ctx, cancel := context.WithTimeout(
			context.WithoutCancel(t.Context()), requestTimeout)
		defer cancel()

		logs, err := variant.AppLogs(ctx)
		if err != nil {
			t.Logf("variant logs unavailable: %v", err)

			return
		}

		t.Logf("variant container logs:\n%s", logs)
	})
}

func startAPIVariant(
	t *testing.T,
	options testinfra.VariantOptions,
) *testinfra.Infra {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), variantTestStartTimeout)
	defer cancel()

	variant, err := integrationInfra.StartVariant(ctx, options)
	require.NoError(t, err)

	t.Cleanup(func() {
		teardown, cancelTeardown := context.WithTimeout(
			context.Background(),
			requestTimeout,
		)
		defer cancelTeardown()

		require.NoError(t, variant.Teardown(teardown))
	})

	return variant
}

func openVariantSession(t *testing.T, variant *testinfra.Infra) uuid.UUID {
	t.Helper()

	body, err := json.Marshal(map[string]string{
		"workspace": variantTestWorkspace,
	})
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(t.Context(), requestTimeout)
	defer cancel()

	request, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		variant.APIURL(apiBasePath+"/sessions/open"),
		bytes.NewReader(body),
	)
	require.NoError(t, err)

	for name, value := range authenticatedHeaders() {
		request.Header.Set(name, value)
	}

	response, err := variant.HTTPClient().Do(request)
	require.NoError(t, err)

	defer func() { require.NoError(t, response.Body.Close()) }()

	opened := readAPIResponse(t, response)
	require.Equal(t, http.StatusOK, opened.StatusCode)

	session := decodeResponse[apiTestOpenedSession](t, opened)

	return session.Session.ID
}

func dialVariantSession(
	t *testing.T,
	variant *testinfra.Infra,
	sessionID uuid.UUID,
) *websocket.Conn {
	t.Helper()

	endpoint, err := url.Parse(variant.APIURL(apiTestWebSocketPath))
	require.NoError(t, err)

	endpoint.Scheme = "ws"
	query := endpoint.Query()
	query.Set(apiTestWebSocketSessionIDParameter, sessionID.String())
	endpoint.RawQuery = query.Encode()

	dialer := apiTestWebSocketDialer()
	connection, response, err := dialer.Dial(endpoint.String(), nil)
	if response != nil {
		t.Cleanup(func() { require.NoError(t, response.Body.Close()) })
	}

	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, connection.Close()) })

	return connection
}

func variantRequest(
	t *testing.T,
	variant *testinfra.Infra,
	method string,
	requestPath string,
	body []byte,
) *apiResponse {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), requestTimeout)
	defer cancel()

	request, err := http.NewRequestWithContext(
		ctx,
		method,
		variant.APIURL(requestPath),
		bytes.NewReader(body),
	)
	require.NoError(t, err)

	for name, value := range authenticatedHeaders() {
		if body == nil && name == headerContentType {
			continue
		}

		request.Header.Set(name, value)
	}

	response, err := variant.HTTPClient().Do(request)
	require.NoError(t, err)

	defer func() { require.NoError(t, response.Body.Close()) }()

	return readAPIResponse(t, response)
}
