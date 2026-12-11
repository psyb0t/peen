package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/elelem"
	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/psyb0t/peen/internal/pkg/harness"
	"github.com/psyb0t/peen/internal/pkg/metrics"
	"github.com/psyb0t/peen/internal/pkg/runtimecontext"
	"github.com/psyb0t/peen/internal/pkg/session"
)

const (
	compactionTranscriptOpenTag  = "<prior-conversation>"
	compactionTranscriptCloseTag = "</prior-conversation>"
	compactionRoleSeparator      = ": "
	compactionToolCallLead       = "tool call "
	compactionReasoningLead      = "assistant reasoning: "
	compactionArgumentSeparator  = " "
	compactionLineBreak          = "\n"
	// compactionImageNoteFormat stands in for an image part, which the text
	// transcript cannot carry, so the summary still records that it was there.
	compactionImageNoteFormat = "[image %s]\n"

	// Try original results first. Bounded retries keep their start and end
	// only after the summarizer refuses the transcript as too large.
	compactionToolResultUnlimited  = -1
	compactionToolResultBytes      = 4000
	compactionToolResultTightBytes = 1000
	compactionToolResultCutFormat  = "\n[... %d bytes left out ...]\n"
	compactionToolResultOmitted    = "[result left out to fit the summarizer]"

	// compactionToolResultEnds splits a clipped result's room between its
	// start and its end.
	compactionToolResultEnds = 2

	// compactionReasonInputShrunk is logged when the summarizer refused its
	// transcript as too large and is asked again with shorter tool results.
	compactionReasonInputShrunk = "summary_input_shrunk"

	// compactionReasonBudgetExceeded is the stable reason logged when a
	// request's transcript no longer fits the configured budget.
	compactionReasonBudgetExceeded = "context_budget_exceeded"
	// compactionReasonNothingToSummarize is logged when no history can bring
	// a request under budget, so room is made without a summary.
	compactionReasonNothingToSummarize = "nothing_to_summarize"
	// compactionReasonPlanReleased is logged when a model round dropped
	// history the summarize plan names, so the turn continues without it.
	compactionReasonPlanReleased = "plan_released_after_drop"
	// compactionReasonSummaryTruncated is logged when the summarizer stopped
	// at its output limit, so the stored summary is missing its end.
	compactionReasonSummaryTruncated = "summary_truncated"
	compactionOutcomeSucceeded       = "succeeded"
	compactionOutcomeFailed          = "failed"

	// compactionReasonSummaryFailed is logged when a summarization call failed
	// or produced no summary, so the request goes out with the oldest history
	// left out instead.
	compactionReasonSummaryFailed = "summary_failed"

	// compactionReasonSummaryRetried is logged when the summarizer stopped at
	// its output limit and is asked once more for a shorter summary.
	compactionReasonSummaryRetried = "summary_over_limit_retried"

	// compactionLengthLimitFormat follows the transcript, outside it, so the
	// summarizer knows the room the summary has to fit.
	compactionLengthLimitFormat = "\n\nWrite the summary in at most %d tokens."
	// compactionPressureFormat follows the length limit when the summary
	// carried forward already fills most of that room.
	compactionPressureFormat = " The earlier summary at the start of the " +
		"transcript already takes about %d of them, so the new summary has " +
		"to be tighter than it: keep what the remaining work needs and cut " +
		"what it no longer does, as the rules on short space say."
	// compactionRetryFormat replaces the length limit on the one retry after
	// a summary ran past its output limit and came back cut off.
	compactionRetryFormat = "\n\nAn earlier attempt ran past %d tokens and " +
		"was cut off. Write the whole summary again in at most %d tokens, " +
		"keeping what the remaining work needs first, as the rules on short " +
		"space say."

	// compactionPressurePercent is how full the carried summary has to be,
	// as a share of the summary room, before the summarizer is told to
	// compress it.
	compactionPressurePercent = 75
	// compactionRetryTargetPercent is the share of the summary room the retry
	// asks for, low enough that the rewrite fits with margin.
	compactionRetryTargetPercent = 50
	percentDenominator           = 100

	// compactionMinimumSummaryTokens is the smallest room a summary is asked
	// to fit when the configured room does not fit the context.
	compactionMinimumSummaryTokens = 512
	// compactionSummaryRoomDivisor shrinks the room between attempts.
	compactionSummaryRoomDivisor = 2
)

// compactionSummary is one summarization call's result.
type compactionSummary struct {
	Text         string
	ModelID      string
	InputTokens  int64
	OutputTokens int64
}

// summarizeFunc produces one replacement summary from rendered transcript
// text. Production calls the configured compaction model; a test substitutes a
// deterministic seam so prefix selection can be proven without a provider.
type summarizeFunc func(context.Context, string) (compactionSummary, error)

// transcriptRenderer bounds results to positive byte limits, leaves them out
// at zero, and retains original content for a negative limit.
type transcriptRenderer func(toolResultBytes int) string

// compactionToolResultLimits lists the tool result bounds the summarizer is
// tried with, in order, while it refuses the transcript as too large.
func compactionToolResultLimits() []int {
	return []int{
		compactionToolResultUnlimited, compactionToolResultBytes,
		compactionToolResultTightBytes, 0,
	}
}

