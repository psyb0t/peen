package telegrambot

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/peen/internal/pkg/agent"
	"github.com/psyb0t/peen/internal/pkg/session"
	"github.com/psyb0t/peen/internal/pkg/telegram"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTelegramChatSettingsAndSharedHistory(t *testing.T) {
	t.Parallel()
	f := newBotFixture(t)
	runUpdate(t, f, chatUpdate("/model example/model"))
	runUpdate(t, f, chatUpdate("/effort high"))
	runUpdate(t, f, chatUpdate("/system Be concise"))
	runUpdate(t, f, chatUpdate("Explain"))
	first := receivedRequest(t, f)
	assert.Equal(t, "Explain", first.Message.Message)
	require.NotNil(t, first.Message.Model)
	assert.Equal(t, "example/model", *first.Message.Model)
	require.NotNil(t, first.Message.ReasoningEffort)
	assert.Equal(t, "high", *first.Message.ReasoningEffort)
	require.NotNil(t, first.Message.SystemPrompt)
	assert.Equal(t, agent.PromptModeAppend, first.Message.SystemPrompt.Mode)
	assert.Equal(t, "Be concise", first.Message.SystemPrompt.Content)
	runUpdate(t, f, chatUpdate("/system reset"))
	runUpdate(t, f, chatUpdate("Again"))
	second := receivedRequest(t, f)
	assert.Equal(t, first.SessionID, second.SessionID)
	opened, err := f.registry.Open(t.Context(),
		filepath.Join(f.workspace, "chat_-123"), "")
	require.NoError(t, err)
	assert.Equal(t, first.SessionID, opened.Session.ID)
	assert.Nil(t, second.Message.SystemPrompt)
	runUpdate(t, f, chatUpdate("/model missing/model"))
	chat, err := f.store.Chat(t.Context(), -123)
	require.NoError(t, err)
	assert.Equal(t, "example/model", chat.Model)
}

func TestTelegramAllowlistsAndBusyCancellation(t *testing.T) {
	t.Parallel()
	f := newBotFixture(t)
	for _, update := range []telegram.Update{
		{},
		{Message: &telegram.Message{
			ID: 1, Chat: telegram.Chat{ID: 999},
			From: &telegram.User{ID: 7}, Text: "No",
		}},
		{Message: &telegram.Message{
			ID: 1, Chat: telegram.Chat{ID: -123},
			From: &telegram.User{ID: 99}, Text: "No",
		}},
	} {
		require.NoError(t, f.engine.Handle(t.Context(), update))
	}
	assert.Empty(t, f.seen)
	assert.Empty(t, f.client.messages)
	f.block = true
	require.NoError(t, f.engine.Handle(t.Context(), chatUpdate("Wait")))
	receivedRequest(t, f)
	require.NoError(t, f.engine.Handle(t.Context(), chatUpdate("Second")))
	require.NoError(t, f.engine.Handle(t.Context(), chatUpdate("/new")))
	require.NoError(t, f.engine.Handle(t.Context(), chatUpdate("/status")))
	require.NoError(t, f.engine.Handle(t.Context(), chatUpdate("/cancel")))
	waitBotIdle(t, f.engine)
	assert.Empty(t, f.seen)
	require.Len(t, f.client.messages, 4)
	assert.Equal(t, replyCancelled, f.client.messages[3].Text)
}

func TestTelegramReportsBusyWorkspace(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		err   error
		reply string
	}{
		{
			name: "store busy", err: session.ErrSessionBusy,
			reply: replyWorkspaceBusy,
		},
		{name: "worker busy", err: ctxerrors.Wrap(commerr.ErrConflict,
			"session already has an active turn"), reply: replyWorkspaceBusy},
		{name: "agent space conflict", err: &session.AgentSpaceConflictError{
			Current: "docker:default", Requested: "control",
		}, reply: replyFailed},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			f := newBotFixture(t)
			f.runErr = test.err
			runUpdate(t, f, chatUpdate("Explain"))
			require.Len(t, f.client.messages, 1)
			assert.Equal(t, test.reply, f.client.messages[0].Text)
		})
	}
}

