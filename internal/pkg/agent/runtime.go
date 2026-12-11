package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/psyb0t/commander"
	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/ctxscope"
	"github.com/psyb0t/elelem"
	"github.com/psyb0t/essessey"
	"github.com/psyb0t/essessey/elelemstream"
	"github.com/psyb0t/peen/internal/pkg/config"
	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/psyb0t/peen/internal/pkg/events"
	"github.com/psyb0t/peen/internal/pkg/harness"
	"github.com/psyb0t/peen/internal/pkg/hooks"
	"github.com/psyb0t/peen/internal/pkg/mcptools"
	"github.com/psyb0t/peen/internal/pkg/metrics"
	"github.com/psyb0t/peen/internal/pkg/publicerror"
	"github.com/psyb0t/peen/internal/pkg/runtimecontext"
	"github.com/psyb0t/peen/internal/pkg/session"
	"github.com/psyb0t/peen/internal/pkg/tools"
	"github.com/psyb0t/peen/internal/pkg/workspacefs"
)

// Runtime executes durable transport-neutral Peen turns.
type Runtime struct {
	turnTimeout          time.Duration
	outputSchemaAttempts int
	maxOutputSchemaBytes int
	fileRecoveryMutex    sync.Mutex
	fileRecoveryActors   map[fileRecoveryActor]*fileRecoveryCache
	fileRecoveryClock    uint64
	workflowManaged      bool
	workflowMutex        sync.RWMutex
	workflowRunner       *nativeWorkflowRunner
	childRecoveryMutex   sync.Mutex
	childMessageMutex    sync.Mutex
	recoveredSessions    map[uuid.UUID]bool
	logger               *slog.Logger
	commandRunner        commander.Commander
	filesystem           workspacefs.FS
	virtualFilesystem    bool
	disableProcessTools  bool
	hookCallback         func(
		context.Context,
		hooks.Invocation,
	) (hooks.Outcome, error)
	hookCommandRunner hooks.CommandRunner
	extraTools        []elelem.Tool
	mcp               *mcptools.Manager
	// mcpElicitations counts the MCP server questions the user was asked,
	// so an MCP call's result can say one was asked while it ran.
	mcpElicitations atomic.Int64
	disableTools    []string
	observeEvent    func(uuid.UUID, Event)
	lifecycle       runtimeLifecycle
	store           session.Storage
	resolver        HarnessResolver
	models          ModelResolver

	// workerGenerationID names the worker process this runtime runs inside. It
	// is zero for the direct pkg/peen form, which has no control plane to
	// attribute turns to.
	workerGenerationID uuid.UUID

	rootAgent           string
	defaultModel        string
	defaultWorkspace    string
	sessionID           uuid.UUID
	maxContextTokens    int
	outputReserveTokens int
	modelRequestTimeout time.Duration
	baseSystemPrompt    string
	now                 func() time.Time

	maxSystemPromptBytes  int
	maxMessageBytes       int
	maxQueuedUserMessages int
	maxImagesPerMessage   int
	maxImageBytes         int
	// systemPromptTokenLimit is the largest assembled system prompt a turn or
	// child launch may send, in estimated tokens. Zero turns the check off.
	systemPromptTokenLimit int

	// turnSlots bounds concurrent turns across every session. A nil channel
	// disables the bound, which is what an embedding caller that wants none
	// gets.
	turnSlots chan struct{}

	// userMessageQueues guards one bounded Elelem queue for each currently
	// running session turn. It is deliberately process local because Elelem
	// owns delivery only inside that request loop.
	userMessageQueuesMutex sync.Mutex
	userMessageQueues      map[uuid.UUID]*activeUserMessageQueue

	// admissions makes "join the running turn's queue" and "start a turn and
	// register its queue" one decision per session, so a message that
	// arrives while a turn is starting waits and then queues instead of
	// finding the lease taken and no queue yet.
	admissions *session.AdmissionGate

	compactionMode    config.CompactionMode
	compactionOptions compactionOptions

	toolLimits           tools.Limits
	commandEnvironment   []string
	maxToolRounds        int
	maxConcurrentTools   int
	toolTimeout          time.Duration
	maxToolResultTokens  int
	maxTurnTokens        int64
	hookCommandTimeout   time.Duration
	maxHookCommandOutput int
	hookStateRoot        string
	resumeAfterCrash     bool
	eventBus             *events.Bus
	// Serialize notice publication with consumption of its durable row.
	noticeGate               rootCallbackGate
	publishedQuestionNotices map[uuid.UUID]struct{}
	metrics                  *metrics.Metrics
	wakes                    *wakeLimiter
	askTimeout               time.Duration

	// wakeRunnerMutex guards wakeRunner, which the controller sets after the
	// runtime is built and events may already be arriving.
	wakeRunnerMutex sync.RWMutex
	wakeRunner      WakeRunner

	// jobsMutex guards jobs. A job registry is per SESSION, not per turn,
	// because a command started in one turn must still be visible, readable
	// and killable in a later one.
	jobsMutex sync.Mutex
	jobs      map[uuid.UUID]*tools.JobRegistry

	agentLimits     AgentRunLimits
	configDirectory string

	autoEvolve bool
	// writableLearnedDirectory is the global learned directory the agent is
	// told it may write, or empty when it may only read it.
	writableLearnedDirectory string
	writableConfigDirectory  bool

	// agentRunsMutex guards agentRuns. An agent run registry is per SESSION,
	// exactly like jobs above, so a run started by one turn stays listable,
	// followable, and cancellable from a later one.
	agentRunsMutex sync.Mutex
	agentRuns      map[uuid.UUID]*AgentRunRegistry
}

// turnBasis is what one turn resolves before its durable record exists.
type turnBasis struct {
	// storedSession is the durable session this turn belongs to, resolved
	// before the turn is recorded so a turn never runs against a session the
	// caller is not entitled to or that does not exist.
	storedSession     *models.Session
	workspace         string
	directorySequence int64
	modelReference    string
	model             ModelClient
	snapshot          harness.Snapshot
	systemPrompt      string
	contextHash       string
	promptHash        string
}

// promptAssembly is one turn's assembled prompt beside the map back to the
// durable rows it was built from.
type promptAssembly struct {
	outputSchema string
	prompt       elelem.Prompt
	plan         reconstructionPlan
	active       *models.Compaction

	// skills are the messages that follow the turn's user message, and ledger
	// records every skill the conversation now holds.
	skills []skillMessage
	ledger *skillLedger
}

// turnOpening bundles what opening a turn's prompt produced, including any
// events the session accumulated while nothing was running.
type turnOpening struct {
	opened         *session.OpenSessionResult
	assembly       promptAssembly
	pendingBatch   events.Batch
	pendingEvents  string
	publishPending bool
}

type preparedTurn struct {
	deadline        *turnDeadline
	releaseTurnSlot func()
	deferredInboxID *uuid.UUID
	input           TurnRequest
	opened          *session.OpenSessionResult
	lease           session.Lease
	modelReference  string
	rootAgent       string
	model           ModelClient
	reasoningEffort elelem.ReasoningEffort
	prompt          elelem.Prompt
	compactor       *compactor
	origin          *TurnOrigin

	// publisher fans one turn's protocol events to every destination the mode
	// needs. Both modes always include the transcript sink, so the durable
	// record does not depend on how the caller asked for the answer.
	publisher *essessey.Publisher
	// adapter turns Elelem's callbacks into correctly indexed content blocks.
	// The block arithmetic lives upstream so this package cannot get it wrong.
	adapter *elelemstream.Adapter

	workspace          string
	contextHash        string
	promptHash         string
	turn               *runtimeTurn
	executor           *tools.JobExecutor
	workerGenerationID string
	eventBus           *events.Bus
	drainNotices       func(context.Context, uuid.UUID) (events.Batch, error)
	pendingEvents      string
	snapshot           harness.Snapshot
	skillLedger        *skillLedger
	toolHooks          *toolHookRuntime
	userMessages       *activeUserMessageQueue
	workflowInbox      bool

	// peekNotices reads the pending notices without consuming them. A turn
	// with it delivers notices through noticeClaims and the checkpoint of the
	// message that carries them, and ackNotices clears them from the live bus
	// once they are claimed.
	peekNotices  func(context.Context, uuid.UUID) (events.Batch, error)
	ackNotices   func(uuid.UUID, events.Batch)
	noticeClaims *noticeClaims
}

// NewRuntime validates the dependencies shared by every Peen turn.
//
//nolint:funlen // Option mapping stays together.
func NewRuntime(ctx context.Context, options RuntimeOptions) (*Runtime, error) {
	ctx = runtimecontext.WithLogger(ctx, options.Logger)
	if err := options.validate(); err != nil {
		return nil, err
	}

	if err := resolveRuntimeBaseSystemPrompt(&options); err != nil {
		return nil, err
	}

	options = options.withMessageDefaults().withToolDefaults()

	compactionMode, compaction, err := compactionSettings(options)
	if err != nil {
		return nil, err
	}

	startup, err := openStartupSession(ctx, options)
	if err != nil {
		return nil, err
	}

	runtime := &Runtime{
		fileRecoveryActors:  make(map[fileRecoveryActor]*fileRecoveryCache),
		workflowManaged:     options.WorkflowManaged,
		recoveredSessions:   map[uuid.UUID]bool{},
		filesystem:          options.Filesystem,
		virtualFilesystem:   options.VirtualFilesystem,
		disableProcessTools: options.DisableProcessTools,
		hookCallback:        options.HookCallback,
		hookCommandRunner:   options.HookCommandRunner,
		logger:              options.Logger,
		commandRunner:       options.CommandRunner,
		extraTools:          options.Tools,
		mcp:                 options.MCP,
		disableTools:        options.DisableTools,
		observeEvent:        options.ObserveEvent,
		store:               options.Store,
		resolver:            options.Resolver,
		models:              options.Models,
		workerGenerationID:  options.WorkerGenerationID,

		rootAgent:            options.RootAgent,
		defaultModel:         options.DefaultModel,
		defaultWorkspace:     startup.workspace,
		sessionID:            startup.id,
		maxContextTokens:     options.MaxContextTokens,
		outputReserveTokens:  options.OutputReserveTokens,
		modelRequestTimeout:  options.ModelRequestTimeout,
		turnTimeout:          options.TurnTimeout,
		outputSchemaAttempts: outputAttempts(options.OutputSchemaAttempts),
		maxOutputSchemaBytes: outputSchemaBound(options.MaxOutputSchemaBytes),
		baseSystemPrompt:     options.BaseSystemPrompt,
		now:                  time.Now,

		maxSystemPromptBytes:  options.MaxSystemPromptBytes,
		maxMessageBytes:       options.MaxMessageBytes,
		maxQueuedUserMessages: options.MaxQueuedUserMessages,
		maxImagesPerMessage:   options.MaxImagesPerMessage,
		maxImageBytes:         options.MaxImageBytes,
		systemPromptTokenLimit: systemPromptTokenLimit(
			options.MaxContextTokens,
			options.MaxSystemPromptPercent,
		),
		turnSlots:         newTurnSlots(options.MaxConcurrentTurns),
		userMessageQueues: map[uuid.UUID]*activeUserMessageQueue{},
		admissions:        session.NewAdmissionGate(),

		compactionMode:       compactionMode,
		compactionOptions:    compaction,
		toolLimits:           options.ToolLimits,
		commandEnvironment:   options.CommandEnvironment,
		maxToolRounds:        options.MaxToolRounds,
		maxConcurrentTools:   options.MaxConcurrentTools,
		toolTimeout:          options.ToolTimeout,
		maxToolResultTokens:  options.MaxToolResultTokens,
		maxTurnTokens:        options.MaxTurnTokens,
		hookCommandTimeout:   options.HookCommandTimeout,
		maxHookCommandOutput: options.MaxHookCommandOutput,
		hookStateRoot:        options.HookStateRoot,
		resumeAfterCrash:     options.ResumeAfterCrash,
		eventBus:             options.Events,
		metrics:              options.Metrics,
		wakes:                newWakeLimiter(options.MaxEventWakesPerHour),
		askTimeout:           options.AskTimeout,
		jobs:                 map[uuid.UUID]*tools.JobRegistry{},
		agentLimits:          options.AgentLimits.withDefaults(),
		configDirectory:      options.ConfigDirectory,
		agentRuns:            map[uuid.UUID]*AgentRunRegistry{},

		autoEvolve:               options.AutoEvolve,
		writableLearnedDirectory: options.writableLearnedDirectory(),
		writableConfigDirectory:  options.WritableConfigDirectory,
	}
	runtime.observeEvent = runtime.fileRecoveryObserver(ctx,
		options.ObserveEvent)

	if startup.id != uuid.Nil {
		if err := runtime.recoverSessionChildren(ctx, startup.id); err != nil {
			return nil, ctxerrors.Wrap(err, "recover startup children")
		}
	}

	runtime.wireIdleWakeRecheck()
	// MCP servers ask the user through this runtime's turns.
	runtime.mcp.SetElicitor(runtime.elicitMCP)

	return runtime, nil
}

