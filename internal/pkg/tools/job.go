package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/psyb0t/commander"
	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/peen/internal/pkg/events"
	"github.com/psyb0t/peen/internal/pkg/metrics"
	"github.com/psyb0t/peen/internal/pkg/runtimecontext"
)

const (
	shellPath = "/bin/sh"
	shellFlag = "-c"

	// unknownExitCode reports a job whose numeric exit status this package
	// cannot determine: still running, terminated by a signal, or failed to
	// launch.
	unknownExitCode = -1

	// jobStreamChannelBuffer sizes the channels this package hands to
	// commander's Stream. commander drops a line to a subscriber that blocks
	// for more than 100ms, so a small buffer absorbs bursts without this
	// package ever needing to apply backpressure to the process.
	jobStreamChannelBuffer = 64

	// jobOutputBatchLines and jobOutputBatchBytes bound one store call of
	// job output, well inside the worker protocol's frame limit. Every call
	// is one durable commit, so the line bound stays large enough that a
	// command printing tens of thousands of short lines costs a few commits,
	// not one per thousand lines.
	jobOutputBatchLines = 10000
	jobOutputBatchBytes = 1 << 20

	// jobOutputQueueMaxLines and jobOutputQueueMaxBytes bound the output a
	// stream holds while the store catches up: several store batches' worth,
	// so ordinary bursts never lose a line.
	jobOutputQueueMaxLines = 4 * jobOutputBatchLines
	jobOutputQueueMaxBytes = 4 * jobOutputBatchBytes

	// jobOutputDroppedFormat is the line that stands in for output dropped
	// because it arrived faster than it could be stored.
	jobOutputDroppedFormat = "[%d lines dropped: output arrived faster " +
		"than it could be stored]"

	// defaultMaxFinishedJobs is how many finished jobs a registry keeps in
	// memory for listJobs and readJobOutput.
	defaultMaxFinishedJobs = 256

	// jobEventSource identifies this package as the origin of job.* events.
	jobEventSource = events.JobSource

	// exitCodeMarker is the fixed prefix commander v0.5.8 folds a failed
	// process's numeric exit code into, inside the message of the error its
	// Process.Wait returns. See exitCodeFromWaitError.
	exitCodeMarker = "(exit "

	jobOperationRunCommand = "runCommand"
	jobOutputStdout        = "stdout"
	jobOutputStderr        = "stderr"
)

// EventPublisher publishes job completion notices without coupling jobs to a
// concrete bus. A nil publisher means "do not publish".
type EventPublisher = events.Publisher

// JobOutputRecord is one captured line before it reaches an in-memory buffer.
type JobOutputRecord struct {
	Stream    JobStream
	Content   string
	CreatedAt time.Time
}

// JobObserver persists process lifecycle data before this registry exposes it
// to live readers. A nil observer leaves the registry usable for standalone
// callers that do not configure durable storage.
type JobObserver interface {
	JobStarted(context.Context, JobSnapshot) error
	// JobOutput receives one or more lines of one stream, in order.
	JobOutput(context.Context, JobSnapshot, []JobOutputRecord) error
	JobSignal(context.Context, JobSnapshot, JobSignal) error
	JobFinished(context.Context, JobSnapshot) error
}

// jobEventData is the structured payload carried by every job.* notice.
// Duration is DurationMs rendered as a Go duration string.
type jobEventData = events.JobNoticeData

// millisecondsDuration renders a millisecond count as a Go duration string.
func millisecondsDuration(milliseconds int64) string {
	return (time.Duration(milliseconds) * time.Millisecond).String()
}

// Job is one supervised process: what started it, its host process, and its
// captured output. The identity fields are set once at creation and never
// change; state, EndedAt, and ExitCode are read and written through mu so a
// concurrent reader never observes a torn update.
type Job struct {
	ID                 uuid.UUID
	PID                int
	SessionID          uuid.UUID
	TurnID             uuid.UUID
	AgentRunID         uuid.UUID
	WorkerGenerationID string
	ToolCallID         string
	Purpose            string
	Command            string
	Directory          string
	StartedAt          time.Time

	stdout *jobBuffer
	stderr *jobBuffer

	process    commander.Process
	done       chan struct{}
	streamDone sync.WaitGroup
	outputMu   sync.Mutex

	mu             sync.RWMutex
	state          JobState
	endedAt        time.Time
	exitCode       int
	failureDetail  string
	persistenceErr error
	// awaited is true while a caller waits to report this job's result
	// itself. A job that finishes while awaited publishes no completion
	// event, because the caller's own result already carries it.
	awaited bool
}

