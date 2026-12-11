package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/elelem"
	"github.com/psyb0t/peen/internal/pkg/harness"
	"github.com/psyb0t/peen/internal/pkg/hooks"
	"github.com/psyb0t/peen/internal/pkg/runtimecontext"
	"github.com/psyb0t/peen/internal/pkg/tools"
)

type userMessageHookPayload struct {
	Message   string `json:"message"`
	Workspace string `json:"workspace"`
	Model     string `json:"model,omitempty"`
}

type turnHookPayload struct {
	Workspace string `json:"workspace"`
	Model     string `json:"model"`
}

type turnStopHookPayload struct {
	Workspace    string `json:"workspace"`
	Model        string `json:"model"`
	FinishReason string `json:"finishReason"`
}

// toolHookRuntime adapts a turn's immutable hook list to Elelem's tool
// lifecycle. It keeps action injections per call because different tool calls
// can run concurrently in the same tool round.
type toolHookRuntime struct {
	runner hooks.Runner
	// snapshot is the harness the tools run under. Its scoped rules load
	// after file tool results.
	snapshot      harness.Snapshot
	requestID     uuid.UUID
	sessionID     uuid.UUID
	turnID        uuid.UUID
	agentRunID    *uuid.UUID
	executor      *tools.JobExecutor
	sessionEvents elelem.MessageInjector
	tokenCounter  elelem.TokenCounter
	// maxResultTokens is the tool result cap the wrapped output must fit,
	// so the cap never cuts the untrusted-output notice.
	maxResultTokens int
	// ruleRefreshTokens is how much conversation may follow a scoped rule
	// before the next matching tool call sends it again. Zero never resends
	// a rule the conversation still holds.
	ruleRefreshTokens int

	// hasCallback is set when the runner also reports to an in-process
	// callback, which handles every event.
	hasCallback bool
	handledOnce sync.Once
	handled     map[harness.HookEvent]struct{}

	mutex    sync.Mutex
	messages map[string][]string
	denials  map[string]string
}

// handlesAny reports whether a hook or the callback could act on any of
// events. A call with none has nothing to run, so it need not count the
// conversation's tokens for a hook payload.
func (h *toolHookRuntime) handlesAny(events []harness.HookEvent) bool {
	if h.hasCallback {
		return true
	}

	h.handledOnce.Do(func() {
		h.handled = map[harness.HookEvent]struct{}{}

		for _, hook := range h.snapshot.Hooks() {
			h.handled[hook.Event] = struct{}{}
		}
	})

	for _, event := range events {
		if _, found := h.handled[event]; found {
			return true
		}
	}

	return false
}

func newToolHookRuntime(
	snapshot harness.Snapshot,
	workspace string,
	hookStateRoot string,
	requestID uuid.UUID,
	sessionID uuid.UUID,
	turnID uuid.UUID,
	agentRunID *uuid.UUID,
	executor *tools.JobExecutor,
	sessionEvents elelem.MessageInjector,
	commandTimeoutDuration time.Duration,
	maxCommandOutput int,
	publisher hooks.EventPublisher,
	contextTokenCounter hooks.ContextTokenCounter,
	tokenCounter elelem.TokenCounter,
	extensions ...hooks.Options,
) (*toolHookRuntime, error) {
	if tokenCounter == nil {
		tokenCounter = elelem.DefaultTokenCounter()
	}

	options := hooks.Options{
		Snapshot:            snapshot,
		Workspace:           workspace,
		CommandTimeout:      commandTimeoutDuration,
		MaxCommandOutput:    maxCommandOutput,
		Publisher:           publisher,
		StateRoot:           hookStateRoot,
		ContextTokenCounter: contextTokenCounter,
	}
	if len(extensions) > 0 {
		options.Callback = extensions[0].Callback
		options.RunCommand = extensions[0].RunCommand
		options.Metrics = extensions[0].Metrics
	}

	runner, err := hooks.New(options)
	if err != nil {
		return nil, ctxerrors.Wrap(err, "create tool hook runner")
	}

	return &toolHookRuntime{
		hasCallback:   options.Callback != nil,
		runner:        runner,
		snapshot:      snapshot,
		requestID:     requestID,
		sessionID:     sessionID,
		turnID:        turnID,
		agentRunID:    agentRunID,
		executor:      executor,
		sessionEvents: sessionEvents,
		tokenCounter:  tokenCounter,
		messages:      map[string][]string{},
		denials:       map[string]string{},
	}, nil
}

