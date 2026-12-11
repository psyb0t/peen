# workerlog

Package `workerlog` reads a worker's output stream and re-emits each line through the controller's logger, so the worker's records for hooks, skills, child agents, and tools reach every sink the controller configured, the audit log included. It does not parse or judge what the worker logged, and it does not store anything itself.

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/worker/workerlog`.

Two callers, one per launch form:

- `internal/pkg/worker/controlspace/controlspace.go` relays the pipe that carries a control worker's stdout and stderr.
- `internal/pkg/worker/docker/docker.go` relays a Docker worker's container log stream.

It imports nothing else from Peen. It uses `ctxscope` for the logger and `log/slog`.

## How it works

`Relay(ctx, stream, sessionID, generationID)` blocks until the stream ends, so each caller runs it on its own goroutine and stops it by closing the stream.

1. It adds `session_id` and `worker_generation_id` to the context scope and takes the logger from `ctxscope.GetLogger`, so every record the relay emits carries the worker's identity. The worker is untrusted, so a `session_id`, `worker_generation_id`, or `relayed_from` key in its own record is dropped, and every relayed record carries `relayed_from` `worker`.
2. It reads lines with a `bufio.Reader` sized to `maxRecordBytes`, 1 MiB.
3. A line longer than the buffer is dropped: the relay logs `worker log record dropped` at warn with reason `worker_log_record_too_long`, discards the rest of that line, and keeps reading. Stopping would leave the worker blocked on a full pipe.
4. Every other line has its trailing `\r\n` trimmed and goes to `relayLine`. An empty line is skipped.
5. `decodeRecord` parses the line as a JSON object. A line that is not JSON, or has no string `msg`, is relayed at warn as `worker output` with the text in `output` and reason `unstructured_worker_output`. Workers log JSON, so plain text is a panic, a race report, or a subprocess.
6. A record is re-emitted with the worker's own message and level. A missing or unknown level stays at info. Every field becomes an attribute except `msg`, `level`, `time`, `source`, and the three identity keys above: the controller stamps its own time, and the worker's source location is dropped.
7. When the read returns an error the relay ends. An end other than EOF is logged at debug as `worker log relay ended`.

A final line without a newline is still relayed before the relay ends. The package holds no state between calls and has no locks.

## Main types and functions

| Name | What it is |
| --- | --- |
| `Relay` | The only exported function. Reads the stream to its end and re-emits each record. |
| `relayLine` | Re-emits one line, as a record or as unstructured output. |
| `decodeRecord` | Turns one JSON log line into level, message, and attributes, or reports that it is not a record. |
| `discardLine` | Reads past the rest of an oversized line. |
| `endRelay` | Logs why the stream stopped, unless it was EOF. |
| `maxRecordBytes` | The 1 MiB bound on one relayed line. |

## Files

| File | What is in it |
| --- | --- |
| `relay.go` | The whole package. |
| `relay_test.go` | Records reach the controller's logger with their identity, levels are preserved, plain text is kept and relayed at warn, reading continues past an oversized record, and an empty stream emits nothing. |

## Rules for changing it

- Read [`.agents/rule-details/security.md`](../../../../.agents/rule-details/security.md) first. A worker's output is input from the other side of the isolation boundary. The relay copies it into the controller's log verbatim and does not scan it for secrets, so no doc may claim redaction here.
- Never stop reading while the stream is open. A relay that returns early leaves the worker blocked once its output pipe fills. `TestRelayKeepsReadingPastAnOversizedRecord` guards this.
- Keep one line's memory bounded by `maxRecordBytes`. The worker must not decide the controller's memory use.
- Keep the worker's level and message unchanged. The audit trail is searched by them.
- Keep unstructured output at warn so it cannot hide among info records.
- The tests replace `slog.Default`, which is process-global, so they must not call `t.Parallel`.
- [`.agents/rule-details/go.md`](../../../../.agents/rule-details/go.md) covers logging. `make test-unit` runs the tests, and `make lint` must be clean.