// JobSnapshot is one point-in-time, race-free view of a job.
type JobSnapshot struct {
	ID                  uuid.UUID
	PID                 int
	SessionID           uuid.UUID
	TurnID              uuid.UUID
	AgentRunID          uuid.UUID
	WorkerGenerationID  string
	ToolCallID          string
	Purpose             string
	Command             string
	Directory           string
	State               JobState
	StartedAt           time.Time
	EndedAt             time.Time
	ExitCode            int
	FailureDetail       string
	StdoutBufferedLines int
	StdoutDroppedLines  int
	StderrBufferedLines int
	StderrDroppedLines  int
}

// Snapshot copies every field a caller outside this package may read,
// so listJobs, readJobOutput, waitJob, and signalJob never touch a
// Job's internal locks directly.
func (j *Job) Snapshot() JobSnapshot {
	j.mu.RLock()
	state, endedAt, exitCode := j.state, j.endedAt, j.exitCode
	failureDetail := j.failureDetail
	j.mu.RUnlock()

	stdoutLines, stdoutDropped := j.stdout.Stats()
	stderrLines, stderrDropped := j.stderr.Stats()

	return JobSnapshot{
		ID:                  j.ID,
		PID:                 j.PID,
		SessionID:           j.SessionID,
		TurnID:              j.TurnID,
		AgentRunID:          j.AgentRunID,
		WorkerGenerationID:  j.WorkerGenerationID,
		ToolCallID:          j.ToolCallID,
		Purpose:             j.Purpose,
		Command:             j.Command,
		Directory:           j.Directory,
		State:               state,
		StartedAt:           j.StartedAt,
		EndedAt:             endedAt,
		ExitCode:            exitCode,
		FailureDetail:       failureDetail,
		StdoutBufferedLines: stdoutLines,
		StdoutDroppedLines:  stdoutDropped,
		StderrBufferedLines: stderrLines,
		StderrDroppedLines:  stderrDropped,
	}
}

// Done returns the channel this package closes exactly once, the moment the
// job leaves JobStateRunning.
func (j *Job) Done() <-chan struct{} {
	return j.done
}

// requestStop sends SIGTERM to the process group and escalates to SIGKILL
// after grace via commander's Stop. The job's own monitor goroutine is what
// finalizes state and publishes the completion event once the process
// actually exits, whichever caller's Stop/Kill call commander's internal
// once-guard happens to run, so a non-nil result here is only logged, not
// acted on further. The stop itself deliberately runs on a detached
// context: it must complete on its own schedule, never truncated by the
// calling turn's context ending, exactly like Shutdown's own use of a
// fresh context below; ctx is used only to log the outcome with the
// caller's scope attached.
func (j *Job) requestStop(ctx context.Context, grace time.Duration) {
	stopCtx, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()

	//nolint:contextcheck // Deliberately detached from ctx; see the comment
	// above requestStop.
	if err := j.process.Stop(stopCtx); err != nil {
		runtimecontext.Logger(ctx).Debug(
			"job stop request finished",
			"job_id", j.ID,
			"err", err,
		)
	}
}

// requestKill sends SIGKILL to the process group immediately via commander's
// Kill. See requestStop for why the result is only logged and ctx is used
// solely for that logging.
func (j *Job) requestKill(ctx context.Context) {
	//nolint:contextcheck // Deliberately detached from ctx; see the comment
	// above requestStop.
	if err := j.process.Kill(context.Background()); err != nil {
		runtimecontext.Logger(ctx).Debug(
			"job kill request finished",
			"job_id", j.ID,
			"err", err,
		)
	}
}

// JobRegistry owns every process job for one session, deliberately
// outliving any single turn: a job started in one turn stays visible,
// readable, and killable from a later one.
type JobRegistry struct {
	shutdownMu    sync.Mutex
	shutdownStops map[uuid.UUID]pendingJobStop
	sessionID     uuid.UUID
	publisher     EventPublisher
	limits        Limits
	cmdr          commander.Commander
	metrics       *metrics.Metrics

	observerMu sync.RWMutex
	observer   JobObserver

	mu   sync.RWMutex
	jobs map[uuid.UUID]*Job

	// maxFinishedJobs is how many finished jobs stay in memory. The store
	// keeps every job; this registry only serves the recent ones.
	maxFinishedJobs int
}

