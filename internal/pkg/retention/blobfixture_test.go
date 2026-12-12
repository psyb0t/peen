package retention

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/psyb0t/peen/internal/pkg/contentblob"
	"github.com/psyb0t/peen/internal/pkg/db"
	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/psyb0t/peen/internal/pkg/db/repositories"
	"github.com/psyb0t/peen/internal/pkg/session"
	"github.com/stretchr/testify/require"
)

const (
	fixtureWorkspace   = "/workspace/project"
	fixtureOldDocument = "../contentblob/testdata/oldFormatDocument.json"
	fixtureLongRepeat  = 120
)

// Names of the compacted columns, as Recompact lists them.
const (
	columnExecutionContext = "executions.context_json"
	columnActivityInput    = "execution_activities.input_json"
	columnActivityOutput   = "execution_activities.output_json"
	columnActivityContext  = "execution_activities.context_json"
	columnEventPayload     = "execution_events.payload_json"
	columnRunResponse      = "model_runs.response_messages_json"
	columnCallRequest      = "model_calls.request_messages_json"
)

// fixtureClock is the time a test database believes it is. Every Now call
// moves it forward by step, so a test can make time pass while a sweep runs.
type fixtureClock struct {
	mutex sync.Mutex
	now   time.Time
	step  time.Duration
}

func (c *fixtureClock) Now() time.Time {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	current := c.now
	c.now = c.now.Add(c.step)

	return current
}

func (c *fixtureClock) Advance(duration time.Duration) {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	c.now = c.now.Add(duration)
}

func (c *fixtureClock) SetStep(step time.Duration) {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	c.step = step
}

// oldDocument is a compacted document written by the previous compactor, the
// blobs it names, and the document it stands for.
type oldDocument struct {
	compacted string
	blobs     []contentblob.Blob
	original  string
}

func loadOldDocument(t *testing.T) oldDocument {
	t.Helper()

	encoded, err := os.ReadFile(fixtureOldDocument)
	require.NoError(t, err)

	var fixture struct {
		Compacted string            `json:"compacted"`
		Blobs     map[string]string `json:"blobs"`
	}

	require.NoError(t, json.Unmarshal(encoded, &fixture))

	blobs := make([]contentblob.Blob, 0, len(fixture.Blobs))
	for hash, data := range fixture.Blobs {
		blobs = append(blobs, contentblob.Blob{Hash: hash, Data: []byte(data)})
	}

	original, err := contentblob.Expand([]byte(fixture.Compacted),
		memoryFetch(blobs))
	require.NoError(t, err)

	return oldDocument{
		compacted: fixture.Compacted, blobs: blobs, original: string(original),
	}
}

// longDocument is a JSON document of several kilobytes that was never
// compacted. label makes its blobs differ from another document's.
func longDocument(label string) string {
	text := strings.Repeat(label+" stored text with <markup> & \\\"quotes\\\". ",
		fixtureLongRepeat)

	return `{"label":"` + label + `","messages":[{"role":"user","content":"` +
		text + `"},{"role":"assistant","content":"` + text + `"}]}`
}

// blobFixture is a real peen.db and workflows.db with two executions: one
// whose turn ended and which completed, and one that is still running.
type blobFixture struct {
	t         *testing.T
	clock     *fixtureClock
	handle    *db.Handle
	workflows *db.WorkflowStorage
	store     *session.Store
	query     *repositories.Query

	runningLease     session.Lease
	sessionID        uuid.UUID
	endedTurn        uuid.UUID
	runningTurn      uuid.UUID
	endedExecution   uuid.UUID
	runningExecution uuid.UUID
}

func newBlobFixture(t *testing.T) *blobFixture {
	t.Helper()

	clock := &fixtureClock{now: time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)}
	directory := t.TempDir()

	handle, err := db.Open(t.Context(),
		db.Config{Directory: directory, Clock: clock.Now})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, handle.Close()) })

	workflows, err := db.OpenWorkflowStorage(t.Context(), db.Config{
		Directory: directory, ContentBlobs: handle.ContentBlobs(),
	})
	require.NoError(t, err)

	handle.Workflows = workflows

	store, err := session.NewStore(handle, session.Options{Clock: clock.Now})
	require.NoError(t, err)

	fixture := &blobFixture{
		t: t, clock: clock, handle: handle, workflows: workflows,
		store: store, query: repositories.Use(handle.GormDB),
	}
	fixture.seedExecutions(t.Context())

	return fixture
}

