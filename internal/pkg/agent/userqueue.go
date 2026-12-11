package agent

import (
	"context"
	"errors"
	"sync"

	"github.com/google/uuid"
	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/ctxscope"
	"github.com/psyb0t/elelem"
	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/psyb0t/peen/internal/pkg/harness"
	"github.com/psyb0t/peen/internal/pkg/runtimecontext"
	"github.com/psyb0t/peen/internal/pkg/session"
)

// activeUserMessageQueue joins Elelem's in-memory delivery queue to the
// active turn's durable transcript. Its mutex serializes acceptance against
// turn completion and preserves user-message order among concurrent callers.
type activeUserMessageQueue struct {
	mutex                sync.Mutex
	queue                *elelem.UserMessageQueue
	turn                 *runtimeTurn
	workspace            string
	capacity             int
	closed               bool
	deferUntilCompletion bool
	// completionSealed says the root reserved its completion boundary, so a
	// later message waits for the next turn instead of extending this one.
	completionSealed bool
	pending          []queuedUserMessage
	executionID      uuid.UUID
	workflowPending  map[uuid.UUID]int
	stopRevision     int64
	retired          chan struct{}
	retireOnce       sync.Once

	// arrived is closed and replaced each time a message is queued, so the
	// root's waitMessages and ask can block on whatever the current channel
	// is.
	arrived chan struct{}

	// interactive says a person can answer while the turn runs: the turn
	// came from a message no caller waits on, not from an event or an entry
	// point such as the OpenAI API, the MCP control server, or cron.
	// answerWaiters each take the text of one message queued after they
	// registered, in order, for MCP elicitations waiting for the user.
	interactive   bool
	answerWaiters []chan string

	// snapshot and skills resolve a :name in a queued message the way the
	// turn's own first message was resolved. skills is the ledger of every
	// skill the turn has already delivered.
	snapshot harness.Snapshot
	skills   *skillLedger

	// modelReference, model, and reasoningEffort are the running turn's
	// effective settings. A queued message may repeat them but not change
	// them. They are fixed when the queue is registered, so reading them
	// needs no lock.
	modelReference  string
	model           ModelClient
	reasoningEffort elelem.ReasoningEffort
}

type queuedUserMessage struct {
	message       string
	requestID     uuid.UUID
	sourceEventID uuid.UUID

	// skills are the messages queued right after message, one per skill the
	// message names or the named skills reference, or a note when the
	// conversation already holds the skill.
	skills []skillMessage
}

type userMessagePayload struct {
	Message       string             `json:"message"`
	SourceEventID string             `json:"sourceEventId,omitempty"`
	Images        []userMessageImage `json:"images,omitempty"`
}

// userMessageImage describes one image a user message carries, without its
// bytes, for the userMessage.created frame.
type userMessageImage struct {
	MediaType string `json:"mediaType"`
	SizeBytes int    `json:"sizeBytes"`
}

func userMessageImages(images []MessageImage) []userMessageImage {
	if len(images) == 0 {
		return nil
	}

	described := make([]userMessageImage, 0, len(images))
	for _, image := range images {
		described = append(described, userMessageImage{
			MediaType: image.MediaType, SizeBytes: len(image.Data),
		})
	}

	return described
}

func newActiveUserMessageQueue(
	prepared *preparedTurn,
	capacity int,
) (*activeUserMessageQueue, error) {
	queue, err := elelem.NewUserMessageQueue(capacity)
	if err != nil {
		return nil, ctxerrors.Wrap(err, "create active user message queue")
	}

	return &activeUserMessageQueue{
		queue:     queue,
		turn:      prepared.turn,
		workspace: prepared.workspace,
		capacity:  capacity,
		arrived:   make(chan struct{}),
		retired:   make(chan struct{}),
		interactive: !prepared.input.RequireNewTurn &&
			prepared.input.Origin == nil,
		stopRevision:   prepared.opened.Session.StopRevision,
		snapshot:       prepared.snapshot,
		skills:         prepared.skillLedger,
		modelReference: prepared.modelReference,
		model:          prepared.model,
		reasoningEffort: effectiveReasoningEffort(
			prepared.reasoningEffort,
			prepared.model,
		),
	}, nil
}

