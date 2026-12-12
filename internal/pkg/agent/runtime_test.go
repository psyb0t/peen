package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/elelem"
	"github.com/psyb0t/elelem/elelemtest"
	"github.com/psyb0t/essessey"
	"github.com/psyb0t/peen/internal/pkg/db"
	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/psyb0t/peen/internal/pkg/db/repositories"
	"github.com/psyb0t/peen/internal/pkg/events"
	"github.com/psyb0t/peen/internal/pkg/harness"
	"github.com/psyb0t/peen/internal/pkg/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	runtimeTestModelReference = "test/mock-model"
	runtimeTestModelID        = "mock-model"
	runtimeTestAgentName      = "default"
	runtimeTestTurnTimeout    = time.Minute
	runtimeTestFileMode       = 0o600
	runtimeTestDirectoryMode  = 0o700

	// runtimeTestMaxContextTokens is far above anything the fixture's turns
	// count to, so a test that does not set out to hit the limit never does.
	runtimeTestMaxContextTokens = 32768
	runtimeTestPromptBudgetOff  = -1

	runtimeTestAgentDocument = "---\nname: default\ndescription: test agent\n---\nFollow the test agent rules."
	runtimeTestConfigRules   = "Follow config rules."
	runtimeTestWorkspaceRule = "Follow workspace rules."
	runtimeTestOtherRule     = "Follow the other workspace rules."

	runtimeTestExplicitSkillName          = "review-rules"
	runtimeTestExplicitSkillMessage       = "Apply :review-rules to this task."
	runtimeTestConfigSkillInstructions    = "Config review instructions."
	runtimeTestWorkspaceSkillInstructions = "Workspace review instructions."
)

