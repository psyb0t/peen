package agent

import (
	"context"

	"github.com/google/uuid"
	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/peen/internal/pkg/db"
	"github.com/psyb0t/peen/internal/pkg/harness"
	"github.com/psyb0t/peen/internal/pkg/runtimecontext"
	"github.com/psyb0t/peen/internal/pkg/session"
)

const (
	reasonInterruptedTurnsRecovered     = "interrupted_turns_recovered"
	reasonInterruptedAgentRunsRecovered = "interrupted_agent_runs_recovered"
	reasonInterruptedJobsRecovered      = "interrupted_jobs_recovered"
	reasonInterruptedModelRunsRecovered = "interrupted_model_runs_recovered"
	reasonCrashedExecutionsPaused       = "crashed_executions_paused"
)

// Assembled is one wired runtime and the resources whose lifetime it shares.
//
// The caller owns closing Handle. Store is returned because a service needs it
// for lifecycle work the runtime does not expose.
type Assembled struct {
	Runtime        *Runtime
	Store          *session.Store
	Handle         *db.Handle
	runtimeOptions RuntimeOptions
}

// AssembleOptions builds a runtime over one configuration directory.
type AssembleOptions struct {
	InMemoryStore bool
	// Runtime carries the tuning and the model resolver. Store and Resolver
	// are filled in by Assemble, so a caller leaves them zero.
	Runtime RuntimeOptions

	// StateDirectory is where SQLite lives. It is required and deliberately
	// separate from Runtime.ConfigDirectory, which is the harness directory a
	// Docker worker receives read-only: durable state inside that directory
	// would travel into every worker along with it.
	//
	// A direct pkg/peen runtime owns both and passes its one directory here,
	// because it has no worker to hand a mount to.
	StateDirectory string

	// HarnessLimits bounds filesystem-derived context. Zero fields take the
	// harness package defaults.
	HarnessLimits harness.Limits

	// HarnessOptions adjusts the harness resolver, for example to disable
	// core skills and agents.
	HarnessOptions []harness.ResolverOption

	// StoreOptions carries the store's own bounds and its clock and ID seams.
	StoreOptions session.Options

	// ResumeAfterCrash lets work a previous process left unfinished continue
	// by itself. False, the default, pauses it until a turn resumes it.
	ResumeAfterCrash bool
}

// Assemble opens the durable store, settles anything a previous process left
// running, and wires one runtime over both.
//
// This exists because there are two callers, the HTTP service and the public
// facade, and they had each grown their own copy of this sequence. Two
// construction paths for one runtime is how a setting gets wired in one place
// and forgotten in the other, which is the shape of most of the defects this
// project has had. Anything that must be true of every runtime, such as
// recovering interrupted turns before serving, belongs here so neither caller
// can omit it.
//
// The model resolver is deliberately NOT built here: a service discovers
// models from configured providers, and an embedding Go program supplies its
// own clients. That difference is real, so it stays with the callers.
func Assemble(
	ctx context.Context,
	options AssembleOptions,
) (*Assembled, error) {
	ctx = runtimecontext.WithLogger(ctx, options.Runtime.Logger)
	if options.StateDirectory == "" && !options.InMemoryStore {
		return nil, ctxerrors.Wrap(
			commerr.ErrRequiredFieldNotSet,
			"assemble requires a state directory for durable storage",
		)
	}

	resolver, err := harness.NewResolver(
		options.Runtime.ConfigDirectory,
		options.HarnessLimits,
		options.HarnessOptions...,
	)
	if err != nil {
		return nil, ctxerrors.Wrap(err, "create harness resolver")
	}

	// Checked before the database opens so a misnamed root agent fails startup
	// without touching durable state.
	if err := resolver.CheckRootAgent(options.Runtime.RootAgent); err != nil {
		return nil, ctxerrors.Wrap(err, "resolve the configured root agent")
	}

	handle, err := db.Open(ctx, db.Config{
		Directory: options.StateDirectory,
		InMemory:  options.InMemoryStore,
		Metrics:   options.Runtime.Metrics,
	})
	if err != nil {
		return nil, ctxerrors.Wrap(err, "open durable state")
	}

	workflows, err := db.OpenWorkflowStorage(ctx, db.Config{
		Directory:    options.StateDirectory,
		InMemory:     options.InMemoryStore,
		Metrics:      options.Runtime.Metrics,
		ContentBlobs: handle.ContentBlobs(),
	})
	if err != nil {
		return nil, closeHandleAfter(ctx, handle,
			ctxerrors.Wrap(err, "open durable workflows"))
	}

	handle.Workflows = workflows

	assembled, err := assembleOver(ctx, handle, resolver, options)
	if err != nil {
		return nil, closeHandleAfter(ctx, handle, err)
	}

	return assembled, nil
}