func (r *Runtime) newToolHookRuntime(
	prepared *preparedTurn,
) (*toolHookRuntime, error) {
	runner, err := newToolHookRuntime(
		prepared.snapshot,
		prepared.executor.Workspace(),
		r.hookStateRoot,
		prepared.turn.requestID,
		prepared.opened.Session.ID,
		prepared.lease.TurnID,
		nil,
		prepared.executor,
		prepared.injectSessionEvents,
		r.hookCommandTimeout,
		r.maxHookCommandOutput,
		r.durableEventPublisher(),
		prepared.hookContextTokens,
		modelTokenCounter(prepared.model),
		hooks.Options{
			Callback:   r.hookCallback,
			RunCommand: r.hookCommandRunner,
			Metrics:    r.metrics,
		},
	)
	if err != nil {
		return nil, ctxerrors.Wrap(err, "create turn hook runtime")
	}

	runner.maxResultTokens = r.maxToolResultTokens
	runner.ruleRefreshTokens = r.scopedRuleRefreshTokens()

	return runner, nil
}

// scopedRuleRefreshTokens is half the prompt budget. drop-oldest leaves out
// history until the system prompt, the tools, and what is left fit the budget,
// so a block that far back may be gone from the request.
func (r *Runtime) scopedRuleRefreshTokens() int {
	return max(r.maxContextTokens-r.outputReserveTokens, 0) /
		scopedRuleRefreshDivisor
}

func (r *Runtime) appendPreUserHookContext(
	ctx context.Context,
	snapshot harness.Snapshot,
	workspace string,
	input TurnRequest,
	systemPrompt string,
) (string, error) {
	runner, err := hooks.New(hooks.Options{
		Callback:         r.hookCallback,
		RunCommand:       r.hookCommandRunner,
		Snapshot:         snapshot,
		Workspace:        workspace,
		CommandTimeout:   r.hookCommandTimeout,
		MaxCommandOutput: r.maxHookCommandOutput,
		Publisher:        r.durableEventPublisher(),
		StateRoot:        r.hookStateRoot,
		Metrics:          r.metrics,
	})
	if err != nil {
		return "", ctxerrors.Wrap(err, "create pre-user-message hook runner")
	}

	payload, err := json.Marshal(userMessageHookInput(input, workspace))
	if err != nil {
		return "", ctxerrors.Wrap(err, "encode pre-user-message hook input")
	}

	outcome, err := runner.Run(ctx, hooks.Invocation{
		Event: harness.HookEventPreUserMessage,
		// The hook belongs to the session this turn targets, which is not the
		// runtime's own once a control surface serves many workspaces.
		SessionID: r.turnSessionID(input),
		RequestID: input.RequestID,
		Workspace: workspace,
		Input:     payload,
	})
	if err != nil {
		return "", ctxerrors.Wrap(err, "run pre-user-message hooks")
	}

	return appendHookContext(
		systemPrompt,
		harness.HookEventPreUserMessage,
		outcome.Injections,
	)
}

func (p *preparedTurn) runLifecycleHook(
	ctx context.Context,
	runtime *Runtime,
	event harness.HookEvent,
	payload any,
) error {
	if p.toolHooks == nil {
		return nil
	}

	outcome, err := p.toolHooks.runLifecycle(ctx, event, payload)
	if err != nil {
		return ctxerrors.Wrap(err, "run lifecycle hooks")
	}

	if len(outcome.Injections) == 0 || !lifecycleInjectsBeforeModel(event) {
		return nil
	}

	block, err := renderHookContext(event, "", outcome.Injections)
	if err != nil {
		return ctxerrors.Wrap(err, "render lifecycle hook context")
	}

	p.prompt = p.prompt.AppendSystem(block)

	promptHash, err := runtime.savePromptSnapshot(
		ctx,
		p.prompt.SystemMessage(),
	)
	if err != nil {
		return ctxerrors.Wrap(err, "save lifecycle hook prompt snapshot")
	}

	p.promptHash = promptHash

	return nil
}

func sessionStartHookInput() map[string]bool {
	return map[string]bool{"created": true}
}