func (f *blobFixture) seedExecutions(ctx context.Context) {
	f.t.Helper()

	opened, err := f.store.CreateOrResume(ctx, nil, session.OpenSessionOptions{
		RootAgent: "peen", ModelID: "provider/model",
	})
	require.NoError(f.t, err)

	f.sessionID = opened.Session.ID

	endedLease, endedExecution := f.startExecution(ctx)
	f.endedTurn, f.endedExecution = endedLease.TurnID, endedExecution

	// The first turn and its execution end before the second turn starts.
	f.endTurn(ctx, f.endedTurn)
	f.store.ReleaseTurn(endedLease)
	f.setExecutionState(ctx, f.endedExecution, models.ExecutionStateCompleted)

	f.runningLease, f.runningExecution = f.startExecution(ctx)
	f.runningTurn = f.runningLease.TurnID
}

func (f *blobFixture) startExecution(
	ctx context.Context,
) (session.Lease, uuid.UUID) {
	f.t.Helper()

	lease, err := f.store.AcquireTurn(ctx, f.sessionID, session.StartTurnInput{
		RequestID: uuid.New(), Workspace: fixtureWorkspace,
	})
	require.NoError(f.t, err)

	execution, err := f.store.CreateExecution(ctx, f.sessionID,
		session.CreateExecutionInput{
			ID: uuid.New(), RootTurnID: lease.TurnID,
			WorkflowVersion: "fixtureVersion", Task: "fixture task",
			WorkingDirectory: fixtureWorkspace,
			Context:          json.RawMessage(`{}`),
		})
	require.NoError(f.t, err)

	return lease, execution.ID
}

func (f *blobFixture) endTurn(ctx context.Context, turnID uuid.UUID) {
	f.t.Helper()

	repository := f.query.Turn
	_, err := repository.WithContext(ctx).Where(repository.ID.Eq(turnID)).
		UpdateColumnSimple(repository.State.Value(
			string(models.TurnStateCompleted)))
	require.NoError(f.t, err)
}

func (f *blobFixture) setExecutionState(
	ctx context.Context,
	executionID uuid.UUID,
	state models.ExecutionState,
) {
	f.t.Helper()

	repository := f.query.Execution
	_, err := repository.WithContext(ctx).
		Where(repository.ID.Eq(executionID)).
		UpdateColumnSimple(repository.State.Value(string(state)))
	require.NoError(f.t, err)
}

// putBlobs stores blobs the way the workflow converter does.
func (f *blobFixture) putBlobs(blobs []contentblob.Blob) {
	f.t.Helper()

	require.NoError(f.t,
		f.handle.ContentBlobs().PutContentBlobs(f.t.Context(), blobs))
}

// setExecutionContext writes text into the execution's context as it is.
func (f *blobFixture) setExecutionContext(id uuid.UUID, text string) {
	f.t.Helper()

	repository := f.query.Execution
	_, err := repository.WithContext(f.t.Context()).
		Where(repository.ID.Eq(id)).
		UpdateColumnSimple(repository.ContextJSON.Value(text))
	require.NoError(f.t, err)
}

func (f *blobFixture) addActivity(
	executionID uuid.UUID,
	step, input string,
	output *string,
	contextJSON string,
) uuid.UUID {
	f.t.Helper()

	// A completed activity has an output. One without ends as a failure.
	state := models.ActivityStateCompleted
	if output == nil {
		state = models.ActivityStateFailed
	}

	activity := &models.ExecutionActivity{
		ID: uuid.New(), SessionID: f.sessionID, ExecutionID: executionID,
		StepID: step, Kind: models.ActivityKindModel,
		State:        state,
		ReplayPolicy: models.ActivityReplayPolicyRetry, Name: "fixtureStep",
		InputJSON: input, OutputJSON: output, ContextJSON: contextJSON,
		ResolutionJSON: `{}`, CreatedAt: f.clock.Now(),
	}
	require.NoError(f.t, f.query.ExecutionActivity.WithContext(f.t.Context()).
		Create(activity))

	return activity.ID
}

