package agent

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/elelem/elelemtest"
	"github.com/psyb0t/peen/internal/pkg/harness"
	"github.com/psyb0t/peen/internal/pkg/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const wakeBudgetUnhandledType = "app.unhandled"

// A wake that never ran a turn gives its slot back.
func TestWakeLimiterRefundReturnsTheSlot(t *testing.T) {
	t.Parallel()

	limiter := newWakeLimiter(1)
	sessionID := uuid.New()
	now := time.Now()

	require.True(t, limiter.allow(sessionID, now))
	require.False(t, limiter.allow(sessionID, now))

	limiter.refund(sessionID, now)

	assert.True(t, limiter.allow(sessionID, now), "the refunded slot is free")
	assert.False(t, limiter.allow(sessionID, now))
}

func TestWakeLimiterRefundKeepsOtherWakes(t *testing.T) {
	t.Parallel()

	limiter := newWakeLimiter(2)
	sessionID := uuid.New()
	first := time.Now()
	second := first.Add(time.Second)

	require.True(t, limiter.allow(sessionID, first))
	require.True(t, limiter.allow(sessionID, second))

	limiter.refund(sessionID, second)

	assert.True(t, limiter.allow(sessionID, second))
	assert.False(t, limiter.allow(sessionID, second))

	// Refunding a wake that is not recorded changes nothing.
	limiter.refund(uuid.New(), first)
	assert.False(t, limiter.allow(sessionID, second))
}

// A session that woke once and never again must not stay in the limiter for
// the life of the process.
func TestWakeLimiterForgetsSessionsWhoseWindowPassed(t *testing.T) {
	t.Parallel()

	limiter := newWakeLimiter(5)
	idle := uuid.New()
	active := uuid.New()
	now := time.Now()

	require.True(t, limiter.allow(idle, now))

	later := now.Add(2 * wakeWindow)
	require.True(t, limiter.allow(active, later))

	limiter.mutex.Lock()
	defer limiter.mutex.Unlock()

	assert.NotContains(t, limiter.seen, idle)
	assert.Contains(t, limiter.seen, active)
}

func TestWakeLimiterRefundDropsAnEmptySession(t *testing.T) {
	t.Parallel()

	limiter := newWakeLimiter(5)
	sessionID := uuid.New()
	now := time.Now()

	require.True(t, limiter.allow(sessionID, now))
	limiter.refund(sessionID, now)

	limiter.mutex.Lock()
	defer limiter.mutex.Unlock()

	assert.NotContains(t, limiter.seen, sessionID)
}

func TestRunWakeHandlerRefundsOnlyAWakeThatRanNoTurn(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name       string
		runnerErr  error
		wantRefund int
	}{
		{name: "turn ran", runnerErr: nil},
		{
			name:       "session busy",
			runnerErr:  ctxerrors.Wrap(session.ErrSessionBusy, "run"),
			wantRefund: 1,
		},
		{
			name:       "conflict",
			runnerErr:  ctxerrors.Wrap(commerr.ErrConflict, "run"),
			wantRefund: 1,
		},
		{
			name:      "turn failed",
			runnerErr: ctxerrors.Wrap(commerr.ErrFetchFailed, "run"),
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			refunds := 0
			runner := func(
				context.Context, uuid.UUID, MessageRequest,
			) error {
				return tc.runnerErr
			}

			runWakeHandler(
				context.Background(),
				runner,
				wakeTestNotice(uuid.New()),
				harness.EventHandler{
					Type:         wakeTestHandlerType,
					Instructions: wakeTestInstruction,
				},
				func() { refunds++ },
			)

			assert.Equal(t, tc.wantRefund, refunds)
		})
	}
}

// A second notice that loses the claim to a first one still in its decision
// must be looked at again once that claim ends.
func TestConsiderWakeDefersARecheckWhenTheClaimIsHeld(t *testing.T) {
	t.Parallel()

	fixture := newRuntimeFixture(t, elelemtest.NewScriptedDriver(
		elelemtest.Text("session open"),
	))
	writeWakeHandler(t, fixture.configDirectory, wakeTestHandlerDocument)

	sessionID := openWakeSession(t, fixture)

	require.True(t, fixture.runtime.wakes.claim(sessionID))

	started := fixture.runtime.considerWake(
		context.Background(), wakeTestNotice(sessionID),
	)
	assert.False(t, started)

	assert.True(
		t,
		fixture.runtime.wakes.release(sessionID),
		"the lost wake must ask for a re-check when the claim ends",
	)
}

// When the notice that held the claim starts no turn, the re-check a lost
// wake asked for runs, and the lost notice starts its turn.
func TestConsiderWakeRunsTheDeferredRecheckWhenNoTurnStarted(t *testing.T) {
	t.Parallel()

	fixture := newRuntimeFixture(t, elelemtest.NewScriptedDriver(
		elelemtest.Text("session open"),
		elelemtest.Text(wakeTestReply),
	))
	writeWakeHandler(t, fixture.configDirectory, wakeTestHandlerDocument)

	sessionID := openWakeSession(t, fixture)
	ctx := context.Background()

	unhandled := wakeTestNotice(sessionID)
	unhandled.Type = wakeBudgetUnhandledType

	first, err := fixture.runtime.persistAndPublishNotice(ctx, unhandled)
	require.NoError(t, err)

	_, err = fixture.runtime.persistAndPublishNotice(
		ctx, wakeTestNotice(sessionID),
	)
	require.NoError(t, err)

	// A second wake decision lost the claim to the first notice.
	fixture.runtime.wakes.mutex.Lock()
	fixture.runtime.wakes.recheck[sessionID] = true
	fixture.runtime.wakes.mutex.Unlock()

	assert.False(t, fixture.runtime.considerWake(ctx, first))

	require.Eventually(t, func() bool {
		messages, listErr := fixture.store.ListMessages(
			ctx,
			sessionID,
			session.ListMessagesOptions{Order: session.PageOrderAscending},
		)

		return listErr == nil && containsContent(messages, wakeTestReply)
	}, wakeTestTimeout, wakeTestPoll, "the lost notice's turn ran")
}