// startupSession is the session a runtime begins life attached to. Its zero
// value is a runtime with no session, which is how the control surface starts.
type startupSession struct {
	id        uuid.UUID
	workspace string
}

// openStartupSession attaches a runtime to the one session it serves.
//
// A worker names that session directly, because its controller already
// resolved the workspace against the workspace policy and created the row. An
// embedded runtime names only a workspace and opens it here. A runtime with
// neither creates no session row, because the control surface must start empty
// and wait to be told which workspace a client wants.
func openStartupSession(
	ctx context.Context,
	options RuntimeOptions,
) (startupSession, error) {
	if options.StartupSessionID != uuid.Nil {
		return resumeStartupSession(ctx, options)
	}

	if options.DefaultWorkspace == "" {
		return startupSession{}, nil
	}

	opened, err := options.Store.OpenWorkspace(
		ctx,
		options.DefaultWorkspace,
		session.OpenSessionOptions{
			RootAgent: options.RootAgent,
			ModelID:   options.DefaultModel,
		},
	)
	if err != nil {
		return startupSession{}, ctxerrors.Wrap(
			err,
			"open workspace session",
		)
	}

	return startupSession{
		id:        opened.Session.ID,
		workspace: opened.Session.Workspace,
	}, nil
}

// resumeStartupSession attaches to a session the caller already knows.
func resumeStartupSession(
	ctx context.Context,
	options RuntimeOptions,
) (startupSession, error) {
	opened, err := options.Store.CreateOrResume(
		ctx,
		&options.StartupSessionID,
		session.OpenSessionOptions{
			RootAgent: options.RootAgent,
			ModelID:   options.DefaultModel,
		},
	)
	if err != nil {
		return startupSession{}, ctxerrors.Wrap(
			err,
			"resume the startup session",
		)
	}

	workspace := opened.Session.Workspace
	if workspace == "" {
		workspace = options.DefaultWorkspace
	}

	return startupSession{
		id:        opened.Session.ID,
		workspace: workspace,
	}, nil
}

func resolveRuntimeBaseSystemPrompt(options *RuntimeOptions) error {
	explicitBase := options.BaseSystemPrompt != ""
	if options.BaseSystemPrompt == "" {
		fallback := defaultSystemPrompt
		if options.DisableBaseSystemPrompt {
			fallback = ""
		}

		load := loadSystemPrompt
		if options.AppendSystemPrompt != "" {
			load = loadBaseSystemPrompt
		}

		deploymentPrompt, err := load(options.ConfigDirectory, fallback)
		if err != nil {
			return ctxerrors.Wrap(err, "load deployment system prompt")
		}

		options.BaseSystemPrompt = deploymentPrompt
	}

	if options.VirtualFilesystem && !explicitBase {
		if err := resolveWorkspaceSystemPrompt(options); err != nil {
			return err
		}
	}

	options.BaseSystemPrompt = joinSystemSections(
		options.BaseSystemPrompt,
		options.AppendSystemPrompt,
	)

	return nil
}

func resolveWorkspaceSystemPrompt(options *RuntimeOptions) error {
	replacement, err := readFilesystemPrompt(
		options.Filesystem,
		systemPromptFileName,
	)
	if err != nil {
		return ctxerrors.Wrap(err, "load workspace system prompt")
	}

	if replacement != "" {
		options.BaseSystemPrompt = replacement
	}

	if options.AppendSystemPrompt != "" {
		return nil
	}

	appended, err := readFilesystemPrompt(
		options.Filesystem,
		appendSystemPromptFileName,
	)
	if err != nil {
		return ctxerrors.Wrap(err, "load workspace append prompt")
	}

	options.BaseSystemPrompt = joinSystemSections(
		options.BaseSystemPrompt,
		appended,
	)

	return nil
}

// Run resolves context, records the turn, and runs the selected Elelem model.
//
// A message for a session whose turn is running or starting joins that turn's
// queue and returns at once with Queued set. Messages for one session are
// admitted one at a time, but only until each is admitted: a started turn lets
// the next message in once its opening events are out and its queue accepts
// messages, not when it ends.
func (r *Runtime) Run(
	ctx context.Context,
	input TurnRequest,
) (*TurnResult, error) {
	ctx, finish, err := r.BeginOperation(ctx)
	if err != nil {
		return nil, err
	}
	defer finish()

	if err := r.validateTurnInput(input); err != nil {
		return nil, err
	}

	ctx, admitted, err := r.admitRequest(ctx, input)
	if err != nil {
		return nil, ctxerrors.Wrap(err, "admit the turn request")
	}
	defer admitted.close()

	input = admitted.input
	releaseAdmission := admitted.ticket.Release

	if result, handled, err := r.queueActiveUserMessage(ctx, input); handled {
		return result, err
	}

	input = r.withTurnDeadline(input)

	runner := r.nativeWorkflowRunner()
	if err := requireNativeWorkflow(runner, input); err != nil {
		return nil, err
	}

	release, err := r.acquireTurnSlot(ctx)
	if err != nil {
		return nil, err
	}
	defer func() {
		if release != nil {
			release()
		}
	}()

	prepared, err := r.prepareTurn(ctx, input)
	if err != nil {
		return nil, ctxerrors.Wrap(err, "prepare agent turn")
	}

	// The runtime publishes protocol events to the transcript and the caller's
	// optional live sink from one source of truth.
	prepared.attachPublisher(ctx)

	if runner != nil {
		prepared.releaseTurnSlot = sync.OnceFunc(release)
		release = nil

		return runner.run(ctx, prepared, releaseAdmission)
	}

	return r.runLease(ctx, prepared, releaseAdmission)
}

// requireNativeWorkflow refuses a request that needs a workflow runner on a
// runtime that has none, before the request creates anything.
func requireNativeWorkflow(
	runner *nativeWorkflowRunner,
	input TurnRequest,
) error {
	if runner != nil || !requiresNativeWorkflow(input) {
		return nil
	}

	return ctxerrors.Wrap(
		commerr.ErrInvalidState, "turn settings require native workflows")
}

// attachPublisher builds the turn's publisher over the sinks given, always
// including the transcript sink, and binds a fresh adapter to it.
func (p *preparedTurn) attachPublisher(ctx context.Context) {
	p.publisher = essessey.NewPublisher(ctx, transcriptSink{turn: p.turn})
	p.adapter = elelemstream.New(p.publisher)
}

// newTurnSlots builds the global turn semaphore. A negative bound disables it
// entirely, which an embedding caller can ask for deliberately.
func newTurnSlots(maxConcurrentTurns int) chan struct{} {
	if maxConcurrentTurns < 0 {
		return nil
	}

	if maxConcurrentTurns == 0 {
		maxConcurrentTurns = defaultMaxConcurrentTurns
	}

	return make(chan struct{}, maxConcurrentTurns)
}

// acquireTurnSlot bounds how many turns run at once across every session.
//
// It waits rather than rejecting: the per-session lease already answers "this
// session is busy" with a conflict, and this bound exists to cap what the
// process does at once, not to turn away callers. A caller that will not wait
// cancels its own context, which is what ends the wait.
//
// Child agents do not take a slot. They run inside a parent turn that already
// holds one, so charging them again would let a deep enough chain deadlock
// against its own ancestors.
func (r *Runtime) acquireTurnSlot(ctx context.Context) (func(), error) {
	if r.turnSlots == nil {
		return func() {}, nil
	}

	select {
	case r.turnSlots <- struct{}{}:
		return func() { <-r.turnSlots }, nil
	case <-ctx.Done():
		return nil, ctxerrors.Wrap(ctx.Err(), "wait for a concurrent turn slot")
	}
}

// withRequestID gives a request with no ID one, so the turn's logs, hooks and
// stored rows all name the same ID.
func withRequestID(input TurnRequest) TurnRequest {
	if input.RequestID == uuid.Nil {
		input.RequestID = uuid.New()
	}

	return input
}

//nolint:funlen // Turn creation has one contiguous failure-safe lease boundary.
func (r *Runtime) prepareTurn(
	ctx context.Context,
	input TurnRequest,
) (*preparedTurn, error) {
	input = withRequestID(input)

	requestCtx := ctxscope.Set(
		ctx,
		ctxscope.Attr("request_id", input.RequestID.String()),
	)
	runtimecontext.Logger(requestCtx).Info(
		"agent turn requested",
		"user_message_bytes", len(input.Message),
		"user_message_sha256", hash(input.Message),
		"requested_model", input.Model,
	)

	basis, err := r.resolveTurnBasis(ctx, input)
	if err != nil {
		return nil, err
	}

	opening, err := r.openPromptWithEvents(
		ctx,
		input,
		basis.systemPrompt,
		basis.storedSession,
		basis.snapshot,
		basis.directorySequence,
	)
	if err != nil {
		return nil, err
	}

	if err := requireHistoryImageInput(basis.model,
		opening.assembly.prompt); err != nil {
		return nil, err
	}

	turn, lease, openErr := r.openTurn(ctx, input, basis.workspace, &opening)
	if turn == nil {
		return nil, openErr
	}

	turn.observer = r.sessionObserver(opening.opened.Session.ID)

	prepared := &preparedTurn{
		input:           input,
		opened:          opening.opened,
		lease:           lease,
		modelReference:  basis.modelReference,
		model:           basis.model,
		reasoningEffort: input.ReasoningEffort,
		prompt:          opening.assembly.prompt,
		origin:          input.Origin,
		workspace:       basis.workspace,
		contextHash:     basis.contextHash,
		promptHash:      basis.promptHash,
		turn:            turn,
		eventBus:        r.eventBus,
		drainNotices:    r.drainPendingEvents,
		peekNotices:     r.peekPendingEvents,
		ackNotices:      r.acknowledgeNoticeBatch,
		noticeClaims:    &noticeClaims{},
		pendingEvents:   opening.pendingEvents,
		snapshot:        basis.snapshot,
		skillLedger:     opening.assembly.ledger,
	}

	if openErr != nil {
		return nil, r.finalizeFailedTurn(ctx, prepared, openErr)
	}

	executor, generationID, err := r.openTurnExecutor(
		ctx,
		basis,
		opening,
		lease,
	)
	if err != nil {
		return nil, r.finalizeFailedTurn(ctx, prepared, err)
	}

	prepared.executor = executor
	// A runtime with no worker generation records an empty reference rather
	// than the zero UUID, so a reader can tell "no control plane" from "some
	// generation whose ID happens to be zero".
	prepared.workerGenerationID = workerGenerationReference(generationID)
	prepared.turn.workerGenerationID = prepared.workerGenerationID

	toolHooks, err := r.newToolHookRuntime(prepared)
	if err != nil {
		return nil, r.finalizeFailedTurn(ctx, prepared, err)
	}

	prepared.toolHooks = toolHooks

	turnCompactor, err := r.newTurnCompactor(opening, prepared)
	if err != nil {
		return nil, r.finalizeFailedTurn(ctx, prepared, err)
	}

	prepared.compactor = turnCompactor
	if err := r.prepareOpeningHooks(ctx, prepared); err != nil {
		return nil, r.finalizeFailedTurn(ctx, prepared, err)
	}

	return prepared, nil
}

