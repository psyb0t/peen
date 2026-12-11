package metrics

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/ctxscope"
)

const (
	// MaxReportObservations bounds one worker report.
	MaxReportObservations = 1024

	// DropReasonWorkerBuffer marks observations a worker discarded because
	// its controller was not taking them.
	DropReasonWorkerBuffer = "workerBuffer"
	// DropReasonStoreQueue marks observations the metrics.db writer had no
	// room for.
	DropReasonStoreQueue = "storeQueue"
	// DropReasonStoreWrite marks observations a metrics.db write lost.
	DropReasonStoreWrite = "storeWrite"

	// maxLabelBytes and maxLabelSets keep a worker from growing the
	// controller's series set. A worker runs agent-chosen code, so its labels
	// are untrusted. The cap counts whole label sets, because every distinct
	// combination of name, stage and function is its own series.
	maxLabelBytes = 128
	maxLabelSets  = 256

	// maxWorkerLabelSets is how many distinct label sets per kind one
	// connection may take from the shared pool, so a single worker cannot use
	// up the sets every other session needs.
	maxWorkerLabelSets = 64

	overflowLabel = "other"

	// maxObservationAge and maxObservationFuture bound the time a worker
	// claims, so a forged timestamp cannot dodge retention.
	maxObservationAge    = 24 * time.Hour
	maxObservationFuture = time.Minute
)

// WorkerReport is one batch of a worker's observations. Dropped counts the
// observations the worker lost since its last accepted report.
type WorkerReport struct {
	Observations []Observation `json:"observations"`
	Dropped      int64         `json:"dropped,omitempty"`
}

// labelSet is the worker-supplied labels of one observation.
type labelSet struct {
	name     string
	stage    string
	function string
}

// overflowLabelSet replaces every label of a set past the cap, so all
// overflow lands on one series per kind.
func overflowLabelSet() labelSet {
	return labelSet{
		name:     overflowLabel,
		stage:    overflowLabel,
		function: overflowLabel,
	}
}

// labelGuard caps how many distinct label sets a worker can report for one
// observation kind.
type labelGuard struct {
	mutex sync.Mutex
	seen  map[ObservationKind]map[labelSet]struct{}
}

func boundedLabel(value string) string {
	value = strings.ToValidUTF8(value, "")
	if len(value) > maxLabelBytes {
		value = strings.ToValidUTF8(value[:maxLabelBytes], "")
	}

	return value
}

func (g *labelGuard) admit(kind ObservationKind, labels labelSet) labelSet {
	labels = labelSet{
		name:     boundedLabel(labels.name),
		stage:    boundedLabel(labels.stage),
		function: boundedLabel(labels.function),
	}

	g.mutex.Lock()
	defer g.mutex.Unlock()

	if g.seen == nil {
		g.seen = map[ObservationKind]map[labelSet]struct{}{}
	}

	sets := g.seen[kind]
	if sets == nil {
		sets = map[labelSet]struct{}{}
		g.seen[kind] = sets
	}

	if _, known := sets[labels]; known {
		return labels
	}

	if len(sets) >= maxLabelSets {
		return overflowLabelSet()
	}

	sets[labels] = struct{}{}

	return labels
}

// WorkerIngest takes one connected worker's reports. It stamps each
// observation with the identity the connection authenticated, so a worker can
// report only as itself, and it remembers the jobs the worker left running.
type WorkerIngest struct {
	metrics      *Metrics
	sessionID    string
	generationID string
	allSessions  bool

	mutex      sync.Mutex
	activeJobs int64
	closed     bool

	// labelBudget is the label sets this connection has taken, per kind, and
	// budgetLogged the kinds whose overflow was already logged.
	labelBudget  map[ObservationKind]map[labelSet]struct{}
	budgetLogged map[ObservationKind]struct{}
}

// NewWorkerIngest binds reports to one authenticated worker generation.
func (m *Metrics) NewWorkerIngest(
	sessionID uuid.UUID,
	generationID uuid.UUID,
) *WorkerIngest {
	return &WorkerIngest{
		metrics:      m,
		sessionID:    sessionID.String(),
		generationID: generationID.String(),
	}
}

// Ingest records one report. A report over the size limit is refused whole,
// and an observation of a kind a worker may not report is skipped.
func (i *WorkerIngest) Ingest(
	ctx context.Context,
	report WorkerReport,
) error {
	if i == nil || i.metrics == nil {
		return nil
	}

	if len(report.Observations) > MaxReportObservations {
		return ctxerrors.Wrapf(
			commerr.ErrValidationFailed,
			"a worker report may hold %d observations, got %d",
			MaxReportObservations,
			len(report.Observations),
		)
	}

	i.metrics.ObservationsDropped(DropReasonWorkerBuffer, report.Dropped)

	// The mutex covers the gauge change and the record together, so Close
	// cannot run between them and leave a change nothing undoes.
	i.mutex.Lock()
	defer i.mutex.Unlock()

	if i.closed {
		return nil
	}

	for _, observation := range report.Observations {
		if !workerReportable(observation.Kind) {
			continue
		}

		if !i.acceptJob(observation.Kind) {
			continue
		}

		i.metrics.Record(i.sanitized(ctx, observation))
	}

	return nil
}

