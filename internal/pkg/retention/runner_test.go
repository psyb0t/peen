package retention

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/peen/internal/pkg/metrics"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	runnerTestInterval  = time.Hour
	runnerTestRetention = 48 * time.Hour
	runnerTestWait      = 5 * time.Second
)

var errRunnerTestStep = errors.New("step broke")

// fakeTimer fires when the test says so.
type fakeTimer struct {
	channel  chan time.Time
	duration time.Duration
	stopped  bool
}

func (t *fakeTimer) C() <-chan time.Time { return t.channel }

func (t *fakeTimer) Stop() bool {
	t.stopped = true

	return true
}

// fakeClock is a clock whose timers only fire on demand. Every Now call moves
// it forward by step, which lets a test make a step run out of budget.
type fakeClock struct {
	mutex  sync.Mutex
	now    time.Time
	step   time.Duration
	timers []*fakeTimer
	made   chan *fakeTimer
}

func newFakeClock() *fakeClock {
	return &fakeClock{
		now:  time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC),
		made: make(chan *fakeTimer, 64),
	}
}

func (c *fakeClock) Now() time.Time {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	current := c.now
	c.now = c.now.Add(c.step)

	return current
}

//nolint:ireturn // Satisfies Clock.
func (c *fakeClock) NewTimer(duration time.Duration) Timer {
	timer := &fakeTimer{channel: make(chan time.Time, 1), duration: duration}

	c.mutex.Lock()
	c.timers = append(c.timers, timer)
	c.mutex.Unlock()

	c.made <- timer

	return timer
}

// nextTimer waits for the runner to arm its next timer.
func (c *fakeClock) nextTimer(t *testing.T) *fakeTimer {
	t.Helper()

	select {
	case timer := <-c.made:
		return timer
	case <-time.After(runnerTestWait):
		require.FailNow(t, "the runner armed no timer")
	}

	return nil
}

func (c *fakeClock) fire(timer *fakeTimer) {
	timer.channel <- c.Now()
}

// callLog records which operations ran, in order.
type callLog struct {
	mutex sync.Mutex
	calls []string
}

func (l *callLog) add(name string) {
	l.mutex.Lock()
	defer l.mutex.Unlock()

	l.calls = append(l.calls, name)
}

func (l *callLog) snapshot() []string {
	l.mutex.Lock()
	defer l.mutex.Unlock()

	return append([]string(nil), l.calls...)
}

func (l *callLog) count(name string) int {
	count := 0

	for _, call := range l.snapshot() {
		if call == name {
			count++
		}
	}

	return count
}

// syncBuffer is a log destination the runner goroutine may write while a test
// reads.
type syncBuffer struct {
	mutex  sync.Mutex
	buffer bytes.Buffer
}

func (b *syncBuffer) Write(data []byte) (int, error) {
	b.mutex.Lock()
	defer b.mutex.Unlock()

	return b.buffer.Write(data)
}

func (b *syncBuffer) records(t *testing.T) []map[string]any {
	t.Helper()

	b.mutex.Lock()
	defer b.mutex.Unlock()

	var records []map[string]any

	for line := range strings.SplitSeq(b.buffer.String(), "\n") {
		if line == "" {
			continue
		}

		record := map[string]any{}
		require.NoError(t, json.Unmarshal([]byte(line), &record))

		records = append(records, record)
	}

	return records
}

func (b *syncBuffer) withMessage(
	t *testing.T,
	message string,
) []map[string]any {
	t.Helper()

	var found []map[string]any

	for _, record := range b.records(t) {
		if record["msg"] == message {
			found = append(found, record)
		}
	}

	return found
}