func (r *Runtime) prepareOpeningHooks(ctx context.Context,
	prepared *preparedTurn,
) error {
	if r.nativeWorkflowRunner() != nil {
		return nil
	}

	if prepared.opened.Created {
		if err := prepared.runLifecycleHook(ctx, r,
			harness.HookEventSessionStart,
			sessionStartHookInput()); err != nil {
			return ctxerrors.Wrap(err, "run session-start hooks")
		}
	}

	return prepared.runLifecycleHook(ctx, r,
		harness.HookEventPostUserMessage,
		userMessageHookInput(prepared.input, prepared.workspace))
}

func (h *toolHookRuntime) runLifecycle(
	ctx context.Context,
	event harness.HookEvent,
	payload any,
) (hooks.Outcome, error) {
	return h.runLifecycleWithEstimate(ctx, event, payload, nil)
}

func (h *toolHookRuntime) runLifecycleWithContextTokens(
	ctx context.Context,
	event harness.HookEvent,
	payload any,
	contextTokens int,
) (hooks.Outcome, error) {
	return h.runLifecycleWithEstimate(ctx, event, payload, &contextTokens)
}

func (h *toolHookRuntime) runLifecycleWithEstimate(
	ctx context.Context,
	event harness.HookEvent,
	payload any,
	contextTokens *int,
) (hooks.Outcome, error) {
	input, err := json.Marshal(payload)
	if err != nil {
		return hooks.Outcome{}, ctxerrors.Wrap(
			err,
			"encode lifecycle hook input",
		)
	}

	invocation := hooks.Invocation{
		Event:      event,
		SessionID:  h.sessionID,
		RequestID:  h.requestID,
		TurnID:     h.turnID,
		AgentRunID: h.agentRunID,
		Workspace:  h.executor.Workspace(),
		Input:      input,
	}
	if contextTokens != nil {
		invocation.ContextTokens = *contextTokens
		invocation.HasContextTokenEstimate = true
	}

	outcome, err := h.runner.Run(ctx, invocation)
	if err != nil {
		return hooks.Outcome{}, ctxerrors.Wrap(
			err,
			"run lifecycle hook actions",
		)
	}

	return outcome, nil
}

func userMessageHookInput(
	input TurnRequest,
	workspace string,
) userMessageHookPayload {
	return userMessageHookPayload{
		Message:   input.Message,
		Workspace: workspace,
		Model:     input.Model,
	}
}

func turnHookInput(prepared *preparedTurn) turnHookPayload {
	return turnHookPayload{
		Workspace: prepared.workspace,
		Model:     prepared.modelReference,
	}
}

func turnStopHookInput(
	prepared *preparedTurn,
	response *elelem.Response,
) turnStopHookPayload {
	return turnStopHookPayload{
		Workspace:    prepared.workspace,
		Model:        prepared.modelReference,
		FinishReason: string(response.FinishReason),
	}
}

func appendHookContext(
	systemPrompt string,
	event harness.HookEvent,
	messages []string,
) (string, error) {
	if len(messages) == 0 {
		return systemPrompt, nil
	}

	block, err := renderHookContext(event, "", messages)
	if err != nil {
		return "", ctxerrors.Wrap(err, "render hook context")
	}

	return strings.Join([]string{systemPrompt, block}, systemSectionGap), nil
}

func lifecycleInjectsBeforeModel(event harness.HookEvent) bool {
	return event == harness.HookEventSessionStart ||
		event == harness.HookEventPostUserMessage ||
		event == harness.HookEventTurnStart
}

func (h *toolHookRuntime) pre(
	ctx context.Context,
	event *elelem.ToolEvent,
) error {
	return h.run(ctx, event, preHookEvents(event.Tool.Name))
}

func (h *toolHookRuntime) success(
	ctx context.Context,
	event *elelem.ToolEvent,
) error {
	return h.run(ctx, event, successHookEvents(event.Tool.Name))
}

func (h *toolHookRuntime) failure(
	ctx context.Context,
	event *elelem.ToolEvent,
) error {
	return h.run(ctx, event, failureHookEvents(event.Tool.Name))
}