// SetObserver configures lifecycle persistence for jobs this registry starts.
// Call it during session setup, before the registry becomes visible to tools.
func (r *JobRegistry) SetObserver(observer JobObserver) {
	r.observerMu.Lock()
	defer r.observerMu.Unlock()

	r.observer = observer
}

// SetCommandRunner selects the process backend before any jobs start.
func (r *JobRegistry) SetCommandRunner(runner commander.Commander) {
	if runner != nil {
		r.cmdr = runner
	}
}

// NewJobRegistry builds a session-scoped job registry. publisher may be nil,
// meaning completion events are not published.
func NewJobRegistry(
	sessionID uuid.UUID,
	publisher EventPublisher,
	limits Limits,
	collectors ...*metrics.Metrics,
) (*JobRegistry, error) {
	if sessionID == uuid.Nil {
		return nil, ctxerrors.Wrap(
			ErrInvalidOptions,
			"job registry session is required",
		)
	}

	resolved := limits.withDefaults()
	if err := resolved.validate(); err != nil {
		return nil, ctxerrors.Wrap(err, "validate job registry limits")
	}

	var collector *metrics.Metrics
	if len(collectors) > 0 {
		collector = collectors[0]
	}

	return &JobRegistry{
		sessionID: sessionID,
		publisher: publisher,
		limits:    resolved,
		cmdr:      commander.New(),
		metrics:   collector,
		jobs:      map[uuid.UUID]*Job{},

		maxFinishedJobs: defaultMaxFinishedJobs,
	}, nil
}

// StartJobInput starts one supervised process.
type StartJobInput struct {
	Command            string
	Directory          string
	Env                []string
	Purpose            string
	TurnID             uuid.UUID
	AgentRunID         uuid.UUID
	WorkerGenerationID string
	ToolCallID         string
	// Awaited starts the job with a caller waiting on it. The caller calls
	// Release when it stops waiting while the job still runs.
	Awaited bool
}

// Start launches one process through commander and registers it. The
// process's own execution context is detached from ctx on purpose:
// cancelling ctx (a turn ending or its own bound expiring) must never kill
// a job, only an explicit signal, Shutdown, or the process exiting does.
// ctx is only used for a pre-flight cancellation check and to log from the
// goroutines this call spawns.
func (r *JobRegistry) Start(
	ctx context.Context,
	input StartJobInput,
) (*Job, error) {
	if err := ctx.Err(); err != nil {
		return nil, ctxerrors.Wrap(err, "start job context")
	}

	execCtx := context.WithoutCancel(ctx)

	stdoutCh := make(chan string, jobStreamChannelBuffer)
	stderrCh := make(chan string, jobStreamChannelBuffer)

	process, err := r.cmdr.Start(
		execCtx,
		shellPath,
		[]string{shellFlag, input.Command},
		commander.WithDir(input.Directory),
		commander.WithEnv(input.Env),
		commander.WithStream(stdoutCh, stderrCh),
	)
	if err != nil {
		return nil, ctxerrors.Wrap(
			errors.Join(ErrCommandStartFailed, err),
			"launch command",
		)
	}

	job := r.newJob(process, input)
	persistCtx := context.WithoutCancel(ctx)
	recorded := make(chan struct{})

	startJobStreams(persistCtx, r, job, stdoutCh, stderrCh, recorded)

	if err := r.observeStarted(persistCtx, job.Snapshot()); err != nil {
		// The failure is set before the readers are released, so output
		// from a job that was never recorded is never recorded either.
		job.setPersistenceFailure(err)
		close(recorded)
		job.requestKill(persistCtx)

		if waitErr := job.process.Wait(); waitErr != nil {
			runtimecontext.Logger(persistCtx).Debug(
				"wait for unpersisted job after kill",
				"err", waitErr,
				"job_id", job.ID,
			)
		}

		return nil, ctxerrors.Wrap(err, "persist started job")
	}

	close(recorded)

	r.mu.Lock()
	r.jobs[job.ID] = job
	r.evictFinishedJobsLocked()
	r.mu.Unlock()
	r.metrics.JobStarted(persistCtx)

	go r.monitor(persistCtx, job)

	return job, nil
}

