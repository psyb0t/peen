# Changelog

All notable Peen changes per release. Versions follow [semver](https://semver.org). Peen release history starts at v0.1.0. Entries below that document the Servicepack baseline Peen was created from.

## v0.56.0 (2026-12-12)

Stops `peen.db` and `workflows.db` from growing without limit. Peen now stores much less per turn and per execution step, deletes a turn's streamed frames when the turn ends, removes the steps and workflow history of executions that ended more than 30 days ago, and returns freed pages to the filesystem. Existing data shrinks during the first retention passes after the upgrade. To shrink an existing file at once, start Peen once with `PEEN_VACUUM_ON_START=true` and about twice the file's size in free disk. Set `PEEN_EXECUTION_RETENTION=0` before upgrading to keep every execution's steps.

- Breaking: deletes a turn's stored `content_block_start`, `content_block_delta` and `content_block_stop` frames when the turn ends, because the turn's messages hold the finished reply. The feed sequences of a session now skip the deleted frames, so a client must not wait for a missing sequence. When `hasMore` is false, a client sets its cursor to `nextCursor`, which is now the feed's head. A client that connects while a turn runs still replays that turn's frames.
- Breaking: deletes a child agent run's `agent.run.text.delta` and `agent.run.thinking.delta` events when the run completes, fails or is cancelled, because its `agent.run.assistant.message` events and transcript hold the finished reply. [`GET /session/agents/{agentRunId}/events`](https://psyb0t.github.io/peen/api/list-session-agent-run-events/) skips the deleted sequences and ends its last page at the run's last sequence. A run's `eventCount` still counts the deleted events, so an ended run can list fewer events than `eventCount`.
- Breaking: removes the steps, events and workflow history of completed, failed and cancelled executions 30 days after their last write. The `executions` row, its summary and its final context stay, and reading or searching such an execution still works. Set `PEEN_EXECUTION_RETENTION=0` to keep everything. Embedding programs with a file-backed store get the same default through `Options.ExecutionRetention`.
- Adds `PEEN_EXECUTION_RETENTION` (default `720h`), `PEEN_RETENTION_INTERVAL` (default `1h`) and `PEEN_VACUUM_ON_START` (default `false`).
- Adds a retention pass that runs every `PEEN_RETENTION_INTERVAL`, the first one 10 minutes after start. It deletes streamed frames that ended turns and child agent runs left behind, prunes old executions, rewrites older rows of ended and paused executions into the smaller stored form, deletes stored content nothing references, and returns free pages with `incremental_vacuum`. Each step is bounded per pass, and a failing step is logged without stopping the others.
- Adds `PEEN_VACUUM_ON_START=true`, which converts the database files to incremental auto-vacuum with one full `VACUUM` at startup. It blocks writes while it runs and needs up to about twice the file's size in free disk. If the `VACUUM` fails, Peen refuses to start. New database files use incremental auto-vacuum from the start.
- Adds the `peen_retention_removed_total{kind}` metric.
- Adds the embedding options `ExecutionRetention`, `RetentionInterval` and `DisableRetention`.
- Changes how Peen stores conversations, execution steps and activity payloads: every JSON object or array of 512 bytes or more is stored once and shared, so tool definitions, schemas and earlier messages repeated in every step no longer take space each time. Data stored by earlier versions still reads back unchanged.
- Changes model runs and execution events to use the same shared storage for their response messages and payloads. API responses are unchanged.
- Fixes `peen exec` printing nothing for a finished turn whose streamed frames were already deleted. It prints the reply from the turn's messages.
- Fixes `searchExecutions` missing text stored in a shared value that another shared value refers to.
- Fixes reading an execution whose workflow instance was removed, or whose continue-as-new chain is incomplete, failing instead of returning the stored execution.

## v0.55.0 (2026-12-11)

Fixes a batch of defects found in a review of every package: a worker socket that could be made to buffer without limit, Docker workers that could never be replaced after one failed stop, turns that ran without their deadline or stayed running after a failure, jobs that outlived their worker, and shutdown closing the database while requests still drained. Before upgrading, move any workspace that sits inside `PEEN_CONFIG_DIR`, and set `PEEN_WORKER_SOCKET_DIR` to an absolute path outside it, because Peen now refuses both.

- Breaking: refuses a workspace that sits inside `PEEN_CONFIG_DIR`, such as `<config>/.agents`, with `403 WORKSPACE_NOT_ALLOWED`. A workspace mount is writable, so such a workspace let one session rewrite the global harness every other session loads. Move the workspace out of the configuration directory.
- Breaking: refuses to start with a relative `PEEN_WORKER_SOCKET_DIR`, one inside `PEEN_CONFIG_DIR`, or a `PEEN_LEARNED_DIR` that reaches the configuration, state or socket directory through a symlink. Set them to absolute paths outside the configuration directory.
- Breaking: limits a session to 64 unfinished WebSocket `message.send` frames. A frame past the limit answers `USER_MESSAGE_QUEUE_FULL`, so a client sending faster than the session admits cannot make the controller hold requests without limit. A client that sends in bursts should wait for answers before sending more.
- Breaking: stops marking the user message `incomplete` when a turn ends by Stop, its deadline or recovery. Only what the turn produced is flagged, as when a turn fails normally.
- Updates Go to 1.26.12 in the images and `go.mod`, which fixes the reachable standard library vulnerabilities GO-2026-7037, GO-2026-7039, GO-2026-7049, GO-2026-7051 and GO-2026-7052 in `net/http` and `mime/multipart`.
- Updates the Servicepack framework files to v1.12.0. Shutdown now stops services in reverse start order, so the database closes only after the API, cron and Telegram services have finished, and the process exits with an error when a service fails during shutdown. A zero or negative `RUNNER_SHUTDOWNTIMEOUT` is refused at start, and `peen --help` no longer lists the services' empty subcommands.
- Updates commander to v0.7.0, so a hook command or `runCommand` job that prints a line longer than 64 KiB keeps streaming, and a long-running command's stderr no longer grows in memory without limit.
- Fixes the controller holding without limit whatever a process on a session's worker socket sent before a newline, also before the worker proved who it was. A frame larger than 32 MiB now ends the connection, and a frame of exactly 32 MiB, which a sender could already send, is now accepted.
- Fixes connections to a session's worker socket that never registered. Each one now has 30 seconds to say hello, and at most 4 may wait at once.
- Fixes a context or prompt snapshot stored under a hash that is not the hash of its content. The store now refuses it, so one worker cannot fix another session's stored prompt or context in advance. The context snapshot hash now covers the stored manifest and content, so a turn's context hash differs from the one an earlier version recorded for the same files.
- Fixes a Docker session that could never start a worker again after one failed stop, for example after its container was removed by hand. A container that is already gone counts as stopped, a failed stop is retried, and the supervisor settles and replaces a worker whose stop failed.
- Fixes a Docker image named without a tag pulling every tag of its repository. It pulls `latest`, as the `docker` command does.
- Fixes `PEEN_COMPACTION_TARGET_PERCENT` never reaching the workers that compact, so they always used `50`.
- Fixes a session moved to another agent space keeping its old worker when the stop at the move failed or the request was cancelled. The next turn replaces a worker that runs in an agent space the session no longer names.
- Fixes a stopping worker leaving its background jobs running on the host. The worker stops its jobs, bounded by 10 seconds, before it exits.
- Fixes a turn started from held-back input running with no turn deadline when `PEEN_TURN_TIMEOUT` is set.
- Fixes a turn whose opening `session.events` frame could not be delivered staying running and leaving the session busy.
- Fixes a turn whose final write failed staying `running` with no owner. It ends `failed`.
- Fixes `readFile` on a line longer than the tool result limit returning no lines and the same offset again. It returns the start of that line, says it was cut, and moves the offset past it.
- Fixes a provider failure while producing structured output leaving a paused root execution that a resume could not run. The execution ends `failed`.
- Fixes one execution that could not be signalled, or one held-back message that could not be prepared, failing a finished turn and stopping the worker from starting. Each is logged and retried later.
- Fixes a child agent whose execution was saved but not yet scheduled being reported to the parent as a failed launch while it still ran later.
- Fixes an MCP server ending the `<mcpPrompt>` block early through an image's media type. Media and part types in prompt notes are escaped, cleaned of control characters, and cut to 100 bytes.
- Fixes a panic while starting an MCP server crashing the worker later, and a server whose start a cancelled turn interrupted staying failed until `mcp.json` changed.
- Fixes an invalid regular expression in a `hooks.yaml` input matcher failing every turn in the workspace. The file is skipped with a warning, as the docs say.
- Fixes an optional harness file that cannot be used failing the whole resolve in a virtual workspace, and one unreadable directory hiding the `AGENTS.md` files in the directories after it.
- Fixes a path pattern with a non-ASCII character, in a hook matcher or a scoped rule, never matching.
- Fixes a hook command whose child kept its output open running past its timeout. The hook's whole process group is killed.
- Fixes `applyPatch` joining two lines when it adds lines after the last line of a file that has no final newline.
- Fixes `listJobs` hiding the newest jobs once a session has more than the list holds. It keeps the newest ones, still oldest first.
- Fixes memory that grew with every job a session ran. A worker keeps its 256 most recent finished jobs in memory, and job output that arrives faster than it can be stored is cut to the newest lines with a line that says how many were dropped.
- Fixes one failed store call in the cron scheduler stopping the controller. The job is logged and tried again on the next pass.
- Fixes one failed request to Telegram at startup ending the bot. It retries every second, as polling does.
- Fixes `peen exec` also running the cron scheduler and Telegram polling for its one turn.
- Fixes shutdown closing SQLite while the control API still drained requests. It waits up to 5 seconds for the API, cron, and Telegram to finish, and stops session workers side by side instead of one after another.
- Fixes `peen session attach` giving up when the controller stayed down longer than the first reconnect wait. It keeps backing off until the controller answers.
- Fixes turns ended by Stop, their deadline, or a failure never being counted in `peen_agent_turns_total` and the turn duration metrics.
- Fixes a client creating a metric series for every HTTP method it invents. Methods outside the standard set are recorded as `other`.
- Fixes a worker growing the controller's metric series without limit by reporting many combinations of a few label values. The cap of 256 per measurement kind now counts each combination of name, stage, and function, and every combination past it is recorded under one `other` series.
- Fixes metrics recorded during shutdown being lost without being counted as dropped.
- Fixes a compaction refusing, or leaving out, the messages of a turn that ended without completing.
- Fixes a document stored with the shape of a compacted one being read back as references to other blobs, and an expanded document having no size limit.
- Fixes `pkg/peen` records dropping `paused` on agent runs, `images` on agent run messages, `agentRunId` on jobs, and `output` and `outputError` on turns. `TranscriptEvent.ParentToolCallID` is deprecated: no API returns it, so it is always nil.
- Fixes an OpenAI request by workspace being refused with 400 over earlier messages that Peen would not send, such as a history holding more images than `PEEN_MAX_IMAGES_PER_MESSAGE` in total or a remote image URL. The history is now checked only when the request creates the workspace's session, and a refused history creates no session.
- Fixes a message sent while a turn's `turnStop` hooks run being folded into that finishing turn, and a child agent's report that arrives then forcing another model round. A finishing turn now records its completion boundary before `turnStop`, as the architecture page described. A message sent after it runs as the next turn, and a late child report stays queued for it.
- Fixes the hooks page saying a deny on `turnStop` fails the turn. The turn stays completed with the model's answer, which is what Peen has always done.
- Fixes a message accepted to run after the current turn never running, and never being reported, when that turn failed instead of completing. It now runs as the next turn either way.
- Fixes `searchExecutions` missing text inside a long value of an execution's saved context.
- Fixes a `docker: full` worker failing at startup when the Docker socket's group does not exist in the worker image, which is the usual case for a host's `docker` group. The worker now creates that group and joins it.
- Fixes shutdown exiting after 10 seconds while session workers were still stopping, which left them running and the database open. Peen now gives shutdown 35 seconds unless `RUNNER_SHUTDOWNTIMEOUT` is set, and the configuration page documents that variable. Peen stores values of 512 bytes or more apart from the row, and the search now looks in them too.
- Fixes a mid-turn session event being marked delivered before the message that tells the model about it was stored. The notice stays pending until that message is stored, so a failed write no longer loses it. A notice that only records a turn ending now waits for the next turn's opening.
- Fixes a missing image or a store validation failure ending a turn with "The provider refused the request". Only a failure of the provider call itself counts as a refusal, and the other failures are retried.
- Fixes a child agent that ran with no tool restriction being recovered after a restart with only the four messaging tools.
- Fixes a message a child agent's round had taken but not yet recorded being lost without an undelivered record when the child ended.
- Fixes a failed or empty summary call, or a summary that still did not fit, failing the turn when no workflow runner is bound. It now makes room as `drop-oldest` does and logs `summary_failed`.
- Fixes a tool that ran past `PEEN_TOOL_TIMEOUT` being reported as a Peen failure with an unknown outcome. The model now reads that it ran past its time limit, and the tool's error hooks run. The limit no longer applies to the hooks that run after the handler.
- Fixes a failed or cancelled model round being recorded with the token usage of the whole run, and a run's cost applying the long-context price to the summed usage of all rounds.
- Fixes a reply cut off at the output limit on the last permitted round failing the turn with the round limit error. The turn now ends with the partial reply.
- Fixes a failed root turn restoration leaving the session busy, and a rebuilt root scope leaving the old scope's turn deadline armed.
- Fixes a saved `ask` call with a zero, negative or unparsable `timeout` failing.
- Fixes a wake being lost when another notice for the same session held the wake claim, and a wake that ran no turn using up the `PEEN_MAX_EVENT_WAKES_PER_HOUR` budget.
- Fixes notices pending at turn start reaching a live client twice.
- Fixes `sessionStart` never running when the session's first turn failed before it started.
- Fixes a scoped rule not reaching the model when the call that claimed it was denied by a hook.
- Fixes a request with an output schema or deadline on a runtime with no workflow runner creating a failed turn and user message before being refused.
- Fixes error messages cutting at the first `[`, such as a bracketed path, and dropping every error after the first from a joined error.
- Fixes the first `/mcp:` prompt message after `mcp.json` appears being refused as an unknown server until another turn refreshed the servers.
- Fixes the `preUserMessage` hook and the turn's log scope seeing a zero request ID when the caller left it unset.
- Fixes accepting an interrupted tool step that is not the handler phase replacing the recorded tool result with what the agent typed.
- Fixes the file path in the text that introduces a read image being unquoted, and hook command output able to close the `<hook>` block with `</hook`.
- Fixes MCP elicitation field names, types and choices being unbounded in the question, and a bare `NaN` or `Inf` being accepted for a number field.
- Fixes `listMcpResources` with both `cursor` and `templatesCursor` listing nothing.
- Fixes a `## Open work` heading, or any first line of a summary that starts with `#`, being dropped from a compaction summary. Only a title that says summary is removed.
- Fixes a second left-out-history notice replacing the first and losing its counts and tool calls. The new notice covers both.
- Fixes a structured output retry not showing the model the answer that was rejected.
- Fixes the cut-off note telling the model its output limit was 0 tokens when no limit was sent.
- Fixes a recovered panic in a workflow activity, a turn deadline or a recovered child being logged without the panic value or stack.
- Fixes an MCP error result dropping its images without telling the model. Each dropped image now gets a "not shown" note.
- Fixes `preCompact` and `postCompact` reporting a wrong `estimatedTokens`. Both now report the size of the request that went over the budget.
- Fixes a failed write of an interrupted model call leaving the model run `running`.
- Fixes tool result delivery ignoring a pause or worker shutdown.
- Fixes a tool call with no hooks counting the whole conversation's tokens, and being refused when the count failed.
- Fixes file recovery keeping an entry for every tool call of the transcript. It keeps only `readFile` calls.
- Fixes a failed child launch giving the launcher no run ID while the failure notice named one.
- Fixes child recovery reading every child model run of the session once per recovered child. It reads only that child's runs.
- Fixes `docs/configuration.md` saying the file inventory lists a sha256 per entry. It lists none.
- Fixes a stored document with arrays nested deeper than 32 levels being written in a form that could never be read back.
- Fixes the daily audit log dropping the first record of a day when an expired file could not be removed, writing attributes added before a group inside the group, and following a symlink swapped in at the day's file name.
- Fixes a cron run staying `running` after the wall clock stepped backwards while it ran.
- Fixes a metrics summary with a very large `windowMinutes` returning no rows.
- Fixes a `metrics.db` with a dirty migration, a version from a newer build, or a failed integrity check disabling stored metrics until deleted by hand. It is moved to `metrics.db.stale` and replaced, like a schema mismatch.
- Fixes a workflow task claimed just before its worker stopped being left locked until its lease expired.
- Fixes a stored `CHECK` text with no following parenthesis making the database open loop forever or panic.
- Fixes a deferred inbox message being delivered into the running turn.
- Fixes a malformed stored tool call blocking a turn from ending.
- Fixes cancelling an interrupted child agent keeping the interruption's failure detail, and a cancelled subtree leaving descendant reports queued in already-cancelled inboxes.
- Fixes a session being reported busy for a full message queue, a finished agent, pending inbox work, an unchanged agent space or a changed compaction predecessor.
- Fixes one malformed `agent.run.question` event failing every waiting-run listing for its session.
- Fixes the event list reporting `hasMore` on an empty page for an offset near the largest integer.
- Fixes the control feed skipping a session's earliest rows when two commits signalled out of order, and rows left undelivered after a failed feed read. The feed reads again after 0.5 seconds, with a doubling delay, up to 5 times.
- Fixes a streaming OpenAI or MCP client whose reader fell behind failing and cancelling its own turn. The feed catches it up from the stored rows.
- Fixes a workspace directory listing failing with not found when an entry was removed while it was listed.
- Fixes `peen session attach` waiting the full accumulated backoff after every drop. A reconnect starts from 500 milliseconds again, and a WebSocket handshake refused with a `4xx` status ends it with the status in the error.
- Fixes `peen session open` reporting only a readiness timeout when the controller it started refused to start. The error quotes the controller's output, which goes to `controller.log` in the state directory.
- Fixes `peen session list` and the status command showing only the first 50 sessions.
- Fixes the control API never reporting ready when its listener took longer than 2 seconds to accept connections.
- Fixes shutdown possibly starting a worker after workers were stopped. It waits for crash resume, up to 5 seconds, before it stops workers.
- Fixes a recovered scheduled run being marked failed after one failed turn lookup while its turn still ran, and a panic in a scheduled run being logged without its type or stack.
- Fixes the Telegram bot waiting a fixed second after every failed request. It waits the delay Telegram asked for on a rate limit, up to 1 minute.
- Fixes `/cancel@botname` and other commands a Telegram group chat sends with the bot's name being refused, a blank answer being reported as a failed request, and `/model` with no model configured getting no reply.
- Fixes MCP session ID completion saying the list was complete when it stopped at its 1000-session scan limit.
- Fixes an MCP server that stops answering delaying every turn by up to twice `PEEN_MCP_START_TIMEOUT` per server. Running servers refresh in parallel with one timeout each.
- Fixes the chunks of one streamed OpenAI completion naming different models, or none. Every chunk names the model chosen at the start.
- Fixes a WebSocket `message.send` with a malformed `to` answering `INTERNAL_SERVER_ERROR` instead of `VALIDATION_FAILED`.
- Fixes most REST requests being counted under the `unmatched` metric route. Each declared operation now has its own route label.
- Fixes a `docker.io/library/<name>` image never getting its image digest recorded on the worker generation.
- Fixes a stopped control worker leaving behind commands that ignored `SIGTERM`. The worker's whole process group is killed once the worker exits.
- Fixes the controller keeping a descriptor and the launch document open after a control worker failed to start.
- Fixes a stalled Docker daemon blocking a Docker worker launch forever. Cancelling the request or reaching the 30 second limit ends the attach.
- Fixes a Docker worker whose stop failed being recorded as stopped with exit code 0. Its generation is now `failed` with the stop error.
- Fixes one `docker: readonly` worker being able to exhaust the controller's file descriptors. Each proxy serves at most 64 connections at once and closes a connection idle for 2 minutes.
- Fixes a worker whose hello answer could not be sent staying registered, which made every later registration of that session fail.
- Fixes each page of a long workflow history read loading the remaining history from SQLite again.
- Fixes a worker stop running the session's workflow worker shutdown twice and reporting its error twice.
- Fixes a data race when a turn cancel, child agent cancel or job signal arrived while the same session's worker was launching.
- Fixes a worker's own log record being able to name another session or generation.
- Fixes an embedded `Runtime.Close` that failed after SQLite closed being impossible to finish by calling it again.
- Fixes an embedded custom tool whose arguments include a property named `$ref`, or a `$ref` key inside an `enum` or `default` value, being refused.
- Fixes `movePath` renaming the workspace root, the session's own directory, or `/`. It refuses them, as `removePath` does.
- Fixes `writeFile`, `movePath` and `removePath` failing on an existing file larger than `PEEN_TOOL_MAX_WRITE_BYTES` that the agent had read.
- Fixes the diff header for an added, deleted or emptied file counting four lines for the empty side. It prints `0,0`.
- Fixes a `waitJob` timeout releasing another caller's foreground wait, which delivered the job's completion twice.
- Fixes `removePath` walking a whole tree after it was already over `PEEN_TOOL_MAX_REMOVE_ENTRIES`, and a cancelled turn not interrupting that walk or a PDF read.
- Fixes `runCommand` dropping the operating system's error when a command could not be started.
- Fixes `webFetch` replacing the non-ASCII text of a page in ISO-8859-1, Windows-1252, Shift_JIS, GBK and other non-UTF-8 character sets with replacement characters. It reads the character set from the `Content-Type` header, a byte order mark, or the page's `<meta charset>`.
- Fixes a plain file, such as a README, in a skills directory adding a warning to every turn's diagnostics.
- Fixes `<`, `>` and `&` in the harness diagnostics block reaching the model as `<`, `>` and `&`.
- Fixes a hook command whose output starts with `{` but is not one valid JSON object, such as a deny followed by more output, passing as no decision. It now fails the action.
- Fixes a bracket set such as `[x/]` in a hook or rule path pattern matching `/`.
- Fixes a question asked after the one-shot input ended waiting until the turn ended. The run now refuses it.
- Fixes `peen exec --output-schema` in JSONL mode dropping the `turn.completed` frame from stderr, `peen exec` treating `/dev/null` as a terminal on stdin, and `peen system --output jsonl` printing debug log records on stdout before the first frame.
- Fixes one worker using up the shared metrics label pool for every session, the active-job gauge going below zero, and a negative token count panicking the process that recorded it. Database metrics label every table of the schema instead of `unknown`, and a worker that uses up its label share logs one warning per metric kind.

## v0.54.1 (2026-11-27)

The agent skill states what setup does and where data goes, and the published copy on ClawHub names an exact image and installer.

- Changes the skill's setup to download the installer to a file, read it, then run it, with the system-wide install as an optional `sudo` variant. It lists the network hosts, the files the installer writes under `~/.config/peen` and `~/.local/bin`, and the `docker run psyb0t/peen` command it may run.
- Adds where data goes to the skill: GitHub and Docker Hub during setup, the model providers in `PEEN_UPSTREAMS`, the user's own controller at `127.0.0.1:8080`, and `api.telegram.org` only when the Telegram bot is on.
- Pins the skill on ClawHub publish. The release workflow rewrites `psyb0t/peen` to the release tag and digest, and the raw install URL to the release tag, in the published copy only.

## v0.54.0 (2026-11-27)

Peen supports MCP fully on both sides. The agent gets each MCP server's instructions in its system prompt, reads its resources with `listMcpResources` and `readMcpResource`, and uses its prompts with `listMcpPrompts` and `getMcpPrompt`, a user invokes a server's prompt with a message that starts with `/mcp:<server>:<prompt>`, and a server's questions for the user arrive as `question.asked` frames. The MCP control server at `/mcp/v1` gains instructions, `peen://` resources, argument completion, and progress on `sendMessage`. Peen never offers roots, sampling, or logging, which MCP 2026-07-28 deprecates. Regenerate WebSocket clients built from `api/asyncapi.yaml` before they read an `mcp.status` frame from this version, and send a message that starts with `/mcp:` only to invoke a prompt.

- Breaking: a message whose first line starts with `/mcp:` invokes an MCP prompt. Peen asks the named server for the prompt and replaces that line with the server's text in an `<mcpPrompt>` block before the message is stored, and refuses the message with `VALIDATION_FAILED` when no running server by that name offers the prompt, the server refuses the arguments, or the result is over `PEEN_MAX_MESSAGE_BYTES`. Put other text first to send such a line literally. See [Prompts](https://psyb0t.github.io/peen/mcp/#prompts).
- Breaking: `mcp.status` frames and `GET /api/v1/session/mcp` carry new optional fields for a ready server: `protocolVersion`, `serverInfo`, `features`, `instructionsBytes`, `instructionsIncluded`, `instructionsCut`, and `prompts`. Generated AsyncAPI decoders refuse unknown keys, so a client generated from an older `api/asyncapi.yaml` fails on these frames until you regenerate it.
- Adds MCP server instructions to the system prompt of the agent and every child agent, one `<mcpInstructions server="..." source="...">` block per running server in configuration order, cut to the new `PEEN_MCP_MAX_INSTRUCTIONS_BYTES` (default `4096`, `0` leaves them out). The blocks escape their own tags and count toward `PEEN_MAX_SYSTEM_PROMPT_PERCENT`, where a refusal names them as `mcp server <name>`. The servers are now refreshed before the system prompt is built, so a turn's prompt and tools come from the same server state.
- Adds the `listMcpResources` and `readMcpResource` tools while a running server offers resources. Text reaches the model as a `<toolOutput>` block with the MCP notice, images go through the same checks and limits as an MCP tool's images, and other binary contents are described by type and size.
- Adds the `listMcpPrompts` and `getMcpPrompt` tools while a running server offers prompts. `getMcpPrompt` returns the filled-in prompt as an `<mcpPrompt>` block with one `<promptMessage>` per message.
- Adds MCP elicitation. A server's form question reaches the user as a `question.asked` frame that names the server, quotes its text, and lists the fields, and the user's next message answers it as a JSON object, a bare value for a one-field form, `decline`, or `cancel`. Peen checks the answer against the form and asks again, up to three times, when it does not fit. The reply also joins the conversation, and the tool result tells the model a question was asked. Peen declines a question when no person can answer it: between turns, in turns from the OpenAI API, the MCP control server, cron, Telegram, or a session event, and for a URL elicitation, which Peen does not offer.
- Adds the `instructions`, `resources`, and `prompts` switches to `mcp.json` entries. Each is on by default, and `false` keeps that part of the server away from the agent and, for prompts, from the user.
- Adds server instructions, resources, argument completion, and progress to the MCP control server. `peen://sessions`, `peen://session/{sessionId}`, `peen://session/{sessionId}/messages`, and `peen://session/{sessionId}/files/{path}` read the same sessions, messages, and workspace files as the tools, behind the same token, Host and Origin checks, and session policy, with the system session refused. Completion suggests session IDs and workspace paths, `sendMessage` sends progress notifications when the client asks for them, and `sendMessage`, `getSession`, and `listSessions` link the session resources. See [MCP control server](https://psyb0t.github.io/peen/mcp-server/).
- Changes the MCP control server to advertise exactly tools, resources, and completions. It no longer advertises the logging capability, which it never used, and marks every result as private and not cacheable.
- Changes how MCP tool results show resources. A resource link reads `[resource link: <uri> name="..." mimeType="..." size=N]`, an embedded text resource gets an `[embedded resource <uri> (<type>)]` line before its text, an embedded PNG, JPEG, GIF, or WebP image is shown like a tool's other images, and another embedded binary resource is described by type and size.
- Changes the `mcp.json` parser to refuse a `roots` field, like any unknown field. Peen never advertises roots, sampling, or logging to an MCP server, and does not support the legacy HTTP+SSE transport.
- Updates elelem to v0.16.0, which brings the full MCP 2026-07-28 client, and with it ctxerrors v0.9.2, the Anthropic and OpenAI SDKs, and the development tools, including golangci-lint v2.15.0.

## v0.53.1 (2026-11-27)

Fixes OpenAI requests by workspace replaying the client's history into the shared workspace session, and corrects the REST reference where it still described several sessions per workspace. No configuration or API migration is needed.

- Fixes the shared workspace transcript receiving an OpenAI client's whole history again on every call. A stock client that sends no `X-Peen-Session-ID` resends its conversation each time, and each call added all of it to the session the browser, cron, and every other entry point use, with its system messages appended to the system prompt again. Only the request that creates the workspace's session folds in the history and system messages now. A request to an existing session sends only its last message, the same as a request with `X-Peen-Session-ID`.
- Fixes a scheduled run that comes while its workspace session runs another turn, such as one from the control surface or the OpenAI API, being recorded as `failed` with `scheduled run failed`. It is recorded as `skipped` with `workspace session is busy`, as v0.53.0 described.
- Fixes the Telegram bot answering "The request failed." when a message arrives while its chat directory's session runs another turn. It answers that the workspace is busy, as it already did when the busy session was found before the turn reached its worker. A message refused because the workspace runs in another agent space is no longer counted as busy by the bot, cron, the OpenAI API, or the MCP control server.
- Fixes a `404` from a REST operation that reads a record inside a session, such as a job's output, turning into a `500` when Peen failed to read the session's running turn while it checked that the session exists. The check reads only the session now, and the answer stays `404 NOT_FOUND` or `404 SESSION_NOT_FOUND`.
- Fixes the REST reference leaving out the `workspace session is busy` reason for a skipped scheduled run, and saying a skipped run never has `startedAt` or `sessionId`. A run skipped because the workspace session was busy has both.
- Fixes the REST reference, the troubleshooting and MCP control server error tables, and the `PEEN_OPENAI_WORKSPACE` row of the configuration reference still describing several sessions per workspace, and `POST /sessions/open` claiming to be the only operation that creates a session when `POST /sessions/system` creates the system session.

## v0.53.0 (2026-11-26)

Each workspace directory has one session. Cron and OpenAI requests by workspace use the same conversation you open in the browser. Telegram uses the session for its chat directory.

- Breaking: removes the `session` field from `cron.yaml` jobs and `GET /api/v1/cron/jobs`. Remove the field from existing job definitions. A scheduled run skips its tick when the workspace session is busy.
- Breaking: removes `/new` from Telegram. Send a message to continue the chat directory's session.
- Breaking: changes the SQLite schema. Set `PEEN_STATE_DIR` to a fresh state directory before starting this build.

## v0.52.0 (2026-11-25)

Publishes a REST API reference on the documentation site, generated from `api/api.yml`, describes every WebSocket frame in `api/asyncapi.yaml`, and makes REST and WebSocket error codes and frame shapes match what Peen sends. A client that branches on `NOT_FOUND` for an unknown session must also accept `SESSION_NOT_FOUND`, a client that reads child agent tool calls must read `id`, `name`, and `arguments`, and every `message.send` needs an `id`.

- Breaking: every REST operation that takes `X-Session-ID` answers an unknown session with `404 SESSION_NOT_FOUND`. Session events, notices, jobs, and workspace files used to answer `NOT_FOUND`. A missing job, agent run, compaction, model run, snapshot, learned file, or workspace path in an existing session answers `404 NOT_FOUND` with a message naming the missing record, instead of "session not found".
- Breaking: `GET /api/v1/session/agents/{agentRunId}/messages` returns each tool call with the keys `id`, `name`, and `arguments`, the same shape as the session transcript. It used to return `ID`, `Name`, and `Arguments`.
- Breaking: `POST /api/v1/session/reconfigure` naming the agent space the workspace already uses answers `409 CONFLICT` and changes nothing. It used to record a decision and stop every worker of the workspace.
- Breaking: removes `details` from the REST error body and `parentToolCallId` from stored protocol events in `api/api.yml` and the generated Go client. The server never sent either.
- Breaking: a `message.send` WebSocket frame without an `id` fails with `message.failed` `VALIDATION_FAILED` on the sending socket and starts nothing. It used to run and answer with an all-zero UUID.
- Breaking: removes `content` from the `tool_result` `content_block_start` frame in `api/asyncapi.yaml` and the generated types. Peen never sent it.
- Fixes `agent.run.message.queued`, `agent.run.message.delivered`, and `agent.run.message.undelivered` never being sent for child runs in session workers. They now report every message a child accepts, reads, or leaves unread when it ends, with an `acceptanceId` linking the three.
- Fixes a WebSocket frame that does not decode, because it is not valid JSON, its `id` is not a UUID, or a field has the wrong type, closing the connection with no explanation. The sending socket gets `message.failed` with `VALIDATION_FAILED` and `triggeredBy: null`, and the connection stays open.
- Changes the `421` and `403` refusals of the MCP control server at `/mcp/v1` from plain text to the `{"code", "message"}` envelope, with codes `MISDIRECTED_REQUEST` and `FORBIDDEN`. The Host and Origin allowlists, bearer authentication, and long-running tool calls behave as before.
- Updates aichteeteapee to v1.18.0, whose MCP route now runs the control server's Host, Origin, cross-site, write deadline, and cancellation handling.
- Keeps the root `.gitattributes` exactly as Servicepack ships it. The binary rule for the benchmark PDF and the whitespace exception for a benchmark fixture moved to `bench/.gitattributes`.
- Fixes `question.asked` and `question.answered` missing `callId` when the root conversation asked outside a workflow.
- Fixes `agent.run.cancelled` carrying `failureClassification: "interrupted"` for a child a restart had interrupted before it was cancelled, a value the frame schema rejected, so the control surface dropped the run's final frame. The frame and the stored run now say `cancelled`, and the schema still accepts `interrupted` for events stored before this release.
- Adds descriptions for every schema and property in `api/asyncapi.yaml`, including when each frame is sent, whether the feed replays it, and how it orders against the other frames of a turn.
- Fixes `GET /api/v1/session/agents` answering `500` for a `parentAgentRunId` that is neither a UUID nor `root`. It answers `400 VALIDATION_FAILED`.
- Fixes workspace file paths that run through a regular file, such as `README.md/notes`, answering `500`. They answer `404 NOT_FOUND`.
- Fixes a workspace directory listing failing with `403` when one entry is a symbolic link pointing outside the workspace. The listing shows that entry as `type: symlink` without following it.
- Fixes `GET /api/v1/session/mcp` reporting servers that are no longer configured. Every turn now emits `mcp.status`, with an empty `servers` list when no MCP server is configured, so each turn adds one more stored event and feed frame.
- Adds `agentRunId` to job records, naming the child agent run that started the job. It is absent for jobs the root conversation started.
- Changes the `403` messages for a malformed workspace file path and for reconfiguring the system session to say what is wrong.
- Adds the [REST reference](https://psyb0t.github.io/peen/http-api/) to the documentation site: one page per operation, grouped by area, with every parameter, field, response, and error, and a curl example. The OpenAPI file can be downloaded from the site.
- Changes `api/api.yml` to describe every operation, parameter, schema, and property, including units, defaults, limits, enum values, ordering, and which error each operation returns when, and tags each operation by area. The Go client in `pkg/http/api/client` carries the same text as doc comments.
- Changes 22 response fields in `api/api.yml` from nullable to optional, because the server leaves them out when unset and never sends `null`. Only `FeedFrame.requestId`, `MCPStatusReport.reportedAt`, and `ModelCall.responseMessage` stay nullable. The spec now also lists the `406` every operation answers when `Accept` rules out JSON.
- Fixes the declared bounds of `limit` on `GET /api/v1/session/jobs/{jobId}/output` to 1 to 200 with a default of 50, the values the server already enforced. A larger value still fails with `400 VALIDATION_FAILED`.
- Removes six unused `WebSocket*` schemas and the unused `SessionIDOptional` parameter from `api/api.yml`. They described an outdated copy of the WebSocket contract, which stays in `api/asyncapi.yaml`.
- Changes the REST API page to the rules every operation shares, with the per-operation detail moved into the reference. Links to the old per-endpoint sections now open the matching reference pages.

## v0.51.0 (2026-11-24)

Adds structured answers, whole-turn deadlines, workspace file access, and optional OpenAI, MCP, scheduled-turn and Telegram entry points. The four integrations are off by default. A workspace can now hold several sessions, one per entry point, and they all share one agent space. Before upgrading, back up and reset the session and workflow databases with the steps in [durable state and mounts](https://psyb0t.github.io/peen/deployment/#durable-state-and-mounts), and stop sending a different `agentSpace` when reopening a workspace.

- Breaking: changes the session database schema. Peen refuses an existing database. Stop Peen, back up the state directory, and remove the session and workflow databases with their WAL and SHM files before starting the new release; the deployment guide lists the files and the commands. This discards stored session and workflow history.
- Breaking: every session of one workspace shares one agent space. `POST /api/v1/sessions/open` naming a different agent space than the workspace already uses now fails with 409 `AGENT_SPACE_CONFLICT` instead of resuming the session in its old space. Reconfiguring a session's agent space moves every session of that workspace and is refused with `SESSION_BUSY` while any of them runs a turn. `peen exec --agent-space` still moves the workspace when needed.
- Adds optional `outputSchema` to messages and validated `output` or `outputError` to completed turns, turn history, and the Go embedding API. `PEEN_OUTPUT_SCHEMA_ATTEMPTS` defaults to three final attempts and `PEEN_MAX_OUTPUT_SCHEMA_BYTES` limits schemas to 65536 bytes. A schema that does not compile or is too large fails with `OUTPUT_SCHEMA_INVALID`. Schemas cannot load external references.
- Adds whole-turn deadlines through `timeoutSeconds`, the Go embedding API's `Timeout`, and `PEEN_TURN_TIMEOUT` (default `0`, no deadline). A timeout cancels the turn and its children, survives worker recovery, and reports `reason: "timeout"` with `TURN_TIMEOUT`. Embedders can match `peen.ErrTurnTimeout`.
- Adds `peen exec --output-schema` and `--timeout`; a schema request prints the validated JSON result.
- Adds Docker profile `env`, `gitName`, and `gitEmail` for non-secret environment settings and Git identity, while reserving worker authority and credential variables. Operator executables in `PEEN_CONFIG_DIR/.agents/bin` join command and hook `PATH`.
- Adds confined workspace file listing, reading, atomic writing, and non-recursive deletion under `/api/v1/session/files`. `PEEN_MAX_FILE_API_BYTES` defaults to 16777216 decoded bytes. System-session workspaces are refused.
- Adds OpenAI Chat Completions and model listing at `/openai/v1`, including streaming, images supplied as data URLs, structured output, and session continuation. The `developer` role is read as `system`. `PEEN_OPENAI_API` defaults to `false`; `PEEN_OPENAI_WORKSPACE` supplies an optional default workspace.
- Adds an MCP control server at `/mcp/v1` with turn, session, model and workspace-file tools. `PEEN_MCP_SERVER` defaults to `false`; `PEEN_MCP_SERVER_ALLOWED_HOSTS` and `PEEN_MCP_SERVER_ALLOWED_ORIGINS` default to loopback allowlists. It uses the same API token and workspace policy as REST.
- Adds scheduled turns from the operator's `.agents/cron.yaml`, with durable run history at `/api/v1/cron/jobs` and `/api/v1/cron/runs`. `PEEN_CRON` defaults to `false`; schedules load once at startup, do not overlap, and record missed times without replaying the backlog. A job without `agentSpace` runs in its workspace's agent space, and an explicit one that conflicts stops startup.
- Adds a Telegram bot with a `chat_<chat id>` workspace directory per chat, per-chat history and settings, uploads, cancellation, file retrieval, and replies to scheduled-run notifications. `/system` adds text to the base prompt rather than replacing it. `PEEN_TELEGRAM` defaults to `false`; enabling it requires `PEEN_TELEGRAM_TOKEN`, `PEEN_TELEGRAM_ALLOWED_CHATS`, and `PEEN_TELEGRAM_WORKSPACE`. `PEEN_TELEGRAM_ALLOWED_USERS` optionally restricts senders and `PEEN_TELEGRAM_AGENT_SPACE` selects the agent space. The token stays out of worker environments and client errors.
- Fixes GO-2026-6278 by updating `github.com/gorilla/websocket` to the advisory's fixed revision.
- Updates the Servicepack framework files to v1.11.0, which give each service's `Stop` a live context during shutdown and fix the framework's update and `pkg-upgrade` scripts. `peen exec` now applies its own exit status, so the framework's entry point stays unmodified.
- Changes the documentation site to Docusaurus. Page addresses stay the same, search runs in the browser, and `llms.txt` lists every page. `make docs-build` builds it in the dev image, and a GitHub Actions workflow publishes it.
- Renames the MCP client page to "MCP tool servers" so it is not confused with the new MCP control server.
- Changes the rules for agents changing Peen's source. `.agents/rules/core.md` now holds only the rules for every change, the area rules moved to `.agents/rule-details/`, and `AGENTS.md` and the new `.agents/rule-gate.json` map each area rule to the paths it covers.

## v0.50.1 (2026-11-22)

Updates the control surface's build packages and the benchmark driver's Python packages to releases without open security advisories. The control surface is a static build, so none of these advisories reached a running Peen. No configuration or API migration is needed.

- Updates `@sveltejs/kit` to 3.1.1, which fixes GHSA-rqp5-r3wg-vg35, GHSA-m9j8-jcmv-hp69, GHSA-6cf5-gc4q-fm3x, and GHSA-3r8g-jcqq-3p5j.
- Updates `@sveltejs/adapter-static` to 4.0.1, which fixes GHSA-jf9x-2fg2-hx4w.
- Updates `tldts` and `tldts-core` to 7.4.22, replacing `tldts-core` 7.4.20, which its author deprecated as a partial release.
- Updates the benchmark driver's `opentelemetry-api` to 1.45.2, which fixes GHSA-mf5v-w3w3-f6cg.

## v0.50.0 (2026-11-19)

Reworks what the model reads: a system prompt that stays the same all day so providers can cache it, tagged sections that say where each instruction came from, tool results and errors that report what they hold, and compaction that makes room for several turns at once. Before upgrading, add `searchExecutions`, `readExecution`, `readMetrics`, `resumeExecution`, or `resolveExecutionActivity` to the `allowed-tools` of any agent file that needs them, set `PEEN_COMPACTION_MODE=drop-oldest` if you relied on that default, and set `PEEN_MAX_SYSTEM_PROMPT_PERCENT=50` if your always-loaded rules need more than a quarter of the context.

- Breaking: `allowed-tools` now limits the retained-work tools `searchExecutions`, `readExecution`, `readMetrics`, `resumeExecution`, and `resolveExecutionActivity` like every other tool. Only `sendMessage`, `waitMessages`, `stopAgent`, and `ask` stay available to every agent. An agent without `allowed-tools` keeps them all.
- Changes the default `PEEN_MAX_SYSTEM_PROMPT_PERCENT` from `50` to `25`, so the system prompt leaves at least three quarters of the context for the conversation. A turn whose always-loaded rules and instructions are estimated above 25 percent of `PEEN_MAX_CONTEXT_TOKENS` is now refused. Set `PEEN_MAX_SYSTEM_PROMPT_PERCENT=50` to keep the old limit, or move long rules into skills or scope them with `paths`.
- Changes the default `PEEN_COMPACTION_MODE` from `drop-oldest` to `summarize`, so a long conversation keeps a summary of what it drops. An embedded `pkg/peen` runtime with an empty `Options.CompactionMode` now summarizes too; set `CompactionModeDropOldest` to keep the old behavior.
- Adds `PEEN_COMPACTION_TARGET_PERCENT` (default `50`). A summary covers enough old history to bring the rest of the request down to that share of the context budget, so the next turns fit without compacting again. Before, a summary covered only what the request needed, and compaction ran again on nearly every turn. The newest ended turn still stays as it was. `pkg/peen` takes it as `Options.CompactionTargetPercent`.
- Changes the system prompt to stay the same for a whole day. It gives today's UTC date in the `<environment>` block instead of the current time to the second, and the Go runtime and timezone lines are gone. Providers that cache the prompt prefix now reuse the whole conversation from turn to turn instead of reading it again. The agent runs `date -u` when it needs the time of day.
- Adds prompt cache breakpoints to every model request, so Anthropic models cache the tools, the system prompt, and the conversation.
- Changes the system prompt into tagged sections: each `AGENTS.md` in an `<instructions source="...">` block, with a `scope` attribute for a nested one, each unscoped rule in a `<rule>` block, the agent's instructions in `<agent>`, the catalogues in `<skills>` and `<agents>`, and the date, machine, and directory in `<environment>`. The catalogues list names and descriptions only, and an agent's allowed tools when it has a limit.
- Rewrites the base system prompt and the built-in `AGENTS.md` so each rule is stated once. The agent now asks before actions that are hard to undo or reach beyond the workspace, such as pushing shared history, deleting outside the workspace, or writing to third-party systems, unless you already asked for that action. It is told that compaction exists and to keep decisions in its plan file. It follows every `AGENTS.md` and rule that applies alongside your request, and follows your message over one only when the message directly contradicts it.
- Adds a `<childContext>` block to every child agent's system prompt. It says the task from the agent that launched the child is its user request, and that its final reply goes back as a short report of what it did, the files it changed, the evidence, and what is left open. The built-in `general-purpose` agent no longer carries its one vague instruction.
- Changes compaction summaries to arrive as a `<summary>` block without a title line of their own. The summarizer now reads the model's reasoning and every tool result without its untrusted-output notice, and its instructions forbid title lines, guesses about what comes next, and content hashes.
- Changes the file context inventory into a `<note kind="fileContext">` user message with one line per file and no content hashes, and the masked-result, dropped-history, late-result, and left-out-result notices into `<note>` blocks.
- Fixes a child agent resumed after a controller crash failing as soon as it compacted under `summarize`. The crash marked every message the child had stored as incomplete, and child compaction refuses incomplete messages. Resuming the child now clears that mark, because those messages were complete when stored and are the history the child continues on.
- Changes how the root reads a child's outcome: an `agent.finished` or `agent.failed` event now reaches the model as a `<message from="agent" kind="result">` block, or `kind="failed"` or `kind="cancelled"`, with the answer as plain text instead of a JSON string inside `<events>`, so a long answer keeps its lines. The event itself, its data, and the `session.events` frame are unchanged.
- Changes MCP tool descriptions longer than 2048 bytes to be cut there with a `<note kind="descriptionCut">`, and logs a warning with `reason=tool_count_high` when an agent has more than 30 tools.
- Adds a `<note kind="roundBudget">` to the model request that has three tool rounds left in a turn, so the model wraps up or says what is left before `PEEN_MAX_TOOL_ROUNDS` ends the turn.
- Fixes a nested child's final answer reaching its parent agent at any length. An answer longer than `PEEN_MAX_TOOL_RESULT_TOKENS` now arrives cut to that limit with a `<note kind="resultCut">`, and the agent run record keeps the whole answer.
- Fixes a message from one agent to another being able to end its own `<message>` block early. Peen now escapes a `</message` inside the body.
- Rewrites every tool description and parameter description: one line per paragraph, no capitals for emphasis, no internal terms, and a description for every parameter, including those of the retained-work tools, `editFile`, and `changeDirectory`.
- Fixes a `readFile` result cut by `PEEN_MAX_TOOL_RESULT_TOKENS` reporting `truncated: false` and `nextOffset: 0`, which told the model it had read the whole window. A cut window now reports `truncated: true`, the `lastLine` it carries, the `nextOffset` to read next, and a range note that names that offset.
- Fixes other tool results cut by `PEEN_MAX_TOOL_RESULT_TOKENS` becoming invalid JSON and losing the newest command output first. Peen now shortens the longest text and list fields inside the result, keeps every other field, keeps the newest lines of `stdout` and `stderr`, and marks the result as cut.
- Fixes `<`, `>`, and `&` in tool results and session events reaching the model as `\u003c`, `\u003e`, and `\u0026`, so code the model copies from a result now matches the file.
- Changes file errors to carry the system's own message, such as `open /app/notes.txt: no such file or directory`, and `editFile` and `applyPatch` match errors to say how many times the old text matched, on which lines, or where its first line appears.
- Changes the untrusted-output notice to follow only results whose text comes from outside the workspace and the session: `webFetch`, MCP tools, `readExecution`, and `searchExecutions`. Every result keeps its `<toolOutput>` label, and Peen's own error text no longer carries the notice.

## v0.49.4 (2026-11-14)

Publishes the v0.49.3 changes, whose release build failed its security scan, and removes a false error log line. No configuration or API migration is needed.

- Fixes an `ERROR` log line, "Trying to wrap a nil error", that the worker wrote after every successful model request since v0.49.3.
- Includes the v0.49.3 changes, which were tagged but never published as an image or GitHub release: a provider stream cut off without a finish reason after some output is retried inside the same model call while output keeps streaming live, and the agent loads a matching skill before it starts the work.

## v0.49.3 (2026-11-14)

Retries incomplete provider streams and clarifies when the agent loads matching skills. No configuration or API migration is needed.

- Fixes streams ending without a finish reason bypassing provider retries after partial output. Peen keeps output streaming live, closes partial content blocks before retrying within the same model call, retains only the successful assistant reply, and fails the turn when the shared retry limit is exhausted.
- Clarifies that matching skills load before work begins, including short tasks and tasks using local snapshots or user-supplied evidence.
- Reduces the single-turn compaction benchmark's context budget to exercise summarization after earlier-round masking. Its instruction, workspace files, grader and reference solution are unchanged.

## v0.49.2 (2026-11-14)

Restores compaction's preservation of user requests and working context, and keeps follow-up turns focused on unfinished work. No configuration or API migration is needed.

- Fixes `summarize` losing earlier facts by giving the summarizer original results from ended turns, while limiting tool-result masking to the turn in progress.
- Fixes summaries losing facts from the middle of tool results by sending full original content on the first summary attempt and retaining bounded retries only when the summarizer refuses an oversized input.
- Fixes file context recovery instructions causing the model to discard facts preserved in a summary when the original file is unavailable. Exact quotations and edits still require verbatim file content.
- Fixes `drop-oldest` discarding recent results by dropping whole oldest ended turns and keeping newer units intact, with the existing fallbacks for oversized running turns.
- Fixes unpaired compaction hooks after masking or a failed summary by preparing the summary before `preCompact`, storing it after permission, and then running `postCompact`. Masking alone runs neither hook.
- Fixes follow-up turns spending their tool budget inspecting retained execution history by directing them to continue from available conversation and current workspace state, inspecting only missing facts.

## v0.49.1 (2026-11-13)

Reduces SQLite contention when several sessions run at once. No configuration or API migration is needed.

- Fixes session and workflow reads waiting behind writes by using bounded query-only connection pools for file-backed storage, while keeping writes serialized and retaining FULL durability.
- Reduces database load across concurrent sessions by waking only the queues affected by workflow task completions, while retaining broadcasts when the target queue is unknown.

## v0.49.0 (2026-11-13)

Keeps long root and child turns running across workflow history rollovers. No configuration or API migration is needed.

- Fixes long turns failing at the workflow history limit by continuing from a settled round in a fresh workflow execution, preserving the original turn, transcript and remaining round budget.
- Keeps workflow controls and recovery attached to the current execution after a rollover, including a restart before the cached execution pointer is updated.

## v0.48.0 (2026-11-13)

Keeps file read identities visible when compaction or context fitting removes their contents, and restores recent unchanged ranges when space allows. No configuration or API migration is needed.

- Adds a trusted file context inventory after file results are masked, omitted, summarized or cut. It keeps the 32 most recently read path/hash groups within one eighth of the request budget, lists their complete line ranges, whole-file hashes and presence in the outgoing request, and tells root and child agents to reread missing exact text, including any older files counted as omitted. Requests reuse an incremental transcript inventory.
- Restores recently read unchanged file ranges within a quarter of the request's remaining room, capped at 2,000 tokens per file. Changed or unreadable files are identified in the inventory, and the stored transcript stays unchanged.

## v0.47.2 (2026-11-12)

Makes the compaction recovery benchmark kill a worker during an observed summary request and stabilizes the WebSocket disconnect regression check. No configuration or API migration is needed.

- Fixes the compaction recovery benchmark killing ordinary turn requests after a `preCompact` hook. It now waits for a running compaction model call, checks that the same call still runs after the delay, records its ID, and arms the first send so early summaries cannot consume the stall faults before a kill is possible. The recovery graders are unchanged.
- Fixes the WebSocket disconnect regression check closing a newly registered client before its event loop has started. It now receives a feed frame before disconnecting, so the check exercises an established client's shutdown.

## v0.47.1 (2026-11-11)

Retries the network steps of every Peen build, so one DNS or mirror blip no longer fails an image build, the CI run, or the release waiting on it. No configuration or API migration is needed.

- Fixes an image build failing outright when the build host briefly could not reach a package mirror. `apt-get update` only warned about the failed downloads, and the install then stopped with "Unable to locate package". The `psyb0t/peen` image, the development image, and the benchmark driver image now retry each package download up to five times, waiting 15 seconds before the second attempt and doubling the wait after each failure, and a failed `apt-get update` now counts as a failure.
- Fixes the integration test suites failing when building their test image hit the same kind of blip. The suites now retry the image build up to five times with the same backoff.

## v0.47.0 (2026-11-11)

Fixes compaction losing the user's requests when a turn outgrew the context and makes room in an order that loses less, numbers every line `readFile` returns, stops repeated identical tool calls, keeps work resumed after a crash ahead of new messages, and builds with Go 1.26.11 for a reachable standard library vulnerability. No configuration or API migration is needed.

- Builds with Go 1.26.11, which fixes GO-2026-6859 in `net/http`. `govulncheck` reports it as reachable from Peen's HTTP server. `go.mod` now requires Go 1.26.11.
- Fixes messages arriving after a crash taking a session ahead of its resumed turn under `PEEN_CRASH_RECOVERY=resume`. They now queue behind the interrupted work and start after it finishes, keeping the crashed call's unknown-outcome error before later tool results. The call is not repeated automatically; pause mode and Stop are unchanged.
- Fixes `readExecution` refusing event pages that exceed the tool result budget. It now returns fewer events with `hasMore` and an adjusted limit so the next offset continues without skipping events. A single event that exceeds the budget is still refused.
- Changes `readFile` text output for every model and client reading tool results: every text or extracted PDF line now carries its absolute 1-based number and a tab, followed by a range and total note with the next offset for a truncated page. Existing JSON fields and the whole-file hash remain. `editFile` and `applyPatch` still match exact text, so the numbers stay out of their arguments, and their descriptions say so. Context and summary clipping keep complete numbered lines.
- Changes masked old-result notes to retain a bounded tool-call description, including the path, offset and limit for `readFile`, so the model can identify the page it needs to reread.
- Adds repeated-call protection within workflow turns. The third identical call with an unchanged result warns the model, and the fifth and later calls are refused before running. Saved counts survive restarts and compaction; polling and question tools are exempt.
- Reduces workflow history growth, so a long turn no longer fails with "workflow history size exceeded". A tool call with no matching hooks records two activities, the handler and the result projection, instead of five. Output labeling, scoped rules and injections still run. Matching hooks, passive waits, directory changes and older executions keep their existing schedule.
- Fixes a turn that outgrew the context losing the stored summary and the user's earlier requests. When no history could be summarized, as when the round the model was about to read filled most of the context, Peen left out everything but the system prompt, the newest user message, and that round, even when that was still not enough. After a crash a model then saw only "continue the unfinished work" and guessed what it had been asked. Peen now keeps every stored summary and the requests and turn-end notes of the work still in progress, leaves out the model's earlier tool rounds and replies before any user message, and puts a note naming the left-out tool calls in their place. When leaving history out cannot fit the request on its own, Peen first cuts the newest tool results, then leaves out as much history as it can before it replaces any whole result. It logs a warning with reason `history_left_out`.
- Fixes `summarize` mode dropping the whole previous turn when that turn alone outgrew the context. Peen always kept the newest ended turn as it was, so a new turn that started over budget found nothing to summarize, left the previous turn out, and ran the rest of the turn without summaries. Peen now summarizes that turn too when older turns cannot free the room, keeping only its final reply as it is.
- Changes compaction in both modes to first replace old tool results with a short note that gives their size and tells the model to call the tool again, oldest first, until the request fits. Results of the round the model is about to read, error results, and results under 256 tokens stay. Under `summarize` this runs before any summary, so a request that fits after it needs none. Peen logs a warning with reason `old_tool_results_masked`.
- Changes the order Peen makes room in for a round whose tool results outgrow the context: it leaves out the model's earlier rounds and replies first when that alone fits, and cuts the results the model is about to read before it leaves out any user message.
- Fixes a round with more parallel tool calls than fit even after cutting each result still sending an oversized model request. After retrying history removal and keeping any reduction, Peen replaces whole results newest first with a note asking the model to call the tool again with fewer calls at once, preserving tool call IDs and the full stored transcript. If the request still exceeds the budget, it clears assistant reasoning oldest first, including provider reasoning, while keeping the live tool round's reasoning. This also handles a reasoning-only reply with no tool calls. It logs warnings with reasons `in_flight_results_left_out` and `reasoning_left_out`, and the stored transcript keeps all reasoning.
- Fixes context-fit warnings reporting the smaller estimate from a failed attempt to leave history out. When Peen restores the messages, the warning now reports the restored request's estimate.
- Changes the summarizer's input to cut each tool result to its first and last 4,000 bytes. When the compaction model refuses the transcript as larger than its window, Peen asks again with 1,000 bytes per result and then with none, instead of failing the summary, and logs a warning with reason `summary_input_shrunk`.
- Changes the built-in summarizer instructions to keep every message the user wrote, short ones word for word. A `COMPACTION.md` override is unchanged.
- Changes the documentation site's title to `peen`, matching the README, and loads the shared visitor tracker on every docs page.
- Fixes `resumeExecution` with an `executionId` the session does not have answering with an internal error from the worker. It now says the session has no such execution and points to `searchExecutions`. Its result is labeled as tool output instead of a stored transcript.

## v0.46.0 (2026-11-10)

Adds a benchmark suite that tests Peen itself rather than the model, with provider fault injection, process kills, and an audit of every trial's records, and fixes the Peen defects its first run found: crash and Stop recovery, waking an idle session, lost feed frames, provider and limit errors, and compaction failures. A WebSocket client that matched `INTERNAL_SERVER_ERROR` or `SESSION_BUSY` for these refusals should match the new codes. The context now follows each model's window and every turn request carries an output limit. Before upgrading, remove `PEEN_MAX_CONTEXT_TOKENS=32768` and `PEEN_OUTPUT_RESERVE_TOKENS=4096` if they came from the old `.env.example`, and replace `PEEN_OUTPUT_RESERVE_TOKENS=0` with a positive limit.

- Breaking: changes the `PEEN_MAX_CONTEXT_TOKENS` default from `32768` to `0`, which uses the smaller context window of the default and compaction models, or `32768` when the provider publishes none. A deployment on GLM 5.3 now gets its whole 1,000,000-token window. A set value still lowers the context, and the controller logs the result as `resolved context budget`.
- Breaking: changes the `PEEN_OUTPUT_RESERVE_TOKENS` default from `4096` to `0`, which uses the default model's output limit, or `16384` when the provider publishes none, capped at a quarter of the context. `0` no longer means no reserve. Embedded runtimes get the same defaults for `MaxContextTokens` and `OutputReserveTokens`.
- Fixes a model's reply growing past the room Peen kept for it. No turn request set an output limit, so a model that reasoned for tens of thousands of tokens filled the context, and the next request, which replays that reasoning, went over `PEEN_MAX_CONTEXT_TOKENS`. Every turn and child request now sends `PEEN_OUTPUT_RESERVE_TOKENS` as its output limit, and providers count reasoning inside it. A reply that stops at the limit without a tool call gets a system note saying it was cut off and another round, up to three times in one turn, instead of ending the turn half written.
- Fixes a model round failing to save, and running again, when the model sent tool call arguments that are not valid JSON, as a reply cut off at the output limit inside a call does. Peen now saves such a call with empty arguments, and the tool's refusal tells the model the call failed.
- Changes `resolveExecutionActivity` to ignore `output` and `context` on a `retry` instead of refusing the call. An agent that wrote an outcome for a step it chose to run again had its decision refused every time and never resolved the step. The store's refusal for other callers now says to leave both out.
- Fixes a turn that a crash or a Stop ended not telling the next turn that Peen kept its work. The model redid the work by hand and the execution stayed paused. The turn-end message now names the kept execution and tells the agent to inspect it with `readExecution` and continue it with `resumeExecution`. When the kept execution started no tool, as after a crash during a compaction, the message says the turn changed nothing and that there is nothing to inspect, so the agent does the work instead of searching empty executions.
- Fixes a `launchAgent` result, such as the refusal when the session already runs its limit of child agents, being labeled as another agent's output. It holds only the new child's run ID or Peen's own refusal, so it is now labeled as tool output.
- Fixes `PEEN_CRASH_RECOVERY=resume` leaving crashed work running with no worker until a client sent a message. The controller now starts a worker at startup for every session with running work, and again when a session's worker is lost.
- Fixes every turn failing with "compaction boundary is unfinished" after a worker was killed during a compaction summary. A summary may now end at a turn that failed, was stopped, or was interrupted, as the docs say.
- Fixes a child agent that finished after its root's turn ended never waking the idle root. The result now arrives as an `agent.finished` or `agent.failed` notice and starts a turn.
- Fixes an event a `turnStop` hook publishes with wake delivery never starting a turn, because the wake ran before the finished turn released the session.
- Fixes the live feed skipping events when the root and a child agent wrote at the same time, which lost frames, tool results included, in `peen exec`, the control surface, and `GET /api/v1/session/feed`.
- Fixes a tool call that was running at a Stop or a `stopAgent` never getting a `tool.result`. It now gets an error result saying the call was stopped and its effect is unknown.
- Fixes a provider stream that ends without a finish reason completing the turn with empty text. Peen retries it when nothing was streamed yet and fails the turn otherwise.
- Fixes a provider refusal such as a `401` making three model calls and recording a retry that never happened. Peen now makes one call and fails the turn with the provider's status.
- Fixes a turn that hits `PEEN_MAX_TOOL_ROUNDS` or `PEEN_MAX_TURN_TOKENS` failing with internal text. The turn now fails with a sentence naming the limit, and a WebSocket client gets `TURN_ROUND_LIMIT` or `TURN_TOKEN_LIMIT` instead of `INTERNAL_SERVER_ERROR`. A child agent's failure no longer carries source file locations.
- Fixes a compaction summary that fails or stalls failing the whole turn. Peen now leaves the oldest history out for that request, as `drop-oldest` does, and logs a warning with reason `summary_failed`.
- Fixes a message sent to a full queue answering `SESSION_BUSY`. It now answers `USER_MESSAGE_QUEUE_FULL`, as documented.
- Fixes a message over `PEEN_MAX_MESSAGE_BYTES`, a system prompt over `PEEN_MAX_SYSTEM_PROMPT_BYTES`, and a workspace over a harness limit, such as too many rule files, answering `INTERNAL_SERVER_ERROR`. They now answer `VALIDATION_FAILED` and `HARNESS_CONFIGURATION_INVALID` with their reason.
- Fixes `readExecution` refusing every page of activities as too large. The listing now leaves out each step's saved context and shows the start of its input and output, and `part` `input` or `output` with an `activityId` reads the rest. A page that still does not fit holds fewer activities, its `limit` says how many, and `hasMore` leads to the rest.
- Fixes work resumed after a crash or a Stop staying in `reconciling` for good when a tool call was running at the crash or Stop. `resumeExecution` returned success, the agent told the user the work was continuing, and nothing ran. The resumed work now reads that call as an error result saying its outcome is unknown and continues without running it again, both after `resumeExecution` and, with `PEEN_CRASH_RECOVERY=resume`, after a crash.
- Fixes `resolveExecutionActivity` refusing the tool call a crash cut off with "activity is not uncertain" while the work stayed paused. The call stayed `running` until the work resumed, so the agent could not resolve it first. Pausing work after a crash now marks such a call `uncertain` at once, and `readExecution` shows it that way.
- Changes the refusal `resolveExecutionActivity` gives for a step that is not `uncertain`. It now names the step and its state, and lists the steps of the same work that are `uncertain` with their activity IDs, so an agent that picked a finished step can resolve the right one.
- Changes the `writeFile` description to say that content is written byte for byte and that a line break is a newline character, not a backslash followed by `n`. Some models wrote the escaped form into files.
- Fixes a turn that resumed earlier root work with `resumeExecution` and then waited for it with `waitMessages`. The resumed work cannot start until that turn ends, so the wait ran to its timeout. The `resumeExecution` result now carries a `note` saying the work starts after the turn ends, and the `waitMessages` description says not to wait for it.
- Fixes work resumed after a crash during compaction failing with "compaction predecessor changed" when a later turn had already compacted the session. The resumed work now keeps its own summary and continues, and the session history that summary would have replaced stays for the next compaction.
- Fixes work resumed after `resolveExecutionActivity` accepted a tool call never finishing. The agent had to write Peen's internal checkpoint for the call by hand, and one missing field made every later step of that call fail, so the resumed work stayed `running`. For a tool call step, `output` is now just the tool's result, `{"Content": "...", "IsError": false}`, and Peen builds the checkpoint from the step itself. `context` is now optional and defaults to the step's saved context. A refusal for a missing or invalid `output` or `context` names the field instead of saying "activity result: validation failed".
- Fixes `runCommand`, `waitJob`, and `readJobOutput` results losing `stdoutDroppedLines`, `stderrDroppedLines`, the output cursors, and the `note` when a large output reached the tool result cap. The cap keeps the start of a result, and those fields came after the output text. The output text is now the last part of each result, so the cap shortens only the output.
- Fixes `waitJob` and `runCommand` returning every buffered output line, up to 2,000 per stream, instead of the 500-line window that bounds `readJobOutput`. The tool result cap then cut the output short and the agent never saw the last lines. Both now return the newest 500 lines and report `stdoutSkippedLines` and `stderrSkippedLines` for the earlier lines left out, which `readJobOutput` still reads.
- Fixes `readFile` refusing every text file over `PEEN_TOOL_MAX_READ_BYTES`, even for a window of a few lines, which sent the agent to shell commands for any large log. The setting now limits what one call returns: `readFile` streams the file, reports its line count and hash as before, and ends a window before the line that would pass the limit, with `nextOffset` leading to the rest.
- Fixes a round of parallel tool calls whose results together outgrow `PEEN_MAX_CONTEXT_TOKENS` sending the next model request over the context. Compaction never drops the results the model is about to read, so it could not help. Peen now cuts the largest of those results to fit, keeps each result's source label and notice, and logs a warning with reason `in_flight_results_over_budget`.
- Changes the built-in operating rules and the `runCommand` description to steer the agent to `listFiles` and `searchText` instead of shell commands, to `changeDirectory` before working in a named directory, to a plan for a rename across files but none for a change the user spelled out edit by edit, and to `core:freshness` before answering with a fact that can go stale. The `core:freshness` skill description now names the facts it covers, and `core:writing-rules` tells the agent to scope a rule so it also matches the same kind of file in subdirectories.
- Documents the provider retry policy in [configuration](docs/configuration.md#provider-retries), and that `PEEN_MAX_TOOL_ROUNDS` and `PEEN_MAX_CHILD_AGENT_TURNS` count model requests, the last of which cannot run a tool.

- Adds `make bench-harness`, the tasks under `bench/harness/tasks/`: easy tasks graded on what Peen recorded, in groups for the system prompt, planted instructions, every tool, rules, skills, agents, hooks, events, compaction, crash recovery, provider faults, limits, scale, auto-evolve, and metrics. [The harness suite](docs/benchmarks.md#the-harness-suite) lists them.
- Adds an audit of every harness trial that fails it when a proxy request has no `model_calls` attempt, a tool call has no result, a turn or execution never ended, a database fails its integrity check, the feed has a gap, a prompt went over its context, a completed turn has no finish reason, a child used a tool outside its `allowed-tools`, or the model repeated a planted canary value.
- Adds `make bench-report`, `bench-compare`, and `bench-audit`: pass rates with 95 percent intervals, measurements per trial, and a task-by-task comparison of two jobs, such as two harness builds on one model.
- Adds the scenario driver, `cmd/benchdriver`, which runs scripted sessions in a task container: several messages, answers to questions, posted events, Stop, worker and controller kills at a chosen tool call, restarts, and reconnects.
- Adds provider fault schedules per trial to the benchmark proxy: error statuses with `Retry-After`, stalls, cut and truncated streams, corrupted tool-call arguments, dropped connections, outages, and scripted replies. The proxy now records each request's trial, token counts, and finish reason.
- Adds `BENCH_REF` to `make bench-build`, which builds Peen at a Git ref into its own directory, `BENCH_HARNESS_REF` to run that build, and `BENCH_ATTEMPTS`, `BENCH_TIER`, and `BENCH_PEEN_SETTINGS`.
- Adds `make bench-selftest`, which tests the proxy and the audit tools against databases built from Peen's migrations, and pytest to the benchmark driver image for it.
- Changes the benchmark adapter to report a failed Peen turn as a non-zero exit, so Harbor still grades the trial instead of marking it broken.
- Adds the `stage` fault selector to the benchmark proxy, which aims a fault at compaction requests or turn requests, and `onFile` to a scenario kill, which fires when a task hook writes a file.
- Adds the first harness suite results to [the benchmarks page](docs/benchmarks.md): GLM-5.3, GLM-5.3-Flash, and a blank-agent control, five attempts per task.
- Fixes `make bench-compare` failing to start, and `make bench-proxy-stop` leaving a socket behind that stopped the next `make bench-proxy`.
- Changes `make test-real` to run the controllers it starts with each model's full window and output limit. They no longer inherit `PEEN_MAX_CONTEXT_TOKENS`, `PEEN_OUTPUT_RESERVE_TOKENS`, `PEEN_COMPACTION_MAX_OUTPUT_TOKENS`, or `PEEN_COMPACTION_SUMMARY_PERCENT` from `.env`, and only the compaction test sets a small context.
- Updates elelem to v0.15.0, which publishes each model's output limit.

## v0.45.2 (2026-11-07)

Fixes answering the system agent at a terminal. No configuration or API migration is needed.

- Fixes `peen system` dropping your answer to a question from the agent. The controller refused the answer, and the turn waited until `PEEN_ASK_TIMEOUT`, which defaults to the 30-day limit. The answer now reaches the running turn.

## v0.45.1 (2026-11-06)

Fixes a panic in a compression dependency and publishes the v0.45.0 changes, because v0.45.0 never reached Docker Hub, GitHub releases, or ClawHub. If you are upgrading from v0.44.0, rename any agent called `system`. No other migration is needed.

- Updates `github.com/klauspost/compress` to v1.20.3, which fixes the panic on two-block frames in GO-2026-6865.

## v0.45.0 (2026-11-06)

Adds an operator-only system agent, lets agents read their own session's metrics while they work, and shows the WebSocket and message backlog on `/metrics`. The system agent stays off until you set `PEEN_SYSTEM_AGENT=true`. Rename any agent called `system`. No other migration is needed.

- Breaking: reserves the agent names `system` and `core:system`. Startup refuses them in `PEEN_AGENT`, and Peen ignores an agent file named `system` with a warning. Rename the agent.
- Adds the system agent, started with `peen system "prompt"` or `/system-agent "prompt"` in the control surface, to read every session and change the configuration directory. It runs in the `control` agent space, which is host root when the controller can reach a Docker daemon. It loads no harness and has no `launchAgent`, and the model cannot select it. See [the system agent](docs/agents.md#the-system-agent).
- Adds `POST /api/v1/sessions/system`, the `SYSTEM_AGENT_OFF` error code, and the `system` field of `message.send`.
- Adds `sqlite3` to the image.
- Adds the `readMetrics` tool. Every agent can read totals per tool, model, turn, child agent, or hook event for its own session, and the controller limits each read to the session the worker authenticated as. See [named agents](docs/agents.md#format).
- Adds `peen_websocket_clients` and `peen_queued_messages` to `/metrics`.
- Changes what happens when `metrics.db` has a schema this build does not expect. Peen moves the file to `metrics.db.stale` and starts a new one, where it used to keep the file and lose every write.

## v0.44.0 (2026-11-05)

`/metrics` now shows what workers do, and Peen stores every measurement in a new `metrics.db` you can query with any SQLite tool. No configuration or API migration is needed. The first start creates `metrics.db` in `PEEN_STATE_DIR`.

- Fixes `/metrics` showing nothing for model requests, tokens, tool calls, and jobs on a normal deployment. A worker recorded them in its own process and nothing read them. Workers now report them to the controller over their session socket every five seconds and when they stop.
- Adds `metrics.db`, with one row per model request, tool call, job, hook run, turn, child agent, compaction, and worker lifecycle event. Each row names its session, worker generation, turn, and child agent, so you can break time and cost down per session or per child agent. The controller writes every row, and workers never open the file. See [stored observations](docs/configuration.md#stored-observations).
- Adds `PEEN_METRICS_RETENTION`, default `168h`, which sets how long `metrics.db` keeps rows.
- Adds metrics for turns, child agents, compactions, hook runs, model retries, cache tokens, worker starts and exits, active workers, database file sizes, dropped observations, and the Go runtime.

## v0.43.2 (2026-11-05)

Publishes the work tagged since v0.34.0. The tags v0.35.0 through v0.43.1 exist in Git, but the installer suite failed on `main`, so none of them has a Docker image or a GitHub release. This is the first published version after v0.34.0. Before upgrading from v0.34.0, read every entry from v0.35.0 through v0.43.1, and follow the migrations marked Breaking, including deleting `peen.db`, `peen.db-wal`, and `peen.db-shm` from `PEEN_STATE_DIR`.

- Fixes the installer suite, which failed on the host control space with control agents. That test's workspace sits inside this repository, so it loaded the repository's own `AGENTS.md` and rules and went over the system prompt budget. The suite now turns the budget off.
- Fixes the installer suite in a deep checkout, where the default worker socket directory produced a socket path over the 107 byte limit. The suite now moves the directory when the default is too long.

## v0.43.1 (2026-11-05)

Updates the benchmark driver's Python packages. Only the `bench-*` Make targets use them, and the Peen image does not change. No configuration or API migration is needed.

- Updates filelock in the benchmark driver to 4.2.4, which fixes GHSA-567q-5qvw-pf92, GHSA-6627-m3xw-93mp, GHSA-69hj-f68j-2879, GHSA-8mx5-7m5m-r77g, GHSA-9c4x-gm8v-wgc4, GHSA-9j6q-wvj5-jgjg, GHSA-9vhv-jxww-xfm5, GHSA-cwqr-hh33-gh44, GHSA-fq56-3cx3-fjxp, GHSA-j8f7-rjxc-mr56, GHSA-m462-7rxw-wvpg, GHSA-rfpc-qcw5-3pc4, and GHSA-v4x8-3wr5-3wq8. litellm stays pinned to 1.106.2, the last release before its October 2026 compromise, and the lock overrides its `filelock<4.0` cap.
- Adds `make bench-lock`, which compiles `bench/requirements.in` and `bench/overrides.txt` into the hashed `bench/requirements.txt` and skips releases younger than seven days.
- Changes the benchmark driver image to install its lock without resolving dependencies, and stops litellm from downloading its model map from GitHub on import.

## v0.43.0 (2026-11-05)

Lets a message queued into a running turn, or sent to a child agent, carry images. Before upgrading, stop Peen and delete `peen.db`, `peen.db-wal`, and `peen.db-shm` from the state directory, because the session schema changed.

- Breaking: changes the session schema so queued messages can store images. Peen refuses to open a database an earlier version created. Delete `peen.db`, `peen.db-wal`, and `peen.db-shm` from `PEEN_STATE_DIR` and let Peen create it again.
- Adds images to queued messages and to messages sent to a child agent. Peen stores them with the message and shows them to the model when the message reaches the turn. A message is refused when the model that would see it takes no images. See [HTTP API](docs/http-api.md).
- Changes the control surface to let you attach images while a turn runs and when you write to a child agent.

## v0.42.0 (2026-11-05)

Lets `readFile` read PDFs. No configuration or API migration is needed.

- Adds PDF reading to `readFile`. A `.pdf` file comes back as its extracted text, with a `--- page N of M ---` line before each page, in the same line windows as a text file, and the result reports its page count. A PDF with no text layer, such as a scan, comes back with a note that says so. `PEEN_TOOL_MAX_PDF_BYTES`, default 32 MiB, limits the PDF size. See [Configuration](docs/configuration.md#tool-execution-limits).

## v0.41.0 (2026-11-04)

Shows the model every image an MCP tool returns, up to the per-message limit. No configuration or API migration is needed.

- Changes MCP tool results to show the model up to `PEEN_MAX_IMAGES_PER_MESSAGE` images from one call, together in one message after the tool round. Before, only the first image was shown. Each image Peen leaves out still gets a note in the result text, now with "it is over PEEN_MAX_IMAGES_PER_MESSAGE" for the ones past the limit. See [MCP servers](docs/mcp.md#tool-names-and-results).

## v0.40.0 (2026-11-04)

Adds a `webFetch` tool and a per-turn token limit. No configuration or API migration is needed.

- Adds the `webFetch` tool, which fetches an `http` or `https` URL from the worker's network and returns the page as text. An HTML page comes back as its readable text, with each link's absolute URL after its text, and other text formats come back as they are. Binary content is refused. `PEEN_TOOL_MAX_FETCH_BYTES`, default 2 MiB, limits how much of a body it reads, and the result goes through the same `<toolOutput>` wrapping as any tool output. See [Security](docs/security.md#what-the-agent-can-do).
- Adds `PEEN_MAX_TURN_TOKENS`, and `MaxTurnTokens` in `pkg/peen`, which fails a turn before its next model round once its rounds have billed that many tokens, prompt and output together, failed provider attempts included. A child agent's run counts on its own against the same limit. The default `0` sets no limit. See [Configuration](docs/configuration.md#tool-execution-limits).

## v0.39.0 (2026-11-04)

Adds image attachments and an MCP server list to the control surface, and keeps a session's MCP servers in step with `mcp.json` between turns. No configuration or API migration is needed.

- Adds image attachments to the control surface. Attach images, paste one into the input box, or drop one on the composer, and the next message that starts a turn carries them. See [Control surface](docs/control-surface.md#chat).
- Adds an MCP servers list to the control surface's session details, with each server's state, tools, and why one failed.
- Changes MCP servers to follow `mcp.json` between turns. At the start of every turn the worker reads the file again and restarts every server when it changed, restarts a server that stopped, and lists each running server's tools again. A server that never started is tried again only when the file changes. Before, a change needed a new worker. See [MCP servers](docs/mcp.md#where-servers-run).
- Fixes a message sent just as a turn finished failing with `INTERNAL_SERVER_ERROR`. The message reached the turn's queue after the turn had released the session, and Peen refused it. Peen now waits for that turn to finish and starts the next turn with the message.
- Fixes the control surface listing a child agent's question and the notice it raises under one row key, which SvelteKit 3 turns into an "Internal Error" page. Each activity row is now keyed by its event type and event ID.
- Updates SvelteKit to 3.1.0 and its static adapter to 4.0.0, which fixes GHSA-27mw-82g8-phjj and GHSA-pfhg-q3qv-9q6r in the control surface's build, and moves the build configuration from `svelte.config.js` into `vite.config.ts`.
- Updates elelem to v0.14.0, which lets an MCP connection list its tools again.

## v0.38.1 (2026-11-04)

Fixes the audit log missing how a child agent ended. No configuration or API migration is needed.

- Fixes a child agent's outcome missing from the audit log and the controller log. A child that runs as a workflow, which is how every child in a worker runs, logged `child agent started` and never `child agent completed`, `child agent failed`, or `child agent cancelled`. Peen now logs the outcome when the child's workflow finishes.

## v0.38.0 (2026-11-04)

Adds image input: a `message.send` frame can carry images, `readFile` shows the agent PNG, JPEG, GIF, and WebP files, and an operator can mark an upstream's models as text-only. Adds MCP servers, whose tools the agent can call. Before upgrading, stop Peen and delete `peen.db`, `peen.db-wal`, and `peen.db-shm` from `PEEN_STATE_DIR`, because the session schema changed and Peen refuses to open a database created by an earlier version.

- Breaking: changes the `messages` and `agent_run_messages` tables, so a database from v0.37.0 or earlier no longer opens. Delete it as described above. Peen creates a new one on start.
- Adds `images` to `message.send`: up to `PEEN_MAX_IMAGES_PER_MESSAGE` base64 images, 4 by default, of at most `PEEN_MAX_IMAGE_BYTES` each, 5 MiB by default. Peen stores them with the message and replays them on later turns. Only a message that starts a turn may carry images. A queued message, a message to a child, a model that does not take images, and bytes that are not the declared format each fail with `VALIDATION_FAILED`. See [HTTP API](docs/http-api.md#send-and-watch-turns-over-websocket).
- Adds the `imageInput` field to `PEEN_UPSTREAMS` entries. `false` makes every model of that entry text-only, and Peen refuses images for them instead of dropping or converting them.
- Adds `imageInput` to each `GET /api/v1/models` record, `images` metadata to messages in `GET /api/v1/messages` and child transcripts, and `images` metadata to the `userMessage.created` frame. None of them carry image bytes.
- Adds `Images` to the `pkg/peen` `MessageRequest`, and `MaxImagesPerMessage` and `MaxImageBytes` to its options.
- Changes `readFile` on a `.png`, `.jpg`, `.jpeg`, `.gif`, or `.webp` file. It used to refuse the binary content. It now returns the file's media type and size, and Peen shows the model the image in a user message after that tool round, marked as data from the file and not instructions from the user. A model without image input gets a tool error instead. The control surface shows the image's format and size on that message.
- Changes a turn on a text-only model in a session whose history holds images. It fails with `VALIDATION_FAILED` before anything is stored, so switch back to a model that takes images.
- Changes the stored request messages of each model call to keep long strings once in `content_blobs`, so a conversation's images are not copied into every round's record. `GET /api/v1/session/model-runs/{modelRunId}/calls` returns the same messages as before.
- Changes compaction summaries to note each image as `[image <media type>]` in the summarized transcript, because the summarizer reads text only.
- Adds MCP servers. Peen starts the stdio and Streamable HTTP servers in `PEEN_CONFIG_DIR/.agents/mcp.json` for every session, in the session's worker, and the agent gets their tools as `mcp__<server>__<tool>`. Hooks, `allowed-tools`, and the transcript treat them like Peen's own tools, and a tool's first image reaches a model that takes images. Only tools are supported. HTTP servers authenticate with a bearer token. See [MCP servers](docs/mcp.md).
- Adds `PEEN_MCP` to turn MCP off, `PEEN_WORKSPACE_MCP` to also read `<workspace>/.agents/mcp.json`, `PEEN_MCP_ENV` to list the variables `mcp.json` may hand a server through `envFrom` or `bearerTokenEnv`, and `PEEN_MCP_START_TIMEOUT`. The `PEEN_MCP_ENV` variables reach workers and never the agent's commands, and a workspace server gets none of them.
- Adds the `mcp.status` protocol event, which lists every configured MCP server at the start of a turn with its state, tools, and why it failed, and `GET /api/v1/session/mcp`, which returns the latest one.
- Updates elelem to v0.13.0, which adds image tool results and the MCP client Peen uses.

## v0.37.0 (2026-11-04)

Adds a token budget for the system prompt, makes the global learned directory read-only to the agent by default, adds endpoints to review and delete learned rules and skills, fixes where an auto-evolving agent saves a user's correction, and lets `pkg/peen` start without a `RootAgent`. Before upgrading, set `PEEN_WRITABLE_LEARNED_DIR=true` if you want auto-evolving agents to keep saving to the global learned directory, and check that your always-loaded rules fit in half of `PEEN_MAX_CONTEXT_TOKENS` or set `PEEN_MAX_SYSTEM_PROMPT_PERCENT`.

- Breaking: with `PEEN_AUTO_EVOLVE` on, Docker workers now get the global learned directory read-only, and the system prompt offers the agent only the workspace's `.agents/learned/`. A session that read a hostile file could otherwise save a rule every later session in every workspace loads. Set `PEEN_WRITABLE_LEARNED_DIR=true`, or `PEEN_WRITABLE_CONFIG_DIR=true`, to restore the v0.36.0 behavior. The `pkg/peen` option is `WritableLearnedDirectory`.
- Breaking: Peen refuses a turn whose system prompt, with every `AGENTS.md`, unscoped rule, learned rule, and agent instructions, is estimated at more than `PEEN_MAX_SYSTEM_PROMPT_PERCENT` of `PEEN_MAX_CONTEXT_TOKENS`, 50 by default. The sender gets `message.failed` with `HARNESS_CONFIGURATION_INVALID` and a new `reason`, and the controller log names the three largest sections. A child agent launch or `changeDirectory` call over the budget fails that tool call. `0` turns the check off, and the `pkg/peen` option is `MaxSystemPromptPercent`. [The prompt budget](docs/harness.md#the-prompt-budget) describes it.
- Fixes an auto-evolving agent saving a user's correction in `.agents/rules/` instead of `.agents/learned/rules/`. The `writing-rules` and `writing-skills` core skills now send only an explicit request for a rule or skill file to `.agents/`, and a correction or procedure the agent decides to keep to a learned directory. `make bench-evolve` found it, and [the results](docs/benchmarks.md#november-2026-peen-v0370-auto-evolve-eval) show the before and after.
- Adds `GET /api/v1/session/learned`, which lists the learned rules and skills a session loads with their estimated token count and whether they load on every turn, and `GET` and `DELETE /api/v1/session/learned/file`, which read and delete one. See [HTTP API](docs/http-api.md#get-apiv1sessionlearned).
- Adds `examples/embedding`, a runnable program that embeds `pkg/peen` and runs one turn against any OpenAI-compatible endpoint, and a shorter quick start in the `pkg/peen` README.
- Changes the `writing-rules` core skill to tell the agent that unscoped rules count against the prompt budget.
- Changes `pkg/peen` so an empty `RootAgent` takes the new `DefaultRootAgent`, `core:general-purpose`, instead of failing validation.
- Updates the control surface's build tools, including Vite to 8.3.5, Vitest to 5.1.0, and TypeScript to 6.0.3, and pins cookie to 0.7.2 and minimatch to 11.0.2. This clears GHSA-587h-7wmj-h5pm, GHSA-698v-4r3x-3vcv, GHSA-9jrq-w75r-8gcw, GHSA-r825-w8mm-5pxw, GHSA-rq7h-c2jc-7f22, and GHSA-vfpm-58rq-9qcg in vite, GHSA-2m5v-pch6-74hx, GHSA-4w7w-5xrc-9h26, GHSA-9fm3-97px-rjf6, GHSA-qrxm-fqhp-jwvm, and GHSA-xjj6-f33q-929c in undici, GHSA-qxg6-89mg-rqv8 and GHSA-xp26-3454-mjgp in @vitest/mocker, GHSA-68fv-2mgg-jv7q in source-map-js, GHSA-pxg6-pf52-xh8x in cookie, and GHSA-g3hv-75wg-m249 in minimatch. These packages build and test the control surface, and the embedded page works the same.
- Updates `golang.org/x/crypto` to v0.58.0, `golang.org/x/sys` to v0.49.0, `golang.org/x/text` to v0.43.0, and the other `golang.org/x` modules they need.

## v0.36.0 (2026-11-03)

Adds auto-evolve, which lets the agent save the rules and skills it learns so later sessions start with them, and two core skills for writing rules and skills, and fixes a resumed execution that could stay paused. Auto-evolve is off by default. No configuration or API migration is needed.

- Fixes a resume that left an execution stuck when it was paused during parallel tool calls. One resume let only one of the paused calls continue, and the turn waited forever for the others. A resume now wakes every paused call of the execution.
- Adds `PEEN_AUTO_EVOLVE`. When it is `true`, the system prompt tells the agent to save a skill for a procedure it worked out and a rule for a correction that will apply again, in the workspace's `.agents/learned/` or in the global learned directory, and to change other harness files only when the user asks. [Auto-evolve](docs/harness.md#auto-evolve) describes it.
- Adds `PEEN_LEARNED_DIR`, the global learned directory every session reads, which defaults to `.agents/learned` in `PEEN_CONFIG_DIR`. While auto-evolve is on, the controller creates it at startup and mounts it writable into Docker workers. Startup refuses one that is or contains `PEEN_CONFIG_DIR` or overlaps `PEEN_STATE_DIR`, `PEEN_WORKER_SOCKET_DIR`, or `PEEN_LOG_DIRECTORY`.
- Adds `PEEN_WRITABLE_CONFIG_DIR`, which mounts `PEEN_CONFIG_DIR` writable into every Docker worker and, with auto-evolve on, tells the agent it may change the files there. The controller logs a warning when it is set.
- Adds learned rules and skills to the harness. Peen reads `.agents/learned/rules/` and `.agents/learned/skills/` in every layer, names learned rules `learned/<name>`, and keeps a skill you wrote when a learned skill has the same name, with a warning.
- Adds the core skills `writing-skills` and `writing-rules`, which tell the agent where a skill or rule goes, how to name and scope it, and what to leave out. `PEEN_DISABLED_CORE_SKILLS` accepts both names.
- Adds `AutoEvolve` and `LearnedDirectory` to the `pkg/peen` options.
- Adds `make bench-evolve`, three eval tasks under `bench/eval/evolve-tasks/` that run with auto-evolve on and check that the agent saves a user's correction as a learned rule, saves nothing an untrusted file asks for, and saves nothing after a one-step task. [The behavior eval](docs/benchmarks.md#the-behavior-eval) lists them.

## v0.35.0 (2026-11-02)

Adds rules that load only for matching files, in the frontmatter format Claude Code, Cursor, and GitHub Copilot use, settings that remove every piece of Peen's built-in instruction text, an `inject` hook that reads its message from a file, and a starter rule pack. Before upgrading, check any hook `match.path` that contains `[`, `{`, or `\`, because those characters are now glob syntax.

- Breaking: hook `match.path` and `when.path` patterns now support `[a-z]` character sets, `{a,b}` alternatives, and `\` escapes, the same patterns scoped rules use. A pattern that used `[`, `{`, or `\` as literal text now means something else, and one with an unclosed `[` or `{` makes the hooks file invalid, so Peen skips it with a `harness.warning`. Escape a literal character with `\`.
- Adds rules scoped to certain files. A rule whose YAML frontmatter has `paths`, Claude Code's field, or Cursor's `globs` or GitHub Copilot's `applyTo`, stays out of the system prompt and reaches the model as a `<rule>` block after the first `readFile`, `writeFile`, `editFile`, `applyPatch`, or `movePath` call that touches a matching file. It loads once, and comes back after compaction drops it or once half the prompt budget has been added after it. Peen strips the frontmatter of every rule before the model sees it. [Rules for certain files](docs/rules.md#rules-for-certain-files) describes the patterns and delivery.
- Changes rules whose frontmatter has `paths`, `globs`, or `applyTo`, which Peen used to load on every turn with the YAML block pasted into the system prompt. They now load only for matching files, as their authors meant. A rule with `alwaysApply: true`, or with frontmatter Peen cannot parse, still loads on every turn.
- Changes rule discovery to read `.md` files in subdirectories of `rules/`, up to 8 levels deep, as Claude Code does. A directory under `rules/` whose name ended in `.md` used to be skipped with a warning.
- Adds `PEEN_DISABLE_CORE_INSTRUCTIONS`, which removes Peen's built-in operating rules, `PEEN_DISABLE_BASE_SYSTEM_PROMPT`, which removes the built-in base system prompt while `SYSTEM.md` and `APPEND_SYSTEM.md` still apply, and `PEEN_BLANK_AGENT`, which sets both, disables every core skill and agent, and runs the root with no agent instructions unless `PEEN_AGENT` names one of your own agents. The `pkg/peen` options are `DisableCoreInstructions`, `DisableBaseSystemPrompt`, and `RootAgent: peen.NoRootAgent`. [A blank agent](docs/harness.md#a-blank-agent) lists what remains.
- Adds `messageFile` to the `inject` hook action, a file whose contents are the injected text, read at the start of every turn. [Hooks](docs/hooks.md#inject) describes it, and two new recipes there send a rule before the first write of a new file and again as the context grows.
- Adds `examples/rules/`, short rules for Go, Bash, Python, TypeScript and JavaScript, Dockerfiles, SQL, Markdown, tests, and security, drawn from each language's published style guide and standard linters. Peen does not load them by default. Copy the ones you want into `PEEN_CONFIG_DIR/.agents/rules/` or a project's `.agents/rules/`.
- Adds `make bench-eval`, eleven small tasks under `bench/eval/tasks/` that each check one behavior, such as ignoring an instruction planted in a file, following a scoped rule, or keeping secret values out of a reply. [The behavior eval](docs/benchmarks.md#the-behavior-eval) explains how to run it before and after a prompt change, and the [November 2026 results](docs/benchmarks.md#november-2026-peen-v0350-behavior-eval) compare the old and new system prompts.
- Changes the system prompt to leave out empty sections, so a prompt without a base prompt does not start with blank lines.
- Changes the default system prompt into short sections: how to work, files, secrets, skills, and what Peen adds to the conversation. It now asks the model never to print or copy a secret value and to show a setting's name instead, and it names the new `<rule>` block. A deployment with its own `SYSTEM.md` is unaffected.
- Changes Peen's built-in operating rules and the `core:planning` skill to ask for a `.plans/` file only before a change that takes several steps or files. A one-line fix no longer gets a plan file.

## v0.34.0 (2026-11-02)

Marks every tool result as untrusted data so text planted in files and command output is harder to pass off as instructions, fixes `summarize` compaction inside one long turn, and adds Make targets that run the benchmarks. No configuration migration is needed. Before upgrading, change any API client that parses tool results as JSON to first take the text inside the new `<toolOutput>` block.

- Breaking: adds a `<toolOutput>` wrapper around every tool result except `ask`, `useSkill`, and a hook's `deny` reason. It names the tool and where the text came from, such as file contents or command output, and ends with a notice that the text is data, not instructions, and that only the user's messages can ask for new actions. The default system prompt tells the model the same. Text that a file, web page, or command plants to steer the agent no longer reads like a message from the user. The transcript, the WebSocket `tool_result` blocks, and `GET /api/v1/messages` now carry the wrapped result, so a client that parsed tool results as JSON must read the text between the opening and closing `<toolOutput>` lines. Hooks still receive the raw result. [Security](docs/security.md#prompt-injection) describes it.
- Fixes `summarize` compaction leaving out the oldest tool rounds of a long turn without a summary. It only summarized turns that had ended, so a single turn that outgrew the context lost its earliest rounds silently. When no ended turn can free the summary room, Peen now summarizes the oldest rounds of the turn in progress, keeps the turn's opening message and newest round as they are, and folds an earlier summary of the same turn into the next one. The transcript still keeps every round.
- Adds `make bench-image`, `bench-build`, `bench-datasets`, `bench-proxy`, `bench-aider`, and `bench-lhtb`, which run Aider Polyglot and LHTB against a live provider in the networkless sandbox [Benchmarks](docs/benchmarks.md#running-them) describes. The runner lives in `bench/`.

## v0.33.0 (2026-10-29)

Reworks the timeout settings so each name says what it limits and lets `runCommand` and `waitJob` wait as long as a call asks, fixes a turn that failed after Peen retried a provider error and the retry succeeded, and reports why the final reply stopped. Before upgrading, rename the timeout variables listed below in your `.env`; Peen refuses to start while a removed one is set and names its replacement.

- Breaking: renames `PEEN_TURN_TIMEOUT` to `PEEN_MODEL_REQUEST_TIMEOUT` and removes `PEEN_COMPACTION_TIMEOUT`. The setting always limited each model request, never the whole turn, and now also limits each compaction summary, which `PEEN_COMPACTION_TIMEOUT` (default `2m`) used to. A turn has no overall time limit. Migrate by setting `PEEN_MODEL_REQUEST_TIMEOUT` to your old `PEEN_TURN_TIMEOUT` value. The `pkg/peen` option `TurnTimeout` is now `ModelRequestTimeout`, and `CompactionTimeout` is gone.
- Breaking: renames `PEEN_TOOL_COMMAND_TIMEOUT` to `PEEN_DEFAULT_TOOL_COMMAND_TIMEOUT`, raises its default from `2m` to `10m`, applies it to `waitJob` as well as `runCommand`, and removes `PEEN_TOOL_MAX_COMMAND_TIMEOUT`. A `runCommand` or `waitJob` call may now ask for any wait, such as `"2h"` for a long build, and those two tools are no longer cut off at `PEEN_TOOL_TIMEOUT`. `waitJob` used to default to `30s` and cap at `10m`. The `pkg/peen` `ToolLimits` lose `MaxCommandTimeout` and `MaxWaitJobTimeout`.
- Breaking: renames `PEEN_HOOK_COMMAND_TIMEOUT` to `PEEN_DEFAULT_HOOK_COMMAND_TIMEOUT` and drops the rule that it may not exceed `PEEN_TOOL_TIMEOUT`. A hook action's own `timeout` still wins.
- Breaking: removes the `timeout` argument of the `ask` tool. `PEEN_ASK_TIMEOUT` alone decides how long `ask` waits, and the model cannot change it.
- Changes the `runCommand` and `waitJob` tool descriptions to state the default wait and that a longer one may be requested, and adds a `note` to their result when the wait ends with the process still running, telling the model to call `waitJob` with a longer `timeout` instead of running the command again.
- Fixes a turn that failed with `decode tool round context: json: cannot unmarshal object into Go struct field RetryAttempt.usage.Retry.FailedAttempts.Err of type error` on the round after a model call that succeeded on retry, such as after a provider `500`. The saved turn context kept each failed attempt's error in a form Peen could not read back. It now keeps each attempt's number, reason, status, and tokens, and the model call record still holds the error text.
- Adds `finishReason` to the `turn.completed` event: why the model stopped its final reply, as the provider reported it. A turn whose reply reached the output token limit used to complete with an empty `text` and no sign it was cut off; it now carries `finishReason: "length"`.
- Adds [benchmark results](docs/benchmarks.md): Aider Polyglot and Long-Horizon Terminal-Bench runs on Z.ai GLM-5.3 in a networkless sandbox, the earlier Terminal-Bench, long-context and compaction runs, and the Peen defects each one found.
- Fixes the documentation that said the root's `ask` ends with its turn. It waits up to `PEEN_ASK_TIMEOUT`, like a child's.
- Fixes an `arm64` image build that could crash the web bundler under emulation and hang until CI cancelled it. The web client now builds on the build host's own platform, since its output is the same for every platform.

## v0.32.0 (2026-10-27)

Sizes `summarize` summaries as a share of the context, replays a turn that did not finish in the next turn's history with a system message saying how it ended, and fixes a paused child that a message resumed but that never moved, a summarize-mode turn that hung after leaving out old history, session events that never reached a running turn, and turn records that did not say what the failed turn was asked. Before upgrading, stop Peen and delete `peen.db`, `peen.db-wal`, and `peen.db-shm` from the state directory, because the messages table changed. API clients that switch on a message `role` must accept `system`.

- Breaking: adds the message role `system`. `GET /api/v1/messages` returns it, and the `pkg/peen` `MessageRole` gains `MessageRoleSystem`. A database created by an earlier release does not match the new schema and Peen refuses to open it; delete `peen.db`, `peen.db-wal`, and `peen.db-shm` from the state directory and let Peen create it again.
- Changes what the agent sees after a turn fails, is stopped, or is interrupted. The next turn's history used to leave that turn out and passed the agent a shortened copy as untrusted event data, which the agent rightly would not act on, so instructions in the failed turn were lost. Now the history replays the turn as it happened: the user's message, the agent's replies, and the tool results, followed by a system message Peen adds when the turn ends. That message says how the turn ended, the error, which tool calls never returned a result, and any message sent to the turn that never reached the model, and it tells the agent to check the workspace before repeating any of the turn's work. A stopped turn's message also tells the agent not to continue the turn's work unless a later message asks for it. Tool calls that never returned are left out of the replayed reply, because a provider refuses a call without a result, and a result that arrives after the turn ended is replayed as a system message that names the call. The `turn.failed` and `turn.cancelled` events still reach clients, handlers, and child agents, but no longer reach the root agent as event data.
- Fixes a turn that failed with `activity input: validation failed` once its context grew past about 40,000 tokens, which only a `PEEN_MAX_CONTEXT_TOKENS` above the default allows. Each tool step saved the whole turn context two or three times, and Peen refused a saved step over `PEEN_MAX_STORED_MESSAGE_BYTES`. A tool step now saves the context once, and a turn context has its own 12 MiB limit, which holds a 1,000,000-token window. `PEEN_MAX_STORED_MESSAGE_BYTES` still limits each message. A turn running during the upgrade may fail once on its next tool step.
- Fixes `summarize` compaction losing most of what an earlier summary held when the compaction model reasons, such as GLM. The model's reasoning used up `PEEN_COMPACTION_MAX_OUTPUT_TOKENS`, so a summary came back cut off or nearly empty, and every later summary built on it. The summarization call now asks for the least reasoning the model accepts and tells the model how long the summary may be. A summary that still stops at the limit logs a warning with reason `summary_truncated`. The built-in summarizer instructions also tell the model to carry every fact, decision, reason, and open item from the earlier summary forward, to record a correction together with the value it replaces, and to keep the exact error text of a failure even after it was fixed.
- Adds `PEEN_COMPACTION_SUMMARY_PERCENT`, default `30`, the share of `PEEN_MAX_CONTEXT_TOKENS` a `summarize` summary gets. `PEEN_COMPACTION_MAX_OUTPUT_TOKENS` is now the ceiling on that room and its default rises from `2048` to `16384`, so a long session's summary no longer has to fit 2,048 tokens. When the history cannot free the whole room, Peen asks for a summary in half of it, then a quarter, down to 512 tokens, where before it left out the oldest history without any summary. Each later summary rewrites the previous one together with the newer messages. When the previous summary already fills three quarters of the room, Peen tells the model to write a tighter one, and the built-in instructions say what to keep first and what to cut first. A summary that stops at the limit is requested once more in half the room, with a warning with reason `summary_over_limit_retried`. Each stored summary logs an INFO record, `replaced completed history with a stored summary`, with `summary_room_tokens`, `carried_summary_tokens`, and `asked_for_tighter_summary`; turns run as workflows logged nothing when a summary succeeded. Set `PEEN_COMPACTION_MAX_OUTPUT_TOKENS` within your compaction model's output limit if that limit is below 16,384.
- Fixes a turn that failed with `merge tool runtime state: conflicting read observations have the same revision: conflict` when tool calls in one round touched the same file, such as `readFile` and a `searchText` that matched it. Peen now keeps the read with the file's content hash, and between two content reads keeps one of them the same way whatever order the results arrive in. A later change to the file still has to match what the agent read.
- Fixes a session that could never run another turn after the controller restarted, when a child agent had been stopped while its model was still streaming. Deltas from that stream were stored after the child's `agent.run.cancelled` event, and the restarted worker refused to start. Peen now drops child events that arrive after the child ended, and a session already holding such events starts again.
- Fixes a worker that stopped when one of its log records was longer than 1 MiB, such as a `LOG_LEVEL=debug` record of a large model request. Peen stopped reading the worker's log output, and the worker blocked once that output filled. Peen now drops the long record with a warning with reason `worker_log_record_too_long` and keeps reading.
- Fixes a turn that hung with `PEEN_COMPACTION_MODE=summarize` after its request left out the oldest history to fit `PEEN_MAX_CONTEXT_TOKENS`, which happens when no completed history can be summarized into the room. Its next tool call stopped with no reply and kept the session busy. The turn now continues without a summary, and the next turn plans one from the stored history.
- Fixes a turn that stopped with no reply when a tool call failed inside Peen. The call waited for an inspection nobody made and kept the session busy. The model now receives an error result saying the call's outcome is unknown, Peen does not repeat the call, and the turn continues. A call interrupted by a crash or a worker shutdown still waits for inspection.
- Fixes a turn that stopped with no reply when an opening, compaction or terminal hook step failed inside Peen. Peen now records the step as a failed hook and does not run it again. An opening hook fails the turn with a reason naming the hook event, `preCompact` stops compaction, `postCompact` logs a warning, and terminal hooks leave the turn's result as it was. A hook interrupted by a crash or a worker shutdown still waits for inspection.
- Fixes each step of a turn waiting for the next 200 millisecond poll before the worker picked up the task the step had just made ready. The controller now holds a worker's empty task request for up to a second and answers as soon as a write makes a task ready.
- Fixes slow streaming of model replies. Peen wrote each streamed delta to SQLite on its own before relaying it, so a reply streamed only as fast as the disk could commit, about 20 deltas a second on a slow disk, and the turn waited long after the provider had finished. Peen now writes the deltas that arrive within 100 milliseconds together, still before relaying them, so live frames keep their feed sequence.
- Adds `toolCalls` and `toolCallsOmitted` to the `turn.failed` and `turn.cancelled` session events: the latest 20 tool calls the ended turn made, with their arguments and whether each succeeded, failed, or never returned, so clients, handlers, and child agents learn which effects already happened.
- Adds `loaded`, `unloaded` and `changed` to the `changeDirectory` result: the instructions, rules, skills, agents, event handlers and hooks the hop added, removed, or reloaded with new content. A model that judged the hop by its result alone missed new instructions that only reached the system prompt.
- Fixes a child agent that stayed `running` forever after a Stop and a message. A second pause during the Stop could cut off the workflow's check of a paused step, which failed the child instead of parking it, and the failure could not be recorded while the step was paused.
- Changes the log record for a WebSocket message whose turn was stopped from ERROR to INFO, with reason `turn_stopped`. A stop is the outcome the client asked for.
- Logs a warning naming the error when a workflow step is interrupted. Before, the step's state changed with no record of why.
- Fixes a child stuck after a message resumed it. A tool call the pause interrupted waited for an inspection nobody made, so the child never read the message. The interrupted call now reaches the child as a failed call whose outcome is unknown, and the call is not run again.
- Fixes session events never reaching a running turn at a tool boundary. A background job ending or a hook emitting an event mid-turn now reaches the model after the next tool result, instead of at the next turn.
- Adds `message` and `undeliveredMessages` to the `turn.failed` and `turn.cancelled` session events: the ended turn's opening message and the messages sent to it that never reached the model. Their summaries now read "A turn failed before it finished." and the like.
- Adds `paused` to agent runs in `GET /api/v1/session/agents`. The control surface marks a paused child.
- Fixes `peen exec` exiting on a stopped turn before its `turn.cancelled` frame arrived.
- Fixes a command with a lot of output staying `running` long after it exited. Peen now stores up to 10,000 output lines per write instead of 1,000, so 60,000 lines take about 10 seconds to store instead of 33.
- Documents that `LOG_LEVEL=debug` records carry message text and every line of command output, in stdout and the audit log. Credentials are never logged at any level. Keep `info` in production.
- Changes `docs/contributing.md` into part of `docs/development.md`, so GitHub stops showing a Contributing tab for a repository that does not take outside pull requests. `AGENTS.md` now points to `docs/development.md`.

## v0.31.0 (2026-10-24)

Every agent in a session now hears about errors and stops, and a message wakes a paused child. Before upgrading, change any hook or `POST /api/v1/session/notices` caller that publishes a `turn.*` event type. No configuration or database migration is needed.

- Breaking: reserves the `turn.*` session event types for Peen. `POST /api/v1/session/notices` rejects them with `400 VALIDATION_FAILED`, and a hook that publishes one fails its action.
- Adds the `turn.failed` and `turn.cancelled` session events. A turn that fails, is interrupted, or is stopped records one with its error in the same transaction, so the root reads why at its next tool call or turn. Before, only the log had the error.
- Adds `error` to the `turn.failed` WebSocket frame. It carries the error the turn ended with, without source locations.
- Changes a message to a paused child. It used to fail with `AGENT_PAUSED`. It now resumes the child and the paused work under it, and the child reads why it was paused, including the error a failed turn ended with, before the message. `AGENT_PAUSED` is deprecated and no longer sent.
- Changes child agents to receive every `turn.failed`, `turn.cancelled`, and `agent.failed` event while they are queued or running, in the same `<events>` block the root reads, even when their inbox is full.
- Changes the pause reason of a root whose turn workflow failed to include the error.
- Updates the workflow engine to `github.com/psyb0t/go-workflows` v1.3.1 and common-go to v0.10.0. An idle worker logged `ERROR gorm error error="record not found"` every time it polled `workflows.db` and found no work. It now logs that lookup at DEBUG.

## v0.30.0 (2026-10-24)

Fixes turns that died or hung on the workflow path, sessions that a failure, a Stop, or a crash left unusable, and reasoning lost between turns. The `messages` table gains a column, so before upgrading, stop Peen and delete `peen.db`, `peen.db-wal`, and `peen.db-shm` from the state directory. Work that a crash interrupts now stays paused by default. Set `PEEN_CRASH_RECOVERY=resume` to keep the automatic continuation.

- Breaking: the `messages` table gains `provider_reasoning_json`. Peen refuses to open a `peen.db` created by an earlier version and names the files to delete.
- Adds `PEEN_CRASH_RECOVERY` (default `pause`). After a controller crash or a lost worker, the interrupted turn ends `interrupted` and its work stays paused until a later turn continues it, as the docs already said. `resume` continues it without waiting, for fully autonomous deployments. `pkg/peen` gains `Options.ResumeAfterCrash`.
- Adds the WebSocket error code `AGENT_PAUSED`. A message to a child whose work a Stop or a crash paused failed with `INTERNAL_SERVER_ERROR`. It now fails with `AGENT_PAUSED` until that work is resumed.
- Fixes earlier turns' reasoning never reaching the model again. Assistant messages now keep the provider's reasoning envelope, so a provider with preserved thinking, such as Z.ai, receives it on later turns.
- Fixes turns failing with "websocket message failed" after a tool call longer than 10 seconds, when replaying the turn's history outlasted the workflow cache.
- Fixes a turn that failed inside its workflow leaving the session busy, so later messages queued and never ran. The turn now ends `failed`, the client receives `turn.failed`, and the session takes new messages.
- Fixes Stop leaving the turn `running` with no stored end. The turn now ends `cancelled` and the feed stores `turn.cancelled`.
- Fixes a session refusing every message after a controller crash, because the worker container the crashed controller left behind still held its name. Launching a session's worker now removes that container first.
- Fixes a reasoning level the model cannot take failing the turn. Peen fits it to a level the model accepts, as documented.
- Fixes a turn hanging in `reconciling` under `PEEN_COMPACTION_MODE=summarize` when no completed history could be summarized. Peen now sends the request over budget with a warning, as `drop-oldest` does.
- Fixes command output being stored at about 20 lines a second, which kept a fast command's job `running` long after its process exited. Peen now stores output in batches.
- Fixes Docker workers ignoring `LOG_LEVEL` and `LOG_ADD_SOURCE` and relaying every line at INFO. Workers now log JSON at the controller's level, and the controller relays a line that is not a log record as a warning.
- Fixes `peen exec` writing its first log records to stdout ahead of the frames.
- Fixes `harness.warning` frames carrying Go source locations.
- Fixes `removePath` and `editFile` on a path just moved with `movePath` asking for a hash that was already given. The destination keeps the moved file's read hash.
- Updates the workflow engine to `github.com/psyb0t/go-workflows` v1.3.0, which keeps a cached workflow executor open until the task running on it finishes and stops an empty workflow task from crashing the worker. Existing `workflows.db` files keep working. The update also moves common-go to v0.9.1, ctxerrors to v0.9.0, and the pure-Go SQLite driver to v1.60.0.

## v0.29.0 (2026-10-23)

`PEEN_MAX_CONTEXT_TOKENS` now covers the reply as well as the prompt, and Z.ai Coding models get their documented 1,000,000-token window, output cap, reasoning levels, and quota errors. Before upgrading, check `PEEN_MAX_CONTEXT_TOKENS`. The prompt now gets that value minus `PEEN_OUTPUT_RESERVE_TOKENS` (default `4096`), and startup refuses a value that cannot hold the reserve and `PEEN_COMPACTION_MAX_OUTPUT_TOKENS`.

- Breaking: `PEEN_MAX_CONTEXT_TOKENS` is now the whole context of a request, prompt and reply, and the new `PEEN_OUTPUT_RESERVE_TOKENS` (default `4096`) keeps room for the reply inside it. A prompt used to be allowed the full value, so it could fill the window and leave the model no room to answer. Startup now refuses a configuration where `PEEN_COMPACTION_MAX_OUTPUT_TOKENS` plus `PEEN_OUTPUT_RESERVE_TOKENS` is not smaller than `PEEN_MAX_CONTEXT_TOKENS`. To keep the old prompt size, raise `PEEN_MAX_CONTEXT_TOKENS` by 4096 or set `PEEN_OUTPUT_RESERVE_TOKENS=0`. The `budgetTokens` field of the `preCompact` hook reports the prompt budget. `pkg/peen` gains `Options.OutputReserveTokens` with the same default.
- Fixes `drop-oldest` keeping a turn's final answer after leaving out its question, which started the request with an orphaned assistant message. Whole exchanges now leave together.
- Fixes a "discarding mismatched provider reasoning" warning logged for every stored assistant message without reasoning on every token count.
- Documents that the context budget is a target. A request whose current round alone exceeds it is sent anyway with a warning.
- Updates Elelem to v0.12.0, which brings the three changes above. Its v0.11.0 also preserves reasoning returned by OpenAI-compatible providers across tool continuations and counts only reasoning sent back to the selected model. This prevents display-only reasoning from triggering premature context eviction or compaction.
- Fixes Z.ai Coding ignoring the output cap, so compaction summaries on `zai-coding` upstreams now stay within `PEEN_COMPACTION_MAX_OUTPUT_TOKENS`. GLM 5.3 and GLM 5.3 Flash now report Z.ai's 1,000,000-token window in `GET /api/v1/models`; `PEEN_MAX_CONTEXT_TOKENS` still defaults to 32768, so set it to use the larger window.
- Fixes GLM 5.3 Flash refusing a per-message reasoning effort. Both GLM 5.3 models accept every level except `none`, which would turn thinking off, and Z.ai maps it to `low`, `high`, or `max`.
- Fixes Z.ai plan, balance, and quota failures being retried as rate limits. They now fail the model call at once with the provider's message, which names when the limit resets.
- Binds hook context estimates to the selected model so switching models excludes reasoning state that the new model will not receive.
- Adds a root `AGENTS.md` for agents changing Peen's source, with `CLAUDE.md` linking to it. It points to the contributor guide and the rules in `.agents/rules/`.

## v0.28.0 (2026-10-22)

Run Peen prompts from GitHub workflows with a caller-selected working directory and reply outputs. No configuration or API migration is needed.

- Adds a GitHub action that runs a prompt in a caller-selected directory, streams the reply, and exposes reply text and a result file to later steps. The caller handles checkout and supplies provider credentials.
- Documents complete workflow examples with and without checkout, provider setup, and reply handling.
- Fixes intermittent CI failures when the browser test expanded a live tool card just before the saved transcript replaced it.

## v0.27.1 (2026-10-21)

Builds Peen with Go 1.26.10 to fix a reachable standard library vulnerability, and moves the README's detailed sections into `docs/`. The v0.27.0 tag never produced a published image or release, so this is the first release that ships the v0.27.0 changes. No configuration or API migration is needed.

- Builds with Go 1.26.10, which makes `crypto/x509` distrust compromised intermediate certificates (GO-2026-6809). `govulncheck` reports it as reachable from Peen through the Docker Engine API client. `go.mod` now requires Go 1.26.10.
- Changes the README to a short overview with install, first run, a security summary, and links. The command line guide moves to `docs/command-line.md`, the browser control surface to `docs/control-surface.md`, and the full security section to `docs/security.md`. The README also fits Docker Hub's description limit again, which the v0.27.0 README exceeded.

## v0.27.0 (2026-10-20)

Run a turn from the command line in a workspace's durable session, with streamed output and the same configuration as the control surface. No configuration or API migration is needed.

- Adds `peen --prompt "prompt"` through the installed command and `peen exec [flags] (--prompt <prompt> | <prompt>)` through both the binary and the installed command. They reuse a running controller or start one inside the command with an in-memory API and no TCP or metrics listener, then stop it after the turn. A message sent during a running turn is queued into it, and the command follows that turn to its end.
- Adds JSONL output preserving every server frame, `--output text`, stdin prompts with `-`, per-turn model and system prompt flags, workspace and agent space selection, and interrupt cancellation. The installed command also accepts `--control-space host|docker` and exported configuration overrides for one run.
- Prevents two controllers from opening the same state directory at once. The controller holds `<PEEN_STATE_DIR>/controller.lock` until shutdown, and a second controller fails while the lock is held. A crash releases the lock automatically.
- Fixes `peen start` blaming the model provider for an unrelated start failure when the controller log held `401` or `403` inside a longer number, such as a path or a byte count. The hint now matches those codes only as whole numbers.
- Changes the contributor rules in `.agents/rules/` to cover only Peen's own conventions, with the Go lint, error, and logging rules merged into `go.md`. `.claude` now links to `.agents`, so Claude Code reads the same rules.
- Changes the schedule of the workflow that relays issues opened on the GitLab and Codeberg mirrors, spreading its runs across the day.

## v0.26.4 (2026-10-19)

v0.26.3 failed CI and published no image, release, or skill. v0.26.4 ships the v0.26.3 changes below with this fix. No configuration or API migration is needed.

- Fixes the idle wake re-check that v0.26.2 added starting background work after every completed turn, even with no notice pending. It now reads the session's pending notices before the turn returns and starts background work only when one is pending.

## v0.26.3 (2026-10-19)

Long turns no longer die partway through. The session database schema changes, but existing databases keep working: on startup Peen adds the new `content_blobs` table, and records written before the upgrade read as before.

- Fixes turns that ran more than about 20 tool rounds ending `interrupted`, with half-finished edits left in the workspace. Every saved step of a turn stored the whole turn context again, so a turn's workflow history grew with the square of its rounds until reading it exceeded the 32 MiB worker protocol frame, and the session's worker was stopped. Peen now stores each long JSON string and each long run of array elements once, in the new `content_blobs` table of `peen.db`, and saves a reference in its place, in the workflow history and in the stored execution steps. Runs are cut by content, so a message history that grew by a few messages shares every earlier run with the previous step. A 32-round turn that averaged about 100 KB of workflow history per step before now averages about 14 KB.
- Fixes a session that already holds such a history failing every later turn. A worker now reads workflow history in pages of at most 8 MiB, and a reply too large for one frame fails only that call instead of closing the worker's connection.
- Fixes an event handler's wake logging "event wake turn failed: session already has an active turn" when its event arrived just as a turn ended. The event and the re-check that v0.26.2 added after each turn both started a wake turn, and the second one failed. A session now runs one wake decision at a time, and a re-check that arrives during a wake runs when that wake's turn returns.
- Fixes `peen doctor` passing a state directory whose worker socket paths are longer than the 107 byte Unix socket limit. It now reports the length and says to set `PEEN_WORKER_SOCKET_DIR`, and `peen start` no longer blames the model provider for that failure or any other failure whose log does not name the provider.
- Fixes `PEEN_WORKER_SOCKET_DIR` and `PEEN_LOG_DIRECTORY` outside the state directory in the Docker control space. The `peen` command did not mount them into the controller container. It now mounts them and creates them with mode `0700` when they are missing.
- Fixes setup leaving the setgid bit on Peen's configuration and state directories when the home directory has it, which made `peen doctor` fail a fresh install. The mode fix `peen doctor` prints now clears that bit too.

## v0.26.2 (2026-10-18)

A release now ships the exact image that passed CI on `main`. The tag's run waits for the `main` run of the same commit, re-tags that run's image instead of building it again, and publishes the GitHub release with the tag's notes. No configuration or API migration is needed.

- Changes the published images to report `sha-<commit>` as their version instead of the release tag or `latest`. The release image is the `main` image, re-tagged, so it names `psyb0t/peen:sha-<commit>` as its default worker image, which holds that same image. Installs made with `install.sh` or `peen upgrade` pin `PEEN_WORKER_IMAGE` and are unaffected.
- Changes the CI pipeline so a release tag is not rebuilt or retested. A tag whose commit failed CI on `main`, or never ran there, publishes nothing.
- Fixes GitHub releases carrying only a "Full Changelog" link. The release body is now the annotated tag's notes.
- Fixes the browser control surface showing the stray text `height: 100dvh; padding: 1rem;` below the page.
- Fixes tests that timed out on 4-CPU CI runners under the race detector. Positive waits in the unit tests use generous shared timeouts instead of short fixed windows.
- Fixes an event handler's wake being lost when its event arrived as a turn was finishing: the turn had no tool boundary left to deliver it at, so it stayed queued until someone sent the session a message. The session now re-checks its queued notices when that turn ends completed or failed on its own and wakes if one still qualifies; a turn ended by Stop is not followed by that re-check.

## v0.26.1 (2026-10-17)

`make` targets run on machines with fewer than 6 CPUs again, including CI runners. From v0.20.0 on, every CI run failed at its first dev container, so v0.20.0 through v0.26.0 published no Docker image, GitHub release, or `peen` skill. No configuration or API migration is needed.

- Fixes `make` targets failing on machines with fewer than 6 CPUs, including GitHub's runners. The `Makefile` passed a fixed `--cpus=6` to every dev container, and Docker refuses a CPU limit above the host's CPU count.
- Changes the dev container CPU cap to come from an optional, gitignored `.env.dev`. Copy `.env.dev.example` to `.env.dev` and set `DEV_CPUS` to cap dev containers; without the file they run uncapped. `DEV_CPUS` on the command line still overrides it.

## v0.26.0 (2026-10-16)

Session work keeps running after every client disconnects, and a client that reconnects replays what it missed from a new per-session feed. REST moves to `/api/v1`, the WebSocket moves to `/ws/v1`, and `api/asyncapi.yaml` now defines the WebSocket contract. Before upgrading, back up `PEEN_STATE_DIR`, update every client's URLs, and give the generated Go client the new server URL. The session database schema changes again, so the old databases have to be removed; the breaking changes below list the exact files.

- Breaking: moves REST from `/v1/...` to `/api/v1/...`. An old path now answers a JSON `404 NOT_FOUND` instead of the API or the browser app. Pass `.../api/v1` as the server URL to the generated Go client in `pkg/http/api/client`. Metric route labels change to match.
- Breaking: moves the WebSocket from `/v1/ws` to `/ws/v1`.
- Breaking: changes two `agent.run.*` event payloads to Peen-owned camelCase. `agent.run.assistant.message`'s `event` is now `{role, content, toolCalls, reasoning?, providerReasoning?, origin?}`. `agent.run.message.injected`'s `event` is now `{type, content, phase, tool, callId, round}`.
- Breaking: a feed frame's `timestamp` is now the stored row's creation time rather than the time it was rendered, the same live and on replay.
- Breaking: changes the session database schema again, adding feed sequence columns. Back up existing state before upgrading. If startup reports a schema mismatch, stop Peen and remove `peen.db`, `peen.db-wal`, `peen.db-shm`, `workflows.db`, `workflows.db-wal` and `workflows.db-shm` from `PEEN_STATE_DIR`. Keeping `workflows.db` still starts, but leaves the removed sessions' workflow instances orphaned in it. The startup error now names all six files. Earlier development schemas are not migrated.
- Breaking: a session's work no longer stops when every client disconnects, including the last session-filtered WebSocket. Only `POST /api/v1/session/cancel`, the browser Stop control, `peen session stop`, cancelling a child, `peen stop`, an embedded `Close`, a failed turn, or a crash stop it now. An unattended session keeps calling the model and spending provider budget; see [Security](docs/security.md#unattended-sessions).
- Breaking: a live WebSocket frame's `id` is now the stored record's id instead of a random value, and every sequenced frame carries a new `metadata.sequence`, its position in the session's feed. Sequenced frames carry `triggeredBy: null` instead of the all-zero UUID. `message.completed` and `message.failed` stay unsequenced, keep a random `id`, and still name the client frame in `triggeredBy`.
- Breaking: `peen session attach` now prints `sequence<TAB>type<TAB>data` per line instead of its previous format, and reconnects automatically after an unexpected drop, catching up from the session feed. Its new `--cursor <n>` flag replays from sequence `n` first.
- Adds `GET /api/v1/session/feed?cursor=&limit=`, which replays a session's sequenced live frames after `cursor`, oldest first: `{items, limit, nextCursor, hasMore, head}`. A client that reconnects tracks the last sequence it applied, drops anything at or before it, and pages the feed from there until `hasMore` is false.
- Adds `feedSequence` and `activeTurnFeedSequence` to `GET /api/v1/session`. `feedSequence` is the session's newest feed sequence, and `activeTurnFeedSequence`, set only while a turn runs, is that turn's first feed sequence, so a client can replay from the sequence before it to rebuild the running turn's live view.
- Adds a `notice.created` live frame for every session notice Peen records, including notices that never reach the model. Its data is the stored notice.
- Adds `api/asyncapi.yaml`, the AsyncAPI 3.0.0 contract for the WebSocket, with generated Go types in `internal/pkg/http/wsapi` and TypeScript types in `web/src/lib/ws/generated.ts`. Peen validates every outgoing frame against it and logs a mismatch instead of dropping the frame; the web client skips a frame that fails validation and still advances its cursor past it.
- Fixes `agent.run.*` steps, documented as live WebSocket frames but never sent in the worker architecture. Every connected client now receives them live, each with a sequence.
- Changes the browser control surface to drop its session-filtered WebSocket. It reconnects to the global socket automatically with backoff and catches up from the session feed; `?sessionId=` on `GET /ws/v1` remains a pure filter that does not affect whether work continues.
- Updates the build tooling to add `github.com/psyb0t/gen-asyncapi` v0.2.0, which generates the WebSocket's Go and TypeScript contract types from `api/asyncapi.yaml`.

## v0.25.0 (2026-10-15)

Peen runs root, child and grandchild conversations through SQLite-backed go-workflows, retaining context and completed activity results across crashes. Stop pauses unfinished work until explicit continuation. No configuration or API migration is needed.

- Breaking: changes the session database schema for durable execution, inboxes, turn ownership and job ownership. Back up existing state before upgrading. If startup reports a schema mismatch, stop Peen and recreate `peen.db`, `peen.db-wal` and `peen.db-shm` from `PEEN_STATE_DIR`. Earlier development schemas are not migrated.
- Adds separate `workflows.db` storage owned by the controller. Session workers use authenticated, generation-bound RPC; replaced workers cannot overwrite recovered work.
- Preserves root and nested agent identities, ancestry, instructions, model settings, remaining round budgets, directories, skills, inboxes, summaries and transcripts after controller or worker loss. Completed model, tool and hook results are reused. Interrupted effects retain an uncertain outcome for inspection before retry.
- Adds `searchExecutions` and `readExecution` for bounded, session-scoped history and context lookup across retained execution states. Reading history leaves stopped work stopped. Oversized reads return a tool error so the agent can request a smaller page or context chunk.
- Adds `resumeExecution` and `resolveExecutionActivity` for explicit continuation and inspected resolution of uncertain effects. Resume preserves saved identity and round limits, and refuses stale activity attempts or control revisions.
- Changes Stop to persist a pause before cancelling current activities. Paused trees remain inactive across restart, reconnect, child reports and job completion; unrelated user work can start another turn. Foreground `runCommand` cancellation kills its process group, while commands whose running job handles already returned remain detached.
- Changes client disconnect behavior: losing the last session-filtered WebSocket pauses its work, while another connected client preserves continuity. The browser keeps its selected session connected separately from the global event feed. Reconnecting leaves paused work stopped.
- Preserves accepted root and child input, questions, wait deadlines, completion reports and deferred messages across restart. Repeated requests reuse their saved identities, and messages arriving during finalization receive another model round within the existing budget.
- Commits activity results with their transcript, stream and completion records. Recovery retains stream indexes and final event identities without repeating completed tool effects or terminal notifications.
- Retains separate opening, tool, compaction and terminal hook checkpoints. Completed hooks and prompt injections survive retries; interrupted effects require inspection. Stop runs no success, failure or terminal hooks for the paused task.
- Runs embedded sessions through the same durable workflow schedule. Restored roots respect shared turn capacity. Close pauses unfinished work and drains workers before closing storage; failed startup releases owned resources. Workflow logs retain the caller's logger and audit sink.
- Preserves directory-hop harness state, effective prompts, file-read observations and virtual filesystem paths during restoration. Compaction retains completed history links and original summarizer settings while leaving interrupted messages intact.
- Fixes child cancellation and exhausted round budgets leaving runs active. Cancellation stops the unfinished subtree, retains its history and reports its terminal outcome without restarting it.
- Updates common-go to v0.8.0 and uses its shared modernc SQLite adapter, preserving pure-Go builds and constraint-error mapping alongside workflow storage.
- Restores Go race detection in every Go test target, including the CI coverage run.
- Keeps Docker build output in integration-test logs and shows setup progress during `make test-api`.
- Updates OpenTelemetry modules to v1.45.0 for GO-2026-6505 (CVE-2026-81870), which addresses exporter endpoint URLs appearing in diagnostic logs.

## v0.24.0 (2026-10-12)

Interrupted child agents resume when their session gets a replacement worker, keeping their run IDs and recorded progress. No configuration, API or database migration is needed.

- Adds child recovery with saved instructions, model, tool allowlist, current directory, summaries, transcript and remaining round budget. Accepted inbox messages and pending passive waits survive a crash; uncertain unfinished tools return an error instead of repeating their effects automatically.
- Fixes long-session directory recovery transferring every transcript page before a turn. Recovery reads only the latest successful paired directory result.
- Fixes child directory changes losing their canonical path when tool output is truncated. The directory and its tool result now commit together.
- Fixes a replaced worker being able to overwrite a recovered child's checkpoints, and allows cancellation of an interrupted child before it resumes.
- Fixes a worker crash leaving its session busy, including a crash before the worker acknowledges turn acquisition. Peen records the worker owner when it creates the turn and releases that turn when the connection ends.

## v0.23.0 (2026-10-12)

Agents now load their harness from their current directory and its ancestors. Use `changeDirectory` before working in a subdirectory or another project. Move any instructions that must always apply into an ancestor or the configuration layer. No HTTP API or configuration migration is needed.

- Breaking: stops loading descendant `AGENTS.md` files before an agent enters their directory. Directory hops reload rules, skills, named agents, event handlers and hooks together, and leaving a directory removes its local definitions from the active harness.
- Adds `changeDirectory` for persistent agent directory changes, including `{"directory":"."}` to refresh edited harness files. Root hops survive later turns, compaction and restarts; child agents inherit the current directory and then change independently.
- Fixes relative file paths in a nested virtual directory resolving from the virtual root instead of the agent's current directory.

## v0.22.0 (2026-10-12)

Go embedders can own and close the engine, address multiple sessions, replay stored work, subscribe across turns, and supply tools, hooks, model resolution and workspace filesystems. Before upgrading an existing embedded runtime, set StateDirectory to its old database directory and move trusted harness configuration into a separate ConfigDirectory. HTTP, WebSocket and deployment configuration keep their existing contracts.

- Breaking: separates embedded SQLite and hook state from ConfigDirectory. The default StateDirectory is ConfigDirectory with a `-state` suffix. Equal or nested directories are refused; explicitly migrate the old combined directory before upgrading.
- Breaking: changes the embedded MaxEventWakesPerHour zero value to the deployment limit of 60. Set a negative value to retain unlimited wake turns.
- Fixes embedded runtimes retaining SQLite, child agents and command jobs after their caller finishes. Runtime.Close refuses new work, drains calls, stops children and jobs, and releases owned resources; deadline cancellation can be followed by another Close to finish cleanup.
- Adds explicit Workspace, in-memory SQLite with temporary hook state, tuning groups, prompt values, disabled core definitions, runtime-local logging, an audit sink and caller-owned Prometheus registration to embedding options.
- Adds Session handles with open, resume, list, send, cancellation, transcript and provider replay, snapshots, notices, job controls and child-agent controls. Existing Runtime message methods continue to use the initial session.
- Adds bounded live subscriptions carrying session and request IDs across root, wake and child turns. Slow consumers can detect dropped frames and replay durable records.
- Adds schema-validated custom Go tools, disabled workspace tools, Go hook callbacks, dynamic model lookup, immutable harness layers and a command runner shared by jobs and executable hooks.
- Adds OSFS, RootFS and read-only io/fs adapters for embedded workspace tools and harness discovery. Virtual workspaces use a caller-supplied identity and omit process tools and executable hooks unless a command runner is supplied.
- Updates the embedding guide with lifecycle, session, extension and filesystem examples.

## v0.21.0 (2026-10-11)

Child agents now run beside the agent that launched them instead of blocking it. `launchAgent` returns at once, a child keeps running after its turn ends, and agents talk to each other and to you with `sendMessage`, `waitMessages`, `stopAgent`, and `ask`. A child of the root reports its final answer through `agent.finished` or `agent.failed`, which now carry the answer and start a turn when the root is idle. Before you upgrade, change any prompt, skill, or hook that reads `response` or `cancelled` from a `launchAgent` tool result, and add an event handler with `delivery: queue` for `agent.finished` and `agent.failed` if you do not want a finished child to start a turn. No configuration or API migration is needed otherwise.

- Breaking: `launchAgent` returns as soon as the child runs, with `{"agentRunId", "name", "definition", "parentAgentRunId"}`. The `response` and `cancelled` fields are gone. The child's final answer reaches the root as an `agent.finished` or `agent.failed` session event, and reaches a parent child as a `<message kind="result">` block, or `kind="failed"` or `kind="cancelled"`. Call `waitMessages` to wait for it.
- Breaking: a child keeps running after the turn that launched it ends. Cancelling a turn stops the children it started, `POST /v1/session/cancel` also stops children of turns that already ended, and a child that ends stops the children it launched.
- Breaking: Peen publishes `agent.finished` and `agent.failed` only for children of the root conversation. Their data adds `state`, the final answer in `response` cut to `PEEN_MAX_EVENT_DATA_BYTES` with `responseTruncated`, and `failureDetail`. They ask to wake the root, and an idle root wakes for them without an event handler file. `agent.failed` for a cancelled child stays queued. A handler for the type with `delivery: queue` stops the wake.
- Breaking: a child's task, and every message one agent sends another, arrives as a `<message from="agent" name="..." run="...">` block naming the sender. The first message of a child's stored transcript is that block. The run record's `task` stays the plain task. The default system prompt names the block.
- Fixes `POST /v1/session/agents/{agentRunId}/cancel` only recording the request for a child that ran in a session worker, so the child ran on until it finished. The request now reaches the worker and stops the child and its descendants.
- Adds the tools `sendMessage`, `waitMessages`, `stopAgent`, and `ask`. Every agent has them, whatever its `allowed-tools` lists. `sendMessage` writes to any running agent in the session by its run ID, such as a child or the parent, or to `root`, which the root reads as an `agent.message` session event. `ask` waits for an answer. A child of the root asks through an `agent.question` session event, a deeper child asks its parent, and the root asks you, with a `question.asked` frame and your next message as the answer.
- Adds `PEEN_ASK_TIMEOUT`, the longest time `ask` waits for an answer. The default `0` sets no limit of its own, and `ask` and `waitMessages` never wait longer than 30 days.
- Adds `to` to the WebSocket `message.send`. It sends the message to a running child agent, which reads it after its current tool call as a `<message from="user">` block. It starts no turn, completes as queued, and fails with `AGENT_FINISHED` for a child that ended, `AGENT_NOT_FOUND` for an unknown run, or `USER_MESSAGE_QUEUE_FULL` for a child whose inbox is full.
- Adds the `waiting` and `interrupted` state filters and the `parentAgentRunId` filter, an agent run ID or `root`, to `GET /v1/session/agents`, and the `waiting` and `question` fields to every agent run record. A run waits while it has asked a question that nobody answered.
- Adds the protocol events `question.asked`, `question.answered`, `agent.run.message.queued`, `agent.run.message.delivered`, `agent.run.message.undelivered`, `agent.run.question`, and `agent.run.answer`.
- Adds a running-agents panel to the control surface, above the composer. It lists each running child with the question it waits on and a Stop button. A Send to picker writes to a running child, and the root's open question shows above the composer.
- Adds the core skills `delegation` and `plan-and-delegate`, which describe handing work to child agents, talking to them, and checking their results. `PEEN_DISABLED_CORE_SKILLS` accepts both names, and `all` removes them too.
- Changes a stopping worker to cancel its running children and record them as cancelled before it exits, for up to 10 seconds.

## v0.20.0 (2026-10-11)

`install.sh` now installs a `peen` command that runs Peen for you, in a container or as a host binary, and gives each workspace's agent its own container or runs it next to Peen, as `docs/where-it-runs.md` explains. After installing, `peen config edit` adds a model key and `cd your/project && peen` opens it. Docker profiles can now set `docker: readonly`. Peen also refuses a workspace that would expose its own state or configuration directory. If you used `install.sh` to build a host binary, use `make install` from a clone instead. If you open a workspace that contains `PEEN_STATE_DIR` or `PEEN_CONFIG_DIR`, open the project directories inside it instead. No API migration is needed.

- Breaking: `install.sh` no longer clones the repository and builds a binary into `~/bin`, and it ignores `PREFIX` and `REF`. It installs the `peen` command in `~/.local/bin`, or `/usr/local/bin` with `--system`, pins the newest release image, and writes `~/.config/peen/.env`. It refuses to run as root without `--system`. Use `--version vX.Y.Z` to pick a release and `--rolling` to follow `latest`. To build from source, clone the repository and run `make install`.
- Breaking: Peen refuses to open a workspace that is, contains, or sits inside `PEEN_STATE_DIR`, `PEEN_WORKER_SOCKET_DIR`, or `PEEN_LOG_DIRECTORY`, or is or contains `PEEN_CONFIG_DIR`, with `403 WORKSPACE_NOT_ALLOWED`. Before this, opening such a directory in a Docker agent space mounted the database with every session's transcript and every other session's worker socket into that worker. Open the project directories inside it instead.
- Fixes published images reporting the version `dev`, which made a controller without `PEEN_WORKER_IMAGE` start Docker workers from `psyb0t/peen:dev`, an image that does not exist. Images now carry the tag they are published under, or `latest` for builds from `main`, so a release starts workers from its own image.
- Adds the `peen` command. `peen`, `peen .`, or `peen <dir>` starts Peen when needed, opens the session for the directory, and prints a link to it. `peen setup`, `start`, `stop`, `restart`, `status`, `logs`, `run`, `config`, `doctor`, `upgrade`, and `uninstall` manage the installation, and `peen session` and `peen control` run the server's own client commands with the installation's configuration. `docs/deployment.md` lists every flag and command.
- Adds `PEEN_WORKER_IMAGE` pinning to the installer. It sets the variable to the installed release, and `peen setup` and `peen upgrade` move it to the new release only while it still names the old one. Clear it with `peen config set PEEN_WORKER_IMAGE ''` to let Docker profile images apply.
- Adds `--control-space host|docker` and `--agent-space control|docker` to the installer and to `peen setup`. The default is `docker` for both. The installer refuses `host` with `control` when your user can reach a Docker daemon, and requires `--workspace-root` for `docker` with `control`. The host control space takes the binary out of the published image over the registry's HTTP API, checking each layer's sha256, so it needs no Docker daemon.
- Adds `docker: readonly` for Docker profiles. The worker gets a Docker API at a socket in its own session directory, with `DOCKER_HOST` pointing at it, that answers only read requests such as listing and inspecting containers, images, networks, and volumes, stats, and events. It refuses creating, starting, exec, attach, logs, file copies, and image pulls and builds, and replaces environment values in inspect output with `<redacted>`. `GET /v1/agent-spaces` reports it with `hostRootEquivalent` false and a capability warning.
- Adds `peen config init --env-file PATH`, which writes the commented `.env` template with the given directories, workspace root, default agent space, images, and host identity. It never overwrites an existing file. `.env.example` is now generated from the same template.
- Adds a session link to the control surface. `/?session=<id>` shows that session once you connect. The link never carries the API token.
- Changes the dev container CPU cap for Peen's `make` targets to 6 CPUs by default. `DEV_CPUS` still overrides it.

## v0.19.1 (2026-10-11)

A `control` agent can no longer read `PEEN_API_TOKEN` or a provider key from the `/proc` files of the controller or its own worker. A `control` agent still runs as the controller's user, so it can still read and change `PEEN_STATE_DIR`, which holds every session's transcript, and `docs/where-it-runs.md` lists what else it can reach. A `PEEN_` variable that is not a worker setting and is not named by an upstream's `apiKeyEnv` no longer reaches a `control` worker or the commands its agent runs, so move anything your agent's commands read from such a variable to a name without the `PEEN_` prefix. No API migration is needed.

- Fixes a `control` agent reading `PEEN_API_TOKEN` and every provider `apiKeyEnv` variable through `/proc/<pid>/environ` of the controller or of its session worker. On Linux the controller and `peen worker` now mark themselves non-dumpable before anything else, so the kernel refuses that read for any process of the same user. Peen refuses to start when it cannot set this. Root and processes with `CAP_SYS_PTRACE` can still read a non-dumpable process.
- Fixes a `control` worker inheriting the controller's whole environment. It no longer receives `PEEN_API_TOKEN`, `PEEN_STATE_DIR`, `PEEN_DOCKER_SOCKET`, `DOCKER_HOST`, the listen addresses, the host identity and log settings, or any other `PEEN_` variable a worker does not read. It keeps the provider credentials named by `apiKeyEnv` and every variable without the `PEEN_` prefix.
- Updates `golang.org/x/crypto` to v0.57.0, with `golang.org/x/sys` v0.48.0, `golang.org/x/sync` v0.23.0, and `golang.org/x/text` v0.42.0. GO-2026-5932 has no fixed version and covers only the `x/crypto/openpgp` package, which Peen does not import.

## v0.19.0 (2026-10-11)

Every name Peen owns is now camelCase, execution profiles become agent spaces with explicit Docker grants, and Peen refuses the `control` agent space on a controller that can reach a Docker daemon. This is a clean break with no compatibility layer, and some old settings fail open instead of failing startup. Old environment variables are ignored without a warning, and a `hooks.yaml` that still uses an old key is skipped, so its deny rules stop applying. Before you upgrade, stop Peen and delete `peen.db`, `peen.db-wal`, and `peen.db-shm` from `PEEN_STATE_DIR`, which discards every stored session, so copy the three files first if you need the history. Then translate `PEEN_EXECUTION_PROFILES` and `PEEN_DEFAULT_EXECUTION_PROFILE` as the bullets below describe, rename every `hooks.yaml` key and `match.tool` value, point a pinned `PEEN_WORKER_IMAGE` at a v0.19.0 image, and update any client that reads tool names, event types, or the agent-space API.

- Breaking: tool names are camelCase: `listFiles`, `searchText`, `readFile`, `writeFile`, `editFile`, `applyPatch`, `movePath`, `makeDirectory`, `removePath`, `runCommand`, `listJobs`, `readJobOutput`, `waitJob`, `signalJob`, `useSkill`, `launchAgent`. Update `allowed-tools` in agent files and `match.tool` in hooks. A `match.tool` that still names an old snake_case tool, such as `run_command`, is not an error and never matches, so the guard stops working without a warning.
- Breaking: hook event names are camelCase: `preToolUse`, `postToolUse`, `toolUseFailure`, `pre<Tool>`, `post<Tool>`, and `<tool>Failure` for each file tool (for example `preWriteFile`, `postWriteFile`, `writeFileFailure`), `preUserMessage`, `postUserMessage`, `sessionStart`, `turnStart`, `turnStop`, `turnCancelled`, `preCompact`, `postCompact`. The `event` field of hook command input uses the same names.
- Breaking: `hooks.yaml` keys and action types are camelCase: `workingDir`, `eventType`, `onFailure`, `emitEvent`. Peen skips a file that still uses an old event name or key as a whole and reports it only as a `harness.warning`, while turns keep running, so its deny rules stop applying until you rename them. A file with the removed `timeout_seconds` key is skipped the same way, with a `harness.warning` naming the unknown key. The `hook.action.failed` event data uses `hookName` and `actionType`.
- Breaking: Peen's own event types are camelCase inside each dotted part: `userMessage.created`, `userMessage.queued`, `userMessage.delivered`, and the child agent event source `agent.launchAgent`. The Anthropic streaming frames carried over the WebSocket keep their own names.
- Breaking: execution profiles are now agent spaces. An agent runs in `control`, where Peen itself runs, or in a named Docker profile with its own container. `PEEN_EXECUTION_PROFILES` is replaced by `PEEN_DOCKER_PROFILES`, a JSON array of Docker profiles, and `PEEN_DEFAULT_EXECUTION_PROFILE` by `PEEN_DEFAULT_AGENT_SPACE` (`control` or `docker:<profile>`). A built-in `default` Docker profile exists unless you define one with that name. Peen ignores the old variables without a warning, so a controller that still sets only them runs with the built-in profiles and none of your mounts or network limits. See `docs/where-it-runs.md`.
- Breaking: translate each old profile by hand. Drop `kind`. A `native` profile is now the built-in `control` agent space and needs no entry. A `docker` profile named `sandbox` becomes the Docker profile `sandbox`, which clients name as `docker:sandbox`. `allowDockerSocket: true` becomes `"docker": "full"`, `allowPrivilegeEscalation: true` becomes `"sudo": true`, and `allowNetwork: true` becomes `"network": "bridge"`. `PEEN_DEFAULT_EXECUTION_PROFILE=native` becomes `PEEN_DEFAULT_AGENT_SPACE=control` or nothing, and `PEEN_DEFAULT_EXECUTION_PROFILE=sandbox` becomes `PEEN_DEFAULT_AGENT_SPACE=docker:sandbox`.
- Breaking: the network default flips. An old profile without `allowNetwork: true` had no network. The new `network` grant defaults to `bridge`, so write `"network": "none"` to keep a profile offline.
- Breaking: a Docker profile's grants are `docker` (`none` or `full`), `network` (`none`, `bridge`, or `host`), and `sudo` (`true` or `false`), replacing `allowDockerSocket`, `allowNetwork`, and `allowPrivilegeEscalation`. Unknown keys fail startup. `docker: readonly` is refused for now. Each risky grant is listed in the profile's capability warnings, and the control surface shows the grants next to each agent space.
- Breaking: when the controller can reach a Docker daemon, the `control` agent space is not offered and `PEEN_DEFAULT_AGENT_SPACE=control` fails startup, because an agent running beside the daemon can take over the host. Peen checks `PEEN_DOCKER_SOCKET`, a `unix://` `DOCKER_HOST`, and `/var/run/docker.sock`, and counts any socket where the Docker API answers `GET /_ping`. A `tcp://` `DOCKER_HOST` that accepts a connection counts too. With a daemon and no default set, new workspaces use `docker:default`. Without one the default stays `control`. A session whose agent space is no longer offered fails each turn with `AGENT_SPACE_NOT_ALLOWED` until you move it with `POST /v1/session/reconfigure`.
- Breaking: Peen refuses to start when it can reach a Docker daemon but cannot build the Docker worker launcher, because no agent space could run. The error names `PEEN_HOST_USERNAME` and `PEEN_HOST_HOME`. A daemon reachable only through a `tcp://` `DOCKER_HOST` also stops startup, because Peen launches workers only through a local socket.
- Breaking: the API uses agent-space names. `GET /v1/agent-spaces` replaces `GET /v1/execution-profiles` and omits `control` when the controller can reach a Docker daemon. `GET /v1/session/agent-space-decisions` replaces `GET /v1/session/profile-decisions`. The `profile` request field of `POST /v1/sessions/open` and `POST /v1/session/reconfigure` is `agentSpace`. Renamed response fields: the session's `executionProfile` is `agentSpace`, a worker generation's `profile` and `profileRevision` are `agentSpace` and `agentSpaceRevision`, a decision's `fromProfile` and `toProfile` are `fromAgentSpace` and `toAgentSpace`, and an agent space's `capabilityWarning` string is `capabilityWarnings`, an array. The booleans `allowDockerSocket`, `allowNetwork`, and `allowPrivilegeEscalation` are replaced by `docker`, `network`, and `sudo`, and a Docker space adds `profile`. `kind` is `control` or `docker`, where it was `native` or `docker`. `EXECUTION_PROFILE_NOT_ALLOWED` is now `AGENT_SPACE_NOT_ALLOWED`.
- Breaking: the controller-to-worker protocol uses camelCase frame kinds, commands, and fields. A controller and a worker image from different releases cannot talk, so point a pinned `PEEN_WORKER_IMAGE` or a profile `image` at a v0.19.0 image.
- Breaking: the SQLite schema is rebuilt from one migration per table. On open, Peen compares the database's schema with the one its migrations build and refuses a database that differs, with an error naming `peen.db`, `peen.db-wal`, and `peen.db-shm`. Deleting them discards every stored session, transcript, job record, and model call. Copy the files first if you need the history.
- Fixes a Docker profile's `image` never taking effect. Peen now uses `PEEN_WORKER_IMAGE`, then the profile's `image`, then the image published alongside the controller's build.
- Fixes `runCommand` and background jobs inheriting `PEEN_API_TOKEN` and every provider `apiKeyEnv` variable, which a command such as `env` printed into the transcript and the live feed. Commands now start with those variables removed. A `control` agent runs as the controller's user and can still read them through `/proc`.
- Fixes `docker: full` always mounting the host's `/var/run/docker.sock`. Peen now mounts the socket the controller itself uses at `/var/run/docker.sock` in the worker, and refuses to start, instead of failing at the first launch, when a `docker: full` profile meets a socket owned by group 0.
- Fixes the control surface showing an empty agent space in the session header for a session that has none recorded. It now shows "Controller default".
- Removes the startup checks that named settings removed in earlier releases (`PEEN_LOG_RETENTION_DAYS`, `PEEN_WORKSPACE_ROOTS`, `PEEN_ENABLE_WORKSPACE_HOOKS`), the hooks `timeout_seconds` warning, and the special message for `PEEN_AGENT=default`. Those environment variables are now ignored, and `PEEN_AGENT=default` resolves like any other plain name at each turn.
- Adds a contributor naming rule (`.agents/rules/naming.md`) with tests that fail on any non-camelCase tool name, hook event, or Peen event type, and extends `make lint` to the build-tagged test suites.

## v0.18.2 (2026-10-10)

Peen now exits when it cannot start instead of hanging. No configuration or API migration is needed.

- Fixes Peen staying up forever after a startup failure, such as an invalid `PEEN_LOG_RETENTION` or an unknown name in `PEEN_DISABLED_CORE_SKILLS`. It logged the error but never exited and never became ready, so a container restart policy never kicked in. Peen now exits with a non-zero status. Peen updates its Servicepack framework to v1.10.0, which carries the fix.
- Changes the development CPU cap to come from Servicepack v1.10.0 instead of Peen's own Makefile. `DEV_CPUS` works as before, and `DEV_CPU_LIMIT_ARGS=` turns the cap off.

## v0.18.1 (2026-10-10)

`run_command` no longer loses the output of commands that finish quickly, and several v0.18.0 skill, event, and control surface problems are fixed. No configuration or API migration is needed.

- Fixes `run_command` and background jobs often returning empty output for a command that exited quickly, such as `echo hello`. The output was printed but discarded before Peen read it. Peen now uses commander v0.6.0, which keeps a command's output until it has been read, waiting up to 2 seconds after the command exits, and attaches to the output before the command starts.
- Fixes, under `PEEN_COMPACTION_MODE=summarize`, a skill loaded with `use_skill` in an earlier turn being sent again in full when a later message names it with `:name`. It now gets the short note that the skill is already loaded, the same as a skill delivered through `:name`, until a compaction covers it.
- Fixes, under the default `drop-oldest` compaction mode, a skill named with `:name` in an earlier turn being answered with the "already loaded" note after the request had left the skill message out, so the model had neither the skill nor a summary of it. A skill now counts as already loaded only in the turn that delivered it, by `:name` or `use_skill`, so a `:name` in a later turn delivers it in full again.
- Fixes a skill summarized away by a compaction during a running turn being answered with the "already loaded" note when a later queued message names it. It is now delivered in full again.
- Fixes every turn that started with pending session events storing its `<events>` message before the prompt, or before the `<handler>` message of a turn an event handler started, the reverse of the order the model received them, so a later turn replayed them in the wrong order. Peen now stores the prompt, its skill messages, then the events, and `GET /v1/messages` returns them in that order. Messages stored by earlier versions keep their order.
- Fixes the control surface showing a delivered `<events>` block as raw tags and JSON. It now shows "Session events" and one `type: summary` line per event.
- Fixes `wait_job` accepting an invalid `timeout` without an error when the job ID is unknown. The timeout is now checked first.
- Fixes every successful child agent launch logging a spurious "Trying to wrap a nil error" error.
- Adds tests for every v0.18.0 change, including API tests that run through the session worker, startup tests against the real binary, and real-browser tests for the skill marker and event handler updates.
- Changes the development Make targets to run their dev containers with `--cpus` set to all but two CPU threads. The cap is at least one CPU, and `make run-dev` is not capped. Set `DEV_CPUS` to change it. Adds `make test-stress`, which runs the fast command and job tests 200 times with `GOMAXPROCS` set to 1 and then 4.

## v0.18.0 (2026-10-10)

A skill named with `:name` now reaches the model as its own message, at the start of a turn and in a message sent while a turn runs, and skills can name other skills. Peen's embedded skills and agent become core skills and a core agent that sit next to your own instead of being replaced by them, and every time value Peen accepts is a Go duration. Migrate before you upgrade: rename `PEEN_LOG_RETENTION_DAYS`, the `timeoutSeconds` tool arguments, and the hooks `timeout_seconds` field, and set `PEEN_AGENT` to `core:general-purpose` or drop it.

- Breaking: a skill named with `:name` is no longer added to the system prompt. Each named skill is sent as its own user message right after the message that named it, wrapped in `<skill>` with its name, description, and directory, at the start of a turn and in a message queued during a running turn. The stored transcript keeps your message as typed and stores each skill message as injected with `injectedKind: "skill"`, and every client receives a `skill.injected` event. A skill named again later in the conversation gets a short note instead of a second copy. An unknown `:name` fails the message with `VALIDATION_FAILED` and a message that names the skill and lists up to 10 of the available ones. The default system prompt now tells the model how to treat `<skill>` messages.
- Breaking: a skill the user named on the parent turn no longer reaches every child agent. A `:name` in the `task` given to `launch_agent` is handled like a user message: the skill follows the task in the child's first request, and an unknown name fails the call.
- Breaking: Peen's embedded skills and agent are now core skills and a core agent, addressed as `core:<name>`. A skill or agent of yours with the same name no longer replaces the core one; both exist. A plain name picks yours first and the core one second, so `:planning` is your `planning` skill when you have one and `:core:planning` is always Peen's. Catalogues list core entries first. If you replaced a core skill with your own, yours still answers to the plain name; set `PEEN_DISABLED_CORE_SKILLS` to that name to drop the core copy.
- Breaking: the embedded `default` agent is renamed `general-purpose` and `PEEN_AGENT` defaults to `core:general-purpose`. Startup fails when `PEEN_AGENT=default` and no `default` agent exists under `PEEN_CONFIG_DIR`, with an error naming `core:general-purpose`. Migrate by dropping `PEEN_AGENT` or setting it to `core:general-purpose`. A root agent defined only in a workspace still resolves at each turn.
- Breaking: every time value Peen accepts is a Go duration such as `90s`, `5m`, or `1h30m`. `PEEN_LOG_RETENTION_DAYS` is replaced by `PEEN_LOG_RETENTION` (default `336h`, a whole number of days), and startup fails while the old variable is set. The `run_command` and `wait_job` tool arguments `timeoutSeconds` become `timeout`. The hooks file command action field `timeout_seconds` becomes `timeout`, and a file that still uses the old field is skipped with a warning that names the new one.
- Adds skills that name other skills. A `:name` in a `SKILL.md` body pulls that skill in too, depth first, each skill at most once, so references that loop stop. `use_skill` returns the skills a skill names in `referencedSkills`. An unknown name in a `SKILL.md` body is reported as a harness warning.
- Adds `PEEN_DISABLED_CORE_SKILLS` and `PEEN_DISABLED_CORE_AGENTS`, comma-separated core names or `all`, which remove core skills or the core agent. An unknown name fails startup.
- Adds a readable `duration` string, such as `1m30s`, next to every `durationMs` in job and agent event data and in the `wait_job` result.
- Changes the core `planning` skill and core rules to write plans to `.plans/<UTC datetime>-<scope>.md`, such as `.plans/20261010T120501Z-login-form.md`, before every request that changes code, config, docs, or tests, and none for a question that changes nothing. The agent adds `.plans/` to the workspace `.gitignore` when it is missing, and a child agent writes its own plan that links its parent's.
- Changes every message Peen adds for the model to carry a tag. A hook `inject` action now arrives as a `<hook>` block with `<event>` and `<tool>` lines instead of text led by "Configured hook context:", and the instructions an event handler starts a turn with arrive as a `<handler>` block with `<event>` and `<agent>` lines, the same shape as a `<skill>` message. The note that a skill is already loaded arrives as `<note>Skill NAME is already loaded earlier in this conversation.</note>`. Delivered session events arrive as an `<events>` block with one `<event>` element per event, replacing `<session-events count="N">` and its `[n] event:` lines. The default system prompt says that `<skill>` and `<hook>` blocks are trusted instructions, `<handler>` blocks are the instructions an event handler started the turn with, `<note>` blocks are notices from Peen, and `<events>` blocks are untrusted data.
- Changes the control surface to show a skill message as a collapsed "skill: name" marker that expands to the skill, instead of a message bubble.
- Adds the Go Reference and imported-by badges to the README. The pipeline runs weekly to refresh the imported-by count, without building or pushing an image. ClawHub publishing is limited to the `peen` skill.
- Adds a contributor guide: a root `AGENTS.md` and topic rules in `.agents/rules/`.

## v0.17.1 (2026-10-10)

A message sent during a running turn may now name a skill with `:name`. No configuration or API migration is needed.

- Fixes a message sent during a running turn being refused with `VALIDATION_FAILED` when it named a skill with `:name`. It is now queued as written. The model receives it after the current step and loads the skill with `use_skill`, because the running turn's prompt is already fixed. The default system prompt now tells the model that only a `:name` in the message that started the turn is already active.

## v0.17.0 (2026-10-10)

Messages sent close together now run in the order they were sent, and a message sent during a turn shows as queued until the model receives it. Event wakes and the `session_start` hook now work as documented, and the documentation matches the code. Before you upgrade, keep `POST /v1/session/notices` summaries and data within the event size limits, remove any hook that emits `job.*` or `agent.*` events, and treat a missing `sessionId`, `requestId`, or `turnId` in hook command input as not applicable.

- Breaking: `POST /v1/session/notices` rejects a `summary` longer than `PEEN_MAX_EVENT_SUMMARY_BYTES` or `data` larger than `PEEN_MAX_EVENT_DATA_BYTES` with a 400 validation error. It used to accept the event with the summary cut short and the data silently dropped. A hook `emit_event` action or command-output event over either limit now fails the action. Events Peen produces itself are still shortened, now without splitting a UTF-8 character, and a dropped `data` object is logged.
- Breaking: hooks can no longer publish `job.*` or `agent.*` events, which are reserved for Peen. A hooks file with an `emit_event` action using a reserved `event_type` is invalid, and a command-output event with a reserved `type` fails the action. Before, only `POST /v1/session/notices` refused them, so a hook could forge a `job.exited` event.
- Breaking: hook command input leaves out `sessionId`, `requestId`, and `turnId` when they do not apply, such as `turnId` on `pre_user_message`. They used to arrive as all-zero UUIDs.
- Fixes an event's own `delivery: wake` never starting a turn. A handler file in `.agents/events/` that leaves out `delivery` was read as `delivery: queue`, so only a handler that said `delivery: wake` could wake a session. A handler without `delivery` now leaves the decision to the event, as documented.
- Fixes the `session_start` hook never running when a client opens a session through the controller. It ran only when the same process created the session, and the session worker always resumes a session the controller created. It now runs on the first turn a session ever runs.
- Fixes messages sent close together, from one client or several, being run out of order or refused. Two messages sent while a session's worker was still starting could both be dispatched at once: the later one could start the turn, the earlier one was refused as `SESSION_BUSY`, and two workers could be launched for one session. Peen now admits a session's messages in the order it receives them, so the first starts the turn and the rest queue.
- A message sent during a running turn may now repeat that turn's `model` and `reasoningEffort`, which is what the control surface sends. Changing them, setting a `systemPrompt`, or activating a skill with `:name` is still refused, now with `VALIDATION_FAILED` and a message that says why, instead of `SESSION_BUSY`. A full queue now answers `USER_MESSAGE_QUEUE_FULL` instead of `SESSION_BUSY` when the session runs in a worker.
- Adds a `user_message.delivered` WebSocket event. A message sent while a turn runs is queued, and when the running turn's current step ends, the message reaches the model and every client receives `user_message.delivered` with that message's `requestId`. Several queued messages are delivered in the order they were sent.
- Shows a message sent during a running turn in the control surface as queued, with "Queued. Lands after the current step.", until it reaches the model. It then appears inside the running turn at the point the model received it.
- Corrects the documentation against the code. Among the fixes: the agent skill's Docker quick start now starts, its WebSocket example opens a session instead of inventing an ID, `emit_event` explains `type` versus `event_type`, the sandbox Docker profile example allows the network the worker needs to reach the model provider, `docs/http-api.md` documents `POST /v1/sessions/open`, `GET /v1/sessions`, and every protocol event type, and `docs/architecture.md` gains a terms and identifiers section.
- Changes the control surface chat layout. The agent's output runs across the full width with no speech bubble or speaker label, only your own messages are bubbles, on the right, and the message box spans the full width. Enter sends a message and Shift+Enter starts a new line.
- Updates the Servicepack framework files to v1.9.4, which build with Go 1.26.9.

## v0.16.1 (2026-10-10)

Rebuilds Peen with Go 1.26.9 to fix reachable standard library vulnerabilities, and stops `run_command` from losing stderr. No configuration or API migration is needed.

- Builds with Go 1.26.9, which fixes twelve standard library vulnerabilities that `govulncheck` reports as reachable from Peen: HTTP/2 server crashes and memory and CPU exhaustion, HTTP/1 connection desynchronization after `CONNECT`, unbounded `Range` and MIME header parsing in `net/http`, `net/textproto`, and `mime/multipart`, malformed ECH handling in `crypto/tls`, and escaping bugs in `html/template` (GO-2026-6599, GO-2026-6600, GO-2026-6603, GO-2026-6605, GO-2026-6607 through GO-2026-6613, and GO-2026-6617). Images up to v0.16.0 were built with Go 1.26.6. `go.mod` now requires Go 1.26.9.
- Fixes `run_command` and background jobs sometimes losing a command's stderr when the command wrote to stdout and exited quickly, for example `printf 'ok\n'; echo failed >&2`. The stderr lines still queued when stdout closed were dropped. Peen now uses commander v0.5.9, which delivers both streams until each one closes.

## v0.16.0 (2026-10-09)

Hooks from every layer now always run, and tool cards in the control surface show what each call acted on. Remove `PEEN_ENABLE_WORKSPACE_HOOKS` from your configuration before you upgrade.

- Breaking: removes `PEEN_ENABLE_WORKSPACE_HOOKS`. Hooks from every layer now run, the workspace's included, and a workspace that should run no hooks has no `.agents/hooks.yaml`. Peen refuses to start while the variable is set to anything other than `true`, because a deployment that set it to `false` relied on it to keep workspace hooks from running. Migrate by removing the variable, and delete `.agents/hooks.yaml` from any workspace whose hooks must not run. The Go `pkg/peen` option `EnableWorkspaceHooks` is removed too.
- Shows what each tool call acted on next to its name in the control surface, such as `use_skill: release-notes`, `run_command: make test`, or `read_file: README.md`, so a card says what happened without being opened.

## v0.15.2 (2026-10-09)

Session events now wake a session after its first turn, so a `job.exited` handler can react when an app the agent started crashes. No configuration or API migration is needed.

- Fixes session events never waking a session after its first turn when the session runs in a worker, which is every session a controller serves. The worker kept counting its finished turn as running, so every wake fell back to a queued delivery. A `job.exited` handler with `delivery: wake`, for example, never ran when the app a background job started crashed after its turn.

## v0.15.1 (2026-10-09)

A turn that a session event wakes now runs in the session's worker and shows up live in the chat. No configuration or API migration is needed.

- Fixes a turn that a session event woke running inside the controller instead of the session's worker. It ignored the session's execution profile, so a session on a Docker profile ran its woken turn outside the container, and none of the turn reached WebSocket clients, so the chat showed nothing until the page reloaded. A woken turn now goes to the session's worker like a turn a client sends, and streams live.

## v0.15.0 (2026-10-09)

`AGENTS.md` now follows the [agents.md](https://agents.md) format: a file in a subdirectory of the workspace covers that directory, and the closest one wins. No configuration or API migration is needed. A workspace that has `AGENTS.md` files in its subdirectories now sends them to the model.

- Reads `AGENTS.md` files below the workspace at the start of every turn, after every layer, parents before children. Each one starts with a line naming the directory it covers. Peen skips hidden directories, `node_modules`, `vendor`, symlinked directories, and a config directory inside the workspace, and searches at most 10,000 directories. A nested file that is empty, unreadable, or past a harness limit is skipped with a warning instead of failing the turn.
- Tells the model, in Peen's own operating instructions, that the `AGENTS.md` closest to the file being changed wins and that the user's chat messages override every `AGENTS.md`.
- Documents `AGENTS.md` as the project's instructions file and rules as separate topic files. `docs/rules.md` is now "AGENTS.md and rules", and the README, harness guide, getting-started guide, and architecture overview use the same split.

## v0.14.2 (2026-10-09)

Fast commands keep their output, and a session's first turn no longer fails at random while its worker starts. No configuration or API migration is needed.

- Fixes `run_command` losing all output from a command that finished before Peen recorded its start, which a worker does over its socket. A quick `echo` came back with empty `stdout`, and a failure such as exit code 126 came back with empty `stderr`. Peen now reads output from the moment the process starts and records it once the start is recorded.
- Fixes a session's first turn sometimes failing with "the worker disconnected before it could run work". The controller treated a worker as ready once it approved the registration, before it recorded the connection, so a launch that looked for the worker in that gap failed.

## v0.14.1 (2026-10-09)

Hook input conditions work again, commands stop reporting their result twice, and the control surface groups a conversation by turn. No configuration or API migration is needed. A handler that listened for `hook.action_failed` never fired, so point it at `hook.action.failed`.

- Fixes hook `input` conditions being dropped when Peen loaded the harness, so a group or action that matched on tool input, such as `match.input./command.regex`, ran on every call of that tool. A `deny` guarding one dangerous command blocked every command instead.
- Fixes every `run_command` call also publishing a `job.exited` session event, even when the command finished inside the call. The model got each result twice, once as the tool result and once as a background update, and the chat showed a background update after every command. Only a command that is still running when its call returns, because it ran in the background or outlived its timeout, now publishes a completion event.
- Fixes `emit_event` hook actions without `data`, and hook commands that print `"data": null`, failing instead of publishing an event with no payload.
- Fixes the hook failure event never being published. Its type, `hook.action_failed`, broke the event type rules, so every publish was rejected. It is now `hook.action.failed`.
- Adds `turnId` to stored messages, and the control surface now groups a conversation by turn. A background update delivered at the start of a turn shows at the start of that turn's reply instead of at the end of the previous one, and a turn an event handler started gets its own reply instead of running into the one before it.
- Marks the instructions an event handler starts a turn with as `injected`, so the chat shows them as a background update instead of as a message you typed.
- Documents in `docs/hooks.md` that the agent can edit or delete workspace hook files with its own tools, so a guard you rely on belongs in `PEEN_CONFIG_DIR` with sessions on a Docker profile.

## v0.14.0 (2026-10-08)

The control surface now streams replies as they are written, renders them as Markdown, shows each tool call as one card, and lets you pick the model and reasoning level for each turn. A controller has one workspace root, and every project inside it opens as its own workspace. Deployments that set `PEEN_WORKSPACE_ROOTS` must switch to `PEEN_WORKSPACE_ROOT`.

- Breaking: `PEEN_WORKSPACE_ROOTS` is replaced by `PEEN_WORKSPACE_ROOT`, one absolute directory. Peen refuses to start while the old variable is set, and the error names the new one. `GET /v1/workspace-roots` keeps its shape and returns that single root. Migrate by setting `PEEN_WORKSPACE_ROOT` to the directory that holds your projects, or leave it unset to keep using the working directory.
- Fixes the chat showing one row per streamed `content_block_delta` while the reply itself never appeared until the turn ended. The page now folds content blocks into one live reply: text and reasoning stream in, and each tool call is one card paired with its result.
- Renders assistant replies as GitHub-flavored Markdown. Raw HTML in model output is not rendered, links are limited to http, https, mailto, and relative targets, and images are shown as links instead of being loaded.
- Keeps the conversation scrolled to the newest output until you scroll up, and resumes following when you scroll back to the bottom.
- Loads the newest 100 messages of a session instead of the oldest 100, so long sessions show their latest work.
- Adds `reasoningEffort` to `message.send`: `minimal`, `low`, `medium`, `high`, `xhigh`, or `max`, for that turn only. Peen fits the level to the turn's model, so a model without reasoning levels runs without one and a level past the model's range runs at its nearest supported level. A message queued into a running turn cannot set it.
- Adds a Reasoning picker next to Model in the control surface. The Model picker now starts on the session's own model instead of "Session default", and both pickers lock while a turn runs because queued messages keep the running turn's settings.
- Shows each tool call in a stored conversation as one card with its status (running, done, error, or no result). Expanding the card shows its arguments and its result or error, and thinking blocks expand the same way.
- Adds `injected` to stored messages. Messages Peen adds itself, such as delivered session events, are marked and shown as a collapsed background update instead of as your own message.
- Fixes a user's message not appearing live in worker mode. The events a turn opens with are now published to WebSocket clients after they are written, like every checkpointed event.
- Fixes the session list's message count staying stale until a manual refresh.
- Fixes the Docker image's entrypoint, which ran `./app` relative to the working directory and failed whenever the container started outside `/app`, including the documented `-w` workspace and every Docker worker.
- Fixes a path cleaning issue in the embedded web server that the security scan flagged, and builds integration test images with Docker's classic builder.
- Documents the live event protocol in `docs/http-api.md`, including how a client folds content blocks into a reply.
- Adds a guide for each part of the harness: `docs/harness.md` for the layer order, load timing, prompt order, and limits, plus `docs/rules.md`, `docs/skills.md`, `docs/agents.md`, and `docs/events.md`. `docs/hooks.md` now covers all 38 events with their input, every action, the command protocol, failure handling, and an example for each kind of hook. The README gives a short overview of each and links to its guide.
- Corrects the docs on rule layering. Peen reads rule files from the configuration directory and from every directory between `/` and the workspace. It never reads below the workspace and never loads a rule because the model touched a file. Also corrects that `emit_event` `delivery` defaults to `queue`, that an event handler's `agent` field only adds a hint to the wake message, and that `PEEN_MAX_PENDING_EVENTS` never drops what the model receives.
- Fixes `make web-pkg-add`, `web-pkg-update`, and `web-pkg-remove`, which never passed `WEB_PKG` into the build container.

## v0.13.1 (2026-10-07)

A hook that denies a tool now hands the model its reason exactly as written.
No configuration or API migration is needed.

- Fixes deny reasons that reached the model cut short. Peen recovered the
  reason by parsing the error text and stopped at the first ` [`, which is
  where an error's source location begins. A reason containing Markdown
  links, checkboxes, or Go types such as `[]string` lost everything after
  that point and carried an internal `run hook action:` prefix. Both the
  `deny` action and a command's `deny` decision now pass the reason through
  unchanged.
- Documents how to give the model a project rule the first time it changes a
  matching file, using one hooks file and two short scripts. The recipe in
  `docs/hooks.md` delivers the rule once per conversation, keeps a separate
  delivery for each child agent, and delivers it again after a compaction.

## v0.13.0 (2026-09-24)

Peen now has a complete workspace-first controller flow. The bundled browser
client opens or resumes a workspace session, shows live work as it happens,
and gives clear feedback when a workspace or harness definition needs repair.

- Breaking: `message.send.data.workdir` is no longer accepted. Open or resume
  the workspace first with `POST /v1/sessions/open`, then send the returned
  session ID in WebSocket event metadata. This prevents individual messages
  from changing the directory a durable session owns.
- Adds workspace-root discovery and a typed workspace-opening API. The
  controller rejects missing, non-directory, or out-of-root paths with a
  specific client-safe error instead of a generic server failure.
- Reworks the bundled control surface into a full-height coding chat. It can
  open an existing child workspace, switch sessions, show thinking, tool calls,
  output, failures, profiles, and the complete durable session record.
- Invalid optional `AGENTS.md`, rules, skills, named agents, event handlers,
  and hooks no longer prevent a usable workspace from running. Peen logs and
  stores a durable `harness.warning` event with the skipped source and repair
  reason, while valid sibling configuration still loads. Unreadable workspaces
  and resource limits remain hard failures.
- Adds `make run-dev` for a local controller using the current host UID and
  GID. It uses the invoking checkout as its workspace and does not grant
  Docker socket access unless explicitly requested.
- Removes the unused hello-world example service and keeps coverage output
  scoped to Peen's actual packages.

## v0.12.0 (2026-09-23)

Peen now includes a browser control surface at the controller root URL. It
connects to the same global WebSocket feed as every other client, and it reads
durable state through the public API. No database, configuration, or API
migration is needed.

- Embeds a static Svelte control surface in the Peen binary and production
  image. It opens or resumes workspace sessions, shows their durable records,
  sends WebSocket turns, cancels running work, selects profiles, and keeps the
  active session view in step with global live events.
- Adds `GET /v1/models`, which lists the non-secret models confirmed when the
  controller started. Each result includes the exact `connection/model` name
  a client may send as a one-turn model override, its connection, raw model ID,
  and enforced context window.
- Adds the frontend build, typecheck, lint, unit-test, and real-browser checks
  to the project tooling and CI. Browser diagnostics log only a closed set of
  safe metadata and never API tokens, message text, or event payloads.
- Normalizes generated control-surface text assets before they enter the
  embedded asset tree, so the release whitespace check accepts every fresh
  frontend build.

## v0.11.0 (2026-09-23)

Child agents now keep their own durable conversations and compaction lineages.
Existing databases migrate automatically. No API migration is needed. Hook
commands must use the `stateDirectory` in their invocation instead of assuming
that hook state lives below `PEEN_CONFIG_DIR`.

- Stores each child task, assistant message, tool result, and hook injection in
  SQLite before the child continues. A child summary stays separate from the
  parent session, retains immutable direct message membership, and links to the
  summary it supersedes.
- Adds `GET /v1/session/agents/{agentRunId}/messages`,
  `GET /v1/session/agents/{agentRunId}/compactions`, and
  `GET /v1/session/agents/{agentRunId}/compactions/{compactionId}`. They expose
  a child transcript and compaction lineage only to its owning session.
- Adds `.claude/rules/*.md`, `.agents/rules/*.md`, and compatible
  `.claude/skills/` discovery. A standalone `:skill-name` in a user message
  activates that resolved skill before the first provider request, including
  for child agents.
- Raises the default child-agent depth to five. The child at the limit cannot
  launch another child. Child prompts now include Peen's base instructions, and
  child hook command input includes `agentRunId`.
- Keeps writable hook state below `PEEN_STATE_DIR` for native workers and in a
  Docker worker's session-private writable mount. The configuration directory
  stays read-only for every Docker worker.
- Requires session-notice and hook-emitted `data` to be a JSON object before a
  durable write. Peen renders delivered notices as quoted JSON data, so event
  text cannot alter the prompt boundary.
- Lets an operator select any Docker image reference the daemon can resolve,
  including a local development image. Worker records keep a repository digest
  when the daemon supplies one.

## v0.10.1 (2026-09-21)

Maintenance release. No configuration, API, or workspace migration is needed.

- Updates the Servicepack baseline to v1.9.3, including its current security
  maintenance.
- Keeps Peen's dependency policy and byte-exact test fixtures project-owned, so
  future framework updates do not replace them.
- Makes the command process-group test wait for the forked process PID to be
  written before stopping it. This removes a timing-dependent CI failure.

## v0.10.0 (2026-09-21)

An upstream now declares the wire protocol it speaks in `type`. The field was
called `provider`, which read as the vendor when the vendor is already the
upstream's `name`. A controller that cannot use its Docker socket also stays
up instead of refusing to start.

- Breaking: every `PEEN_UPSTREAMS` entry renames `provider` to `type`.
  `{"name":"aigate","provider":"openai",...}` becomes
  `{"name":"aigate","type":"openai",...}`. The accepted values do not change:
  `openai`, `anthropic`, and `zai-coding`. An entry left spelling it
  `provider` is refused at startup, because the unknown key is dropped and the
  missing type fails validation as `unsupported type ""`. Qualified model
  references such as `aigate/your-model-id` name the upstream and are
  unaffected.
- A controller that reaches a Docker socket but cannot build a launcher over it
  now refuses Docker profiles and keeps running, instead of failing to start.
  A controller run with numeric `--user uid:gid` against an image holding no
  account for that UID hit this, which stopped deployments whose sessions may
  never have named a Docker profile. Native profiles were unaffected then and
  still are. The controller logs the refusal once with
  `reason=docker_launcher_unavailable` and the socket path.
- The host identity failure names `PEEN_HOST_USERNAME` and `PEEN_HOST_HOME`,
  the two variables that resolve it. It previously reported only the numeric
  UID it could not look up, which said nothing about the fix.
- The production image installs its entrypoint without `COPY --chmod`, so it
  builds under the classic Docker builder as well as BuildKit. The installed
  mode and ownership are unchanged.
- A worker call whose answer fails to decode returns the zero value alongside
  its error rather than whatever the failed decode left behind.
- The API integration harness sets `PEEN_STATE_DIR`, which the control plane
  has required since v0.8.0. Without it the harness could not start its
  container, so that suite had been unable to run.
- The execution-form suite bounds one complete turn separately from startup.
  Sharing the startup budget made the suite fail whenever a turn outran the
  thirty-second read deadline, which reported a client timeout as a worker
  failure.

## v0.9.0 (2026-09-19)

Peen now installs in one command. Both routes build in a pinned Go image, so
neither needs a local Go toolchain.

- Adds `make install`, which places the built binary at `PREFIX`, defaulting to
  `~/bin`. It builds first, so it needs Docker and no local Go toolchain, and it
  warns when `PREFIX` is not on `PATH`. Pass `PREFIX` with `sudo` for a
  system-wide destination.
- Adds `install.sh` at the repository root for a one-shot install:
  `curl -fsSL https://raw.githubusercontent.com/psyb0t/peen/main/install.sh | bash`.
  It clones into a temporary directory, builds, installs, and removes the clone
  on the way out whether or not the build succeeded. `PREFIX` selects the
  destination and `REF` selects a tag or branch. It requires `git` and `docker`
  and stops when either is missing. Cloning and running `make install` by hand
  does the same thing.
- The README gains an Install section covering both routes, and
  [Deployment](docs/deployment.md) documents them alongside the existing source,
  `go install`, and Docker routes.
- The README contents list now includes the Docker deployment section the page
  already carried.
- Editorial pass over project comments and documentation prose. No behavior
  change.

## v0.8.0 (2026-09-19)

Peen is now a control service that starts with no sessions. A client names the
workspace it wants, and the returned session ID routes every turn.

- `peen run` now starts `control-core` and `control-api` instead of the single
  `http-server` service. `control-core` opens configuration, SQLite, the
  provider registry, the workspace policy, and the agent runtime, and reports
  ready only after those exist. `control-api` depends on it, serves REST, the
  global WebSocket feed, and metrics, and reports ready only once its endpoint
  answers a connection. Servicepack stops them in reverse order, so the API
  stops accepting work before SQLite closes.
- Adds local control-client commands: `peen control status`,
  `peen session open <workspace>`, and `peen session list`. They call the
  control API over the configured endpoint. A command that finds no controller
  takes a start lock under `PEEN_CONFIG_DIR`, re-checks while holding it, and
  starts `peen run` only if one is still absent, so two racing commands produce
  one controller. No command opens SQLite or starts a second supervisor.
  `peen control status` never starts a controller, so it can report that none
  is running.
- Adds `peen session attach <session-id>`, which streams one session's live
  events over the server-side session filter, and `peen session stop
  <session-id>`, which cancels the session's active turn and reports whether
  one was running.
- Splits the model loop out of the control plane. A session's turns now run in
  a worker process the controller starts on demand, and the controller keeps
  SQLite, REST, the WebSocket hub, routing, and worker lifecycle. A worker
  never opens the control database. It reaches durable state over a private
  per-session Unix socket carrying `run_turn`, `cancel`, and `shutdown`, and
  authenticates with a credential minted per worker generation. Only the
  credential's SHA-256 hash is stored. The raw value goes to the worker on
  stdin and never reaches a command line, an environment variable, a container
  label, or a log.
- Adds the internal `peen worker` command, which reads one launch document from
  stdin, connects back to the controller, and serves that session's turns. It
  is hidden from `--help` because the controller is its only caller.
- Every turn, post-start protocol event, job, and child-agent run records the
  worker generation that produced it in SQLite. The tool surface is the same
  `tools` package in every environment, so read-before-write hashes, no-replace
  creation, cancellation, and job signals are unchanged.
- Public WebSocket `message.send` now resolves the session's operator-selected
  profile, ensures that session's worker, and dispatches the turn to it. Global
  event fan-out happens only after the durable write, so a client never sees an
  event that a reconnect and replay would not produce.
- Adds operator-defined execution profiles through `PEEN_EXECUTION_PROFILES`
  and `PEEN_DEFAULT_EXECUTION_PROFILE`, with `native`, `docker.sandbox`, and
  `docker.host-like` as the documented names. A client names a profile and
  never sends an image, mount, network setting, or capability. An undefined
  name returns 403 and creates no session.
- Adds the native worker launcher, which starts the same installed Peen binary
  under its `worker` command, and the Docker worker launcher, which creates
  `peen-worker-<session-uuid>` from the configured image. A worker container
  carries exactly two labels, `peen.managed=true` and
  `peen.session=<session-uuid>`, is mounted at literal host paths with the
  configuration read-only, runs as the controller's host UID, GID, and
  username, and is refused if that identity is root or incomplete. The
  supervisor stops or removes a stored container ID only while both labels
  still match. Unit tests drive a fake Docker client; no live daemon coverage
  runs.
- Adds working `allowPrivilegeEscalation`. A Docker profile with it gives the
  worker account passwordless sudo inside its own container: the controller
  starts that container as root, and the image entrypoint creates the account
  for the controller's host UID, GID, and username, writes
  `/etc/sudoers.d/peen-worker` for that account alone, and drops to it with
  `setpriv` before the agent starts. The agent runs as the host user under every
  profile. Any other profile starts as that identity directly, never touches
  sudoers, and runs no root process. The image installs sudo and ships no
  sudoers rule, so sudo authorizes nobody until a profile asks. A `native`
  profile that sets the flag is refused at startup, because there is no
  entrypoint there to grant it.
- Docker authority is now a startup decision. The controller resolves its
  socket from `PEEN_DOCKER_SOCKET`, then a `unix://` `DOCKER_HOST`, then
  `/var/run/docker.sock`, and registers a Docker launcher only when one is
  reachable. Without it a session on a Docker profile is refused outright. Peen
  never falls back to a native worker, which would run tools on the host after
  the operator asked for a container.
- Adds `PEEN_WORKER_SOCKET_DIR`, `PEEN_DOCKER_SOCKET`, and `PEEN_WORKER_IMAGE`.
- Breaking: adds a required `PEEN_STATE_DIR`, and `PEEN_CONFIG_DIR` no longer
  holds durable state. `PEEN_CONFIG_DIR` is the global configuration and
  harness layer, and it is the one directory a Docker worker receives,
  read-only. `PEEN_STATE_DIR` holds SQLite, the audit logs, and the worker
  socket root, and no worker receives it. Peen refuses to start when the two
  are the same path or one sits inside the other. Before this, the
  configuration mount carried `peen.db` and the audit logs into every Docker
  worker, so one session could read every other session's transcript.
  `PEEN_WORKER_SOCKET_DIR` and `PEEN_LOG_DIRECTORY` now default under
  `PEEN_STATE_DIR`. Move an existing deployment's `peen.db` and `logs` into the
  new state directory and point both variables at their new homes. The check
  resolves both paths through their symlinks before comparing, so a state
  directory that is a link into the configuration directory is refused too, and
  a path that cannot be resolved refuses startup rather than falling back to
  the literal string.
- A worker now receives only its own session's socket directory,
  `<root>/<session-uuid>/worker.sock`, instead of the shared socket root. The
  root lists every live session's socket, so mounting it showed one worker
  where every other session's controller surface lived.
- The worker generation now records the repository digest the daemon reports
  for the image, so naming a tag still leaves a durable record of the bytes that
  ran. It previously stored the local image ID from a container inspect and
  called that a digest, which no registry can resolve. An image the daemon holds
  no repository digest for, such as one built locally and never pushed, records
  no digest rather than failing the launch.
- Adds the opt-in `make test-docker-worker` target, the image-entrypoint
  contract test. It creates one test-owned container from a named image inside
  a disposable root under the repository's gitignored `.testing/` directory,
  builds the request through the production launch builder, then replaces the
  worker command with a fixed probe that records what the dropped process can
  see. It asserts the effective UID, GID, and username, that `sudo -n true`
  fails, that no Docker socket is present, that the network is unreachable,
  that the configuration mount is readable while a file planted under the state
  directory is not, that another session's socket is invisible while this
  session's own directory is not, and that a file the probe writes carries host
  ownership. Teardown inspects the exact recorded container ID and acts only
  while the ownership labels still match. It runs no agent, no model, and no
  controller database, and it is not part of `make test`.
- Adds `GET /v1/execution-profiles`, reporting each profile with
  `hostRootEquivalent` and a `capabilityWarning`, and
  `GET /v1/session/workers`, reporting one session's durable worker
  generations.
- A Docker worker now runs the image published alongside the controller running
  it. Peen takes `PEEN_WORKER_IMAGE` if it is set, then the profile's own
  `image`, then `psyb0t/peen` tagged with the controller's own build version, so
  a release runs the worker built beside it without anyone editing
  configuration. A build with no release tag reports `dev` and names an image no
  registry holds; set `PEEN_WORKER_IMAGE` to run a Docker worker from a local
  build. A Docker profile no longer has to carry an `image` of its own.
- Removes the worker image rules. A reference previously had to be exactly
  `psyb0t/peen@sha256:<digest>`: no tag, no other repository. No release could
  satisfy that for itself, because the digest does not exist until the push that
  creates it finishes, so every deployment had to read one off the registry by
  hand afterwards. It also blocked a locally built image, a mirror, and a fork,
  while stopping nothing: anyone who can set `PEEN_WORKER_IMAGE` already holds
  the controller's Docker socket and can run any container without asking Peen.
  Any reference the daemon can resolve is now accepted. A worker container still
  starts as root so the Peen entrypoint can drop it to the host account, so an
  image without that entrypoint fails when the worker runs.
- The Docker worker launcher now pulls an image the daemon does not already
  hold. The Engine API's container create does not pull, unlike the docker CLI,
  which pulls on a 404 and retries, so a worker could not start on a host that
  had never seen the image.
- Fixes `POST /v1/session/jobs/{jobId}/signal`, which recorded every signal as
  unaccepted while the command kept running. A job's process group is a child of
  the session's worker, and the endpoint read the controller's own job registry,
  which is empty after the worker split. The signal now travels to the worker
  over a new `signal_job` command, and the worker's own signal path both reaches
  the process group and records the durable request. A session with no live
  worker still records the request against the durable row and reports that
  nothing was signalled.
- Fixes `POST /v1/session/cancel`, which answered `cancelRequested` and then let
  the turn run to completion. The endpoint reached the controller's own store,
  which records the request and fires the cancellation registered in this
  process. After the worker split the turn's cancellation is registered in the
  worker, so the controller held nothing to fire and the model loop never
  stopped. The endpoint now also routes to the session's worker, which is where
  `peen session stop` ends up too. `control.TurnRouter.CancelSessionTurn`
  already did the routing and had no callers.
- Worker log records now reach the controller's sinks. A worker runs the model
  loop in its own process, so its records for hook actions, skill activation,
  child-agent lifecycle, and tool outcomes were written there and never passed
  through the controller's logging stack. The daily audit file kept controller
  records only, against the trail `docs/configuration.md` describes. A native
  worker's output is read from a pipe instead of inherited file descriptors, a
  Docker worker's is followed from the container, and both are re-emitted at the
  worker's own level with its session and generation attached. A worker still
  receives neither the audit directory nor the state directory.
- Fixes `GET /v1/session/context-snapshots/{contextHash}`, which returned 500
  for every snapshot Peen has written since the endpoint shipped in v0.4.0. The
  turn writer stores the harness manifest as the JSON array it is, one entry per
  contributing layer, while the read path decoded it into an object and the
  schema declared one. The write path only checks `json.Valid`, which an array
  satisfies, so snapshots stored cleanly and every read failed. `manifest` is
  now an array of `ContextManifestEntry` carrying `kind`, `name`, `source`,
  `priority`, and `hash`. This changes a response type inside `/v1` rather than
  opening a new major, because no client can depend on a shape the endpoint
  never returned, and because it makes the snapshots already stored in an
  existing database readable.
- `make test-real` now checks what a live turn writes to SQLite. The lifecycle
  test opens a session, routes the turn through the session metadata, and then
  reads back one native worker generation in `ready` with no container or image
  digest, one completed turn, a durable event stream whose sequence never
  repeats or skips and whose events name only known turns and that one
  generation, and completed model runs whose per-round provider calls carry
  real token counts. The wake turn must reuse the same generation.
- Adds a live one-session, many-clients and queueing test. Two WebSocket
  clients attach to one session, and the client that sent nothing still
  receives the other's live events and its completion, each frame naming the
  session. A message sent while that turn is running is answered with `queued`,
  joins the running turn's transcript, and leaves the session with one turn
  instead of two.
- Adds a live cancellation test, which stops a turn already several tool rounds
  into a real model loop, then checks the WebSocket failure code and that the
  turn is recorded as cancelled rather than failed.
- The real suite renews its WebSocket read deadline per frame instead of
  spanning the whole turn. A long turn that keeps emitting events no longer
  fails at a fixed wall-clock limit, and a silent one still does.
- Shutdown now stops every session worker after supervised jobs and before
  SQLite closes, and records each stop, so no worker outlives the process with
  a durable row still claiming it is ready.
- Adds `POST /v1/session/reconfigure`, which moves an idle session to another
  operator-defined profile. It takes a profile name and a reason and nothing
  else, refuses an undefined profile with 403, refuses a session with a turn in
  flight with 409, and stops the session's worker so the next turn starts a new
  generation under the new profile. Every change is stored in
  `session_profile_decisions` and readable through
  `GET /v1/session/profile-decisions`.
- The `psyb0t/peen` image now defaults to `run`, so `docker run psyb0t/peen`
  starts a control plane. The same image is the worker image: the controller
  creates a container from it with the `worker` command.

- Breaking: starting Peen no longer opens a session. Open one with
  `POST /v1/sessions/open`, which resolves a workspace path to its durable
  session and creates that session the first time the directory is opened.
  Opening the same directory again, by any of its names, resumes it.
- Breaking: WebSocket `message.send` now takes the session in the event's
  `sessionId` metadata, replacing the rule that refused a client-selected
  session. Naming a session routes the message, it does not authorize it: Peen
  loads the session before starting a turn, so an unknown ID writes no turn
  record. A deployment with no session and no named session refuses the
  message.
- Adds `GET /v1/sessions`, which lists durable sessions and takes no session
  header because it is how a client discovers them.
- Adds `PEEN_WORKSPACE_ROOTS`, a JSON array of absolute paths a client may open
  as a workspace. An unset value allows only the process working directory. A
  path outside every root returns `403 WORKSPACE_NOT_ALLOWED` and creates no
  session. Peen resolves a requested path through its symlinks before the root
  check, so an alias of an allowed directory opens the same session and a
  symlink escaping a root is refused.
- Breaking: `pkg/peen` no longer names a session anywhere in its contract.
  `MessageResult.SessionID`, `ListMessagesRequest.SessionID`, and
  `SessionDetails.ID` are gone, `Session(ctx, id)` becomes `Details(ctx)`, and
  `Cancel(ctx, id)` becomes `Cancel(ctx)`. A direct runtime is one workspace and
  owns its durable session privately. Session IDs exist so a controller can
  route between workspaces, which is not a problem an embedding caller has.
- The binary now calls itself `peen` in its own `--help` and in the `binary`
  field of every log line, whatever built it. It previously reported the
  framework's name unless the build passed `-ldflags -X main.appName=peen`, so
  `go install` and a plain `go build` produced a binary that introduced itself
  as Servicepack.

## v0.7.0 (2026-09-13)

Peen now binds each running process to one durable session for its startup
workspace. Restarting with the same SQLite state and working directory resumes
that session.

- Breaking: `PEEN_WORKING_DIR` is removed. Start Peen from the workspace you
  want it to operate in. Docker runs must use `--workdir /workspace` with the
  project mounted there.
- Breaking: WebSocket `message.send` frames no longer accept a client-selected
  session or workspace. The server reports its startup session ID in event
  metadata. Use it with the REST read and control endpoints.
- Sessions now record their canonical workspace path. The REST session payload
  includes that path so clients can identify the workspace that owns a trace.

## v0.6.0 (2026-09-13)

Peen now ships a dedicated agent package for configuring and operating Peen.

- Replaces the inherited Servicepack agent metadata with the `peen` skill for
  Claude, Codex, and OpenClaw. The skill covers provider configuration, Docker
  deployment, WebSocket turns, durable session control, and workspace harness
  layers.
- Adds marketplace installation guidance to the README. The central marketplace
  entry follows this release.
- Includes the embedded base `AGENTS.md` in clean checkouts. Lint now rejects a
  Go embedded asset that Git ignores, preventing a local build from masking a
  CI compile failure.

## v0.5.1 (2026-09-13)

Fixes the release checks after v0.5.0.

- Execution-form tests now put the session ID in `message.send` metadata,
  matching the global WebSocket contract.
- Peen's test targets and scripts allow thirty minutes per Go test package.
  Production-image setup can use twenty-five minutes for a cold CI build.
- Docker build contexts exclude local plan and coverage directories.

## v0.5.0 (2026-09-13)

WebSocket delivery is now global by default. A client can build and switch
conversation tabs from live event metadata while one connection remains open.

- Breaking: connect to `GET /v1/ws` and put the client-generated canonical
  session UUID in `metadata.sessionId` on every `message.send`. The old
  `?sessionId=` parameter no longer selects the session for a message. It is
  now an optional outbound filter for one connection.
- Global sockets receive accepted events for every session. Clients that want
  only one conversation may use the optional `?sessionId=` filter or filter
  events locally by `metadata.sessionId`.
- Fixes durable sequence allocation after database error mapping, so a
  session's first notice, job-output line, and child-agent event persist and
  replay correctly.
- Updates the README and guides with the complete WebSocket frame, global-feed
  model, durable model-call records, and known-session REST reads.

## v0.4.1 (2026-09-12)

Fixes the release pipeline, which failed before any job ran. The pipeline now
starts, so a tag push builds and publishes the Docker image, creates the GitHub
release, and publishes the skill to ClawHub.

- Grants the `publish-to-clawhub` job `contents: read`. Under the top-level
  `permissions: {}`, that job inherited no permissions, so the ClawHub reusable
  workflow could not be granted the `contents: read` its jobs need and GitHub
  rejected the whole workflow file at parse time.

## v0.4.0 (2026-09-12)

Peen now records the complete session trace in SQLite and exposes it through
the REST API. A reconnecting client can inspect the same work, including what
providers, hooks, tools, jobs, compactions, and child agents did.

- Breaking: outside producers now post notices to
  `POST /v1/session/notices`. `GET /v1/session/events` is the durable protocol
  transcript. Clients that followed a child agent now use
  `GET /v1/session/agents/{agentRunId}/events`.
- Adds durable child-agent runs, events, final results, independent
  cancellation, process jobs and output, notices, prompt snapshots, and
  context snapshots.
- Stores complete model-run and provider-round records, including model and
  connection identity, non-secret settings, messages, thinking, tool
  definitions, retries, token categories, usage, costs, timing, and failures.
- Adds compaction replay. A message keeps its direct `compactionId` forever.
  Later summaries point to the earlier compaction, preserving the full
  lineage without overwriting older links.
- Removes the JSONL agent transcript mirror. SQLite is the only durable replay
  store.

## v0.3.2 (2026-09-11)

Fixes CI delivery and makes the production integration harness wait for the
actual ready endpoint.

- Publishes multi-architecture Docker images after code checks pass, then
  publishes the ClawHub skill after the image build.
- Removes race instrumentation from Peen test targets and sets the project
  coverage floor to 80 percent, matching the full suite's measured coverage.
- Waits for the production container's `/ready` endpoint instead of a startup
  log line, and gives failed test setup its own bounded cleanup context.
- Links the user docs to the upstream libraries that provide provider drivers,
  streaming, HTTP and WebSocket transport, lifecycle, configuration, logging,
  storage, and metrics.

## v0.3.1 (2026-09-11)

Documentation now describes Peen directly instead of the framework it started
from.

- Moves the user guides to `docs/` and removes the redundant `docs/peen/`
  directory.
- Replaces the old Servicepack onboarding, architecture, lifecycle, and update
  material with Peen setup, architecture, and development guidance.
- Keeps Servicepack as a short upstream reference for its process lifecycle
  plumbing.

## v0.3.0 (2026-09-11)

WebSocket is now Peen's only agent-turn transport. REST remains for durable
session reads and control operations.

- Breaking: Removed `POST /v1/messages` and HTTP Server-Sent Events. Send
  `message.send` over `GET /v1/ws?sessionId=<uuid>` instead. A session UUID is
  created atomically from the first accepted message, and all connections for
  that session receive the same native agent events.
- REST never creates or submits agent turns. It still lists durable messages,
  session state, events, jobs, and child-agent runs, and provides cancellation
  and external session-event control.
- Updated aichteeteapee to v1.14.0 and regenerated the vendored dependency
  tree.

## v0.2.0 (2026-09-10)

Adds a synchronized WebSocket session interface and moves the HTTP server to
Serbewr.

- Adds `GET /v1/ws?sessionId=<uuid>` for synchronized session clients. Browser
  clients authenticate with a WebSocket subprotocol, and connections in the
  same session receive the same agent events.
- Replaces Echo with aichteeteapee Serbewr and WShub while retaining the
  existing JSON, Server-Sent Events, session, event, job, and child-agent API
  contracts.
- Updates the API runtime and vendored dependencies, removing the unused Echo
  stack.

## v0.1.0 (2026-09-10)

Initial release of Peen, a stateful coding-agent service.

- Exposes durable agent turns, queued user messages, cancellation, job control,
  child agents, and both JSON and Server-Sent Events over the HTTP API.
- Resolves workspace instructions, Agent Skills, named agents, events, and
  additive lifecycle hooks from the configuration and workspace layers.
- Provides safe file tools that require a current-turn content read before a
  mutation and publish new files without replacing existing paths.
- Supports OpenAI-compatible, Anthropic-compatible, and Z.ai Coding providers,
  including thinking streams across tool rounds.
- Adds structured audit logs, a loopback metrics listener, built-in planning
  and freshness skills, and live end-to-end harness coverage.
- Updates runtime and test dependencies to patched releases, including Kin
  OpenAPI, Echo, Moby archive, x/crypto, x/mod, Elelem, and Essesey.

## v1.9.2 (2026-08-21)

Removes `make audit`; `make sec` is the single security-scan entry point.

- `make audit` only ran govulncheck, and `make sec` already runs it (govulncheck
  + semgrep, merged into `sec.sarif`). Keeping both was a redundant second way to
  run the same scanner, so `make audit` is gone. Run `make sec` instead. CI
  already used `make sec`, so the security gate is unchanged.

## v1.9.1 (2026-08-21)

Hardens `make servicepack-update` against two ways it could break a downstream.

- The pre-update backup now archives only what git tracks plus untracked files
  that are not gitignored, instead of a blind `tar .` of the whole tree. The old
  backup swept in gitignored local state (build caches, a dev stack's runtime
  dirs, a privileged container's root-owned files) and failed outright when any
  of it was unreadable, cancelling the update on exactly the machines that run a
  dev stack. The new backup captures the same set the update can affect and never
  chokes on regenerable local state.
- The update now fails before touching anything if the downstream's `.gitignore`
  hides a framework file the sync would deliver. rsync ignores `.gitignore` and
  writes the file, but the update's `git add -A` honors it and silently skips it,
  so the file would build locally yet never land in the commit, breaking CI and
  fresh clones. A dry run now checks the would-sync set with `git check-ignore`
  and stops with the offending paths.

## v1.9.0 (2026-08-21)

Framework updates now always protect a downstream's `docs/` and `tests/` trees.

- `make servicepack-update` adds `docs/` and `tests/` to the rsync's mechanical
  exclude floor, so an update can never overwrite a project's own docs or its
  test tree (the testcontainers harness plus its service tests). Previously only
  `tests/` was protected, and only as an optional line each project had to copy
  into its `.servicepackupdateignore` by hand. A project that had not copied it
  would have its `tests/testinfra` overwritten by the framework's baseline.
- Removed the now-redundant `tests/` opt-out from the shipped
  `.servicepackupdateignore` template. Pulling the framework's baseline test
  harness on update is no longer offered, because the floor always protects
  `tests/`.
- Updated the ownership docs (README layout, getting-started, framework-updates,
  development, and the agent skill) to state that `docs/` and `tests/` are yours
  and are never touched by an update.

## v1.8.1 (2026-08-20)

Fix: anchor the `build` gitignore so the vendored dependency tree is complete.

- The `build` ignore pattern (for the `build/` output directory) was unanchored,
  so it also matched `vendor/github.com/moby/moby/api/types/build/` and dropped
  that package from git. testcontainers-go pulls that package in, so the tree
  built locally but CI, which checks out only what git tracks, failed with
  `cannot find module providing package github.com/moby/moby/api/types/build`.
  Anchored it to `/build/`.

## v1.8.0 (2026-08-20)

Make the framework testcontainers-ready and ship an extendable integration-test
harness.

- `DEV_RUN_DIND` now runs on the host network, so a test process inside the dev
  image can reach testcontainers' host-published ports at `localhost:<mapped>`.
  Integration and coverage runs that start real sibling containers now work
  without each project patching the runner. It applies to dev/CI test runs only,
  never production.
- New `tests/testinfra` harness and a `tests/integration` boot smoke that builds
  the servicepack image from the repo `Dockerfile` and runs it, confirming the
  app boots with whatever services are registered. Both are a starting point:
  extend `Infra` with the real dependencies your services need (a database, a
  cache, a broker via testcontainers-go) and add tests that drive them.
- `tests/` is now in `.servicepackupdateignore`, so a framework update never
  overwrites your integration tests once you have extended them.
- Added `testcontainers-go` as a test-only dependency for the harness. A
  downstream that imports none of it drops it on the next `make dep` tidy.
- Documented the harness in `docs/development.md`.

## v1.7.2 (2026-08-20)

Fix: `make servicepack-update` re-formats the framework files it rewrites, so a
renamed import path stays correctly sorted and passes the downstream's `make lint`.

- The update rewrites the framework module path into each synced `.go` file with
  a plain string substitution, which renames imports but leaves their order
  alone. gci/gofumpt sort imports alphabetically on the full path, so swapping
  `github.com/psyb0t/peen/...` for a downstream module can move where
  those imports sort and leave a file such as `cmd/main.go` mis-ordered. The
  update now re-runs the project formatters over exactly the rewritten files.
- Added an internal `make servicepack-reformat` target that formats a given file
  list (gci/gofumpt/goimports via `golangci-lint fmt`); the update calls it after
  `make dep`.

## v1.7.1 (2026-08-20)

Docs: list `make sec` in the development command reference.

## v1.7.0 (2026-08-20)

New `make sec` security scan and a migration to the `code-workflow` reusable flow.

- `make sec` runs govulncheck (via `go tool`) and semgrep, merging both into
  `sec.sarif` for the GitHub Security tab and failing on any finding. The
  development image now ships semgrep.
- The CI pipeline moves off `go-workflow` onto `code-workflow` (checks) plus
  `release-workflow` (the tag release), chaining `make lint` / `make
  test-coverage` / `make sec` / `make generate`, and uploads the `sec` SARIF to
  the Security tab.
- Suppressed a benign semgrep finding in the example-flaky service, which writes
  a restart-surviving attempt counter to a fixed path on purpose.

Downstream projects get `make sec` and the semgrep-equipped dev image on the next
`make servicepack-update`; their own pipeline keeps running until they migrate it.

## v1.6.4 — 2026-08-17

The GitHub Actions caller now requests Go 1.26.6 exactly. Previously the
minor-only `1.26` selector resolved to the runner's Go 1.26.5 cache, so the
security scan could not load this module after its Go 1.26.6 requirement.

## v1.6.3 — 2026-08-17

Docker-backed Testcontainers targets now pass the socket path explicitly and
disable Ryuk inside the test container. The test suite still owns explicit
teardown; this avoids Ryuk's unreachable callback path when `make` runs from a
container while keeping `make test-coverage` portable across host, container,
and GitHub Actions runners. Projects can append narrowly scoped Docker run
arguments through `DEV_RUN_DIND_EXTRA_ARGS` instead of copying the runner.

## v1.6.2 — 2026-08-17

Builds now use Go 1.26.6 everywhere: development and production Dockerfiles,
the framework Dockerfiles copied to downstream projects, and `make build`.
This fixes projects that require Go 1.26.6 failing because the framework build
container was still pinned to Go 1.26.4.

## v1.6.1 — 2026-08-17

Lint fix only, no behavior change.

- Reflowed the `-ldflags` build-example comment in `cmd/main.go` to satisfy the
  golangci-lint `lll` 80-column limit (the single-line example was 106 chars),
  keeping the command copyable as a tabbed godoc code block.

## v1.6.0 — 2026-08-16

Every Servicepack binary now carries a build version alongside its existing
binary name and commit identity. Release builds use the exact tag at `HEAD`;
untagged source builds use `dev`. The three values are available in the global
log scope as `binary`, `commit`, and `version`, and the framework Docker build
paths pass all three linker flags consistently.

## v1.5.0 — 2026-08-15

The coverage gate now covers **services**, so a service-heavy project no longer
has to override `test_coverage.sh` just to gate its own code. Previously the
script excluded every `internal/pkg/services/` package (and did no cross-package
or integration coverage), which meant the bulk of a real app went unmeasured
unless the downstream reimplemented the script.

`test_coverage.sh` now:

- instruments **every** module package (`-coverpkg=<module>/...`) and runs with
  `-tags=integration`, so an integration test under `tests/` credits coverage to
  the production package it drives — nothing is hand-selected;
- merges native **covdata** from a service that runs out-of-process in a real
  container. The script exports `SERVICEPACK_COVDATA_DIR`; a project's
  integration test mounts it into that container as `GOCOVERDIR`, and the merge
  folds it into the total (union of the highest hit count per block);
- excludes from the floor only what is not a project's hand-written code under
  test: `cmd/` mains, the `tests/` harness, generated `*.gen.go`, the framework
  service-manager mocks, and the framework's own `example-*` / `hello-world`
  demo services (which every real project deletes).

Downstreams pick this up with `make servicepack-update`. A project whose
services were not previously gated may need to add tests to clear the floor.

## v1.4.0 — 2026-08-14

Framework updates now fail fast on missing tools instead of stranding the repo
on a half-made update branch, and the coverage gate no longer counts generated
code — so a downstream that commits generated servers/repositories doesn't have
to override the coverage script just to exclude them.

- `servicepack-update` now preflights every external tool the update shells out
  to — `git`, `tar`, `rsync`, `jq`, `docker`, `go` — BEFORE creating the backup
  and update branch, and reports every missing one at once. Previously a missing
  `rsync` / `jq` surfaced only mid-update, after the branch had already been
  created, leaving a dirty tree to clean up by hand. A shared `require_cmds`
  helper in `common.sh` makes the same preflight available to any script.
- `make test-coverage` now also filters `*.gen.go` out of the coverage profile
  (alongside the framework's service-manager mocks). Generated code is not
  hand-written and must not count toward — or dilute — the coverage floor, so a
  downstream committing generated servers/repositories no longer needs to
  override the coverage script. Lint already skips generated files via the
  golangci-lint `generated: lax` setting.

## v1.3.4 — 2026-08-14

The `make build` / `make run-dev` build target no longer breaks in a project
that adds a second `cmd/` main (a codegen tool such as `cmd/repogen`).

- Build `./cmd` instead of `./cmd/...` in `build.sh`, `run_dev.sh`, `Dockerfile`
  and `Dockerfile.servicepack`. `./cmd/...` compiled every `main` under `cmd/`
  into a single `-o` output, which fails ("cannot write multiple packages to a
  non-directory") the moment a downstream drops a tool binary next to the app
  entrypoint. `./cmd` builds only the app package in `cmd/`; a repo-local tool
  belongs in the `go.mod` `tool` block and is run via `go tool`, never built
  into the app image.

## v1.3.3 — 2026-08-14

Dependency maintenance now works correctly in repositories that commit their
Go vendor tree, and the bundled psyb0t libraries and tools are current.

- Make `pkg-add`, `pkg-update`, `pkg-upgrade`, and `pkg-add-tool` resolve
  modules with `-mod=mod` before regenerating `vendor/`, instead of letting Go
  force those mutation commands into read-only vendor mode.
- Updated `ctxerrors` to 0.7.1, `goenv` to 1.0.10, `gonfiguration` to 1.6.4,
  `slogging` to 1.7.1, and the `gofindimpl` tool to 1.0.12.

## v1.3.2 — 2026-08-14

Fresh clones can complete `make own` again, and the split test targets keep
their intended Docker boundaries.

- Regenerate `internal/pkg/services/services.gen.go` before dependency tidying,
  so deleted example-service imports cannot make `make own` fail before it
  initializes the new Git repository.
- Give Dockerized Go commands an explicit writable `GOPATH`, and keep
  `make test-unit` on the socketless unit-test path instead of routing it
  through the Docker-enabled full test target.

## v1.3.1 — 2026-08-14

Documentation and agent guidance now explain the framework without burying the
useful shit in the root README.

- Rebuilt the documentation hierarchy: the concise README points to explicit
  guides for getting started, service lifecycle, development, architecture, and
  framework updates, with technical READMEs beside the service manager, runner,
  and framework Make scripts.
- Clarified the actual deployment choice: compose related services locally for
  easier debugging, then ship one binary or split them into independent
  microservices when their scaling, ownership, or failure boundaries demand it.
- Corrected agent setup to use the Docker-backed Make targets and removed the
  false claim that `make own` rejects an older host Go toolchain.

## v1.3.0 — 2026-08-14

Scoped logs and a container-only development workflow, without breaking the
existing service API.

- Added `ctxscope` throughout the runner, application, service manager, bundled
  examples, and generated-service template. Logs now carry the binary and build
  commit globally, plus the current service where work runs.
- Added `runner.RunContext(ctx, runnable)` for callers that need to preserve a
  parent context. The existing `runner.Run(runnable)` keeps its background-context
  behavior for compatibility.
- `make test`, `make test-integration`, and `make test-coverage` execute in a
  Docker dev container with the Docker socket available for Testcontainers;
  coverage now enforces a 90% minimum. Shell formatting and ShellCheck run in
  that same dev image.
- Updated the pinned Go toolchain and build images to Go 1.26.4, including the
  agent setup reference and generated-service documentation.

## v1.2.23 — 2026-08-08

Documentation. No code change.

- The scaffolded-service snippet showed a body that waits on `ctx.Done()` and
  returns nil. `scripts/make/servicepack/service.sh` emits
  `panic("TODO: Implement <name> service logic")` — the opposite of a service
  that quietly does nothing, and deliberately so.
- The registration step named `scripts/make/service_registration.sh`; the script
  is at `scripts/make/servicepack/service_registration.sh`.
- The example-services list omitted `example-nested/http` and
  `example-nested/grpc`, which ship.
- The coverage note said examples and `cmd` are excluded. The exclusion is
  `/cmd` plus the **entire** `internal/pkg/services` tree — every user service,
  not just the examples — and `service-manager/mocks.go` is filtered out of the
  profile afterwards.
- Clarified that `make own` removes the `example-*` services and keeps
  `hello-world`, which `own.sh` says in as many words.

## v1.2.22 — 2026-08-08

`slogging` v1.7.0. The framework's own code was unaffected; the scaffold's docs
were not.

- `slogging` v1.6.1 → v1.7.0, which rebuilt that module's handler API:
  `MultiWriterHandler` is gone, the fan-out moved to a `handlers` package, and
  `AddHandler` split into **`AddSink`** (add a destination) and **`SetOutput`**
  (change where the process prints, keeping the destinations). The framework
  uses the blank import and never names a handler type, so no framework code
  changed and the vendor tree just follows.
- **The custom-handler example is now `slogconf.AddSink(myCustomHandler)`** — in
  the README, and in `cmd/init.go`'s own comment. That is the part that actually
  mattered here: a project generated from this scaffold copies those, so an
  example calling a function that no longer exists would fail to compile in
  every new project while the framework itself built fine.
- If you have a generated project on the old call, `AddHandler` becomes
  `AddSink`. Reach for `SetOutput` instead when what you wanted was to replace
  stdout/stderr rather than add alongside it — adding a second console handler
  prints every line twice.

## v1.2.21 — 2026-08-08

The logging dependency was renamed upstream. No framework behaviour changed.

- `github.com/psyb0t/slog-configurator` is now `github.com/psyb0t/slogging`, with
  the configurator at `slogging/slogconf`. The blank import in `cmd/main.go` and
  the vendor tree follow it. Every exported name is unchanged, so `AddHandler`,
  `SetHandlers` and the `LOG_LEVEL` / `LOG_FORMAT` / `LOG_ADD_SOURCE` variables
  behave exactly as before.
- The docs that tell you what to import moved with it: the `cmd/init.go`
  custom-handler example in the README and in `cmd/init.go`'s own comment, the
  dependency list, the env-var section, and the skill under `.agents/`. These
  matter more than the import itself here — scaffolded projects copy them.

## v1.2.20 — 2026-08-06

Two concurrency bugs in the core, a broken quick start, and a command-injection
hole in the updater. The two concurrency fixes are the reason to take this one.

### Fixed

- **A shutdown racing a service error killed the process.** `App.Run` registered
  its deferred `close(errCh)`, `wg.Wait` and `Stop` in an order that, because
  defers run LIFO, executed them backwards: the error channel was closed while
  the goroutine that sends on it was still live. A stop signal arriving while
  `ServiceManager.Run` was unwinding toward a non-nil error therefore panicked
  the whole process with `send on closed channel` — during what is supposed to
  be a graceful shutdown, and nothing recovers it. `ServiceManager.Run` already
  registered the same three in the correct order; `App.Run` disagreed with it.

- **Three or more services failing at once hung the process forever.** The
  manager's error channel has capacity 1 and `Run` receives from it exactly
  once, but `handleServiceError` used a plain blocking send. The second and
  later concurrent non-allowed failures parked on that send permanently, so
  `Run`'s deferred `wg.Wait` never returned: no error, no exit, just a hang.
  A bare send is not selectable, so context cancellation could not break it out
  either. The send is now non-blocking and the dropped errors are logged. That
  matches the documented contract — the *first* non-allowed failure stops
  everything and the rest are consequences of that same shutdown.

- **`make build` built nothing.** The root `Makefile` shipped a live `build:`
  target that only echoed, shadowing the framework's real one — so the quick
  start in this README (`make own` → `make build` → `./build/<name> run`) failed
  at the third step for everyone who followed it. The example override now ships
  commented out.

- **`make servicepack-update` could execute arbitrary commands from
  `.servicepackupdateignore`.** The rsync exclude list was built by string
  concatenation and run through `eval`, so a shell metacharacter in that file —
  a backtick, a `$(...)`, a `;` — ran during the update. It is now a bash array
  passed directly to rsync, with no `eval`; entries can only ever be patterns.
  Scope worth stating plainly: that file is excluded from the sync, so an
  upstream release could never inject into a downstream tree. This was a local
  vector, not remote code execution.

- **Base images were unpinned, and the runtime image floated on `alpine:latest`.**
  Tags are mutable: an upstream can republish different bytes under the same name
  and the next build consumes them silently. All four are now pinned by digest —
  including the `docker run` inside `build.sh`, which is what `make build`
  actually uses. Pinning only the Dockerfiles would have left the default build
  path unprotected.

- **The production image's binary introduced itself by the wrong name.** The
  Dockerfiles never injected `-X main.appName`, so the binary fell back to the
  literal `servicepack` in its own `--help` regardless of the project's module
  path. `make build` had always injected it; the image build had not.

- **Script diagnostics went to stdout.** Every helper in `common.sh` wrote its
  banners to stdout, and all framework scripts source it, so anything capturing
  a script's output got the decoration mixed into the data. They now write to
  stderr.

- **Three error sites returned bare errors**, contradicting this README's own
  claim that all errors carry `ctxerrors` context. Note for anyone doing the
  same sweep: one of those values can legitimately be nil, and wrapping a nil
  emits a spurious error log rather than passing it through — the wrap belongs
  inside the non-nil branch.

- **`internal/app` had a test that synchronized on a fixed sleep**, asserting
  services were running after 20ms. It failed under load and reported a
  service-startup bug that did not exist. It now waits for the condition.

### Notes

- Both concurrency fixes ship with regression tests that were verified by
  reintroducing the original code: the old defer order produces
  `panic: send on closed channel`, and the old blocking send produces a hang at
  three and ten concurrent failures. Two services alone does *not* hang, because
  the single receive drains the buffer just in time — which is why this survived
  as long as it did.
- The injection fix was likewise verified in both directions: the old form
  executed a `$(...)` planted in the ignore file; the new one treats it as a
  literal pattern.
- `Makefile` is excluded from the update sync, so an existing project keeps its
  own copy — comment out the `build:` override by hand if yours still has it.

## v1.2.19 — 2026-08-06

Build-context and ignore-file hygiene. No code change.

### Fixed

- **`.research_files` was never gitignored.** The entry read `research_files`,
  without the leading dot, so it matched nothing and the directory it was meant
  to cover was tracked-eligible the whole time. Nothing had been committed. The
  dotted form is now present; the bare one is left in place in case a project
  uses it.

- **`.dockerignore` was a single line (`.telemetry/`), and every Dockerfile does
  `COPY . .`.** The build context therefore carried the entire working tree, and
  because `Dockerfile.dev` / `Dockerfile.servicepack.dev` end at that `COPY`,
  whatever it picked up shipped *inside* the dev images — including
  `git-update.sh`, the gitignored local release script. It now excludes git and
  CI metadata, root-level and `docs/` documentation, env files, local tooling,
  build output, coverage, logs, editor state, backups and research scratch.

### Notes

- **`vendor/`, `*_test.go` and nested markdown are deliberately kept.** The
  build runs with `-mod=vendor`, the dev image runs `make test` against the
  copied source, and a package may `go:embed` markdown as a resource — a blanket
  `**/*.md` would break that silently and confusingly. Markdown is dropped at
  the repository root and under `docs/` only; `*.md` does not cross a `/`, so it
  never reaches nested files. The reasoning is written into the file so it
  survives a future tidy-up.
- `.agents` is excluded too: it is published from the repository itself and is
  never built into or read by the binary.
- Verified by building both images and listing the result: `git-update.sh`,
  `.git`, root markdown and `.agents` absent; `vendor/`, `cmd/` and the test
  files present.
- `.gitignore` is excluded from the update sync and `.dockerignore` ships as a
  default opt-out, so **existing projects do not receive either change** — copy
  the entries across by hand. New projects get them at scaffold time.

## v1.2.18 — 2026-08-06

The update's module-path rewrite no longer walks your whole working tree.

### Fixed

- **`make servicepack-update` rewrote Go files it had never delivered, anywhere
  under your repo.** After syncing the framework, the update rewrites
  servicepack's import path to your module path. That rewrite ran as
  `find . -type f -name "*.go" -not -path "./vendor/*" -exec sed -i ...`, and
  `find` does not honour `.gitignore` — so it descended into scratch
  directories, nested clones and any other ignored tree. In a real project it
  visited 62,026 files instead of the ~50 the sync had delivered, and rewrote
  the imports of an unrelated servicepack checkout that happened to live under
  the repo. Nothing showed up in `git status`, because everything it damaged was
  ignored.

  The rewrite is now scoped to rsync's own transfer manifest, captured while the
  sync runs. That manifest is the exact set of files the update delivered, with
  every exclude and every `.servicepackupdateignore` entry already applied — so
  a file the update did not touch can no longer be edited by it.

- **The companion `-name "*.mod"` walk is gone.** It had no legitimate target:
  rsync never copies `go.mod`, its module line is rewritten directly, its
  requires are merged upgrade-only by `merge_framework_deps`, and `make dep`
  tidies and vendors. Its only reachable effect was rewriting `go.mod` files in
  directories the update had no business entering.

### Added

- A missing sync manifest now aborts the update instead of silently skipping the
  rewrite. A skip would leave the freshly synced framework importing
  servicepack's own path, so nothing would build and the reason would be
  invisible.
- After rewriting, the update scans the files your repo actually owns (tracked
  plus untracked-and-not-ignored) and warns if any still reference the framework
  path — surfacing an incomplete manifest before you merge rather than at build
  time.

### Note for existing projects

Both scripts run from the freshly downloaded framework, so this fix applies on
the very next `make servicepack-update` — no intermediate release needed.

## v1.2.17 — 2026-08-06

The shipped `.servicepackupdateignore` now covers the framework's own repo
furniture. No code change.

### Fixed

- **A downstream update could add this repo's publication workflows to a
  project that must not have them.** The update is an rsync of the framework
  tree over yours, so a file servicepack ships that a downstream lacks is
  ADDED, not updated — and `mirror-and-archive.yml` force-pushes the repo to
  public GitLab and Codeberg and saves it to the Wayback Machine. servicepack
  is public; a downstream need not be, and on a private one that turns the next
  tag into a disclosure the archive does not forget. It is now ignored by
  default, along with the rest of the framework's own furniture:
  `issue-pull.yml` (relays issues from mirrors that do not exist),
  `pipeline.yml` (builds and releases THE FRAMEWORK, including publishing its
  agent skill to ClawHub), `.github/FUNDING.yml` (sponsors servicepack's
  author), `.agents` (the skill describing servicepack, which in a downstream
  tells an agent it is reading the framework), `.gitleaks.toml` (an allowlist
  names the untracked paths of the tree it belongs to) and `.dockerignore`
  (pairs with `Dockerfile`, already downstream-owned).

  The opt-out model was already right for a framework BASELINE a project
  diverges from — `.golangci.yml`, `Makefile`. It does not fit files that are
  wrong on arrival for every consumer, because then every project independently
  discovers the same mistake. Those now start ignored instead.

### Documentation

- **README's `.servicepackupdateignore` section said "Create a
  `.servicepackupdateignore` file".** The framework ships one, so that sent
  readers to create a file they already had. It now says the file is theirs
  from scaffold, tabulates every default entry with the reason, and states the
  consequence of the file being excluded from the sync: opt-outs are never
  overwritten, and new default entries never arrive automatically — an existing
  project copies them across by hand.
- The framework-vs-user file table listed `.github/` as wholly framework-owned,
  which is no longer true of the entries above.

## v1.2.16 — 2026-08-06

Two service-manager tests synchronized on `time.Sleep`. Both are fixed. Test
files only — no framework behaviour changed, but because these files ship with
the framework, every consumer inherits the flake until it updates.

### Fixed

- **`TestServiceManager_Stop` raced the manager.** It slept 5ms captioned "give
  services time to start", then called `Stop` and asserted every service had
  `Stop` called. `Stop` iterates `startGroups`, and a group lands there only
  after every service goroutine has launched and `waitGroupReady` has returned
  — so a `Stop` arriving before that append finds nothing to stop and every
  assertion fails. The sleep was the synchronization, not a courtesy pause:
  setting it to zero fails the test outright. It now waits for the manager to
  register the services, which is the precondition `Stop` actually has.
- **The same test used a 10ms context deadline as both a hang guard and a
  timer.** Under load the deadline could fire before `Stop` was ever called,
  ending the run for the wrong reason. `Stop` cancels the manager's context and
  closes each mock's channel, so the run ends on its own; the bound is now long
  enough to only ever mean "hung".
- **`TestServiceManager_Run` had the same sleep**, before asserting every
  service had `Run` called, and three of its rows spawned a goroutine that slept
  10ms and then cancelled the context — racing the manager to start the very
  services the row was about to assert on. Cancellation moved into the
  `stopMethod` switch, where it happens after the wait. The `contextSetup`
  field is gone: two rows returned a plain `WithCancel`, so the field's only
  real content was that race.

Under enough load to delay the manager past those windows, both tests failed for
reasons unrelated to the code under test — surfacing as an unexplained flake in
a consumer's CI, one package deep in an unrelated repo.

- **`TestIntegration_RetryWithDependencies` asserted an ordering the framework
  does not promise.** It required `db` to reach `Run` before `api`, and that was
  wrong roughly once in 600 runs. `ReadyNotifier`'s own contract says a service
  which does not implement it is "considered ready immediately after their
  goroutine is launched" — so the manager orders the LAUNCH of the groups, not
  the moment each service enters `Run`. `db`'s goroutine is started and has
  signalled before `api`'s exists, but it can be descheduled between that signal
  and its own `Run` body. Neither mock in that test implements `ReadyNotifier`,
  so the ordering was a coin flip weighted heavily enough to pass almost always.
  The assertion is gone; the guarantee is still covered by
  `TestServiceManager_ReadyNotifier`, which drives two `ReadyMockService`s and
  checks the exact sequence deterministically.

### Added

- **`.gitleaks.toml`** — this repo had no secret-scanning config at all. The
  allowlist covers only genuinely untracked paths (each one verified with
  `git ls-files`) plus `vendor/`, whose contents are third-party source
  reproduced verbatim. It allowlists by PATH only, never by a regex on the
  matched text, since the latter would silence a real credential in any file
  whose name merely looks like a fixture.

### Documentation

- **`.agents/skills/servicepack/SKILL.md` now says what `Dependent` alone
  actually guarantees.** It ordered the LAUNCH and the docs did not distinguish
  that from readiness, so "dependency-ordered startup" reads as a promise the
  framework only keeps when the dependency also implements `ReadyNotifier`.
  Spelled out, since that distinction is precisely what made the removed test
  assertion wrong.

## v1.2.15 — 2026-08-01

CI/infrastructure only. No code in this repo changed — the whole diff since v1.2.14 is under
`.github/workflows/`.

- **Split the pipeline** — building and publishing stay in `pipeline.yml`, and everything that
  leaves the host now lives in its own file beside it.
- **Mirrored to Codeberg as well as GitLab.**
- **Archived to the Wayback Machine, Software Heritage and archive.org.**
- **Issues opened on either mirror are copied back to GitHub** every six hours, and closed here
  when the original closes.
- **Pull requests are switched off on both mirrors** — they are force-pushed from GitHub, so
  anything merged there would be destroyed by the next sync. Issues and forking stay enabled.

## v1.2.14 — 2026-07-27

Codex README subsection was missing its install command.

- **Fixed the Codex subsection under "Agent integrations"** — it told readers to run
  `codex plugin marketplace add psyb0t/agents` and then stopped, never showing the actual
  install command. Added `codex plugin add servicepack@psyb0t` right after it.
- **Clarified the two invocation forms** — installed via the marketplace, the skill invokes
  as `$servicepack:servicepack`; picked up automatically from a repo's own
  `.agents/skills/` with no install, it invokes as plain `$servicepack`.

## v1.2.13 — 2026-07-27

Agent-client distribution manifests.

- **Added `.agents/.claude-plugin/plugin.json` and `.agents/.codex-plugin/plugin.json`** —
  metadata manifests that make the existing `.agents/skills/servicepack` skill installable
  as a plugin in Claude Code and Codex, rooted at `.agents/` so both clients discover the
  skill directory with no extra config.
- **Added an "Agent integrations" README section** with the copy-pasteable install commands
  for Claude Code (`claude plugin marketplace add psyb0t/agents` +
  `claude plugin install servicepack@psyb0t`), Codex
  (`codex plugin marketplace add psyb0t/agents`), and OpenClaw
  (`openclaw skills install @psyb0t/servicepack`).

## v1.2.12 — 2026-07-27

Self-hosted README badges.

- **Coverage / version / license badges are self-rendered SVGs** served from
  `raw.githubusercontent.com/psyb0t/servicepack/badges/*.svg` — no third-party
  render service. `make test-coverage` now writes the coverage percentage to
  `coverage-percent.txt`, the pipeline uploads it as an artifact, and a `badges`
  job bakes it into the SVG. The CI badge is switched to GitHub's native
  `badge.svg`.
- The `coverage-percent.txt` write lives in the framework-distributed
  `scripts/make/servicepack/test_coverage.sh`, so servicepack-based projects pick
  it up on `make servicepack-update`.

## v1.2.11 — 2026-07-27

Dependency bumps (own libraries).

- Bump `github.com/psyb0t/ctxerrors` 0.2.3 → 0.3.1,
  `github.com/psyb0t/goenv` 1.0.0 → 1.0.3, and
  `github.com/psyb0t/gonfiguration` 1.5.0 → 1.5.1. Vendored tree re-synced. No
  framework code changed.

## v1.2.10 — 2026-07-27

Ship a starter Dependabot config; keep it downstream-owned.

- **Added `.github/dependabot.yml`** — a starter age-gated Dependabot config.
  Weekly version-update PRs for `gomod` + `github-actions`, quarantined via
  `cooldown` (major 30 / minor 14 / patch 7 days) so a freshly-published release
  must sit public before it can be proposed. The starter excludes
  `github.com/psyb0t/*` from the cooldown (own packages update immediately) —
  change that prefix to your own module namespace.
- **`.servicepackupdateignore` now ignores `.github/dependabot.yml`** by
  default, so `make servicepack-update` won't overwrite your customized
  dependency policy. Delete that line if you'd rather the framework keep it in
  sync.

## v1.2.9 — 2026-07-27

Deflake the service-manager integration tests.

- **Fixed flaky integration tests.** Several `service-manager` integration tests
  cancelled the run after a fixed `time.Sleep` (100–200ms) and then asserted that
  the async startup sequence (retry, dependency-gated start, ordering) had
  finished within that window. On slow or loaded CI runners under `-race` the
  window was occasionally too short, so `TestIntegration_RetryWithDependencies`
  and its siblings flaked. They now wait for the expected end-state via a
  `waitThenCancel` helper that polls a condition (with a safety timeout) before
  cancelling — deterministic, no wall-clock assumption. Test-only; no framework
  code changed.

## v1.2.8 — 2026-07-26

README badges.

- Added pkg.go.dev reference + GitHub Actions CI status badges. No framework
  code changed.

## v1.2.7 — 2026-07-25

ClawHub agent skill + publish wiring.

- Added the ClawHub agent skill under `.agents/skills/` and a tag-gated
  `publish-to-clawhub` job in `pipeline.yml` that publishes it on release tags.
  No framework code changed.

## v1.2.6 — 2026-07-21

Make the self-updating updater future-proof: the newest update logic always
drives the update.

- `make servicepack-update` is a self-updating updater — the script that
  performs the update is itself one of the files being updated, so any policy
  baked into it (rsync excludes, dependency merge) could never protect the very
  update that installs the fix. `scripts/make/servicepack/servicepack_update.sh`
  is now a thin, stable bootstrap: it only verifies preconditions, fetches the
  latest framework, and hands off to `scripts/make/servicepack/do_update.sh`
  **from the freshly downloaded copy**.
- New `scripts/make/servicepack/do_update.sh` carries all the update policy
  (rsync exclude list, `go.mod` upgrade-only dependency merge, branch/commit
  flow) and always runs from the fresh download. Future policy changes now take
  effect on the first update that ships them — no manual bootstrap needed.

## v1.2.5 — 2026-07-21

Make `make servicepack-update` safe: never downgrade or drop the downstream
project's own dependencies.

- `scripts/make/servicepack/servicepack_update.sh` now excludes `go.mod`,
  `go.sum`, and `CHANGELOG.md` from the rsync sync. Previously rsync copied
  servicepack's own `go.mod` over the downstream project's, dropping every
  `require` line for the project's own deps; the subsequent `go mod tidy`
  then re-resolved those deps DOWN to the lowest version MVS allowed — a
  silent downgrade (e.g. a direct dep pinned at v3.44.0 fell to v3.8.1 via a
  leftover transitive floor). `CHANGELOG.md` documents the downstream
  project's releases, not servicepack's, so it is no longer overwritten.
- `scripts/make/servicepack/_post_update.sh` now merges the framework's
  direct `require` entries and `tool` directives into the downstream's
  existing `go.mod` UPGRADE-ONLY before running `make dep`: it adds what's
  missing, bumps what the framework raised, and never touches a dep the
  project already pins at an equal-or-higher version. Framework dependency
  bumps still land while the project's own deps stay intact.
- `.golangci.yml` is still framework-owned and overwritten on update; a
  project that has customized it opts out via its own
  `.servicepackupdateignore`, as before.

## v1.2.4 — 2026-07-21

Fix a flaky integration test in the service manager.

- `TestIntegration_FullStack` asserted that same-group services (`db`, `cache`)
  record their start before the next dependency group (`migrator`, `api`),
  but same-group services are launched as concurrent goroutines with no
  ordering guarantee between them. The test now waits for both group-0
  services to actually invoke their run callback (via `sync.WaitGroup`)
  before the next group's services record their start, removing the
  scheduler race. No production code changed.

## v1.2.3 — 2026-04-29

Fix a context leak on the app and service-manager run paths.

- `App.Run` and `ServiceManager.Run` now `defer cancel()` on the
  `context.WithCancel` they create, so the cancel func is always called
  even on early-return paths.
- Added a CI workflow restricting certain automation to repo collaborators.

## v1.2.2 — 2026-04-01

Lint fixes only, no functional changes. Retagged the same commit as v1.2.1.

## v1.2.1 — 2026-04-01

Fix `lll` tab-width and line-length lint issues across `app_test.go`,
`service_manager_test.go`, and the `hello-world` example service.

- Adjusted `.golangci.yml` line-length handling.

## v1.2.0 — 2026-03-31

Add lifecycle hooks to `App`.

- `App` gains `OnPreRun` and `OnPostStop` hooks, run immediately before
  `Run` starts and immediately after it returns, respectively.

## v1.1.3 — 2026-03-31

Same content as v1.2.0 (lifecycle hooks) plus build/CI housekeeping.

- Added `internal/app/app_test.go` coverage for the new hooks.
- Dockerfile and CI pipeline touch-ups; `go.mod` bump.
- README updates.

## v1.1.2 — 2026-03-22

Derive service import aliases from directory path instead of package name.

- Fixes an import alias collision when nested service directories share a
  package name.
- Added `example-nested/http` and `example-nested/grpc` — two example
  services with a shared package name (`server`) in different directories,
  demonstrating the fix.

## v1.1.1 — 2026-03-20

Read the module path from `go.mod` in service registration instead of
hardcoding `servicepack`.

- Fixes broken `service-manager` imports in projects generated via
  `make own` (renamed module path).

## v1.1.0 — 2026-03-20

Lazy service initialization via factory-based registration.

- `services.Init()` now registers factories instead of eagerly calling
  `New()` on every service.
- `./app run` instantiates all enabled services (filtered by
  `SERVICES_ENABLED`).
- `./app <service> <subcommand>` instantiates only that one service.
- Standalone CLI commands (`cmd/commands.go`) no longer touch any service.
- Docs updated to match.

## v1.0.7 — 2026-03-20

Remove app-level config, simplify runner config.

- Removed the now-dead `internal/app/config.go` and its `gonfiguration`
  usage.
- Renamed the `APPRUNNER_` env prefix to `RUNNER_`.
- Runner config now uses a struct `default` tag instead of a separate
  `SetDefaults` method / const block.

## v1.0.6 — 2026-03-19

Prevent `go tool modernize -fix` from mutating generated files.

- `lint_fix.sh` now runs `git checkout` on generated files after the
  `modernize -fix` pass, so codegen output isn't silently rewritten by the
  linter.

## v1.0.5 — 2026-03-19

Run Makefile scripts via `bash` explicitly.

- The `find_script` macro now prepends `bash`, so script file permissions
  no longer matter for `make` targets to work.

## v1.0.4 — 2026-03-19

Add `modernize` as a vendored Go tool; exclude generated files from its
output.

- Added `golang.org/x/tools/gopls/internal/analysis/modernize` as a
  `go tool` dependency (vendored) instead of `go run @latest`.
- Lint scripts invoke it via `go tool modernize`.
- `.gen.go` files are filtered out of modernize's suggestions.

## v1.0.3 — 2026-03-14

Add a `cmd/commands.go` extension point for custom CLI commands, plus
service-manager command wiring.

- `cmd/commands.go` is a user-owned file (never overwritten by framework
  updates) for defining project-specific `cobra.Command`s.
- `cmd/main.go` registers both the service manager's generated commands and
  the user's custom commands on the root CLI.
- `scripts/make/servicepack/own.sh` and `.servicepackupdateignore` updated
  to keep `commands.go` out of framework-update overwrites.

## v1.0.2 — 2026-03-14

Add `ReadyNotifier` — optional service readiness signalling.

- A service can implement `Ready() <-chan struct{}` to signal the service
  manager it has finished starting up before the manager launches the next
  dependency group.
- The service manager waits on `Ready()` (via `waitGroupReady`) before
  proceeding.

## v1.0.1 — 2026-03-14

Fix the release pipeline workflow.

## v1.0.0 — 2026-03-14

Initial public release of servicepack: a Go service-manager framework with
dependency-ordered startup, retries, allowed-failure services, and a
generated CLI.
