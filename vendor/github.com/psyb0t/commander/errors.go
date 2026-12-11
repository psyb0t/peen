package commander

import (
	"errors"

	commonerrors "github.com/psyb0t/common-go/errors"
)

// ExitError is the error Wait returns when the process exits with a non-zero
// status. Read it with errors.As. It matches common-go's ErrFailed through
// errors.Is, as the error Wait returned before did.
type ExitError struct {
	// Code is the process's exit status.
	Code int
	// Stderr is the end of what the process wrote to stderr, at most 64 KiB,
	// one line per stderr line.
	Stderr string
}

func (e *ExitError) Error() string {
	return commonerrors.ErrFailed.Error()
}

func (e *ExitError) Unwrap() error {
	return commonerrors.ErrFailed
}

// Execution errors
var (
	ErrUnexpectedCommand        = errors.New("unexpected command")
	ErrExpectedCommandNotCalled = errors.New("expected command not called")
)

// Process errors
var (
	ErrProcessStartFailed = errors.New("process start failed")
	ErrProcessWaitFailed  = errors.New("process wait failed")
	ErrPipeCreationFailed = errors.New("pipe creation failed")
)

// Command execution errors
var (
	ErrCommandFailed = errors.New("command failed")
)