// recordingOperations returns operations that finish at once and note each
// call. The recompaction reports a finished pass.
func recordingOperations(log *callLog) Operations {
	return Operations{
		PruneTurnDeltas: func(context.Context, int) (int, error) {
			log.add(StepPruneTurnDeltas)

			return 0, nil
		},
		PruneExecutions: func(
			context.Context,
			time.Time,
			int,
		) (ExecutionPruneResult, error) {
			log.add(StepPruneExecutions)

			return ExecutionPruneResult{}, nil
		},
		Recompact: func(context.Context, int) (RecompactResult, error) {
			log.add(StepRecompact)

			return RecompactResult{}, nil
		},
		SweepBlobs: func(context.Context, int) (SweepResult, error) {
			log.add(StepSweepBlobs)

			return SweepResult{}, nil
		},
		Vacuum: []VacuumTarget{
			{
				Name: "sessions",
				Run: func(context.Context, int) (int, error) {
					log.add(StepVacuum + ".sessions")

					return 0, nil
				},
			},
			{
				Name: "workflows",
				Run: func(context.Context, int) (int, error) {
					log.add(StepVacuum + ".workflows")

					return 0, nil
				},
			},
		},
	}
}

type runnerFixture struct {
	runner  *Runner
	clock   *fakeClock
	logs    *syncBuffer
	metrics *metrics.Metrics
}

func newRunnerFixture(
	t *testing.T,
	operations Operations,
	mutate func(*RunnerOptions),
) *runnerFixture {
	t.Helper()

	fixture := &runnerFixture{
		clock:   newFakeClock(),
		logs:    &syncBuffer{},
		metrics: metrics.New(),
	}

	options := RunnerOptions{
		Operations: operations,
		Retention:  runnerTestRetention,
		Interval:   runnerTestInterval,
		Logger:     slog.New(slog.NewJSONHandler(fixture.logs, nil)),
		Metrics:    fixture.metrics,
		Clock:      fixture.clock,
	}
	if mutate != nil {
		mutate(&options)
	}

	runner, err := NewRunner(options)
	require.NoError(t, err)

	fixture.runner = runner

	t.Cleanup(runner.Stop)

	return fixture
}

func TestPassRunsEveryStepInOrder(t *testing.T) {
	t.Parallel()

	log := &callLog{}
	fixture := newRunnerFixture(t, recordingOperations(log), nil)

	summary := fixture.runner.Pass(t.Context())

	assert.Equal(t, []string{
		StepPruneTurnDeltas,
		StepPruneExecutions,
		StepRecompact,
		StepSweepBlobs,
		StepVacuum + ".sessions",
		StepVacuum + ".workflows",
	}, dedupeConsecutive(log.snapshot()))
	assert.Empty(t, summary.FailedSteps)
	assert.False(t, summary.SweepSkipped)
}

// dedupeConsecutive folds the repeated empty calls a step may make before it
// ends, so a test reads the order of the steps and not their call counts.
func dedupeConsecutive(calls []string) []string {
	folded := make([]string, 0, len(calls))

	for _, call := range calls {
		if len(folded) > 0 && folded[len(folded)-1] == call {
			continue
		}

		folded = append(folded, call)
	}

	return folded
}

func TestPassLogsOneSummaryRecordWithCounts(t *testing.T) {
	t.Parallel()

	operations := recordingOperations(&callLog{})
	calls := 0
	operations.PruneTurnDeltas = func(context.Context, int) (int, error) {
		calls++
		if calls == 1 {
			return 7, nil
		}

		return 0, nil
	}
	operations.PruneExecutions = func(
		context.Context,
		time.Time,
		int,
	) (ExecutionPruneResult, error) {
		return ExecutionPruneResult{
			Pruned:                    2,
			WorkflowExecutionsRemoved: 3,
			ActivitiesDeleted:         11,
			EventsDeleted:             13,
		}, nil
	}
	operations.Vacuum = []VacuumTarget{{
		Name: "sessions",
		Run: func(context.Context, int) (int, error) {
			return 5, nil
		},
	}}

	fixture := newRunnerFixture(t, operations, nil)
	summary := fixture.runner.Pass(t.Context())

	assert.Equal(t, 7, summary.TurnDeltas)
	assert.Equal(t, 2, summary.Executions)
	assert.Equal(t, 3, summary.WorkflowExecutions)
	assert.EqualValues(t, 11, summary.Activities)
	assert.EqualValues(t, 13, summary.Events)
	assert.Equal(t, 5, summary.VacuumPages)

	records := fixture.logs.withMessage(t, "retention pass")
	require.Len(t, records, 1)
	assert.Equal(t, "INFO", records[0]["level"])
	assert.EqualValues(t, 7, records[0]["turn_deltas"])
	assert.EqualValues(t, 2, records[0]["executions"])
	assert.EqualValues(t, 3, records[0]["workflow_executions"])
	assert.EqualValues(t, 11, records[0]["activities"])
	assert.EqualValues(t, 13, records[0]["events"])
	assert.EqualValues(t, 5, records[0]["vacuum_pages"])
	assert.Contains(t, records[0], "duration_ms")
}