// newJob builds the registry entry for a process commander has already
// started, with the ring buffers sized from this registry's own limits.
func (r *JobRegistry) newJob(
	process commander.Process,
	input StartJobInput,
) *Job {
	maxLines := r.limits.MaxJobOutputLines
	maxBytes := r.limits.MaxCommandOutputBytes

	return &Job{
		ID:                 uuid.New(),
		PID:                process.PID(),
		SessionID:          r.sessionID,
		TurnID:             input.TurnID,
		AgentRunID:         input.AgentRunID,
		WorkerGenerationID: input.WorkerGenerationID,
		ToolCallID:         input.ToolCallID,
		Purpose:            input.Purpose,
		Command:            input.Command,
		Directory:          input.Directory,
		StartedAt:          time.Now().UTC(),
		stdout:             newJobBuffer(maxLines, maxBytes),
		stderr:             newJobBuffer(maxLines, maxBytes),
		process:            process,
		done:               make(chan struct{}),
		state:              JobStateRunning,
		exitCode:           unknownExitCode,
		awaited:            input.Awaited,
	}
}

// Release ends a caller's wait on a job that is still running. The job then
// publishes its completion event like any background job. Release does
// nothing once the job has finished, because the caller already holds its
// final result.
func (j *Job) Release() {
	j.mu.Lock()
	defer j.mu.Unlock()

	if j.state == JobStateRunning {
		j.awaited = false
	}
}

// startJobStreams spawns the two reader goroutines for the channels that
// Start passed to commander.WithStream. WithStream subscribes before the
// process starts, so a fast command (echo, printf, true) cannot write a line
// before the subscription exists. The readers hold lines until recorded
// closes, then drain them into job's ring buffers in order. They are tracked
// by job.streamDone.
func startJobStreams(
	ctx context.Context,
	registry *JobRegistry,
	job *Job,
	stdoutCh, stderrCh <-chan string,
	recorded <-chan struct{},
) {
	job.streamDone.Go(func() {
		relayJobStream(ctx, registry, job, JobStreamStdout, stdoutCh, recorded)
	})

	job.streamDone.Go(func() {
		relayJobStream(ctx, registry, job, JobStreamStderr, stderrCh, recorded)
	})
}

// relayJobStream records one stream's lines once the job's start is recorded.
// A separate goroutine keeps reading the channel into a queue meanwhile,
// because commander drops a subscriber whose channel stays full past its send
// timeout. It returns once the stream has ended and every line is recorded.
func relayJobStream(
	ctx context.Context,
	registry *JobRegistry,
	job *Job,
	stream JobStream,
	lines <-chan string,
	recorded <-chan struct{},
) {
	defer recoverAndLog(ctx, "job output reader")

	pending := newJobOutputQueue()

	go func() {
		defer recoverAndLog(ctx, "job output reader")
		defer pending.close()

		for line := range lines {
			pending.push(JobOutputRecord{
				Stream:    stream,
				Content:   line,
				CreatedAt: time.Now().UTC(),
			})
		}
	}()

	<-recorded

	for {
		held, open := pending.take()
		registry.recordOutputs(ctx, job, held)

		if !open {
			return
		}
	}
}

// jobOutputQueue holds lines read from a stream until they are stored. The
// reader never waits on the store, so commander never drops a line because a
// store call is slow, and the writer stores everything that piled up meanwhile
// in one batch.
type jobOutputQueue struct {
	mu      sync.Mutex
	records []JobOutputRecord
	closed  bool
	ready   chan struct{}

	// maxLines and maxBytes bound what waits for the store. Past either,
	// the oldest waiting lines are dropped and counted in dropped.
	maxLines int
	maxBytes int
	bytes    int
	dropped  int
}

func newJobOutputQueue() *jobOutputQueue {
	return &jobOutputQueue{
		ready:    make(chan struct{}, 1),
		maxLines: jobOutputQueueMaxLines,
		maxBytes: jobOutputQueueMaxBytes,
	}
}

