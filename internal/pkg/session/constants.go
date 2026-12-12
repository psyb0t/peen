package session

import "github.com/psyb0t/peen/internal/pkg/events"

const (
	ExecutionUserStopReason   = "user requested stop"
	ExecutionUserCancelReason = "user cancelled child agent"
	AgentMessageSenderAgent   = events.AgentMessageSenderAgent

	ExecutionTerminalHooksActivityName = "terminalHooksV1"
	// ExecutionToolPhaseActivityName names the activities of a model's tool
	// call. Hook steps are tool activities too, under other names.
	ExecutionToolPhaseActivityName = "toolPhaseV1"

	EventTypeUserMessageCreated   = "userMessage.created"
	EventTypeUserMessageQueued    = "userMessage.queued"
	EventTypeUserMessageDelivered = "userMessage.delivered"
	EventTypeSkillInjected        = "skill.injected"
	EventTypeAgentRunCompleted    = "agent.run.completed"
	EventTypeAgentRunFailed       = "agent.run.failed"
	EventTypeAgentRunCancelled    = "agent.run.cancelled"
	EventTypeTurnFailed           = "turn.failed"
	EventTypeTurnCancelled        = "turn.cancelled"

	// EventTypeAgentRunMessageQueued, EventTypeAgentRunMessageDelivered,
	// and EventTypeAgentRunMessageUndelivered follow one message through a
	// running child's inbox: accepted, read by its model, or left unread
	// when the child ended.
	EventTypeAgentRunMessageQueued      = "agent.run.message.queued"
	EventTypeAgentRunMessageDelivered   = "agent.run.message.delivered"
	EventTypeAgentRunMessageUndelivered = "agent.run.message.undelivered"

	// EventTypeAgentRunTextDelta and EventTypeAgentRunThinkingDelta are the
	// fragments a running child streams so a client that reconnects mid-run
	// can replay them. A child that ended keeps its final text in its
	// assistant message events and its messages, so these rows are deleted
	// when it ends.
	EventTypeAgentRunTextDelta     = "agent.run.text.delta"
	EventTypeAgentRunThinkingDelta = "agent.run.thinking.delta"

	eventTypeToolUse    = "tool.use"
	eventTypeToolResult = "tool.result"

	// The streamed model frames a running turn stores so a client that
	// reconnects mid-turn can replay them. A turn that ended keeps its final
	// text in its messages, so these rows are deleted when it ends.
	eventTypeContentBlockStart = "content_block_start"
	eventTypeContentBlockDelta = "content_block_delta"
	eventTypeContentBlockStop  = "content_block_stop"

	// streamedEventRowsPerBatch bounds how many rows one delete transaction
	// removes. Each row sits in the table and its six indexes, so a batch this
	// size holds the single writer connection for a few milliseconds, where
	// one delete of a turn's hundreds of thousands of rows would hold it for
	// seconds.
	streamedEventRowsPerBatch = 1000

	// streamedEventInlineRows bounds how many rows ending a turn deletes
	// before it returns, so the caller never waits on a huge turn. What is
	// left is removed by PruneEndedTurnDeltas.
	streamedEventInlineRows = 20 * streamedEventRowsPerBatch

	// endedTurnPruneTurnsPerPage is how many ended turns one prune read
	// loads.
	endedTurnPruneTurnsPerPage = 100

	// endedAgentRunPruneRunsPerPage is how many ended child runs one prune
	// read loads.
	endedAgentRunPruneRunsPerPage = 100

	// endedTurnPruneMaxPages bounds how many pages of ended turns one prune
	// call examines, so a call that finds nothing still returns quickly. The
	// next call continues where it stopped.
	endedTurnPruneMaxPages = 10

	// reasonStaleCompactionHead is the log reason for a compaction left out
	// of the session chain because a later compaction replaced its head.
	reasonStaleCompactionHead = "stale_compaction_head"

	eventTypeAgentRunToolUse    = "agent.run.tool.use"
	eventTypeAgentRunToolResult = "agent.run.tool.result"

	// StoppedToolResultContent is the result Peen records for a tool call
	// that was still running when its turn or child run was stopped. The
	// turn end notice reads it as a call with no real result.
	StoppedToolResultContent = "The tool call was stopped before it " +
		"returned a result. Its effect is unknown."

	// TurnFailure values are the reasons a turn's terminal frame carries.
	TurnFailureAgentRun  = "agentRun"
	TurnFailureCancelled = "cancelled"
	TurnFailureTimeout   = "timeout"

	// TurnEndNoticeSource is the source of the turn.failed and turn.cancelled
	// notices Peen records when a turn ends without completing.
	TurnEndNoticeSource = "session.turn"

	turnFailedNoticeSummary      = "A turn failed before it finished."
	turnInterruptedNoticeSummary = "A turn was interrupted before it finished."
	turnCancelledNoticeSummary   = "A turn was stopped before it finished."

	// turnInterruptedDetail is the error of a turn whose worker or controller
	// stopped before the turn ended.
	turnInterruptedDetail = "the worker or controller stopped mid-turn"

	// turnEndDetailBytes bounds the error a turn end frame and notice carry.
	turnEndDetailBytes = 2048
	// turnEndMessageBytes bounds each user message a turn end notice
	// carries, and turnEndUndeliveredLimit how many undelivered ones.
	turnEndMessageBytes     = 1000
	turnEndUndeliveredLimit = 10
	// turnEndToolCallLimit bounds how many of the ended turn's latest tool
	// calls the notice lists, and turnEndToolArgumentBytes each one's
	// arguments.
	turnEndToolCallLimit     = 20
	turnEndToolArgumentBytes = 300

	// resumeNoticeIdentity derives the request ID of the notice a paused
	// child reads ahead of the message that resumes it, from that message's
	// request ID, so repeating the message cannot queue the notice twice.
	resumeNoticeIdentity = "resumeNotice"

	workerStateStarting = "starting"
	workerStateReady    = "ready"
	workerStateStopped  = "stopped"
	workerStateFailed   = "failed"
)
