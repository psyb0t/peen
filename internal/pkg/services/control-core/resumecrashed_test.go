package controlcore

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/psyb0t/peen/internal/pkg/worker/protocol"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	resumeTestWait  = 10 * time.Second
	resumeTestQuiet = 100 * time.Millisecond
)

var (
	errResumeTestList   = ctxerrors.New("list failed")
	errResumeTestEnsure = ctxerrors.New("launch failed")
)

type fakeUnfinishedLister struct {
	sessions []*models.Session
	err      error
}

func (f fakeUnfinishedLister) ListSessionsWithUnfinishedExecutions(
	context.Context,
) ([]*models.Session, error) {
	return f.sessions, f.err
}

type ensureCall struct {
	sessionID  uuid.UUID
	workspace  string
	agentSpace string
}

type fakeEnsurer struct {
	calls  []ensureCall
	failOn uuid.UUID
}

func (f *fakeEnsurer) EnsureSessionWorker(
	_ context.Context,
	sessionID uuid.UUID,
	workspace string,
	agentSpaceName string,
) (*protocol.Worker, error) {
	f.calls = append(f.calls, ensureCall{
		sessionID: sessionID, workspace: workspace, agentSpace: agentSpaceName,
	})

	if sessionID == f.failOn {
		return nil, errResumeTestEnsure
	}

	return nil, nil //nolint:nilnil // The fake has no worker to return.
}

func TestResumeCrashedSessionsEnsuresEachWorkerAndSurvivesFailures(
	t *testing.T,
) {
	first := &models.Session{
		ID: uuid.New(), Workspace: "/work/a", AgentSpace: "control",
	}
	second := &models.Session{
		ID: uuid.New(), Workspace: "/work/b", AgentSpace: "docker:dev",
	}
	ensurer := &fakeEnsurer{failOn: first.ID}

	err := resumeCrashedSessions(t.Context(),
		fakeUnfinishedLister{sessions: []*models.Session{first, second}},
		ensurer)
	require.NoError(t, err)
	assert.Equal(t, []ensureCall{
		{sessionID: first.ID, workspace: "/work/a", agentSpace: "control"},
		{sessionID: second.ID, workspace: "/work/b", agentSpace: "docker:dev"},
	}, ensurer.calls)
}

func TestResumeCrashedSessionsReportsAListFailure(t *testing.T) {
	ensurer := &fakeEnsurer{}

	err := resumeCrashedSessions(t.Context(),
		fakeUnfinishedLister{err: errResumeTestList}, ensurer)
	require.ErrorIs(t, err, errResumeTestList)
	assert.Empty(t, ensurer.calls)
}

// blockingEnsurer holds a launch open until the test releases it.
type blockingEnsurer struct {
	entered chan struct{}
	release chan struct{}
}

func (b blockingEnsurer) EnsureSessionWorker(
	context.Context, uuid.UUID, string, string,
) (*protocol.Worker, error) {
	close(b.entered)
	<-b.release

	return nil, nil //nolint:nilnil // The fake has no worker to return.
}

// Shutdown waits for a launch crash resume already began, so no worker is
// started after the supervisor took its snapshot to stop.
func TestStartCrashResumeReportsWhenItsLaunchesHaveEnded(t *testing.T) {
	session := &models.Session{ID: uuid.New(), Workspace: "/work/a"}
	ensurer := blockingEnsurer{
		entered: make(chan struct{}), release: make(chan struct{}),
	}

	done := startCrashResume(t.Context(), true,
		fakeUnfinishedLister{sessions: []*models.Session{session}}, ensurer)

	select {
	case <-ensurer.entered:
	case <-time.After(resumeTestWait):
		t.Fatal("crash resume did not launch a worker")
	}

	select {
	case <-done:
		t.Fatal("crash resume reported done while a launch was running")
	case <-time.After(resumeTestQuiet):
	}

	close(ensurer.release)

	select {
	case <-done:
	case <-time.After(resumeTestWait):
		t.Fatal("crash resume never reported done")
	}
}

func TestStartCrashResumeIsDoneAtOnceWhenDisabled(t *testing.T) {
	done := startCrashResume(t.Context(), false,
		fakeUnfinishedLister{}, &fakeEnsurer{})

	select {
	case <-done:
	default:
		t.Fatal("a disabled crash resume must not hold shutdown")
	}
}

func TestAwaitCrashResumeWaitsForTheLaunchesButNotForever(t *testing.T) {
	finished := make(chan struct{})
	returned := make(chan struct{})

	go func() {
		defer close(returned)

		awaitCrashResume(t.Context(), finished, resumeTestWait)
	}()

	select {
	case <-returned:
		t.Fatal("shutdown did not wait for crash resume")
	case <-time.After(resumeTestQuiet):
	}

	close(finished)

	select {
	case <-returned:
	case <-time.After(resumeTestWait):
		t.Fatal("shutdown kept waiting after crash resume ended")
	}

	stuck := make(chan struct{})
	started := time.Now()

	awaitCrashResume(t.Context(), stuck, resumeTestQuiet)

	assert.Less(t, time.Since(started), resumeTestWait)
}