func TestRuntimeRunPersistsTranscriptEventsAndSnapshots(t *testing.T) {
	fixture := newRuntimeFixture(t, elelemtest.NewScriptedDriver(
		elelemtest.Thinking("inspect state", "done"),
	))
	events := make([]Event, 0)
	result, err := fixture.runtime.Run(context.Background(), TurnRequest{
		Message:   "inspect the workspace",
		Workspace: fixture.workspace,
		OnEvent: func(event Event) error {
			events = append(events, event)

			return nil
		},
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.True(t, result.Created)
	assert.Equal(t, "done", result.Text)
	assert.Equal(t, "inspect state", result.Thinking)
	assert.Equal(
		t,
		[]string{
			EventTypeUserMessageCreated,
			EventTypeMCPStatus,
			eventTypeTurnStarted,
			eventTypeTurnCompleted,
		},
		harnessEventTypes(events),
	)

	// The model's own output now reaches the transcript as content blocks
	// under the names that went on the wire, not under Peen-specific delta
	// names, so a stored turn and a streamed turn describe the same thing.
	assert.Equal(
		t,
		[]string{
			essessey.EventTypeContentBlockStart,
			essessey.EventTypeContentBlockDelta,
			essessey.EventTypeContentBlockStop,
			essessey.EventTypeContentBlockStart,
			essessey.EventTypeContentBlockDelta,
			essessey.EventTypeContentBlockStop,
		},
		protocolEventTypes(events),
	)

	messages, err := fixture.store.ListMessages(
		context.Background(),
		result.SessionID,
		session.ListMessagesOptions{Order: session.PageOrderAscending},
	)
	require.NoError(t, err)
	require.Len(t, messages.Items, 2)
	assert.Equal(t, []string{"inspect the workspace", "done"}, messageContents(messages.Items))
	assert.Equal(
		t,
		[]models.MessageRole{models.MessageRoleUser, models.MessageRoleAssistant},
		messageRoles(messages.Items),
	)
	assert.Equal(t, fixture.workspace, messages.Items[0].Workspace)
	assert.Equal(t, "test/mock-model", messages.Items[1].ModelID)

	query := repositories.Use(fixture.handle.GormDB)
	turn, err := query.Turn.WithContext(context.Background()).
		Where(query.Turn.SessionID.Eq(result.SessionID)).
		First()
	require.NoError(t, err)
	assert.Equal(t, string(models.TurnStateCompleted), string(turn.State))
	require.NotNil(t, turn.ContextSnapshotHash)
	require.NotNil(t, turn.PromptSnapshotHash)

	// This fixture is the direct runtime form, which has no control plane and
	// therefore no worker generation to attribute the turn to. A runtime
	// running inside a worker stamps one, which
	// TestRuntimeStampsItsWorkerGeneration covers.
	assert.Empty(t, turn.WorkerGenerationID)

	storedEvents, err := fixture.store.ListEvents(
		context.Background(),
		result.SessionID,
		session.ListEventsOptions{Order: session.PageOrderAscending},
	)
	require.NoError(t, err)
	require.Greater(t, len(storedEvents.Items), 1)

	for _, event := range storedEvents.Items {
		assert.Empty(t, event.WorkerGenerationID)
	}

	contextSnapshot, err := query.ContextSnapshot.WithContext(context.Background()).
		Where(query.ContextSnapshot.Hash.Eq(*turn.ContextSnapshotHash)).
		First()
	require.NoError(t, err)
	assert.Contains(t, contextSnapshot.ResolvedContent, runtimeTestConfigRules)
	assert.Contains(t, contextSnapshot.ResolvedContent, runtimeTestWorkspaceRule)

	promptSnapshot, err := query.PromptSnapshot.WithContext(context.Background()).
		Where(query.PromptSnapshot.Hash.Eq(*turn.PromptSnapshotHash)).
		First()
	require.NoError(t, err)
	assert.Equal(t, contextSnapshot.ResolvedContent, promptSnapshot.EffectivePrompt)

	persistedEvents, err := query.Event.WithContext(context.Background()).
		Where(query.Event.SessionID.Eq(result.SessionID)).
		Order(query.Event.Sequence.Asc()).
		Find()
	require.NoError(t, err)
	// The streamed blocks reached the live sink above. Ending the turn deletes
	// them from storage, so the stored events are the live ones without them.
	keptTypes := make([]string, 0, len(events))

	for _, eventType := range eventTypes(events) {
		switch eventType {
		case essessey.EventTypeContentBlockStart,
			essessey.EventTypeContentBlockDelta,
			essessey.EventTypeContentBlockStop:
			continue
		}

		keptTypes = append(keptTypes, eventType)
	}

	assert.Equal(t, keptTypes, persistedEventTypes(persistedEvents))
}

func TestRuntimeContinuesAfterIgnoringInvalidOptionalHarnessSource(t *testing.T) {
	driver := elelemtest.NewScriptedDriver(elelemtest.Text("done"))
	fixture := newRuntimeFixture(t, driver)
	rejectedSource := filepath.Join(
		fixture.workspace,
		".agents",
		"skills",
		"broken-skill",
	)
	require.NoError(t, os.MkdirAll(rejectedSource, runtimeTestDirectoryMode))

	events := make([]Event, 0)
	result, err := fixture.runtime.Run(context.Background(), TurnRequest{
		Message:   "keep working",
		Workspace: fixture.workspace,
		OnEvent:   collectEvents(&events),
	})
	require.NoError(t, err)
	assert.Equal(t, "done", result.Text)
	assert.Equal(t, []string{
		EventTypeUserMessageCreated,
		EventTypeHarnessWarning,
		EventTypeMCPStatus,
		EventTypeTurnStarted,
		EventTypeTurnCompleted,
	}, harnessEventTypes(events))

	payload := harnessWarningPayload{}
	require.NoError(t, json.Unmarshal(
		decodeEventPayload(t, events, EventTypeHarnessWarning),
		&payload,
	))
	require.Len(t, payload.Warnings, 1)
	assert.Equal(t, harness.SourceKindSkill, payload.Warnings[0].Kind)
	assert.Equal(t, rejectedSource, payload.Warnings[0].Source)

	requests := driver.Requests()
	require.Len(t, requests, 1)
	assert.Contains(t, requests[0].Messages[0].Text(), "broken-skill")

	stored, err := fixture.store.ListEvents(
		context.Background(),
		result.SessionID,
		session.ListEventsOptions{Order: session.PageOrderAscending},
	)
	require.NoError(t, err)
	assert.Contains(t, persistedEventTypes(stored.Items), EventTypeHarnessWarning)
}

func TestRuntimeExplicitSkillReferenceInjectsTheEffectiveSkill(t *testing.T) {
	driver := elelemtest.NewScriptedDriver(elelemtest.Text("done"))
	fixture := newRuntimeFixture(t, driver)
	writeRuntimeFile(
		t,
		filepath.Join(
			fixture.configDirectory,
			".agents",
			"skills",
			runtimeTestExplicitSkillName,
			"SKILL.md",
		),
		"---\nname: review-rules\ndescription: Config review procedure.\n---\n"+
			runtimeTestConfigSkillInstructions,
	)
	writeRuntimeFile(
		t,
		filepath.Join(
			fixture.workspace,
			".agents",
			"skills",
			runtimeTestExplicitSkillName,
			"SKILL.md",
		),
		"---\nname: review-rules\ndescription: Workspace review procedure.\n---\n"+
			runtimeTestWorkspaceSkillInstructions,
	)

	result, err := fixture.runtime.Run(context.Background(), TurnRequest{
		Message:   runtimeTestExplicitSkillMessage,
		Workspace: fixture.workspace,
	})
	require.NoError(t, err)

	requests := driver.Requests()
	require.Len(t, requests, 1)

	// The workspace skill wins over the config skill of the same name, and it
	// reaches the model as a message, not through the system prompt.
	systemPrompt := requests[0].Messages[0].Text()
	assert.Contains(t, systemPrompt, "Workspace review procedure.")
	assert.NotContains(t, systemPrompt, runtimeTestWorkspaceSkillInstructions)
	assert.NotContains(t, systemPrompt, runtimeTestConfigSkillInstructions)

	messages := requests[0].Messages
	assert.Equal(
		t,
		runtimeTestExplicitSkillMessage,
		messages[len(messages)-2].Text(),
	)
	assert.Contains(
		t,
		messages[len(messages)-1].Text(),
		runtimeTestWorkspaceSkillInstructions,
	)
	assert.NotContains(
		t,
		messages[len(messages)-1].Text(),
		runtimeTestConfigSkillInstructions,
	)

	query := repositories.Use(fixture.handle.GormDB)
	turn, err := query.Turn.WithContext(context.Background()).
		Where(query.Turn.SessionID.Eq(result.SessionID)).
		First()
	require.NoError(t, err)
	require.NotNil(t, turn.ContextSnapshotHash)

	contextSnapshot, err := query.ContextSnapshot.WithContext(context.Background()).
		Where(query.ContextSnapshot.Hash.Eq(*turn.ContextSnapshotHash)).
		First()
	require.NoError(t, err)
	assert.NotContains(
		t,
		contextSnapshot.ResolvedContent,
		runtimeTestWorkspaceSkillInstructions,
	)
}

func TestRuntimeRejectsUnknownExplicitSkillBeforeOpeningATurn(t *testing.T) {
	driver := elelemtest.NewScriptedDriver(elelemtest.Text("must not run"))
	fixture := newRuntimeFixture(t, driver)

	result, err := fixture.runtime.Run(context.Background(), TurnRequest{
		Message:   ":missing-skill inspect the project",
		Workspace: fixture.workspace,
	})
	require.ErrorIs(t, err, harness.ErrSkillNotFound)
	assert.Nil(t, result)
	assert.Empty(t, driver.Requests())

	query := repositories.Use(fixture.handle.GormDB)
	turns, err := query.Turn.WithContext(context.Background()).Find()
	require.NoError(t, err)
	assert.Empty(t, turns)
}

func TestRuntimeResumesStartupWorkspaceSession(t *testing.T) {
	driver := elelemtest.NewScriptedDriver(elelemtest.Text("first reply"), elelemtest.Text("second reply"))
	fixture := newRuntimeFixture(t, driver)
	first, err := fixture.runtime.Run(context.Background(), TurnRequest{
		Message:   "first request",
		Workspace: fixture.workspace,
	})
	require.NoError(t, err)

	// Naming the startup session routes the turn to it. The request's own
	// workspace is still ignored: a session's workspace is durable and a
	// client does not get to redirect it per turn.
	second, err := fixture.runtime.Run(context.Background(), TurnRequest{
		SessionID: &first.SessionID,
		Message:   "second request",
		Workspace: fixture.otherWorkspace,
		RequestID: uuid.New(),
		Model:     runtimeTestModelReference,
	})
	require.NoError(t, err)
	assert.False(t, second.Created)
	assert.Equal(t, first.SessionID, second.SessionID)

	requests := driver.Requests()
	require.Len(t, requests, 2)
	assert.Contains(t, requests[1].Messages[0].Text(), runtimeTestWorkspaceRule)
	assert.NotContains(t, requests[1].Messages[0].Text(), runtimeTestOtherRule)
	assert.Equal(
		t,
		[]string{"first request", "first reply", "second request"},
		messageTexts(requests[1].Messages[1:]),
	)

	messages, err := fixture.store.ListMessages(
		context.Background(),
		first.SessionID,
		session.ListMessagesOptions{Order: session.PageOrderAscending},
	)
	require.NoError(t, err)
	assert.Equal(
		t,
		[]string{
			fixture.workspace,
			fixture.workspace,
			fixture.workspace,
			fixture.workspace,
		},
		messageWorkspaces(messages.Items),
	)
}

// A session ID a client invented must not reach the model or leave a durable
// record. The turn is refused while resolving its session, before any turn row
// exists, so a forged ID cannot start work against someone else's workspace.
func TestRuntimeRejectsForgedSessionID(t *testing.T) {
	driver := elelemtest.NewScriptedDriver(elelemtest.Text("must not run"))
	fixture := newRuntimeFixture(t, driver)

	forged := uuid.New()

	result, err := fixture.runtime.Run(context.Background(), TurnRequest{
		SessionID: &forged,
		Message:   "second request",
		RequestID: uuid.New(),
	})
	require.ErrorIs(t, err, commerr.ErrNotFound)
	assert.Nil(t, result)

	assert.Empty(t, driver.Requests(), "the model must not be called")

	_, err = fixture.store.Get(context.Background(), forged)
	require.ErrorIs(t, err, commerr.ErrNotFound)
}

func TestRuntimePerTurnSystemPromptModes(t *testing.T) {
	testCases := []struct {
		name              string
		mode              PromptMode
		wantBasePrompt    bool
		wantRequestPrompt bool
	}{
		{
			name:              "append retains base prompt",
			mode:              PromptModeAppend,
			wantBasePrompt:    true,
			wantRequestPrompt: true,
		},
		{
			name:              "replace drops base prompt",
			mode:              PromptModeReplace,
			wantBasePrompt:    false,
			wantRequestPrompt: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			driver := elelemtest.NewScriptedDriver(elelemtest.Text("done"))
			fixture := newRuntimeFixture(t, driver)
			_, err := fixture.runtime.Run(context.Background(), TurnRequest{
				Message:          "test the prompt",
				Workspace:        fixture.workspace,
				SystemPrompt:     "request prompt",
				SystemPromptMode: tc.mode,
			})
			require.NoError(t, err)

			request, ok := driver.LastRequest()
			require.True(t, ok)

			systemPrompt := request.Messages[0].Text()
			assert.Equal(t, tc.wantBasePrompt, containsBasePrompt(systemPrompt))
			assert.Equal(t, tc.wantRequestPrompt, containsRequestPrompt(systemPrompt))
		})
	}
}

func newRuntimeFixture(
	t *testing.T,
	driver elelem.Driver,
) runtimeFixture {
	t.Helper()

	return newRuntimeFixtureWithOptions(t, driver, nil)
}

// newRuntimeFixtureWithOptions is newRuntimeFixture with a hook that changes
// the runtime options before construction, for the settings a test needs to
// drive rather than accept.
func newRuntimeFixtureWithOptions(
	t *testing.T,
	driver elelem.Driver,
	customize func(*RuntimeOptions),
) runtimeFixture {
	t.Helper()

	root := t.TempDir()
	configDirectory := filepath.Join(root, "config")
	workspace := filepath.Join(root, "workspace")
	otherWorkspace := filepath.Join(root, "other-workspace")
	writeRuntimeFile(t, filepath.Join(configDirectory, "AGENTS.md"), runtimeTestConfigRules)
	writeRuntimeFile(t, filepath.Join(workspace, "AGENTS.md"), runtimeTestWorkspaceRule)
	writeRuntimeFile(t, filepath.Join(otherWorkspace, "AGENTS.md"), runtimeTestOtherRule)
	writeRuntimeFile(
		t,
		filepath.Join(configDirectory, ".agents", "agents", runtimeTestAgentName+".md"),
		runtimeTestAgentDocument,
	)

	resolver, err := harness.NewResolver(configDirectory, harness.Limits{})
	require.NoError(t, err)

	stateDirectory := filepath.Join(root, "state")

	handle, err := db.Open(context.Background(), db.Config{
		Directory: stateDirectory,
	})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, handle.Close()) })

	store, err := session.NewStore(handle, session.Options{})
	require.NoError(t, err)
	registry, err := NewStaticRegistry(map[string]ModelClient{
		runtimeTestModelReference: {
			Client: elelem.New(driver),
			Model:  elelem.Model{ID: runtimeTestModelID},
		},
	})
	require.NoError(t, err)

	eventBus := events.NewBus(events.Options{})
	options := RuntimeOptions{
		Store:               store,
		Resolver:            resolver,
		Models:              registry,
		RootAgent:           runtimeTestAgentName,
		DefaultModel:        runtimeTestModelReference,
		DefaultWorkspace:    workspace,
		MaxContextTokens:    runtimeTestMaxContextTokens,
		ModelRequestTimeout: runtimeTestTurnTimeout,
		Events:              eventBus,
		ConfigDirectory:     configDirectory,
		// Compaction tests shrink the context far below any real prompt, so
		// the prompt budget is off unless a test turns it on.
		MaxSystemPromptPercent: runtimeTestPromptBudgetOff,
	}

	if customize != nil {
		customize(&options)
	}

	runtime, err := NewRuntime(context.Background(), options)
	require.NoError(t, err)

	return runtimeFixture{
		runtime:         runtime,
		store:           store,
		handle:          handle,
		workspace:       workspace,
		otherWorkspace:  otherWorkspace,
		eventBus:        eventBus,
		configDirectory: configDirectory,
		stateDirectory:  stateDirectory,
	}
}