func TestZeroRetentionSkipsExecutionPruning(t *testing.T) {
	t.Parallel()

	log := &callLog{}
	fixture := newRunnerFixture(t, recordingOperations(log),
		func(options *RunnerOptions) { options.Retention = 0 })

	fixture.runner.Pass(t.Context())

	assert.Zero(t, log.count(StepPruneExecutions))
	assert.Positive(t, log.count(StepPruneTurnDeltas))
	assert.Positive(t, log.count(StepRecompact))
}

func TestExecutionPruningUsesTheRetentionCutoffAndLoopsWhileFull(t *testing.T) {
	t.Parallel()

	var (
		cutoffs []time.Time
		limits  []int
	)

	results := []int{executionPruneLimit, executionPruneLimit, 3}
	operations := recordingOperations(&callLog{})
	operations.PruneExecutions = func(
		_ context.Context,
		before time.Time,
		limit int,
	) (ExecutionPruneResult, error) {
		cutoffs = append(cutoffs, before)
		limits = append(limits, limit)

		pruned := results[0]
		results = results[1:]

		return ExecutionPruneResult{Pruned: pruned}, nil
	}

	fixture := newRunnerFixture(t, operations, nil)
	summary := fixture.runner.Pass(t.Context())

	require.Len(t, cutoffs, 3)

	for _, cutoff := range cutoffs {
		assert.Equal(t,
			fixture.clock.now.Add(-runnerTestRetention), cutoff)
	}

	for _, limit := range limits {
		assert.Equal(t, executionPruneLimit, limit)
	}

	assert.Equal(t, 2*executionPruneLimit+3, summary.Executions)
}

func TestAFailingStepIsLoggedAndTheNextStepsStillRun(t *testing.T) {
	t.Parallel()

	log := &callLog{}
	operations := recordingOperations(log)
	operations.PruneTurnDeltas = func(context.Context, int) (int, error) {
		log.add(StepPruneTurnDeltas)

		return 0, errRunnerTestStep
	}
	operations.Recompact = func(context.Context, int) (RecompactResult, error) {
		log.add(StepRecompact)

		return RecompactResult{}, errRunnerTestStep
	}

	fixture := newRunnerFixture(t, operations, nil)
	summary := fixture.runner.Pass(t.Context())

	assert.Equal(t,
		[]string{StepPruneTurnDeltas, StepRecompact}, summary.FailedSteps)
	assert.Equal(t, 1, log.count(StepPruneTurnDeltas))
	assert.Equal(t, 1, log.count(StepPruneExecutions))
	assert.Equal(t, 1, log.count(StepVacuum+".workflows"))
	assert.Zero(t, log.count(StepSweepBlobs),
		"the sweep must not run after recompaction failed to finish")

	records := fixture.logs.withMessage(t, "retention step failed")
	require.Len(t, records, 2)
	assert.Equal(t, "WARN", records[0]["level"])
	assert.Equal(t, StepPruneTurnDeltas, records[0]["step"])
	assert.Equal(t, StepRecompact, records[1]["step"])
	assert.Contains(t, records[0]["err"], errRunnerTestStep.Error())
	assert.Len(t, fixture.logs.withMessage(t, "retention pass"), 1)
}

func TestAFailingVacuumTargetDoesNotStopTheNextTarget(t *testing.T) {
	t.Parallel()

	log := &callLog{}
	operations := recordingOperations(log)
	operations.Vacuum[0].Run = func(context.Context, int) (int, error) {
		log.add(StepVacuum + ".sessions")

		return 0, errRunnerTestStep
	}

	fixture := newRunnerFixture(t, operations, nil)
	summary := fixture.runner.Pass(t.Context())

	assert.Equal(t, []string{StepVacuum}, summary.FailedSteps)
	assert.Equal(t, 1, log.count(StepVacuum+".workflows"))
}

