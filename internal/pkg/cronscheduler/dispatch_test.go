package cronscheduler

import (
	"bytes"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/psyb0t/peen/internal/pkg/cronstore"
	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type lockedBuffer struct {
	mutex  sync.Mutex
	buffer bytes.Buffer
}

func (b *lockedBuffer) Write(data []byte) (int, error) {
	b.mutex.Lock()
	defer b.mutex.Unlock()

	return b.buffer.Write(data)
}

func (b *lockedBuffer) String() string {
	b.mutex.Lock()
	defer b.mutex.Unlock()

	return b.buffer.String()
}

// captureLogs replaces the default logger for the test, so a test that calls
// it must not run in parallel.
func captureLogs(t *testing.T) *lockedBuffer {
	t.Helper()

	captured := &lockedBuffer{}
	original := slog.Default()

	slog.SetDefault(slog.New(slog.NewJSONHandler(captured,
		&slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(original) })

	return captured
}

type fixturePanic struct{ detail string }

func TestSchedulerLogsAPanicTypeAndStackWithoutItsValue(t *testing.T) {
	logs := captureLogs(t)
	f := newSchedulerFixture(t)
	f.panicValue = fixturePanic{detail: "private prompt text"}
	s, err := New(t.Context(), f.options(f.job()))
	require.NoError(t, err)
	t.Cleanup(s.Close)

	f.clock.advance(time.Second)
	require.NoError(t, s.step(t.Context()))
	waitIdle(t, s)

	row, err := f.store.LastRun(t.Context(), f.job().Name)
	require.NoError(t, err)
	assert.Equal(t, models.CronRunStateFailed, row.State)
	assert.Equal(t, cronstore.ErrorRunFailed, row.Error)
	assert.Contains(t, logs.String(), "scheduled run panicked")
	assert.Contains(t, logs.String(), "fixturePanic")
	assert.Contains(t, logs.String(), "goroutine")
	assert.NotContains(t, logs.String(), "private prompt text")
}

func TestSchedulerDoesNotLogASkipForAnOccurrenceAlreadyRecorded(t *testing.T) {
	logs := captureLogs(t)
	f := newSchedulerFixture(t)
	s, err := New(t.Context(), f.options(f.job()))
	require.NoError(t, err)
	t.Cleanup(s.Close)

	name := f.job().Name
	scheduled := f.clock.Now()
	now := scheduled.Add(time.Second)
	existing := models.CronRun{
		ID: uuid.New(), JobName: name, ScheduledAt: scheduled,
		StartedAt: &scheduled, State: models.CronRunStateRunning,
	}
	claimed, err := f.store.ClaimRun(t.Context(), &existing)
	require.NoError(t, err)
	require.True(t, claimed)

	require.NoError(t, s.recordSkipped(t.Context(), name, scheduled, now,
		cronstore.ErrorPreviousRunning))
	assert.NotContains(t, logs.String(), "scheduled occurrence skipped")

	next := scheduled.Add(time.Minute)
	require.NoError(t, s.recordSkipped(t.Context(), name, next, now,
		cronstore.ErrorPreviousRunning))
	assert.Contains(t, logs.String(), "scheduled occurrence skipped")
}
