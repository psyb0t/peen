# memlistener

`memlistener` is a `net.Listener` with no network address. A connection exists only when code in the same process dials the listener, so a server that accepts on it cannot be reached from a socket, a port, or another process. It is not a general in-memory transport: it has one endpoint, no buffering, and no addressing.

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/memlistener`.

- `internal/pkg/oneshot/connect.go` creates one in `startInProcess`, hands it to `control.SharedInProcessEndpoint()` so `control-api` serves on it, and gives `Listener.DialContext` to the control client. This is how `peen exec` runs a controller inside its own process without opening a port.
- Tests in `internal/pkg/control`, `internal/pkg/http/server`, and `internal/pkg/services/control-api` use it to serve the API in process.

It depends on nothing inside Peen. Outside the standard library it uses only `ctxerrors`.

## How it works

`New` builds a listener with two unbuffered channels: `connections` and `closed`.

`DialContext` creates a `net.Pipe`, then offers the server end on `connections`. It returns the client end once `Accept` takes the server end. If the listener closes first, or the context ends first, it closes both pipe ends and returns an error that wraps `net.ErrClosed` or the context error. The network and address arguments are ignored.

`Accept` blocks until a dialer offers a connection or the listener closes. After `Close` it returns an error that wraps `net.ErrClosed`, which `http.Server.Serve` treats as a clean stop.

`Close` closes the `closed` channel once, through a `sync.Once`. It does not close connections that were already accepted. Their owners close them.

Because `connections` is unbuffered, a dial completes only when a goroutine is in `Accept`. A dial with no accepting server waits until its context ends.

## Main types and functions

- `Listener`: the listener. It implements `net.Listener`.
- `New() *Listener`: builds an open listener.
- `(*Listener).Accept`, `Close`, `Addr`: the `net.Listener` methods. `Addr` returns a placeholder whose network and string are both `memory`.
- `(*Listener).DialContext(ctx, network, address)`: has the signature of `net.Dialer.DialContext`, so an `http.Transport` or a WebSocket dialer takes it as is.
- `closePipe`: closes both ends of a pipe nobody accepted and joins any close error to the dial error.

## Files

| File | What is in it |
| --- | --- |
| `memlistener.go` | The listener, the dialer, and the placeholder address. |
| `memlistener_test.go` | Dial reaches accept, a closed listener refuses dial and accept, a cancelled dial stops, the address is not a network address, and `net/http` serves and requests over the listener. |

## Rules for changing it

- Keep the listener unreachable from outside the process. Do not add a real address, a file descriptor, or a registry of listeners. `peen exec` relies on it to open no port.
- `Accept` must keep returning an error that matches `net.ErrClosed` after `Close`, or `http.Server.Serve` reports a clean stop as a failure.
- `DialContext` must close both pipe ends on every failed dial.
- Read `.agents/rule-details/go.md` and `.agents/rule-details/go-tests.md` first. `make test-unit` runs the tests.
