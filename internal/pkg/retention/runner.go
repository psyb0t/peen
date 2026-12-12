package retention

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/peen/internal/pkg/metrics"
	"github.com/psyb0t/peen/internal/pkg/runtimecontext"
)

const (
	// DefaultInterval is the time between two passes when the caller sets
	// none.
	DefaultInterval = time.Hour

	// DefaultFirstPassDelay is how long after Start the first pass runs. A
	// shorter interval shortens it, so the first pass never waits longer than
	// the passes after it.
	DefaultFirstPassDelay = 10 * time.Minute

	// DefaultStepBudget bounds how long one step keeps calling its bounded
	// piece within a pass.
	DefaultStepBudget = 30 * time.Second

	deltaPruneLimit     = 10000
	deltaEmptyCallLimit = 20
	executionPruneLimit = 50
	recompactLimit      = 200
	sweepLimit          = 2000
	vacuumPages         = 2000
)

// The steps of a pass, in the order they run. They name a step in the
// "retention step failed" log record.
const (
	StepPruneTurnDeltas = "pruneTurnDeltas"
	StepPruneExecutions = "pruneExecutions"
	StepRecompact       = "recompact"
	StepSweepBlobs      = "sweepBlobs"
	StepVacuum          = "vacuum"
)

// Clock is the time source a Runner uses, so a test can drive its timer.
type Clock interface {
	Now() time.Time
	NewTimer(duration time.Duration) Timer
}

// Timer is the part of time.Timer the Runner waits on.
type Timer interface {
	C() <-chan time.Time
	Stop() bool
}

type systemClock struct{}

func (systemClock) Now() time.Time { return time.Now() }

//nolint:ireturn // Satisfies Clock, whose timers a test replaces.
func (systemClock) NewTimer(duration time.Duration) Timer {
	return &systemTimer{timer: time.NewTimer(duration)}
}

type systemTimer struct{ timer *time.Timer }

func (t *systemTimer) C() <-chan time.Time { return t.timer.C }

func (t *systemTimer) Stop() bool { return t.timer.Stop() }

// VacuumTarget is one database file a pass returns free pages from.
type VacuumTarget struct {
	// Name labels the file in logs.
	Name string
	// Run releases at most pages free pages and reports how many it did.
	Run func(ctx context.Context, pages int) (int, error)
}

// Operations are the bounded actions one pass runs. A nil field skips its
// step. NewOperations builds the production set.
type Operations struct {
	PruneTurnDeltas func(ctx context.Context, limit int) (int, error)
	// PruneAgentRunDeltas runs in the same step as PruneTurnDeltas.
	PruneAgentRunDeltas func(ctx context.Context, limit int) (int, error)
	PruneExecutions     func(
		ctx context.Context,
		before time.Time,
		limit int,
	) (ExecutionPruneResult, error)
	Recompact  func(ctx context.Context, limit int) (RecompactResult, error)
	SweepBlobs func(ctx context.Context, limit int) (SweepResult, error)
	Vacuum     []VacuumTarget
}

// RunnerOptions configures a Runner.
type RunnerOptions struct {
	Operations Operations
	// Retention is how old a terminal execution must be before its step data
	// is pruned. Zero keeps every execution, and negative is refused.
	Retention time.Duration
	// Interval is the time between passes. It must be positive.
	Interval time.Duration
	// Logger receives the runner's records. Nil uses the process logger.
	Logger *slog.Logger
	// Metrics counts what each pass removed. Nil counts nothing.
	Metrics *metrics.Metrics
	// Clock replaces the system clock in tests.
	Clock Clock
	// StepBudget replaces DefaultStepBudget in tests.
	StepBudget time.Duration
}

// PassSummary counts what one pass did.
type PassSummary struct {
	TurnDeltas         int
	AgentRunDeltas     int
	Executions         int
	WorkflowExecutions int
	Activities         int64
	Events             int64
	RecompactExamined  int
	RecompactedRows    int
	BlobsDeleted       int
	VacuumPages        int
	// SweepSkipped is true when the blob sweep did not run because
	// recompaction had not finished or the startup grace had not passed.
	SweepSkipped bool
	// FailedSteps names the steps that returned an error.
	FailedSteps []string
	Duration    time.Duration
}