func TestSweepWaitsForRecompactionToFinish(t *testing.T) {
	t.Parallel()

	log := &callLog{}
	operations := recordingOperations(log)
	pending := 2
	operations.Recompact = func(context.Context, int) (RecompactResult, error) {
		log.add(StepRecompact)

		if pending > 0 {
			pending--

			return RecompactResult{Examined: 200, Rewritten: 4, More: true}, nil
		}

		return RecompactResult{}, nil
	}

	// A step whose budget ends before recompaction finishes leaves the sweep
	// for a later pass.
	fixture := newRunnerFixture(t, operations,
		func(options *RunnerOptions) {
			options.StepBudget = 2 * time.Second
			clock, ok := options.Clock.(*fakeClock)
			require.True(t, ok)

			clock.step = time.Second
		})

	first := fixture.runner.Pass(t.Context())
	assert.Zero(t, log.count(StepSweepBlobs))
	assert.True(t, first.SweepSkipped)

	fixture.clock.step = 0

	second := fixture.runner.Pass(t.Context())
	assert.Equal(t, 1, log.count(StepSweepBlobs))
	assert.False(t, second.SweepSkipped)
}

func TestSweepNeedsAnExaminedNothingCallAfterTheLastColumn(t *testing.T) {
	t.Parallel()

	log := &callLog{}
	operations := recordingOperations(log)
	calls := 0
	operations.Recompact = func(context.Context, int) (RecompactResult, error) {
		calls++
		if calls == 1 {
			return RecompactResult{Examined: 17, Rewritten: 17}, nil
		}

		return RecompactResult{}, nil
	}

	fixture := newRunnerFixture(t, operations, nil)
	summary := fixture.runner.Pass(t.Context())

	assert.Equal(t, 2, calls,
		"a call that examined rows is followed by one that confirms the end")
	assert.Equal(t, 1, log.count(StepSweepBlobs))
	assert.Equal(t, 17, summary.RecompactedRows)
}

func TestSweepNotReadyIsRetriedLaterAndIsNotAFailure(t *testing.T) {
	t.Parallel()

	log := &callLog{}
	operations := recordingOperations(log)
	ready := false
	operations.SweepBlobs = func(context.Context, int) (SweepResult, error) {
		log.add(StepSweepBlobs)

		if !ready {
			return SweepResult{}, errors.Join(
				ErrSweepNotReady, commerr.ErrInvalidState)
		}

		return SweepResult{Deleted: 9}, nil
	}

	fixture := newRunnerFixture(t, operations, nil)

	first := fixture.runner.Pass(t.Context())
	assert.Empty(t, first.FailedSteps)
	assert.True(t, first.SweepSkipped)
	assert.Empty(t, fixture.logs.withMessage(t, "retention step failed"))

	ready = true

	second := fixture.runner.Pass(t.Context())
	assert.Equal(t, 9, second.BlobsDeleted)
	assert.False(t, second.SweepSkipped)
	assert.Equal(t, 2, log.count(StepSweepBlobs))
}

func TestSweepLoopsWhileItHasMoreWithinTheBudget(t *testing.T) {
	t.Parallel()

	operations := recordingOperations(&callLog{})
	calls := 0
	operations.SweepBlobs = func(context.Context, int) (SweepResult, error) {
		calls++

		return SweepResult{Deleted: 4, More: calls < 3}, nil
	}

	fixture := newRunnerFixture(t, operations, nil)
	summary := fixture.runner.Pass(t.Context())

	assert.Equal(t, 3, calls)
	assert.Equal(t, 12, summary.BlobsDeleted)
}

