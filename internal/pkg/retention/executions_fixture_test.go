package retention

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/psyb0t/go-workflows/backend"
	"github.com/psyb0t/go-workflows/backend/history"
	"github.com/psyb0t/go-workflows/client"
	"github.com/psyb0t/go-workflows/core"
	"github.com/psyb0t/go-workflows/worker"
	"github.com/psyb0t/go-workflows/workflow"
	"github.com/psyb0t/peen/internal/pkg/db"
	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/psyb0t/peen/internal/pkg/db/repositories"
	"github.com/psyb0t/peen/internal/pkg/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testWorkspace      = "/workspace/project"
	testModel          = "provider/model"
	testWorkflowName   = "retentionTestV1"
	testReleaseSignal  = "release"
	testWaitTimeout    = 20 * time.Second
	testPollInterval   = 20 * time.Millisecond
	testFinalContext   = `{"messages":["final context"]}`
	testFinalOutput    = `{"text":"finished"}`
	testFailureMessage = "round budget exhausted"
)

// chainWorkflow continues as new until no handoff is left, so one instance
// leaves a real run of executions in workflows.db.
func chainWorkflow(ctx workflow.Context, remaining int) error {
	if remaining > 0 {
		return workflow.ContinueAsNew(ctx, remaining-1)
	}

	return nil
}

// waitingWorkflow stays active until it is signalled.
func waitingWorkflow(ctx workflow.Context) error {
	workflow.NewSignalChannel[struct{}](ctx, testReleaseSignal).Receive(ctx)

	return nil
}

// deterministicBackend submits instances under the execution ID the runtime
// derives from the instance ID.
type deterministicBackend struct {
	backend.Backend
}

func (b deterministicBackend) CreateWorkflowInstance(
	ctx context.Context,
	instance *workflow.Instance,
	event *history.Event,
) error {
	instance.ExecutionID = uuid.NewSHA1(uuid.NameSpaceOID,
		[]byte(instance.InstanceID)).String()

	return b.Backend.CreateWorkflowInstance(ctx, instance, event)
}

type testClock struct {
	mutex sync.Mutex
	now   time.Time
}

func (c *testClock) Now() time.Time {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	return c.now
}

func (c *testClock) set(value time.Time) {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	c.now = value
}

// harness holds both real SQLite files and a store over peen.db.
type harness struct {
	t         *testing.T
	handle    *db.Handle
	workflows *db.WorkflowStorage
	store     *session.Store
	query     *repositories.Query
	clock     *testClock
	base      time.Time
	submitter *client.Client
	workerSet sync.Once
	// saved holds each terminal execution's context as the store returned it
	// right after the terminal write.
	saved map[uuid.UUID]string
}

// remember records the terminal context the prune must leave readable.
func (h *harness) remember(target seeded) {
	h.t.Helper()

	stored, err := h.store.GetExecution(h.t.Context(), target.sessionID,
		target.id())
	require.NoError(h.t, err)

	h.saved[target.id()] = stored.ContextJSON
}

func newHarness(t *testing.T) *harness {
	t.Helper()

	directory := t.TempDir()

	handle, err := db.Open(t.Context(), db.Config{Directory: directory})
	require.NoError(t, err)

	workflows, err := db.OpenWorkflowStorage(t.Context(),
		db.Config{Directory: directory})
	require.NoError(t, err)

	handle.Workflows = workflows

	t.Cleanup(func() { require.NoError(t, handle.Close()) })

	base := time.Date(2026, time.March, 1, 8, 0, 0, 0, time.UTC)
	clock := &testClock{now: base}

	store, err := session.NewStore(handle, session.Options{Clock: clock.Now})
	require.NoError(t, err)

	return &harness{
		t: t, handle: handle, workflows: workflows, store: store,
		query: repositories.Use(handle.GormDB), clock: clock, base: base,
		submitter: client.New(deterministicBackend{Backend: workflows}),
		saved:     make(map[uuid.UUID]string),
	}
}

func (h *harness) deps() ExecutionDeps {
	return NewExecutionDeps(h.handle)
}