// Runner runs retention passes on a timer in one goroutine. Start it once
// and Stop it before the databases it works on are closed.
type Runner struct {
	operations Operations
	retention  time.Duration
	interval   time.Duration
	logger     *slog.Logger
	metrics    *metrics.Metrics
	clock      Clock
	budget     time.Duration

	// recompactDone is set once a recompaction call examined nothing and had
	// nothing left, which is when the blob sweep may start. Only the runner
	// goroutine and Pass touch it, and Pass is not called concurrently.
	recompactDone bool

	mutex   sync.Mutex
	started bool
	cancel  context.CancelFunc
	done    chan struct{}
}

// NewRunner validates the options and builds a Runner that is not started.
func NewRunner(options RunnerOptions) (*Runner, error) {
	if options.Retention < 0 {
		return nil, ctxerrors.Wrap(commerr.ErrInvalidArgument,
			"retention must not be negative")
	}

	if options.Interval <= 0 {
		return nil, ctxerrors.Wrap(commerr.ErrInvalidArgument,
			"retention interval must be positive")
	}

	runner := &Runner{
		operations: options.Operations,
		retention:  options.Retention,
		interval:   options.Interval,
		logger:     options.Logger,
		metrics:    options.Metrics,
		clock:      options.Clock,
		budget:     options.StepBudget,
		done:       make(chan struct{}),
	}

	if runner.clock == nil {
		runner.clock = systemClock{}
	}

	if runner.budget <= 0 {
		runner.budget = DefaultStepBudget
	}

	return runner, nil
}

// FirstPassDelay is how long after Start the first pass runs.
func (r *Runner) FirstPassDelay() time.Duration {
	return min(DefaultFirstPassDelay, r.interval)
}

// Start launches the goroutine. A later call, or a call after Stop, does
// nothing. The goroutine ends when ctx ends or Stop is called.
func (r *Runner) Start(ctx context.Context) {
	r.mutex.Lock()
	defer r.mutex.Unlock()

	if r.started {
		return
	}

	r.started = true

	ctx, r.cancel = context.WithCancel(ctx)

	go r.run(ctx)
}

// Stop ends the goroutine and waits for it, so no pass is running when Stop
// returns and none starts later. It returns at once when the runner never
// started, and is safe to call more than once.
func (r *Runner) Stop() {
	r.mutex.Lock()

	if !r.started {
		// A runner stopped before it started must not start later.
		r.started = true
		close(r.done)
		r.mutex.Unlock()

		return
	}

	cancel := r.cancel
	r.mutex.Unlock()

	if cancel != nil {
		cancel()
	}

	<-r.done
}

func (r *Runner) run(ctx context.Context) {
	defer close(r.done)

	delay := r.FirstPassDelay()

	for {
		timer := r.clock.NewTimer(delay)

		select {
		case <-ctx.Done():
			timer.Stop()

			return
		case <-timer.C():
		}

		if ctx.Err() != nil {
			return
		}

		r.Pass(ctx)

		delay = r.interval
	}
}

// Pass runs every step once, in order, and logs one summary record. A step
// that fails is logged and the next step still runs. It returns early only
// when ctx ends. The Runner calls it on its timer, and a test or a caller
// that wants an immediate pass may call it directly while the Runner is not
// started.
func (r *Runner) Pass(ctx context.Context) PassSummary {
	ctx = runtimecontext.WithLogger(ctx, r.logger)
	started := r.clock.Now()
	summary := PassSummary{}

	steps := []struct {
		name string
		run  func(context.Context, *PassSummary) error
	}{
		{StepPruneTurnDeltas, r.pruneTurnDeltas},
		{StepPruneExecutions, r.pruneExecutions},
		{StepRecompact, r.recompact},
		{StepSweepBlobs, r.sweepBlobs},
		{StepVacuum, r.vacuum},
	}

	for _, step := range steps {
		if ctx.Err() != nil {
			break
		}

		err := step.run(ctx, &summary)
		if err == nil || isStop(ctx, err) {
			continue
		}

		summary.FailedSteps = append(summary.FailedSteps, step.name)

		runtimecontext.Logger(ctx).Warn("retention step failed",
			"reason", "retention_step_failed",
			"step", step.name, "err", err)
	}

	summary.Duration = r.clock.Now().Sub(started)
	r.logPass(ctx, summary)

	return summary
}