// post runs the postToolUse hooks on the raw result, then wraps it as
// untrusted tool output and queues the scoped rules the call loads after the
// hook context. It is the last hook before the result is recorded and sent to
// the model, so the stored transcript holds what the model read.
func (h *toolHookRuntime) post(
	ctx context.Context,
	event *elelem.ToolEvent,
) error {
	if err := h.run(ctx, event,
		[]harness.HookEvent{harness.HookEventPostToolUse}); err != nil {
		return err
	}

	if event.Result == nil {
		return nil
	}

	// A denial is Peen's own text, not tool output, so it is not wrapped. The
	// call still queues the rules it matches, because a later call in the
	// round leaves them to this one.
	if !isHookDenialResult(*event.Result) {
		content, err := markToolResult(ctx, event.Tool.Name,
			*event.Result, h.maxResultTokens)
		if err != nil {
			return ctxerrors.Wrap(err, "mark untrusted tool output")
		}

		event.Result.Content = content
	}

	rules, err := h.scopedRuleBlocks(ctx, event)
	if err != nil {
		return ctxerrors.Wrap(err, "load scoped rules")
	}

	h.add(event.CallID, rules)

	return nil
}

func (h *toolHookRuntime) run(
	ctx context.Context,
	event *elelem.ToolEvent,
	events []harness.HookEvent,
) error {
	if !h.handlesAny(events) {
		return nil
	}

	invocation, err := h.invocation(event)
	if err != nil {
		h.deny(event, hookFailureMessage(err))

		return nil
	}

	contextTokens, err := h.toolContextTokens(event)
	if err != nil {
		h.deny(event, hookFailureMessage(ctxerrors.Wrap(
			err,
			"estimate hook context tokens",
		)))

		return nil
	}

	invocation.ContextTokens = contextTokens
	invocation.HasContextTokenEstimate = true

	for _, hookEvent := range events {
		invocation.Event = hookEvent

		outcome, runErr := h.runner.Run(ctx, invocation)
		if runErr != nil {
			h.deny(event, hookFailureMessage(runErr))

			return nil
		}

		if len(outcome.Injections) == 0 {
			continue
		}

		block, renderErr := renderHookContext(
			hookEvent,
			event.Tool.Name,
			outcome.Injections,
		)
		if renderErr != nil {
			h.deny(event, hookFailureMessage(renderErr))

			return nil
		}

		h.add(event.CallID, []string{block})
	}

	return nil
}

func (h *toolHookRuntime) toolContextTokens(
	event *elelem.ToolEvent,
) (int, error) {
	messages := append([]elelem.Message(nil), event.Messages...)
	if event.Result != nil && event.Phase != elelem.ToolPhasePreRun {
		messages = append(messages, elelem.Message{
			Role:              elelem.RoleTool,
			Content:           elelem.Text(event.Result.Content),
			ToolCallID:        event.CallID,
			ToolResultIsError: event.Result.IsError,
		})
	}

	contextTokens, err := h.tokenCounter.Count(messages, nil)
	if err != nil {
		return 0, ctxerrors.Wrap(err, "count active hook messages")
	}

	return contextTokens, nil
}

func (p *preparedTurn) hookContextTokens(
	_ context.Context,
	_ hooks.Invocation,
) (int, error) {
	messages := p.prompt.Messages()
	for _, input := range p.turn.messageSnapshot() {
		message, err := elelemMessageInput(input)
		if err != nil {
			return 0, ctxerrors.Wrap(err, "convert active turn message")
		}

		messages = append(messages, message)
	}

	contextTokens, err := modelTokenCounter(p.model).Count(messages, nil)
	if err != nil {
		return 0, ctxerrors.Wrap(err, "count active lifecycle messages")
	}

	return contextTokens, nil
}

//nolint:ireturn // Elelem exposes token counting as an interface dependency.
func modelTokenCounter(model ModelClient) elelem.TokenCounter {
	return withImageTokens(modelTextTokenCounter(model))
}

//nolint:ireturn // Elelem exposes token counting as an interface dependency.
func modelTextTokenCounter(model ModelClient) elelem.TokenCounter {
	if model.Client == nil {
		return elelem.DefaultTokenCounter()
	}

	return driverTextTokenCounter(model.Client.Driver(), model.Model)
}

// driverTextTokenCounter is the driver's own counter bound to model, or the
// default when the driver has none. It counts text only.
//
//nolint:ireturn // Elelem exposes token counting as an interface dependency.
func driverTextTokenCounter(
	driver elelem.Driver,
	model elelem.Model,
) elelem.TokenCounter {
	if driver == nil {
		return elelem.DefaultTokenCounter()
	}

	counter := driver.TokenCounter()
	if counter == nil {
		return elelem.DefaultTokenCounter()
	}

	if bound, ok := counter.(elelem.ModelTokenCounter); ok {
		return bound.ForModel(model)
	}

	return counter
}

