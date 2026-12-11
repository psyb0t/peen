package client

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/ctxscope"
)

const (
	// controlLockFile serializes the start attempt. Two clients that find no
	// controller must not both start one.
	controlLockFile = "control.lock"
	controlLockMode = 0o600

	// controlStateMode keeps the control state directory private to its owner.
	// The lock sits beside the database, so it inherits the same audience.
	controlStateMode = 0o750

	// runCommand is the persistent control-service command. A client starts
	// the same command an operator would, so there is never a second
	// supervisor: `peen run` is the supervisor.
	runCommand = "run"

	readinessPollInterval = 50 * time.Millisecond

	// startLockPollInterval is the wait between attempts to take a start
	// lock another command holds.
	startLockPollInterval = 50 * time.Millisecond

	// controllerLogFile receives the started controller's output, so a
	// controller that refuses to start can say why. A start truncates it.
	controllerLogFile = "controller.log"
	controllerLogMode = 0o600

	// controllerLogTailBytes bounds how much of that output an error quotes.
	controllerLogTailBytes = 2048
)

// LaunchOptions configures the discovery and auto-start sequence.
type LaunchOptions struct {
	// StateDirectory holds the controller's start lock. It is PEEN_STATE_DIR,
	// never the configuration directory visible to every worker.
	StateDirectory string

	// ReadyTimeout bounds the wait for a started controller to answer.
	ReadyTimeout time.Duration

	// Executable overrides the binary a start runs. Empty uses this process's
	// own executable, which is how `peen session open` starts `peen run`.
	Executable string

	// StartController overrides process launch. Tests supply their own.
	StartController func(ctx context.Context, executable string) error
}

// EnsureRunning connects to the local controller, starting one when none is
// listening.
//
// The sequence is the documented one, and the lock is what makes it safe:
//
//  1. try the configured endpoint;
//  2. take the start lock;
//  3. re-check the endpoint while holding it;
//  4. start the controller only if it is still absent;
//  5. wait for readiness.
//
// Step 3 is why two clients racing to start a controller produce one: the
// loser re-checks after the winner has already started it.
func (c *Client) EnsureRunning(
	ctx context.Context,
	options LaunchOptions,
) error {
	if c.Reachable(ctx) {
		return nil
	}

	if options.StateDirectory == "" {
		return ctxerrors.Wrap(
			commerr.ErrRequiredFieldNotSet,
			"control state directory",
		)
	}

	if options.ReadyTimeout <= 0 {
		return ctxerrors.Wrap(
			commerr.ErrValidationFailed,
			"control readiness timeout must be positive",
		)
	}

	release, err := acquireStartLock(ctx, options.StateDirectory)
	if err != nil {
		return err
	}

	defer release(ctx)

	// Re-check under the lock. Another client may have started the controller
	// between the first probe and this one.
	if c.Reachable(ctx) {
		return nil
	}

	executable, err := options.executable()
	if err != nil {
		return err
	}

	var launched *controllerProcess

	start := options.starter(&launched)

	ctxscope.GetLogger(ctx).Info(
		"starting the local controller",
		"reason", "no_controller_listening",
	)

	if err := start(ctx, executable); err != nil {
		return ctxerrors.Wrap(err, "start the local controller")
	}

	return c.awaitReady(ctx, options.ReadyTimeout, launched)
}

// executable is the binary a start runs: the override, or this process's own.
func (o LaunchOptions) executable() (string, error) {
	if o.Executable != "" {
		return o.Executable, nil
	}

	path, err := os.Executable()
	if err != nil {
		return "", ctxerrors.Wrap(err, "resolve the peen executable")
	}

	return path, nil
}

// starter is the function that starts the controller: StartController when
// set, otherwise the detached process launch, which records the process it
// started in launched so the readiness wait can watch it.
func (o LaunchOptions) starter(
	launched **controllerProcess,
) func(context.Context, string) error {
	if o.StartController != nil {
		return o.StartController
	}

	return func(_ context.Context, binary string) error {
		process, err := startControllerProcess(binary, o.StateDirectory)
		if err != nil {
			return err
		}

		*launched = process

		return nil
	}
}

// awaitReady polls until the controller answers or the deadline passes. When
// the caller started the controller process itself, a process that exits
// first ends the wait at once with its output, and a timeout names the file
// that output goes to.
func (c *Client) awaitReady(
	ctx context.Context,
	timeout time.Duration,
	launched *controllerProcess,
) error {
	var exited <-chan error
	if launched != nil {
		exited = launched.exited
	}

	readyCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	ticker := time.NewTicker(readinessPollInterval)
	defer ticker.Stop()

	for {
		if c.Reachable(readyCtx) {
			return nil
		}

		select {
		case <-ticker.C:
		case waitErr := <-exited:
			if c.Reachable(readyCtx) {
				return nil
			}

			return launched.exitError(waitErr)
		case <-readyCtx.Done():
			if launched != nil {
				return ctxerrors.Wrapf(
					readyCtx.Err(),
					"wait for the local controller to become ready (its output is in %s)", //nolint:lll // One operator-facing sentence.
					launched.logPath,
				)
			}

			return ctxerrors.Wrap(
				readyCtx.Err(),
				"wait for the local controller to become ready",
			)
		}
	}
}