// isStop reports an error that only says the context ended.
func isStop(ctx context.Context, err error) bool {
	return errors.Is(err, context.Canceled) && ctx.Err() != nil
}

func (r *Runner) logPass(ctx context.Context, summary PassSummary) {
	runtimecontext.Logger(ctx).Info("retention pass",
		"turn_deltas", summary.TurnDeltas,
		"agent_run_deltas", summary.AgentRunDeltas,
		"executions", summary.Executions,
		"workflow_executions", summary.WorkflowExecutions,
		"activities", summary.Activities,
		"events", summary.Events,
		"recompact_examined", summary.RecompactExamined,
		"recompacted_rows", summary.RecompactedRows,
		"blobs_deleted", summary.BlobsDeleted,
		"sweep_skipped", summary.SweepSkipped,
		"vacuum_pages", summary.VacuumPages,
		"failed_steps", len(summary.FailedSteps),
		"duration_ms", summary.Duration.Milliseconds())
}

// within reports whether the step's time budget has room for another call.
func (r *Runner) within(deadline time.Time) bool {
	return r.clock.Now().Before(deadline)
}

// pruneTurnDeltas deletes the streamed frames of ended turns and then the
// streamed fragments of ended child runs, both within the step's one budget.
// A failure of the first does not stop the second.
func (r *Runner) pruneTurnDeltas(
	ctx context.Context,
	summary *PassSummary,
) error {
	deadline := r.clock.Now().Add(r.budget)

	turnsErr := r.pruneDeltaKind(ctx, deadline, deltaKind{
		prune:   r.operations.PruneTurnDeltas,
		metric:  metrics.RetentionKindTurnDelta,
		counter: &summary.TurnDeltas,
		what:    "prune turn deltas",
	})

	runsErr := r.pruneDeltaKind(ctx, deadline, deltaKind{
		prune:   r.operations.PruneAgentRunDeltas,
		metric:  metrics.RetentionKindAgentRunDelta,
		counter: &summary.AgentRunDeltas,
		what:    "prune agent run deltas",
	})

	return errors.Join(turnsErr, runsErr)
}

// deltaKind is one kind of streamed row the delta step prunes.
type deltaKind struct {
	prune   func(ctx context.Context, limit int) (int, error)
	metric  string
	counter *int
	what    string
}

func (r *Runner) pruneDeltaKind(
	ctx context.Context,
	deadline time.Time,
	kind deltaKind,
) error {
	if kind.prune == nil {
		return nil
	}

	empty := 0

	defer func() {
		r.metrics.RetentionRemoved(kind.metric, int64(*kind.counter))
	}()

	// A call that deletes nothing may only have walked part of the ended
	// owners, so a few empty calls in a row are allowed before the step ends.
	for r.within(deadline) && empty < deltaEmptyCallLimit {
		if err := ctx.Err(); err != nil {
			return ctxerrors.Wrap(err, kind.what)
		}

		deleted, err := kind.prune(ctx, deltaPruneLimit)
		*kind.counter += deleted

		if err != nil {
			return ctxerrors.Wrap(err, kind.what)
		}

		if deleted == 0 {
			empty++

			continue
		}

		empty = 0
	}

	return nil
}