// startWorker runs the workflow worker once, until the test ends.
func (h *harness) startWorker() {
	h.t.Helper()

	h.workerSet.Do(func() {
		ctx, cancel := context.WithCancel(context.Background())
		executor := worker.New(h.workflows, nil)
		require.NoError(h.t, executor.RegisterWorkflow(chainWorkflow))
		require.NoError(h.t, executor.RegisterWorkflow(waitingWorkflow))
		require.NoError(h.t, executor.Start(ctx))

		h.t.Cleanup(func() {
			cancel()
			assert.NoError(h.t, executor.WaitForCompletion())
		})
	})
}

// seeded is one execution the tests built through the store.
type seeded struct {
	sessionID uuid.UUID
	turnID    uuid.UUID
	execution *models.Execution
}

func (s seeded) id() uuid.UUID { return s.execution.ID }

func (s seeded) instanceID() string {
	return fmt.Sprintf("%s/%s", s.sessionID, s.execution.ID)
}

func (s seeded) initialInstance() *workflow.Instance {
	return &workflow.Instance{
		InstanceID: s.instanceID(),
		ExecutionID: uuid.NewSHA1(uuid.NameSpaceOID,
			[]byte(s.instanceID())).String(),
	}
}

func executionInput(
	turnID uuid.UUID,
	id uuid.UUID,
) session.CreateExecutionInput {
	return session.CreateExecutionInput{
		ID: id, RootTurnID: turnID, WorkflowVersion: testWorkflowName,
		Task: "inspect example files", WorkingDirectory: testWorkspace,
		Context: json.RawMessage(`{"messages":[{"text":"saved progress"}]}`),
	}
}

// newRoot creates a session, its turn, and a root execution, all at the
// clock's current time. The root carries the workflow execution ID the
// runtime records, so reads of it resolve through workflows.db.
func (h *harness) newRoot() seeded {
	h.t.Helper()

	opened, err := h.store.CreateOrResume(h.t.Context(), nil,
		session.OpenSessionOptions{RootAgent: "peen", ModelID: testModel})
	require.NoError(h.t, err)

	lease, err := h.store.AcquireTurn(h.t.Context(), opened.Session.ID,
		session.StartTurnInput{
			RequestID: uuid.New(), Workspace: testWorkspace,
			Messages: []session.MessageInput{{
				Role: models.MessageRoleUser, Content: "start work",
			}},
		})
	require.NoError(h.t, err)

	id := uuid.New()
	input := executionInput(lease.TurnID, id)
	input.WorkflowExecutionID = uuid.NewSHA1(uuid.NameSpaceOID,
		fmt.Appendf(nil, "%s/%s", opened.Session.ID, id)).String()

	execution, err := h.store.CreateExecution(h.t.Context(),
		opened.Session.ID, input)
	require.NoError(h.t, err)

	return seeded{
		sessionID: opened.Session.ID, turnID: lease.TurnID,
		execution: execution,
	}
}

// newChild creates a child execution under parent in the same session.
func (h *harness) newChild(parent seeded) seeded {
	h.t.Helper()

	run, err := h.store.CreateAgentRun(h.t.Context(), parent.sessionID,
		session.StartAgentRunInput{
			ID: uuid.New(), ParentTurnID: parent.turnID,
			RequestID: uuid.New(), Name: "retentionChild",
			Definition: models.AgentRunDefinitionAdHoc, Depth: 1,
			Workspace: testWorkspace, ModelReference: testModel,
			ModelID: testModel, Task: "child work",
			Instructions: "do the child work", AllowedToolsJSON: `[]`,
			SystemPrompt: "child system prompt",
		})
	require.NoError(h.t, err)

	id := uuid.New()
	input := executionInput(parent.turnID, id)
	input.ParentExecutionID = &parent.execution.ID
	input.AgentRunID = &run.ID
	input.WorkflowExecutionID = uuid.NewSHA1(uuid.NameSpaceOID,
		fmt.Appendf(nil, "%s/%s", parent.sessionID, id)).String()

	execution, err := h.store.CreateExecution(h.t.Context(),
		parent.sessionID, input)
	require.NoError(h.t, err)

	return seeded{
		sessionID: parent.sessionID, turnID: parent.turnID,
		execution: execution,
	}
}