// compactionHookPayload gives hooks the stable facts of one real summary
// replacement. It deliberately excludes transcript content and summary text.
type compactionHookPayload struct {
	Workspace       string `json:"workspace"`
	EstimatedTokens int    `json:"estimatedTokens"`
	BudgetTokens    int    `json:"budgetTokens"`
	Round           int    `json:"round"`
	UnitsCovered    int    `json:"unitsCovered"`
	MessagesCovered int    `json:"messagesCovered"`
	SummaryTokens   int64  `json:"summaryTokens,omitempty"`
}

type compactionHook func(
	context.Context,
	harness.HookEvent,
	compactionHookPayload,
) error

// compactionOptions are the deployment settings one compactor needs.
type compactionOptions struct {
	Store           session.Storage
	Models          ModelResolver
	Metrics         *metrics.Metrics
	ModelReference  string
	Prompt          string
	PromptHash      string
	MaxOutputTokens int
	Timeout         time.Duration
	Workspace       string
	Hook            compactionHook

	// TargetPercent is how much of the budget the rest of the request may
	// take after a summary. Zero summarizes only as much as the request
	// needs to fit.
	TargetPercent int

	// Summarize replaces the provider call. Nil uses the configured model.
	Summarize summarizeFunc
}

// withDefaults fills the summary-only settings a caller left at zero, so an
// embedding Go program does not have to restate every deployment bound.
func (o compactionOptions) withDefaults(defaultModel string) compactionOptions {
	if o.ModelReference == "" {
		o.ModelReference = defaultModel
	}

	if o.MaxOutputTokens <= 0 {
		o.MaxOutputTokens = defaultCompactionOutputTokens
	}

	if o.Timeout <= 0 {
		o.Timeout = defaultModelRequestTimeout
	}

	return o
}

func (o compactionOptions) validate() error {
	if o.Store == nil || o.Models == nil {
		return ctxerrors.Wrap(
			commerr.ErrRequiredFieldNotSet,
			"compaction dependency",
		)
	}

	if o.ModelReference == "" || o.Prompt == "" ||
		o.MaxOutputTokens <= 0 || o.Timeout <= 0 {
		return ctxerrors.Wrap(
			ErrInvalidCompactionOptions,
			"compaction settings",
		)
	}

	return nil
}

// compactor replaces a completed history prefix with a durable summary when a
// request exceeds the context budget.
//
// One compactor serves one turn. It carries that turn's reconstruction plan
// and advances it after each committed compaction, so a second compaction in
// the same run plans against what is left instead of re-covering stored rows.
// Elelem calls the limit hook serially within a run, so the state needs no
// lock.
type compactor struct {
	workflowInput *workflowRoundInput
	options       compactionOptions
	sessionID     uuid.UUID
	turnID        uuid.UUID
	plan          reconstructionPlan
	sink          compactionSink
	active        *compactionHead

	// room is the summary room prefix selection chose for the compaction in
	// progress. Zero means the configured room.
	room int

	// agentRunID marks compaction model work done for a child agent. Session
	// and parent-turn attribution stay either way, so a compaction run remains
	// joinable to the turn that owns it.
	agentRunID *uuid.UUID

	// refresh reloads the plan and chain head immediately before compacting.
	//
	// A session turn needs none: its coverable history is everything that
	// completed before the turn started, which the turn cannot change. A child
	// agent's whole conversation is written during the turn, so its plan is
	// stale the moment it is built and has to be reread from the durable child
	// transcript.
	refresh planRefresher

	// onCompacted, when set, receives the stored sequence of the last message
	// each committed summary covers, so state derived from the replaced
	// messages can follow them out of the transcript.
	onCompacted func(throughSequence int64)
}

// planRefresher rereads a compactor's reconstruction plan and the chain head
// it would supersede.
type planRefresher func(
	context.Context,
) (reconstructionPlan, *compactionHead, error)

// compactionHead is the chain head a later compaction supersedes. It is the
// shape both a session compaction and a child compaction share, so one
// compactor serves either without knowing which table it writes.
type compactionHead struct {
	ID                 uuid.UUID `json:"id"`
	FromMessageID      uuid.UUID `json:"fromMessageId"`
	FromSequence       int64     `json:"fromSequence"`
	SourceMessageCount int64     `json:"sourceMessageCount"`
	// SummaryTokens is the size of the summary the next compaction carries
	// forward. Zero when the head was saved before Peen recorded it.
	SummaryTokens int64 `json:"summaryTokens,omitempty"`
}

// compactionSink stores one committed summary in the durable record that owns
// it. A session turn and a child agent run keep separate rows, so the sink is
// what decides which.
type compactionSink interface {
	persist(
		ctx context.Context,
		input session.CompactionInput,
	) (*compactionHead, error)
}

func newCompactor(
	options compactionOptions,
	sessionID uuid.UUID,
	turnID uuid.UUID,
	plan reconstructionPlan,
	sink compactionSink,
	active *compactionHead,
) (*compactor, error) {
	if err := options.validate(); err != nil {
		return nil, ctxerrors.Wrap(err, "validate compaction options")
	}

	if sessionID == uuid.Nil || turnID == uuid.Nil {
		return nil, ctxerrors.Wrap(
			ErrInvalidCompactionOptions,
			"compaction session or turn",
		)
	}

	if sink == nil {
		return nil, ctxerrors.Wrap(
			ErrInvalidCompactionOptions,
			"compaction sink",
		)
	}

	return &compactor{
		options:   options,
		sessionID: sessionID,
		turnID:    turnID,
		plan:      plan,
		sink:      sink,
		active:    active,
	}, nil
}