// resolveTurnBasis settles everything a turn needs before its durable record
// exists, so nothing that can still be rejected happens after the lease.
func (r *Runtime) resolveTurnBasis(
	ctx context.Context,
	input TurnRequest,
) (turnBasis, error) {
	storedSession, modelReference, err := r.resolveInput(ctx, input)
	if err != nil {
		return turnBasis{}, ctxerrors.Wrap(err, "resolve input")
	}

	// The servers come up to date before the system prompt is built, so the
	// turn's prompt carries the instructions of the servers it can call. A
	// session with no mcp.json when its worker started may have one now.
	r.mcp.Refresh(ctx)

	directory, err := r.currentDirectoryRecord(
		ctx, storedSession.ID, storedSession.Workspace,
	)
	if err != nil {
		return turnBasis{}, ctxerrors.Wrap(err, "resolve current directory")
	}

	workspace := directory.directory
	if saved := deferredRootFromContext(ctx); saved != nil {
		workspace = saved.request.Workspace
	}

	model, err := r.models.ResolveModel(modelReference)
	if err != nil {
		return turnBasis{}, ctxerrors.Wrap(err, "resolve model")
	}

	if err := requireImageInput(model, input.Images); err != nil {
		return turnBasis{}, err
	}

	snapshot,
		systemPrompt,
		contextHash,
		promptHash,
		err := r.resolveContext(
		ctx,
		input,
		workspace,
	)
	if err != nil {
		return turnBasis{}, ctxerrors.Wrap(err, "resolve context")
	}

	return turnBasis{
		storedSession:     storedSession,
		workspace:         workspace,
		directorySequence: directory.sequence,
		modelReference:    modelReference,
		model:             model,
		snapshot:          snapshot,
		systemPrompt:      systemPrompt,
		contextHash:       contextHash,
		promptHash:        promptHash,
	}, nil
}

func (r *Runtime) resolveContext(
	ctx context.Context,
	input TurnRequest,
	workspace string,
) (harness.Snapshot, string, string, string, error) {
	snapshot, err := r.resolveDirectory(workspace)
	if err != nil {
		return harness.Snapshot{}, "", "", "", ctxerrors.Wrap(
			err,
			"resolve harness context",
		)
	}

	logHarnessWarnings(ctx, snapshot.Warnings())

	// A reference to a skill that does not exist refuses the message before
	// anything is stored. The skill messages themselves are built once the
	// session history says which skills the conversation already holds.
	if err := validateRootSkillReferences(ctx, snapshot, input); err != nil {
		return harness.Snapshot{}, "", "", "", err
	}

	systemPrompt, contextHash, promptHash, err := r.resolveSystemPrompt(
		ctx,
		snapshot,
		input,
		workspace,
	)
	if err != nil {
		return harness.Snapshot{}, "", "", "", err
	}

	return snapshot, systemPrompt, contextHash, promptHash, nil
}

func (r *Runtime) resolveSystemPrompt(
	ctx context.Context,
	snapshot harness.Snapshot,
	input TurnRequest,
	workspace string,
) (string, string, string, error) {
	systemPrompt, err := r.systemPrompt(snapshot, input, workspace)
	if err != nil {
		return "", "", "", ctxerrors.Wrap(err, "build system prompt")
	}

	if r.nativeWorkflowRunner() == nil {
		systemPrompt, err = r.appendPreUserHookContext(
			ctx, snapshot, workspace, input, systemPrompt,
		)
		if err != nil {
			return "", "", "", ctxerrors.Wrap(err,
				"run pre-user-message hooks")
		}
	}

	contextHash, promptHash, err := r.saveSnapshots(
		ctx,
		snapshot,
		systemPrompt,
		systemPrompt,
	)
	if err != nil {
		return "", "", "", ctxerrors.Wrap(err, "save harness snapshots")
	}

	return systemPrompt, contextHash, promptHash, nil
}

func (r *Runtime) openPrompt(
	ctx context.Context,
	input TurnRequest,
	systemPrompt string,
	stored *models.Session,
	snapshot harness.Snapshot,
	directorySequence int64,
) (*session.OpenSessionResult, promptAssembly, error) {
	firstTurn, err := r.isFirstTurn(ctx, stored.ID)
	if err != nil {
		return nil, promptAssembly{}, err
	}

	// Created means "this turn is the session's first", which is what
	// sessionStart and TurnResult.Created report.
	opened := &session.OpenSessionResult{
		Session: stored,
		Created: firstTurn,
	}

	history, prompt, plan, err := r.historyPrompt(ctx, opened.Session.ID,
		systemPrompt)
	if err != nil {
		return nil, promptAssembly{}, err
	}

	skillHistory := make([]*models.Message, 0, len(history.Messages))
	for _, message := range history.Messages {
		if message.Sequence > directorySequence {
			skillHistory = append(skillHistory, message)
		}
	}

	ledger := r.newTurnSkillLedger(skillHistory)

	skills, err := rootInputSkills(ctx, snapshot, ledger, input)
	if err != nil {
		return nil, promptAssembly{}, err
	}

	ledger.recordMessages(skills)

	prompt = prompt.User(contentWithImages(input.Message, input.Images)...)

	prompt, outputSchema, err := outputSchemaPrompt(prompt, input.OutputSchema)
	if err != nil {
		return nil, promptAssembly{}, err
	}

	for _, skill := range skills {
		prompt = prompt.UserText(skill.text)
	}

	return opened, promptAssembly{
		outputSchema: outputSchema,
		prompt:       prompt,
		plan:         plan,
		active:       history.Compaction,
		skills:       skills,
		ledger:       ledger,
	}, nil
}

// historyPrompt loads the session's completed history with its images and
// builds the prompt it replays.
func (r *Runtime) historyPrompt(
	ctx context.Context,
	sessionID uuid.UUID,
	systemPrompt string,
) (*session.History, elelem.Prompt, reconstructionPlan, error) {
	history, err := r.store.CompletedHistory(ctx, sessionID)
	if err != nil {
		return nil, elelem.Prompt{}, reconstructionPlan{},
			ctxerrors.Wrap(err, "load completed history")
	}

	images, err := loadMessageImages(ctx, r.store,
		messageImageColumns(history.Messages))
	if err != nil {
		return nil, elelem.Prompt{}, reconstructionPlan{},
			ctxerrors.Wrap(err, "load history images")
	}

	prompt, plan, err := promptFromHistory(systemPrompt, history, images)
	if err != nil {
		return nil, elelem.Prompt{}, reconstructionPlan{},
			ctxerrors.Wrap(err, "assemble persisted history")
	}

	return history, prompt, plan, nil
}

// newTurnSkillLedger returns the skills a turn counts as already delivered.
//
// Under summarize the stored history is exactly what the model sees, minus
// what a compaction replaced, so earlier deliveries count. Under drop-oldest
// Peen stores no compaction and Elelem leaves old messages out of the request
// on its own, so an earlier delivery may no longer reach the model. Only the
// skills this turn delivers count there.
func (r *Runtime) newTurnSkillLedger(
	history []*models.Message,
) *skillLedger {
	if r.compactionMode != config.CompactionModeSummarize {
		return newSkillLedger()
	}

	return newSkillLedgerFromHistory(history)
}

// workerGenerationReference renders a generation for a durable column. The
// direct pkg/peen runtime has none, and an empty string is how that is stored.
func workerGenerationReference(generationID uuid.UUID) string {
	if generationID == uuid.Nil {
		return ""
	}

	return generationID.String()
}

// openTurnExecutor builds this turn's tool surface and records the worker
// generation running it, so a later reader can tell which process produced the
// turn's tool calls and jobs.
//
// The runtime runs inside one worker, so the tools are simply local to that
// worker: native in a child process, containerised in a Docker worker. The
// isolation is the worker's own boundary rather than something the tool layer
// reproduces, which is why read-before-write hashes, no-replace creation,
// cancellation, and job signals behave identically in both.
func (r *Runtime) openTurnExecutor(
	ctx context.Context,
	basis turnBasis,
	opening turnOpening,
	lease session.Lease,
) (*tools.JobExecutor, uuid.UUID, error) {
	jobExecutor, err := r.newTurnExecutor(basis, opening.opened.Session.ID,
		lease.TurnID)
	if err != nil {
		return nil, uuid.Nil, err
	}

	// A runtime with no worker generation is the direct pkg/peen form, which
	// has no control plane to attribute turns to.
	if r.workerGenerationID == uuid.Nil {
		return jobExecutor, uuid.Nil, nil
	}

	if err := r.store.RecordTurnWorkerGeneration(
		ctx,
		lease,
		r.workerGenerationID,
	); err != nil {
		return nil, uuid.Nil, ctxerrors.Wrap(
			err,
			"record the turn worker generation",
		)
	}

	return jobExecutor, r.workerGenerationID, nil
}

func (r *Runtime) newTurnExecutor(
	basis turnBasis,
	sessionID, turnID uuid.UUID,
) (*tools.JobExecutor, error) {
	registry, err := r.sessionJobs(sessionID)
	if err != nil {
		return nil, ctxerrors.Wrap(err, "open session job registry")
	}

	executor, err := tools.NewExecutor(tools.Options{
		Workspace:          basis.workspace,
		ProtectedDirectory: r.toolWorkspace(basis.storedSession.Workspace),
		Filesystem:         r.filesystem,
		Virtual:            r.virtualFilesystem,
		Limits:             r.toolLimits,
		Environment:        r.commandEnvironment,
	})
	if err != nil {
		return nil, ctxerrors.Wrap(err, "create the tool executor")
	}

	jobExecutor, err := tools.NewJobExecutor(
		executor,
		registry,
		turnID,
	)
	if err != nil {
		return nil, ctxerrors.Wrap(
			err,
			"open the turn tool executor",
		)
	}

	return jobExecutor, nil
}

// launchAgentDeps bundles what this turn's launchAgent tool needs to run a
// child conversation sharing this turn's session, workspace, resolved
// rules, tool registry, and model.
func (r *Runtime) launchAgentDeps(prepared *preparedTurn) *launchAgentDeps {
	return &launchAgentDeps{
		runtime:            r,
		executor:           prepared.executor,
		snapshot:           prepared.snapshot,
		model:              prepared.model,
		modelReference:     prepared.modelReference,
		workerGenerationID: prepared.workerGenerationID,
		sessionID:          prepared.opened.Session.ID,
		parentTurnID:       prepared.lease.TurnID,
		requestID:          prepared.turn.requestID,
		liveSink:           prepared.turn.childSink(),
		userMessages:       prepared.userMessages,
	}
}

// childSink forwards a child agent's live events to the turn's sink until
// the turn ends. A nil turn sink stays nil.
func (t *runtimeTurn) childSink() EventSink {
	if t.sink == nil && t.observer == nil {
		return nil
	}

	return func(event Event) error {
		if t.observer != nil {
			t.observer(event)
		}

		t.childSinkMutex.Lock()
		defer t.childSinkMutex.Unlock()

		if t.isChildSinkClosed || t.sink == nil {
			return nil
		}

		return t.sink(event)
	}
}

func (t *runtimeTurn) closeChildSink() {
	t.childSinkMutex.Lock()
	defer t.childSinkMutex.Unlock()

	t.isChildSinkClosed = true
}

// existingAgentRuns returns the session's agent run registry, or nil when no
// child was ever launched in it.
func (r *Runtime) existingAgentRuns(sessionID uuid.UUID) *AgentRunRegistry {
	r.agentRunsMutex.Lock()
	defer r.agentRunsMutex.Unlock()

	return r.agentRuns[sessionID]
}

// CancelAgentRuns stops every running child agent in one session and reports
// how many it signalled. Each child records its own cancellation as it ends.
func (r *Runtime) CancelAgentRuns(
	ctx context.Context,
	sessionID uuid.UUID,
) int {
	registry := r.existingAgentRuns(sessionID)
	if registry == nil {
		return 0
	}

	cancelled := registry.CancelRunning()
	if cancelled > 0 {
		runtimecontext.Logger(ctx).Info(
			"child agents cancelled",
			"reason", "session_cancelled",
			"agent_runs", cancelled,
		)
	}

	return cancelled
}

// CancelLocalAgentRun stops one running child this runtime holds, without
// recording anything durably. It reports whether the child was running here.
// A controller records the request itself and then reaches the worker running
// the child through this.
func (r *Runtime) CancelLocalAgentRun(sessionID, agentRunID uuid.UUID) bool {
	registry := r.existingAgentRuns(sessionID)
	if registry == nil {
		return false
	}

	snapshot, found := registry.Cancel(agentRunID)

	return found && snapshot.State == AgentRunStateRunning
}

