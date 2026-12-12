package metrics

import "github.com/prometheus/client_golang/prometheus"

const subsystemRetention = "retention"

// The kinds RetentionRemoved counts. Each names one kind of item a retention
// pass removed or rewrote.
const (
	// RetentionKindTurnDelta is a streamed frame row of an ended turn.
	RetentionKindTurnDelta = "turnDelta"
	// RetentionKindAgentRunDelta is a streamed fragment row of an ended child
	// agent run.
	RetentionKindAgentRunDelta = "agentRunDelta"
	// RetentionKindExecution is an execution whose step data was removed.
	RetentionKindExecution = "execution"
	// RetentionKindWorkflowExecution is a go-workflows execution removed.
	RetentionKindWorkflowExecution = "workflowExecution"
	// RetentionKindActivity is an execution activity row.
	RetentionKindActivity = "activity"
	// RetentionKindEvent is an execution event row.
	RetentionKindEvent = "event"
	// RetentionKindRecompactedRow is a row rewritten with the current
	// compactor.
	RetentionKindRecompactedRow = "recompactedRow"
	// RetentionKindContentBlob is an unreferenced content blob.
	RetentionKindContentBlob = "contentBlob"
	// RetentionKindVacuumPage is a free page returned to the file system.
	RetentionKindVacuumPage = "vacuumPage"

	otherRetentionKind = "other"
)

func newRetentionRemoved() *prometheus.CounterVec {
	return prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace,
		Subsystem: subsystemRetention,
		Name:      "removed_total",
		Help:      "Items a retention pass removed or rewrote, by kind.",
	}, []string{labelService, labelKind})
}

// RetentionRemoved counts items a retention pass removed or rewrote. kind is
// one of the RetentionKind constants, and any other value is counted as
// other, so the label stays a closed set.
func (m *Metrics) RetentionRemoved(kind string, count int64) {
	if m == nil || count <= 0 {
		return
	}

	m.retentionRemoved.WithLabelValues(service, boundedRetentionKind(kind)).
		Add(float64(count))
}

func boundedRetentionKind(kind string) string {
	switch kind {
	case RetentionKindTurnDelta, RetentionKindAgentRunDelta,
		RetentionKindExecution,
		RetentionKindWorkflowExecution, RetentionKindActivity,
		RetentionKindEvent, RetentionKindRecompactedRow,
		RetentionKindContentBlob, RetentionKindVacuumPage:
		return kind
	default:
		return otherRetentionKind
	}
}