// push queues one line. Past maxLines or maxBytes the oldest waiting lines
// are dropped and counted, so a process that prints faster than the store
// commits cannot grow this queue without bound.
func (q *jobOutputQueue) push(record JobOutputRecord) {
	q.mu.Lock()
	q.records = append(q.records, record)
	q.bytes += len(record.Content)

	for len(q.records) > 1 &&
		(len(q.records) > q.maxLines || q.bytes > q.maxBytes) {
		q.bytes -= len(q.records[0].Content)
		q.records[0] = JobOutputRecord{}
		q.records = q.records[1:]
		q.dropped++
	}
	q.mu.Unlock()
	q.signal()
}

func (q *jobOutputQueue) close() {
	q.mu.Lock()
	q.closed = true
	q.mu.Unlock()
	q.signal()
}

func (q *jobOutputQueue) signal() {
	select {
	case q.ready <- struct{}{}:
	default:
	}
}

// take waits for queued lines and returns all of them, after one line that
// says how many were dropped when any were. It reports false once the stream
// has ended and every line was taken.
func (q *jobOutputQueue) take() ([]JobOutputRecord, bool) {
	for {
		q.mu.Lock()
		records := q.records
		closed := q.closed
		dropped := q.dropped
		q.records = nil
		q.bytes = 0
		q.dropped = 0
		q.mu.Unlock()

		if dropped > 0 && len(records) > 0 {
			marker := records[0]
			marker.Content = fmt.Sprintf(jobOutputDroppedFormat, dropped)
			records = append([]JobOutputRecord{marker}, records...)
		}

		if len(records) > 0 {
			return records, true
		}

		if closed {
			return nil, false
		}

		<-q.ready
	}
}

// recordOutputs records held lines in order, in batches bounded by line count
// and size.
func (r *JobRegistry) recordOutputs(
	ctx context.Context,
	job *Job,
	held []JobOutputRecord,
) {
	for start := 0; start < len(held); {
		end := jobOutputBatchEnd(held, start)
		r.recordOutputBatch(ctx, job, held[start:end])
		start = end
	}
}

// jobOutputBatchEnd returns the end of the batch that starts at start. A
// batch always holds at least one line, however long.
func jobOutputBatchEnd(held []JobOutputRecord, start int) int {
	size := 0

	for end := start; end < len(held); end++ {
		size += len(held[end].Content)

		isFull := end-start == jobOutputBatchLines ||
			size > jobOutputBatchBytes
		if isFull && end > start {
			return end
		}
	}

	return len(held)
}

func (r *JobRegistry) recordOutputBatch(
	ctx context.Context,
	job *Job,
	records []JobOutputRecord,
) {
	job.outputMu.Lock()
	defer job.outputMu.Unlock()

	if job.persistenceFailure() != nil {
		return
	}

	if err := r.observeOutput(ctx, job.Snapshot(), records); err != nil {
		job.setPersistenceFailure(err)
		runtimecontext.Logger(ctx).Warn(
			"persist job output",
			"err", err,
			"job_id", job.ID,
		)
		job.requestKill(ctx)

		return
	}

	for _, record := range records {
		if record.Stream == JobStreamStdout {
			job.stdout.Append(record.Content)

			continue
		}

		job.stderr.Append(record.Content)
	}
}

// Get looks up one job by ID within this session's registry.
func (r *JobRegistry) Get(id uuid.UUID) (*Job, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	job, ok := r.jobs[id]

	return job, ok
}

// evictFinishedJobsLocked drops the jobs that ended first once more than
// maxFinishedJobs have ended, so a long session does not keep every finished
// job's output buffers in memory. A running job is never dropped, and the
// store keeps every job. The caller holds r.mu.
func (r *JobRegistry) evictFinishedJobsLocked() {
	finished := make([]JobSnapshot, 0, len(r.jobs))

	for _, job := range r.jobs {
		snapshot := job.Snapshot()
		if snapshot.State != JobStateRunning {
			finished = append(finished, snapshot)
		}
	}

	if len(finished) <= r.maxFinishedJobs {
		return
	}

	slices.SortFunc(finished, func(a, b JobSnapshot) int {
		return a.EndedAt.Compare(b.EndedAt)
	})

	for _, snapshot := range finished[:len(finished)-r.maxFinishedJobs] {
		delete(r.jobs, snapshot.ID)
	}
}