func assembleOver(
	ctx context.Context,
	handle *db.Handle,
	resolver harness.Resolver,
	options AssembleOptions,
) (*Assembled, error) {
	store, err := session.NewStore(handle, options.StoreOptions)
	if err != nil {
		return nil, ctxerrors.Wrap(err, "create session store")
	}

	err = recoverCrashedWork(ctx, store, options.ResumeAfterCrash)
	if err != nil {
		return nil, err
	}

	runtimeOptions := options.Runtime
	runtimeOptions.Store = store
	runtimeOptions.ResumeAfterCrash = options.ResumeAfterCrash

	runtimeOptions.Resolver = resolver
	if runtimeOptions.VirtualFilesystem {
		opened, err := store.OpenWorkspaceIdentity(ctx,
			runtimeOptions.DefaultWorkspace, session.OpenSessionOptions{
				RootAgent: runtimeOptions.RootAgent,
				ModelID:   runtimeOptions.DefaultModel,
			})
		if err != nil {
			return nil, ctxerrors.Wrap(err, "open virtual workspace")
		}

		runtimeOptions.StartupSessionID = opened.Session.ID
	}

	runtime, err := NewRuntime(ctx, runtimeOptions)
	if err != nil {
		return nil, ctxerrors.Wrap(err, "create agent runtime")
	}

	return &Assembled{
		Runtime:        runtime,
		Store:          store,
		Handle:         handle,
		runtimeOptions: runtimeOptions,
	}, nil
}

// recoverCrashedWork settles what a previous process left running. Unless
// resumeAfterCrash is set, its unfinished executions stay paused until a
// turn resumes them.
func recoverCrashedWork(
	ctx context.Context,
	store *session.Store,
	resumeAfterCrash bool,
) error {
	if err := recoverInterruptedTurns(ctx, store); err != nil {
		return err
	}

	if err := recoverInterruptedAgentRuns(ctx, store); err != nil {
		return err
	}

	if err := recoverInterruptedJobs(ctx, store); err != nil {
		return err
	}

	if err := recoverInterruptedModelRuns(ctx, store); err != nil {
		return err
	}

	if resumeAfterCrash {
		return nil
	}

	return pauseCrashedExecutions(ctx, store)
}

// recoverInterruptedTurns settles turns a previous process left running.
//
// This has to happen before the first request. A turn still marked running
// holds its session's lease against a lease map that starts empty after a
// restart, so nothing else would stop a second turn being acquired for a
// session that already has an orphaned one.
func recoverInterruptedTurns(ctx context.Context, store *session.Store) error {
	recovered, err := store.RecoverInterrupted(ctx)
	if err != nil {
		return ctxerrors.Wrap(err, "recover interrupted turns")
	}

	if recovered == 0 {
		return nil
	}

	runtimecontext.Logger(ctx).Warn(
		"marked turns left running by a previous process as interrupted",
		"reason", reasonInterruptedTurnsRecovered,
		"turn_count", recovered,
	)

	return nil
}

// pauseCrashedExecutions pauses the work a previous process left running, so
// the first worker to start does not continue it unasked.
func pauseCrashedExecutions(ctx context.Context, store *session.Store) error {
	paused, err := store.PauseUnfinishedExecutions(ctx, uuid.Nil)
	if err != nil {
		return ctxerrors.Wrap(err, "pause crashed executions")
	}

	if paused == 0 {
		return nil
	}

	runtimecontext.Logger(ctx).Warn(
		"paused work left running by a previous process",
		"reason", reasonCrashedExecutionsPaused,
		"execution_count", paused,
	)

	return nil
}

func recoverInterruptedAgentRuns(
	ctx context.Context,
	store *session.Store,
) error {
	recovered, err := store.RecoverInterruptedAgentRuns(ctx)
	if err != nil {
		return ctxerrors.Wrap(err, "recover interrupted agent runs")
	}

	if recovered == 0 {
		return nil
	}

	runtimecontext.Logger(ctx).Warn(
		"marked child agents left running by a previous process as "+
			"interrupted",
		"reason", reasonInterruptedAgentRunsRecovered,
		"agent_run_count", recovered,
	)

	return nil
}

func recoverInterruptedJobs(ctx context.Context, store *session.Store) error {
	recovered, err := store.RecoverInterruptedJobs(ctx)
	if err != nil {
		return ctxerrors.Wrap(err, "recover interrupted jobs")
	}

	if recovered == 0 {
		return nil
	}

	runtimecontext.Logger(ctx).Warn(
		"marked jobs left running by a previous process as interrupted",
		"reason", reasonInterruptedJobsRecovered,
		"job_count", recovered,
	)

	return nil
}

func recoverInterruptedModelRuns(
	ctx context.Context,
	store *session.Store,
) error {
	recovered, err := store.RecoverInterruptedModelRuns(ctx)
	if err != nil {
		return ctxerrors.Wrap(err, "recover interrupted model runs")
	}

	if recovered == 0 {
		return nil
	}

	runtimecontext.Logger(ctx).Warn(
		"marked model work left running by a previous process as "+
			"interrupted",
		"reason", reasonInterruptedModelRunsRecovered,
		"model_run_count", recovered,
	)

	return nil
}

// closeHandleAfter releases the database when assembly failed. A close
// failure is only logged, so the caller gets the error that failed assembly.
func closeHandleAfter(
	ctx context.Context,
	handle *db.Handle,
	cause error,
) error {
	if err := handle.Close(); err != nil {
		runtimecontext.Logger(ctx).Error(
			"closing durable state after a failed assembly failed",
			"err", err,
		)
	}

	return cause
}