type runtimeFixture struct {
	runtime         *Runtime
	store           *session.Store
	handle          *db.Handle
	workspace       string
	otherWorkspace  string
	eventBus        *events.Bus
	configDirectory string
	stateDirectory  string
}

func writeRuntimeFile(t *testing.T, path string, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), runtimeTestDirectoryMode))
	require.NoError(t, os.WriteFile(path, []byte(content), runtimeTestFileMode))
}

func eventTypes(events []Event) []string {
	values := make([]string, 0, len(events))
	for _, event := range events {
		values = append(values, event.Type)
	}

	return values
}

// harnessEventTypes keeps only Peen's own lifecycle records.
//
// The transcript holds two record classes in one sequence: harness records
// under Peen's names, and protocol records under the exact essessey names that
// went on the wire. A test about turn lifecycle should not have to restate
// every content block the model happened to produce, so this drops the
// protocol half and leaves the half it is asserting about.
func harnessEventTypes(events []Event) []string {
	values := make([]string, 0, len(events))

	for _, event := range events {
		if isProtocolEventType(event.Type) {
			continue
		}

		values = append(values, event.Type)
	}

	return values
}

// protocolEventTypes keeps only the records that went on the wire.
func protocolEventTypes(events []Event) []string {
	values := make([]string, 0, len(events))

	for _, event := range events {
		if !isProtocolEventType(event.Type) {
			continue
		}

		values = append(values, event.Type)
	}

	return values
}