func (p *preparedTurn) runCompactionHook(
	ctx context.Context,
	event harness.HookEvent,
	payload compactionHookPayload,
) error {
	if p.toolHooks == nil {
		return nil
	}

	outcome, err := p.toolHooks.runLifecycleWithContextTokens(
		ctx,
		event,
		payload,
		payload.EstimatedTokens,
	)
	if err != nil {
		return ctxerrors.Wrap(err, "run compaction lifecycle hooks")
	}

	if len(outcome.Injections) > 0 {
		runtimecontext.Logger(ctx).Debug(
			"compaction hook injections ignored",
			"hook_event", event,
			"injection_count", len(outcome.Injections),
		)
	}

	return nil
}

func (h *toolHookRuntime) invocation(
	event *elelem.ToolEvent,
) (hooks.Invocation, error) {
	result, err := json.Marshal(event.Result)
	if err != nil {
		return hooks.Invocation{}, ctxerrors.Wrap(
			err,
			"encode hook tool result",
		)
	}

	errText := ""
	if event.Err != nil {
		errText = toolErrorMessage(event.Err)
	}

	return hooks.Invocation{
		SessionID:  h.sessionID,
		RequestID:  h.requestID,
		TurnID:     h.turnID,
		AgentRunID: h.agentRunID,
		Tool:       event.Tool.Name,
		CallID:     event.CallID,
		Workspace:  h.executor.Workspace(),
		Paths:      h.paths(event.Tool.Name, event.RawArguments),
		Input:      append(json.RawMessage(nil), event.RawArguments...),
		Result:     result,
		Error:      errText,
	}, nil
}

func (h *toolHookRuntime) paths(
	toolName string,
	arguments json.RawMessage,
) []string {
	rawPaths := rawToolPaths(toolName, arguments)
	resolved := make([]string, 0, len(rawPaths))
	seen := map[string]struct{}{}

	for _, rawPath := range rawPaths {
		path, err := h.executor.ResolvePath(rawPath)
		if err != nil {
			continue
		}

		if _, exists := seen[path]; exists {
			continue
		}

		seen[path] = struct{}{}
		resolved = append(resolved, path)
	}

	return resolved
}

//nolint:cyclop // Each path-bearing tool needs its explicit argument decoder.
func rawToolPaths(toolName string, arguments json.RawMessage) []string {
	switch toolName {
	case toolNameReadFile,
		toolNameWriteFile,
		toolNameEditFile,
		toolNameRemovePath,
		toolNameListFiles,
		toolNameSearchText,
		toolNameMakeDirectory:
		input := struct {
			Path string `json:"path"`
		}{}
		if err := json.Unmarshal(arguments, &input); err != nil {
			return nil
		}

		return nonEmptyPath(input.Path)
	case toolNameMovePath:
		input := tools.MovePathInput{}
		if err := json.Unmarshal(arguments, &input); err != nil {
			return nil
		}

		return nonEmptyPaths(input.Source, input.Destination)
	case toolNameApplyPatch:
		input := tools.ApplyPatchInput{}
		if err := json.Unmarshal(arguments, &input); err != nil {
			return nil
		}

		paths, err := tools.ApplyPatchPaths(input.Patch)
		if err != nil {
			return nil
		}

		return paths
	case toolNameRunCommand:
		input := tools.RunCommandInput{}
		if err := json.Unmarshal(arguments, &input); err != nil {
			return nil
		}

		return nonEmptyPath(input.Directory)
	case toolNameChangeDirectory:
		input := changeDirectoryInput{}
		if err := json.Unmarshal(arguments, &input); err != nil {
			return nil
		}

		return nonEmptyPath(input.Directory)
	default:
		return nil
	}
}

func nonEmptyPath(path string) []string {
	return nonEmptyPaths(path)
}

func nonEmptyPaths(paths ...string) []string {
	nonEmpty := make([]string, 0, len(paths))
	for _, path := range paths {
		if strings.TrimSpace(path) != "" {
			nonEmpty = append(nonEmpty, path)
		}
	}

	return nonEmpty
}

