package controlcore

import (
	"context"

	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxscope"
	"github.com/psyb0t/peen/internal/pkg/agent"
	peenconfig "github.com/psyb0t/peen/internal/pkg/config"
	"github.com/psyb0t/peen/internal/pkg/db"
	"github.com/psyb0t/peen/internal/pkg/metrics"
	"github.com/psyb0t/peen/internal/pkg/retention"
)

const (
	databaseFileSessions  = "sessions"
	databaseFileWorkflows = "workflows"
	databaseFileMetrics   = "metrics"
)

// startRetention starts the runner that prunes, recompacts, sweeps and
// vacuums the state files on PEEN_RETENTION_INTERVAL. It runs on the service
// context, and closeCore stops it before SQLite closes.
func startRetention(
	ctx context.Context,
	config peenconfig.Config,
	assembled *agent.Assembled,
	metricRegistry *metrics.Metrics,
) (*retention.Runner, error) {
	operations, err := retention.NewOperations(
		assembled.Handle, assembled.Store)
	if err != nil {
		return nil, ctxerrors.Wrap(err, "build retention operations")
	}

	runner, err := retention.NewRunner(retention.RunnerOptions{
		Operations: operations,
		Retention:  config.ExecutionRetention,
		Interval:   config.RetentionInterval,
		Metrics:    metricRegistry,
	})
	if err != nil {
		return nil, ctxerrors.Wrap(err, "create retention runner")
	}

	runner.Start(ctx)

	ctxscope.GetLogger(ctx).Info("retention runner started",
		"execution_retention", config.ExecutionRetention.String(),
		"interval", config.RetentionInterval.String(),
		"first_pass_in", runner.FirstPassDelay().String())

	return runner, nil
}

// stopRetention waits for the runner to end, so no pass touches SQLite after
// it closes. A controller that never started one has nothing to stop.
func (s *ControlCore) stopRetention() {
	if s.retentionRunner == nil {
		return
	}

	s.retentionRunner.Stop()
}

// convertOnStart converts the controller's SQLite files to incremental auto
// vacuum before the controller serves, when PEEN_VACUUM_ON_START is set. A
// VACUUM that fails stops startup. metrics.db is converted through its own
// short-lived connection, because the metrics store opens it later.
func convertOnStart(
	ctx context.Context,
	config peenconfig.Config,
	handle *db.Handle,
) error {
	if !config.VacuumOnStart {
		return nil
	}

	files := db.DatabaseFiles(config.StateDirectory)

	targets := []retention.ConvertTarget{{
		Name:     databaseFileSessions,
		Path:     files[databaseFileSessions],
		Database: handle.SQLDB(),
	}}

	if handle.Workflows != nil {
		targets = append(targets, retention.ConvertTarget{
			Name:     databaseFileWorkflows,
			Path:     files[databaseFileWorkflows],
			Database: handle.Workflows.SQLDB(),
		})
	}

	if err := retention.ConvertOnStart(ctx, targets); err != nil {
		return ctxerrors.Wrap(err, "convert state files")
	}

	return convertMetricsOnStart(ctx, config, files[databaseFileMetrics])
}

func convertMetricsOnStart(
	ctx context.Context,
	config peenconfig.Config,
	path string,
) error {
	storage, err := db.OpenMetricsStorage(
		ctx, db.Config{Directory: config.StateDirectory})
	if err != nil {
		ctxscope.GetLogger(ctx).Warn(
			"metrics.db left as it is, it could not be opened",
			"reason", "metrics_storage_unavailable",
			"err", err,
		)

		return nil
	}

	convertErr := retention.ConvertOnStart(ctx, []retention.ConvertTarget{{
		Name:     databaseFileMetrics,
		Path:     path,
		Database: storage.SQLDB(),
	}})
	closeErr := storage.Close()

	if convertErr != nil {
		return ctxerrors.Wrap(convertErr, "convert metrics state file")
	}

	if closeErr != nil {
		return ctxerrors.Wrap(closeErr, "close converted metrics storage")
	}

	return nil
}