func isProtocolEventType(eventType string) bool {
	switch eventType {
	case essessey.EventTypeMessageStart,
		essessey.EventTypePing,
		essessey.EventTypeContentBlockStart,
		essessey.EventTypeContentBlockDelta,
		essessey.EventTypeContentBlockStop,
		essessey.EventTypeMessageDelta,
		essessey.EventTypeMessageStop:
		return true
	default:
		return false
	}
}

func persistedEventTypes(events []*models.Event) []string {
	values := make([]string, 0, len(events))
	for _, event := range events {
		values = append(values, event.EventType)
	}

	return values
}

func messageContents(messages []*models.Message) []string {
	values := make([]string, 0, len(messages))
	for _, message := range messages {
		values = append(values, message.Content)
	}

	return values
}

func messageRoles(messages []*models.Message) []models.MessageRole {
	values := make([]models.MessageRole, 0, len(messages))
	for _, message := range messages {
		values = append(values, message.Role)
	}

	return values
}

func messageWorkspaces(messages []*models.Message) []string {
	values := make([]string, 0, len(messages))
	for _, message := range messages {
		values = append(values, message.Workspace)
	}

	return values
}

func messageTexts(messages []elelem.Message) []string {
	values := make([]string, 0, len(messages))
	for _, message := range messages {
		values = append(values, message.Text())
	}

	return values
}