// runSteps records count completed tool steps.
func (h *harness) runSteps(target seeded, count int) {
	h.t.Helper()
	h.runStepsFrom(target, 0, count)
}

// runStepsFrom records count completed tool steps numbered from first.
func (h *harness) runStepsFrom(target seeded, first, count int) {
	h.t.Helper()

	for index := first; index < first+count; index++ {
		claim, err := h.store.BeginExecutionActivity(h.t.Context(),
			target.sessionID, target.id(), uuid.New(),
			session.ScheduleActivityInput{
				StepID: fmt.Sprintf("step-%d", index), Name: "toolStep",
				Kind:         models.ActivityKindTool,
				ReplayPolicy: models.ActivityReplayPolicyRetry,
				Input:        json.RawMessage(`{"step":"input"}`),
			})
		require.NoError(h.t, err)

		_, err = h.store.CompleteExecutionActivity(h.t.Context(),
			target.sessionID, claim.Lease, session.CompleteActivityInput{
				Output:  json.RawMessage(`{"step":"output"}`),
				Context: json.RawMessage(`{"step":"context"}`),
			})
		require.NoError(h.t, err)
	}
}

// finish drives the execution to a terminal state through the final
// activity, with the clock at when. Its last write, the terminal event, is
// stamped when.
func (h *harness) finish(
	target seeded,
	state models.ExecutionState,
	when time.Time,
) {
	h.t.Helper()

	h.clock.set(when)

	claim, err := h.store.BeginExecutionActivity(h.t.Context(),
		target.sessionID, target.id(), uuid.New(),
		session.ScheduleActivityInput{
			StepID:       session.ExecutionFinishStepID,
			Name:         session.ExecutionFinishActivityName,
			Kind:         models.ActivityKindPreparation,
			ReplayPolicy: models.ActivityReplayPolicyRetry,
			Input:        json.RawMessage(`{"final":true}`),
		})
	require.NoError(h.t, err)

	finish := &session.FinishExecutionInput{
		State: state, WorkingDirectory: testWorkspace,
	}
	if state == models.ExecutionStateFailed {
		finish.FailureDetail = testFailureMessage
	}

	_, err = h.store.CompleteExecutionActivity(h.t.Context(),
		target.sessionID, claim.Lease, session.CompleteActivityInput{
			Output:  json.RawMessage(testFinalOutput),
			Context: json.RawMessage(testFinalContext), Finish: finish,
		})
	require.NoError(h.t, err)

	h.remember(target)
}

// finished builds an execution with steps completed steps that reached state
// at when. Only a child execution is ever cancelled, so that state returns a
// child of a root that keeps running.
func (h *harness) finished(
	state models.ExecutionState,
	steps int,
	when time.Time,
) seeded {
	h.t.Helper()

	root := h.newRoot()

	if state == models.ExecutionStateCancelled {
		child := h.newChild(root)
		h.runSteps(child, steps)
		h.cancel(child, when)

		return child
	}

	h.runSteps(root, steps)
	h.finish(root, state, when)

	return root
}

// cancel cancels a child execution through its agent run, with the clock at
// when.
func (h *harness) cancel(target seeded, when time.Time) {
	h.t.Helper()

	h.clock.set(when)

	run, requested, err := h.store.RequestAgentRunCancellation(h.t.Context(),
		target.sessionID, *target.execution.AgentRunID)
	require.NoError(h.t, err)
	require.True(h.t, requested)
	require.NotNil(h.t, run)

	stored, err := h.store.GetExecution(h.t.Context(), target.sessionID,
		target.id())
	require.NoError(h.t, err)
	require.Equal(h.t, models.ExecutionStateCancelled, stored.State)

	h.remember(target)
}

// setState forces a non-terminal state the store only reaches through
// worker traffic, without touching the last-write time.
func (h *harness) setState(target seeded, state models.ExecutionState) {
	h.t.Helper()

	repo := h.query.Execution

	_, err := repo.WithContext(h.t.Context()).Where(
		repo.ID.Eq(target.id()),
	).UpdateColumnSimple(repo.State.Value(string(state)))
	require.NoError(h.t, err)
}

