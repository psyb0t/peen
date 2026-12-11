package docker

import "errors"

// ErrExitStatusUnknown reports a worker container whose exit code was never
// read, so no exit status can be reported for it.
var ErrExitStatusUnknown = errors.New("the worker's exit status is unknown")