// cancelTurnAgentRuns stops the children a cancelled turn started, directly or
// through descendants.
func (r *Runtime) cancelTurnAgentRuns(
	ctx context.Context,
	sessionID uuid.UUID,
	turnID uuid.UUID,
) {
	registry := r.existingAgentRuns(sessionID)
	if registry == nil {
		return
	}

	cancelled := registry.CancelTurn(turnID)
	if cancelled > 0 {
		runtimecontext.Logger(ctx).Info(
			"child agents cancelled",
			"reason", "turn_cancelled",
			"agent_runs", cancelled,
		)
	}
}

// ShutdownAgentRuns stops every running child agent this runtime started and
// waits for each to record how it ended, or for ctx to end. Children run on
// goroutines of this process, so none may outlive it unrecorded.
func (r *Runtime) ShutdownAgentRuns(ctx context.Context) error {
	r.agentRunsMutex.Lock()
	registries := make([]*AgentRunRegistry, 0, len(r.agentRuns))

	for _, registry := range r.agentRuns {
		registries = append(registries, registry)
	}
	r.agentRunsMutex.Unlock()

	for _, registry := range registries {
		registry.CancelRunning()
	}

	if r.nativeWorkflowRunner() != nil {
		// The worker drains callbacks. Paused actors keep their inboxes.
		return nil
	}

	for _, registry := range registries {
		if err := registry.Wait(ctx); err != nil {
			return ctxerrors.Wrap(err, "shut down child agents")
		}
	}

	return nil
}

// sessionJobs returns the session's job registry, creating it on first use.
func (r *Runtime) sessionJobs(
	sessionID uuid.UUID,
) (*tools.JobRegistry, error) {
	r.jobsMutex.Lock()
	defer r.jobsMutex.Unlock()

	if registry, ok := r.jobs[sessionID]; ok {
		return registry, nil
	}

	registry, err := tools.NewJobRegistry(
		sessionID,
		r.jobPublisher(),
		r.toolLimits,
		r.metrics,
	)
	if err != nil {
		return nil, ctxerrors.Wrap(err, "create session job registry")
	}

	registry.SetObserver(durableJobObserver{store: r.store})
	registry.SetCommandRunner(r.commandRunner)

	r.jobs[sessionID] = registry

	return registry, nil
}

// jobPublisher hands jobs the same persistence-before-live publisher as every
// other session producer. A nil bus means jobs publish nothing.
//
//nolint:ireturn // An interface preserves nil when no event bus is configured.
func (r *Runtime) jobPublisher() tools.EventPublisher {
	return r.durableEventPublisher()
}

// ShutdownJobs stops every supervised process this runtime started. Jobs are
// children of this process, so none may silently outlive the service.
func (r *Runtime) ShutdownJobs(ctx context.Context) error {
	r.jobsMutex.Lock()
	registries := make([]*tools.JobRegistry, 0, len(r.jobs))

	for _, registry := range r.jobs {
		registries = append(registries, registry)
	}

	r.jobs = map[uuid.UUID]*tools.JobRegistry{}
	r.jobsMutex.Unlock()

	failures := make([]error, 0, len(registries))

	for _, registry := range registries {
		if err := registry.Shutdown(ctx); err != nil {
			failures = append(failures, err)
		}
	}

	if len(failures) > 0 {
		return ctxerrors.Wrap(
			errors.Join(failures...),
			"shut down session jobs",
		)
	}

	return nil
}

// openPromptWithEvents builds the turn's prompt and folds in whatever the
// session accumulated while nothing was running. Events are delivered up front
// rather than only at a tool boundary, because a turn that never calls a tool
// would otherwise never learn what happened while the session was idle.
func (r *Runtime) openPromptWithEvents(
	ctx context.Context,
	input TurnRequest,
	systemPrompt string,
	stored *models.Session,
	snapshot harness.Snapshot,
	directorySequence int64,
) (turnOpening, error) {
	opened, assembly, err := r.openPrompt(
		ctx,
		input,
		systemPrompt,
		stored,
		snapshot,
		directorySequence,
	)
	if err != nil {
		return turnOpening{}, ctxerrors.Wrap(err, "open prompt")
	}

	pendingBatch, err := r.peekOpeningEvents(ctx, opened.Session.ID)
	if err != nil {
		return turnOpening{}, ctxerrors.Wrap(
			err,
			"read pending session events",
		)
	}

	opening := turnOpening{
		opened:       opened,
		assembly:     assembly,
		pendingBatch: pendingBatch,
	}

	if len(opening.pendingBatch.Notices) == 0 {
		return opening, nil
	}

	opening.pendingEvents = renderModelEvents(opening.pendingBatch)

	return opening, nil
}

// openTurn acquires the durable turn and publishes whatever was already
// waiting for the session, so the first thing the stream carries is what the
// agent missed.
func (r *Runtime) openTurn(
	ctx context.Context,
	input TurnRequest,
	workspace string,
	opening *turnOpening,
) (*runtimeTurn, session.Lease, error) {
	turn, lease, err := r.startTurn(
		ctx,
		input,
		opening.opened.Session.ID,
		workspace,
		opening,
	)
	if err != nil {
		return nil, session.Lease{}, ctxerrors.Wrap(err, "start durable turn")
	}

	if len(opening.pendingBatch.Notices) == 0 || !opening.publishPending {
		return turn, lease, nil
	}

	// A failed emit still returns the turn and its lease, because the lease
	// is held: the caller must finalize the turn or the session stays busy.
	err = turn.emit(ctx, EventTypeSessionEvents, sessionEventsPayload{
		Notices: opening.pendingBatch.Notices,
		Dropped: opening.pendingBatch.Dropped,
	})

	// The sink saw this event as it was recorded. publishInitialEvents
	// replays the opening events later, and must not show it twice.
	turn.sunkOpeningEvent = len(turn.events)

	if err != nil {
		return turn, lease, ctxerrors.Wrap(
			err,
			"emit pending session events",
		)
	}

	return turn, lease, nil
}

// drainPendingEvents takes whatever the session accumulated while nothing was
// running, so the turn can deliver it before its first model call.
func (r *Runtime) drainPendingEvents(
	ctx context.Context,
	sessionID uuid.UUID,
) (events.Batch, error) {
	release, err := r.noticeGate.acquire(ctx, true)
	if err != nil {
		return events.Batch{}, ctxerrors.Wrap(err, "admit notice consumption")
	}
	defer release()

	notices, err := r.store.DrainSessionNotices(ctx, sessionID)
	if err != nil {
		return events.Batch{}, ctxerrors.Wrap(
			err,
			"drain durable session notices",
		)
	}

	batch := sessionNoticeBatch(notices)
	r.acknowledgeNoticeBatch(sessionID, batch)

	return batch, nil
}

func (r *Runtime) startTurn(
	ctx context.Context,
	input TurnRequest,
	sessionID uuid.UUID,
	workspace string,
	opening *turnOpening,
) (*runtimeTurn, session.Lease, error) {
	requestID := input.RequestID
	if requestID == uuid.Nil {
		requestID = uuid.New()
	}

	startEvents, startEventInputs, err := rootStartEvents(
		ctx,
		input,
		requestID,
		opening.assembly.skills,
	)
	if err != nil {
		return nil, session.Lease{}, err
	}

	turn := runtimeTurn{
		requestID:         requestID,
		triggeringEventID: input.SourceEventID,
		sink:              input.OnEvent,
	}

	admitted, err := r.admitRootOpening(
		ctx,
		sessionID,
		opening.admissionInput(input, requestID, workspace, startEventInputs),
		opening,
	)
	if err != nil {
		return nil, session.Lease{}, ctxerrors.Wrap(err, "acquire session turn")
	}

	if !admitted.created {
		startEvents = nil
	}

	// The user, skill, and pending-event messages went to AcquireTurn
	// directly, not through turn.messages, so both checkpoint marks correctly
	// start at zero.
	turn.store = r.store
	turn.lease = admitted.lease
	turn.events = startEvents
	turn.checkpointedEvents = len(turn.events)

	return &turn, admitted.lease, nil
}

// turnStartEvents builds the events a turn opens with: the accepted user
// message, then one skill.injected event per skill message that follows it.
func turnStartEvents(
	input TurnRequest,
	requestID uuid.UUID,
	skills []skillMessage,
) ([]Event, []session.EventInput, error) {
	userMessageEvent, userMessageEventInput, err := newUserMessageEvent(
		input.Message,
		input.Images,
		requestID,
		input.SourceEventID,
	)
	if err != nil {
		return nil, nil, err
	}

	events := make([]Event, 0, len(skills)+1)
	inputs := make([]session.EventInput, 0, len(skills)+1)

	events = append(events, userMessageEvent)
	inputs = append(inputs, userMessageEventInput)

	for _, skill := range skills {
		event, eventInput, err := newSkillInjectedEvent(skill, requestID)
		if err != nil {
			return nil, nil, err
		}

		events = append(events, event)
		inputs = append(inputs, eventInput)
	}

	return events, inputs, nil
}

func newSkillInjectedEvent(
	skill skillMessage,
	requestID uuid.UUID,
) (Event, session.EventInput, error) {
	encoded, err := json.Marshal(skill.injectedPayload())
	if err != nil {
		return Event{}, session.EventInput{}, ctxerrors.Wrap(
			err,
			"marshal skill injected event",
		)
	}

	event := Event{
		Type:      EventTypeSkillInjected,
		Payload:   encoded,
		RequestID: requestID,
	}

	return event, session.EventInput{
		RequestID:   requestID,
		EventType:   event.Type,
		PayloadJSON: string(encoded),
	}, nil
}

// turnStartContent is what a turn opens with, before any model call.
type turnStartContent struct {
	outputSchema     string
	prompt           string
	images           []MessageImage
	isPromptInjected bool
	skills           []skillMessage
	pendingEvents    string
}

// turnStartMessages builds the messages a turn opens with, in the order the
// prompt hands them to the model: the prompt that started the turn exactly as
// it was given, then one injected row per skill message that follows it, then
// the session events that arrived while the session was idle, marked as
// injected. A turn started by an event handler opens with the handler's
// instructions rather than anything a person typed, so that prompt is stored
// as injected too.
func turnStartMessages(
	content turnStartContent,
	workspace string,
) []session.MessageInput {
	messages := make(
		[]session.MessageInput,
		0,
		turnStartMessageCapacity+len(content.skills),
	)

	messages = append(messages, session.MessageInput{
		Role:     models.MessageRoleUser,
		Content:  content.prompt,
		Injected: content.isPromptInjected,
		Images:   content.images,
	})

	if content.outputSchema != "" {
		messages = append(messages, session.MessageInput{
			Role: models.MessageRoleUser, Content: content.outputSchema,
			Injected: true,
		})
	}

	for _, skill := range content.skills {
		messages = append(messages, skill.storedInput(""))
	}

	if content.pendingEvents != "" {
		messages = append(messages, session.MessageInput{
			Role:      models.MessageRoleUser,
			Content:   content.pendingEvents,
			Workspace: workspace,
			Injected:  true,
		})
	}

	return messages
}

func newUserMessageEvent(
	message string,
	images []MessageImage,
	requestID uuid.UUID,
	triggeringEventID uuid.UUID,
) (Event, session.EventInput, error) {
	payload := userMessagePayload{
		Message: message, Images: userMessageImages(images),
	}
	if triggeringEventID != uuid.Nil {
		payload.SourceEventID = triggeringEventID.String()
	}

	encoded, err := json.Marshal(payload)
	if err != nil {
		return Event{}, session.EventInput{}, ctxerrors.Wrap(
			err,
			"marshal accepted user message",
		)
	}

	event := Event{
		Type:              EventTypeUserMessageCreated,
		Payload:           encoded,
		RequestID:         requestID,
		TriggeringEventID: triggeringEventID,
	}

	return event, session.EventInput{
		RequestID:   requestID,
		EventType:   event.Type,
		PayloadJSON: string(encoded),
	}, nil
}

func (r *Runtime) resolveInput(
	ctx context.Context,
	input TurnRequest,
) (*models.Session, string, error) {
	if err := r.validateTurnInput(input); err != nil {
		return nil, "", err
	}

	stored, err := r.resolveTurnSession(ctx, input)
	if err != nil {
		return nil, "", err
	}

	modelReference := input.Model
	if modelReference == "" {
		modelReference = r.defaultModel
	}

	return stored, modelReference, nil
}