// sessionCompactionSink writes the session's own compaction rows.
type sessionCompactionSink struct {
	store     session.Storage
	sessionID uuid.UUID
}

func (s sessionCompactionSink) persist(
	ctx context.Context,
	input session.CompactionInput,
) (*compactionHead, error) {
	stored, err := s.store.CreateCompaction(ctx, s.sessionID, input)
	if err != nil {
		return nil, ctxerrors.Wrap(err, "store compaction")
	}

	return sessionCompactionHead(stored), nil
}

// agentRunCompactionSink writes one child agent's own compaction rows, so a
// child compaction never touches the session transcript or its compactions.
type agentRunCompactionSink struct {
	store      session.Storage
	sessionID  uuid.UUID
	agentRunID uuid.UUID
}

func (s agentRunCompactionSink) persist(
	ctx context.Context,
	input session.CompactionInput,
) (*compactionHead, error) {
	stored, err := s.store.CreateAgentRunCompaction(
		ctx,
		s.sessionID,
		s.agentRunID,
		session.AgentRunCompactionInput{
			FromMessageID:          input.FromMessageID,
			ToMessageID:            input.ToMessageID,
			FromSequence:           input.FromSequence,
			ToSequence:             input.ToSequence,
			DirectFromSequence:     input.DirectFromSequence,
			DirectToSequence:       input.DirectToSequence,
			Summary:                input.Summary,
			SourceMessageCount:     input.SourceMessageCount,
			InputTokenCount:        input.InputTokenCount,
			SummaryTokenCount:      input.SummaryTokenCount,
			ModelID:                input.ModelID,
			PromptHash:             input.PromptHash,
			SupersedesCompactionID: input.SupersedesCompactionID,
		},
	)
	if err != nil {
		return nil, ctxerrors.Wrap(err, "store child compaction")
	}

	return childCompactionHead(stored), nil
}

// handle is Peen's PreMaxTokensReached hook.
//
// A prefix that cannot be selected for a summary makes room without one:
// handleUnselectablePrefix leaves older history out of the request with
// fitRequestContext and returns nil, and the stored transcript keeps it.
// Every other failure path returns an error and leaves event.Messages as it
// found them. Elelem aborts the run on a handler error, which is the point:
// the alternative to a stored summary is dropping conversation the caller can
// neither see in the response nor reconstruct afterwards.
//
//nolint:funlen // One compaction safety boundary.
func (c *compactor) handle(
	ctx context.Context,
	event *elelem.TokenLimitEvent,
) (handleErr error) {
	startedAt := time.Now()
	// The estimate that went over the budget. Counting candidates and
	// installing the summary overwrite the event's own field.
	triggeredTokens := event.EstimatedTokens

	runtimecontext.Logger(ctx).Debug(
		"context compaction started",
		"estimated_tokens", event.EstimatedTokens,
		"budget_tokens", event.BudgetTokens,
		"round", event.Round,
	)
	defer func() {
		runtimecontext.Logger(ctx).Debug(
			"context compaction finished",
			"outcome", compactionOutcome(handleErr),
			"estimated_tokens", event.EstimatedTokens,
			"budget_tokens", event.BudgetTokens,
			"round", event.Round,
			"duration_ms", time.Since(startedAt).Milliseconds(),
		)
	}()

	if err := c.reloadPlan(ctx); err != nil {
		return ctxerrors.Wrap(err, "reload reconstruction plan")
	}

	if err := c.plan.verify(event.Messages); err != nil {
		return ctxerrors.Wrap(err, "verify reconstruction plan")
	}

	units, room, err := c.selectPrefix(event)
	if err != nil {
		return handleUnselectablePrefix(ctx, event, err)
	}

	c.room = room
	messagesCovered := c.plan.messageCount(units)

	summary, err := c.summarize(ctx, c.renderTranscript(event.Messages, units))
	if err != nil {
		return fitAfterSummaryFailure(ctx, event, ctxerrors.Wrap(
			err, "summarize completed prefix"))
	}

	text := strings.TrimSpace(summary.Text)
	if text == "" {
		return fitAfterSummaryFailure(ctx, event, ctxerrors.Wrap(
			ErrCompactionEmptySummary,
			"the compaction model returned no summary",
		))
	}

	payload := c.hookPayload(event, units, messagesCovered, 0)
	if err := c.runHook(ctx, harness.HookEventPreCompact, payload); err != nil {
		return ctxerrors.Wrap(err, "run pre-compaction hooks")
	}

	outcome := c.summaryOutcome(units, summary)

	if err := c.commit(ctx, event, units, text, summary); err != nil {
		if errors.Is(err, ErrCompactionInsufficient) {
			return fitAfterSummaryFailure(ctx, event, err)
		}

		return err
	}

	payload = c.hookPayload(
		event,
		units,
		messagesCovered,
		summary.OutputTokens,
	)
	payload.EstimatedTokens = triggeredTokens

	if err := c.runHook(
		ctx,
		harness.HookEventPostCompact,
		payload,
	); err != nil {
		runtimecontext.Logger(ctx).Warn(
			"post-compaction hook failed, continuing",
			"err", err,
			"units_covered", units,
			"messages_covered", messagesCovered,
		)
	}

	outcome.log(ctx,
		"estimated_tokens", triggeredTokens,
		"budget_tokens", event.BudgetTokens,
		"round", event.Round,
	)

	return nil
}