// changesRunningTurn reports whether a queued message asks the running turn to
// run differently. An empty model or reasoning level asks for nothing. A value
// that resolves to the running turn's own, such as the default model named in
// full or a level the model fits to the same one, is no change either.
func (q *activeUserMessageQueue) changesRunningTurn(input TurnRequest) bool {
	if input.SystemPrompt != "" || input.SystemPromptMode != "" {
		return true
	}

	if input.Model != "" && input.Model != q.modelReference {
		return true
	}

	if input.ReasoningEffort == elelem.ReasoningEffortUnset {
		return false
	}

	return effectiveReasoningEffort(input.ReasoningEffort, q.model) !=
		q.reasoningEffort
}

// effectiveReasoningEffort is the level a model call on model actually
// carries when requested is asked for.
func effectiveReasoningEffort(
	requested elelem.ReasoningEffort,
	model ModelClient,
) elelem.ReasoningEffort {
	// The reason only explains a difference for a log line, which the turn
	// itself writes when it fits the level for its model call.
	effort, _ := fitReasoningEffort(
		requested,
		model.Model,
		model.Client.Capabilities(model.Model),
	)

	return effort
}

func (q *activeUserMessageQueue) enqueue(
	ctx context.Context,
	input TurnRequest,
) error {
	q.mutex.Lock()
	isWorkflow := q.executionID != uuid.Nil
	q.mutex.Unlock()

	if isWorkflow {
		return q.enqueueWorkflowMessage(ctx, input)
	}

	return q.enqueueLegacyMessage(ctx, input)
}

func (q *activeUserMessageQueue) enqueueLegacyMessage(
	ctx context.Context,
	input TurnRequest,
) error {
	q.mutex.Lock()
	if q.executionID != uuid.Nil {
		q.mutex.Unlock()

		return q.enqueueWorkflowMessage(ctx, input)
	}
	defer q.mutex.Unlock()

	if q.closed {
		return ctxerrors.Wrap(commerr.ErrConflict, "active turn has completed")
	}

	// Only a workflow turn stores a queued message's images.
	if len(input.Images) > 0 {
		return imageRefusal(session.ErrImagesNeedNewTurn,
			"queue in-process user message")
	}

	// The skills are resolved now, against what the turn already holds, so an
	// unknown name refuses the message before it leaves any trace.
	skills, err := buildSkillMessages(ctx, q.snapshot, q.skills, input.Message)
	if err != nil {
		return err
	}

	if q.queue.Len()+1+len(skills) > q.capacity {
		return ctxerrors.Wrap(
			errors.Join(commerr.ErrConflict, elelem.ErrUserMessageQueueFull),
			"queue active user message",
		)
	}

	payload := userMessagePayload{Message: input.Message}
	if input.SourceEventID != uuid.Nil {
		payload.SourceEventID = input.SourceEventID.String()
	}

	if err := q.emitAccepted(ctx, input, payload); err != nil {
		return err
	}

	if err := q.enqueueWithSkills(input.Message, skills); err != nil {
		return err
	}

	q.pending = append(q.pending, queuedUserMessage{
		message:       input.Message,
		requestID:     input.RequestID,
		sourceEventID: input.SourceEventID,
		skills:        skills,
	})

	q.handAnswer(input.Message)
	close(q.arrived)
	q.arrived = make(chan struct{})

	q.logLegacyQueuedMessage(ctx, input, len(skills))

	return nil
}

func (q *activeUserMessageQueue) logLegacyQueuedMessage(
	ctx context.Context,
	input TurnRequest,
	skillCount int,
) {
	loggerContext := ctxscope.Set(
		ctx,
		ctxscope.Attr("session_id", q.turn.lease.SessionID.String()),
	)
	runtimecontext.Logger(loggerContext).Info(
		"active turn user message queued",
		"message_bytes", len(input.Message),
		"skill_messages", skillCount,
		"queued_depth", q.queue.Len(),
	)
}

// enqueueWithSkills queues a user message and its skill messages together.
// The caller has checked that they all fit, so none can be left behind.
func (q *activeUserMessageQueue) enqueueWithSkills(
	message string,
	skills []skillMessage,
) error {
	if err := q.queue.EnqueueText(message); err != nil {
		return ctxerrors.Wrap(err, "enqueue active user message")
	}

	for _, skill := range skills {
		if err := q.queue.EnqueueText(skill.text); err != nil {
			return ctxerrors.Wrap(err, "enqueue active skill message")
		}
	}

	q.skills.recordMessages(skills)

	return nil
}

