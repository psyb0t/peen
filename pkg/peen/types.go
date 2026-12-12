package peen

import (
	"encoding/json"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/psyb0t/commander"
	"github.com/psyb0t/elelem"
	"github.com/psyb0t/peen/internal/pkg/harness"
)

// ModelClient is one already-resolved Elelem model made available under a
// qualified "name/model" reference.
//
// Options.Models is this deployment's named Elelem upstream registry: the
// caller has already built or discovered the client, and Peen only resolves
// DefaultModel and CompactionModel references against the map it is given.
type ModelClient struct {
	Client *elelem.Client
	Model  elelem.Model
}

// CompactionMode selects what happens when a turn's transcript exceeds
// Options.MaxContextTokens.
type CompactionMode string

const (
	// CompactionModeDropOldest evicts whole conversation units.
	CompactionModeDropOldest CompactionMode = "drop-oldest"
	// CompactionModeSummarize replaces an eligible completed prefix with a
	// durable summary produced by CompactionModel. It is the effective mode
	// when Options.CompactionMode is empty.
	CompactionModeSummarize CompactionMode = "summarize"
)

// NoRootAgent, as Options.RootAgent, runs the root with no agent instructions
// and every tool. No agent file can have this name.
const NoRootAgent = harness.NoRootAgent

// DefaultRootAgent is the agent an empty Options.RootAgent selects, Peen's
// core general-purpose agent.
const DefaultRootAgent = harness.CorePrefix + "general-purpose"