func TestTelegramUploadsAndFetchUseWorkspaceConfinement(t *testing.T) {
	t.Parallel()
	f := newBotFixture(t)
	f.client.downloads["document"] = []byte("saved bytes")
	update := chatUpdate("")
	update.Message.Caption = "Review"
	update.Message.Document = &telegram.Document{
		FileID: "document", FileName: "../../bad\\name.txt", FileSize: 11,
	}
	runUpdate(t, f, update)
	input := receivedRequest(t, f)
	assert.Contains(t, input.Message.Message, "Review")
	_, relative, found := strings.Cut(input.Message.Message, "Saved file: ")
	require.True(t, found)
	assert.True(t, strings.HasPrefix(relative, "uploads/"))
	assert.NotContains(t, relative, "..")
	content, err := f.registry.ReadWorkspaceFile(t.Context(), input.SessionID, relative)
	require.NoError(t, err)
	assert.Equal(t, base64.StdEncoding.EncodeToString([]byte("saved bytes")),
		content.ContentBase64)
	runUpdate(t, f, chatUpdate("/fetch "+relative))
	require.Len(t, f.client.documents, 1)
	assert.Equal(t, []byte("saved bytes"), f.client.documents[0])
	runUpdate(t, f, chatUpdate("/fetch ../escape"))
	assert.Len(t, f.client.documents, 1)
	require.NoError(t, os.Symlink(t.TempDir(),
		filepath.Join(f.workspace, "chat_-123", "escape")))
	runUpdate(t, f, chatUpdate("/fetch escape/file"))
	assert.Len(t, f.client.documents, 1)
}

func TestTelegramRefusesRedirectedChatDirectories(t *testing.T) {
	t.Parallel()
	f := newBotFixture(t)
	require.NoError(t, os.Symlink(t.TempDir(), filepath.Join(f.workspace, "chat_-123")))
	runUpdate(t, f, chatUpdate("No access"))
	assert.Empty(t, f.seen)
}

func TestTelegramSplitsUnicodeTextWithoutLosingLineBreaks(t *testing.T) {
	t.Parallel()
	//nolint:gosmopolitan // Exercise Unicode character chunking.
	text := strings.Repeat("a", 3000) + "\n" + strings.Repeat("界", 5000)
	chunks := splitText(text)
	require.Len(t, chunks, 3)
	assert.Equal(t, text, strings.Join(chunks, ""))
	assert.True(t, strings.HasSuffix(chunks[0], "\n"))
	for _, chunk := range chunks {
		assert.LessOrEqual(t, utf8.RuneCountInString(chunk), textLimit)
	}
}

// A group chat sends a command picked from the menu with the bot's name.
func TestTelegramRecognizesCommandsAddressedToTheBot(t *testing.T) {
	t.Parallel()
	f := newBotFixture(t)
	require.NoError(t, f.engine.Handle(t.Context(),
		chatUpdate("/status@peenbot")))
	f.block = true
	require.NoError(t, f.engine.Handle(t.Context(), chatUpdate("Wait")))
	receivedRequest(t, f)
	require.NoError(t, f.engine.Handle(t.Context(),
		chatUpdate("/cancel@peenbot")))
	waitBotIdle(t, f.engine)
	require.Len(t, f.client.messages, 2)
	assert.Equal(t, replyIdle, f.client.messages[0].Text)
	assert.Equal(t, replyCancelled, f.client.messages[1].Text)
}

func TestTelegramSuffixedCommandsReachTheirHandlers(t *testing.T) {
	t.Parallel()
	f := newBotFixture(t)
	runUpdate(t, f, chatUpdate("/help@peenbot"))
	runUpdate(t, f, chatUpdate("/model@peenbot example/model"))
	runUpdate(t, f, chatUpdate("/model@peenbot"))
	require.Len(t, f.client.messages, 3)
	assert.Equal(t, helpText, f.client.messages[0].Text)
	assert.Equal(t, "Setting saved.", f.client.messages[1].Text)
	assert.Equal(t, "example/model", f.client.messages[2].Text)
	chat, err := f.store.Chat(t.Context(), -123)
	require.NoError(t, err)
	assert.Equal(t, "example/model", chat.Model)
}

func TestSplitCommandKeepsAtSignsOutsideCommands(t *testing.T) {
	t.Parallel()
	command, argument := splitCommand("  /fetch@bot a/b@c.txt ")
	assert.Equal(t, "/fetch", command)
	assert.Equal(t, "a/b@c.txt", argument)
	command, argument = splitCommand("mail me@example.test now")
	assert.Equal(t, "mail", command)
	assert.Equal(t, "me@example.test now", argument)
	command, argument = splitCommand("/cancel")
	assert.Equal(t, "/cancel", command)
	assert.Empty(t, argument)
}

func TestTelegramBlankAnswersAreReportedAsEmpty(t *testing.T) {
	t.Parallel()
	for _, answer := range []string{"", " ", "\n\n \t"} {
		f := newBotFixture(t)
		f.answer = &answer
		runUpdate(t, f, chatUpdate("Explain"))
		require.Len(t, f.client.messages, 1, "answer %q", answer)
		assert.Equal(t, replyEmpty, f.client.messages[0].Text)
	}
}

