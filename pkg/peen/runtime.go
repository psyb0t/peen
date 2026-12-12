package peen

import (
	"cmp"
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/peen/internal/pkg/agent"
	internalconfig "github.com/psyb0t/peen/internal/pkg/config"
	"github.com/psyb0t/peen/internal/pkg/db"
	"github.com/psyb0t/peen/internal/pkg/events"
	"github.com/psyb0t/peen/internal/pkg/retention"
	"github.com/psyb0t/peen/internal/pkg/session"
	"github.com/psyb0t/peen/internal/pkg/tools"
)

const (
	defaultMaxEventWakesPerHour = 60
	// defaultModelRequestTimeout mirrors PEEN_MODEL_REQUEST_TIMEOUT's
	// deployment default.
	defaultModelRequestTimeout = 10 * time.Minute
	stateDirectorySuffix       = "-state"
	temporaryStatePrefix       = "peen-state-"

	// defaultLearnedDirectoryParent and defaultLearnedDirectoryName place the
	// default global learned directory at .agents/learned in the config
	// directory, the config layer's own learned directory.
	defaultLearnedDirectoryParent = ".agents"
	defaultLearnedDirectoryName   = "learned"
)

// Runtime owns storage and execution for one or more durable sessions.
// Call Close after the last operation to release its resources.
// Runtime values must not be copied after construction.
type Runtime struct {
	workflows      *embeddedWorkflows
	internal       *agent.Runtime
	handle         *db.Handle
	closeGate      chan struct{}
	closed         atomic.Bool
	stateClosed    atomic.Bool
	store          *session.Store
	options        Options
	temporaryState string
	eventHub       *eventHub
	telemetry      *telemetry
	// retention is nil with an in-memory store or DisableRetention.
	retention *retention.Runner
}

// New builds one Runtime from explicit, validated dependencies.
func New(options Options) (*Runtime, error) {
	if err := options.validate(); err != nil {
		return nil, ctxerrors.Wrap(err, "validate peen options")
	}

	options = options.withDefaults()

	workspace, virtual, err := resolveEmbeddingWorkspace(options)
	if err != nil {
		return nil, err
	}

	configDirectory, stateDirectory, err := resolveEmbeddingDirectories(options)
	if err != nil {
		return nil, err
	}

	models, err := resolveEmbeddingModels(options)
	if err != nil {
		return nil, err
	}

	options, err = options.withContextBudget(models)
	if err != nil {
		return nil, err
	}

	extensions, err := prepareExtensions(options)
	if err != nil {
		return nil, err
	}

	hub := newEventHub(options.EventLimits.SubscriberBuffer)

	configuration, err := configureEmbedding(
		options, configDirectory, workspace, stateDirectory, virtual,
		models, extensions.tools, extensions.callback, hub,
	)
	if err != nil {
		return nil, err
	}

	// One assembly, shared with the HTTP service. Anything that must be true
	// of every runtime, such as settling turns a previous process left
	// running, happens there so an embedding program cannot end up with a
	// differently wired runtime than a deployment gets.
	assembled, err := agent.Assemble(
		context.Background(),
		embeddingAssembly(options, configuration, extensions.readers),
	)
	if err != nil {
		return nil, errors.Join(
			ctxerrors.Wrap(err, "assemble peen runtime"),
			removeTemporaryState(configuration.temporaryState),
			configuration.telemetry.close(),
		)
	}

	return newEmbeddedRuntime(assembled, configuration, options, hub)
}

// Close drains work and releases SQLite. Once closing starts, new calls fail
// with ErrClosed. If ctx expires, admitted work is cancelled; call Close again
// to finish cleanup after it ends. Repeated successful closes are harmless.
func (r *Runtime) Close(ctx context.Context) error {
	if r.closed.Load() {
		return nil
	}

	select {
	case r.closeGate <- struct{}{}:
		defer func() { <-r.closeGate }()
	case <-ctx.Done():
		if err := r.shutdown(ctx); err != nil {
			return ctxerrors.Wrap(err, "cancel closing runtime")
		}

		return nil
	}

	if r.closed.Load() {
		return nil
	}

	if err := r.closeState(ctx); err != nil {
		return err
	}

	if err := removeTemporaryState(r.temporaryState); err != nil {
		return err
	}

	if err := r.telemetry.close(); err != nil {
		return err
	}

	r.eventHub.close()
	r.closed.Store(true)

	return nil
}

