package metrics

import (
	"database/sql"
	"net/http"
	"testing"
	"time"

	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testModel        = "aigate/test-model"
	testRoute        = "/api/v1/messages"
	testStatusOK     = "200"
	testTool         = "readFile"
	testOperation    = "query"
	testFunction     = "run_provider"
	testStage        = "turn"
	testDuration     = time.Millisecond
	testInputTokens  = 12
	testOutputTokens = 34
)

func TestMetricsRecordsBoundedOperationFamilies(t *testing.T) {
	t.Parallel()

	instance := New()
	instance.HTTPStarted()
	instance.HTTPCompleted(
		http.MethodGet,
		testRoute,
		testStatusOK,
		OutcomeSuccess,
		testDuration,
	)
	instance.DatabaseCompleted(
		testOperation,
		"unrecognized_table",
		OutcomeError,
		testDuration,
	)
	instance.DatabasePool(sql.DBStats{OpenConnections: 2, InUse: 1, Idle: 1})
	ctx := t.Context()
	instance.ModelCompleted(ctx, ModelRequest{
		Stage:            testStage,
		Function:         testFunction,
		Model:            testModel,
		Outcome:          OutcomeSuccess,
		Duration:         testDuration,
		TimeToFirstToken: testDuration,
		InputTokens:      testInputTokens,
		OutputTokens:     testOutputTokens,
	})
	instance.ToolCompleted(ctx, testTool, OutcomeSuccess, testDuration)
	instance.JobStarted(ctx)
	instance.JobCompleted(ctx, "runCommand", OutcomeSuccess, testDuration)
	instance.JobOutputDropped(ctx, "stdout", 3)
	instance.EventDropped("pending")

	families := metricFamilies(t, instance)
	assert.Equal(
		t,
		float64(1),
		metricForLabels(t, families, "peen_http_requests_total", map[string]string{
			"service": service,
			"method":  http.MethodGet,
			"route":   testRoute,
			"status":  testStatusOK,
			"outcome": OutcomeSuccess,
		}).GetCounter().GetValue(),
	)
	assert.Equal(
		t,
		float64(1),
		metricForLabels(t, families, "peen_database_operation_errors_total", map[string]string{
			"service":   service,
			"operation": testOperation,
			"table":     unknownBuildValue,
			"outcome":   OutcomeError,
		}).GetCounter().GetValue(),
	)
	assert.Equal(
		t,
		float64(testInputTokens),
		metricForLabels(t, families, "peen_model_tokens_total", map[string]string{
			"service":  service,
			"stage":    testStage,
			"function": testFunction,
			"model":    testModel,
			"outcome":  OutcomeSuccess,
			"kind":     "input",
		}).GetCounter().GetValue(),
	)
	assert.Equal(
		t,
		float64(testOutputTokens),
		metricForLabels(t, families, "peen_model_tokens_total", map[string]string{
			"service":  service,
			"stage":    testStage,
			"function": testFunction,
			"model":    testModel,
			"outcome":  OutcomeSuccess,
			"kind":     "output",
		}).GetCounter().GetValue(),
	)
	assert.Equal(
		t,
		float64(0),
		metricForLabels(t, families, "peen_agent_jobs_active", nil).GetGauge().GetValue(),
	)
	assert.Equal(
		t,
		float64(3),
		metricForLabels(t, families, "peen_agent_job_output_dropped_lines_total", map[string]string{
			"service": service,
			"stream":  "stdout",
		}).GetCounter().GetValue(),
	)
	assert.Equal(
		t,
		float64(1),
		metricForLabels(t, families, "peen_events_dropped_total", map[string]string{
			"service": service,
			"reason":  "pending",
		}).GetCounter().GetValue(),
	)
}

// The method label comes from the client before authentication, so a client
// that sends many invented methods must not create a series for each. The
// standard methods keep their name and anything else is one other value.
func TestHTTPCompletedBoundsTheMethodLabel(t *testing.T) {
	t.Parallel()

	instance := New()

	standard := []string{
		http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut,
		http.MethodPatch, http.MethodDelete, http.MethodOptions,
	}
	invented := []string{"BREW", "get", "PROPFIND", "X-ANYTHING", ""}

	for _, method := range append(append([]string{}, standard...),
		invented...) {
		instance.HTTPCompleted(method, testRoute, testStatusOK,
			OutcomeSuccess, testDuration)
	}

	families := metricFamilies(t, instance)
	family, ok := families["peen_http_requests_total"]
	require.True(t, ok)

	seen := map[string]float64{}

	for _, metric := range family.Metric {
		for _, label := range metric.Label {
			if label.GetName() == labelMethod {
				seen[label.GetValue()] += metric.GetCounter().GetValue()
			}
		}
	}

	for _, method := range standard {
		assert.InDelta(t, 1, seen[method], 0, method)
	}

	assert.InDelta(t, float64(len(invented)), seen[otherHTTPMethod], 0)
	assert.Len(t, seen, len(standard)+1)
}

func metricFamilies(t *testing.T, instance *Metrics) map[string]*dto.MetricFamily {
	t.Helper()

	families, err := instance.Registry().Gather()
	require.NoError(t, err)

	byName := make(map[string]*dto.MetricFamily, len(families))
	for _, family := range families {
		byName[family.GetName()] = family
	}

	return byName
}

func metricForLabels(
	t *testing.T,
	families map[string]*dto.MetricFamily,
	name string,
	wantLabels map[string]string,
) *dto.Metric {
	t.Helper()

	family, ok := families[name]
	require.True(t, ok, "missing metric family %q", name)

	for _, metric := range family.Metric {
		if labelsMatch(metric.Label, wantLabels) {
			return metric
		}
	}

	require.Failf(t, "missing labeled metric", "%s %v", name, wantLabels)

	return nil
}

func labelsMatch(labels []*dto.LabelPair, want map[string]string) bool {
	if len(labels) != len(want) {
		return false
	}

	for _, label := range labels {
		if want[label.GetName()] != label.GetValue() {
			return false
		}
	}

	return true
}