// Options supplies Peen's explicit runtime dependencies and validated values.
//
// New never reads environment variables, starts Servicepack, opens an HTTP
// listener, or touches global state; every dependency arrives here.
type Options struct {
	// StateDirectory holds SQLite and hook state separately from harness
	// configuration. Empty uses ConfigDirectory with a "-state" suffix.
	StateDirectory string
	// Workspace selects the initial session. Empty captures the working
	// directory once when New runs.
	Workspace string
	// InMemoryStore keeps the transcript in memory. Hook state uses a private
	// temporary directory removed by Close.
	InMemoryStore      bool
	BaseSystemPrompt   string
	AppendSystemPrompt string
	AskTimeout         time.Duration
	DisabledCoreSkills []string
	DisabledCoreAgents []string
	// DisableCoreInstructions leaves Peen's embedded AGENTS.md out of every
	// system prompt.
	DisableCoreInstructions bool
	// DisableBaseSystemPrompt leaves out the embedded base prompt when
	// BaseSystemPrompt is empty and ConfigDirectory has no SYSTEM.md.
	DisableBaseSystemPrompt bool
	// AutoEvolve tells the agent to save the skills and rules it learns in
	// the workspace's .agents/learned. LearnedDirectory is the global learned
	// directory every session reads, .agents/learned inside ConfigDirectory
	// when empty. WritableLearnedDirectory also tells the agent it may save
	// there, which changes what every other session loads.
	AutoEvolve               bool
	LearnedDirectory         string
	WritableLearnedDirectory bool
	ToolLimits               ToolLimits
	AgentLimits              AgentLimits
	HarnessLimits            HarnessLimits
	EventLimits              EventLimits
	Tools                    []Tool
	DisableTools             []string
	ModelResolver            ModelResolver
	Hooks                    map[string]HookHandler
	Filesystem               FS
	WorkspaceID              string
	Harness                  []HarnessLayer
	Logger                   *slog.Logger
	MetricsRegisterer        prometheus.Registerer
	AuditLog                 AuditLogOptions
	CommandRunner            commander.Commander
	// ConfigDirectory must already exist. It holds the optional SYSTEM.md,
	// APPEND_SYSTEM.md, COMPACTION.md and trusted harness files.
	ConfigDirectory string
	// RootAgent names the base agent definition every session starts from.
	// Empty takes DefaultRootAgent. NoRootAgent runs the root with no agent
	// instructions and every tool.
	RootAgent string

	// Models is this deployment's named Elelem upstream registry. Without a
	// ModelResolver, every qualified "name/model" reference DefaultModel or
	// CompactionModel may select must be a key here. With a ModelResolver,
	// Models may be nil.
	Models map[string]ModelClient
	// DefaultModel is the qualified reference the main agent runs on. Without
	// a ModelResolver it must be a key in Models.
	DefaultModel string
	// CompactionModel is the qualified reference the summarizer runs on.
	// Empty takes DefaultModel. Without a ModelResolver, a non-empty value
	// must be a key in Models.
	CompactionModel string

	// MaxContextTokens bounds one request's whole context, prompt and reply
	// together. Zero takes the smaller window of DefaultModel and
	// CompactionModel, or 32768 when neither publishes one.
	MaxContextTokens int
	// OutputReserveTokens is the room kept for the reply inside
	// MaxContextTokens; the prompt gets the rest. Every turn request sends it
	// as the output limit, reasoning included. Zero takes DefaultModel's
	// output limit, or 16384 when it publishes none, capped at a quarter of
	// the context.
	OutputReserveTokens int
	// ResumeAfterCrash lets work a previous process left unfinished continue
	// by itself when the runtime starts. False, the default, pauses it until
	// a turn resumes it.
	ResumeAfterCrash bool
	// ExecutionRetention is how long a completed, failed or cancelled
	// execution keeps its steps, events and workflow history before the
	// retention runner removes them. Zero takes 30 days, and a negative value
	// keeps every execution. It has no effect with InMemoryStore or
	// DisableRetention.
	ExecutionRetention time.Duration
	// RetentionInterval is the time between retention passes, which also
	// compact old rows, delete unused content blobs and return free pages to
	// the file system. Zero takes one hour, and a negative value is refused.
	// The first pass runs after 10 minutes or one interval, whichever is
	// shorter.
	RetentionInterval time.Duration
	// DisableRetention stops New from starting the retention runner. With a
	// file store the runner starts by default.
	DisableRetention bool
	// ModelRequestTimeout bounds each model request, a turn's rounds and a
	// compaction summary alike. It does not bound a whole turn; set
	// MessageRequest.Timeout for that. Zero takes the package default.
	ModelRequestTimeout time.Duration
	// MaxConcurrentTurns bounds turns running at once across every session.
	// Zero takes the internal default; negative disables the bound.
	MaxConcurrentTurns int
	// MaxMessageBytes bounds one caller-supplied message. Zero takes the
	// internal default.
	MaxMessageBytes int
	// MaxQueuedUserMessages bounds messages accepted while a session's turn is
	// active. Zero takes the internal default.
	MaxQueuedUserMessages int
	// MaxSystemPromptBytes bounds one caller-supplied system prompt. Zero
	// takes the internal default.
	MaxSystemPromptBytes int
	// MaxSystemPromptPercent refuses a turn whose assembled system prompt,
	// estimated in tokens, is over this share of MaxContextTokens. Zero takes
	// the internal default of 25; negative turns the check off.
	MaxSystemPromptPercent int
	// MaxStoredMessageBytes bounds one durable transcript row. Zero takes the
	// internal default.
	MaxStoredMessageBytes int
	// MaxImagesPerMessage bounds the images one message carries. Zero takes
	// the internal default of 4.
	MaxImagesPerMessage int
	// MaxImageBytes bounds one image, in a message or one readFile call reads.
	// Zero takes the internal default of 5 MiB. ToolLimits.MaxImageBytes, when
	// set, bounds readFile instead.
	MaxImageBytes int

	// CompactionMode selects what happens over budget. Empty takes
	// CompactionModeSummarize.
	CompactionMode CompactionMode
	// CompactionPrompt overrides the summarizer instructions. Empty reads
	// COMPACTION.md from ConfigDirectory and otherwise takes the embedded
	// default.
	CompactionPrompt string
	// CompactionOutputTokens caps the space a summary gets. Zero takes the
	// internal default.
	CompactionOutputTokens int
	// CompactionSummaryPercent is the share of MaxContextTokens a summary
	// gets, up to CompactionOutputTokens, from 1 to 50. Zero takes the
	// internal default.
	CompactionSummaryPercent int
	// CompactionTargetPercent is the share of the context budget, from 10 to
	// 90, that a summary brings the rest of the request down to, so one
	// compaction makes room for several turns. Zero takes the default of 50;
	// negative summarizes only what the request needs to fit.
	CompactionTargetPercent int

	// MaxToolRounds bounds how many tool rounds one turn may run. Zero takes
	// the internal default.
	MaxToolRounds int
	// MaxConcurrentTools bounds parallel tool execution inside one round.
	// Zero takes the internal default.
	MaxConcurrentTools int
	// ToolTimeout bounds one call of any tool except runCommand and waitJob,
	// hooks included. Those two are bounded by the wait they ask for. Zero
	// takes the internal default.
	ToolTimeout time.Duration
	// MaxToolResultTokens bounds one tool result before it enters context.
	// Zero takes the internal default.
	MaxToolResultTokens int
	// MaxTurnTokens fails a turn, or a child agent's run, before a model
	// round once its rounds have billed this many tokens. Zero sets no
	// limit.
	MaxTurnTokens int64
	// HookCommandTimeout bounds an executable hook action that sets no
	// timeout of its own. Zero takes the internal default.
	HookCommandTimeout time.Duration
	// MaxHookCommandOutput bounds stdout or stderr from an executable hook
	// action. Zero takes the internal default.
	MaxHookCommandOutput int

	// MaxEventWakesPerHour bounds how often an external event may start a
	// turn for one session. Zero takes the deployment default; negative
	// disables the bound.
	MaxEventWakesPerHour int

	// Clock and NewID are deterministic seams for tests. Nil takes time.Now
	// and uuid.New respectively.
	Clock func() time.Time
	NewID func() uuid.UUID
}

