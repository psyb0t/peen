package peen

import (
	"context"
	"time"

	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/peen/internal/pkg/agent"
	"github.com/psyb0t/peen/internal/pkg/retention"
)

const (
	// defaultExecutionRetention mirrors PEEN_EXECUTION_RETENTION's
	// deployment default.
	defaultExecutionRetention = 720 * time.Hour
	// defaultRetentionInterval mirrors PEEN_RETENTION_INTERVAL's deployment
	// default.
	defaultRetentionInterval = time.Hour
)

// retentionSettings maps the options onto the runner's. A negative
// ExecutionRetention keeps every execution, which the runner takes as zero.
func retentionSettings(options Options) (time.Duration, time.Duration) {
	executionRetention := options.ExecutionRetention

	switch {
	case executionRetention == 0:
		executionRetention = defaultExecutionRetention
	case executionRetention < 0:
		executionRetention = 0
	}

	interval := options.RetentionInterval
	if interval == 0 {
		interval = defaultRetentionInterval
	}

	return executionRetention, interval
}

// startRetention starts the retention runner over a file-backed store. A
// runtime with an in-memory store or DisableRetention runs none and returns
// nil.
func startRetention(
	options Options,
	assembled *agent.Assembled,
	configuration *embeddingConfiguration,
) (*retention.Runner, error) {
	if options.InMemoryStore || options.DisableRetention {
		//nolint:nilnil // No runner is a valid, non-error outcome.
		return nil, nil
	}

	operations, err := retention.NewOperations(
		assembled.Handle, assembled.Store)
	if err != nil {
		return nil, ctxerrors.Wrap(err, "build retention operations")
	}

	executionRetention, interval := retentionSettings(options)

	runner, err := retention.NewRunner(retention.RunnerOptions{
		Operations: operations,
		Retention:  executionRetention,
		Interval:   interval,
		Logger:     configuration.telemetry.logger,
		Metrics:    configuration.telemetry.metrics,
	})
	if err != nil {
		return nil, ctxerrors.Wrap(err, "create retention runner")
	}

	runner.Start(context.Background())

	return runner, nil
}

// stopRetention waits for the runner to end. It is safe on a runtime that has
// none, and when called more than once.
func (r *Runtime) stopRetention() {
	if r.retention == nil {
		return
	}

	r.retention.Stop()
}