// List returns every job this registry still holds, in no particular order.
// Finished jobs past the retention bound are no longer held; the store keeps
// them.
func (r *JobRegistry) List() []*Job {
	r.mu.RLock()
	defer r.mu.RUnlock()

	jobs := make([]*Job, 0, len(r.jobs))
	for _, job := range r.jobs {
		jobs = append(jobs, job)
	}

	return jobs
}

// SignalContext asks one job to stop or die and persists the request before
// it dispatches a process signal. Found is false when id names no job in this
// session. Signalling a job that is not running is a no-op: it reports the
// job's current (terminal) state rather than failing, and signalling a
// running job dispatches the request asynchronously and reports
// JobStateRunning, since the process has not necessarily exited by the time
// this call returns.
func (r *JobRegistry) SignalContext(
	ctx context.Context,
	id uuid.UUID,
	signal JobSignal,
) (JobSnapshot, bool, error) {
	job, ok := r.Get(id)
	if !ok {
		return JobSnapshot{}, false, nil
	}

	snapshot := job.Snapshot()

	persistCtx := context.WithoutCancel(ctx)
	if err := r.observeSignal(persistCtx, snapshot, signal); err != nil {
		return snapshot, true, ctxerrors.Wrap(err, "persist job signal")
	}

	if snapshot.State != JobStateRunning {
		return snapshot, true, nil
	}

	grace := r.limits.JobStopGracePeriod

	go func() {
		defer recoverAndLog(persistCtx, "job signal dispatch")

		if signal == JobSignalKill {
			job.requestKill(persistCtx)

			return
		}

		job.requestStop(persistCtx, grace)
	}()

	return snapshot, true, nil
}

// monitor blocks for the process to exit and finalizes state once it does.
// Stream registration and the ring-buffer reader goroutines already started
// synchronously in Start; this goroutine only waits for both to be done.
func (r *JobRegistry) monitor(ctx context.Context, job *Job) {
	defer recoverAndLog(ctx, "job monitor")

	waitErr := job.process.Wait()
	job.streamDone.Wait()

	r.finalize(ctx, job, waitErr)
}

// finalize records the job's terminal state and publishes its completion
// event exactly once.
func (r *JobRegistry) finalize(ctx context.Context, job *Job, waitErr error) {
	state, exitCode := classifyJobResult(waitErr)
	endedAt := time.Now().UTC()
	failureDetail := ""

	if persistenceErr := job.persistenceFailure(); persistenceErr != nil {
		state = JobStateFailed
		exitCode = unknownExitCode
		failureDetail = persistenceErr.Error()
	}

	job.mu.Lock()
	job.state = state
	job.endedAt = endedAt
	job.exitCode = exitCode
	job.failureDetail = failureDetail
	awaited := job.awaited
	job.mu.Unlock()

	snapshot := job.Snapshot()
	if err := r.observeFinished(ctx, snapshot); err != nil {
		runtimecontext.Logger(ctx).Warn(
			"persist finished job",
			"err", err,
			"job_id", job.ID,
		)
		close(job.done)

		return
	}

	// Publish before closing done: a caller unblocked by Done must always
	// find the completion event already published, never racing it.
	if !awaited {
		r.publish(ctx, job, state, exitCode, endedAt)
	}

	r.recordJobMetrics(ctx, job, state, exitCode, endedAt)

	close(job.done)
}

func (j *Job) persistenceFailure() error {
	j.mu.RLock()
	defer j.mu.RUnlock()

	return j.persistenceErr
}

func (j *Job) setPersistenceFailure(err error) {
	j.mu.Lock()
	defer j.mu.Unlock()

	if j.persistenceErr == nil {
		j.persistenceErr = err
	}
}

func (r *JobRegistry) observeStarted(
	ctx context.Context,
	snapshot JobSnapshot,
) error {
	r.observerMu.RLock()
	observer := r.observer
	r.observerMu.RUnlock()

	if observer == nil {
		return nil
	}

	if err := observer.JobStarted(ctx, snapshot); err != nil {
		return ctxerrors.Wrap(err, "notify job observer of start")
	}

	return nil
}

func (r *JobRegistry) observeOutput(
	ctx context.Context,
	snapshot JobSnapshot,
	records []JobOutputRecord,
) error {
	r.observerMu.RLock()
	observer := r.observer
	r.observerMu.RUnlock()

	if observer == nil {
		return nil
	}

	if err := observer.JobOutput(ctx, snapshot, records); err != nil {
		return ctxerrors.Wrap(err, "notify job observer of output")
	}

	return nil
}

