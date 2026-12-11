package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/ctxscope"
	"github.com/psyb0t/elelem"
	"github.com/psyb0t/peen/internal/pkg/harness"
	"github.com/psyb0t/peen/internal/pkg/metrics"
	"github.com/psyb0t/peen/internal/pkg/modeljson"
	"github.com/psyb0t/peen/internal/pkg/tools"
)

const (
	toolNameListFiles                = "listFiles"
	toolNameSearchText               = "searchText"
	toolNameReadFile                 = "readFile"
	toolNameWebFetch                 = "webFetch"
	toolNameWriteFile                = "writeFile"
	toolNameEditFile                 = "editFile"
	toolNameApplyPatch               = "applyPatch"
	toolNameMovePath                 = "movePath"
	toolNameMakeDirectory            = "makeDirectory"
	toolNameChangeDirectory          = "changeDirectory"
	toolNameRemovePath               = "removePath"
	toolNameRunCommand               = "runCommand"
	toolNameListJobs                 = "listJobs"
	toolNameReadJobOutput            = "readJobOutput"
	toolNameWaitJob                  = "waitJob"
	toolNameSignalJob                = "signalJob"
	toolNameUseSkill                 = "useSkill"
	toolNameLaunchAgent              = "launchAgent"
	toolNameSendMessage              = "sendMessage"
	toolNameWaitMessages             = "waitMessages"
	toolNameStopAgent                = "stopAgent"
	toolNameAsk                      = "ask"
	toolNameSearchExecutions         = "searchExecutions"
	toolNameReadExecution            = "readExecution"
	toolNameReadMetrics              = "readMetrics"
	toolNameResumeExecution          = "resumeExecution"
	toolNameResolveExecutionActivity = "resolveExecutionActivity"

	errorLocationMarker = " ["
	unknownToolError    = "tool failed"
)

// errorLocationPattern matches the source location ctxerrors appends to each
// message, such as " [/path/file.go:42 in pkg.function]". A bracket that is
// part of a message, such as one in a file path, does not match.
var errorLocationPattern = regexp.MustCompile(
	` \[[^\[\]\n]*:\d+ in \S+\]`,
)

// hostToolSet registers the host filesystem, command, and skill tools for
// one turn. The executor already carries the turn workspace and its
// observation ledger, so every file and job handler here is a thin typed
// adapter over it. snapshot is the turn's already-resolved harness context,
// which backs the skill tools only.
//
// launchAgent is deliberately NOT registered here: it needs a
// *launchAgentDeps that this function has no parameter for, and both of its
// callers (Runtime.runProvider and Runtime.runChildAgent) already build one.
// They add it with ToolSet.Add after calling this, via launchAgentTool.
func hostToolSet(
	executor *tools.JobExecutor,
	onPostRun elelem.MessageInjector,
	snapshot harness.Snapshot,
	skills *skillLedger,
	collector *metrics.Metrics,
) *elelem.ToolSet {
	registered := readOnlyHostTools(executor, onPostRun)
	registered = append(registered, mutatingHostTools(executor, onPostRun)...)
	registered = append(registered, jobHostTools(executor, onPostRun)...)
	registered = append(
		registered,
		skillHostTools(snapshot, skills, onPostRun)...,
	)

	return elelem.NewToolSet(instrumentTools(registered, collector)...)
}

func instrumentTools(
	tools []elelem.Tool,
	collector *metrics.Metrics,
) []elelem.Tool {
	for index := range tools {
		tools[index] = instrumentTool(tools[index], collector)
	}

	return tools
}

// SystemAgentScopeKey marks a system worker's logging scope.
const SystemAgentScopeKey = "system_agent"

// auditSystemToolCall leaves one info record per system agent tool call, which
// reaches the audit log. It names the tool and never its arguments, because a
// command or a file edit may hold a secret.
func auditSystemToolCall(
	ctx context.Context,
	tool string,
	outcome string,
	duration time.Duration,
) {
	if _, found := ctxscope.Get(ctx)[SystemAgentScopeKey]; !found {
		return
	}

	ctxscope.GetLogger(ctx).Info(
		"system agent tool call",
		"tool", tool,
		"outcome", outcome,
		"duration_ms", duration.Milliseconds(),
	)
}

func instrumentTool(tool elelem.Tool, collector *metrics.Metrics) elelem.Tool {
	handler := tool.Handler
	if collector == nil || handler == nil {
		return tool
	}

	tool.Handler = func(
		ctx context.Context,
		call elelem.ToolInput,
	) (elelem.ToolResult, error) {
		startedAt := time.Now()
		result, err := handler(ctx, call)

		outcome := metrics.OutcomeSuccess
		if err != nil || result.IsError {
			outcome = metrics.OutcomeError
		}

		if errors.Is(err, context.Canceled) ||
			errors.Is(err, context.DeadlineExceeded) {
			outcome = metrics.OutcomeCancelled
		}

		duration := time.Since(startedAt)
		collector.ToolCompleted(ctx, tool.Name, outcome, duration)
		auditSystemToolCall(ctx, tool.Name, outcome, duration)

		return result, err
	}

	return tool
}