func TestAStepStopsWhenItsTimeBudgetEnds(t *testing.T) {
	t.Parallel()

	operations := recordingOperations(&callLog{})
	sweeps, recompacts, executions, deltas := 0, 0, 0, 0
	operations.SweepBlobs = func(context.Context, int) (SweepResult, error) {
		sweeps++

		return SweepResult{Deleted: 1, More: true}, nil
	}
	operations.Recompact = func(context.Context, int) (RecompactResult, error) {
		recompacts++

		if recompacts > 100 {
			return RecompactResult{}, nil
		}

		return RecompactResult{Examined: 1, More: true}, nil
	}
	operations.PruneExecutions = func(
		context.Context,
		time.Time,
		int,
	) (ExecutionPruneResult, error) {
		executions++

		return ExecutionPruneResult{Pruned: executionPruneLimit}, nil
	}
	operations.PruneTurnDeltas = func(context.Context, int) (int, error) {
		deltas++

		return 1, nil
	}

	fixture := newRunnerFixture(t, operations,
		func(options *RunnerOptions) {
			options.StepBudget = 10 * time.Second
			clock, ok := options.Clock.(*fakeClock)
			require.True(t, ok)

			clock.step = time.Second
		})

	// The recompaction never finishes inside its budget, so the sweep is
	// gated off. Only the other loops are measured here.
	fixture.runner.Pass(t.Context())

	assert.Zero(t, sweeps)
	assert.Positive(t, deltas)
	assert.Less(t, deltas, 20)
	assert.Positive(t, executions)
	assert.Less(t, executions, 20)
	assert.Positive(t, recompacts)
	assert.Less(t, recompacts, 20)
}

func TestVacuumLoopsWhileEachCallReleasesAFullBatch(t *testing.T) {
	t.Parallel()

	operations := recordingOperations(&callLog{})
	released := []int{vacuumPages, vacuumPages, 17}
	pages := []int{}
	operations.Vacuum = []VacuumTarget{{
		Name: "sessions",
		Run: func(_ context.Context, count int) (int, error) {
			pages = append(pages, count)

			next := released[0]
			released = released[1:]

			return next, nil
		},
	}}

	fixture := newRunnerFixture(t, operations, nil)
	summary := fixture.runner.Pass(t.Context())

	assert.Equal(t, []int{vacuumPages, vacuumPages, vacuumPages}, pages)
	assert.Equal(t, 2*vacuumPages+17, summary.VacuumPages)
}

func TestDeltaPruneAllowsSeveralEmptyCallsThenEnds(t *testing.T) {
	t.Parallel()

	log := &callLog{}
	fixture := newRunnerFixture(t, recordingOperations(log), nil)

	fixture.runner.Pass(t.Context())

	assert.Equal(t, deltaEmptyCallLimit, log.count(StepPruneTurnDeltas))
}

func TestACancelledContextIsACleanStop(t *testing.T) {
	t.Parallel()

	log := &callLog{}
	operations := recordingOperations(log)
	ctx, cancel := context.WithCancel(t.Context())

	operations.PruneExecutions = func(
		ctx context.Context,
		_ time.Time,
		_ int,
	) (ExecutionPruneResult, error) {
		log.add(StepPruneExecutions)
		cancel()

		return ExecutionPruneResult{Pruned: 1}, ctx.Err()
	}

	fixture := newRunnerFixture(t, operations, nil)
	summary := fixture.runner.Pass(ctx)

	assert.Empty(t, summary.FailedSteps)
	assert.Empty(t, fixture.logs.withMessage(t, "retention step failed"))
	assert.Zero(t, log.count(StepRecompact))
	assert.Equal(t, 1, summary.Executions)
}

func TestMetricsCountEachKindOfRemovedItem(t *testing.T) {
	t.Parallel()

	operations := recordingOperations(&callLog{})
	deltaCalls := 0
	operations.PruneTurnDeltas = func(context.Context, int) (int, error) {
		deltaCalls++
		if deltaCalls == 1 {
			return 6, nil
		}

		return 0, nil
	}
	operations.PruneExecutions = func(
		context.Context,
		time.Time,
		int,
	) (ExecutionPruneResult, error) {
		return ExecutionPruneResult{
			Pruned: 2, WorkflowExecutionsRemoved: 3,
			ActivitiesDeleted: 4, EventsDeleted: 5,
		}, nil
	}
	recompactCalls := 0
	operations.Recompact = func(context.Context, int) (RecompactResult, error) {
		recompactCalls++
		if recompactCalls == 1 {
			return RecompactResult{Examined: 8, Rewritten: 7}, nil
		}

		return RecompactResult{}, nil
	}
	operations.SweepBlobs = func(context.Context, int) (SweepResult, error) {
		return SweepResult{Deleted: 9}, nil
	}
	operations.Vacuum = []VacuumTarget{{
		Name: "sessions",
		Run: func(context.Context, int) (int, error) {
			return 10, nil
		},
	}}

	fixture := newRunnerFixture(t, operations, nil)
	fixture.runner.Pass(t.Context())

	counted := retentionCounters(t, fixture.metrics)

	assert.Equal(t, map[string]float64{
		metrics.RetentionKindTurnDelta:         6,
		metrics.RetentionKindExecution:         2,
		metrics.RetentionKindWorkflowExecution: 3,
		metrics.RetentionKindActivity:          4,
		metrics.RetentionKindEvent:             5,
		metrics.RetentionKindRecompactedRow:    7,
		metrics.RetentionKindContentBlob:       9,
		metrics.RetentionKindVacuumPage:        10,
	}, counted)
}