func (r *JobRegistry) observeSignal(
	ctx context.Context,
	snapshot JobSnapshot,
	signal JobSignal,
) error {
	r.observerMu.RLock()
	observer := r.observer
	r.observerMu.RUnlock()

	if observer == nil {
		return nil
	}

	if err := observer.JobSignal(ctx, snapshot, signal); err != nil {
		return ctxerrors.Wrap(err, "notify job observer of signal")
	}

	return nil
}

func (r *JobRegistry) observeFinished(
	ctx context.Context,
	snapshot JobSnapshot,
) error {
	r.observerMu.RLock()
	observer := r.observer
	r.observerMu.RUnlock()

	if observer == nil {
		return nil
	}

	if err := observer.JobFinished(ctx, snapshot); err != nil {
		return ctxerrors.Wrap(err, "notify job observer of completion")
	}

	return nil
}

func (r *JobRegistry) recordJobMetrics(
	ctx context.Context,
	job *Job,
	state JobState,
	exitCode int,
	endedAt time.Time,
) {
	snapshot := job.Snapshot()

	outcome := metrics.OutcomeSuccess
	if state == JobStateSignalled {
		outcome = metrics.OutcomeCancelled
	}

	if state == JobStateFailed || exitCode != 0 {
		outcome = metrics.OutcomeError
	}

	r.metrics.JobCompleted(
		ctx,
		jobOperationRunCommand,
		outcome,
		endedAt.Sub(job.StartedAt),
	)
	r.metrics.JobOutputDropped(
		ctx, jobOutputStdout, snapshot.StdoutDroppedLines,
	)
	r.metrics.JobOutputDropped(
		ctx, jobOutputStderr, snapshot.StderrDroppedLines,
	)
}

// publish announces one job's completion on the event bus. Summary carries
// the job's purpose rather than its command text or output, matching the
// same never-log-command-content discipline this package applies to its own
// logging.
func (r *JobRegistry) publish(
	ctx context.Context,
	job *Job,
	state JobState,
	exitCode int,
	endedAt time.Time,
) {
	if r.publisher == nil {
		return
	}

	eventType, summary := jobCompletionEvent(job, state, exitCode)

	durationMs := endedAt.Sub(job.StartedAt).Milliseconds()

	data, err := json.Marshal(jobEventData{
		JobID:      job.ID,
		ExitCode:   exitCode,
		DurationMs: durationMs,
		Duration:   millisecondsDuration(durationMs),
	})
	if err != nil {
		runtimecontext.Logger(ctx).Warn(
			"encode job completion event data",
			"err", err,
			"job_id", job.ID,
		)

		data = nil
	}

	notice := events.Notice{
		SessionID: r.sessionID,
		Type:      eventType,
		Source:    jobEventSource,
		Summary:   summary,
		Data:      data,
	}

	if _, err := r.publisher.PublishContext(ctx, notice); err != nil {
		runtimecontext.Logger(ctx).Warn(
			"publish job completion event",
			"err", err,
			"job_id", job.ID,
		)
	}
}

// jobCompletionEvent maps a terminal job state onto its event type and a
// one-line, model-readable summary. state is always JobStateExited,
// JobStateSignalled, or JobStateFailed here: finalize only calls this after
// classifyJobResult, which never returns JobStateRunning.
func jobCompletionEvent(
	job *Job,
	state JobState,
	exitCode int,
) (events.Type, string) {
	switch state {
	case JobStateExited:
		return events.TypeJobExited, fmt.Sprintf(
			"job %s (%s) exited with code %d",
			job.ID, job.Purpose, exitCode,
		)
	case JobStateSignalled:
		return events.TypeJobSignalled, fmt.Sprintf(
			"job %s (%s) was terminated by a signal",
			job.ID, job.Purpose,
		)
	case JobStateRunning, JobStateFailed:
		fallthrough
	default:
		return events.TypeJobFailed, fmt.Sprintf(
			"job %s (%s) failed to run",
			job.ID, job.Purpose,
		)
	}
}