// compactionSummaryOutcome is what one committed summary replaced and the
// room it was written in.
type compactionSummaryOutcome struct {
	sessionID       uuid.UUID
	agentRunID      *uuid.UUID
	unitsCovered    int
	messagesCovered int
	summaryTokens   int64
	roomTokens      int
	carriedTokens   int64
	tightened       bool
}

// summaryOutcome records a summary before the compactor advances past it, so
// the counts and the carried summary are the ones the summarizer saw.
func (c *compactor) summaryOutcome(
	units int,
	summary compactionSummary,
) compactionSummaryOutcome {
	outcome := compactionSummaryOutcome{
		sessionID:       c.sessionID,
		agentRunID:      c.agentRunID,
		unitsCovered:    units,
		messagesCovered: c.plan.messageCount(units),
		summaryTokens:   summary.OutputTokens,
		roomTokens:      c.summaryRoom(),
		tightened:       c.carriedSummaryNearLimit(),
	}

	if c.active != nil {
		outcome.carriedTokens = c.active.SummaryTokens
	}

	return outcome
}

func (o compactionSummaryOutcome) log(ctx context.Context, extra ...any) {
	attributes := []any{
		"reason", compactionReasonBudgetExceeded,
		"session_id", o.sessionID,
		"units_covered", o.unitsCovered,
		"messages_covered", o.messagesCovered,
		"summary_tokens", o.summaryTokens,
		"summary_room_tokens", o.roomTokens,
		"carried_summary_tokens", o.carriedTokens,
		"asked_for_tighter_summary", o.tightened,
	}
	if o.agentRunID != nil {
		attributes = append(attributes, "agent_run_id", *o.agentRunID)
	}

	runtimecontext.Logger(ctx).Info(
		"replaced completed history with a stored summary",
		append(attributes, extra...)...,
	)
}

// reloadPlan rereads the plan when the compactor has a refresher.
//
// Rereading also replaces the chain head, so a compactor whose transcript grew
// since construction supersedes the row that is actually active rather than
// the one that was active when it was built.
func (c *compactor) reloadPlan(ctx context.Context) error {
	if c.refresh == nil {
		return nil
	}

	plan, active, err := c.refresh(ctx)
	if err != nil {
		return err
	}

	c.plan = plan
	c.active = active

	return nil
}

func (c *compactor) hookPayload(
	event *elelem.TokenLimitEvent,
	units int,
	messages int,
	summaryTokens int64,
) compactionHookPayload {
	return compactionHookPayload{
		Workspace:       c.options.Workspace,
		EstimatedTokens: event.EstimatedTokens,
		BudgetTokens:    event.BudgetTokens,
		Round:           event.Round,
		UnitsCovered:    units,
		MessagesCovered: messages,
		SummaryTokens:   summaryTokens,
	}
}

func (c *compactor) runHook(
	ctx context.Context,
	event harness.HookEvent,
	payload compactionHookPayload,
) error {
	if c.options.Hook == nil {
		return nil
	}

	if err := c.options.Hook(ctx, event, payload); err != nil {
		return ctxerrors.Wrap(err, "run compaction hook")
	}

	return nil
}

func compactionOutcome(err error) string {
	if err == nil {
		return compactionOutcomeSucceeded
	}

	return compactionOutcomeFailed
}

// handleUnselectablePrefix makes room without a summary when no completed
// history can be summarized, and returns any other error as is.
func handleUnselectablePrefix(
	ctx context.Context,
	event *elelem.TokenLimitEvent,
	err error,
) error {
	if !errors.Is(err, ErrCompactionUnavailable) {
		return err
	}

	logNothingToSummarize(ctx, err)

	if err := fitRequestContext(ctx, event); err != nil {
		return ctxerrors.Wrap(err, "fit request without a summary")
	}

	return nil
}

// logNothingToSummarize records that summarize mode fell back to making room
// without a summary, because no history could free the room.
func logNothingToSummarize(ctx context.Context, err error) {
	runtimecontext.Logger(ctx).Warn(
		"no history can be summarized to bring the request under budget, "+
			"making room without a summary",
		"reason", compactionReasonNothingToSummarize,
		"err", err,
	)
}

// fitAfterSummaryFailure makes room for the request without a summary when
// the summary call failed, came back empty, or did not leave the request
// under budget, so the model request that follows drops the oldest history to
// fit, as the compaction setting documents. A turn that is being cancelled
// still fails, because it has no next request.
func fitAfterSummaryFailure(
	ctx context.Context,
	event *elelem.TokenLimitEvent,
	cause error,
) error {
	if ctx.Err() != nil {
		return cause
	}

	runtimecontext.Logger(ctx).Warn(
		"compaction summary failed, dropping the oldest history instead",
		"reason", compactionReasonSummaryFailed,
		"err", cause,
	)

	if err := fitRequestContext(ctx, event); err != nil {
		return ctxerrors.Wrap(err, "fit request without a summary")
	}

	return nil
}