// The delta step prunes ended child runs after ended turns, counts each kind
// on its own, and a failing turn prune does not stop the run prune.
func TestTheDeltaStepPrunesAgentRunDeltasToo(t *testing.T) {
	t.Parallel()

	operations := recordingOperations(&callLog{})
	turnCalls := 0
	operations.PruneTurnDeltas = func(context.Context, int) (int, error) {
		turnCalls++

		return 0, errRunnerTestStep
	}

	runCalls := 0
	operations.PruneAgentRunDeltas = func(
		_ context.Context,
		limit int,
	) (int, error) {
		runCalls++

		assert.Equal(t, deltaPruneLimit, limit)

		if runCalls == 1 {
			return 4, nil
		}

		return 0, nil
	}

	fixture := newRunnerFixture(t, operations, nil)
	summary := fixture.runner.Pass(t.Context())

	assert.Equal(t, 4, summary.AgentRunDeltas)
	assert.Zero(t, summary.TurnDeltas)
	assert.Equal(t, 1, turnCalls)
	assert.Equal(t, 1+deltaEmptyCallLimit, runCalls)
	assert.Equal(t, []string{StepPruneTurnDeltas}, summary.FailedSteps)
	assert.Equal(t, map[string]float64{
		metrics.RetentionKindAgentRunDelta: 4,
	}, retentionCounters(t, fixture.metrics))
}

func TestNewRunnerRefusesBadOptions(t *testing.T) {
	t.Parallel()

	_, err := NewRunner(RunnerOptions{Interval: time.Hour, Retention: -1})
	require.ErrorIs(t, err, commerr.ErrInvalidArgument)

	_, err = NewRunner(RunnerOptions{Interval: 0})
	require.ErrorIs(t, err, commerr.ErrInvalidArgument)

	_, err = NewRunner(RunnerOptions{Interval: -time.Minute})
	require.ErrorIs(t, err, commerr.ErrInvalidArgument)
}

func TestFirstPassDelayIsTenMinutesOrOneShortInterval(t *testing.T) {
	t.Parallel()

	for interval, want := range map[time.Duration]time.Duration{
		time.Hour:             DefaultFirstPassDelay,
		DefaultFirstPassDelay: DefaultFirstPassDelay,
		2 * time.Second:       2 * time.Second,
	} {
		runner, err := NewRunner(RunnerOptions{Interval: interval})
		require.NoError(t, err)

		assert.Equal(t, want, runner.FirstPassDelay())
	}
}

func TestTheRunnerWaitsTheFirstDelayThenTheInterval(t *testing.T) {
	t.Parallel()

	log := &callLog{}
	fixture := newRunnerFixture(t, recordingOperations(log), nil)

	fixture.runner.Start(t.Context())

	first := fixture.clock.nextTimer(t)
	assert.Equal(t, DefaultFirstPassDelay, first.duration)
	assert.Zero(t, log.count(StepRecompact), "no pass before the first timer")

	fixture.clock.fire(first)

	second := fixture.clock.nextTimer(t)
	assert.Equal(t, runnerTestInterval, second.duration)
	assert.Equal(t, 1, log.count(StepRecompact))

	fixture.clock.fire(second)

	third := fixture.clock.nextTimer(t)
	assert.Equal(t, runnerTestInterval, third.duration)
	assert.Equal(t, 2, log.count(StepRecompact))

	fixture.runner.Stop()
}

