# benchrelay

`benchrelay` is a small standalone program for the benchmark runner. Inside a benchmark task container that has no network, it listens on loopback and forwards every HTTP request to a Unix socket that the host's provider proxy serves. Peen in the container calls its model at the loopback address, and the relay carries the call out. It is not part of the `peen` binary and is not a general proxy: it has one fixed listen address, one upstream, and no authentication of its own.

## Where it sits

Import path: `github.com/psyb0t/peen/cmd/benchrelay` (package `main`).

`scripts/make/bench.sh` builds it as `relay` next to the `peen` and `driver` binaries. The benchmark adapter copies it into each task container. The other end of the socket is the provider proxy in `bench/proxy.py`, and `bench/peen_agent.py` sets up the container side. See `docs/benchmarks.md`.

It imports nothing from Peen. Outside the standard library it uses only `ctxscope` for logging.

## How it works

`main`:

1. Reads `BENCH_SOCKET`, the path of the Unix socket. If it is empty the program logs an error and exits with status 1.
2. Reads `BENCH_TRIAL`, which may be empty.
3. Listens on `127.0.0.1:8765`. A listen failure exits with status 1.
4. Logs `relay ready` and serves until the process is killed. A serve error exits with status 1.

`newRelay` builds an `httputil.ReverseProxy`:

- `Rewrite` points every request at `http://provider` and sets the outgoing `Host` to `provider`. The host name is a placeholder, because the transport ignores it.
- When `BENCH_TRIAL` is set, every outgoing request gets the `X-Bench-Trial` header with that value, so the proxy can tell trials apart and apply the trial's fault schedule.
- The transport dials the Unix socket for every connection, whatever address it is asked for, and has compression disabled so bodies pass through unchanged.
- `FlushInterval` is `-1`, so every write is flushed at once and a streamed model reply reaches Peen chunk by chunk.

The server sets a 30 second `ReadHeaderTimeout`. There is no shutdown handling: the container's end stops the program.

## Main types and functions

- `main`: reads the environment, listens, and serves.
- `newRelay(socketPath, trial string) *httputil.ReverseProxy`: the forwarding handler.
- Constants: `listenAddress` (`127.0.0.1:8765`), `socketEnvName` (`BENCH_SOCKET`), `trialEnvName` (`BENCH_TRIAL`), `trialHeader` (`X-Bench-Trial`), `upstreamHost` (`provider`).

## Files

| File | What is in it |
| --- | --- |
| `main.go` | The whole program. There is no test file in this directory. |

## Rules for changing it

- The listen address and the header name are a contract with `bench/peen_agent.py` and `bench/proxy.py`. Change them together.
- Keep the listener on loopback. The task container is networkless by design, and the relay must not become reachable from elsewhere.
- Keep `FlushInterval` at `-1` and compression off, or streamed replies arrive in bursts and the benchmark measures the relay instead of Peen.
- The relay must not add, read, or log provider credentials. The host proxy owns them.
- Read `.agents/rule-details/go.md`. `make lint` compiles this program. The benchmark targets in `docs/benchmarks.md` exercise it, and they cost money.