// turnSessionID names the session a request targets without loading it. The
// request wins, and a runtime with a configured workspace supplies the
// fallback. A control-surface runtime has none, so this returns uuid.Nil and
// the caller decides whether that is an error or simply no queue to join.
func (r *Runtime) turnSessionID(input TurnRequest) uuid.UUID {
	if input.SessionID != nil {
		return *input.SessionID
	}

	return r.sessionID
}

// resolveTurnSession loads the durable session a turn runs against.
//
// A request that names a session wins, and the load is what authorizes it: an
// unknown ID fails here, before any turn record exists, so a forged ID never
// starts work. A request that names none falls back to the session the
// configured workspace opened at startup, which is how an embedded
// one-workspace runtime keeps working. A control-surface runtime has no such
// session, so it refuses rather than guessing which workspace was meant.
func (r *Runtime) resolveTurnSession(
	ctx context.Context,
	input TurnRequest,
) (*models.Session, error) {
	sessionID := r.turnSessionID(input)
	if sessionID == uuid.Nil {
		return nil, ctxerrors.Wrap(
			commerr.ErrValidationFailed,
			"session is required when the runtime has no default workspace",
		)
	}

	stored, err := r.store.Get(ctx, sessionID)
	if err != nil {
		return nil, ctxerrors.Wrap(err, "load turn session")
	}

	if err := r.recoverSessionChildren(ctx, sessionID); err != nil {
		return nil, ctxerrors.Wrap(err, "recover session children before turn")
	}

	return stored, nil
}

// isFirstTurn reports whether the session has never started a turn.
//
// The controller creates the session row and the worker only resumes it, so
// "who created the session" cannot decide sessionStart. Durable turn history
// can, and it also survives a worker restart. A turn that failed before it
// emitted turn.started never reached its opening hooks, so it does not count:
// the next turn is still the first. The caller asks before it records the turn
// that is about to run; a concurrent turn on the same session is rejected by
// the lease, so only one of them can go on to run the hook.
func (r *Runtime) isFirstTurn(
	ctx context.Context,
	sessionID uuid.UUID,
) (bool, error) {
	options := session.ListTurnsOptions{Limit: session.MaximumPageLimit}

	for {
		page, err := r.store.ListTurns(ctx, sessionID, options)
		if err != nil {
			return false, ctxerrors.Wrap(err, "list session turns")
		}

		for _, turn := range page.Items {
			if turn.State != models.TurnStateFailed {
				return false, nil
			}
		}

		if !page.HasMore {
			break
		}

		options.Offset += len(page.Items)
	}

	started, err := r.store.ListEvents(
		ctx,
		sessionID,
		session.ListEventsOptions{
			Limit:      1,
			EventTypes: []string{EventTypeTurnStarted},
		},
	)
	if err != nil {
		return false, ctxerrors.Wrap(err, "list session turn start events")
	}

	return len(started.Items) == 0, nil
}

// validateTurnInput rejects a request the runtime cannot run.
//
// These checks live here rather than in the HTTP handler because the runtime
// is also reachable from an embedding Go caller, which never passes through
// the OpenAPI validator or any middleware.
func (r *Runtime) validateTurnInput(input TurnRequest) error {
	if err := r.validateRequestedTurnSettings(input); err != nil {
		return err
	}

	if strings.TrimSpace(input.Message) == "" {
		return ctxerrors.Wrap(commerr.ErrValidationFailed, "message")
	}

	if input.SystemPrompt == "" && input.SystemPromptMode != "" {
		return ctxerrors.Wrap(
			commerr.ErrValidationFailed,
			"system prompt mode requires a system prompt",
		)
	}

	if input.SystemPromptMode != "" &&
		input.SystemPromptMode != PromptModeAppend &&
		input.SystemPromptMode != PromptModeReplace {
		return ctxerrors.Wrap(
			commerr.ErrValidationFailed,
			"unknown system prompt mode",
		)
	}

	if len(input.Message) > r.maxMessageBytes {
		return ctxerrors.Wrapf(
			errors.Join(commerr.ErrValidationFailed, ErrMessageTooLarge),
			"%d bytes exceeds the %d byte limit",
			len(input.Message),
			r.maxMessageBytes,
		)
	}

	if len(input.SystemPrompt) > r.maxSystemPromptBytes {
		return ctxerrors.Wrapf(
			errors.Join(commerr.ErrValidationFailed, ErrSystemPromptTooLarge),
			"%d bytes exceeds the %d byte limit",
			len(input.SystemPrompt),
			r.maxSystemPromptBytes,
		)
	}

	return r.validateImages(input.Images)
}

func (r *Runtime) systemPrompt(
	snapshot harness.Snapshot,
	input TurnRequest,
	workspace string,
) (string, error) {
	prompt, err := r.systemPromptForAgent(snapshot, input, workspace,
		r.rootAgent)
	if err != nil {
		return "", ctxerrors.Wrap(err, "build root system prompt")
	}

	return prompt, nil
}

func (r *Runtime) systemPromptForAgent(
	snapshot harness.Snapshot,
	input TurnRequest,
	workspace, rootAgent string,
) (string, error) {
	blocks, err := snapshot.PromptBlocks(rootAgent)
	if err != nil {
		return "", ctxerrors.Wrap(err, "resolve prompt blocks")
	}

	base := r.baseSystemPrompt
	if input.SystemPromptMode == PromptModeReplace {
		base = input.SystemPrompt
	}

	sections := make(
		[]string,
		0,
		len(blocks)+promptSectionAdditionalCapacity,
	)

	sections = append(sections, base)
	if input.SystemPromptMode == PromptModeAppend {
		sections = append(sections, input.SystemPrompt)
	}

	for _, block := range blocks {
		sections = append(sections, block.Content)
	}

	learningBlock, err := r.autoEvolveBlock(workspace)
	if err != nil {
		return "", err
	}

	environment, err := r.environmentBlock(workspace)
	if err != nil {
		return "", err
	}

	mcpBlocks, err := r.mcpInstructionBlocks()
	if err != nil {
		return "", err
	}

	sections = append(sections, learningBlock)
	sections = append(sections, promptBlockContents(mcpBlocks)...)
	sections = append(sections, environment)

	prompt := joinSystemSections(sections...)
	if err := r.checkSystemPromptBudget(prompt,
		slices.Concat(blocks, mcpBlocks)); err != nil {
		return "", err
	}

	return prompt, nil
}

// currentDateText is today's UTC date as the environment block gives it.
func (r *Runtime) currentDateText() string {
	now := r.now
	if now == nil {
		now = time.Now
	}

	return now().UTC().Format(environmentDateLayout)
}

// environmentData is what environmentTemplateText renders.
type environmentData struct {
	Date            string
	Workspace       string
	OperatingSystem string
	Architecture    string
	LogicalCPUs     int
}

// environmentBlock describes where the agent runs: today's UTC date, the
// directory relative tool paths resolve from, the operating system, the
// architecture and the CPU count.
func (r *Runtime) environmentBlock(workspace string) (string, error) {
	encoded, err := json.Marshal(workspace)
	if err != nil {
		return "", ctxerrors.Wrap(err, "encode workspace path")
	}

	return renderTemplate(environmentTemplateName, environmentTemplateText,
		environmentData{
			Date:            r.currentDateText(),
			Workspace:       string(encoded),
			OperatingSystem: runtime.GOOS,
			Architecture:    runtime.GOARCH,
			LogicalCPUs:     runtime.NumCPU(),
		})
}

func (r *Runtime) saveSnapshots(
	ctx context.Context,
	snapshot harness.Snapshot,
	contextContent string,
	systemPrompt string,
) (string, string, error) {
	manifest, err := json.Marshal(snapshot.Manifest())
	if err != nil {
		return "", "", ctxerrors.Wrap(err, "marshal context manifest")
	}

	contextHash := session.ContextSnapshotHash(string(manifest), contextContent)
	if err := r.store.SaveContextSnapshot(ctx, &models.ContextSnapshot{
		Hash:            contextHash,
		ManifestJSON:    string(manifest),
		ResolvedContent: contextContent,
	}); err != nil {
		return "", "", ctxerrors.Wrap(err, "save context snapshot")
	}

	promptHash, err := r.savePromptSnapshot(ctx, systemPrompt)
	if err != nil {
		return "", "", ctxerrors.Wrap(err, "save prompt snapshot")
	}

	return contextHash, promptHash, nil
}

func (r *Runtime) savePromptSnapshot(
	ctx context.Context,
	systemPrompt string,
) (string, error) {
	promptHash := session.PromptSnapshotHash(systemPrompt)
	if err := r.store.SavePromptSnapshot(ctx, &models.PromptSnapshot{
		Hash:            promptHash,
		EffectivePrompt: systemPrompt,
	}); err != nil {
		return "", ctxerrors.Wrap(err, "save prompt snapshot")
	}

	return promptHash, nil
}

// runLease runs a prepared turn to its end. It calls admitted once the turn
// has published its opening events and registered its queue, which is the
// point a further message for the session can be decided against it. A turn
// that fails before then never calls it, so the caller's deferred release
// lets the next message in only after this turn's queue is closed and nothing
// can have joined it.
func (r *Runtime) runLease(
	ctx context.Context,
	prepared *preparedTurn,
	admitted func(),
) (*TurnResult, error) {
	ctx = prepared.scopedContext(ctx)

	defer prepared.turn.closeChildSink()

	if err := r.registerActiveUserMessageQueue(prepared); err != nil {
		return nil, r.finalizeFailedTurn(ctx, prepared, err)
	}
	defer r.closeActiveUserMessageQueue(prepared)

	turnContext, cancel := context.WithCancel(ctx)
	defer cancel()

	r.store.RegisterCancellation(prepared.lease, cancel)

	if err := r.startLease(ctx, prepared); err != nil {
		return nil, r.finalizeFailedTurn(ctx, prepared, err)
	}

	admitted()

	response, err := r.runProvider(turnContext, prepared)
	if err != nil {
		return nil, r.finalizeFailedTurn(ctx, prepared, err)
	}

	result, err := r.completeLease(ctx, prepared, response)
	if err != nil {
		return nil, r.finalizeFailedTurn(ctx, prepared, err)
	}

	return result, nil
}

func (r *Runtime) startLease(
	ctx context.Context,
	prepared *preparedTurn,
) error {
	if err := prepared.turn.publishInitialEvents(); err != nil {
		return ctxerrors.Wrap(err, "publish accepted user message")
	}

	if err := prepared.emitHarnessWarnings(ctx); err != nil {
		return ctxerrors.Wrap(err, "emit harness configuration warnings")
	}

	if err := prepared.emitMCPStatus(ctx, r); err != nil {
		return err
	}

	if err := prepared.runLifecycleHook(
		ctx,
		r,
		harness.HookEventTurnStart,
		turnHookInput(prepared),
	); err != nil {
		return ctxerrors.Wrap(err, "run turn-start hooks")
	}

	payload := turnStartedPayload{
		SessionID: prepared.opened.Session.ID.String(),
		Model:     prepared.modelReference,
		Workspace: prepared.workspace,
	}
	if prepared.origin != nil {
		payload.OriginEventID = prepared.origin.EventID.String()
		payload.OriginEventType = prepared.origin.EventType
	}

	if err := prepared.turn.emit(
		ctx,
		EventTypeTurnStarted,
		payload,
	); err != nil {
		return ctxerrors.Wrap(err, "emit turn started")
	}

	runtimecontext.Logger(ctx).Info(
		"agent turn started",
		"model", prepared.modelReference,
		"workspace", prepared.workspace,
		"harness_hash", prepared.snapshot.Hash(),
		"harness_manifest", prepared.snapshot.Manifest(),
	)

	return nil
}

func (p *preparedTurn) emitHarnessWarnings(ctx context.Context) error {
	return p.emitWarnings(ctx, p.snapshot.Warnings())
}

func (p *preparedTurn) emitWarnings(
	ctx context.Context,
	warnings []harness.Warning,
) error {
	if len(warnings) == 0 {
		return nil
	}

	if err := p.turn.emit(
		ctx,
		EventTypeHarnessWarning,
		harnessWarningPayload{Warnings: warnings},
	); err != nil {
		return ctxerrors.Wrap(err, "emit ignored harness sources")
	}

	runtimecontext.Logger(ctx).Warn(
		"harness configuration warnings emitted",
		"warning_count", len(warnings),
	)

	return nil
}