func TestAShortIntervalShortensTheFirstPassDelay(t *testing.T) {
	t.Parallel()

	fixture := newRunnerFixture(t, recordingOperations(&callLog{}),
		func(options *RunnerOptions) { options.Interval = 3 * time.Second })

	fixture.runner.Start(t.Context())

	assert.Equal(t, 3*time.Second, fixture.clock.nextTimer(t).duration)
}

func TestStopEndsARunningPassPromptly(t *testing.T) {
	t.Parallel()

	log := &callLog{}
	entered := make(chan struct{})
	operations := recordingOperations(log)
	operations.PruneTurnDeltas = func(
		ctx context.Context,
		_ int,
	) (int, error) {
		log.add(StepPruneTurnDeltas)
		close(entered)
		<-ctx.Done()

		return 0, ctx.Err()
	}

	fixture := newRunnerFixture(t, operations, nil)
	fixture.runner.Start(t.Context())
	fixture.clock.fire(fixture.clock.nextTimer(t))

	select {
	case <-entered:
	case <-time.After(runnerTestWait):
		require.FailNow(t, "the pass never started")
	}

	stopped := make(chan struct{})

	go func() {
		fixture.runner.Stop()
		close(stopped)
	}()

	select {
	case <-stopped:
	case <-time.After(runnerTestWait):
		require.FailNow(t, "Stop did not return while a step was running")
	}

	assert.Zero(t, log.count(StepRecompact), "no later step after the stop")
	assert.Empty(t, fixture.logs.withMessage(t, "retention step failed"))
}

func TestNoPassRunsAfterStop(t *testing.T) {
	t.Parallel()

	log := &callLog{}
	fixture := newRunnerFixture(t, recordingOperations(log), nil)

	fixture.runner.Start(t.Context())

	timer := fixture.clock.nextTimer(t)
	fixture.runner.Stop()

	fixture.clock.fire(timer)

	// Start after Stop does nothing either.
	fixture.runner.Start(t.Context())
	fixture.runner.Stop()

	assert.Empty(t, log.snapshot())
	assert.Empty(t, fixture.clock.made)
}

func TestTheRunnerEndsWhenItsContextEnds(t *testing.T) {
	t.Parallel()

	fixture := newRunnerFixture(t, recordingOperations(&callLog{}), nil)
	ctx, cancel := context.WithCancel(t.Context())

	fixture.runner.Start(ctx)
	fixture.clock.nextTimer(t)
	cancel()

	stopped := make(chan struct{})

	go func() {
		fixture.runner.Stop()
		close(stopped)
	}()

	select {
	case <-stopped:
	case <-time.After(runnerTestWait):
		require.FailNow(t, "the runner outlived its context")
	}
}

func TestStopBeforeStartAndRepeatedStopAreSafe(t *testing.T) {
	t.Parallel()

	fixture := newRunnerFixture(t, recordingOperations(&callLog{}), nil)

	fixture.runner.Stop()
	fixture.runner.Stop()

	other := newRunnerFixture(t, recordingOperations(&callLog{}), nil)
	other.runner.Start(t.Context())
	other.clock.nextTimer(t)
	other.runner.Stop()
	other.runner.Stop()
}

func TestNilOperationsSkipTheirSteps(t *testing.T) {
	t.Parallel()

	fixture := newRunnerFixture(t, Operations{}, nil)
	summary := fixture.runner.Pass(t.Context())

	assert.Empty(t, summary.FailedSteps)
	assert.False(t, summary.SweepSkipped)
}

// retentionCounters reads peen_retention_removed_total by kind.
func retentionCounters(
	t *testing.T,
	registry *metrics.Metrics,
) map[string]float64 {
	t.Helper()

	families, err := registry.Registry().Gather()
	require.NoError(t, err)

	counted := map[string]float64{}

	for _, family := range families {
		if family.GetName() != "peen_retention_removed_total" {
			continue
		}

		for _, metric := range family.GetMetric() {
			value := metric.GetCounter().GetValue()

			for _, label := range metric.GetLabel() {
				if label.GetName() == "kind" {
					counted[label.GetValue()] = value
				}
			}
		}
	}

	return counted
}
