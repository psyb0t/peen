package metrics

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func retentionKinds(
	t *testing.T,
	registry *prometheus.Registry,
) map[string]float64 {
	t.Helper()

	families, err := registry.Gather()
	require.NoError(t, err)

	kinds := map[string]float64{}

	for _, family := range families {
		if family.GetName() != "peen_retention_removed_total" {
			continue
		}

		for _, metric := range family.GetMetric() {
			labels := map[string]string{}

			for _, label := range metric.GetLabel() {
				labels[label.GetName()] = label.GetValue()
			}

			assert.Equal(t, service, labels[labelService])

			kinds[labels[labelKind]] = metric.GetCounter().GetValue()
		}
	}

	return kinds
}

func TestRetentionRemovedCountsEachKind(t *testing.T) {
	t.Parallel()

	instance := New()

	instance.RetentionRemoved(RetentionKindTurnDelta, 3)
	instance.RetentionRemoved(RetentionKindTurnDelta, 4)
	instance.RetentionRemoved(RetentionKindAgentRunDelta, 10)
	instance.RetentionRemoved(RetentionKindExecution, 1)
	instance.RetentionRemoved(RetentionKindWorkflowExecution, 2)
	instance.RetentionRemoved(RetentionKindActivity, 5)
	instance.RetentionRemoved(RetentionKindEvent, 6)
	instance.RetentionRemoved(RetentionKindRecompactedRow, 7)
	instance.RetentionRemoved(RetentionKindContentBlob, 8)
	instance.RetentionRemoved(RetentionKindVacuumPage, 9)

	assert.Equal(t, map[string]float64{
		"turnDelta":         7,
		"agentRunDelta":     10,
		"execution":         1,
		"workflowExecution": 2,
		"activity":          5,
		"event":             6,
		"recompactedRow":    7,
		"contentBlob":       8,
		"vacuumPage":        9,
	}, retentionKinds(t, instance.Registry()))
}

func TestRetentionRemovedKeepsTheKindLabelBounded(t *testing.T) {
	t.Parallel()

	instance := New()

	instance.RetentionRemoved("a kind a caller made up", 2)
	instance.RetentionRemoved("another invented kind", 3)

	assert.Equal(t, map[string]float64{"other": 5},
		retentionKinds(t, instance.Registry()))
}

func TestRetentionRemovedIgnoresZeroNegativeAndNilReceiver(t *testing.T) {
	t.Parallel()

	instance := New()

	instance.RetentionRemoved(RetentionKindExecution, 0)
	instance.RetentionRemoved(RetentionKindExecution, -4)

	var missing *Metrics

	missing.RetentionRemoved(RetentionKindExecution, 1)

	assert.Empty(t, retentionKinds(t, instance.Registry()))
}

func TestRetentionCounterReachesAnEmbeddingRegistry(t *testing.T) {
	t.Parallel()

	instance := New()
	embedding := prometheus.NewRegistry()
	require.NoError(t, embedding.Register(instance))

	instance.RetentionRemoved(RetentionKindContentBlob, 2)

	assert.Equal(t, map[string]float64{"contentBlob": 2},
		retentionKinds(t, embedding))
}