//nolint:funlen // Request setup and lifecycle callbacks stay together.
func (r *Runtime) runProvider(
	ctx context.Context,
	prepared *preparedTurn,
) (*elelem.Response, error) {
	scope, err := r.rootDirectoryScope(ctx, prepared)
	if err != nil {
		return nil, ctxerrors.Wrap(err, "build root directory scope")
	}

	requestSettingsJSON, err := newModelAuditSettings(
		prepared.model.Model,
		true,
		r.maxToolRounds,
		r.maxContextTokens,
		r.outputReserveTokens,
		r.maxConcurrentTools,
		r.toolTimeout,
		r.maxToolResultTokens,
		r.modelRequestTimeout,
	)
	if err != nil {
		return nil, ctxerrors.Wrap(err, "marshal root model request settings")
	}

	audit, err := newModelAuditRecorder(ctx, modelAuditOptions{
		Store:               r.store,
		SessionID:           prepared.opened.Session.ID,
		TurnID:              prepared.lease.TurnID,
		Stage:               models.ModelRunStageTurn,
		ModelReference:      prepared.modelReference,
		Model:               prepared.model.Model,
		RequestSettingsJSON: requestSettingsJSON,
		Now:                 r.now,
	})
	if err != nil {
		return nil, ctxerrors.Wrap(err, "start root model audit")
	}

	startedAt := time.Now()

	var (
		firstDeltaAt   time.Time
		firstDeltaOnce sync.Once
	)

	request := elelem.NewRequest(prepared.model.Client).
		WithModel(prepared.model.Model).
		WithPrompt(prepared.prompt).
		WithMaxContextTokens(r.maxContextTokens).
		WithOutputReserveTokens(r.outputReserveTokens).
		WithTimeout(r.modelRequestTimeout).
		WithTools(scope.context().tools).
		WithToolProvider(scope.provideTools).
		WithAutoToolCalls().
		WithUserMessageQueue(prepared.userMessages.queue).
		WithMaxRounds(r.maxToolRounds).
		WithMaxConcurrentTools(r.maxConcurrentTools).
		WithToolTimeout(r.toolTimeout).
		WithMaxToolResultTokens(r.maxToolResultTokens).
		OnRoundStart(scope.beforeRound).
		OnRoundEnd(scope.afterRound).
		OnToolCallStart(prepared.onToolCallStart).
		OnToolResult(func(
			ctx context.Context,
			call elelem.ToolCallEvent,
		) error {
			directory := scope.resultDirectory(call.CallID, prepared.workspace)

			return prepared.recordToolResult(ctx, call, directory)
		}).
		OnMessageInjection(prepared.onMessageInjection).
		OnDelta(func(_ context.Context, _ elelem.Delta) error {
			firstDeltaOnce.Do(func() { firstDeltaAt = time.Now() })

			return nil
		})
	withOutputLimit(request, r.outputReserveTokens)

	// Bind appends its callbacks rather than replacing, so the adapter's block
	// production and Peen's own durability hooks both run. Peen no longer
	// emits its own delta events: the adapter publishes content blocks and the
	// transcript sink stores them under the names that went on the wire.
	request = prepared.bindRootModelCallbacks(request, audit)

	if effort := turnReasoningEffort(ctx, prepared); effort != "" {
		request = request.WithReasoningEffort(effort)
	}

	request = request.PreMaxTokensReached(
		contextLimitHandler(prepared.compactor))

	request = request.PostMaxTokensReached(fitInFlightToolResults)

	response, err := scope.run(
		ctx, request, r.maxToolRounds, r.modelRequestTimeout,
	)

	persistCtx := context.WithoutCancel(ctx)
	if auditErr := audit.finish(persistCtx, response, err); auditErr != nil {
		err = errors.Join(err, auditErr)
	}

	observeModelRequest(
		persistCtx,
		r.metrics,
		modelMetricStageTurn,
		modelMetricFunctionRunProvider,
		prepared.modelReference,
		startedAt,
		firstDeltaAt,
		response,
		err,
	)

	if err != nil {
		return nil, ctxerrors.Wrap(err, "run provider request")
	}

	return response, nil
}

func (p *preparedTurn) rootRoundStartCallback(
	audit *modelAuditRecorder,
) func(context.Context, *elelem.RoundEvent) error {
	return func(ctx context.Context, event *elelem.RoundEvent) error {
		if err := p.onRoundStart(ctx, event); err != nil {
			return ctxerrors.Wrap(err, "checkpoint root round start")
		}

		return audit.onRoundStart(ctx, event)
	}
}

func (p *preparedTurn) rootRetryCallback(
	audit *modelAuditRecorder,
) func(context.Context, elelem.RetryAttempt) error {
	return func(ctx context.Context, attempt elelem.RetryAttempt) error {
		attempt = providerReplayAttempt(ctx, attempt)

		if err := p.onRetry(ctx, attempt); err != nil {
			return ctxerrors.Wrap(err, "emit root provider retry")
		}

		return audit.onRetry(ctx, attempt)
	}
}

func (p *preparedTurn) rootAssistantMessageCallback(
	audit *modelAuditRecorder,
) func(context.Context, elelem.Message) error {
	return func(ctx context.Context, message elelem.Message) error {
		if err := p.onAssistantMessage(ctx, message); err != nil {
			return ctxerrors.Wrap(err, "checkpoint root assistant message")
		}

		return audit.onAssistantMessage(ctx, message)
	}
}

func observeModelRequest(
	ctx context.Context,
	collector *metrics.Metrics,
	stage string,
	function string,
	model string,
	startedAt time.Time,
	firstDeltaAt time.Time,
	response *elelem.Response,
	runErr error,
) {
	outcome := metrics.OutcomeSuccess
	if runErr != nil {
		outcome = metrics.OutcomeError
		if errors.Is(runErr, context.Canceled) ||
			errors.Is(runErr, context.DeadlineExceeded) {
			outcome = metrics.OutcomeCancelled
		}
	}

	request := metrics.ModelRequest{
		Stage:    stage,
		Function: function,
		Model:    model,
		Outcome:  outcome,
		Duration: time.Since(startedAt),
	}

	if response != nil {
		request.InputTokens = response.Usage.Prompt
		request.OutputTokens = response.Usage.Completion
		request.CacheReadTokens = response.Usage.CacheRead
		request.CacheWriteTokens = response.Usage.CacheWrite
		request.Retries = int64(len(response.Usage.Retry.FailedAttempts))
	}

	if !firstDeltaAt.IsZero() {
		request.TimeToFirstToken = firstDeltaAt.Sub(startedAt)
	}

	collector.ModelCompleted(ctx, request)
}

// newTurnCompactor returns the turn's compaction hook, or nil under
// drop-oldest where Elelem's own eviction is the policy.
func (r *Runtime) newTurnCompactor(
	opening turnOpening,
	prepared *preparedTurn,
) (*compactor, error) {
	if r.compactionMode != config.CompactionModeSummarize {
		//nolint:nilnil // Drop-oldest deliberately installs no hook.
		return nil, nil
	}

	options := r.compactionOptions
	options.Workspace = prepared.workspace
	options.Hook = composeCompactionHooks(
		options.Hook,
		prepared.runCompactionHook,
	)

	sessionID := opening.opened.Session.ID

	built, err := newCompactor(
		options,
		sessionID,
		prepared.lease.TurnID,
		opening.assembly.plan,
		sessionCompactionSink{store: r.store, sessionID: sessionID},
		sessionCompactionHead(opening.assembly.active),
	)
	if err != nil {
		return nil, ctxerrors.Wrap(err, "create turn compactor")
	}

	built.onCompacted = prepared.skillLedger.forgetThrough

	return built, nil
}

// sessionCompactionHead adapts the session's stored chain head to the shape a
// compactor supersedes.
func sessionCompactionHead(active *models.Compaction) *compactionHead {
	if active == nil {
		return nil
	}

	return &compactionHead{
		ID:                 active.ID,
		FromMessageID:      active.FromMessageID,
		FromSequence:       active.FromSequence,
		SourceMessageCount: active.SourceMessageCount,
		SummaryTokens:      active.SummaryTokenCount,
	}
}

func composeCompactionHooks(
	first compactionHook,
	second compactionHook,
) compactionHook {
	if first == nil {
		return second
	}

	if second == nil {
		return first
	}

	return func(
		ctx context.Context,
		event harness.HookEvent,
		payload compactionHookPayload,
	) error {
		if err := first(ctx, event, payload); err != nil {
			return ctxerrors.Wrap(err, "run configured compaction hook")
		}

		if err := second(ctx, event, payload); err != nil {
			return ctxerrors.Wrap(err, "run harness compaction hook")
		}

		return nil
	}
}

// compactionSettings resolves the summary-only settings and the deployment's
// summarizer instructions.
//
// They are resolved and validated even under drop-oldest, so switching modes
// never exposes a configuration that startup previously accepted but cannot
// use. Reading COMPACTION.md is the exception: a deployment that will never
// summarize is not blocked by a file it will never send.
func compactionSettings(
	options RuntimeOptions,
) (config.CompactionMode, compactionOptions, error) {
	mode, err := resolveCompactionMode(options.CompactionMode)
	if err != nil {
		return "", compactionOptions{}, err
	}

	summaryTokens, err := compactionSummaryTokens(options)
	if err != nil {
		return "", compactionOptions{}, err
	}

	targetPercent, err := compactionTargetPercent(options)
	if err != nil {
		return "", compactionOptions{}, err
	}

	settings := compactionOptions{
		Store:           options.Store,
		Models:          options.Models,
		Metrics:         options.Metrics,
		ModelReference:  options.CompactionModel,
		MaxOutputTokens: summaryTokens,
		Timeout:         options.ModelRequestTimeout,
		TargetPercent:   targetPercent,
	}.withDefaults(options.DefaultModel)

	prompt, err := resolveCompactionPrompt(mode, options)
	if err != nil {
		return "", compactionOptions{}, err
	}

	settings.Prompt = prompt
	settings.PromptHash = compactionPromptHash(prompt)

	if err := settings.validate(); err != nil {
		return "", compactionOptions{}, ctxerrors.Wrap(
			err,
			"resolve compaction settings",
		)
	}

	return mode, settings, nil
}

// compactionTargetPercent resolves the share of the budget the rest of the
// request may take after a summary. Zero keeps it off, so a summary covers
// only what the request needs to fit; a deployment gets
// config.DefaultCompactionTargetPercent from its configuration.
func compactionTargetPercent(options RuntimeOptions) (int, error) {
	percent := options.CompactionTargetPercent
	if percent == 0 {
		return 0, nil
	}

	if percent < config.MinCompactionTargetPercent ||
		percent > config.MaxCompactionTargetPercent {
		return 0, ctxerrors.Wrapf(
			ErrInvalidCompactionOptions,
			"a %d percent compaction target is outside %d to %d",
			percent,
			config.MinCompactionTargetPercent,
			config.MaxCompactionTargetPercent,
		)
	}

	return percent, nil
}

// compactionSummaryTokens resolves the room one summary gets, its share of
// the context up to the output ceiling, and checks that it fits beside the
// reply's reserve, because the summary replaces history inside the prompt.
func compactionSummaryTokens(options RuntimeOptions) (int, error) {
	ceiling := options.CompactionOutputTokens
	if ceiling <= 0 {
		ceiling = defaultCompactionOutputTokens
	}

	percent := options.CompactionSummaryPercent
	if percent < 0 || percent > config.MaxCompactionSummaryPercent {
		return 0, ctxerrors.Wrapf(
			ErrInvalidCompactionOptions,
			"a %d percent summary share is outside 0 to %d",
			percent,
			config.MaxCompactionSummaryPercent,
		)
	}

	summary := config.CompactionSummaryTokens(
		options.MaxContextTokens,
		percent,
		ceiling,
	)
	if summary <= 0 ||
		summary+options.OutputReserveTokens >= options.MaxContextTokens {
		return 0, ctxerrors.Wrapf(
			ErrInvalidCompactionOptions,
			"a %d token summary allowance and %d token reply reserve "+
				"do not fit a %d token context",
			summary,
			options.OutputReserveTokens,
			options.MaxContextTokens,
		)
	}

	return summary, nil
}