// PromptMode controls how a per-message system prompt changes the base
// prompt.
type PromptMode string

const (
	// PromptModeAppend adds the supplied prompt after the base prompt.
	PromptModeAppend PromptMode = "append"
	// PromptModeReplace replaces the base prompt for only the current
	// message.
	PromptModeReplace PromptMode = "replace"
)

// SystemPrompt overrides or extends the base system prompt for one message.
type SystemPrompt struct {
	Content string
	Mode    PromptMode
}

// MessageRequest describes one user message and its optional per-message
// settings.
type MessageRequest struct {
	// OutputSchema is a JSON Schema object the turn's final answer must
	// match. Peen asks the model for a matching JSON answer after the turn's
	// work and returns it in MessageResult.Output. Empty asks for none.
	OutputSchema json.RawMessage
	// Timeout bounds the whole turn. When it elapses Peen cancels the turn and
	// Session.Send returns an error matching ErrTurnTimeout. Zero sets no
	// limit; a negative value or one over a day is refused.
	Timeout         time.Duration
	Model           string
	ReasoningEffort string
	RequestID       string
	To              string
	// Message is the user's text. It must not be empty or whitespace-only.
	Message string
	// SystemPrompt overrides or extends the base system prompt for only this
	// message.
	SystemPrompt *SystemPrompt
	// Images follow Message in the turn's first user message. Only a message
	// that starts a turn may carry them, and only for a model that accepts
	// image input. Peen refuses them otherwise.
	Images []Image
}

// Image is one PNG, JPEG, GIF, or WebP image a message carries.
type Image struct {
	// MediaType is image/png, image/jpeg, image/gif, or image/webp, and must
	// match the bytes.
	MediaType string
	// Data is the raw image, not base64.
	Data []byte
}

// MessageResult carries a final answer or acceptance into an active turn.
type MessageResult struct {
	// Output is the JSON answer matching MessageRequest.OutputSchema. It is
	// empty when no schema was asked for or no answer matched.
	Output json.RawMessage
	// OutputError says why no answer matched OutputSchema. It is empty on
	// success and when no schema was asked for.
	OutputError string
	Message     string
	// Queued reports that an active turn accepted the message. Message is empty
	// because the original turn owns the eventual model response.
	Queued bool
}

// Event is one transport-neutral Chatz-compatible essessey event, or one of
// Peen's own turn lifecycle events, produced while a turn runs. Type is the
// wire event name and Payload is its JSON-encoded body.
type Event struct {
	SessionID string
	RequestID string
	Type      string
	Payload   json.RawMessage
}

// EventSink observes Stream's events in the order Peen produces them.
// Returning an error aborts the active turn.
type EventSink func(Event) error

// MessageOrder controls transcript pagination direction.
type MessageOrder string

const (
	MessageOrderAsc  MessageOrder = "asc"
	MessageOrderDesc MessageOrder = "desc"
)

// ListMessagesRequest describes one bounded transcript page request.
//
// It names no session. Runtime.ListMessages reads the initial workspace
// session's transcript, and Session.Messages takes the same request for any
// session.
type ListMessagesRequest struct {
	// Limit bounds the page size. Zero takes the internal default.
	Limit int
	// Offset skips this many messages from the start of Order's direction.
	Offset int
	// Order selects pagination direction. Empty takes MessageOrderAsc.
	Order MessageOrder
}

// MessageRole classifies who or what produced a transcript message.
type MessageRole string

const (
	// MessageRoleSystem is a notice Peen added to the conversation, such as
	// how the previous turn ended.
	MessageRoleSystem    MessageRole = "system"
	MessageRoleUser      MessageRole = "user"
	MessageRoleAssistant MessageRole = "assistant"
	MessageRoleTool      MessageRole = "tool"
)

// MessageToolCall is one tool call an assistant message requested.
type MessageToolCall struct {
	ID        string
	Name      string
	Arguments map[string]any
}

// Message is one durable transcript record.
type Message struct {
	ID         string
	Sequence   int64
	Role       MessageRole
	Content    string
	CreatedAt  time.Time
	Workspace  string
	Model      string
	Thinking   string
	ToolCallID string
	ToolCalls  []MessageToolCall
	IsError    bool
	Incomplete bool
}

// ListMessagesResult is one complete limit-offset transcript page.
type ListMessagesResult struct {
	Items   []Message
	Limit   int
	Offset  int
	HasMore bool
}

// SessionDetails reports durable identity, metadata and active work.
type SessionDetails struct {
	ID                 string
	Agent              string
	Model              string
	Workspace          string
	CreatedAt          time.Time
	UpdatedAt          time.Time
	LastMessageAt      *time.Time
	MessageCount       int64
	CompletedTurnCount int64
	ActiveTurn         bool
}

// CancelResult reports whether a cancel request was accepted.
type CancelResult struct {
	CancelRequested bool
}