// restrictToolSet keeps only a named agent's explicit tool allowlist. A nil
// list means the agent definition supplied no restriction, so it preserves
// the complete host set. An empty list deliberately exposes no tools.
func restrictToolSet(
	toolSet *elelem.ToolSet,
	allowedTools []string,
) (*elelem.ToolSet, error) {
	if allowedTools == nil {
		return toolSet, nil
	}

	restricted := elelem.NewToolSet()
	seen := make(map[string]struct{}, len(allowedTools))

	for _, name := range allowedTools {
		if name == "" {
			return nil, ctxerrors.Wrap(
				commerr.ErrValidationFailed,
				"agent allowed-tools contains an empty name",
			)
		}

		if _, exists := seen[name]; exists {
			return nil, ctxerrors.Wrapf(
				commerr.ErrValidationFailed,
				"agent allowed-tools repeats %q",
				name,
			)
		}

		tool, found := toolSet.Get(name)
		if !found {
			return nil, ctxerrors.Wrapf(
				commerr.ErrValidationFailed,
				"agent allowed-tools names unavailable tool %q",
				name,
			)
		}

		seen[name] = struct{}{}

		restricted.Add(tool)
	}

	return restricted, nil
}

func readOnlyHostTools(
	executor *tools.JobExecutor,
	onPostRun elelem.MessageInjector,
) []elelem.Tool {
	return []elelem.Tool{
		hostTool(
			toolNameListFiles,
			listFilesDescription,
			listFilesSchema,
			executor.ListFiles,
			onPostRun,
		),
		hostTool(
			toolNameSearchText,
			searchTextDescription,
			searchTextSchema,
			executor.SearchText,
			onPostRun,
		),
		readFileTool(executor, onPostRun),
		hostTool(
			toolNameWebFetch,
			webFetchDescription,
			webFetchSchema,
			executor.WebFetch,
			onPostRun,
		),
	}
}

func mutatingHostTools(
	executor *tools.JobExecutor,
	onPostRun elelem.MessageInjector,
) []elelem.Tool {
	return []elelem.Tool{
		hostTool(
			toolNameWriteFile,
			writeFileDescription,
			writeFileSchema,
			executor.WriteFile,
			onPostRun,
		),
		hostTool(
			toolNameEditFile,
			editFileDescription,
			editFileSchema,
			executor.EditFile,
			onPostRun,
		),
		applyPatchTool(executor, onPostRun),
		hostTool(
			toolNameMovePath,
			movePathDescription,
			movePathSchema,
			executor.MovePath,
			onPostRun,
		),
		hostTool(
			toolNameMakeDirectory,
			makeDirectoryDescription,
			makeDirectorySchema,
			executor.MakeDirectory,
			onPostRun,
		),
		hostTool(
			toolNameRemovePath,
			removePathDescription,
			removePathSchema,
			executor.RemovePath,
			onPostRun,
		),
		waitingTool(hostTool(
			toolNameRunCommand,
			fmt.Sprintf(
				runCommandDescription,
				executor.Limits().CommandTimeout,
			),
			runCommandSchema,
			executor.RunCommand,
			onPostRun,
		)),
	}
}

func applyPatchTool(
	executor *tools.JobExecutor,
	onPostRun elelem.MessageInjector,
) elelem.Tool {
	return elelem.Tool{
		Name:                   toolNameApplyPatch,
		Description:            applyPatchDescription,
		ArgumentsSchema:        json.RawMessage(applyPatchSchema),
		Handler:                applyPatchToolHandler(executor.ApplyPatch),
		PostRunMessageInjector: onPostRun,
	}
}

func applyPatchToolHandler(
	run func(
		context.Context,
		tools.ApplyPatchInput,
	) (tools.ApplyPatchOutput, error),
) elelem.ToolHandler {
	return func(
		ctx context.Context,
		call elelem.ToolInput,
	) (elelem.ToolResult, error) {
		ctx = tools.ContextWithToolCallID(ctx, call.CallID)
		ctx = contextWithParentToolCallID(ctx, call.CallID)

		var input tools.ApplyPatchInput
		if err := decodeToolArguments(call.Arguments, &input); err != nil {
			return elelem.NewToolErrorResult(toolErrorMessage(err)), nil
		}

		output, err := run(ctx, input)
		if err != nil {
			if isTurnEndingError(err) {
				return elelem.ToolResult{}, ctxerrors.Wrap(
					err,
					"run apply patch tool",
				)
			}

			output.Error = toolErrorMessage(err)
		}

		encoded, marshalErr := modeljson.Marshal(output)
		if marshalErr != nil {
			return elelem.ToolResult{}, ctxerrors.Wrap(
				marshalErr,
				"marshal apply patch result",
			)
		}

		return elelem.ToolResult{
			Content: string(encoded),
			IsError: err != nil,
		}, nil
	}
}

