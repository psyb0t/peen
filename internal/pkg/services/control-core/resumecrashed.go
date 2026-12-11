package controlcore

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxscope"
	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/psyb0t/peen/internal/pkg/worker/protocol"
)

// unfinishedSessionLister lists the sessions whose work a dead process left
// running.
type unfinishedSessionLister interface {
	ListSessionsWithUnfinishedExecutions(
		ctx context.Context,
	) ([]*models.Session, error)
}

// sessionWorkerEnsurer starts a session's worker when it has none.
type sessionWorkerEnsurer interface {
	EnsureSessionWorker(
		ctx context.Context,
		sessionID uuid.UUID,
		workspace string,
		agentSpaceName string,
	) (*protocol.Worker, error)
}

// resumeCrashedSessions starts a worker for every session that has unfinished
// executions. A worker restores its session's admitted executions when it
// starts, so this is all it takes for work a crash interrupted to continue
// without a client sending anything. A failure is logged and does not stop the
// other sessions.
func resumeCrashedSessions(
	ctx context.Context,
	lister unfinishedSessionLister,
	workers sessionWorkerEnsurer,
) error {
	logger := ctxscope.GetLogger(ctx)

	sessions, err := lister.ListSessionsWithUnfinishedExecutions(ctx)
	if err != nil {
		return ctxerrors.Wrap(err, "list sessions with unfinished work")
	}

	for _, stored := range sessions {
		if err := ctx.Err(); err != nil {
			return ctxerrors.Wrap(err, "resume crashed work")
		}

		if _, err := workers.EnsureSessionWorker(
			ctx, stored.ID, stored.Workspace, stored.AgentSpace,
		); err != nil {
			logger.Warn(
				"starting a worker to resume crashed work failed",
				"reason", "crash_resume_worker_failed",
				"session_id", stored.ID.String(),
				"err", err,
			)

			continue
		}

		logger.Info(
			"worker started to resume crashed work",
			"session_id", stored.ID.String(),
		)
	}

	return nil
}

// startCrashResume runs resumeCrashedSessions off the startup path, so a slow
// worker launch never delays readiness. It does nothing unless the deployment
// resumes work after a crash. The returned channel closes when the goroutine
// has ended, so shutdown can wait for it before it stops workers.
func startCrashResume(
	ctx context.Context,
	isEnabled bool,
	lister unfinishedSessionLister,
	workers sessionWorkerEnsurer,
) <-chan struct{} {
	done := make(chan struct{})

	if !isEnabled {
		close(done)

		return done
	}

	go func() {
		defer close(done)

		if err := resumeCrashedSessions(ctx, lister, workers); err != nil {
			ctxscope.GetLogger(ctx).Warn(
				"resuming crashed work failed",
				"reason", "crash_resume_failed",
				"err", err,
			)
		}
	}()

	return done
}

// awaitCrashResume waits for startCrashResume's goroutine to end, so a launch
// in flight cannot finish after the workers were stopped or the store closed.
// A launch that outlasts the timeout is logged and shutdown goes on.
func awaitCrashResume(
	ctx context.Context,
	done <-chan struct{},
	timeout time.Duration,
) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case <-done:
	case <-timer.C:
		ctxscope.GetLogger(ctx).Warn(
			"crash resume is still launching a worker, closing anyway",
			"reason", "crash_resume_drain_timeout",
		)
	}
}
