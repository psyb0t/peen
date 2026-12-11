package main

import (
	"os"
	"time"

	"github.com/psyb0t/peen/internal/pkg/control"
	"github.com/psyb0t/peen/internal/pkg/worker/supervisor"
)

// runnerShutdownTimeoutEnv is the Servicepack runner's setting for how long
// shutdown may take before the process exits anyway.
const runnerShutdownTimeoutEnv = "RUNNER_SHUTDOWNTIMEOUT"

// commandArgumentIndex is where the command name sits in os.Args.
const commandArgumentIndex = 1

// controllerShutdownTimeout is the runner deadline Peen uses when the
// operator sets none. The runner's own default of 10 seconds is shorter than
// one worker's graceful stop, so shutdown could exit with workers still
// running and SQLite still open. Workers stop concurrently, so the deadline
// covers the dependent drain, the slowest single worker stop, and time to
// close the database.
const controllerShutdownTimeout = control.DependentDrainTimeout +
	supervisor.DefaultStopTimeout + 10*time.Second

// applyRunnerShutdownDefault sets the runner's shutdown deadline to
// controllerShutdownTimeout unless the operator set the variable, even to an
// empty value.
func applyRunnerShutdownDefault() {
	if _, set := os.LookupEnv(runnerShutdownTimeoutEnv); set {
		return
	}

	// Setenv fails only for a key with "=" or a NUL byte, which this
	// constant does not have.
	_ = os.Setenv(runnerShutdownTimeoutEnv,
		controllerShutdownTimeout.String())
}

// This file is project-owned. Servicepack never replaces it.
// Use this init() to set up custom slog handlers, global config,
// or anything else that needs to run before the app starts.
//
// Example, adding a custom slog handler:
//
//	func init() {
//		slogconf.AddSink(myCustomHandler)
//	}

// productName is what this binary calls itself: its cobra Use and Short, its
// own --help, and the "binary" field on every log line.
//
// main.go declares appName with the framework's own name as its default and
// expects a build to override it through -ldflags. A plain `go build ./cmd`,
// `go run ./cmd`, or `go install` sets no ldflags, so the binary would
// introduce itself as Servicepack to anyone who did not build it through the
// Makefile. Setting it here fixes the name for every build. A build that does
// pass -ldflags still wins, because the linker writes appName before any init
// runs and the assignment below only replaces the framework default.
const productName = "peen"

// servicepackDefaultName is the value main.go starts appName at. Overwriting
// only this exact value keeps an -ldflags build authoritative.
const servicepackDefaultName = "servicepack"

//nolint:gochecknoinits
func init() {
	if appName == servicepackDefaultName {
		appName = productName
	}

	applyRunnerShutdownDefault()

	// exec and system write frames to stdout, and main registers services,
	// which logs, before either command runs. Moving logs to stderr here
	// keeps every record after this point out of the frame stream. A bad log
	// setting is ignored here because each command reads the same settings
	// and reports it.
	if routesLogsToStderrEarly(os.Args) {
		_ = routeLogsToStderr()
	}
}

// routesLogsToStderrEarly reports whether the command in args writes its turn
// to stdout, so its log records must leave stdout before services register.
func routesLogsToStderrEarly(args []string) bool {
	if len(args) <= commandArgumentIndex {
		return false
	}

	command := args[commandArgumentIndex]

	return command == execCommandName || command == systemCommandName
}