func (f *blobFixture) addEvent(
	executionID uuid.UUID,
	sequence int64,
	payload string,
) uuid.UUID {
	f.t.Helper()

	event := &models.ExecutionEvent{
		ID: uuid.New(), SessionID: f.sessionID, ExecutionID: executionID,
		Sequence: sequence, EventType: "fixtureEvent", PayloadJSON: payload,
		CreatedAt: f.clock.Now(),
	}
	require.NoError(f.t, f.query.ExecutionEvent.WithContext(f.t.Context()).
		Create(event))

	return event.ID
}

func (f *blobFixture) addModelRun(
	turnID uuid.UUID,
	state models.ModelRunState,
	messages string,
) uuid.UUID {
	f.t.Helper()

	run := &models.ModelRun{
		ID: uuid.New(), SessionID: f.sessionID, TurnID: turnID,
		Stage: models.ModelRunStageTurn, ModelReference: "provider/model",
		ConnectionName: "provider", RequestedModelID: "model",
		RequestSettingsJSON: `{}`, State: state,
		ResponseMessagesJSON: messages, ResponseInjectionsJSON: `[]`,
		ResponseUsageJSON: `{}`, StartedAt: f.clock.Now(),
	}
	require.NoError(f.t,
		f.query.ModelRun.WithContext(f.t.Context()).Create(run))

	return run.ID
}

func (f *blobFixture) addModelCall(
	runID uuid.UUID,
	round int64,
	state models.ModelCallState,
	request string,
) uuid.UUID {
	f.t.Helper()

	call := &models.ModelCall{
		ID: uuid.New(), SessionID: f.sessionID, ModelRunID: runID,
		Round: round, RequestMessagesJSON: request, RequestToolsJSON: `[]`,
		State: state, ResponseMessageJSON: `null`, ResponseUsageJSON: `{}`,
		RetryAttemptsJSON: `[]`, StartedAt: f.clock.Now(),
	}
	require.NoError(f.t,
		f.query.ModelCall.WithContext(f.t.Context()).Create(call))

	return call.ID
}

// stored reads a compacted column as written, without expansion.
func (f *blobFixture) stored(column string, id uuid.UUID) string {
	f.t.Helper()

	queries := map[string]string{
		columnExecutionContext: `SELECT context_json FROM executions
			WHERE id = ?`,
		columnActivityInput: `SELECT input_json FROM execution_activities
			WHERE id = ?`,
		columnActivityOutput: `SELECT output_json FROM execution_activities
			WHERE id = ?`,
		columnActivityContext: `SELECT context_json FROM execution_activities
			WHERE id = ?`,
		columnEventPayload: `SELECT payload_json FROM execution_events
			WHERE id = ?`,
		columnRunResponse: `SELECT response_messages_json FROM model_runs
			WHERE id = ?`,
		columnCallRequest: `SELECT request_messages_json FROM model_calls
			WHERE id = ?`,
	}

	var text string

	require.NoError(f.t, f.handle.SQLDB().QueryRowContext(f.t.Context(),
		queries[column], id.String()).Scan(&text))

	return text
}

// blobCount is the number of rows in content_blobs.
func (f *blobFixture) blobCount() int {
	f.t.Helper()

	var count int

	require.NoError(f.t, f.handle.SQLDB().QueryRowContext(f.t.Context(),
		"SELECT COUNT(*) FROM content_blobs").Scan(&count))

	return count
}

// hasBlob reports whether a blob is stored.
func (f *blobFixture) hasBlob(hash string) bool {
	f.t.Helper()

	found, err := f.handle.ContentBlobs().GetContentBlobs(f.t.Context(),
		[]string{hash})
	require.NoError(f.t, err)

	_, ok := found[hash]

	return ok
}