func containsBasePrompt(value string) bool {
	return strings.Contains(value, defaultSystemPrompt)
}

func containsRequestPrompt(value string) bool {
	return strings.Contains(value, "request prompt")
}

type noticeDrainRaceStore struct {
	*session.Store
	onDrained func(context.Context) error
}

func (s *noticeDrainRaceStore) DrainSessionNotices(
	ctx context.Context,
	sessionID uuid.UUID,
) ([]*models.SessionNotice, error) {
	rows, err := s.Store.DrainSessionNotices(ctx, sessionID)
	if err != nil {
		return nil, ctxerrors.Wrap(err, "drain fixture notices")
	}

	if s.onDrained != nil {
		after := s.onDrained
		s.onDrained = nil
		if err := after(ctx); err != nil {
			return nil, ctxerrors.Wrap(err, "publish racing notice")
		}
	}

	return rows, nil
}

// ListSessionNotices runs the same racing hook after a read, which is how a
// turn that reads pending notices without consuming them sees a newer notice
// arrive right after.
func (s *noticeDrainRaceStore) ListSessionNotices(
	ctx context.Context,
	sessionID uuid.UUID,
	options session.ListSessionNoticesOptions,
) (*session.NoticePage, error) {
	page, err := s.Store.ListSessionNotices(ctx, sessionID, options)
	if err != nil {
		return nil, ctxerrors.Wrap(err, "list fixture notices")
	}

	if s.onDrained != nil {
		after := s.onDrained
		s.onDrained = nil

		if err := after(ctx); err != nil {
			return nil, ctxerrors.Wrap(err, "publish racing notice")
		}
	}

	return page, nil
}