func (q *activeUserMessageQueue) emitAccepted(
	ctx context.Context,
	input TurnRequest,
	payload userMessagePayload,
) error {
	if err := q.turn.emitForRequest(
		ctx,
		EventTypeUserMessageCreated,
		payload,
		input.RequestID,
		input.SourceEventID,
	); err != nil {
		return ctxerrors.Wrap(err, "emit accepted queued user message")
	}

	if err := q.turn.emitForRequest(
		ctx,
		EventTypeUserMessageQueued,
		payload,
		input.RequestID,
		input.SourceEventID,
	); err != nil {
		return ctxerrors.Wrap(err, "emit queued user message")
	}

	return nil
}

// arrival reports how many queued messages no round has taken yet, and the
// channel that closes when the next one is queued.
func (q *activeUserMessageQueue) arrival() (int, <-chan struct{}) {
	q.mutex.Lock()
	defer q.mutex.Unlock()

	if q.executionID != uuid.Nil {
		count := 0
		for _, slots := range q.workflowPending {
			count += slots
		}

		return count, q.arrived
	}

	return q.queue.Len(), q.arrived
}

func (q *activeUserMessageQueue) close() {
	q.mutex.Lock()
	defer q.mutex.Unlock()

	q.closed = true
}

func (q *activeUserMessageQueue) checkpointDelivered(
	ctx context.Context,
	messages []elelem.Message,
) error {
	q.mutex.Lock()
	if q.executionID != uuid.Nil {
		q.mutex.Unlock()

		return nil
	}

	count := queuedUserMessageCountAtEnd(messages, q.pending)
	if count == 0 {
		q.mutex.Unlock()

		return nil
	}

	delivered := append([]queuedUserMessage(nil), q.pending[:count]...)
	q.pending = q.pending[count:]
	workspace := q.workspace
	q.mutex.Unlock()

	inputs := make([]session.MessageInput, 0, len(delivered))
	for _, message := range delivered {
		inputs = append(inputs, session.MessageInput{
			Role:      models.MessageRoleUser,
			Content:   message.message,
			Workspace: workspace,
		})

		for _, skill := range message.skills {
			inputs = append(inputs, skill.storedInput(workspace))
		}
	}

	if err := q.turn.appendQueuedUserMessages(ctx, inputs); err != nil {
		return ctxerrors.Wrap(err, "checkpoint delivered queued user messages")
	}

	for _, message := range delivered {
		if err := q.emitDelivered(ctx, message); err != nil {
			return err
		}
	}

	return nil
}

// emitDelivered reports one queued message reaching the model, under the
// request ID it was sent with, so every client can mark it as landed.
func (q *activeUserMessageQueue) emitDelivered(
	ctx context.Context,
	message queuedUserMessage,
) error {
	payload := userMessagePayload{Message: message.message}
	if message.sourceEventID != uuid.Nil {
		payload.SourceEventID = message.sourceEventID.String()
	}

	if err := q.turn.emitForRequest(
		ctx,
		EventTypeUserMessageDelivered,
		payload,
		message.requestID,
		message.sourceEventID,
	); err != nil {
		return ctxerrors.Wrap(err, "emit delivered queued user message")
	}

	return q.emitSkillsDelivered(ctx, message)
}

// emitSkillsDelivered reports each skill message that reached the model with
// a delivered user message. They go out under the running turn's request ID,
// so a client adds them to the turn the message landed in.
func (q *activeUserMessageQueue) emitSkillsDelivered(
	ctx context.Context,
	message queuedUserMessage,
) error {
	for _, skill := range message.skills {
		if err := q.turn.emit(
			ctx,
			EventTypeSkillInjected,
			skill.injectedPayload(),
		); err != nil {
			return ctxerrors.Wrap(err, "emit delivered skill message")
		}
	}

	return nil
}

// queuedUserMessageCountAtEnd reports how many of the first pending messages
// make up the end of the transcript, each one a user message followed by its
// skill messages. Zero means none of them has reached the model yet.
func queuedUserMessageCountAtEnd(
	messages []elelem.Message,
	pending []queuedUserMessage,
) int {
	for count := len(pending); count > 0; count-- {
		expected := queuedMessageTexts(pending[:count])
		if len(expected) > len(messages) {
			continue
		}

		if endsWithUserTexts(messages, expected) {
			return count
		}
	}

	return 0
}