// classifyJobResult maps commander's Process.Wait error onto this package's
// state and exit-code vocabulary.
func classifyJobResult(err error) (JobState, int) {
	if err == nil {
		return JobStateExited, 0
	}

	signalled := errors.Is(err, commerr.ErrTerminated) ||
		errors.Is(err, commerr.ErrKilled)
	if signalled {
		return JobStateSignalled, unknownExitCode
	}

	if errors.Is(err, commerr.ErrFailed) {
		code, ok := exitCodeFromWaitError(err)
		if !ok {
			code = unknownExitCode
		}

		return JobStateExited, code
	}

	return JobStateFailed, unknownExitCode
}

// exitCodeFromWaitError recovers the numeric exit code commander v0.5.8
// folds into its wrapped error text. Process.Wait's handleWaitError (see
// vendor/github.com/psyb0t/commander/process_core.go) extracts
// *exec.ExitError.ExitCode() and immediately discards the typed value into
// a "(exit %d): <stderr>" message wrapped around commerr.ErrFailed, so the
// error chain never carries the original *exec.ExitError; errors.As cannot
// recover it. Parsing this fixed, commander-tested prefix is the only way
// this dependency version reports which code a normally-exited-but-failed
// process used.
func exitCodeFromWaitError(err error) (int, bool) {
	if err == nil {
		return 0, false
	}

	message := err.Error()

	start := strings.Index(message, exitCodeMarker)
	if start < 0 {
		return 0, false
	}

	start += len(exitCodeMarker)

	rest := message[start:]

	before, _, ok := strings.Cut(rest, ")")
	if !ok {
		return 0, false
	}

	code, convErr := strconv.Atoi(before)
	if convErr != nil {
		return 0, false
	}

	return code, true
}

// recoverAndLog recovers a panic in the calling goroutine and logs it,
// per this project's rule that every spawned goroutine must never crash
// the process on a panic. Call it first in a deferred statement.
func recoverAndLog(ctx context.Context, label string) {
	r := recover()
	if r == nil {
		return
	}

	runtimecontext.Logger(ctx).Error(
		label+" panicked",
		"panic", r,
		"stack", string(debug.Stack()),
	)
}

// toolCallIDKey is the unexported context key runCommand's caller uses to
// attach the tool-call ID Elelem assigned to this invocation.
type toolCallIDKey struct{}

// ContextWithToolCallID attaches the tool-call ID that started this
// invocation of runCommand, so the resulting job records which specific
// call started it. The tools package cannot learn this ID from the model's
// JSON arguments; the caller must set it on ctx before invoking RunCommand.
func ContextWithToolCallID(
	ctx context.Context,
	toolCallID string,
) context.Context {
	return context.WithValue(ctx, toolCallIDKey{}, toolCallID)
}

// toolCallIDFromContext reads back the ID ContextWithToolCallID attached,
// or "" when none was set.
func toolCallIDFromContext(ctx context.Context) string {
	id, _ := ctx.Value(toolCallIDKey{}).(string)

	return id
}

// JobExecutor extends Executor with the session-scoped job registry that
// process-oriented tools need: runCommand, listJobs, readJobOutput,
// waitJob, and signalJob. It embeds Executor so every other host tool
// method stays available unchanged on the same value; a caller can use a
// JobExecutor everywhere it previously used a plain Executor.
type JobExecutor struct {
	*Executor

	jobs               *JobRegistry
	turnID             uuid.UUID
	agentRunID         uuid.UUID
	workerGenerationID string
}

// NewJobExecutor attaches a session-scoped job registry and the current
// turn's ID to an already constructed Executor. jobs must be shared across
// every turn in one session, never rebuilt per turn, so a job started in one
// turn stays visible in a later one.
func NewJobExecutor(
	executor *Executor,
	jobs *JobRegistry,
	turnID uuid.UUID,
	generationIDs ...uuid.UUID,
) (*JobExecutor, error) {
	if executor == nil || jobs == nil {
		return nil, ctxerrors.Wrap(
			ErrInvalidOptions,
			"job executor requires an executor and a job registry",
		)
	}

	jobExecutor := &JobExecutor{
		Executor: executor,
		jobs:     jobs,
		turnID:   turnID,
	}
	if len(generationIDs) > 0 {
		jobExecutor.workerGenerationID = generationIDs[0].String()
	}

	return jobExecutor, nil
}
