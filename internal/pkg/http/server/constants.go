package server

import (
	"github.com/psyb0t/aichteeteapee"
	"github.com/psyb0t/peen/internal/pkg/config"
)

// Header names, auth schemes, and content types come from aichteeteapee rather
// than being retyped here. Only X-Session-ID is Peen's own, so it is the only
// one defined locally.
const (
	mcpBaseURL         = "/mcp/v1"
	mcpMountPattern    = mcpBaseURL + "/{path...}"
	apiBaseURL         = "/api/v1"
	openAIBaseURL      = "/openai/v1"
	openAIMountPattern = openAIBaseURL + "/{path...}"
	apiMountPattern    = apiBaseURL + "/{path...}"
	spaMountPattern    = "/{path...}"

	// webSocketPath is its own literal, not derived from apiBaseURL: the
	// WebSocket and the REST API are separate surfaces with separate paths.
	webSocketPath      = "/ws/v1"
	privateMetricsPath = "/metrics"

	// staleAPIPathV1, staleAPIPathAPI, and staleAPIPathWS name the prefixes a
	// client built against the previous /v1 split would still request. The
	// SPA catch-all answers these with a JSON 404 instead of index.html, so a
	// stale client fails loudly rather than silently receiving the app shell.
	staleAPIPathV1  = "/v1"
	staleAPIPathAPI = "/api"
	staleAPIPathWS  = "/ws"

	webDistRoot       = "web/dist"
	spaIndexFile      = "index.html"
	spaAllowedMethods = "GET, HEAD"

	// webSocketMaxPendingMessages bounds the message.send frames one session
	// can have accepted and not finished. A frame past it is refused with
	// USER_MESSAGE_QUEUE_FULL, so a client that sends faster than the session
	// admits cannot make the controller hold an unbounded number of decoded
	// requests.
	webSocketMaxPendingMessages = 64

	// webSocketMessageStoppedReason is logged when a stopped turn ends a
	// WebSocket message, which is not a failure.
	webSocketMessageStoppedReason = "turn_stopped"

	serviceName          = "peen"
	metricRouteUnmatched = "unmatched"

	// metricRouteControlSurface counts every request the SPA catch-all
	// answers, so its asset paths do not each become a series.
	metricRouteControlSurface = "controlSurface"
	webSocketHubName          = serviceName

	headerAuthorization     = aichteeteapee.HeaderNameAuthorization
	headerRequestID         = aichteeteapee.HeaderNameXRequestID
	headerAccept            = aichteeteapee.HeaderNameAccept
	headerContentType       = aichteeteapee.HeaderNameContentType
	headerWebSocketProtocol = "Sec-WebSocket-Protocol"

	// headerSessionID selects the durable session and has no shared-library
	// equivalent because it is specific to Peen's contract.
	headerSessionID = "X-Session-ID"

	// bearerScheme is the scheme TOKEN, without the trailing space that
	// aichteeteapee.AuthSchemeBearer carries for prefix trimming. This code
	// splits the header on its space and compares the token, which rejects
	// malformed values that a prefix trim would accept.
	bearerScheme = "Bearer"

	webSocketSessionIDParameter = "sessionId"
	webSocketClientIDParameter  = "clientID"
	webSocketSubprotocol        = "peen.v1"
	webSocketMetadataSessionID  = "sessionId"
	webSocketMetadataRequestID  = "requestId"
	webSocketMetadataSequence   = "sequence"
	//nolint:gosec // Public protocol label, not a credential.
	webSocketBearerSubprotocolPrefix   = "peen.bearer."
	webSocketMessageSendEventType      = "message.send"
	webSocketMessageCompletedEventType = "message.completed"
	webSocketMessageFailedEventType    = "message.failed"

	mediaTypeJSON = aichteeteapee.ContentTypeJSON
	mediaTypeAny  = "*/*"

	internalServerErrorMessage           = "internal server error"
	validationFailureMessage             = "invalid request"
	invalidJSONBodyMessage               = "invalid JSON request body"
	workspaceDirectoryNotFoundMessage    = "workspace directory does not exist"
	eventTypeAndSummaryMessage           = "type and summary are required"
	jobSignalRequiredMessage             = "signal is required"
	invalidJobStateMessage               = "unknown job state filter"
	invalidJobStreamMessage              = "unknown job output stream"
	invalidJobSignalMessage              = "unknown job signal"
	invalidSessionIDMessage              = "invalid session id"
	invalidBearerTokenMessage            = "invalid bearer token"
	webSocketMessageRejectedMessage      = "websocket message rejected"
	webSocketMessageFailedMessage        = "websocket message failed"
	webSocketMessageMissingIDMessage     = "message.send requires an id"
	webSocketAgentFinishedMessage        = "the agent has finished"
	webSocketAgentNotFoundMessage        = "this session has no such agent run"
	webSocketHarnessConfigurationMessage = "Peen could not start this turn because the workspace agent configuration is invalid."                 //nolint:lll // Client-safe text must remain one sentence.
	webSocketInvalidSkillReason          = "Each directory in .agents/skills must contain a SKILL.md file whose name matches the directory."      //nolint:lll // Client-safe text must remain one sentence.
	webSocketInvalidInstructionReason    = "Check AGENTS.md and .agents/rules files for valid, nonempty instructions."                            //nolint:lll // Client-safe text must remain one sentence.
	webSocketInvalidAgentReason          = "Check .agents/agents for a valid named-agent document."                                               //nolint:lll // Client-safe text must remain one sentence.
	webSocketInvalidHookReason           = "Check .agents/hooks.yaml and .agents/events for valid handler definitions."                           //nolint:lll // Client-safe text must remain one sentence.
	webSocketHarnessLimitReason          = "Reduce the number or size of files in the workspace agent configuration."                             //nolint:lll // Client-safe text must remain one sentence.
	webSocketUnreadableHarnessReason     = "Check that the workspace agent configuration files are readable."                                     //nolint:lll // Client-safe text must remain one sentence.
	webSocketPromptBudgetReason          = "Shorten the rules and instructions that load on every turn, or raise PEEN_MAX_SYSTEM_PROMPT_PERCENT." //nolint:lll // Client-safe text must remain one sentence.
	unsupportedResponseMessage           = "unsupported response representation"
	sessionNotFoundMessage               = "session not found"
	jobNotFoundMessage                   = "job not found"
	agentRunNotFoundMessage              = "agent run not found"
	compactionNotFoundMessage            = "compaction not found"
	modelRunNotFoundMessage              = "model run not found"
	contextSnapshotNotFoundMessage       = "context snapshot not found"
	promptSnapshotNotFoundMessage        = "prompt snapshot not found"
	learnedFileNotFoundMessage           = "learned file not found"
	workspacePathNotFoundMessage         = "workspace path not found"
	workspaceDirectoryNotEmptyMessage    = "workspace directory is not empty"
	workspacePathRefusedMessage          = "path must be a clean relative path inside the workspace" //nolint:lll // Client-safe text must remain one sentence.
	agentSpaceUnchangedMessage           = "the workspace already runs in this agent space"          //nolint:lll // Client-safe text must remain one sentence.
	systemSessionAgentSpaceMessage       = "the system session's agent space cannot be changed"      //nolint:lll // Client-safe text must remain one sentence.
	staleAPIPathMessage                  = "no such path"
	httpRequestRejectedLogMessage        = "HTTP request rejected"
	httpRequestFailedLogMessage          = "HTTP request failed"

	maximumRequestBodyBytes  int64 = 1 << 20
	workspaceFileContentPath       = apiBaseURL + "/session/files/content"
	fileRequestBodyOverhead  int64 = 64 << 10
	defaultMaxFileAPIBytes         = config.DefaultMaxFileAPIBytes
)