func preHookEvents(toolName string) []harness.HookEvent {
	return append(
		[]harness.HookEvent{harness.HookEventPreToolUse},
		fileHookEvent(toolName, hookEventPre)...,
	)
}

func successHookEvents(toolName string) []harness.HookEvent {
	return fileHookEvent(toolName, hookEventSuccess)
}

func failureHookEvents(toolName string) []harness.HookEvent {
	return append(
		[]harness.HookEvent{harness.HookEventToolUseFailure},
		fileHookEvent(toolName, hookEventFailure)...,
	)
}

type hookEventPhase string

const (
	hookEventPre     hookEventPhase = "pre"
	hookEventSuccess hookEventPhase = "success"
	hookEventFailure hookEventPhase = "failure"
)

func fileHookEvent(
	toolName string,
	phase hookEventPhase,
) []harness.HookEvent {
	event, found := fileHookEventByTool(toolName, phase)
	if !found {
		return nil
	}

	return []harness.HookEvent{event}
}

//nolint:cyclop // Explicit tool-to-event mapping avoids inferred event names.
func fileHookEventByTool(
	toolName string,
	phase hookEventPhase,
) (harness.HookEvent, bool) {
	switch toolName {
	case toolNameReadFile:
		return readFileHookEvent(phase)
	case toolNameListFiles:
		return listFilesHookEvent(phase)
	case toolNameSearchText:
		return searchTextHookEvent(phase)
	case toolNameWriteFile:
		return writeFileHookEvent(phase)
	case toolNameEditFile:
		return editFileHookEvent(phase)
	case toolNameApplyPatch:
		return applyPatchHookEvent(phase)
	case toolNameMovePath:
		return movePathHookEvent(phase)
	case toolNameRemovePath:
		return removePathHookEvent(phase)
	case toolNameMakeDirectory:
		return makeDirectoryHookEvent(phase)
	default:
		return "", false
	}
}

func readFileHookEvent(phase hookEventPhase) (harness.HookEvent, bool) {
	switch phase {
	case hookEventPre:
		return harness.HookEventPreReadFile, true
	case hookEventSuccess:
		return harness.HookEventPostReadFile, true
	case hookEventFailure:
		return harness.HookEventReadFileFailure, true
	default:
		return "", false
	}
}

func listFilesHookEvent(phase hookEventPhase) (harness.HookEvent, bool) {
	switch phase {
	case hookEventPre:
		return harness.HookEventPreListFiles, true
	case hookEventSuccess:
		return harness.HookEventPostListFiles, true
	case hookEventFailure:
		return harness.HookEventListFilesFailure, true
	default:
		return "", false
	}
}

func searchTextHookEvent(phase hookEventPhase) (harness.HookEvent, bool) {
	switch phase {
	case hookEventPre:
		return harness.HookEventPreSearchText, true
	case hookEventSuccess:
		return harness.HookEventPostSearchText, true
	case hookEventFailure:
		return harness.HookEventSearchTextFailure, true
	default:
		return "", false
	}
}

func writeFileHookEvent(phase hookEventPhase) (harness.HookEvent, bool) {
	switch phase {
	case hookEventPre:
		return harness.HookEventPreWriteFile, true
	case hookEventSuccess:
		return harness.HookEventPostWriteFile, true
	case hookEventFailure:
		return harness.HookEventWriteFileFailure, true
	default:
		return "", false
	}
}

func editFileHookEvent(phase hookEventPhase) (harness.HookEvent, bool) {
	switch phase {
	case hookEventPre:
		return harness.HookEventPreEditFile, true
	case hookEventSuccess:
		return harness.HookEventPostEditFile, true
	case hookEventFailure:
		return harness.HookEventEditFileFailure, true
	default:
		return "", false
	}
}

func applyPatchHookEvent(phase hookEventPhase) (harness.HookEvent, bool) {
	switch phase {
	case hookEventPre:
		return harness.HookEventPreApplyPatch, true
	case hookEventSuccess:
		return harness.HookEventPostApplyPatch, true
	case hookEventFailure:
		return harness.HookEventApplyPatchFailed, true
	default:
		return "", false
	}
}

func movePathHookEvent(phase hookEventPhase) (harness.HookEvent, bool) {
	switch phase {
	case hookEventPre:
		return harness.HookEventPreMovePath, true
	case hookEventSuccess:
		return harness.HookEventPostMovePath, true
	case hookEventFailure:
		return harness.HookEventMovePathFailure, true
	default:
		return "", false
	}
}