func queuedMessageTexts(pending []queuedUserMessage) []string {
	texts := make([]string, 0, len(pending))

	for _, message := range pending {
		texts = append(texts, message.message)

		for _, skill := range message.skills {
			texts = append(texts, skill.text)
		}
	}

	return texts
}

func endsWithUserTexts(messages []elelem.Message, texts []string) bool {
	start := len(messages) - len(texts)

	for index, text := range texts {
		message := messages[start+index]
		if message.Role != elelem.RoleUser || message.Text() != text {
			return false
		}
	}

	return true
}

func (r *Runtime) registerActiveUserMessageQueue(
	prepared *preparedTurn,
) error {
	queue, err := newActiveUserMessageQueue(
		prepared,
		r.maxQueuedUserMessages,
	)
	if err != nil {
		return err
	}

	sessionID := prepared.opened.Session.ID

	r.userMessageQueuesMutex.Lock()
	defer r.userMessageQueuesMutex.Unlock()

	if _, exists := r.userMessageQueues[sessionID]; exists {
		return ctxerrors.Wrap(
			commerr.ErrInvalidState,
			"active user message queue",
		)
	}

	r.userMessageQueues[sessionID] = queue
	prepared.userMessages = queue

	return nil
}

func (r *Runtime) closeActiveUserMessageQueue(prepared *preparedTurn) {
	if prepared.userMessages == nil {
		return
	}

	prepared.userMessages.close()

	sessionID := prepared.opened.Session.ID

	r.userMessageQueuesMutex.Lock()
	defer r.userMessageQueuesMutex.Unlock()

	if r.userMessageQueues[sessionID] == prepared.userMessages {
		delete(r.userMessageQueues, sessionID)
	}

	prepared.userMessages.retire()
}

// queueActiveUserMessage accepts a plain caller message only when its target
// session has a queue registered by the still-running turn. The caller holds
// the session's admission gate, so no turn can start or register its queue
// between this lookup and the caller acting on its answer.
//
// Event-triggered turns never join a queue. One that finds a turn running is
// refused as busy here, before it would hold the gate through a whole turn
// preparation only to be refused by the lease.
func (r *Runtime) queueActiveUserMessage(
	ctx context.Context,
	input TurnRequest,
) (*TurnResult, bool, error) {
	sessionID := r.turnSessionID(input)

	queue, err := r.admitUserMessageQueue(ctx, sessionID, input)
	if err != nil {
		return nil, true, ctxerrors.Wrap(err, "admit active message queue")
	}

	if queue == nil {
		return nil, false, nil
	}

	if needsNewRootTurn(input) {
		return nil, true, ctxerrors.Wrap(
			session.ErrSessionBusy,
			"request needs a new turn while one runs",
		)
	}

	if err := requireImageInput(queue.model, input.Images); err != nil {
		return nil, true, ctxerrors.Wrap(err, "queue active user message")
	}

	if queue.changesRunningTurn(input) {
		return nil, true, ctxerrors.Wrap(
			errors.Join(
				commerr.ErrValidationFailed,
				session.ErrRunningTurnSettingsChange,
			),
			"queue active user message",
		)
	}

	err = queue.enqueue(ctx, input)
	if err == nil {
		return &TurnResult{
			SessionID: sessionID,
			Queued:    true,
		}, true, nil
	}

	if !queue.ended(err) {
		return nil, true, err
	}

	// The turn ended between the lookup and the enqueue, and nothing was
	// accepted. The message starts the next turn once the old queue is gone.
	ctxscope.GetLogger(ctx).Debug("queued message found its turn ended",
		"session_id", sessionID, "turn_id", queue.turn.lease.TurnID,
		"reason", endedQueueAdmissionReason)

	select {
	case <-queue.retired:
	case <-ctx.Done():
		return nil, true, ctxerrors.Wrap(ctx.Err(),
			"wait for ended turn cleanup")
	}

	return r.queueActiveUserMessage(ctx, input)
}

// ended reports whether err refused a message only because the queue's turn
// has already ended.
func (q *activeUserMessageQueue) ended(err error) bool {
	if errors.Is(err, session.ErrTurnLeaseInactive) {
		return true
	}

	q.mutex.Lock()
	defer q.mutex.Unlock()

	return q.closed
}

func (t *runtimeTurn) appendQueuedUserMessages(
	ctx context.Context,
	messages []session.MessageInput,
) error {
	for _, message := range messages {
		t.appendMessage(message)
	}

	return t.checkpoint(ctx)
}