// leaveHistoryAfterSummaryFailure keeps the saved context when a summary call
// failed or came back empty, so the model request that follows drops the
// oldest history to fit, as the compaction setting documents. A turn that is
// being cancelled still fails, because it has no next request.
func leaveHistoryAfterSummaryFailure(
	ctx context.Context,
	saved json.RawMessage,
	cause error,
) (workflowCompactionResult, error) {
	if ctx.Err() != nil {
		return workflowCompactionResult{}, cause
	}

	runtimecontext.Logger(ctx).Warn(
		"compaction summary failed, dropping the oldest history instead",
		"reason", compactionReasonSummaryFailed,
		"err", cause,
	)

	return workflowCompactionResult{Context: saved}, nil
}

// selectPrefix picks the smallest completed prefix whose removal leaves room
// for the leading context, the preserved raw tail, the current turn, and a
// summary, and returns that summary room.
//
// It tries the configured room first and then smaller ones, so a context too
// full for the configured room still gets a tighter summary instead of losing
// its oldest history outright.
//
// Once a prefix fits, it keeps covering more units while the rest of the
// request is over TargetPercent of the budget, so one compaction frees a
// block of room and the next turns fit without compacting again. The newest
// ended turn is never eligible, so recent work stays as it was. When no
// eligible prefix reaches the target, the smallest prefix that fits is used.
func (c *compactor) selectPrefix(
	event *elelem.TokenLimitEvent,
) (int, int, error) {
	ranges := c.plan.coverableRanges()
	if len(ranges) == 0 {
		return 0, 0, ctxerrors.Wrap(
			ErrCompactionUnavailable,
			"no completed history is eligible for compaction",
		)
	}

	original := event.Messages
	triggeredTokens := event.EstimatedTokens

	defer func() {
		event.Messages = original
		event.EstimatedTokens = triggeredTokens
	}()

	eligible := ranges[len(ranges)-1].last

	// estimates[units-1] is the request's size with that many units replaced,
	// counted the first time a room needs it. Every range starts where the
	// previous one ended, so the units are counted in order.
	estimates := make([]int, 0, eligible)

	for _, candidates := range ranges {
		for _, room := range compactionSummaryRooms(c.options.MaxOutputTokens) {
			for units := candidates.first; units <= candidates.last; units++ {
				if units > len(estimates) {
					event.Messages = c.replacePrefix(original, units,
						compactionSummaryLead)

					if _, err := event.IsOverBudget(); err != nil {
						return 0, 0, ctxerrors.Wrap(err,
							"count compaction candidate")
					}

					estimates = append(estimates, event.EstimatedTokens)
				}

				if estimates[units-1]+room <= event.BudgetTokens {
					target, err := c.extendToTarget(event, original, ranges,
						&estimates, units)
					if err != nil {
						return 0, 0, err
					}

					return target, room, nil
				}
			}
		}
	}

	return 0, 0, ctxerrors.Wrapf(
		ErrCompactionUnavailable,
		"%d eligible units do not free the %d token smallest summary room",
		eligible,
		smallestCompactionSummaryRoom(c.options.MaxOutputTokens),
	)
}

// smallestCompactionSummaryRoom is the last room compactionSummaryRooms
// tries for configured.
func smallestCompactionSummaryRoom(configured int) int {
	rooms := compactionSummaryRooms(configured)

	return rooms[len(rooms)-1]
}

// extendToTarget returns the fewest units, from fitting onward, whose
// replacement brings the request to TargetPercent of the budget or below, or
// fitting itself when no prefix in fitting's range gets that far. It stays
// in that range, so it never reaches into the last-resort units that would
// summarize the newest ended turn. estimates grows as units are counted, the
// same way selectPrefix counts them.
func (c *compactor) extendToTarget(
	event *elelem.TokenLimitEvent,
	original []elelem.Message,
	ranges []unitRange,
	estimates *[]int,
	fitting int,
) (int, error) {
	target := event.BudgetTokens * c.options.TargetPercent /
		percentDenominator
	if c.options.TargetPercent <= 0 || (*estimates)[fitting-1] <= target {
		return fitting, nil
	}

	last := fitting

	for _, candidates := range ranges {
		if candidates.first <= fitting && fitting <= candidates.last {
			last = candidates.last
		}
	}

	for units := fitting + 1; units <= last; units++ {
		if units > len(*estimates) {
			event.Messages = c.replacePrefix(original, units,
				compactionSummaryLead)

			if _, err := event.IsOverBudget(); err != nil {
				return 0, ctxerrors.Wrap(err, "count compaction target")
			}

			*estimates = append(*estimates, event.EstimatedTokens)
		}

		if (*estimates)[units-1] <= target {
			return units, nil
		}
	}

	return fitting, nil
}

// compactionSummaryRooms lists the summary rooms to try, the configured room
// first and then each half of it down to compactionMinimumSummaryTokens.
func compactionSummaryRooms(configured int) []int {
	rooms := []int{configured}

	room := configured / compactionSummaryRoomDivisor
	for room >= compactionMinimumSummaryTokens {
		rooms = append(rooms, room)
		room /= compactionSummaryRoomDivisor
	}

	return rooms
}