func resolveCompactionMode(
	mode config.CompactionMode,
) (config.CompactionMode, error) {
	if mode == "" {
		return config.CompactionModeDropOldest, nil
	}

	if mode != config.CompactionModeDropOldest &&
		mode != config.CompactionModeSummarize {
		return "", ctxerrors.Wrapf(
			ErrInvalidCompactionOptions,
			"unknown compaction mode %q",
			mode,
		)
	}

	return mode, nil
}

func resolveCompactionPrompt(
	mode config.CompactionMode,
	options RuntimeOptions,
) (string, error) {
	if options.CompactionPrompt != "" {
		return options.CompactionPrompt, nil
	}

	if mode != config.CompactionModeSummarize {
		return defaultCompactionPrompt, nil
	}

	if options.VirtualFilesystem {
		prompt, err := readFilesystemPrompt(
			options.Filesystem,
			compactionPromptFileName,
		)
		if err != nil {
			return "", ctxerrors.Wrap(err, "load workspace compaction prompt")
		}

		if prompt != "" {
			return prompt, nil
		}
	}

	prompt, err := LoadCompactionPrompt(options.ConfigDirectory)
	if err != nil {
		return "", ctxerrors.Wrap(err, "load compaction prompt")
	}

	return prompt, nil
}

func (r *Runtime) completeLease(
	ctx context.Context,
	prepared *preparedTurn,
	response *elelem.Response,
) (*TurnResult, error) {
	if err := prepared.runLifecycleHook(
		ctx,
		r,
		harness.HookEventTurnStop,
		turnStopHookInput(prepared, response),
	); err != nil {
		return nil, ctxerrors.Wrap(err, "run turn-stop hooks")
	}

	if err := prepared.turn.emit(
		ctx,
		EventTypeTurnCompleted,
		turnCompletedPayload{
			Model:        prepared.modelReference,
			Text:         response.Text,
			FinishReason: response.FinishReason,
		},
	); err != nil {
		return nil, ctxerrors.Wrap(err, "emit turn completed")
	}

	if err := r.finalizeCompletedLease(ctx, prepared); err != nil {
		return nil, err
	}

	runtimecontext.Logger(ctx).Info(
		"agent turn completed",
		"model", prepared.modelReference,
		"events", len(prepared.turn.events),
		"response_bytes", len(response.Text),
		"response_sha256", hash(response.Text),
		"thinking_bytes", len(response.Reasoning),
		"thinking_sha256", hash(response.Reasoning),
	)

	return &TurnResult{
		SessionID:    prepared.opened.Session.ID,
		Created:      prepared.opened.Created,
		Text:         response.Text,
		Thinking:     response.Reasoning,
		Model:        prepared.modelReference,
		Events:       append([]Event(nil), prepared.turn.events...),
		FinishReason: response.FinishReason,
		HasToolCalls: len(response.ToolCalls) > 0,
		OutputTokens: response.Usage.Completion,
	}, nil
}

func (r *Runtime) finalizeCompletedLease(
	ctx context.Context,
	prepared *preparedTurn,
) error {
	// Only the tail: everything before the last checkpoint is already durable,
	// and writing it again would duplicate the whole turn.
	pending := prepared.turn.pendingTranscript()
	if err := r.store.FinalizeTurn(
		context.WithoutCancel(ctx),
		prepared.lease,
		session.FinalizeTurnInput{
			State:               models.TurnStateCompleted,
			ContextSnapshotHash: &prepared.contextHash,
			PromptSnapshotHash:  &prepared.promptHash,
			Messages:            pending.messages,
			Events:              pending.events,
		},
	); err != nil {
		return ctxerrors.Wrap(err, "finalize completed turn")
	}

	return nil
}

// cancelledTurn stops the children a cancelled turn started and runs its
// turnCancelled hooks. A hook failure joins the turn's own error.
func (r *Runtime) cancelledTurn(
	ctx context.Context,
	prepared *preparedTurn,
	classification string,
	runErr error,
) error {
	r.cancelTurnAgentRuns(
		ctx,
		prepared.opened.Session.ID,
		prepared.lease.TurnID,
	)

	hookErr := prepared.runLifecycleHook(
		context.WithoutCancel(ctx),
		r,
		harness.HookEventTurnCancelled,
		map[string]string{"reason": classification},
	)
	if hookErr == nil {
		return runErr
	}

	return errors.Join(
		runErr,
		ctxerrors.Wrap(hookErr, "run turn-cancelled hooks"),
	)
}

func (r *Runtime) finalizeFailedTurn(
	ctx context.Context,
	prepared *preparedTurn,
	runErr error,
) error {
	state, classification, eventType := failedTurnState(runErr)
	detail := failedTurnDetail(state, runErr)

	if state == models.TurnStateCancelled {
		runErr = r.cancelledTurn(ctx, prepared, classification, runErr)
	}

	// Close every tool.use before the terminal frame, so a client and the
	// transcript never see a call that started and has no result.
	if stopErr := prepared.recordStoppedToolCalls(ctx); stopErr != nil {
		runErr = errors.Join(runErr, stopErr)
	}

	eventErr := prepared.turn.emit(
		context.WithoutCancel(ctx),
		eventType,
		turnFailedPayload{Reason: classification, Error: detail},
	)
	if eventErr != nil {
		runErr = errors.Join(runErr, eventErr)
	}

	// Only the tail, for the same reason as the completed path. FinalizeTurn
	// marks every message of a non-completed turn incomplete, including the
	// ones an earlier checkpoint already wrote.
	pending := prepared.turn.pendingTranscript()

	finalizeErr := r.store.FinalizeTurn(
		context.WithoutCancel(ctx),
		prepared.lease,
		session.FinalizeTurnInput{
			State:                 state,
			FailureClassification: classification,
			FailureDetail:         detail,
			ContextSnapshotHash:   &prepared.contextHash,
			PromptSnapshotHash:    &prepared.promptHash,
			Messages:              markIncomplete(pending.messages),
			Events:                pending.events,
		},
	)
	if finalizeErr != nil {
		wrappedFinalizeErr := ctxerrors.Wrap(
			finalizeErr,
			"finalize failed turn",
		)
		runErr = errors.Join(runErr, wrappedFinalizeErr)
	}

	runtimecontext.Logger(ctx).Warn(
		"agent turn failed",
		"classification", classification,
		"err", runErr,
	)

	return runErr
}

func (p *preparedTurn) scopedContext(ctx context.Context) context.Context {
	return ctxscope.Set(
		ctx,
		ctxscope.Attr("session_id", p.opened.Session.ID.String()),
		ctxscope.Attr("turn_id", p.lease.TurnID.String()),
		ctxscope.Attr("request_id", p.turn.requestID.String()),
	)
}

func (p *preparedTurn) onRetry(
	ctx context.Context,
	attempt elelem.RetryAttempt,
) error {
	return p.turn.emit(ctx, EventTypeProviderRetry, providerRetryPayload{
		Attempt: attempt.Attempt,
		Reason:  attempt.Reason,
		Status:  attempt.Status,
		DelayMS: attempt.Delay.Milliseconds(),
	})
}

func (p *preparedTurn) onRoundStart(
	ctx context.Context,
	event *elelem.RoundEvent,
) error {
	if p.userMessages == nil {
		return nil
	}

	if err := p.userMessages.checkpointDelivered(
		ctx,
		event.Messages,
	); err != nil {
		return ctxerrors.Wrap(err, "checkpoint queued user messages")
	}

	return nil
}

func (p *preparedTurn) onAssistantMessage(
	ctx context.Context,
	message elelem.Message,
) error {
	input, err := messageInput(message, p.modelReference)
	if err != nil {
		return ctxerrors.Wrap(err, "convert assistant message")
	}

	p.turn.appendMessage(input)

	return p.turn.checkpoint(ctx)
}

// onMessageInjection records an injected message durably. Elelem adds it to
// the model's transcript, but a resumed session rebuilds context from Peen's
// own messages, so without this the agent would forget it was ever told.
func (p *preparedTurn) onMessageInjection(
	ctx context.Context,
	injection elelem.MessageInjection,
) error {
	role, err := injectedMessageRole(injection.Type)
	if err != nil {
		return err
	}

	noticeIDs := p.noticeClaims.take(injection.Content)

	p.turn.appendMessage(session.MessageInput{
		Role:      role,
		Content:   injection.Content,
		Workspace: p.workspace,
		Injected:  true,
		NoticeIDs: noticeIDs,
	})

	if err := p.turn.checkpoint(ctx); err != nil {
		return err
	}

	p.noticeClaims.release(noticeIDs)

	return nil
}

// onToolImage stores the message that attaches an image a tool read. The
// round merge adds the same message to the model context.
func (p *preparedTurn) onToolImage(
	ctx context.Context,
	result elelem.ToolResult,
) error {
	images, err := resultImages(result)
	if err != nil || len(images) == 0 {
		return err
	}

	p.turn.appendMessage(toolImageInput(images, p.workspace))

	return p.turn.checkpoint(ctx)
}

func injectedMessageRole(role elelem.Role) (models.MessageRole, error) {
	switch role {
	case elelem.RoleUser:
		return models.MessageRoleUser, nil
	case elelem.RoleAssistant:
		return models.MessageRoleAssistant, nil
	default:
		return "", ctxerrors.Wrap(
			commerr.ErrValidationFailed,
			"unsupported injected message role",
		)
	}
}

// onToolCallStart publishes the tool_use block before the handler runs. The
// call ID is Elelem's, so the durable event, the transcript tool message, and
// the SSE block all share it.
func (p *preparedTurn) onToolCallStart(
	ctx context.Context,
	call elelem.ToolCallEvent,
) error {
	p.turn.markToolStarted(call.CallID, call.Name)

	runtimecontext.Logger(ctx).Debug(
		"host tool call started",
		"tool_name", call.Name,
		"tool_call_id", call.CallID,
		"argument_bytes", len(call.Arguments),
		"argument_sha256", hash(string(call.Arguments)),
	)

	return p.turn.emit(ctx, EventTypeToolUse, toolUsePayload{
		CallID:    call.CallID,
		Name:      call.Name,
		Arguments: call.Arguments,
	})
}

// recordToolResult publishes the tool_result block and records the durable
// tool-role transcript message for the same call ID.
func (p *preparedTurn) recordToolResult(
	ctx context.Context,
	call elelem.ToolCallEvent,
	directory string,
) error {
	content := ""
	isError := false

	if call.Result != nil {
		content = call.Result.Content
		isError = call.Result.IsError
	}

	// A handler the stop cancelled gets Elelem's own error result, which
	// carries a source location. Store the stopped result instead, which the
	// turn end notice reads as a call with no real result.
	if isError && ctx.Err() != nil {
		content = session.StoppedToolResultContent
	}

	p.turn.appendMessage(session.MessageInput{
		Role:       models.MessageRoleTool,
		Content:    content,
		ToolCallID: call.CallID,
		IsError:    isError,
		Workspace:  directory,
	})

	runtimecontext.Logger(ctx).Info(
		"host tool call completed",
		"tool_name", call.Name,
		"tool_call_id", call.CallID,
		"is_error", isError,
		"result_bytes", len(content),
		"result_sha256", hash(content),
		"duration_ms", p.turn.toolDuration(call.CallID).Milliseconds(),
	)

	// Checkpoint before publishing, not after. A finished tool call closes a
	// unit, and the client must never learn the unit closed before the rows
	// backing it are durable.
	if err := p.turn.checkpoint(ctx); err != nil {
		return ctxerrors.Wrap(err, "checkpoint tool result")
	}

	return p.turn.emit(ctx, EventTypeToolResult, toolResultPayload{
		CallID:  call.CallID,
		Name:    call.Name,
		Content: content,
		IsError: isError,
	})
}

func failedTurnState(err error) (models.TurnState, string, string) {
	if errors.Is(err, context.Canceled) {
		return models.TurnStateCancelled,
			failureClassCancelled,
			EventTypeTurnCancelled
	}

	return models.TurnStateFailed, failureClassAgentRun, EventTypeTurnFailed
}