func removePathHookEvent(phase hookEventPhase) (harness.HookEvent, bool) {
	switch phase {
	case hookEventPre:
		return harness.HookEventPreRemovePath, true
	case hookEventSuccess:
		return harness.HookEventPostRemovePath, true
	case hookEventFailure:
		return harness.HookEventRemovePathFailed, true
	default:
		return "", false
	}
}

func makeDirectoryHookEvent(phase hookEventPhase) (harness.HookEvent, bool) {
	switch phase {
	case hookEventPre:
		return harness.HookEventPreMakeDirectory, true
	case hookEventSuccess:
		return harness.HookEventPostMakeDirectory, true
	case hookEventFailure:
		return harness.HookEventMakeDirectoryFailure, true
	default:
		return "", false
	}
}

func (h *toolHookRuntime) messageInjection(
	ctx context.Context,
	event *elelem.ToolEvent,
) (*elelem.MessageInjection, error) {
	configuredMessages := h.take(event.CallID)

	var sessionMessage *elelem.MessageInjection

	if h.sessionEvents != nil {
		injected, err := h.sessionEvents(ctx, event)
		if err != nil {
			return nil, ctxerrors.Wrap(err, "inject session events")
		}

		sessionMessage = injected
	}

	if len(configuredMessages) == 0 {
		return sessionMessage, nil
	}

	blocks := configuredMessages
	if sessionMessage != nil {
		blocks = append(blocks, sessionMessage.Content)
	}

	content := strings.Join(blocks, hookContextTextSeparator)

	return &elelem.MessageInjection{
		Type:    elelem.RoleUser,
		Content: content,
	}, nil
}

func (h *toolHookRuntime) add(callID string, messages []string) {
	if len(messages) == 0 {
		return
	}

	h.mutex.Lock()
	defer h.mutex.Unlock()

	h.messages[callID] = append(h.messages[callID], messages...)
}

func (h *toolHookRuntime) take(callID string) []string {
	h.mutex.Lock()
	defer h.mutex.Unlock()

	messages := append([]string(nil), h.messages[callID]...)
	delete(h.messages, callID)

	return messages
}

func (h *toolHookRuntime) discard(callID string) {
	h.mutex.Lock()
	defer h.mutex.Unlock()

	delete(h.messages, callID)
}

func (h *toolHookRuntime) deny(event *elelem.ToolEvent, reason string) {
	h.discard(event.CallID)

	if event.Result != nil {
		result := hookDenialResult(reason)
		event.Result = &result

		return
	}

	h.mutex.Lock()
	defer h.mutex.Unlock()

	h.denials[event.CallID] = reason
}

func (h *toolHookRuntime) handler(
	handler elelem.ToolHandler,
) elelem.ToolHandler {
	return func(
		ctx context.Context,
		input elelem.ToolInput,
	) (elelem.ToolResult, error) {
		if reason, denied := h.takeDenial(input.CallID); denied {
			return hookDenialResult(reason), nil
		}

		return handler(ctx, input)
	}
}

func (h *toolHookRuntime) takeDenial(callID string) (string, bool) {
	h.mutex.Lock()
	defer h.mutex.Unlock()

	reason, found := h.denials[callID]
	delete(h.denials, callID)

	return reason, found
}

// hookFailureMessage is the text the model reads for a hook that stopped its
// tool. A deliberate denial reaches it verbatim. Any other failure is reduced
// to its message without the source location.
func hookFailureMessage(err error) string {
	var denial *hooks.DenialError
	if errors.As(err, &denial) {
		return denial.Reason
	}

	message := toolErrorMessage(err)

	return strings.TrimSuffix(message, ": "+hooks.ErrDenied.Error())
}

func bindToolHooks(
	toolSet *elelem.ToolSet,
	runtime *toolHookRuntime,
) {
	if toolSet == nil || runtime == nil {
		return
	}

	for _, tool := range toolSet.Definitions() {
		tool.Handler = runtime.handler(tool.Handler)
		tool.PreRun = runtime.pre
		tool.OnSuccess = runtime.success
		tool.OnError = runtime.failure
		tool.PostRun = runtime.post
		tool.PostRunMessageInjector = runtime.messageInjection
		toolSet.Add(tool)
	}
}