// commit installs the real summary, recounts, and stores the row only when the
// authoritative count fits. A recount that still does not fit leaves the
// transcript untouched rather than persisting a replacement that bought
// nothing.
func (c *compactor) commit(
	ctx context.Context,
	event *elelem.TokenLimitEvent,
	units int,
	text string,
	summary compactionSummary,
) error {
	original := event.Messages
	event.Messages = c.replacePrefix(
		original,
		units,
		summaryMessageText(compactionSummaryLead, text),
	)

	over, err := event.IsOverBudget()
	if err != nil {
		event.Messages = original

		return ctxerrors.Wrap(err, "recount compacted transcript")
	}

	if over {
		event.Messages = original

		return ctxerrors.Wrapf(
			ErrCompactionInsufficient,
			"%d tokens against a %d budget after summarizing",
			event.EstimatedTokens,
			event.BudgetTokens,
		)
	}

	stored, err := c.persist(ctx, units, text, summary)
	if err != nil {
		event.Messages = original

		return err
	}

	throughSequence := c.plan.Units[units-1].ToSequence

	c.active = stored
	c.plan.advance(units)

	if c.onCompacted != nil {
		c.onCompacted(throughSequence)
	}

	return nil
}

// compactionInput names the durable messages the summary replaces.
func (c *compactor) compactionInput(
	units int,
	text string,
	summary compactionSummary,
) session.CompactionInput {
	covered := c.plan.Units[:units]
	first := covered[0]
	last := covered[len(covered)-1]

	input := session.CompactionInput{
		FromMessageID:      first.FromMessageID,
		ToMessageID:        last.ToMessageID,
		FromSequence:       first.FromSequence,
		ToSequence:         last.ToSequence,
		DirectFromSequence: first.FromSequence,
		DirectToSequence:   last.ToSequence,
		Summary:            text,
		SourceMessageCount: int64(c.plan.messageCount(units)),
		InputTokenCount:    summary.InputTokens,
		SummaryTokenCount:  summary.OutputTokens,
		ModelID:            summary.ModelID,
		PromptHash:         c.options.PromptHash,
	}

	// A later compaction summarizes the active summary plus the next raw
	// messages, so the new row starts where the old one did and supersedes it.
	// Ranges that overlap would otherwise compete during reconstruction.
	if c.active != nil {
		input.FromMessageID = c.active.FromMessageID
		input.FromSequence = c.active.FromSequence
		input.SourceMessageCount += c.active.SourceMessageCount
		input.SupersedesCompactionID = &c.active.ID
	}

	return input
}

func (c *compactor) persist(
	ctx context.Context,
	units int,
	text string,
	summary compactionSummary,
) (*compactionHead, error) {
	input := c.compactionInput(units, text, summary)

	stored, err := c.sink.persist(ctx, input)
	if err != nil {
		return nil, err
	}

	return stored, nil
}

// replacePrefix returns the transcript with the covered units replaced by one
// synthetic summary message, leaving the leading system context and everything
// after the covered range exactly as they were.
func (c *compactor) replacePrefix(
	messages []elelem.Message,
	units int,
	content string,
) []elelem.Message {
	start := c.plan.summaryStart()
	tail := c.plan.LeadCount + c.plan.messageCount(units)

	next := make([]elelem.Message, 0, start+1+len(messages)-tail)
	next = append(next, messages[:start]...)
	next = append(next, compactionSummaryMessage(content))

	return append(next, messages[tail:]...)
}

// renderTranscript builds the summarizer's input: the active summary when
// there is one, then the raw messages this compaction covers.
func (c *compactor) renderTranscript(
	messages []elelem.Message,
	units int,
) transcriptRenderer {
	start := c.plan.summaryStart()
	end := c.plan.LeadCount + c.plan.messageCount(units)

	return renderCompactionMessages(messages[start:end])
}

func (c *compactor) summarize(
	ctx context.Context,
	render transcriptRenderer,
) (compactionSummary, error) {
	if c.options.Summarize != nil {
		return c.options.Summarize(ctx, render(compactionToolResultBytes))
	}

	return c.callModel(ctx, render)
}

// callModel runs the separate bounded summarization request.
//
// It carries no tools, no context budget, and no current user message. The
// missing budget is deliberate: a limit hook here is what would let a
// compaction trigger a compaction. When the summarizer refuses a transcript
// as larger than its window, callModel renders it again with shorter tool
// results and asks once more, down to a transcript with none.
func (c *compactor) callModel(
	ctx context.Context,
	render transcriptRenderer,
) (compactionSummary, error) {
	model, err := c.options.Models.ResolveModel(c.options.ModelReference)
	if err != nil {
		return compactionSummary{}, ctxerrors.Wrap(
			err,
			"resolve compaction model",
		)
	}

	return summarizeShrinkingTranscript(render,
		func(transcript string) (compactionSummary, error) {
			return c.summarizeTranscript(ctx, model, transcript)
		},
		func(err error, limit int) {
			c.logSummaryInputShrunk(ctx, err, limit)
		})
}

