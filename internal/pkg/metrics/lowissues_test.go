package metrics

import (
	"bytes"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func activeJobsGauge(t *testing.T, instance *Metrics) float64 {
	t.Helper()

	return metricForLabels(
		t, metricFamilies(t, instance), "peen_agent_jobs_active", nil,
	).GetGauge().GetValue()
}

func toolObservations(prefix string, count int) []Observation {
	observations := make([]Observation, 0, count)
	for index := range count {
		observations = append(observations, Observation{
			Kind:    KindTool,
			Name:    fmt.Sprintf("%s%d", prefix, index),
			Outcome: OutcomeSuccess,
		})
	}

	return observations
}

func TestOneWorkerCannotTakeTheWholeLabelPool(t *testing.T) {
	t.Parallel()

	collector := New()
	sink := &collectedSink{}
	collector.SetSink(sink.add)

	greedy := collector.NewWorkerIngest(uuid.New(), uuid.New())
	require.NoError(t, greedy.Ingest(t.Context(), WorkerReport{
		Observations: toolObservations("greedy", maxLabelSets),
	}))

	honest := collector.NewWorkerIngest(uuid.New(), uuid.New())
	require.NoError(t, honest.Ingest(t.Context(), WorkerReport{
		Observations: []Observation{{
			Kind: KindTool, Name: "readFile", Outcome: OutcomeSuccess,
		}},
	}))

	observations := sink.all()
	assert.Equal(t, "readFile", observations[len(observations)-1].Name)
}

func TestTheSharedLabelPoolStillHasAGlobalCap(t *testing.T) {
	t.Parallel()

	collector := New()
	sink := &collectedSink{}
	collector.SetSink(sink.add)

	for worker := range maxLabelSets/maxWorkerLabelSets + 1 {
		ingest := collector.NewWorkerIngest(uuid.New(), uuid.New())
		require.NoError(t, ingest.Ingest(t.Context(), WorkerReport{
			Observations: toolObservations(
				fmt.Sprintf("w%d-", worker), maxWorkerLabelSets,
			),
		}))
	}

	observations := sink.all()
	assert.Equal(t, overflowLabel, observations[len(observations)-1].Name)
}

func TestWorkerCannotPushTheActiveJobGaugeNegative(t *testing.T) {
	t.Parallel()

	fixture := newIngestFixture(t)

	require.NoError(t, fixture.ingest.Ingest(t.Context(), WorkerReport{
		Observations: []Observation{
			{Kind: KindJob, Name: "runCommand", Outcome: OutcomeSuccess},
			{Kind: KindJob, Name: "runCommand", Outcome: OutcomeSuccess},
		},
	}))
	assert.Zero(t, activeJobsGauge(t, fixture.collector))

	fixture.ingest.Close()
	assert.Zero(t, activeJobsGauge(t, fixture.collector))
}

func TestReportsAfterCloseDoNotMoveTheGauge(t *testing.T) {
	t.Parallel()

	fixture := newIngestFixture(t)
	fixture.ingest.Close()

	require.NoError(t, fixture.ingest.Ingest(t.Context(), WorkerReport{
		Observations: []Observation{{Kind: KindJobStarted}},
	}))

	assert.Zero(t, activeJobsGauge(t, fixture.collector))
	assert.Empty(t, fixture.sink.all())
}

func TestRecordClampsNegativeCountsInsteadOfPanicking(t *testing.T) {
	t.Parallel()

	collector := New()

	assert.NotPanics(t, func() {
		collector.Record(Observation{
			Kind:             KindModel,
			Name:             "model",
			Stage:            "turn",
			Function:         "call",
			Outcome:          OutcomeSuccess,
			InputTokens:      -5,
			OutputTokens:     -1,
			CacheReadTokens:  -2,
			CacheWriteTokens: -3,
			Retries:          -1,
		})
		collector.Record(Observation{Kind: KindCompaction, InputTokens: -4})
		collector.Record(Observation{
			Kind: KindJobOutputDropped, Name: "stdout", Count: -7,
		})
		collector.Record(Observation{
			Kind: KindEventDropped, Name: "pending", Count: -7,
		})
	})
}

type tableNamer interface{ TableName() string }

func TestEveryModelTableHasALabel(t *testing.T) {
	t.Parallel()

	for _, model := range []tableNamer{
		models.AgentRun{},
		models.AgentRunCompaction{},
		models.AgentRunEvent{},
		models.AgentRunMessage{},
		models.Compaction{},
		models.ContentBlob{},
		models.ContextSnapshot{},
		models.CronJob{},
		models.CronRun{},
		models.Event{},
		models.Execution{},
		models.ExecutionActivity{},
		models.ExecutionEvent{},
		models.ExecutionInboxMessage{},
		models.ExecutionTurnLease{},
		models.Job{},
		models.JobOutputLine{},
		models.JobSignalRequest{},
		models.Message{},
		models.MetricObservation{},
		models.ModelCall{},
		models.ModelRun{},
		models.PromptSnapshot{},
		models.Session{},
		models.SessionAgentSpaceDecision{},
		models.SessionNotice{},
		models.TelegramChat{},
		models.TelegramMessage{},
		models.Turn{},
		models.TurnOpeningNotice{},
		models.WorkerGeneration{},
	} {
		table := model.TableName()
		assert.Equal(t, table, boundedTable(table), table)
	}

	assert.Equal(t, unknownTable, boundedTable("not_a_table"))
	assert.Equal(t, unknownTable, boundedTable(""))
}

// The log lines are read from the process default logger, so this test is not
// parallel.
func TestWorkerLabelBudgetOverflowIsLoggedOncePerKind(t *testing.T) {
	var captured bytes.Buffer

	original := slog.Default()

	slog.SetDefault(slog.New(slog.NewJSONHandler(&captured, nil)))
	t.Cleanup(func() { slog.SetDefault(original) })

	fixture := newIngestFixture(t)

	require.NoError(t, fixture.ingest.Ingest(t.Context(), WorkerReport{
		Observations: toolObservations("tool", maxWorkerLabelSets),
	}))
	assert.Empty(t, captured.String(), "nothing is logged within the budget")

	require.NoError(t, fixture.ingest.Ingest(t.Context(), WorkerReport{
		Observations: toolObservations("extra", 20),
	}))

	models := make([]Observation, 0, maxWorkerLabelSets+3)
	for index := range maxWorkerLabelSets + 3 {
		models = append(models, modelObservation(
			fmt.Sprintf("model%d", index), "stage", "call",
		))
	}

	require.NoError(t, fixture.ingest.Ingest(t.Context(), WorkerReport{
		Observations: models,
	}))

	logged := captured.String()
	assert.Equal(t, 2, strings.Count(logged, "label_budget_exhausted"),
		"one line per kind, however many sets overflow")
	assert.Equal(t, 1, strings.Count(logged, `"kind":"tool"`))
	assert.Equal(t, 1, strings.Count(logged, `"kind":"model"`))
	assert.Contains(t, logged, fixture.sessionID.String())
}