func (r *Runner) pruneExecutions(
	ctx context.Context,
	summary *PassSummary,
) error {
	prune := r.operations.PruneExecutions
	if prune == nil || r.retention == 0 {
		return nil
	}

	deadline := r.clock.Now().Add(r.budget)

	defer func() {
		r.countExecutions(summary)
	}()

	for r.within(deadline) {
		before := r.clock.Now().Add(-r.retention)

		result, err := prune(ctx, before, executionPruneLimit)
		summary.Executions += result.Pruned
		summary.WorkflowExecutions += result.WorkflowExecutionsRemoved
		summary.Activities += result.ActivitiesDeleted
		summary.Events += result.EventsDeleted

		if err != nil {
			return ctxerrors.Wrap(err, "prune executions")
		}

		if result.Pruned < executionPruneLimit {
			return nil
		}
	}

	return nil
}

func (r *Runner) countExecutions(summary *PassSummary) {
	r.metrics.RetentionRemoved(metrics.RetentionKindExecution,
		int64(summary.Executions))
	r.metrics.RetentionRemoved(metrics.RetentionKindWorkflowExecution,
		int64(summary.WorkflowExecutions))
	r.metrics.RetentionRemoved(metrics.RetentionKindActivity,
		summary.Activities)
	r.metrics.RetentionRemoved(metrics.RetentionKindEvent, summary.Events)
}

func (r *Runner) recompact(
	ctx context.Context,
	summary *PassSummary,
) error {
	recompact := r.operations.Recompact
	if recompact == nil {
		return nil
	}

	deadline := r.clock.Now().Add(r.budget)
	rewritten := 0

	defer func() {
		r.metrics.RetentionRemoved(metrics.RetentionKindRecompactedRow,
			int64(rewritten))
	}()

	for r.within(deadline) {
		result, err := recompact(ctx, recompactLimit)
		summary.RecompactExamined += result.Examined
		summary.RecompactedRows += result.Rewritten
		rewritten += result.Rewritten

		if err != nil {
			return ctxerrors.Wrap(err, "recompact rows")
		}

		// A call that ends the last column still examined rows, so another
		// call confirms that nothing is left before the sweep may start.
		if !result.More && result.Examined == 0 {
			r.recompactDone = true

			return nil
		}
	}

	return nil
}

func (r *Runner) sweepBlobs(
	ctx context.Context,
	summary *PassSummary,
) error {
	sweep := r.operations.SweepBlobs
	if sweep == nil {
		return nil
	}

	if !r.recompactDone {
		summary.SweepSkipped = true

		return nil
	}

	deadline := r.clock.Now().Add(r.budget)

	defer func() {
		r.metrics.RetentionRemoved(metrics.RetentionKindContentBlob,
			int64(summary.BlobsDeleted))
	}()

	for r.within(deadline) {
		result, err := sweep(ctx, sweepLimit)
		summary.BlobsDeleted += result.Deleted

		if errors.Is(err, ErrSweepNotReady) {
			summary.SweepSkipped = true

			return nil
		}

		if err != nil {
			return ctxerrors.Wrap(err, "sweep blobs")
		}

		if !result.More || result.Expired {
			return nil
		}
	}

	return nil
}

func (r *Runner) vacuum(ctx context.Context, summary *PassSummary) error {
	var failures error

	for _, target := range r.operations.Vacuum {
		if target.Run == nil {
			continue
		}

		released, err := r.vacuumTarget(ctx, target)
		summary.VacuumPages += released

		r.metrics.RetentionRemoved(metrics.RetentionKindVacuumPage,
			int64(released))

		if err != nil {
			failures = errors.Join(failures,
				ctxerrors.Wrapf(err, "vacuum %s", target.Name))
		}
	}

	return failures
}

// vacuumTarget calls the target again while each call releases a full batch,
// until the step's time budget ends. Each call holds the write lock for one
// batch only.
func (r *Runner) vacuumTarget(
	ctx context.Context,
	target VacuumTarget,
) (int, error) {
	deadline := r.clock.Now().Add(r.budget)
	total := 0

	for r.within(deadline) {
		if err := ctx.Err(); err != nil {
			return total, ctxerrors.Wrap(err, "vacuum stopped")
		}

		released, err := target.Run(ctx, vacuumPages)
		total += released

		if err != nil {
			return total, err
		}

		if released < vacuumPages {
			return total, nil
		}
	}

	return total, nil
}
