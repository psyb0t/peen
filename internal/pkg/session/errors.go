package session

import (
	"errors"
	"fmt"

	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/elelem"
)

// errQueueFull refuses a message once an inbox holds its limit of queued
// messages. It is a conflict that the transport and the WebSocket report as
// USER_MESSAGE_QUEUE_FULL, the same refusal the in-process queue gives.
var errQueueFull = errors.Join(
	commerr.ErrConflict,
	elelem.ErrUserMessageQueueFull,
)

// errCompactionPredecessorChanged reports a compaction built on a chain head
// that another compaction has replaced since. It is always joined with
// commerr.ErrConflict.
var errCompactionPredecessorChanged = errors.New(
	"compaction predecessor changed")

var (
	ErrOutputSchemaInvalid = errors.New("output schema is invalid")
	ErrTurnTimeout         = errors.New("turn timeout elapsed")
	// ErrExecutionInboxPending requires continuation before successful finish.
	// Storage and transport return it joined with commerr.ErrConflict.
	ErrExecutionInboxPending = errors.New("execution inbox has pending work")
	// ErrSessionBusy reports a concurrent turn attempt for one session.
	ErrSessionBusy = commerr.ErrLockHeld
	// ErrInvalidPage reports invalid transcript pagination arguments.
	ErrInvalidPage = commerr.ErrValidationFailed

	// ErrRunningTurnSettingsChange reports a message sent while a turn runs
	// that asks for another model, reasoning level, or system prompt. A
	// queued message joins the running turn, so it cannot change how that
	// turn runs. It is always joined with commerr.ErrValidationFailed, and
	// its text is written for the person who sent the message.
	ErrRunningTurnSettingsChange = errors.New(
		"a message sent during a running turn cannot change its model, reasoning, or system prompt", //nolint:lll // One user-facing sentence.
	)

	// The image refusals below are always joined with
	// commerr.ErrValidationFailed, and their text is written for the person
	// who sent the message.

	// ErrImagesNotAccepted reports images sent to a model that does not take
	// image input, by its driver or by its upstream's imageInput setting.
	ErrImagesNotAccepted = errors.New("the model does not accept images")
	// ErrHistoryImagesNotAccepted reports a turn whose replayed history
	// carries images, run on a model that does not take image input.
	ErrHistoryImagesNotAccepted = errors.New(
		"the session history has images and the model does not accept images",
	)
	// ErrImagesNeedNewTurn reports images on a message that joins a running
	// turn or goes to a child agent.
	ErrImagesNeedNewTurn = errors.New(
		"only a message that starts a turn can carry images",
	)
	// ErrTooManyImages reports more images than PEEN_MAX_IMAGES_PER_MESSAGE.
	ErrTooManyImages = errors.New("the message carries too many images")
	// ErrImageTooLarge reports an image over PEEN_MAX_IMAGE_BYTES.
	ErrImageTooLarge = errors.New("an image is larger than the image limit")
	// ErrImageType reports an image whose bytes are not the PNG, JPEG, GIF, or
	// WebP its media type names.
	ErrImageType = errors.New(
		"an image is not PNG, JPEG, GIF, or WebP data matching its media type",
	)
	// ErrMessageTooLarge reports a message over PEEN_MAX_MESSAGE_BYTES.
	ErrMessageTooLarge = errors.New("the message is larger than the limit")
	// ErrSystemPromptTooLarge reports request-supplied system prompt text
	// over PEEN_MAX_SYSTEM_PROMPT_BYTES.
	ErrSystemPromptTooLarge = errors.New(
		"the system prompt is larger than the limit",
	)

	// ErrAgentRunFinished reports a message sent to a child agent that is no
	// longer running, so nothing would ever read it, or a non-terminal event
	// recorded after the run ended. It is always joined with
	// commerr.ErrConflict.
	ErrAgentRunFinished = errors.New("agent has finished")
	// ErrAgentSpaceUnchanged refuses a reconfiguration that names the agent
	// space the workspace already runs in, so nothing is recorded and no
	// worker is stopped. It is always joined with commerr.ErrConflict.
	ErrAgentSpaceUnchanged = errors.New(
		"the workspace already runs in this agent space",
	)
	// ErrAgentRunNotFound reports a message sent to an agent run the session
	// never had. It is always joined with commerr.ErrNotFound.
	ErrAgentRunNotFound = errors.New("agent run not found")
	// ErrTurnLeaseInactive reports a write for a turn whose lease is already
	// released because the turn ended. It is always joined with
	// commerr.ErrInvalidState.
	ErrTurnLeaseInactive = errors.New("inactive turn lease")
	// ErrTurnRoundLimit reports a turn, or a child agent's run, that used
	// every tool round PEEN_MAX_TOOL_ROUNDS or PEEN_MAX_CHILD_AGENT_TURNS
	// allows. It is always joined with commerr.ErrOutOfRange.
	ErrTurnRoundLimit = errors.New("the turn reached its tool round limit")
	// ErrTurnTokenLimit reports a turn, or a child agent's run, whose rounds
	// have billed PEEN_MAX_TURN_TOKENS. It is always joined with
	// commerr.ErrOutOfRange.
	ErrTurnTokenLimit = errors.New("the turn reached its token limit")
)

// AgentSpaceConflictError refuses a request that names an agent space other
// than the workspace session already uses. It matches
// commerr.ErrConflict. Its text names both agent spaces, holds no source
// location or path, and is written for the client that sent the request.
type AgentSpaceConflictError struct {
	Current   string
	Requested string
}

func (e *AgentSpaceConflictError) Error() string {
	return fmt.Sprintf("this workspace runs in agent space %q, not %q",
		e.Current, e.Requested)
}

// Is makes the error match commerr.ErrConflict.
func (e *AgentSpaceConflictError) Is(target error) bool {
	return target == commerr.ErrConflict
}

// IsSessionBusy reports whether err means the session already runs a turn.
// The store reports that as ErrSessionBusy, and a session worker's runtime
// API reports it as commerr.ErrConflict, the class that crosses its
// transport. Other conflicts this package joins with commerr.ErrConflict are
// refusals of something else, not a busy session, so they are excluded: an
// AgentSpaceConflictError and ErrAgentSpaceUnchanged (a refusal to open), a
// full message queue, a finished agent run, pending execution inbox work, and
// a compaction whose predecessor changed.
func IsSessionBusy(err error) bool {
	if conflict := (*AgentSpaceConflictError)(nil); errors.As(err, &conflict) {
		return false
	}

	for _, other := range []error{
		ErrAgentSpaceUnchanged,
		elelem.ErrUserMessageQueueFull,
		ErrAgentRunFinished,
		ErrExecutionInboxPending,
		errCompactionPredecessorChanged,
	} {
		if errors.Is(err, other) {
			return false
		}
	}

	return errors.Is(err, ErrSessionBusy) || errors.Is(err, commerr.ErrConflict)
}
