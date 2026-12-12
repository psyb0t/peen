package peen

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/elelem/elelemtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	retentionTestInterval = 40 * time.Millisecond
	retentionTestWait     = 10 * time.Second
	retentionPassRecord   = "retention pass"
)

// retentionLogBuffer is a log destination the runner goroutine may write
// while a test reads.
type retentionLogBuffer struct {
	mutex  sync.Mutex
	buffer bytes.Buffer
}

func (b *retentionLogBuffer) Write(data []byte) (int, error) {
	b.mutex.Lock()
	defer b.mutex.Unlock()

	return b.buffer.Write(data)
}

func (b *retentionLogBuffer) passes() int {
	b.mutex.Lock()
	defer b.mutex.Unlock()

	return strings.Count(b.buffer.String(), retentionPassRecord)
}

func newRetentionRuntime(
	t *testing.T,
	mutate func(*Options),
) *Runtime {
	t.Helper()

	options := workflowEmbeddingOptions(t, elelemtest.NewScriptedDriver())
	if mutate != nil {
		mutate(&options)
	}

	runtime, err := New(options)
	require.NoError(t, err)

	t.Cleanup(func() {
		require.NoError(t, runtime.Close(context.Background()))
	})

	return runtime
}

func TestAFileStoreRuntimeStartsTheRetentionRunnerByDefault(t *testing.T) {
	t.Parallel()

	runtime := newRetentionRuntime(t, nil)

	require.NotNil(t, runtime.retention)
	assert.Equal(t, 10*time.Minute, runtime.retention.FirstPassDelay())
}

func TestDisableRetentionStartsNoRunner(t *testing.T) {
	t.Parallel()

	runtime := newRetentionRuntime(t,
		func(options *Options) { options.DisableRetention = true })

	assert.Nil(t, runtime.retention)
}

func TestAnInMemoryStoreStartsNoRunner(t *testing.T) {
	t.Parallel()

	runtime := newRetentionRuntime(t,
		func(options *Options) { options.InMemoryStore = true })

	assert.Nil(t, runtime.retention)
}

func TestARetentionIntervalOptionChangesTheRunnerSchedule(t *testing.T) {
	t.Parallel()

	logs := &retentionLogBuffer{}
	runtime := newRetentionRuntime(t, func(options *Options) {
		options.RetentionInterval = retentionTestInterval
		options.Logger = slog.New(slog.NewJSONHandler(logs, nil))
	})

	require.NotNil(t, runtime.retention)
	assert.Equal(t, retentionTestInterval, runtime.retention.FirstPassDelay())

	assert.Eventually(t, func() bool { return logs.passes() >= 2 },
		retentionTestWait, retentionTestInterval,
		"the runner never completed a pass over the file store")
}

func TestClosingTheRuntimeStopsTheRunner(t *testing.T) {
	t.Parallel()

	logs := &retentionLogBuffer{}
	options := workflowEmbeddingOptions(t, elelemtest.NewScriptedDriver())
	options.RetentionInterval = retentionTestInterval
	options.Logger = slog.New(slog.NewJSONHandler(logs, nil))

	runtime, err := New(options)
	require.NoError(t, err)

	require.Eventually(t, func() bool { return logs.passes() >= 1 },
		retentionTestWait, retentionTestInterval)

	require.NoError(t, runtime.Close(context.Background()))

	stopped := logs.passes()

	time.Sleep(5 * retentionTestInterval)

	assert.Equal(t, stopped, logs.passes(),
		"a pass ran after the runtime closed")
	require.NoError(t, runtime.Close(context.Background()))
}

func TestRetentionSettingsMapOptionsToTheRunner(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name          string
		retention     time.Duration
		interval      time.Duration
		wantRetention time.Duration
		wantInterval  time.Duration
	}{
		{
			name:          "defaults",
			wantRetention: 720 * time.Hour,
			wantInterval:  time.Hour,
		},
		{
			name:          "explicit",
			retention:     48 * time.Hour,
			interval:      5 * time.Minute,
			wantRetention: 48 * time.Hour,
			wantInterval:  5 * time.Minute,
		},
		{
			name:         "negative keeps every execution",
			retention:    -time.Hour,
			wantInterval: time.Hour,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			gotRetention, gotInterval := retentionSettings(Options{
				ExecutionRetention: tc.retention,
				RetentionInterval:  tc.interval,
			})

			assert.Equal(t, tc.wantRetention, gotRetention)
			assert.Equal(t, tc.wantInterval, gotInterval)
		})
	}
}

func TestANegativeRetentionIntervalIsRefused(t *testing.T) {
	t.Parallel()

	options := workflowEmbeddingOptions(t, elelemtest.NewScriptedDriver())
	options.RetentionInterval = -time.Second

	_, err := New(options)

	require.ErrorIs(t, err, commerr.ErrValidationFailed)
}