// summarizeShrinkingTranscript calls summarize with the transcript render
// gives for each of compactionToolResultLimits in turn, moving on only while
// summarize refuses the transcript as too large and the next one is
// shorter. shrunk hears each move with the refusal and the new limit.
func summarizeShrinkingTranscript(
	render transcriptRenderer,
	summarize func(string) (compactionSummary, error),
	shrunk func(error, int),
) (compactionSummary, error) {
	limits := compactionToolResultLimits()
	transcript := render(limits[0])
	summary, err := summarize(transcript)

	for _, limit := range limits[1:] {
		if !errors.Is(err, ErrCompactionUnavailable) {
			return summary, err
		}

		shorter := render(limit)
		if len(shorter) >= len(transcript) {
			continue
		}

		shrunk(err, limit)

		transcript = shorter
		summary, err = summarize(transcript)
	}

	return summary, err
}

func (c *compactor) logSummaryInputShrunk(
	ctx context.Context,
	err error,
	limit int,
) {
	runtimecontext.Logger(ctx).Warn(
		"summarizer refused its transcript as too large, retrying with "+
			"shorter tool results",
		"reason", compactionReasonInputShrunk,
		"session_id", c.sessionID,
		"tool_result_bytes", limit,
		"err", err,
	)
}

// summarizeTranscript asks for one summary of transcript, and once more for
// a shorter one when the first stopped at its output limit.
func (c *compactor) summarizeTranscript(
	ctx context.Context,
	model ModelClient,
	transcript string,
) (compactionSummary, error) {
	response, err := c.requestSummary(ctx, model,
		transcript+c.lengthInstruction())
	if err != nil {
		return compactionSummary{}, err
	}

	if response.FinishReason.IsTruncated() {
		c.logSummaryOverLimit(ctx, response, compactionReasonSummaryRetried)

		response, err = c.requestSummary(ctx, model,
			transcript+c.retryInstruction())
		if err != nil {
			return compactionSummary{}, err
		}
	}

	if response.FinishReason.IsTruncated() {
		c.logSummaryOverLimit(ctx, response, compactionReasonSummaryTruncated)
	}

	return compactionSummary{
		Text:         response.Text,
		ModelID:      response.Model,
		InputTokens:  response.Usage.Prompt,
		OutputTokens: response.Usage.Completion,
	}, nil
}

// requestSummary runs one audited summarization request for the transcript
// followed by its length instruction.
func (c *compactor) requestSummary(
	ctx context.Context,
	model ModelClient,
	userText string,
) (*elelem.Response, error) {
	prompt := elelem.NewPrompt().
		WithSystem(c.options.Prompt).
		UserText(userText)

	audit, err := c.newCompactionAudit(ctx, model)
	if err != nil {
		return nil, ctxerrors.Wrap(err, "start compaction model audit")
	}

	response, err := c.runCompactionRequest(ctx, model, prompt, audit)
	if err != nil {
		return nil, ctxerrors.Wrap(err, "run compaction request")
	}

	return response, nil
}

// lengthInstruction states the summary's room, and asks for a tighter
// summary when the one carried forward already fills most of it.
func (c *compactor) lengthInstruction() string {
	instruction := fmt.Sprintf(compactionLengthLimitFormat, c.summaryRoom())
	if !c.carriedSummaryNearLimit() {
		return instruction
	}

	return instruction + fmt.Sprintf(compactionPressureFormat,
		c.active.SummaryTokens)
}

// retryInstruction asks for the whole summary again in part of its room.
func (c *compactor) retryInstruction() string {
	room := c.summaryRoom()

	return fmt.Sprintf(compactionRetryFormat, room,
		room*compactionRetryTargetPercent/percentDenominator)
}

func (c *compactor) carriedSummaryNearLimit() bool {
	return c.active != nil &&
		c.active.SummaryTokens*percentDenominator >=
			int64(c.summaryRoom())*compactionPressurePercent
}

// summaryRoom is the output limit of the compaction in progress: the room
// prefix selection chose, or the configured room before any selection.
func (c *compactor) summaryRoom() int {
	if c.room > 0 {
		return c.room
	}

	return c.options.MaxOutputTokens
}

func (c *compactor) logSummaryOverLimit(
	ctx context.Context,
	response *elelem.Response,
	reason string,
) {
	runtimecontext.Logger(ctx).Warn(
		"compaction summary stopped at its output limit",
		"reason", reason,
		"session_id", c.sessionID,
		"max_output_tokens", c.summaryRoom(),
		"output_tokens", response.Usage.Completion,
		"reasoning_tokens", response.Usage.Reasoning,
	)
}

func (c *compactor) runCompactionRequest(
	ctx context.Context,
	model ModelClient,
	prompt elelem.Prompt,
	audit *modelAuditRecorder,
) (*elelem.Response, error) {
	startedAt := time.Now()
	onRetry := func(ctx context.Context, attempt elelem.RetryAttempt) error {
		return audit.onRetry(ctx, providerReplayAttempt(ctx, attempt))
	}
	request := elelem.NewRequest(model.Client).
		WithModel(model.Model).
		WithPrompt(prompt).
		WithMaxOutputTokens(int64(c.summaryRoom())).
		WithTimeout(c.options.Timeout).
		OnRoundStart(audit.onRoundStart).
		OnRoundEnd(audit.onRoundEnd).
		OnAssistantMessage(audit.onAssistantMessage).
		OnRetry(onRetry).
		PreMaxTokensReached(rejectCompactionBudget)

	// Reasoning tokens count against the same output limit as the summary,
	// so the summarizer reasons as little as the model allows.
	effort, _ := fitReasoningEffort(elelem.ReasoningEffortNone, model.Model,
		model.Client.Capabilities(model.Model))
	if effort != elelem.ReasoningEffortUnset {
		request.WithReasoningEffort(effort)
	}

	response, err := runProviderReplay(ctx, request, c.options.Timeout,
		onRetry, nil)

	persistCtx := context.WithoutCancel(ctx)
	if auditErr := audit.finish(persistCtx, response, err); auditErr != nil {
		err = errors.Join(err, auditErr)
	}

	observeModelRequest(
		persistCtx,
		c.options.Metrics,
		modelMetricStageCompaction,
		modelMetricFunctionCompaction,
		c.options.ModelReference,
		startedAt,
		time.Time{},
		response,
		err,
	)

	return response, err
}