// failedTurnDetail is the error a failed turn reports to clients and to the
// next turn. A cancelled turn reports none, because a Stop is not an error.
func failedTurnDetail(state models.TurnState, err error) string {
	if state == models.TurnStateCancelled {
		return ""
	}

	return events.TruncateToRuneBoundary(publicerror.Message(err),
		workflowFailureDetailBytes)
}

// promptFromHistory assembles the durable history and the map back to the rows
// it came from, so compaction can name a database range instead of guessing
// one from message text.
func promptFromHistory(
	systemPrompt string,
	history *session.History,
	images imageBytes,
) (elelem.Prompt, reconstructionPlan, error) {
	prompt := elelem.NewPrompt().WithSystem(systemPrompt)

	if history.Compaction != nil {
		prompt = prompt.Add(compactionSummaryMessage(
			summaryMessageText(compactionSummaryLead,
				history.Compaction.Summary),
		))
	}

	rows, err := pairToolResults(history.Messages)
	if err != nil {
		return elelem.Prompt{}, reconstructionPlan{}, ctxerrors.Wrap(
			err,
			"pair persisted tool results",
		)
	}

	messages := make([]elelem.Message, 0, len(rows))
	for _, message := range rows {
		converted, err := elelemMessage(message, images)
		if err != nil {
			return elelem.Prompt{}, reconstructionPlan{}, ctxerrors.Wrap(
				err,
				"convert persisted message",
			)
		}

		messages = append(messages, converted)
	}

	plan, err := buildReconstructionPlan(
		planLeadCount(systemPrompt, history),
		history.Compaction != nil,
		rows,
	)
	if err != nil {
		return elelem.Prompt{}, reconstructionPlan{}, ctxerrors.Wrap(
			err,
			"build reconstruction plan",
		)
	}

	return prompt.WithHistory(messages), plan, nil
}

// elelemMessage converts a stored message. images must hold every image the
// message names, as loadMessageImages returns them.
func elelemMessage(
	message *models.Message,
	images imageBytes,
) (elelem.Message, error) {
	if message == nil {
		return elelem.Message{}, ctxerrors.Wrap(
			commerr.ErrInvalidState,
			"nil history message",
		)
	}

	role, err := elelemRole(message.Role)
	if err != nil {
		return elelem.Message{}, err
	}

	toolCalls := []elelem.ToolCall{}

	if err := json.Unmarshal(
		[]byte(message.ToolCallsJSON),
		&toolCalls,
	); err != nil {
		return elelem.Message{}, ctxerrors.Wrap(
			err,
			"unmarshal stored tool calls",
		)
	}

	content, err := messageContent(message.Content, message.ImagesJSON, images)
	if err != nil {
		return elelem.Message{}, err
	}

	return elelem.Message{
		Role:              role,
		Content:           content,
		ToolCalls:         toolCalls,
		ToolCallID:        message.ToolCallID,
		ToolResultIsError: message.IsError,
		Reasoning:         message.Thinking,
		ProviderReasoning: storedProviderReasoning(
			message.ProviderReasoningJSON),
	}, nil
}

// storedProviderReasoning returns a saved reasoning envelope, or nil when the
// message stored none.
func storedProviderReasoning(stored string) json.RawMessage {
	if stored == "" {
		return nil
	}

	return json.RawMessage(stored)
}

func elelemMessageInput(input session.MessageInput) (elelem.Message, error) {
	role, err := elelemRole(input.Role)
	if err != nil {
		return elelem.Message{}, ctxerrors.Wrap(
			err,
			"convert active message role",
		)
	}

	toolCalls := []elelem.ToolCall{}
	if strings.TrimSpace(input.ToolCallsJSON) != "" {
		if err := json.Unmarshal(
			[]byte(input.ToolCallsJSON),
			&toolCalls,
		); err != nil {
			return elelem.Message{}, ctxerrors.Wrap(
				err,
				"unmarshal active message tool calls",
			)
		}
	}

	return elelem.Message{
		Role:              role,
		Content:           contentWithImages(input.Content, input.Images),
		ToolCalls:         toolCalls,
		ToolCallID:        input.ToolCallID,
		ToolResultIsError: input.IsError,
		Reasoning:         input.Thinking,
		ProviderReasoning: storedProviderReasoning(
			input.ProviderReasoningJSON),
	}, nil
}

func elelemRole(role models.MessageRole) (elelem.Role, error) {
	switch role {
	case models.MessageRoleSystem:
		return elelem.RoleSystem, nil
	case models.MessageRoleUser:
		return elelem.RoleUser, nil
	case models.MessageRoleAssistant:
		return elelem.RoleAssistant, nil
	case models.MessageRoleTool:
		return elelem.RoleTool, nil
	default:
		return "", ctxerrors.Wrapf(
			commerr.ErrInvalidState,
			"unknown message role %q",
			role,
		)
	}
}

func messageInput(
	message elelem.Message,
	modelReference string,
) (session.MessageInput, error) {
	toolCalls, err := json.Marshal(validToolCalls(message.ToolCalls))
	if err != nil {
		return session.MessageInput{}, ctxerrors.Wrap(
			err,
			"marshal assistant tool calls",
		)
	}

	input := session.MessageInput{
		Role:          models.MessageRoleAssistant,
		Content:       message.Text(),
		ModelID:       modelReference,
		Thinking:      message.Reasoning,
		ToolCallsJSON: string(toolCalls),
	}

	// The envelope is what a provider needs to continue its own reasoning in
	// a later turn. A message without one stores nothing, never "null".
	if elelem.HasProviderReasoning(message.ProviderReasoning) {
		input.ProviderReasoningJSON = string(message.ProviderReasoning)
	}

	return input, nil
}

func markIncomplete(messages []session.MessageInput) []session.MessageInput {
	marked := append([]session.MessageInput(nil), messages...)
	for index := range marked {
		marked[index].Incomplete = true
	}

	return marked
}

// emit records one event and forwards it to the caller's sink. Durable
// checkpoint order is serialized. The sink runs after that lock is released
// because a sink may submit a queued user message for the active turn.
func (t *runtimeTurn) emit(
	ctx context.Context,
	eventType string,
	payload any,
) error {
	return t.emitForRequest(
		ctx,
		eventType,
		payload,
		t.requestID,
		t.triggeringEventID,
	)
}

func (t *runtimeTurn) emitForRequest(
	ctx context.Context,
	eventType string,
	payload any,
	requestID uuid.UUID,
	triggeringEventID uuid.UUID,
) error {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return ctxerrors.Wrap(err, "marshal runtime event")
	}

	return t.record(ctx, Event{
		Type:              eventType,
		Payload:           encoded,
		RequestID:         requestID,
		TriggeringEventID: triggeringEventID,
	})
}

// emitProtocol records one event exactly as it went on the wire, keeping the
// essessey event name rather than translating it into a Peen name.
func (t *runtimeTurn) emitProtocol(
	ctx context.Context,
	event essessey.Event,
) error {
	return t.record(ctx, Event{
		Type:              event.Event,
		Payload:           event.Data,
		RequestID:         t.requestID,
		TriggeringEventID: t.triggeringEventID,
	})
}

func (t *runtimeTurn) publishInitialEvents() error {
	t.sinkMutex.Lock()

	t.mutex.Lock()
	sink := t.sink
	sunkOpening := t.sunkOpeningEvent
	events := append([]Event(nil), t.events[:t.checkpointedEvents]...)
	t.mutex.Unlock()
	t.sinkMutex.Unlock()

	for index, event := range events {
		if t.observer != nil {
			t.observer(event)
		}

		if sink == nil || index+1 == sunkOpening {
			continue
		}

		if err := sink(event); err != nil {
			return ctxerrors.Wrap(err, "publish persisted runtime event")
		}
	}

	return nil
}

// record makes the event durable, then hands it to the observer and sink.
// Stream deltas are batched, see holdStreamDelta. A sink error stops the
// stream: no event is recorded after the one the sink refused.
func (t *runtimeTurn) record(ctx context.Context, event Event) error {
	if t.holdStreamDelta(event) {
		return nil
	}

	if err := t.publishHeldDeltas(ctx); err != nil {
		return err
	}

	t.sinkMutex.Lock()

	t.mutex.Lock()
	t.events = append(t.events, event)
	t.unpublished = append(t.unpublished, event)
	t.mutex.Unlock()

	err := t.flushUnpublished(ctx)
	t.sinkMutex.Unlock()

	if err != nil {
		return ctxerrors.Wrap(err, "persist runtime event")
	}

	return t.drainOutbox()
}

func (t *runtimeTurn) appendMessage(message session.MessageInput) {
	t.mutex.Lock()
	defer t.mutex.Unlock()

	t.messages = append(t.messages, message)
}

func (t *runtimeTurn) messageSnapshot() []session.MessageInput {
	t.mutex.Lock()
	defer t.mutex.Unlock()

	return append([]session.MessageInput(nil), t.messages...)
}

// markToolStarted records the call's start so the result hook can report a
// duration and its name.
func (t *runtimeTurn) markToolStarted(callID, name string) {
	t.mutex.Lock()
	defer t.mutex.Unlock()

	if t.toolStart == nil {
		t.toolStart = map[string]time.Time{}
	}

	if t.toolNames == nil {
		t.toolNames = map[string]string{}
	}

	t.toolStart[callID] = time.Now()
	t.toolNames[callID] = name
}

// toolDuration returns the time since markToolStarted for the call and clears
// its entry. It returns zero for a call that was never marked.
func (t *runtimeTurn) toolDuration(callID string) time.Duration {
	t.mutex.Lock()
	defer t.mutex.Unlock()

	started, ok := t.toolStart[callID]
	if !ok {
		return 0
	}

	delete(t.toolStart, callID)
	delete(t.toolNames, callID)

	return time.Since(started)
}

// eventInputs converts the events from index onward into durable rows. The
// caller holds mutex.
func (t *runtimeTurn) eventInputs(from int) []session.EventInput {
	pending := t.events[from:]

	inputs := make([]session.EventInput, 0, len(pending))
	for _, event := range pending {
		requestID := event.RequestID
		if requestID == uuid.Nil {
			requestID = t.requestID
		}

		inputs = append(inputs, session.EventInput{
			RequestID:          requestID,
			WorkerGenerationID: t.workerGenerationID,
			EventType:          event.Type,
			PayloadJSON:        string(event.Payload),
		})
	}

	return inputs
}

// pendingTranscript returns everything produced since the last checkpoint,
// along with the marks to advance once it is durable.
func (t *runtimeTurn) pendingTranscript() pendingTranscript {
	t.mutex.Lock()
	defer t.mutex.Unlock()

	return pendingTranscript{
		messages: append(
			[]session.MessageInput(nil),
			t.messages[t.checkpointedMessages:]...,
		),
		events:       t.eventInputs(t.checkpointedEvents),
		nextMessages: len(t.messages),
		nextEvents:   len(t.events),
	}
}

// checkpoint makes everything produced since the last checkpoint durable.
//
// record calls it for every event except a stream delta held for batching,
// which waits for the next write (see holdStreamDelta). In a worker this
// is also the live path: the controller publishes events to WebSocket clients
// only after the checkpoint holding them is written, so a client never sees an
// event the database does not hold. A process killed mid-turn therefore keeps
// every tool call and assistant message the turn already produced, and the
// deltas written before its last batch.
func (t *runtimeTurn) checkpoint(ctx context.Context) error {
	if t.store == nil {
		return nil
	}

	t.checkpointMutex.Lock()
	defer t.checkpointMutex.Unlock()

	pending := t.pendingTranscript()
	if pending.isEmpty() {
		return nil
	}

	err := t.store.AppendCheckpoint(
		context.WithoutCancel(ctx),
		t.lease,
		pending.messages,
		pending.events,
	)
	if err != nil {
		return ctxerrors.Wrap(err, "append turn checkpoint")
	}

	t.mutex.Lock()
	defer t.mutex.Unlock()

	t.checkpointedMessages = pending.nextMessages
	t.checkpointedEvents = pending.nextEvents

	return nil
}

func hash(value string) string {
	digest := sha256.Sum256([]byte(value))

	return hex.EncodeToString(digest[:])
}

func (r *Runtime) sessionObserver(sessionID uuid.UUID) func(Event) {
	if r.observeEvent == nil {
		return nil
	}

	return func(event Event) { r.observeEvent(sessionID, event) }
}