// Close ends the worker's jobs on the active-job gauge. A worker that crashed
// reported no completion for them, and its processes died with it.
func (i *WorkerIngest) Close() {
	if i == nil || i.metrics == nil {
		return
	}

	i.mutex.Lock()
	defer i.mutex.Unlock()

	if i.closed {
		return
	}

	i.closed = true
	i.metrics.activeJobs.Sub(float64(i.activeJobs))
	i.activeJobs = 0
}

// acceptJob counts a job lifecycle observation and reports whether to record
// it. A job that ends without a matching start is refused, so a worker cannot
// push the active-job gauge below the jobs it started. The caller holds
// i.mutex.
func (i *WorkerIngest) acceptJob(kind ObservationKind) bool {
	//nolint:exhaustive // Only job lifecycle kinds move the count.
	switch kind {
	case KindJobStarted:
		i.activeJobs++
	case KindJob:
		if i.activeJobs == 0 {
			return false
		}

		i.activeJobs--
	default:
	}

	return true
}

// admitLabels applies this connection's label budget before the shared pool.
// A set past the budget is rewritten to the overflow set. The caller holds
// i.mutex.
func (i *WorkerIngest) admitLabels(
	ctx context.Context,
	kind ObservationKind,
	labels labelSet,
) labelSet {
	labels = labelSet{
		name:     boundedLabel(labels.name),
		stage:    boundedLabel(labels.stage),
		function: boundedLabel(labels.function),
	}

	if i.labelBudget == nil {
		i.labelBudget = map[ObservationKind]map[labelSet]struct{}{}
	}

	taken := i.labelBudget[kind]
	if taken == nil {
		taken = map[labelSet]struct{}{}
		i.labelBudget[kind] = taken
	}

	if _, known := taken[labels]; !known {
		if len(taken) >= maxWorkerLabelSets {
			i.logBudgetExhausted(ctx, kind)

			return overflowLabelSet()
		}

		taken[labels] = struct{}{}
	}

	return i.metrics.labelGuard.admit(kind, labels)
}

// logBudgetExhausted warns once per kind that this connection used its label
// budget, so an operator can see why its new labels are folded. The caller
// holds i.mutex.
func (i *WorkerIngest) logBudgetExhausted(
	ctx context.Context,
	kind ObservationKind,
) {
	if _, logged := i.budgetLogged[kind]; logged {
		return
	}

	if i.budgetLogged == nil {
		i.budgetLogged = map[ObservationKind]struct{}{}
	}

	i.budgetLogged[kind] = struct{}{}

	ctxscope.GetLogger(ctx).Warn(
		"worker label budget exhausted, further new labels are folded",
		"reason", "label_budget_exhausted",
		"kind", string(kind),
		"session_id", i.sessionID,
		"worker_generation_id", i.generationID,
		"limit", maxWorkerLabelSets,
	)
}

func (i *WorkerIngest) sanitized(
	ctx context.Context,
	observation Observation,
) Observation {
	kind := observation.Kind

	observation.SessionID = i.sessionID
	observation.WorkerGenerationID = i.generationID
	observation.TurnID = validUUID(observation.TurnID)
	observation.AgentRunID = validUUID(observation.AgentRunID)
	observation.At = boundedTime(observation.At)
	labels := i.admitLabels(ctx, kind, labelSet{
		name:     observation.Name,
		stage:    observation.Stage,
		function: observation.Function,
	})
	observation.Name = labels.name
	observation.Stage = labels.stage
	observation.Function = labels.function
	observation.Outcome = boundedOutcome(kind, observation.Outcome)

	return nonNegative(observation)
}

// nonNegative clamps every count and duration of an observation to zero. A
// Prometheus counter panics on a negative add, so Record applies it to every
// observation, whoever recorded it.
func nonNegative(observation Observation) Observation {
	observation.DurationMS = max(observation.DurationMS, 0)
	observation.FirstTokenMS = max(observation.FirstTokenMS, 0)
	observation.InputTokens = max(observation.InputTokens, 0)
	observation.OutputTokens = max(observation.OutputTokens, 0)
	observation.CacheReadTokens = max(observation.CacheReadTokens, 0)
	observation.CacheWriteTokens = max(observation.CacheWriteTokens, 0)
	observation.Retries = max(observation.Retries, 0)
	observation.Count = max(observation.Count, 0)
	observation.Bytes = max(observation.Bytes, 0)

	return observation
}

func workerReportable(kind ObservationKind) bool {
	//nolint:exhaustive // Every other kind is recorded by the controller.
	switch kind {
	case KindModel, KindTool, KindHook, KindJobStarted, KindJob,
		KindJobOutputDropped, KindEventDropped, KindWorkerSample:
		return true
	default:
		return false
	}
}

func boundedOutcome(kind ObservationKind, outcome string) string {
	switch outcome {
	case OutcomeSuccess, OutcomeError, OutcomeCancelled:
		return outcome
	}

	//nolint:exhaustive // Only these kinds carry an outcome label.
	switch kind {
	case KindModel, KindTool, KindHook, KindJob:
		return OutcomeError
	default:
		return ""
	}
}

func validUUID(value string) string {
	parsed, err := uuid.Parse(value)
	if err != nil {
		return ""
	}

	return parsed.String()
}

func boundedTime(at time.Time) time.Time {
	now := time.Now()
	if at.Before(now.Add(-maxObservationAge)) ||
		at.After(now.Add(maxObservationFuture)) {
		return now
	}

	return at
}