// submitChain creates the execution's workflow instance and waits until it
// has continued as new links times and finished.
func (h *harness) submitChain(target seeded, links int) []*workflow.Instance {
	h.t.Helper()
	h.startWorker()

	_, err := h.submitter.CreateWorkflowInstance(h.t.Context(),
		client.WorkflowInstanceOptions{InstanceID: target.instanceID()},
		chainWorkflow, links)
	require.NoError(h.t, err)

	var chain *db.WorkflowChain

	require.Eventually(h.t, func() bool {
		current, err := db.FollowWorkflowChain(h.t.Context(), h.workflows,
			target.initialInstance())

		chain = current

		return err == nil && !current.Truncated &&
			current.State == core.WorkflowInstanceStateFinished
	}, testWaitTimeout, testPollInterval)
	require.Len(h.t, chain.Executions, links+1)

	return chain.Executions
}

// submitWaiting creates an instance that stays active until released.
func (h *harness) submitWaiting(target seeded) {
	h.t.Helper()
	h.startWorker()

	_, err := h.submitter.CreateWorkflowInstance(h.t.Context(),
		client.WorkflowInstanceOptions{InstanceID: target.instanceID()},
		waitingWorkflow)
	require.NoError(h.t, err)
}

// release signals a waiting instance and waits until it has finished.
func (h *harness) release(target seeded) {
	h.t.Helper()

	require.NoError(h.t, h.submitter.SignalWorkflow(h.t.Context(),
		target.instanceID(), testReleaseSignal, struct{}{}))

	require.Eventually(h.t, func() bool {
		state, err := h.workflows.GetWorkflowInstanceState(h.t.Context(),
			target.initialInstance())

		return err == nil && state == core.WorkflowInstanceStateFinished
	}, testWaitTimeout, testPollInterval)
}

// workflowState reads one execution's state from workflows.db.
func (h *harness) workflowState(
	instance *workflow.Instance,
) (core.WorkflowInstanceState, error) {
	return h.workflows.GetWorkflowInstanceState(h.t.Context(), instance)
}

// rowCounts returns how many activity and event rows the execution holds.
func (h *harness) rowCounts(target seeded) (int64, int64) {
	h.t.Helper()

	activityRepo := h.query.ExecutionActivity

	activities, err := activityRepo.WithContext(h.t.Context()).Where(
		activityRepo.ExecutionID.Eq(target.id()),
	).Count()
	require.NoError(h.t, err)

	eventRepo := h.query.ExecutionEvent

	events, err := eventRepo.WithContext(h.t.Context()).Where(
		eventRepo.ExecutionID.Eq(target.id()),
	).Count()
	require.NoError(h.t, err)

	return activities, events
}

// assertReadable checks that every read path of an execution works and
// that its saved summary is intact, whatever rows are left.
func (h *harness) assertReadable(
	target seeded,
	state models.ExecutionState,
) {
	h.t.Helper()

	got, err := h.store.GetExecution(h.t.Context(), target.sessionID,
		target.id())
	require.NoError(h.t, err)
	assert.Equal(h.t, state, got.State)
	assert.JSONEq(h.t, h.saved[target.id()], got.ContextJSON,
		"the saved context survives the pruning")

	page, err := h.store.SearchExecutions(h.t.Context(), target.sessionID,
		session.SearchExecutionsOptions{State: state})
	require.NoError(h.t, err)

	found := false

	for _, item := range page.Items {
		found = found || item.ID == target.id()
	}

	assert.True(h.t, found, "search lists the execution")

	activities, err := h.store.ListExecutionActivities(h.t.Context(),
		target.sessionID, target.id(), session.ListEventsOptions{})
	require.NoError(h.t, err)
	assert.NotNil(h.t, activities)

	events, err := h.store.ListExecutionEvents(h.t.Context(),
		target.sessionID, target.id(), session.ListEventsOptions{})
	require.NoError(h.t, err)
	assert.NotNil(h.t, events)
}