// closeState shuts the runtime down and closes SQLite. Once SQLite is closed,
// a retried Close skips it: shutdown reads the database, which no longer
// exists, and only the cleanup after it remains.
func (r *Runtime) closeState(ctx context.Context) error {
	if r.stateClosed.Load() {
		return nil
	}

	r.stopRetention()

	if err := r.shutdown(ctx); err != nil {
		return ctxerrors.Wrap(err, "shut down embedded runtime")
	}

	if err := r.handle.Close(); err != nil {
		return ctxerrors.Wrap(err, "close embedded state")
	}

	r.stateClosed.Store(true)

	return nil
}

func removeTemporaryState(path string) error {
	if path == "" {
		return nil
	}

	if err := os.RemoveAll(path); err != nil {
		return ctxerrors.Wrap(err, "remove temporary hook state")
	}

	return nil
}

// learnedDirectory is the global learned directory an auto-evolving runtime
// reads and names to its agent: Options.LearnedDirectory, or .agents/learned
// in the config directory. It is empty when auto-evolve is off or there is
// neither.
func learnedDirectory(configDirectory string, options Options) string {
	if !options.AutoEvolve {
		return ""
	}

	if options.LearnedDirectory != "" {
		return filepath.Clean(options.LearnedDirectory)
	}

	if configDirectory == "" {
		return ""
	}

	return filepath.Join(
		configDirectory,
		defaultLearnedDirectoryParent,
		defaultLearnedDirectoryName,
	)
}

// toolLimits is ToolLimits with MaxImageBytes taken from the message image
// limit when the tool limit leaves it unset.
func toolLimits(options Options) tools.Limits {
	limits := tools.Limits(options.ToolLimits)
	if limits.MaxImageBytes == 0 {
		limits.MaxImageBytes = options.MaxImageBytes
	}

	return limits
}

// runtimeOptions maps embedding values to the shared assembly pipeline.
func runtimeOptions(
	configDirectory string,
	workspace string,
	models agent.ModelResolver,
	options Options,
) agent.RuntimeOptions {
	return agent.RuntimeOptions{
		Models:              models,
		RootAgent:           options.RootAgent,
		DefaultModel:        options.DefaultModel,
		DefaultWorkspace:    workspace,
		MaxContextTokens:    options.MaxContextTokens,
		OutputReserveTokens: options.OutputReserveTokens,
		ModelRequestTimeout: options.ModelRequestTimeout,
		BaseSystemPrompt:    options.BaseSystemPrompt,
		AppendSystemPrompt:  options.AppendSystemPrompt,

		DisableBaseSystemPrompt:  options.DisableBaseSystemPrompt,
		AutoEvolve:               options.AutoEvolve,
		LearnedDirectory:         learnedDirectory(configDirectory, options),
		WritableLearnedDirectory: options.WritableLearnedDirectory,
		AskTimeout:               options.AskTimeout,
		ToolLimits:               toolLimits(options),
		AgentLimits:              agent.AgentRunLimits(options.AgentLimits),

		MaxSystemPromptBytes:   options.MaxSystemPromptBytes,
		MaxSystemPromptPercent: options.MaxSystemPromptPercent,
		MaxMessageBytes:        options.MaxMessageBytes,
		MaxImagesPerMessage:    options.MaxImagesPerMessage,
		MaxImageBytes:          options.MaxImageBytes,
		MaxConcurrentTurns:     options.MaxConcurrentTurns,
		MaxQueuedUserMessages:  options.MaxQueuedUserMessages,

		CompactionMode: internalconfig.CompactionMode(
			cmp.Or(options.CompactionMode, CompactionModeSummarize),
		),
		CompactionModel:          options.CompactionModel,
		CompactionPrompt:         options.CompactionPrompt,
		CompactionOutputTokens:   options.CompactionOutputTokens,
		CompactionSummaryPercent: options.CompactionSummaryPercent,
		CompactionTargetPercent: compactionTargetPercent(
			options.CompactionTargetPercent,
		),

		MaxToolRounds:        options.MaxToolRounds,
		MaxConcurrentTools:   options.MaxConcurrentTools,
		ToolTimeout:          options.ToolTimeout,
		MaxToolResultTokens:  options.MaxToolResultTokens,
		MaxTurnTokens:        options.MaxTurnTokens,
		HookCommandTimeout:   options.HookCommandTimeout,
		MaxHookCommandOutput: options.MaxHookCommandOutput,

		MaxEventWakesPerHour: options.MaxEventWakesPerHour,
		Events: events.NewBus(events.Options{
			MaxPendingPerSession: options.EventLimits.MaxPendingPerSession,
			MaxSummaryBytes:      options.EventLimits.MaxSummaryBytes,
			MaxDataBytes:         options.EventLimits.MaxDataBytes,
			SubscriberBuffer:     options.EventLimits.SubscriberBuffer,
		}),
		ConfigDirectory: configDirectory,
	}
}