func TestTelegramModelListWithoutModelsStillReplies(t *testing.T) {
	t.Parallel()
	f := newBotFixture(t)
	f.engine.options.Models = nil
	runUpdate(t, f, chatUpdate("/model"))
	require.Len(t, f.client.messages, 1)
	assert.Equal(t, replyNoModels, f.client.messages[0].Text)
}

func TestTelegramSplitDropsWhitespaceOnlyChunks(t *testing.T) {
	t.Parallel()
	text := strings.Repeat("a", textLimit) + strings.Repeat(" ", textLimit) +
		"tail"
	chunks := splitText(text)
	require.Len(t, chunks, 2)
	assert.Equal(t, strings.Repeat("a", textLimit), chunks[0])
	assert.Equal(t, "tail", chunks[1])
	assert.Empty(t, splitText(""))
	assert.Empty(t, splitText("\n \n"))
}

func TestPollRetryDelayHonorsTelegramsRequest(t *testing.T) {
	t.Parallel()
	assert.Equal(t, retryDelay, pollRetryDelay(commerr.ErrUnavailable))
	rateLimited := ctxerrors.Wrap(&telegram.APIError{
		Code: 429, RetryAfter: 7 * time.Second,
	}, "poll")
	assert.Equal(t, 7*time.Second, pollRetryDelay(rateLimited))
	tooShort := ctxerrors.Wrap(&telegram.APIError{
		Code: 429, RetryAfter: time.Millisecond,
	}, "poll")
	assert.Equal(t, retryDelay, pollRetryDelay(tooShort))
	tooLong := ctxerrors.Wrap(&telegram.APIError{
		Code: 429, RetryAfter: time.Hour,
	}, "poll")
	assert.Equal(t, maxRetryDelay, pollRetryDelay(tooLong))
}

func TestTelegramSkipsQueuedUpdatesAndClosesPolling(t *testing.T) {
	t.Parallel()
	f := newBotFixture(t)
	f.client.polls = make(chan int64, 2)
	f.client.queued = []telegram.Update{chatUpdate("Old")}
	done := make(chan error, 1)
	go func() { done <- f.engine.Run(t.Context()) }()
	for _, expected := range []int64{-1, 11} {
		select {
		case offset := <-f.client.polls:
			assert.Equal(t, expected, offset)
		case <-time.After(5 * time.Second):
			t.Fatal("Telegram did not poll")
		}
	}
	f.engine.Close()
	require.NoError(t, <-done)
	assert.Empty(t, f.seen)
	require.Error(t, f.engine.Run(t.Context()))
	require.Error(t, f.engine.Handle(t.Context(), chatUpdate("Closed")))
}

// A failed request at startup is retried like a failed poll later on, so a
// short outage while the controller starts does not end the bot.
func TestTelegramRetriesTheStartupRequest(t *testing.T) {
	t.Parallel()
	f := newBotFixture(t)
	f.client.polls = make(chan int64, 4)
	f.client.queued = []telegram.Update{chatUpdate("Old")}
	f.client.skipFailures = 2
	done := make(chan error, 1)
	go func() { done <- f.engine.Run(t.Context()) }()
	for _, expected := range []int64{-1, -1, -1, 11} {
		select {
		case offset := <-f.client.polls:
			assert.Equal(t, expected, offset)
		case <-time.After(10 * time.Second):
			t.Fatal("Telegram did not poll")
		}
	}
	f.engine.Close()
	require.NoError(t, <-done)
	assert.Empty(t, f.seen)
}

// Closing the bot while it is still retrying the startup request ends Run
// cleanly.
func TestTelegramCloseDuringStartupRetryStopsCleanly(t *testing.T) {
	t.Parallel()
	f := newBotFixture(t)
	f.client.polls = make(chan int64, 4)
	f.client.skipFailures = 1000
	done := make(chan error, 1)
	go func() { done <- f.engine.Run(t.Context()) }()
	select {
	case <-f.client.polls:
	case <-time.After(5 * time.Second):
		t.Fatal("Telegram did not poll")
	}
	f.engine.Close()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not stop")
	}
}

func TestTelegramSystemResetClearsTheAppendedPrompt(t *testing.T) {
	t.Parallel()
	f := newBotFixture(t)
	runUpdate(t, f, chatUpdate("/system Answer in French"))
	runUpdate(t, f, chatUpdate("Hello"))
	first := receivedRequest(t, f)
	require.NotNil(t, first.Message.SystemPrompt)
	assert.Equal(t, agent.PromptModeAppend, first.Message.SystemPrompt.Mode)
	assert.Equal(t, "Answer in French", first.Message.SystemPrompt.Content)
	runUpdate(t, f, chatUpdate("/system reset"))
	runUpdate(t, f, chatUpdate("Again"))
	second := receivedRequest(t, f)
	assert.Equal(t, first.SessionID, second.SessionID)
	assert.Nil(t, second.Message.SystemPrompt)
}