// controllerProcess is a controller this client started. The controller owns
// its lifetime, so the client only watches for it ending while it waits for
// readiness.
type controllerProcess struct {
	exited  chan error
	logPath string
}

// exitError reports a controller that ended before it answered, quoting the
// end of its output, which is where a refusal to start says why.
func (p *controllerProcess) exitError(waitErr error) error {
	cause := waitErr
	if cause == nil {
		cause = commerr.ErrTerminated
	}

	tail := ""

	data, err := os.ReadFile(p.logPath)
	if err == nil {
		if len(data) > controllerLogTailBytes {
			data = data[len(data)-controllerLogTailBytes:]
		}

		tail = strings.TrimSpace(string(data))
	}

	return ctxerrors.Wrapf(
		cause,
		"the local controller exited before it became ready (output in %s): %s", //nolint:lll // One operator-facing sentence.
		p.logPath, tail,
	)
}

// startControllerProcess launches `peen run` detached from this command, so
// the controller outlives the CLI invocation that started it. Its output goes
// to a file in the state directory, because a pipe would break when this
// command exits.
func startControllerProcess(
	executable, stateDirectory string,
) (*controllerProcess, error) {
	logPath := filepath.Join(stateDirectory, controllerLogFile)

	logFile, err := os.OpenFile(
		logPath,
		os.O_CREATE|os.O_WRONLY|os.O_TRUNC,
		controllerLogMode,
	)
	if err != nil {
		return nil, ctxerrors.Wrap(err, "open the controller log")
	}

	// The command deliberately does not inherit this process's context: a
	// controller must not die when the command that started it returns.
	command := exec.Command(executable, runCommand) //nolint:noctx // See above.
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	command.Stdout = logFile
	command.Stderr = logFile

	startErr := command.Start()

	// The child holds its own copy of the descriptor.
	if closeErr := logFile.Close(); closeErr != nil && startErr == nil {
		startErr = closeErr
	}

	if startErr != nil {
		return nil, ctxerrors.Wrap(startErr, "launch the controller process")
	}

	process := &controllerProcess{
		exited:  make(chan error, 1),
		logPath: logPath,
	}

	// Waiting reaps the child when it ends and tells the readiness wait that
	// it ended. The controller owns its own lifetime from here.
	go func() { process.exited <- command.Wait() }()

	return process, nil
}

// flockWithContext takes the exclusive lock without blocking in the kernel,
// so a wait for a lock another command holds ends with the context.
func flockWithContext(ctx context.Context, file *os.File) error {
	for {
		err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return nil
		}

		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return ctxerrors.Wrap(err, "lock the control start lock")
		}

		select {
		case <-ctx.Done():
			return ctxerrors.Wrap(ctx.Err(), "wait for the control start lock")
		case <-time.After(startLockPollInterval):
		}
	}
}

// acquireStartLock takes an exclusive advisory lock on the control lock file
// and returns the release function.
func acquireStartLock(
	ctx context.Context,
	stateDirectory string,
) (func(context.Context), error) {
	if err := os.MkdirAll(stateDirectory, controlStateMode); err != nil {
		return nil, ctxerrors.Wrap(err, "create the control state directory")
	}

	path := filepath.Join(stateDirectory, controlLockFile)

	file, err := os.OpenFile(
		path,
		os.O_CREATE|os.O_RDWR,
		controlLockMode,
	)
	if err != nil {
		return nil, ctxerrors.Wrap(err, "open the control start lock")
	}

	if err := flockWithContext(ctx, file); err != nil {
		if closeErr := file.Close(); closeErr != nil {
			return nil, ctxerrors.Wrap(
				closeErr,
				"close the control start lock after a failed lock",
			)
		}

		return nil, ctxerrors.Wrap(err, "take the control start lock")
	}

	return func(ctx context.Context) {
		logger := ctxscope.GetLogger(ctx)

		if err := syscall.Flock(
			int(file.Fd()),
			syscall.LOCK_UN,
		); err != nil {
			logger.Warn("releasing the control start lock failed", "err", err)
		}

		if err := file.Close(); err != nil {
			logger.Warn("closing the control start lock failed", "err", err)
		}
	}, nil
}