// resolveStartupWorkspace captures the process working directory once while
// the embedded runtime starts.
func resolveStartupWorkspace() (string, error) {
	current, err := os.Getwd()
	if err != nil {
		return "", ctxerrors.Wrap(err, "get current working directory")
	}

	return current, nil
}

// Message runs one durable turn to completion and returns its final answer.
func (r *Runtime) Message(
	ctx context.Context,
	request MessageRequest,
) (MessageResult, error) {
	return r.Session(r.internal.SessionID().String()).Send(ctx, request, nil)
}

// Stream runs one durable turn, delivering each event to sink as Peen
// produces it, then returns the same final answer Message would. It shares
// the same execution pipeline as Message; only event delivery differs.
func (r *Runtime) Stream(
	ctx context.Context,
	request MessageRequest,
	sink EventSink,
) (MessageResult, error) {
	return r.Session(r.internal.SessionID().String()).Send(ctx, request, sink)
}

// ListMessages reads one bounded page of this workspace's transcript.
func (r *Runtime) ListMessages(
	ctx context.Context,
	request ListMessagesRequest,
) (ListMessagesResult, error) {
	ctx, finish, err := r.internal.BeginOperation(ctx)
	if err != nil {
		return ListMessagesResult{}, ctxerrors.Wrap(
			err,
			"read initial messages",
		)
	}
	defer finish()

	params, err := toListMessagesParams(request, r.internal.SessionID())
	if err != nil {
		return ListMessagesResult{}, ctxerrors.Wrap(
			err,
			"read initial messages",
		)
	}

	page, err := r.internal.ListMessages(ctx, params)
	if err != nil {
		return ListMessagesResult{}, ctxerrors.Wrap(
			err,
			"list session messages",
		)
	}

	result, err := toListMessagesResult(*page)
	if err != nil {
		return ListMessagesResult{}, ctxerrors.Wrap(err, "convert message page")
	}

	return result, nil
}

// Details reads this workspace's read-only metadata.
func (r *Runtime) Details(ctx context.Context) (SessionDetails, error) {
	ctx, finish, err := r.internal.BeginOperation(ctx)
	if err != nil {
		return SessionDetails{}, ctxerrors.Wrap(err, "read initial session")
	}
	defer finish()

	stored, err := r.internal.Session(ctx, r.internal.SessionID())
	if err != nil {
		return SessionDetails{}, ctxerrors.Wrap(err, "get workspace details")
	}

	return toSessionDetails(*stored), nil
}

// Cancel requests cancellation of this workspace's active turn and every
// child agent still running in it. It is idempotent: with no active turn and
// no running child it reports CancelRequested false rather than failing.
func (r *Runtime) Cancel(ctx context.Context) (CancelResult, error) {
	ctx, finish, err := r.internal.BeginOperation(ctx)
	if err != nil {
		return CancelResult{}, ctxerrors.Wrap(err, "cancel initial session")
	}
	defer finish()

	response, err := r.internal.CancelSession(ctx, r.internal.SessionID())
	if err == nil {
		_, err = r.internal.PauseSessionWorkflows(ctx)
	}

	if err != nil {
		return CancelResult{}, ctxerrors.Wrap(err, "cancel the active turn")
	}

	return CancelResult{CancelRequested: response.CancelRequested}, nil
}

// compactionTargetPercent maps Options.CompactionTargetPercent to the
// runtime's value, where zero turns the target off: zero here takes the
// default, and a negative value turns it off.
func compactionTargetPercent(percent int) int {
	switch {
	case percent == 0:
		return internalconfig.DefaultCompactionTargetPercent
	case percent < 0:
		return 0
	default:
		return percent
	}
}

// translateTurnError maps the internal runtime's transport-neutral turn
// failures onto the same commerr sentinels the HTTP surface returns, so an
// embedding caller sees one consistent error vocabulary regardless of
// transport. A turn timeout is checked before cancellation, because Peen
// stops a timed-out turn by cancelling it.
func translateTurnError(err error) error {
	if errors.Is(err, ErrTurnTimeout) {
		return ctxerrors.Wrap(ErrTurnTimeout, "turn deadline elapsed")
	}

	if errors.Is(err, session.ErrSessionBusy) {
		return ctxerrors.Wrap(
			commerr.ErrConflict,
			"session already has an active turn",
		)
	}

	if errors.Is(err, context.Canceled) {
		return ctxerrors.Wrap(commerr.ErrCancelled, "turn was cancelled")
	}

	return err
}