func TestDrainPendingEventsKeepsNewerNotice(t *testing.T) {
	t.Parallel()
	fixture := inboxTestFixture(t)
	sessionID, _ := inboxSession(t, fixture)
	old, err := fixture.runtime.PublishEvent(t.Context(), events.Notice{
		SessionID: sessionID, Type: "app.changed", Source: "example",
		Summary: "old notice", Delivery: events.DeliveryQueue,
	})
	require.NoError(t, err)
	newID := uuid.New()
	fixture.runtime.store = &noticeDrainRaceStore{
		Store: fixture.store, onDrained: func(ctx context.Context) error {
			row, err := fixture.store.CreateSessionNotice(ctx, sessionID,
				session.CreateSessionNoticeInput{
					ID: newID, Type: "app.changed", Source: "example",
					Summary: "new notice", Delivery: models.NoticeDeliveryQueue,
				})
			if err != nil {
				return ctxerrors.Wrap(err, "save racing notice")
			}
			_, err = fixture.eventBus.PublishContext(ctx, events.Notice{
				ID: row.ID, SessionID: sessionID, Type: row.Type,
				Source: row.Source, Summary: row.Summary,
				Delivery: events.DeliveryQueue, CreatedAt: row.CreatedAt,
			})
			if err != nil {
				return ctxerrors.Wrap(err, "publish racing notice")
			}

			return nil
		},
	}
	batch, err := fixture.runtime.drainPendingEvents(t.Context(), sessionID)
	require.NoError(t, err)
	require.Len(t, batch.Notices, 1)
	assert.Equal(t, old.ID, batch.Notices[0].ID)
	pending := fixture.eventBus.Peek(sessionID)
	require.Len(t, pending.Notices, 1)
	assert.Equal(t, newID, pending.Notices[0].ID)
}