func (c *compactor) newCompactionAudit(
	ctx context.Context,
	model ModelClient,
) (*modelAuditRecorder, error) {
	settings, err := newModelAuditSettings(
		model.Model,
		false,
		0,
		0,
		c.summaryRoom(),
		0,
		0,
		0,
		c.options.Timeout,
	)
	if err != nil {
		return nil, ctxerrors.Wrap(
			err,
			"marshal compaction model request settings",
		)
	}

	if c.workflowInput != nil {
		settings, err = rootWorkflowAuditSettings(ctx, settings,
			*c.workflowInput, nil)
		if err != nil {
			return nil, ctxerrors.Wrap(err, "link compaction activity audit")
		}
	}

	audit, err := newModelAuditRecorder(ctx, modelAuditOptions{
		Store:               c.options.Store,
		SessionID:           c.sessionID,
		TurnID:              c.turnID,
		AgentRunID:          c.agentRunID,
		Stage:               models.ModelRunStageCompaction,
		ModelReference:      c.options.ModelReference,
		Model:               model.Model,
		RequestSettingsJSON: settings,
		Now:                 time.Now,
	})
	if err != nil {
		return nil, ctxerrors.Wrap(err, "create compaction model audit")
	}

	return audit, nil
}

// rejectCompactionBudget refuses to compact the summarizer's own input.
//
// The request sets no WithMaxContextTokens, but the model still carries a
// context window, so Elelem would otherwise install DropOldestUnits here and
// quietly drop the oldest part of the prefix. That prefix would still be
// marked covered by the stored row, which is the exact silent loss this whole
// policy exists to prevent. Failing instead returns ErrCompactionUnavailable
// and changes no history. summarizeShrinkingTranscript catches that error and
// retries with shorter tool results in the transcript, and the caller treats
// what is left as a prefix that cannot be summarized.
func rejectCompactionBudget(
	_ context.Context,
	event *elelem.TokenLimitEvent,
) error {
	return ctxerrors.Wrapf(
		ErrCompactionUnavailable,
		"the prefix is %d tokens against a %d token summarizer budget",
		event.EstimatedTokens,
		event.BudgetTokens,
	)
}

// compactionSummaryMessage builds the synthetic history message.
//
// RoleUser, never RoleSystem: the text summarizes what the user and the model
// said, and promoting it to system authority would let summarized
// conversation outrank the deployment's own instructions.
func compactionSummaryMessage(content string) elelem.Message {
	return elelem.Message{
		Role:    elelem.RoleUser,
		Content: elelem.Text(content),
		Origin:  elelem.MessageOriginSeed,
	}
}

// clipCompactionReasoning bounds the reasoning the summarizer reads the way
// clipCompactionToolResult bounds a result: a negative limit means no limit,
// and a longer text keeps its start at a character boundary.
func clipCompactionReasoning(reasoning string, limit int) string {
	if limit < 0 || len(reasoning) <= limit {
		return reasoning
	}

	return workflowUTF8Prefix(reasoning, limit)
}

func writeCompactionMessage(
	builder *strings.Builder,
	message elelem.Message,
	toolResultBytes int,
) {
	text := message.Text()
	if message.Role == elelem.RoleTool {
		text = withoutToolOutputNotice(
			clipCompactionToolResult(text, toolResultBytes))
	}

	builder.WriteString(message.Role)
	builder.WriteString(compactionRoleSeparator)
	builder.WriteString(text)
	builder.WriteString(compactionLineBreak)

	// A decision made while thinking is often the only record of why the
	// visible reply did what it did, so the summarizer reads it too.
	if reasoning := strings.TrimSpace(message.Reasoning); reasoning != "" &&
		message.Role == elelem.RoleAssistant {
		builder.WriteString(compactionReasoningLead)
		builder.WriteString(clipCompactionReasoning(reasoning, toolResultBytes))
		builder.WriteString(compactionLineBreak)
	}

	for _, part := range message.Content {
		if part.Type != elelem.PartTypeImage || part.Image == nil {
			continue
		}

		fmt.Fprintf(builder, compactionImageNoteFormat, part.Image.MediaType)
	}

	for _, call := range message.ToolCalls {
		builder.WriteString(compactionToolCallLead)
		builder.WriteString(call.Name)
		builder.WriteString(compactionArgumentSeparator)
		builder.WriteString(string(call.Arguments))
		builder.WriteString(compactionLineBreak)
	}
}