// jobHostTools are the process-job tools. They are split from the mutating
// file tools because they operate on supervised processes rather than the
// filesystem, and because one list of thirteen tools reads worse than two.
func jobHostTools(
	executor *tools.JobExecutor,
	onPostRun elelem.MessageInjector,
) []elelem.Tool {
	return []elelem.Tool{
		hostTool(
			toolNameListJobs,
			listJobsDescription,
			listJobsSchema,
			executor.ListJobs,
			onPostRun,
		),
		hostTool(
			toolNameReadJobOutput,
			readJobOutputDescription,
			readJobOutputSchema,
			executor.ReadJobOutput,
			onPostRun,
		),
		waitingTool(hostTool(
			toolNameWaitJob,
			fmt.Sprintf(waitJobDescription, executor.Limits().WaitJobTimeout),
			waitJobSchema,
			executor.WaitJob,
			onPostRun,
		)),
		hostTool(
			toolNameSignalJob,
			signalJobDescription,
			signalJobSchema,
			executor.SignalJob,
			onPostRun,
		),
	}
}

// waitingTool lets a tool that waits run past PEEN_TOOL_TIMEOUT. Its own wait
// argument bounds the call instead, so a model can wait hours for a build.
func waitingTool(tool elelem.Tool) elelem.Tool {
	tool.Timeout = waitingToolTimeout

	return tool
}

// hostTool builds one registered tool. onPostRun runs after every call and is
// how session events reach the model: it fires at a tool boundary whatever the
// agent happened to be doing.
func hostTool[Input any, Output any](
	name string,
	description string,
	schema string,
	run func(context.Context, Input) (Output, error),
	onPostRun elelem.MessageInjector,
) elelem.Tool {
	return elelem.Tool{
		Name:                   name,
		Description:            description,
		ArgumentsSchema:        json.RawMessage(schema),
		Handler:                hostToolHandler(run),
		PostRunMessageInjector: onPostRun,
	}
}

// hostToolHandler decodes typed arguments, runs the operation, and encodes the
// result. An operation failure becomes a model-visible tool error so the agent
// can recover, a tool's own deadline included. Only the end of the turn's own
// context ends the turn.
func hostToolHandler[Input any, Output any](
	run func(context.Context, Input) (Output, error),
) elelem.ToolHandler {
	return func(
		ctx context.Context,
		call elelem.ToolInput,
	) (elelem.ToolResult, error) {
		// runCommand records which call started a job, and the tools package
		// cannot learn the ID from the model's JSON arguments.
		ctx = tools.ContextWithToolCallID(ctx, call.CallID)
		// launchAgent records the same ID as the started run's parent tool
		// call, for internal transcript correlation.
		ctx = contextWithParentToolCallID(ctx, call.CallID)

		var input Input
		if err := decodeToolArguments(call.Arguments, &input); err != nil {
			return elelem.NewToolErrorResult(toolErrorMessage(err)), nil
		}

		output, err := run(ctx, input)
		if err != nil {
			if endsTurn(ctx, err) {
				return elelem.ToolResult{}, ctxerrors.Wrap(err, "run host tool")
			}

			return elelem.NewToolErrorResult(toolErrorMessage(err)), nil
		}

		encoded, err := modeljson.Marshal(output)
		if err != nil {
			return elelem.ToolResult{}, ctxerrors.Wrap(
				err,
				"marshal host tool result",
			)
		}

		return elelem.ToolResult{Content: string(encoded)}, nil
	}
}

func decodeToolArguments(arguments json.RawMessage, target any) error {
	if len(bytes.TrimSpace(arguments)) == 0 {
		return nil
	}

	decoder := json.NewDecoder(bytes.NewReader(arguments))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(target); err != nil {
		return ctxerrors.Wrap(err, "decode tool arguments")
	}

	return nil
}

// isTurnEndingError separates infrastructure failure from a tool result the
// model can react to. A cancellation or deadline error counts as one.
func isTurnEndingError(err error) bool {
	return errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded)
}

// endsTurn reports whether a host tool's error ends the turn. A cancellation
// or deadline error ends it only when ctx, the context the tool ran in, is
// done too. Otherwise the tool hit its own deadline, and the model reads that
// as a failed call.
func endsTurn(ctx context.Context, err error) bool {
	return isTurnEndingError(err) && ctx.Err() != nil
}

// toolErrorMessage renders the human part of the error chain. ctxerrors
// appends bracketed source locations after the messages, and those are
// operational detail the model must not receive.
func toolErrorMessage(err error) string {
	if err == nil {
		return unknownToolError
	}

	message := err.Error()
	if strings.Contains(message, errorLocationMarker) {
		message = errorLocationPattern.ReplaceAllString(message, "")
	}

	message = strings.TrimSpace(message)
	if message == "" {
		return unknownToolError
	}

	return message
}
