# DSH ACP-completion sideband

Status: **protocol contract + plugin P0/P1/P2 batches incl. plan mode +
auxiliary queries (recap/btw) + session cut (fork/rewind/fork-session) +
Crush client**. This branch delivers the
DSH-side plugin with P0 (commands, user questions, permission presets +
approval metadata, jobs read/control foundation), P1 (subagents, compaction,
session metadata/title/rename/list/transcript, basic snapshot resync), plan
mode (native `ctx.planMode` get/set/projection/notifications), P2 (goals
state/control/notifications and queue/steer list/submit/update/clear/
notifications), auxiliary queries (`recap.generate`, `btw.ask`/`btw.cancel`
over tool-less `ctx.llm.stream` side calls), session cut
(`sessions.cut` fork/rewind/fork-session), the protocol contract, the Crush
(Go) sideband client (`internal/sideband`) and its ACP workspace integration. ACP remains authoritative for sessions, tools, permissions,
config and committed assistant content.

Installed DSH basis: **0.2.2-rc.5** (`@deepseek-ai/dsh`), profile `acp`
bundles `@deepseek-ai/dsh-base` + `@deepseek-ai/dsh-acp-app`. Facts below were
read from the installed package sources under
`/nix/store/za6gf39bfiiirmflav2sd8qiz7q1x5jm-dsh-0.2.2-rc.5/lib/node_modules/@deepseek-ai/dsh/node_modules/@deepseek-ai/`.

What is verified vs pending:

| Area | State |
|---|---|
| Handshake/auth, `ping`, `features`, `subscribe`, `unsubscribe` | Implemented; smoke-tested with a mock ctx on Node 22. |
| Live streaming (`assistant/stream`) and durable events (`session/event`) forwarding | Implemented; mapped shapes smoke-tested with synthetic payloads matching DSH 0.2.2-rc.5 types. |
| Unix socket + TCP fallback, discovery file, token, `ctx.effect` cleanup, stdout silence | Implemented; smoke-tested. |
| Commands (`commands.list`, `commands.execute`, `commands/changed`) | Implemented ready; smoke-tested with a mock `ctx.commands`. |
| User questions / plan review (`userQuestions/request`, `answer`, `cancel`, `resolved`, `cancelled`) | Implemented ready as a waterfall answerer; smoke-tested with a mock ctx. The bundle patch also mounts `acp-completion-tool-ask-user` (`@deepseek-ai/dsh-tool-ask-user`) gated on `acpAppStartup`, so the ACP tool catalog includes `ask_user_question`; verified in isolated real DSH without a model prompt. |
| Permission presets + approval metadata (`permissions.catalog`/`current`/`set`, catalog/session notifications, `approval/request` observer) | Implemented ready; approvals are observed only and never answered by the sideband. |
| Jobs read/control foundation (`jobs.list`, `jobs.get`, `jobs.output`, `jobs.kill`, `jobs/event`) | Implemented ready when `ctx.jobs` is mounted; typed `FEATURE_UNAVAILABLE` when absent. |
| Subagents (`subagents/update`, `subagents.list`, `subagents.transcript`, `subagents.prompt`, `subagents.interrupt`) | Implemented ready; smoke-tested with mock `ctx.subagents`/`sessionQuery`/child Sessions. Start/end events, catalog/descriptor events, agent status/created/disposed/error and child projections are folded. Slash RPC aliases accepted. |
| Compaction (`compaction/update`, `compaction/summaryChunk`, `compaction.summary`) | Implemented ready; durable compaction events are always folded from `session/event` (silent when no compaction exists). Live `compaction/summaryChunk` requires `llm/stream` purpose `compaction` with an active transaction. `compaction.summary` is cold-safe through `sessions`/`sessionQuery`; `ctx.compaction` itself is optional for observation. |
| Sessions metadata/title/rename/list/transcript (`sessions.list`, `sessions.metadata`, `sessions.rename`, `sessions.transcript`, `sessions.updated`, plus `session/*` aliases) | Implemented ready for metadata/title/rename/list/transcript replay; `session/fork`, `session/cancel` and ACP-level rewind remain **planned** (sideband session cutting is delivered separately by `sessions.cut`, §7.12). |
| Session cut (`sessions.cut`: `fork`, `rewind`, `fork-session`) | Implemented **ready** over live source raw logs + `ctx.agents.create` children: inclusive fork boundary through the selected `user/message`, drop-the-turn rewind returning the dropped turn's user prompt, whole-log `fork-session`, child-owned v4 open-turn closers, route/preset/title preservation, optional workspace attach, `flush` then `dispose` lifecycle, and suppressed `kind: "disposed"` notifications for internally-created children. Source sessions stay untouched; busy/active-compaction sources reject with `SESSION_BUSY`. Crush frontend integrated: `SessionCutHost`/`SessionForkHost` call `sessions.cut` when negotiated+available, register child stubs without parent transcript copy, load children through ACP `session/resume` + sideband replay, preserve DSH user-message IDs for anchors, version cached transcripts, and guard freshly cut children from stray disposed notifications (§7.12). Mock-tested in `test/session-cut.mjs`; real-DSH e2e verifies only the manifest entry (no cut/model prompt). |
| Resync (`resync`, `session/resync`) | Implemented **basic snapshot** resync (current session metadata, subagent state, compaction snapshots, cursors). Full journal resume and active assistant-stream baseline are **not** included; result `limits` states this. |
| Loading via the Cordis loader / `inject: [acpAppStartup]` / real DSH events | Isolated real-DSH e2e (`docs/DSH_ACP_SIDEBAND_E2E.md`) verifies loader/inject activation for both bundle rows, `--dump-config` showing `acp-completion-tool-ask-user`, `--help` gating (no sideband, no `ask_user_question`), `ask_user_question` in the live agent tool catalog, live session/event, permission, and title notifications, session metadata/list/transcript/rename, empty subagents/compaction/resync snapshots, read-only `goals.get`/`queue.list` plus typed missing queue item error, and clean shutdown on DSH 0.2.2-rc.5. Model-driven paths (assistant stream, subagent lifecycle, compaction transitions, interactive questions/approvals, jobs, queue submit/update, goal mutations) remain unexercised. |
| Goals (`goals.get`, `goals.control`, `goals/update`, `goals/activation`) | Implemented **ready** wrapping `ctx.goals`; durable `goal/change` events and optional `goal` projection are folded too. Smoke-tested with a mock `ctx.goals` (all actions, CAS refs, error mapping, events, projection fallback, `/goal` command flow, absent service, cleanup). Mutations were not run against real DSH to avoid triggering model turns. |
| Queue/steer (`queue.list`, `queue.submit`, `queue.update`, `queue.clear`; `queue.cancel` alias) | Implemented **ready** over the live Agent inbox (`agent.followup`/`steer`/`inbox.*`), with text/image attachment admission, request-id idempotency, `$/cancel_request` abort, source/internal item metadata, user-only clear that preserves internal notices, internal-item mutation refusal, and `queue/updated` from session/inbox events. Smoke-tested with a mock agent (queue+steer, edit/remove/steer, clear/cancel, internal notices, images, time zones, errors, cancellation, events, absent services, cleanup). Live-only; no cold-Session resume, empty continuation prompts, or file-receipt parts. |
| Plan mode (`plan.get`, `plan.set`, `plan/update`) | Implemented **ready** wrapping `ctx.planMode` (`get`/`set`) with the `plan` projection fallback, durable `plan/mode` folding, projection change-feed notifications, a `plan` resync snapshot channel, and coalescing of pending plan-mode narration notices in the live inbox. Smoke-tested with a mock `planMode`/projection (get/set committed+queued+pending/noop, errors, events, projection changes, resync, absent service, cleanup, notice coalescing). Live-Agent only; pending selections are process-local. |
| Auxiliary queries: recap and btw (`recap.generate`, `btw.ask`, `btw.cancel`) | Implemented **ready** over tool-less `ctx.llm.stream` side calls with live Agent/Session context. `recap.generate` gathers the last 6 exchanges (6000-char newest-first budget), wraps the DSH TUI recap prompt, and parses JSON with raw-text fallback. `btw.ask` replays derived history with unresolved tool calls split out, wraps the side-question prompt plus bounded side-thread Q/A history, optionally runs inside a seeded side branch via `agents.withInitiator`, and accumulates answer text. Both avoid tools, session/history writes, and main-turn interruption; `$/cancel_request` and `btw.cancel` abort. Mock-tested with a fake `ctx.llm.stream` (`test/aux.mjs`: prompt/activity/budget, parse/fallback, split/pending, history budgets, errors, cancellation, absent services, stdout silence). No model call is exercised against real DSH. |

| Goals, queue/steer, plan, recap/btw, session cut | Plan mode, goals, queue/steer, auxiliary queries (recap/btw), and session cut (`sessions.cut` fork/rewind/fork-session, §7.12) are **implemented ready** (§7.10, §7.7, §7.9, §7.11, §7.12). ACP `session/fork`, `session/cancel`, and ACP-level rewind remain **planned**. |

---

## 1. Problem and constraints

The `acp` profile runs the automation-only ACP v1 server
`@deepseek-ai/dsh-acp`. In DSH 0.2.2-rc.5:

- `dsh-acp` owns a private `AgentSideConnection` over stdio and exposes only
  the standard ACP v1 matrix (`initialize`, `session/new`, `session/prompt`,
  `session/update`, `session/request_permission`, etc.). It intentionally
  omits DSH-specific presentation and interactive features: commands, plans
  and user questions, permission presets, subagents, compaction, goals,
  session titles/forks/transcripts, queue editing, jobs, and live token-level
  streaming.
- A sibling Cordis plugin cannot inject methods or notifications into that
  private ACP connection. ACP frames are newline-delimited JSON-RPC on stdout,
  and `dsh-acp-app` documents that **stdout belongs to ACP**. Any non-protocol
  stdout byte corrupts the ACP stream.
- The `acp-app` bundle inserts the `acp-app-startup` row (plugin
  `@deepseek-ai/dsh-acp-app`), which on an accepted ACP invocation publishes
  the service `acpAppStartup` (`{ accepted: true }`) and binds stdin EOF to a
  bounded shutdown. The `acp` row has `inject: [acpAppStartup]`, so it starts
  only after that service exists. `dsh --profile acp --help` exits without
  publishing it.
- The ACP profile runs with HMR disabled and startup-only patches. A new row
  inserted by a bundle patch can activate with
  `inject: [acpAppStartup]`, without replacing or disabling the `acp` row.

**Why a sideband:** a second, local, non-stdout transport lets a sibling Host
plugin expose DSH's full live and durable surfaces to Crush while leaving ACP
and stdout untouched. ACP remains the baseline session/prompt protocol; the
sideband is an additive, separately negotiated channel. The plugin never
writes stdout or stderr for logging, never touches the ACP connection, and is
gated on `acpAppStartup` so it exists only in an accepted ACP process.

**Constraints carried into the design:**

1. Loopback only; no remote network listener.
2. No stdout writes from the plugin, including diagnostics.
3. Missing optional DSH services must not fail plugin startup. The plugin
   module declares `inject = []` and reads every DSH service through
   `ctx.get(name)`. The bundle row's `inject: [acpAppStartup]` is only the
   loader-level start gate, not a plugin-module service dependency.
4. All resources (server, sockets, subscriptions, discovery file) are owned by
   one `ctx.effect` and released on plugin unload/process shutdown.
5. The plugin remains dependency-free: Node built-ins only, no
   `@deepseek-ai/*` imports, even for queue/steer or goals. Queue submission
   constructs and freezes a plain DSH `UserMessage` shape
   (`id`/`role`/`content`/`source`) and passes it to `agent.followup`/
   `agent.steer`; goals/deques use the mounted Host services via `ctx.get`.
   If a future action needs a DSH value helper not reproducible from public
   shapes, prefer a Host service or declare an explicit peer dependency and
   retest.

---

## 2. Architecture

```
dsh --profile acp process
┌───────────────────────────────────────────────────────────────┐
│ acp-app-startup (row acp-app-startup)                         │
│   publishes acpAppStartup { accepted: true }                  │
│                         │                                     │
│ acp (row acp, private stdio ACP connection)                   │
│                         │ stdout = ACP NDJSON only            │
│ acp-completion-tool-ask-user (row ask-user; ask_user_question) │
│   inject: [acpAppStartup] (plus plugin tools/userQuestions)   │
│   registers ask_user_question over ctx.userQuestions          │
│ acp-completion-sideband (row acp-completion-sideband)        │
│   inject: [acpAppStartup]  (loader row gate)                  │
│   apply(ctx, config) -> ctx.effect:                           │
│     • loopback UDS / 127.0.0.1 TCP server                     │
│     • discovery file (0600) + bearer token                    │
│     • ctx.on('agent/assistant-stream') -> assistant/stream    │
│     • ctx.on('session/event')        -> session/event        │
│     • ctx.on('commands/change')      -> commands/changed     │
│     • ctx.on('user-questions/request') waterfall answerer    │
│     • ctx.on('permission-presets/catalog-changed')           │
│     • ctx.on('approval/request') observer -> next()          │
│     • ctx.on('subagent/start'|'subagent/end')                │
│     • ctx.on('agent/created'|'disposed'|'status'|'error')    │
│     • ctx.on('session/created'|'disposed'|'flush')           │
│     • ctx.on('llm/stream') compaction summary chunk observer │
│     • ctx.on('goal/changed'|'goal/activation-changed')        │
│     • sessionProjections.onEventChanged -> plan/update        │
│     • durable session/event plan/mode, goal/change, inbox     │
│     • ctx.on('agent/inbox/inserted'|'claimed'|'discarded')    │
│     • ctx.jobs.events.subscribe(...) -> jobs/event           │
│     • ctx.get(...) optional services for ready/planned features │
└───────────────────────────────────────────────────────────────┘
          ▲ loopback UDS / 127.0.0.1 TCP, NDJSON JSON-RPC
          │
Crush (Go) sideband client (later slice)
```

The plugin bundle is `integrations/dsh-acp-completion/`:
`package.json` declares `"dsh": { "bundle": { "patch": "./cordis.patch.yml" } }`;
the patch inserts two rows, both with `inject: [acpAppStartup]`, and no `acp`
row override or disabling:

- `acp-completion-sideband` (`@local/dsh-acp-completion`);
- `acp-completion-tool-ask-user` (`@deepseek-ai/dsh-tool-ask-user`), which
  ships as a dependency of `@deepseek-ai/dsh` and therefore resolves from the
  DSH installation without a bundle dependency. Its plugin injects `tools`
  and `userQuestions` from `dsh-base`, so the ACP agent catalog gains
  `ask_user_question` only for an accepted ACP invocation.

The sideband plugin exports `name`, `inject = []`, and `apply(ctx, config)`.

---

## 3. Transport and security

### 3.1 Transport

- **POSIX default:** Unix domain socket at a per-process path, default
  `$XDG_RUNTIME_DIR/dsh-acp-completion-<uid>-<pid>.sock` (falls back to
  `os.tmpdir()` when `XDG_RUNTIME_DIR` is unset). Mode `0600` after bind.
- **Fallback:** TCP on `127.0.0.1` only, ephemeral port by default
  (`tcpPort: 0`). Used on Windows, when explicitly configured, or when an
  automatically chosen Unix socket path cannot be bound. An explicitly
  configured socket path never silently falls back.
- **Framing:** newline-delimited JSON (NDJSON), UTF-8, one JSON-RPC message per
  line terminated by `\n` (`\r\n` accepted). Blank lines are ignored.
  Inbound line limit: `maxMessageBytes` (default 16 MiB); oversized input is
  rejected and the connection closed. Outbound durable events are forwarded
  verbatim and can exceed that inbound limit, so clients should allow larger
  read buffers.
- **Ordering:** messages on one connection are processed in arrival order.
  Server notifications are written in event order to each matching connection.
  Live stream frames and durable session events are separate streams; a
  durable event may be followed by an end frame for the same attempt, and the
  end frame may arrive after the durable event (see §6.1).

### 3.2 Discovery and configuration

Explicit plugin row `config` wins over environment variables, which win over
defaults. All fields are optional; no row config is required.

| Config field | Env var | Default |
|---|---|---|
| `transport`: `"unix"` \| `"tcp"` | `DSH_SIDEBAND_TRANSPORT` | `unix` on POSIX, `tcp` on Windows |
| `socketPath` | `DSH_SIDEBAND_SOCKET` | `$XDG_RUNTIME_DIR/dsh-acp-completion-<uid>-<pid>.sock` (else temp dir) |
| `tcpPort` (0–65535, 0 = ephemeral) | `DSH_SIDEBAND_TCP_PORT` | `0` |
| `token` | `DSH_SIDEBAND_TOKEN` | random 256-bit base64url |
| `discoveryFile` (or `false`) | `DSH_SIDEBAND_DISCOVERY` (`off`/`false` disables) | `$XDG_RUNTIME_DIR/dsh-acp-completion-<uid>.json` (else temp dir) |
| `discovery`: boolean | — | `true` |
| `maxMessageBytes` | `DSH_SIDEBAND_MAX_MESSAGE_BYTES` | `16777216` (16 MiB) |
| `questionTimeoutMs` | `DSH_SIDEBAND_QUESTION_TIMEOUT_MS` | `0` (no sideband timer; DSH's own `signal`/timed wait still applies) |

`questionTimeoutMs` is the sideband's own fallback wait for a pending
`userQuestions/request`; `0` disables it. DSH's `signal` (including timed
`ask_user_question` waits) is always honored independently.

TCP host is always `127.0.0.1`; there is no option to bind another interface.

Discovery file schema (written atomically via temp file + rename, mode `0600`,
removed on cleanup only when it still carries this process's `pid` and
`token`):

```json
{
  "schemaVersion": 1,
  "protocolVersion": 1,
  "server": { "name": "@local/dsh-acp-completion", "version": "0.1.0" },
  "pid": 12345,
  "startedAt": 1760000000000,
  "transport": "unix",
  "socketPath": "/run/user/1000/dsh-acp-completion-1000-12345.sock",
  "token": "<bearer token>"
}
```

TCP discovery replaces `transport`/`socketPath` with:

```json
{
  "transport": "tcp",
  "host": "127.0.0.1",
  "port": 45678
}
```

Security notes:

- The socket is `0600`; the discovery file is `0600` and credential-bearing.
  Same-UID local processes can read it; this is a same-user trust boundary,
  not a multi-tenant boundary. The token protects against cross-user sockets
  or misconfigured permissions and against accidental connections.
- Token comparison is constant-time (SHA-256 digests compared with
  `timingSafeEqual`). Tokens are never logged. Clients should prefer passing
  the token from the discovery file or env, and should delete the discovery
  file if they create it themselves.
- A successful discovery path lets a client verify `pid` and `protocolVersion`;
  on restart the token and socket path may change, so clients must re-read
  discovery on reconnect.
- No stdout/stderr logging is performed by the plugin. Diagnostics are
  intentionally invisible; a failing listener closes itself without emitting
  bytes to the ACP stream.

### 3.3 Handshake, bearer auth, and feature negotiation

Protocol version is the integer **`1`**. Every connection starts
unauthenticated. The first request must be `initialize`; any other request
before it returns error `-32001` and closes the connection.

Client request:

```json
{
  "jsonrpc": "2.0",
  "id": 1,
  "method": "initialize",
  "params": {
    "protocolVersion": 1,
    "auth": { "scheme": "bearer", "token": "<bearer token>" },
    "client": { "name": "crush", "version": "0.x.y" },
    "requestedFeatures": ["streaming", "session-events", "commands"]
  }
}
```

- `auth.scheme` must be `"bearer"`; `auth.token` must match the active token.
  Failure returns `-32001` with `data: { "code": "UNAUTHENTICATED" }` and
  closes the connection.
- `protocolVersion` must equal `1`. Mismatch returns `-32002` with
  `data: { "supported": [1] }` and closes the connection.
- `client` is advisory metadata.
- `requestedFeatures` is optional; when present it must be an array of
  strings. Unknown names are ignored. Omitted means "all ready features".
  Negotiation always ends with the intersection with the server's `ready`
  features; a client cannot enable a `planned` feature by requesting it.

Server result:

```json
{
  "protocolVersion": 1,
  "server": { "name": "@local/dsh-acp-completion", "version": "0.1.0" },
  "authenticated": true,
  "negotiatedFeatures": [
    "streaming", "session-events", "commands", "user-questions",
    "permissions", "jobs"
  ],
  "features": {
    "streaming": {
      "version": 1,
      "state": "ready",
      "methods": ["assistant/stream"]
    },
    "session-events": {
      "version": 1,
      "state": "ready",
      "methods": ["session/event"]
    },
    "commands": {
      "version": 1,
      "state": "ready",
      "methods": ["commands.list", "commands.execute", "commands/changed"],
      "services": ["commands"],
      "servicesAvailable": true
    },
    "jobs": {
      "version": 1,
      "state": "ready",
      "methods": ["jobs.list", "jobs.get", "jobs.output", "jobs.kill", "jobs/event"],
      "services": ["jobs"],
      "servicesAvailable": true
    }
  },
  "limits": { "maxMessageBytes": 16777216 }
}
```

Each manifest entry has `version`, `state` (`"ready"` or `"planned"`),
`methods`, and for features with optional DSH dependencies `services` plus a
live `servicesAvailable` boolean computed with `ctx.get(...)` (never used to
fail startup; it tells a client whether the deployment currently mounts the
needed optional services, checking callable `llm.stream`/`agents.get` for
auxiliary-query features and `sessions.get`+`sessions.flush`,
`agents.get`+`agents.create`, plus a persistence method for `session-cut`).
Ready features remain callable even when `servicesAvailable` is false; their
handlers return `-32003` (`FEATURE_UNAVAILABLE`) with the missing service
names. Re-sending `initialize` returns `-32600`.

### 3.4 JSON-RPC framing and error model

Requests use `{ "jsonrpc": "2.0", "id": <string|number>, "method": ..., "params": ... }`.
Responses use `{ "jsonrpc": "2.0", "id": ..., "result": ... }` or
`{ "jsonrpc": "2.0", "id": ..., "error": { "code": ..., "message": ..., "data"?: ... } }`.
Notifications omit `id` (server-to-client notifications are the primary event
delivery; client notifications such as `$/cancel_request` are accepted as
no-ops unless implemented by a later feature). Error `data` may carry a
stable DSH-domain `code` and details object for programmatic handling.

| Code | Name | Meaning |
|---|---|---|
| `-32700` | Parse error | Invalid JSON line; id is `null`. |
| `-32600` | Invalid Request | Not a JSON-RPC 2.0 request, duplicate `initialize`, oversized line. |
| `-32601` | Method not found | Unknown method, or a method belonging to a feature not implemented in this build. |
| `-32602` | Invalid params | Schema/argument validation failure (including answer batches, time zones, unknown channels). |
| `-32603` | Internal error | Contained handler failure. |
| `-32001` | Unauthenticated | Missing/invalid bearer token or request before `initialize`; connection closes. |
| `-32002` | Unsupported protocol | `protocolVersion` mismatch; connection closes. |
| `-32003` | Feature unavailable | Feature negotiated by protocol but required service is not composed. |
| `-32004` | Stale revision | Compare-and-set mismatch (goals `GoalRef` revision). |
| `-32005` | Not found | Unknown session/agent/job/question request/queue item. |
| `-32006` | Cancelled | Request cancelled via `$/cancel_request` or aborted signal. |
| `-32007` | Conflict / busy | Busy state, invalid transition, steer unavailable, existing goal. |

Stable `error.data.code` values used by the implemented P0/P1/P2 handlers
include `FEATURE_UNAVAILABLE`, `SESSION_NOT_LIVE`, `SESSION_NOT_FOUND`,
`SESSION_TITLE_INVALID`, `SUBAGENT_NOT_FOUND`, `INVALID_PARAMS`,
`UNKNOWN_PRESET`, `BAD_ANSWER`, `REQUEST_NOT_PENDING`, `INVALID_OFFSET`,
`COMMAND_FAILED`, `CANCELLED`, `subagent/not-resumable`,
`subagent/delivery-unavailable`, `subagent/unauthorized`,
`subagent/attachment-invalid`, `subagent/invalid-time-zone`, DSH job codes
(`JOB_NOT_FOUND`, `JOB_FOREIGN_SESSION`, `JOB_LIMIT_REACHED`, …), goal codes
(`GOAL_AGENT_NOT_LIVE`, `GOAL_NOT_FOUND`, `GOAL_ALREADY_EXISTS`,
`GOAL_STALE_REVISION`, `GOAL_INVALID_OBJECTIVE`, `GOAL_INVALID_MAX_ROUNDS`,
`GOAL_INVALID_BLOCK_REASON`, `GOAL_INVALID_EDIT`,
`GOAL_INVALID_TRANSITION`), queue codes (`QUEUE_ITEM_NOT_FOUND`,
`QUEUE_ITEM_INTERNAL`, `STEER_UNAVAILABLE`, `QUEUE_EDIT_NON_TEXT`,
`CONTINUATION_UNSUPPORTED`, `UNSUPPORTED_CONTENT_PART`, `SUBAGENT_OWNED`,
`SESSION_INVALID_TIME_ZONE`, `ATTACHMENT_INVALID`,
`INVALID_IMAGE_BASE64`, `MODEL_DOES_NOT_SUPPORT_IMAGES`), and auxiliary
query codes (`RECAP_NO_ACTIVITY`, `EMPTY_RESPONSE`, `MODEL_ROUTE_UNAVAILABLE`,
`AUX_LLM_FAILED`, preserving an LLM failure code such as `RATE_LIMIT`/`AUTH`
when present), and session-cut codes (`SESSION_BUSY`, `MESSAGE_NOT_FOUND`,
`SESSION_NOT_LIVE`, `SESSION_NOT_FOUND`, `REWIND_FIRST_TURN`, `OPEN_TURN`,
`SESSION_CUT_FAILED`).
Error `message` values are safe DSH messages; stack traces and tokens are never
included.

`$/cancel_request` notification:

```json
{ "jsonrpc": "2.0", "method": "$/cancel_request", "params": { "id": 17 } }
```

cancels the in-flight client request whose `id` is `17` for AbortSignal-backed
operations. Currently `commands.execute`, `subagents.prompt`, `queue.submit`,
`recap.generate`, and `btw.ask` are abortable: the DSH `signal` aborts (or, for
queue image admission, the pending admission is abandoned) and the request
settles with `-32006` (`data.code = "CANCELLED"`). The connection also aborts
its in-flight abortable requests when it closes. Active `btw.ask` calls can
also be aborted by session/requestId through `btw.cancel` (§7.11).

### 3.5 Core RPC methods (implemented)

Other than `initialize`, all require an authenticated connection.

```json
// ping request/result
{"jsonrpc":"2.0","id":2,"method":"ping","params":{"echo":"optional"}}
{"jsonrpc":"2.0","id":2,"result":{"pong":true,"protocolVersion":1,"serverTime":1760000000000,"echo":"optional"}}

// features request/result (live manifest)
{"jsonrpc":"2.0","id":3,"method":"features"}
{"jsonrpc":"2.0","id":3,"result":{"protocolVersion":1,"features":{ "...": "same manifest shape as initialize" }}}

// subscribe request/result
{"jsonrpc":"2.0","id":4,"method":"subscribe","params":{"sessions":["session-a"],"channels":["stream","session"]}}
{"jsonrpc":"2.0","id":4,"result":{
  "subscriptionId":"sub-1",
  "sessions":["session-a"],
  "channels":["stream","session"],
  "cursors":{"session-a":7}
}}

// unsubscribe request/result
{"jsonrpc":"2.0","id":5,"method":"unsubscribe"}
{"jsonrpc":"2.0","id":5,"result":{"subscriptionId":null}}
```

- `sessions`: omitted or containing `"*"` means wildcard; otherwise an array
  of non-empty session ids. One subscription per connection; a new `subscribe`
  replaces the previous one.
- `channels`: implemented values are `"stream"` (live assistant frames),
  `"session"` (durable `session/event`), `"commands"` (`commands/changed`),
  `"user-questions"` (`userQuestions/request`, `resolved`, `cancelled`),
  `"permissions"` (`permissions/catalog-changed`, `permissions/changed`,
  `approval/request`), `"jobs"` (`jobs/event`), `"subagents"`
  (`subagents/update`), `"compaction"` (`compaction/update`,
  `compaction/summaryChunk`), `"session-meta"` (`sessions/updated`),
  `"goals"` (`goals/update`, `goals/activation`), `"queue"`
  (`queue/updated`), and `"plan"` (`plan/update`). Default is
  `["stream", "session"]`; clients must
  subscribe to the other channels to receive their notifications or to answer
  user questions. Unknown channel names are rejected with `-32602` and
  `data.supported`.
- `cursors`: best-effort live `session.seq` watermark for subscribed live
  sessions read through optional `ctx.get('sessions')`; it is advisory, not a
  history snapshot. Use `resync` / `session/resync` for snapshot catch-up
  (§5.4).
- No notifications are sent before `subscribe`. `unsubscribe` stops delivery.
- A notification with no `sessionId` (for example `commands/changed` or
  `permissions/catalog-changed`) is a global feature event delivered to every
  subscriber of its channel; session-scoped notifications match the
  subscription's `sessions` filter as before.

### 3.6 Client request deadlines and long commands

The plugin imposes no sideband request timeout of its own for
`commands.execute`: the handler awaits `ctx.commands.execute` (and DSH
`/compact` awaits its compaction summary) until the command completes, the
client disconnects, or `$/cancel_request` aborts the signal. Clients must
therefore keep the request pending for as long as a legitimate command can
run and bound it with their own generous deadline.

The Crush Go client (`internal/sideband`) treats `Options.RequestTimeout`
(default 10s) as a default only when the caller's context has no deadline:

- A caller-supplied context deadline is honored as-is, even when it is longer
  than `RequestTimeout`.
- A caller context without a deadline (for example `context.Background()`)
  is bounded by `RequestTimeout`.
- Context cancellation and connection close still fail the pending request
  immediately (`context.Canceled`, `ErrClosed`, or `ErrDisconnected`), and a
  deadline that expires returns `ErrRequestTimeout` wrapping the operation.

Crush's TUI uses a bounded 10-minute context for `commands.execute` so
`/compact` and other long agent slash commands can finish while a stuck call
still surfaces a clear timeout error. Workspace `ExecuteCommand` is
context-driven. Other TUI sideband calls pass explicit bounded deadlines
(`permissions.set` and `plan.set` 15s; jobs/subagent/queue/goal actions 10s),
and background workspace refreshes without a caller deadline use the 10s
default. Session list/metadata/transcript refreshes keep their existing
explicit 2s–15s bounds, which are now honored instead of being shortened to
10s.

---

## 4. Event channels and subscription semantics

Notifications are named by domain and carry a `sessionId` (and more fields
where relevant). A connection receives a notification only if it is
initialized, subscribed to the notification's channel, and its session filter
matches (`"*"` or the exact `sessionId`). Server-to-client interactive requests
(`userQuestions/request`) and notifications require their feature channel
(`"user-questions"` or `"permissions"`); `userQuestions/request` is sent as a
JSON-RPC request with an `id` and awaits a JSON-RPC response or
`userQuestions/answer`.

Durable state is authoritative: the Session log (`session/event`) is the
source of truth. Live streaming frames (`assistant/stream`) are transient and
never replayed; they exist to render tokens before the durable
`assistant/message` or `assistant/attempt` commits. Clients must reconcile
live drafts with durable events and re-derive their view after reconnect.

Unknown notification methods and unknown durable event types must be ignored
by clients, not treated as errors. Unknown fields must be preserved or ignored
for forward compatibility. Breaking changes bump `protocolVersion`; additive
features keep version `1` and appear in the manifest.

---

## 5. Live streaming contract (`streaming`, ready)

Server notification `assistant/stream` (channel `"stream"`), mapped from the
Cordis event `agent/assistant-stream` payload `{ agent, frame }`.

### 5.1 Frame union

`start`:

```json
{
  "type": "start",
  "sessionId": "session-a",
  "attemptId": "session-a:1",
  "revision": 1,
  "turn": 1,
  "step": 1
}
```

`chunk`:

```json
{
  "type": "chunk",
  "sessionId": "session-a",
  "attemptId": "session-a:1",
  "revision": 2,
  "index": 0,
  "time": 1760000000000,
  "delta": { "kind": "text-delta", "index": 0, "text": "Hel" }
}
```

`end` (committed):

```json
{
  "type": "end",
  "sessionId": "session-a",
  "attemptId": "session-a:1",
  "revision": 7,
  "index": 5,
  "outcome": { "kind": "committed", "eventType": "assistant/message", "seq": 9 }
}
```

`end` (abandoned, no durable event):

```json
{
  "type": "end",
  "sessionId": "session-a",
  "attemptId": "session-a:1",
  "revision": 3,
  "index": 2,
  "outcome": { "kind": "abandoned" }
}
```

Fields and invariants (from DSH `AssistantStreamFrame` and
`AssistantStreamAttempt`):

- `attemptId`: opaque string; DSH mints `${sessionId}:${attempt}`. One model
  attempt has exactly one `start`, dense `chunk` frames, and one `end`.
- `revision`: monotone integer within one attached Agent lifecycle;
  replacement/reattachment restarts at 1. Clients compare revisions only
  within a session/connection and resync after reconnect.
- `turn`, `step`: durable turn/step owning the attempt; present on `start`
  only (associate them by `attemptId` for chunks/end).
- `index`: dense zero-based position of each chunk within the attempt;
  `end.index` equals the number of chunk frames emitted (the next expected
  chunk index).
- `time`: safe-integer timestamp reused by the durable embedded stream.
- `delta`: mapped `StreamChunk` vocabulary below.

### 5.2 Delta mapping

| DSH `StreamChunk` | Sideband `delta` |
|---|---|
| `{type:"block-start", index, blockType}` | `{kind:"block-start", index, blockType}` |
| `{type:"text-delta", index, text}` | `{kind:"text-delta", index, text}` |
| `{type:"reasoning-delta", index, text}` | `{kind:"reasoning-delta", index, text}` |
| `{type:"tool-call-delta", index, id, name?, argumentsDelta}` | `{kind:"tool-call-delta", index, callId, name?, argumentsDelta}` (`id` renamed to `callId`; `name` omitted when absent) |
| `{type:"block-end", index, block}` | `{kind:"block-end", index, block}` |
| `{type:"usage", usage}` | `{kind:"usage", usage}` |
| `{type:"finish", reason, replayState?}` | `{kind:"finish", reason, replayState?}` |
| any other shape | `{kind:"unknown", raw:<chunk>}` (forward-compatible) |

`text-delta` and `reasoning-delta` carry incremental text; concatenate in
`index`/arrival order. `tool-call-delta` chunks accumulate raw argument JSON
per `callId`; the durable `tool/call` event carries the final parsed-call
identity (`callId`, `name`, `arguments`).

### 5.3 Committed reconciliation

DSH appends the durable settlement event (`assistant/message` or
`assistant/attempt`) **before** emitting the `end` frame. Therefore a client
may see `session/event` for `seq` before (or after, across transports) the
matching `end`:

1. On `start`, create a live draft keyed by `(sessionId, attemptId,
   revision)` and record `turn`/`step`.
2. On `chunk`, apply `delta` in order; reject/ignore a chunk whose `index` is
   not the next expected index (signal a resync instead of silently
   interleaving), and ignore stale `revision` frames.
3. On `end` with `outcome.kind === "committed"`, replace the live draft with
   the durable event at `outcome.seq` (or mark the draft awaiting that
   `session/event` if it has not arrived). Deduplicate durable events by
   `(sessionId, seq)`. Do not render both the draft and the committed
   `assistant/message` as separate messages.
4. On `end` with `outcome.kind === "abandoned"`, discard the draft; no
   durable message exists for that attempt.
5. If a reconnect or gap loses frames, discard drafts and use `resync` /
   `session/resync` (§5.4, basic snapshot) or a fresh durable transcript read
   (`sessions.transcript`).

#### 5.3.1 Crush frontend reconciliation rule (implemented)

The Crush client (`internal/sideband` and `internal/workspace`) renders live
`assistant/stream` deltas incrementally into the active ACP session's
assistant message (text-delta -> `TextContent`, reasoning-delta ->
`ReasoningContent`, tool-call deltas ignored while ACP owns tool display).
Drafts follow the same MessageOrder rules as ACP chunks, including splitting
after tool activity, and emit `pubsub` Created/Updated events so the TUI
streams. ACP committed chunks remain authoritative and are reconciled as
follows:

- Each live attempt contributes pending per-category drafts keyed by
  session/attempt and target message. A committed `end` keeps the draft
  pending; an `abandoned` end, a replacing/retried attempt, an index gap, a
  revision-stale or desynced stream, disconnect/reconnect, session delete and
  shutdown discard the draft and its rendered contribution.
- When an ACP committed thought/message chunk arrives for a session with a
  pending sideband draft of the same category, the chunk replaces that draft
  in place in the message: an equal draft is not duplicated, a partial draft
  is completed to the committed text, and a mismatched draft is replaced by
  the committed text. The draft is consumed and that attempt/category ignores
  any late sideband frames.
- With no sideband or no pending draft (missing discovery, absent server,
  disconnected, abandoned, or ended early), ACP committed chunks append
  normally and always yield the full message. Sideband absence produces no
  warnings or errors beyond a debug log.
- Sideband availability is observed from the authenticated sideband
  handshake as capability `streaming.live` with source `sideband`; it is never
  inferred from the ACP agent name.

### 5.4 Resync snapshot (`resync`, ready basic snapshot; `session/resync`)

`subscribe` returns advisory `cursors` only. The implemented resync is a
**snapshot catch-up**, not a full journal or live-stream baseline resume.
Every result declares:

```json
{
  "limits": {
    "snapshotOnly": true,
    "fullJournalReplay": false,
    "assistantStreamBaseline": false
  }
}
```

Full journal replay, gap detection across retained history, and seeding an
active assistant-stream attempt are **not implemented**; clients must discard
live drafts on reconnect and re-read transcripts/surfaces as needed. The
legacy §5.4 `assistantStream` baseline shape is deferred.

**`resync`** — request `{ "sessions"?: ["session-a", ...] | ["*"], "channels"?: ["subagents", "compaction", "session-meta", "plan"] }`.
`channels` defaults to all four snapshot channels; unsupported channel names
return `-32602` with `data.supported`. `sessions` filters snapshot sections;
`"*"` or omission means all live/known sessions. Requires `ctx.sessions`
(live) or `ctx.sessionQuery`; absent storage returns `-32003`
`FEATURE_UNAVAILABLE` with `services: ["sessions", "sessionQuery"]`.

Result:

```json
{
  "resyncId": "rs-1",
  "generatedAt": 1760000000000,
  "sessions": ["*"],
  "channels": {
    "subagents": { "entries": [ /* normalized SubagentRecord entries (§7.4) */ ] },
    "compaction": { "snapshots": [ /* latest CompactionSnapshot per session (§7.5) */ ] },
    "session-meta": { "sessions": [ /* SessionSummary entries (§7.6) */ ] },
    "plan": { "states": [ /* { sessionId, active, pending? } per session (§7.10) */ ] }
  },
  "cursors": { "session-a": 42, "session-cold": 1 },
  "limits": { "snapshotOnly": true, "fullJournalReplay": false, "assistantStreamBaseline": false }
}
```

- Only requested snapshot channels are present under `channels`.
- `cursors` maps sessionId to the last durable event seq known from the
  snapshot (`session-meta`) or, for explicitly requested live sessions, the
  live `session.seq - 1` fallback. It is not a complete journal watermark.
- `subagents.entries` merges in-memory lifecycle/catalog state with
  `ctx.subagents.listDescendants` for requested/live roots when available
  (best effort). `compaction.snapshots` omits sessions with no compaction.
- `session-meta.sessions` is a snapshot list (same fields as `sessions.list`);
  requested missing sessions are skipped in `resync` (best effort), while
  `sessions.metadata` reports missing ids as `-32005`.
- `session/resync` (aliases `sessions.resync`, `sessions/resync`) is the
  per-session snapshot form. Request:
  `{ "sessionId": "session-a", "afterSeq"?: 40, "channels"?: [...] }`.
  Result:

```json
{
  "sessionId": "session-a",
  "header": { "version": 4, "id": "session-a", "createdAt": 1760000000000, "cwd": "/work", "isSeeded": false },
  "cursor": 42,
  "title": "Fix the build",
  "titleSnapshot": { "title": "Fix the build", "messageSeqs": [1], "source": { "kind": "user" }, "eventSeq": 41, "updatedAt": 1760000000100 },
  "events": [ /* durable SessionEvent envelopes; seq > afterSeq when supplied */ ],
  "hasMore": false,
  "metadata": { /* SessionSummary */ },
  "channels": {
    "subagents": { "entries": [] },
    "compaction": { "snapshot": { /* CompactionSnapshot */ } },
    "session-meta": { "session": { /* SessionSummary */ } },
    "plan": { "state": { "sessionId": "session-a", "active": false } }
  },
  "limits": { "snapshotOnly": true, "fullJournalReplay": false, "assistantStreamBaseline": false }
}
```

- `afterSeq` is an exclusive lower bound; `events` are returned as a single
  snapshot with `hasMore: false` and no `assistantStream` baseline.
- Reconnect guidance: re-read discovery, `initialize`, `subscribe`, then call
  `resync` (all/selected channels) and/or `session/resync` for sessions the
  client renders. Deduplicate any racing durable `session/event` by `seq`
  against `cursor`; discard live `assistant/stream` drafts and wait for the
  next `start` frame. Do not assume undelivered notifications were replayed.
  Plan state is included in the `plan` resync channel (and `plan.get` remains
  available); `plan/mode` durable events and `plan/update` notifications keep
  it current afterward. Goals and queue are also snapshot-reconciled on
  reconnect through `goals.get {sessionId}` and `queue.list {sessionId}`
  (neither is part of the `resync` channel set); clients should treat those
  reads as read-only snapshots and keep folding `goal/change` /
  `agent/inbox/spliced` durable events afterward.

---

## 6. Durable session events (`session-events`, ready)

Server notification `session/event` (channel `"session"`), mapped from the
Cordis event `session/event` `(session, event)`:

```json
{
  "sessionId": "session-a",
  "event": {
    "type": "assistant/message",
    "seq": 9,
    "time": 1760000000000,
    "data": {
      "turn": 1,
      "step": 1,
      "message": { "id": "msg_1", "role": "assistant", "content": [{ "type": "text", "text": "Hello" }] },
      "stream": []
    },
    "surfaceOp": "append"
  }
}
```

The `event` envelope is forwarded verbatim from DSH:

- `type`: durable event type (merge-extensible; see DSH
  `SessionEventMap` plus plugin-merged events).
- `seq`: contiguous zero-based session log position.
- `time`: epoch milliseconds.
- `data`: type-specific JSON payload (losslessly JSON-serializable by DSH
  invariant).
- `surfaceOp`: present on surface events; `"append"` or
  `{ "op": "replace", "startSeq": number, "endSeq": number }`.
- `sourceEventSeqs`: optional earlier source seqs on surface events.
- `ignorable`: optional marker on plugin records; clients that do not know an
  event type should ignore it when `ignorable === true` or when it is an
  unknown type.

Events observed on the live feed (from installed DSH packages) include:

- Turn/step lifecycle: `turn/start`, `turn/end` (`reason` union: `completed`,
  `aborted`, `blocked`, `error`, `max-tokens`, `interrupted`, `forked`),
  `step/start`, `step/end`.
- Surface messages: `user/message`, `developer/message`, `system/message`,
  `assistant/message` (includes the compact `stream` and optional `usage` /
  `interrupted`), `tool/call`, `tool/result` (message, optional `error`,
  optional `meta`).
- Attempts and requests: `assistant/attempt`, `request/header`,
  `request/context`, `session/end-seed`.
- Commands: `command/run`, `command/done` (paired by `commandId`).
- Inbox/queue: `agent/inbox/spliced` (`target`, `start`, `removedCount?`,
  `inserted: UserMessage[]`, `outcome?: "canceled"`), `model/selection`.
- Permissions/approval: `permission/preset`, `sandbox/mode`,
  `approval/policy`, `approval/asked`, `approval/decided`.
- Title: `session/title` (`title`, `messageSeqs`, `source`).
- Plan mode: `plan/mode` (`{ active }`, log-only whole-value replace).
- Goals: `goal/change` (full snapshot mutation or clear tombstone).
- Compaction: `compaction/start`, `compaction/summary`, `compaction/end`,
  `compaction/prune`.
- Subagents: `subagent/catalog` (parent-owned), `subagent/descriptor` (child).
- Jobs: `job/registered`, `job/settled`.

Forwarding is verbatim and unfiltered by event type; feature-specific
notifications below are convenience projections that clients can ignore if
they prefer folding `session/event` themselves.

---

## 7. Feature contracts

Each subsection states the feature name used in the manifest, its phase, and
concrete JSON-RPC methods/notifications. The P0 groups (§7.1 commands, §7.2
user questions, §7.3 permissions/approval metadata), the jobs foundation
(§7.8), the implemented P1 groups (§7.4 subagents, §7.5 compaction, §7.6
session metadata/title/rename/list/transcript, §5.4 basic resync), and the P2
groups (§7.7 queue/steer, §7.9 goals, §7.11 auxiliary queries recap/btw) are
**ready** and implemented (§7.1–§7.12). Sideband session cut (`sessions.cut`,
§7.12) is implemented with `fork`/`rewind`/`fork-session`; ACP `session/fork`,
`session/cancel`, and ACP-level rewind remain **planned**. All requests that require a DSH service
return `-32003` with
`data: { "code": "FEATURE_UNAVAILABLE", "services": [...] }` when that
service is not mounted.

**Method naming and aliases.** Canonical request methods use dotted names
(`commands.list`, `permissions.catalog`, `jobs.list`, `subagents.list`,
`sessions.metadata`, `goals.get`, `goals.control`, `queue.list`, …) and
notification names use the slash/camel forms shown below. For compatibility
with the earlier scaffold contract, the slash RPC aliases `commands/list`,
`commands/execute`, `permissions/catalog`, `permissions/current`,
`permissions/set`, `jobs/list`, `jobs/status`, `jobs/output`, `jobs/kill`,
`user-questions/answer`, `user-questions/cancel`, `subagents/list`,
`subagents/transcript`, `subagents/prompt`, `subagents/interrupt`,
`compaction/summary`, `sessions/list`, `sessions/metadata`,
`sessions/rename`, `sessions/transcript`, `goals/get`, `goals/state`,
`goals/control`, `plan/get`, `plan/set`, `queue/list`, `queue/submit`,
`queue/update`, `queue/clear`, `queue/cancel`, and the singular
`session/list`, `session/metadata`, `session/rename`,
`session/transcript` aliases are also accepted.
`sessions.resync` and `sessions/resync` alias `session/resync`. New clients
should use the canonical names advertised in the manifest; aliases may be
removed in a future protocol bump.

### 7.1 Commands (`commands`, P0, ready)

DSH services/events: `ctx.commands` (`list(agent)`, `find(agent, name)`,
`execute(agent, line, submittedAttachments, signal)`), `commands/change`,
session events `command/run` / `command/done`. Manifest:
`state: "ready"`, `services: ["commands"]`, methods
`commands.list`, `commands.execute`, `commands/changed`.

The live Agent is resolved through `ctx.agents.get(sessionId)` (with a
`ctx.sessions.get(sessionId)` fallback for agent-shaped command calls); a
missing live Agent returns `-32005` with `data.code = "SESSION_NOT_LIVE"`.
Descriptors are passed through from `ctx.commands.list(agent)`, sorted by DSH.
The DSH base registry already contains `/compact`, `/plan`, `/goal`,
`/permission`, and `/feedback` when their rows are mounted; the sideband
returns whatever the registry exposes for that Agent (including scoped
shadows) without filtering.

Command descriptor (DSH `CommandDescriptor` plus convenience fields):

```json
{
  "definitionId": "@deepseek-ai/dsh-permission-presets",
  "name": "permission",
  "description": "Switch the permission preset (sandbox mode + approval policy)",
  "input": { "hint": "<preset>", "attachments": false },
  "inputHint": "<preset>",
  "source": "@deepseek-ai/dsh-permission-presets"
}
```

- `definitionId` and `input` are optional (`input.attachments` defaults false).
- `inputHint` is `input.hint` when `input` is present.
- `source` is `definitionId` when present, otherwise `"global"`.

**`commands.list`** (`commands/list` alias) — request:

```json
{ "sessionId": "session-a" }
```

Result: `{ "sessionId": "session-a", "commands": [CommandDescriptor, ...] }`.
Errors: `-32602` missing/invalid `sessionId`, `-32005`
`SESSION_NOT_LIVE`, `-32003` `FEATURE_UNAVAILABLE` when `ctx.commands` is not
mounted.

**`commands.execute`** (`commands/execute` alias) — request:

```json
{
  "sessionId": "session-a",
  "line": "/permission workspace-write",
  "attachments": [
    { "type": "image", "mediaType": "image/png", "data": "<base64>", "name": "shot.png" }
  ]
}
```

- `line` is the complete slash line; DSH's `parseCommand` requires a leading
  `/` and a known command name (lowercase, `[a-z][a-z0-9_-]*`).
- `attachments` is an optional `CommandSubmitAttachment[]`: image
  `{type:"image", mediaType, data, name?}` or staged file receipt
  `{type:"file", receiptId}`. DSH enforces `input.attachments` and returns a
  `kind:"error"` command result for rejected attachments.
- The handler awaits `ctx.commands.execute(agent, line, attachments ?? [], signal)`
  with no plugin-side request timeout and supports `$/cancel_request` (or
  connection close) by aborting `signal`. Long commands such as `/compact`
  return only after their work completes; clients should keep the request
  pending under a generous bounded deadline (Crush uses 10 minutes; see
  §3.6).

Result:

```json
{
  "matched": true,
  "commandId": "cmd-1a2b3c4d-7",
  "result": { "kind": "success", "text": "preset workspace-write" }
}
```

- `result.kind` is `"success"` (`text?`, `sourceEventSeq?`) or `"error"`
  (`text` non-empty). Unknown/unparsed lines return `{ "matched": false }`
  (DSH `execute` returns `undefined` and logs nothing).
- The durable `command/run` and `command/done` events are forwarded by
  `session/event`; clients may correlate with `commandId`.
- Errors: `-32602` invalid params/attachments, `-32005` non-live session,
  `-32006` `CANCELLED` on abort, `-32603` with `data.code = "COMMAND_FAILED"`
  when the command handler throws, `-32003` when `ctx.commands` is absent.

**Notification `commands/changed`** (channel `"commands"`), mapped from
payload-free `commands/change`:

```json
{}
```

`commands/change` is an unfiltered registry notification; the sideband sends
one global notification (no `sessionId`) to every connection subscribed to
`"commands"`. Clients refetch `commands.list` for affected live Agents.

### 7.2 User questions / elicitation (`user-questions`, P0, ready)

DSH pieces: Cordis waterfall `user-questions/request` with signature
`(this: Scoped<Agent>, request: AskUserQuestionRequestEvent, next) =>
Promise<AskUserQuestionAnswer>`, where `request` carries
`{ questions, agent?, signal?, wait?: { callId, timed? } }`; service
`ctx.userQuestions` (`answer(agent, callId, answer)` for continued timed
questions, `askTimed`, `attachWait`, projection `userQuestions`); and the
`ask_user_question` / `exit_plan_mode` tools. Answers are
`{ "answers": [{ "id", "selected": string[], "custom"?: string }] }`.
The bundle patch mounts `@deepseek-ai/dsh-tool-ask-user` as
`acp-completion-tool-ask-user` in the ACP profile (the `dsh-base` and
`dsh-acp-app` bundles do not include it; only `dsh-sdk-app` did), so
`ask_user_question` is in the ACP agent tool catalog while `exit_plan_mode`
already came from `dsh-plan-mode`. The row uses default blocking mode and
turns requests into the `user-questions/request` waterfall below.

The sideband registers a Cordis waterfall answerer:

```js
ctx.on('user-questions/request', (request, next) => answerer(request, next),
  { global: true, prepend: true })
```

The answerer resolves `sessionId` from `request.agent` (`agent.id` /
`agent.session.id`). It computes eligible connections as authenticated
connections subscribed to channel `"user-questions"` whose session filter
matches. If none are eligible, it delegates immediately with `next()` so other
answerers (or DSH's fail-closed `NO_PROVIDER` path) handle the request. When a
client is eligible, the answerer blocks in the waterfall until an answer,
`userQuestions/cancel`, a client error/cancel response, timeout, signal abort,
connection loss, or sideband close.

Question item (forwarded verbatim from DSH `AskUserQuestionItem`; fields are
preserved, including `header`, `detail`, `options`, `multiSelect`, and
`intent`):

```json
{
  "id": "q1",
  "question": "Which changes should I make?",
  "header": "Plan",
  "detail": "Markdown plan text...",
  "options": [
    { "label": "Approve", "description": "Accept the plan" },
    { "label": "Revise", "description": "Ask for edits" }
  ],
  "multiSelect": false,
  "intent": { "kind": "plan-review", "approve": "Approve", "callId": "call_1" }
}
```

`intent` is optional and presentation-only; the answer encoding is identical
to a generic option list.

- **Plan review intent:** `{ "kind": "plan-review", "approve": "<option
  label>", "callId"?: string }`. Requires `detail` (the plan Markdown) and an
  option whose label equals `approve`. A UI may render `detail` as a plan
  document and treat the `approve` option label as approve; every other
  offered option declines. `multiSelect` is not meaningful for plan review.
- **Approval intent (user-question card):** `{ "kind": "approval", "approve":
  "<label>", "reject": "<label>", "always"?: "<label>", "subject"?: { "name":
  string, "icon"?: string }, "display"?: { "question": { "en": string, ... },
  "detail"?: { "en": string, ... }, "approve"?: { "en": string, ... } } }`.
  Exactly one question, non-multi-select, no `wait`, distinct labels, options
  exactly matching action labels; option labels are answer values. Fixed
  action wording comes from the UI; `subject.icon` is presentation metadata,
  never an authorization identity. This is distinct from the tool approval
  waterfall in §7.3.

**Server→client JSON-RPC request `userQuestions/request`** (channel
`"user-questions"`):

The sideband sends a real JSON-RPC request (`id` equals `requestId`) to each
eligible connection:

```json
{
  "jsonrpc": "2.0",
  "id": "uq-1",
  "method": "userQuestions/request",
  "params": {
    "requestId": "uq-1",
    "sessionId": "session-a",
    "callId": "call_1",
    "wait": { "callId": "call_1", "timed": false },
    "timed": false,
    "questions": [ /* AskUserQuestionItem[] verbatim */ ],
    "expiresAt": 1760000060000,
    "timeoutMs": 60000
  }
}
```

- `sessionId` is omitted for agentless requests (e.g. an auth wizard);
  `callId` is derived from `wait.callId` or a question's
  `intent.callId` when known.
- `wait` and `timed` are present only when DSH supplied `request.wait`
  (`timed: true` for a foreground timed `ask_user_question` wait).
- `expiresAt` and `timeoutMs` are present only when the plugin's
  `questionTimeoutMs` is greater than `0`; otherwise the sideband relies on
  DSH's `signal` (which still aborts timed waits and cancellations).
- Pending requests are indexed by `requestId` (primary), `callId`, and each
  question `id`, so answers/cancels may address any of those.

**Answering — two equivalent paths:**

1. **JSON-RPC response** to the `userQuestions/request` `id`:

   ```json
   { "jsonrpc": "2.0", "id": "uq-1",
     "result": { "answers": [{ "id": "q1", "selected": ["Approve"], "custom": "optional free text" }] } }
   ```

   A response with `error` or `result: { "cancelled": true }` cancels the
   pending request. An invalid `result` is ignored and the request stays
   pending until another client answers, timeout/cancel, or abort. The
   sideband sends no response to this JSON-RPC response; the outcome is
   broadcast through `userQuestions/resolved` or `userQuestions/cancelled`.

2. **Client request `userQuestions/answer`** (`user-questions/answer` alias):

   ```json
   {
     "requestId": "uq-1",
     "sessionId": "session-a",
     "callId": "call_1",
     "answers": [
       { "id": "q1", "selected": ["Approve"], "custom": "optional free text" }
     ]
   }
   ```

   With a pending request (matched by `requestId`, or by `callId` /
   `questionId` when `requestId` is omitted): the batch must name each
   question of that request exactly once (`id` set matches; `selected` is an
   array of option labels; `custom` optional). It resolves the DSH waterfall
   with `{ "answers": [...] }` and returns
   `{ "accepted": true, "mode": "request" }`. Bad batch -> `-32602` with
   `data.code = "BAD_ANSWER"` (the request remains pending); unknown/expired/
   cancelled request -> `-32005` with `data.code = "REQUEST_NOT_PENDING"`. The
   first valid answer among eligible subscribed clients wins; subsequent
   answers get `-32005`.

   Without `requestId` (or with no matching pending request), `callId` plus
   `sessionId` addresses a `continued` pending timed question through
   `ctx.userQuestions.answer(agent, callId, { "answers": [...] })`. The reply
   is steered into the Agent as a durable `user-question-reply` message.
   Result: `{ "accepted": true, "mode": "continued", "stillContinued":
   <boolean> }`. Not found -> `-32005` `REQUEST_NOT_PENDING`; DSH
   `BAD_ANSWER` -> `-32602`; `REPLY_QUEUED` -> `-32007` with
   `data.code = "REPLY_QUEUED"`; missing `ctx.userQuestions` -> `-32003`.

- For `plan-review`, the UI should normally answer with the `approve` label to
  approve or another offered label to decline; it is still a valid answer
  batch under the same schema.

**`userQuestions/cancel`** (`user-questions/cancel` alias) — request:

```json
{ "requestId": "uq-1", "sessionId": "session-a", "callId": "call_1", "reason": "dismissed" }
```

- With a pending request (matched by `requestId`, `callId`, or
  `questionId`): the waterfall answerer rejects with a DSH-compatible
  `UserQuestionError` (`name: "UserQuestionError"`, `code: "ASK_CANCELLED"`).
  This does not synthesize an answer: `ask_user_question` fails closed, and
  `dsh-plan-mode` maps `ASK_CANCELLED` from `exit_plan_mode` to a dismissed
  review (`{ "approved": false }`). Result:
  `{ "accepted": true, "mode": "request" }`; the server broadcasts
  `userQuestions/cancelled` with `reason` (the client-supplied string, or
  `"cancelled"` when omitted).
- With no pending request and a `callId`, cancelling is acknowledged for
  symmetry with `{ "accepted": true, "mode": "continued" }`; a continued
  question cannot retract an already queued reply.
- Otherwise `-32005` with `data.code = "REQUEST_NOT_PENDING"`.

**Server notifications** (channel `"user-questions"`):

- `userQuestions/resolved` — sent when a pending request was answered:
  `{ "requestId": "uq-1", "sessionId": "session-a", "callId": "call_1", "reason": "answered" }`
- `userQuestions/cancelled` — sent when a pending request is cancelled,
  aborted, timed out, disconnected, or closed:
  `{ "requestId": "uq-1", "sessionId": "session-a", "callId": "call_1", "reason": "cancelled" }`

  `reason` is one of the client-supplied cancel reason or `"cancelled"`,
  `"aborted"` (DSH `signal` aborted; answerer rejects with `ASK_ABORTED`, which
  DSH maps to `ASK_ABORTED`/`ASK_TIMED_OUT` as appropriate), `"timeout"`
  (plugin `questionTimeoutMs` expired), `"disconnected"` (all eligible
  connections dropped), or `"closed"` (sideband disposal). Late answers after
  resolution/cancellation return `REQUEST_NOT_PENDING`.

**Cleanup:** each pending entry owns its timeout timer and `signal` abort
listener, removes itself from all indexes, and is cleared when answered,
cancelled, aborted, timed out, when its eligible connections all close, or
when the sideband closes (`ctx.effect` disposer). Closing a connection also
aborts that connection's other in-flight abortable requests.

### 7.3 Permission presets and approval metadata (`permissions`, P0, ready)

DSH pieces: `ctx.permissionPresets` (`catalog()`, `current(session)`,
`set(session, name)`, `resolve`, `optionOf`, `names`; event
`permission-presets/catalog-changed` is payload-free), `ctx.sandboxPolicy`
(`defaultMode`, `overrideOf(session)`), `ctx.approval` (`setPolicy`,
`config.policy`, `overrideOf(session)`), durable events `permission/preset`,
`sandbox/mode`, `approval/policy`, `approval/asked`, `approval/decided`, and
Cordis waterfall `approval/request` returning
`'allowed-once' | 'rejected' | 'cancelled' | 'unavailable'`. Manifest:
`state: "ready"`, `services: ["permissionPresets", "approval"]`, methods
`permissions.catalog`, `permissions.current`, `permissions.set`,
`permissions/catalog-changed`, `permissions/changed`, `approval/request`.

`PresetOption`:

```json
{ "value": "workspace-write", "name": "workspace-write", "description": "Write inside the workspace and permitted temporary directories; wider retries require approval." }
```

Derived values: `"custom"` (knobs match no preset; never a switch target) and
`"auto"` (only while the Auto review integration is live). The session id is
resolved through the live Agent/Session (`ctx.agents.get` / `ctx.sessions.get`);
an unknown/non-live session returns `-32005` with
`data.code = "SESSION_NOT_LIVE"`. Missing `ctx.permissionPresets` returns
`-32003` `FEATURE_UNAVAILABLE` with `services: ["permissionPresets"]`.

**`permissions.catalog`** (`permissions/catalog` alias) — request
`{ "sessionId"?: "session-a" }`. Result (DSH `PermissionCatalog`):

```json
{
  "options": [PresetOption, ...],
  "defaultOptions": [PresetOption, ...],
  "defaultPreset": "workspace-write",
  "current": "workspace-write"
}
```

`current` is included only when `sessionId` is supplied and live (missing
session -> `-32005` `SESSION_NOT_LIVE`).

**`permissions.current`** (`permissions/current` alias) — request
`{ "sessionId": "session-a" }`. Result:

```json
{
  "sessionId": "session-a",
  "current": "workspace-write",
  "option": { "value": "workspace-write", "name": "workspace-write", "description": "..." },
  "sandbox": "workspace-write",
  "approval": "ask"
}
```

`current` is `ctx.permissionPresets.current(session)` (or folded
`permission/preset` when only session events are available for notifications);
`option` is `optionOf(current)` when resolvable. `sandbox` is folded from the
last durable `sandbox/mode` event, else the `resolve(current).sandbox` bundle,
else `ctx.sandboxPolicy.defaultMode` / `ctx.shell.sandboxMode`; `approval` is
folded from the last durable `approval/policy` event, else
`resolve(current).approval`, else `ctx.approval.overrideOf(session)` /
`ctx.approval.config.policy` (falling back to `"ask"`). Values are
`read-only | workspace-write | danger-full-access` and `ask | never`.

**`permissions.set`** (`permissions/set` alias) — request
`{ "sessionId": "session-a", "preset": "read-only" }`. Result:

```json
{
  "sessionId": "session-a",
  "current": "read-only",
  "sandbox": "read-only",
  "approval": "ask",
  "option": { "value": "read-only", "name": "read-only", "description": "..." }
}
```

The handler validates `preset` against `permissionPresets.catalog().options`
before mutating, rejecting unknown names, reserved `"custom"`, and
unregistered `"auto"` with `-32602` and
`data: { "code": "UNKNOWN_PRESET", "preset": "...", "available": [...] }`
without changing state. It then calls
`ctx.permissionPresets.set(agentSession, preset)` (which appends
`permission/preset` only if changed and writes changed knobs through the
canonical setters) and returns the resulting effective state. DSH
`set`/`resolve` errors containing unknown preset/availability text map to
`UNKNOWN_PRESET`; non-live session -> `-32005` `SESSION_NOT_LIVE`; missing
service -> `-32003`. Permissions are session-scoped.

**Notification `permissions/catalog-changed`** (channel `"permissions"`),
mapped from payload-free `permission-presets/catalog-changed`: the sideband
re-reads `ctx.permissionPresets.catalog()` and broadcasts a global
notification (no `sessionId`):

```json
{ "catalog": { "options": [PresetOption, ...], "defaultOptions": [PresetOption, ...], "defaultPreset": "..." } }
```

When the service is absent (or reads fail), the broadcast carries empty
`options`/`defaultOptions` and `defaultPreset: null`.

**Notification `permissions/changed`** (channel `"permissions"`), raised on
every durable `permission/preset`, `sandbox/mode`, or `approval/policy`
session event (which includes initial permission pinning during Agent
creation):

```json
{
  "sessionId": "session-a",
  "seq": 31,
  "current": "read-only",
  "option": { "value": "read-only", "name": "read-only", "description": "..." },
  "sandbox": "read-only",
  "approval": "ask"
}
```

`seq` is the durable event seq that triggered the projection; the effective
state is recomputed from the service and session event fold. The same facts
remain available as durable `session/event` records.

**Approval metadata (observe-only; ownership stays with dsh-acp):**

The tool-approval waterfall is the Cordis event `approval/request` (distinct
from the `user-questions` `intent.kind === "approval"` card). In the ACP
profile, `dsh-acp` registers its own `approval/request` answerer that forwards
the request to the ACP client as standard
`session/request_permission`. The sideband **must not** answer or replace
that request and does not expose `approval/decide` (calling it returns
`-32601`) or any approval mutation.

To enrich frontends, the sideband registers a prepended observer:

```js
ctx.on('approval/request', (request, next) => {
  publishApprovalMetadata(request) // contained; best-effort
  return next()                    // delegate unchanged, exactly once
}, { global: true, prepend: true })
```

Ordering/ownership contract:

- The observer is registered with `{ prepend: true }`, so it runs before
  `dsh-acp`'s answerer in the waterfall. It publishes the metadata
  notification synchronously and then calls `next()` once, returning the
  downstream promise unchanged; it never returns an approval outcome itself.
- Because it runs before `dsh-acp`'s listener, the sideband's
  `approval/request` notification is emitted **before** `dsh-acp` sends the
  ACP `session/request_permission` request (unless another prepended answerer
  claims the waterfall first without calling `next()`, in which case the
  sideband observes nothing). Clients must treat the sideband notification as
  advisory metadata for presentation only; the decision still arrives through
  ACP's `session/request_permission`.
- If no downstream answerer exists, DSH resolves the approval fail-closed
  (`unavailable`) or per policy; the sideband never changes that outcome.
- Durable `approval/asked` (`id`, `toolName`, `callId?`, `reason?`) and
  `approval/decided` (`id`, `outcome`) events still arrive through
  `session/event` as audit history.

Server notification `approval/request` (channel `"permissions"`):

```json
{
  "requestId": "appr-1",
  "sessionId": "session-a",
  "toolName": "bash",
  "callId": "call_1",
  "approvalId": "approval-uuid-1",
  "reason": "writes outside the workspace",
  "displayReason": { "en": "Writes outside the workspace", "zh": "写入工作区之外" },
  "options": [
    { "value": "allowed-once", "label": "Allow once" },
    { "value": "rejected", "label": "Reject" }
  ]
}
```

`requestId` is a sideband-generated correlation id (`appr-N`). `callId`,
`reason`, `displayReason`, and `approvalId` are optional: `callId`/`reason`/
`displayReason` are copied from the DSH `ApprovalRequestEvent`, and
`approvalId` is looked up from the latest open durable `approval/asked` event
matching `callId` (else `toolName`) when available. `options` advertises the
closed DSH approval outcome vocabulary for presentation (`allowed-once` /
`rejected`); it is metadata only, not a sideband decision API. The effective
policy still controls whether DSH asks at all (`never` rejects before the
waterfall).

### 7.4 Subagents (`subagents`, P1, ready)

DSH pieces (0.2.2-rc.5): optional `ctx.subagents` (`listDescendants(
rootSessionId, signal)` async recursive catalog rows; `prompt(request,
signal)`; `interruptByUser(childSessionId)` / `interrupt(target, {kind:
'user'})`), Cordis events `subagent/start` (`SubagentRunInfo`),
`subagent/end` (`SubagentRunEndInfo`), durable session events
`subagent/catalog` (parent-owned; `{version, childId, childCreatedAt, mode,
label?, name?}`) and `subagent/descriptor` (child-owned; `{version, mode,
provider, label?, ...}`), projections `subagentCatalog` (parent),
`subagentTiming` (child active-turn timing), and `subagent` (child durable
identity), `agent/created|disposed|status|error` for child Agents, child
session events (header `origin: "subagent"`, `parentSession`), and
`ctx.sessionQuery`/`ctx.sessions` for child titles/transcripts. Local
continuable children, one-shot children, and external children exist; external
children have no local Session. Child sessions with `origin: "subagent"` are
excluded from ACP session listing/resume; sideband `subagents.list` and
`subagents.transcript`/`sessions.transcript` are the path to show/open them.

Manifest: `state: "ready"`, `services: ["subagents", "sessionQuery",
"sessions"]`, methods `subagents.list`, `subagents.transcript`,
`subagents.prompt`, `subagents.interrupt`, `subagents/update`. Slash aliases
`subagents/list`, `subagents/transcript`, `subagents/prompt`,
`subagents/interrupt` are accepted. Absent required services return `-32003`
`FEATURE_UNAVAILABLE` with `data.services`.

**Notification `subagents/update`** (channel `"subagents"`), routed to any
connection subscribed to the child, its direct parent, or its root session
(wildcard subscriptions match). Every patch carries the normalized fields in
addition to the original `kind` union:

- `kind`: `started` (`subagent/start`), `ended` (`subagent/end`), `catalog`
  (durable parent `subagent/catalog` or child `subagent/descriptor`), or
  `status` (child `agent/created`, `agent/disposed`, `agent/status`,
  `agent/error`, or child `session/title`). `source` names the originating
  event.
- `sessionId` and `childSessionId`: child session id.
- `parentSessionId`: direct creator from the run/catalog/descriptor/header.
- `rootSessionId`: resolved when available by walking live
  `SessionHeader.parentSession`; falls back to `parentSessionId`.
- `title` (session title), `label` (durable creation label), `name` (catalog
  v3 sibling-unique name), `path` (agent path when listed), `description`
  (`label ?? title ?? name ?? "<provider> task"`).
- `state`: `working` (start, live Agent `running`, active `subagentTiming`),
  `idle` (Agent `idle`, non-error end), `needs_action` (`agent/error`, end
  `stopReason: "error"`), or `unknown` (discovered/catalog history without a
  live Agent/status).
- `cwd`: child Session header cwd when available.
- `capabilities`: `{prompt, interrupt, cancel, transcript}` present-service
  flags: `interrupt`/`cancel` when `interruptByUser` or `interrupt` exists;
  `prompt` for non-one-shot/non-external children (continuable/unknown local)
  when `prompt` exists; `transcript` for non-external children with live or
  `sessionQuery` access. Presentation/advisory only; DSH authorizes calls.
- `updatedAt` (epoch ms), `seq` (durable event seq when known), `mode`
  (`one-shot | continuable | external | unknown`), `runId`, `provider`,
  `local`, `timing` (`subagentTiming` projection when readable), `stopReason`,
  `lastAssistantMessage`, `source`, `time` (for session events), `status` (raw
  Agent status for `kind: "status"`), `error` (for `agent/error`).

Representative patches:

```json
{
  "kind": "started",
  "sessionId": "session-child",
  "childSessionId": "session-child",
  "rootSessionId": "session-root",
  "parentSessionId": "session-root",
  "mode": "continuable",
  "runId": "run-1",
  "provider": "spawn",
  "local": true,
  "label": "Investigate tests",
  "description": "Investigate tests",
  "state": "working",
  "cwd": "/work",
  "capabilities": { "prompt": true, "interrupt": true, "cancel": true, "transcript": true },
  "updatedAt": 1760000000000,
  "source": "subagent/start"
}
```

```json
{
  "kind": "ended",
  "sessionId": "session-child",
  "childSessionId": "session-child",
  "rootSessionId": "session-root",
  "parentSessionId": "session-root",
  "runId": "run-1",
  "provider": "spawn",
  "local": true,
  "state": "idle",
  "stopReason": "completed",
  "lastAssistantMessage": [{ "type": "text", "text": "Done" }],
  "updatedAt": 1760000001000,
  "source": "subagent/end"
}
```

```json
{
  "kind": "catalog",
  "sessionId": "session-child",
  "childSessionId": "session-child",
  "rootSessionId": "session-root",
  "parentSessionId": "session-root",
  "mode": "continuable",
  "label": "Investigate tests",
  "name": "agent-1",
  "description": "Investigate tests",
  "state": "idle",
  "capabilities": { "prompt": true, "interrupt": true, "cancel": true, "transcript": true },
  "updatedAt": 1760000000000,
  "seq": 14,
  "source": "subagent/catalog"
}
```

Semantics and caveats:

- `subagent/start`/`subagent/end` are scoped dispatch on the subagent tree
  root carrier; the plugin observes globally and uses payload
  `parentSessionId`/`id`. `runId` identifies one residency epoch: a stale
  `subagent/end` whose `runId` differs from the tracked epoch is ignored.
- `subagent/catalog`/`subagent/descriptor` upsert durable metadata (mode,
  label, name, provider, cwd, title). Child session events refresh projections
  (`subagent`, `subagentTiming`, `title`) and keep `seq`/`updatedAt` current.
  `agent/created|disposed|status|error` update state/capabilities for child
  tracks. Ordinary parent session events (`session/title`, compaction, etc.)
  also update child metadata; child session updates are routed to parent/root
  `session-meta` subscribers as well.
- `list` `activity` is DSH resident/inactive (Session resident in store), not
  proof of an active turn; `state` reflects Agent lifecycle/status with
  `unknown` for historical/discovered children.
- `lastAssistantMessage` is forwarded verbatim (DSH `ContentBlock[]`).
- Real DSH behavior is not yet tested; payloads follow installed
  `@deepseek-ai/dsh-subagent` 0.2.2-rc.5 types.

**`subagents.list`** (`subagents/list` alias) — request
`{ "parentSessionId": "session-root", "recursive"?: true }` (`sessionId` is
accepted as an alias for `parentSessionId`; `recursive: false` filters to
depth 1). Result:

```json
{
  "sessionId": "session-root",
  "parentSessionId": "session-root",
  "entries": [
    {
      "kind": "child",
      "id": "session-child",
      "sessionId": "session-child",
      "parentId": "session-root",
      "parentSessionId": "session-root",
      "rootSessionId": "session-root",
      "depth": 1,
      "path": "agent-1",
      "activity": "inactive",
      "mode": "continuable",
      "label": "Investigate tests",
      "name": "agent-1",
      "title": "Investigate tests",
      "description": "Investigate tests",
      "state": "idle",
      "cwd": "/work",
      "capabilities": { "prompt": true, "interrupt": true, "cancel": true, "transcript": true },
      "updatedAt": 1760000000000,
      "seq": 14,
      "hasChildren": false
    },
    {
      "kind": "diagnostic",
      "id": "session-broken",
      "sessionId": "session-broken",
      "parentId": "session-child",
      "parentSessionId": "session-child",
      "depth": 2,
      "reason": "corrupt",
      "state": "unknown"
    }
  ]
}
```

Maps `ctx.subagents.listDescendants(parentSessionId)` (stable pre-order;
`activity` is `running` or `inactive`; diagnostic `reason` is `corrupt`,
`unsupported`, or `unavailable`), enriching local children from tracked state,
live session headers, and `sessions`/`sessionQuery` metadata when available.
It never resumes/replays a child Agent. Missing `ctx.subagents` ->
`-32003` (`services: ["subagents"]`); DSH
`SUBAGENT_CONTROL_*_UNAVAILABLE` errors map to `-32003` with the missing
service (`sessionQuery`, `sessionProjections`, or `sessions`); cancellation
maps `-32006`; other failures `-32603` with `data.code`.

**`subagents.transcript`** (`subagents/transcript` alias) — request:

```json
{
  "parentSessionId": "session-root",
  "childSessionId": "session-child",
  "view": "log",
  "afterSeq": 0,
  "beforeSeq": 50,
  "throughSeq": 49,
  "maxMessages": 100
}
```

Result has the same shape as `sessions.transcript` (§7.6) for the child
Session (`live` included). `parentSessionId` is optional; when supplied, the
plugin verifies child membership via `ctx.subagents.listDescendants` and
returns `-32005` `data.code = "SUBAGENT_NOT_FOUND"` for a non-member, or
`-32003` if `ctx.subagents` is absent. Without `parentSessionId`, the child
transcript is read directly from the live Session or `ctx.sessionQuery`;
missing Session -> `-32005` `SESSION_NOT_FOUND`, no usable read source ->
`-32003` (`services: ["sessionQuery"]`). It is cold-safe (no Agent resume).

**`subagents.prompt`** (`subagents/prompt` alias) — request:

```json
{
  "childSessionId": "session-child",
  "requestId": "req-1",
  "delivery": "queue",
  "clientTimeZone": "Asia/Shanghai",
  "content": [{ "type": "text", "text": "Also run the integration tests." }]
}
```

- Calls `ctx.subagents.prompt(request, signal)` with the exact DSH
  `SubagentPromptRequest`: `{requestId, childSessionId, delivery, content,
  clientTimeZone?}`. `requestId` is client-minted in DSH; when omitted the
  sideband generates `sideband-<base36-time>-<hex>`. `delivery` is `"queue"`
  (default; later turn) or `"steer"` (nearest step); `mode` is accepted as an
  alias when its value is `"queue"`/`"steer"` (a disagreement returns
  `-32602`). Subagent-mode strings (`"continuable"`, `"one-shot"`,
  `"external"`, `"unknown"`) are accepted for compatibility and not forwarded
  (DSH `SubagentPromptRequest` has no `mode` field; the DSH tree validates
  resumability). Other `mode` values return `-32602`.
- `content` is `PromptContentPart[]`: text `{type:"text", text}` and image
  `{type:"image", mediaType, data, name?}`. A non-empty string is accepted as
  a convenience and sent as one text part. Invalid/empty content returns
  `-32602` without calling DSH. DSH admits/persists images through
  `ctx.attachments` before inbox delivery.
- `clientTimeZone` is optional UTC/IANA zone; DSH validates it.
- Result: `{ "messageId": "msg-..." }` (DSH `SubagentPromptReceipt`).
  `$/cancel_request` (or connection close) aborts the signal and returns
  `-32006` `CANCELLED`.
- Error mapping (DSH `RemoteError`/`SubagentError` codes preserved in
  `error.data.code` plus `childSessionId`/details):
  `gateway/bad-request`, `subagent/invalid-time-zone`,
  `subagent/attachment-invalid`, `MODEL_DOES_NOT_SUPPORT_IMAGES` -> `-32602`;
  `subagent/not-resumable`, `subagent/delivery-unavailable`,
  `NOT_RESUMABLE`/`DRAINING`/`ACTIVATION_CLOSING`/
  `ACTIVATION_LIMIT_REACHED`/`CONTINUATION_UNAVAILABLE`/
  `PERSISTENCE_UNAVAILABLE` -> `-32007` `CONFLICT`;
  `subagent/unauthorized`/`UNAUTHORIZED` -> `-32005` `NOT_FOUND`;
  `gateway/cancelled`/`CANCELLED` -> `-32006`; unknown/internal ->
  `-32603` with `data.code` (`SUBAGENT_FAILED` when uncoded). Missing
  `ctx.subagents`/`prompt` -> `-32003` (`services: ["subagents"]`).

**`subagents.interrupt`** (`subagents/interrupt` alias) — request
`{ "childSessionId": "session-child" }`. Result: `{ "accepted": true }`.
Prefers `ctx.subagents.interruptByUser(childSessionId)`, falling back to
`ctx.subagents.interrupt(childSessionId, { kind: "user" })` (validate by
shape probe). DSH treats absent/idle/unowned targets as accepted no-ops and
issues the cancel signal without dropping unclaimed inbox work or destroying
the Activation. Missing service/methods -> `-32003`
(`services: ["subagents"]`); `UNAUTHORIZED`/`subagent/unauthorized` maps
`-32005`, cancelled/other errors map like prompt.

### 7.5 Compaction (`compaction`, P1, ready)

DSH pieces: optional `ctx.compaction` (`CompactionEngine`), durable session
events `compaction/start`, `compaction/summary`, `compaction/end`,
`compaction/prune` (exact payloads from `@deepseek-ai/dsh-compaction/types`),
and the `llm/stream` waterfall for live compaction summary token deltas
(`options.purpose === "compaction"` and `options.sessionId`). The sideband
observes all compaction durable events via `session/event` independent of
`ctx.compaction` presence; `compaction.summary` reads the session log
(live snapshot or cold-safe `ctx.sessionQuery.readSession`/`observeSession`).
Manifest: `state: "ready"`, `services: ["compaction", "sessionQuery"]`,
methods `compaction.summary`, `compaction/update`,
`compaction/summaryChunk`. `compaction/summary` alias is accepted. The
manifest `servicesAvailable` reports both optional services, but observation
still works from `session/event` and `compaction.summary` works from a live
Session or `sessionQuery` even when `ctx.compaction` is absent; absent read
source returns `-32003`.

**Notification `compaction/update`** (channel `"compaction"`), mapped from
those session events. Every patch includes `sessionId`, `type`
(`start | summary | end | prune`), `status` (`in_progress | completed |
failed | cancelled`), `seq` (event seq when present), and `time`:

```json
{ "sessionId": "session-a", "type": "start", "compactionId": "cmp-1", "status": "in_progress",
  "turn": 3, "sourceCommandId": "cmd-...", "seq": 20, "time": 1760000000000, "updatedAt": 1760000000000 }
```

```json
{
  "sessionId": "session-a",
  "type": "summary",
  "compactionId": "cmp-1",
  "status": "in_progress",
  "summary": [{ "type": "text", "text": "Summary of the earlier work..." }],
  "shadowedRange": { "start": 2, "end": 18 },
  "shadowedSeqs": [2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18],
  "shadowedTokenCount": 12345,
  "provider": "deepseek-official",
  "model": "deepseek-v4-flash",
  "maxTokens": 2048,
  "usage": { "inputTokens": 1000, "outputTokens": 200 },
  "seq": 21,
  "time": 1760000000000
}
```

```json
{ "sessionId": "session-a", "type": "end", "compactionId": "cmp-1", "status": "completed",
  "turn": 3, "seq": 22, "time": 1760000001000, "updatedAt": 1760000001000 }
```

```json
{ "sessionId": "session-a", "type": "end", "compactionId": "cmp-1", "status": "failed",
  "turn": 3, "error": "optional message", "seq": 22, "time": 1760000001000, "updatedAt": 1760000001000 }
```

```json
{ "sessionId": "session-a", "type": "prune", "status": "completed",
  "shadowedRange": { "start": 2, "end": 5 }, "shadowedSeqs": [2, 3, 4, 5],
  "shadowedTokenCount": 300, "seq": 30, "time": 1760000002000 }
```

Status mapping: `start` -> `in_progress`; `summary` -> `in_progress`;
`end` without `error` -> `completed`; `end` with an error string matching
`/cancel|abort/i` -> `cancelled`, otherwise `failed` (error included);
`prune` (model-free variant, no `compactionId`) -> `completed`. Semantics from
DSH: `compaction/start` opens the lock (`turn: null` for a standalone manual
compaction, otherwise the enclosing turn); `compaction/summary` is log-only
and immediately followed by the surface replacement `user/message` carrying
the summary; `compaction/end` closes the lock; `compaction/prune` is paired
with its replacement. The exact durable events also arrive verbatim via
`session/event`. When no compaction exists (or for unrelated sessions/events),
the plugin emits nothing and stays silent.

**Notification `compaction/summaryChunk`** (channel `"compaction"`): live
summary token deltas observed from the `llm/stream` waterfall while a
`compaction/start` transaction is active for that session. The plugin wraps
the returned stream without changing chunks/order/errors and emits only
`text-delta` chunks:

```json
{ "sessionId": "session-a", "compactionId": "cmp-1", "index": 0, "text": "Sum", "time": 1760000000500 }
```

`index` is a dense zero-based counter of emitted chunk notifications within
that stream. Non-compaction `llm/stream` calls and streams without an active
compaction pass through untouched. If DSH changes the `llm/stream` waterfall
signature or a compaction engine streams without `purpose: "compaction"`,
chunk notifications are absent/partial; durable `compaction/summary` still
arrives.

**`compaction.summary`** (`compaction/summary` alias) — request
`{ "sessionId": "session-a", "compactionId"?: "cmp-1" }`. Result (latest
matching compaction by transaction start order, or exact `compactionId` when
supplied; active or finished):

```json
{
  "sessionId": "session-a",
  "active": false,
  "compactionId": "cmp-1",
  "status": "completed",
  "summary": [{ "type": "text", "text": "Summary..." }],
  "shadowedRange": { "start": 2, "end": 18 },
  "shadowedSeqs": [2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18],
  "shadowedTokenCount": 12345,
  "provider": "deepseek-official",
  "model": "deepseek-v4-flash",
  "maxTokens": 2048,
  "usage": { "inputTokens": 1000, "outputTokens": 200 },
  "seq": 21,
  "startedAt": 1760000000000,
  "endedAt": 1760000001000,
  "lastError": "optional message"
}
```

`turn`, `sourceCommandId`, `status`, `summary` (empty array before a summary
event), `startedAt`/`endedAt`, and `lastError` are included when known; `seq`
is the summary seq, else end seq, else start seq. If no compaction exists on
the session, or a supplied `compactionId` matches no transaction, the result
is exactly `{ "sessionId": "...", "active": false, "compactionId": null }`.
Cold-safe via live Session snapshot or `ctx.sessionQuery.readSession`/
`observeSession`; validation errors are `-32602`, missing Session `-32005`
`SESSION_NOT_FOUND`, unavailable read source `-32003`
(`services: ["sessionQuery"]`). The session log is authoritative; malformed
compaction events are ignored.

### 7.6 Session metadata, title, rename, list, transcript (`sessions`, P1, ready)

DSH pieces: `ctx.sessions` (`get`, `list`, `flush`), `ctx.agents`,
`ctx.sessionQuery` (`listSessions`, `readSession`, `observeSession`,
`readSurface`, `readTitleSnapshots`/`readTitle`), `ctx.sessionTitle` (`get`,
`rename`), `ctx.sessionProjections` (`snapshot` values `title`, subagent
projections), `ctx.workspaceRegistry.archivedSessionIds` (optional), durable
`session/title` events, Cordis `session/created` / `session/disposed` /
`session/flush` and `agent/created` / `agent/disposed` / `agent/status` /
`agent/error`. Manifest: `state: "ready"`, `services: ["sessions",
"sessionQuery", "sessionTitle"]`, methods `sessions.list`,
`sessions.metadata`, `sessions.rename`, `sessions.transcript`,
`sessions/updated`. Slash/singular aliases `sessions/list`, `session/list`,
`sessions/metadata`, `session/metadata`, `sessions/rename`,
`session/rename`, `sessions/transcript`, `session/transcript` are accepted.
`session/fork`, `session/cancel`, and ACP-level rewind are **not implemented**
in this batch; sideband fork/rewind/fork-session is implemented separately as
`sessions.cut` with the `session-cut` feature (§7.12).

**SessionSummary** (used by list, metadata, resync, and notifications):

```json
{
  "sessionId": "session-a",
  "title": "Fix the build",
  "titleSnapshot": {
    "title": "Fix the build",
    "messageSeqs": [1],
    "source": { "kind": "provider", "provider": "first-prompt",
      "model": { "provider": "deepseek-official", "model": "deepseek-v4-flash" } },
    "eventSeq": 5,
    "updatedAt": 1760000000100
  },
  "createdAt": 1760000000000,
  "updatedAt": 1760000005000,
  "cwd": "/work",
  "parentSessionId": "session-root",
  "origin": "subagent",
  "live": true,
  "running": false,
  "blank": false,
  "agentAvailable": true,
  "archived": false,
  "seq": 42
}
```

- `title` is `string | null`: live `ctx.sessionTitle.get(session)` first,
  else fold of the latest durable `session/title` event, else projection
  `title`; `titleSnapshot` is the full snapshot or `null`. `updatedAt` is the
  maximum of `header.createdAt`, last durable event time, and
  `titleSnapshot.updatedAt`. `blank` is true only when the log has no
  `user/message` event (`assistant/message`-only/cold sessions can be blank).
- `live` is true for a live Session (store/Agent), `running` is true only for
  a live Agent with `status === "running"`, `agentAvailable` is true only
  when `ctx.agents.get(sessionId)` resolves. `cwd`, `parentSessionId`
  (`header.parentSession`), `origin` (only `"subagent"`), `isSeeded`,
  `delegationDepth`, `agentPreset` are copied when present. `archived` is
  included only when `ctx.workspaceRegistry.archivedSessionIds` is readable.
  `seq` is the last durable event seq when known.

**`sessions.list`** (`sessions/list`, `session/list` aliases) — request
`{ "cursor"?: string, "cwd"?: string, "includeSubagents"?: boolean }`.
Result: `{ "sessions": [SessionSummary, ...] }` sorted by `updatedAt` desc
then `createdAt` desc. `includeSubagents` defaults `false` (subagent-origin
sessions excluded); `cwd` filters exact header `cwd`; `cursor` is accepted
for forward compatibility but pagination/`nextCursor` is not implemented yet
(one complete page returned). Reads live Sessions directly and cold Sessions
through `ctx.sessionQuery` (live `listSessions` + `observeSession` with
`projectionMode: "none"`, falling back to `readSession` when `observeSession`
is absent, no Agent resume). Cold reads use bounded concurrency (8; logs of
512 KiB or larger use a 2-at-a-time memory-limited sub-pool), preserving
discovery/filter order and deterministic `updatedAt`/`createdAt` sort.
Concurrent identical `sessions.list`/`sessions.metadata` calls single-flight
onto one pass. Cold summaries are cached per session and validated against
`sessionPersistence.identity`/`revision` when available, invalidated by
durable `session/event` (including `session/title`), `session/created`,
`session/disposed`, and `session/flush`, with `archived` re-stamped from the
current registry on every read; failed/corrupt reads are not cached. The exact
SessionSummary fields and `updatedAt` max-of-createdAt/last-event/title and
`blank` semantics above are unchanged. Unreadable/corrupt rows still surface
header-only facts best effort. Requires a live store or `ctx.sessionQuery`;
neither -> `-32003` (`services: ["sessions", "sessionQuery"]`).

**`sessions.metadata`** (`sessions/metadata` alias) — request
`{ "sessionIds"?: ["session-a", ...] }` (`sessionId` singular also accepted as
a one-element selection). Result: `{ "sessions": [SessionSummary, ...] }`.
With explicit ids, preserves input order and reports a missing id as
`-32005` `data.code = "SESSION_NOT_FOUND"`; with no selection, returns all
logical sessions (including subagents) sorted newest first. Requires storage
as above; absent -> `-32003`.

**`session/metadata`** — request `{ "sessionId": "session-a" }`. Detailed
single-session result:

```json
{
  "sessionId": "session-a",
  "header": { "version": 4, "id": "session-a", "createdAt": 1760000000000, "cwd": "/work", "isSeeded": false },
  "title": { "title": "Fix the build", "messageSeqs": [1],
    "source": { "kind": "provider", "provider": "first-prompt" }, "eventSeq": 5, "updatedAt": 1760000000100 },
  "live": true,
  "liveAgent": true,
  "agentAvailable": true,
  "running": false,
  "blank": false,
  "updatedAt": 1760000005000,
  "cwd": "/work",
  "parentSessionId": "session-root",
  "origin": "subagent",
  "archived": false,
  "seq": 42,
  "model": { "provider": "deepseek-official", "model": "deepseek-v4-flash", "reasoningEffort": "medium" },
  "permissions": { "current": "workspace-write", "sandbox": "workspace-write", "approval": "ask" },
  "queue": { "nextTurn": [], "nextStep": [] },
  "summary": { /* SessionSummary */ }
}
```

`title` is the title snapshot or `null`; `model` comes from the latest
`request/header` config when present; `permissions` is best-effort from
`permissionPresets`/durable events for a live Session; `queue` is present
only when live `agent.inbox.nextTurn`/`nextStep` arrays exist. Optional
fields are omitted when unavailable. Cold-safe; missing Session ->
`-32005` `SESSION_NOT_FOUND`; no storage -> `-32003`
(`services: ["sessionQuery"]`).

**`sessions.rename`** (`sessions/rename`, `session/rename` aliases) — request
`{ "sessionId": "session-a", "title": "New title" }`. Result:

```json
{
  "sessionId": "session-a",
  "title": "New title",
  "seq": 42,
  "metadata": { /* resulting SessionSummary */ }
}
```

Requires `ctx.sessionTitle.rename(session, title)` and the Session to be live
in `ctx.agents`/`ctx.sessions` (renames append a durable `session/title` event
with `source: { "kind": "user" }` and pin the title so automatic generation
stops). Whitespace-only or normalize-empty title -> `-32602` with
`data.code = "SESSION_TITLE_INVALID"` (DSH `SessionTitleInvalidError` maps the
same); non-live Session -> `-32005` `data.code = "SESSION_NOT_LIVE"`; missing
`ctx.sessionTitle`/`rename` -> `-32003` (`services: ["sessionTitle"]`). The
appended `session/title` event flows through `session/event` and produces
`sessions/updated` (`kind: "title"`); clients must not require a second
rename-specific notification. Other DSH rename failures map to `-32603` with
`data.code` when available.

**`sessions.transcript`** (`sessions/transcript`, `session/transcript`
aliases) — request:

```json
{
  "sessionId": "session-a",
  "view": "log",
  "afterSeq": 0,
  "beforeSeq": 50,
  "throughSeq": 49,
  "maxMessages": 100
}
```

Result:

```json
{
  "sessionId": "session-a",
  "header": { "version": 4, "id": "session-a", "createdAt": 1760000000000, "cwd": "/work", "isSeeded": false },
  "cursor": 49,
  "inheritedEventCount": 0,
  "live": false,
  "events": [ /* SessionEvent envelopes in ascending seq order */ ],
  "hasMore": false
}
```

- `view`: `"log"` (default) returns raw durable log events from the live
  Session snapshot or cold-safe `ctx.sessionQuery.readSession`/
  `observeSession`; `"surface"` uses `ctx.sessionQuery.readSurface` and
  returns current surface events with `capturedThroughSeq` as `cursor`
  (requires `sessionQuery`).
- `afterSeq` is an exclusive lower bound; `beforeSeq` is an exclusive upper
  bound for backward pages; `throughSeq` is an inclusive upper cut. Invalid
  non-integer/negative bounds or other views -> `-32602`.
- `maxMessages` is a positive event-count page limit in this implementation
  (not strictly DSH message-aligned paging): with `afterSeq` it keeps the
  earliest page after the bound (forward catch-up), otherwise it keeps the
  newest page; `hasMore` is true only when that limit truncated the result.
  `cursor` is the last returned event seq, else the bound/snapshot cursor.
- Cold-safe (does not resume or mutate a Session). Missing Session ->
  `-32005` `SESSION_NOT_FOUND`; no live/query source -> `-32003`
  (`services: ["sessionQuery"]`).

**Notification `sessions/updated`** (channel `"session-meta"`), routed to the
session id and, for subagent children, the parent/root session ids. Union
mapped from `session/created`, `session/disposed`, `agent/created`,
`agent/disposed`, `agent/status`, `agent/error`, `session/title`, and
`session/flush`:

```json
{ "kind": "created", "sessionId": "session-a", "session": { /* SessionSummary */ } }
{ "kind": "disposed", "sessionId": "session-a" }
{ "kind": "status", "sessionId": "session-a", "running": true, "liveAgent": true,
  "session": { /* SessionSummary */ } }
{ "kind": "title", "sessionId": "session-a", "title": "Fix the build", "seq": 5,
  "source": { "kind": "user" }, "updatedAt": 1760000000100, "session": { /* SessionSummary */ } }
{ "kind": "error", "sessionId": "session-a", "message": "provider failure",
  "session": { /* SessionSummary */ } }
{ "kind": "flushed", "sessionId": "session-a", "seq": 42,
  "session": { /* SessionSummary */ } }
```

- `kind: "status"` also carries raw `source` (`agent/created`,
  `agent/disposed`, `agent/status`) for subagent tracking on `subagents/update`;
  session-meta status events omit `source`. `liveAgent` is true for live
  Agent status/created events and false for disposal.
- `title` may be absent before the first title; title events are the durable
  source of truth (`session/event`) and also emit `sessions/updated`.
  Child session title events additionally update the tracked subagent patch.
- `session/flush` is observed synchronously (the observer returns undefined and
  never delays or vetoes the awaited DSH flush); `kind: "flushed"` reports the
  current cursor. No synthetic disposable/rename notifications are fabricated.

### 7.7 Queue and steer (`queue`, P2, ready)

DSH pieces used (0.2.2-rc.5): live Agent `agent.inbox` (`nextTurn`, `nextStep`,
`replace(messageId, newMessage)`, `remove(messageId)`, `clear()`, `splice`),
`agent.followup(message)`, `agent.steer(message)`, `agent.status`, optional
`ctx.attachments.admitPromptContent(parts)` for images, optional
`ctx.fileUploads.retirePrompt(agent, requestId)` on remove, optional
`ctx.llm.resolveModelInfo(provider, model)` for image capability checks,
durable session event `agent/inbox/spliced` (`{target, start, removedCount?,
inserted, outcome?}`), and live Cordis events `agent/inbox/inserted` /
`claimed` / `discarded` (`{agent, message, turn?}`). Manifest:
`state: "ready"`, `services: ["agents", "attachments"]`, methods `queue.list`,
`queue.submit`, `queue.update`, `queue.clear`, `queue/updated`. The manifest's
`servicesAvailable` requires both `agents` and `attachments` to resolve; text
queue operations work without `attachments`, and image submission returns
`-32003` with `services: ["attachments"]`.

Prompt content parts (DSH `PromptContentPart` union):

```json
{ "type": "text", "text": "Also fix the lint errors." }
```

```json
{ "type": "image", "mediaType": "image/png", "data": "<base64>", "name": "shot.png" }
```

`content` may be an array of these parts or a string shorthand (treated as one
text part). A `file` receipt part is rejected with `-32602`
(`UNSUPPORTED_CONTENT_PART`); unknown parts are rejected the same way. Parts
must include non-whitespace text or an image. Image parts are admitted through
`ctx.attachments.admitPromptContent()` before the message is created, producing
durable DSH `ImageBlock` content `{ "type": "image", "attachment": { ... } }`.
If `ctx.llm.resolveModelInfo` is available, the current model's
`inputModalities` is checked first; a text-only model returns `-32602` with
`data.code = "MODEL_DOES_NOT_SUPPORT_IMAGES"`.

Normalized **QueuedItem**:

```json
{
  "id": "msg_uuid",
  "placement": "queued",
  "mode": "queue",
  "rpcId": "req-1",
  "source": { "kind": "user" },
  "internal": false,
  "ordinal": 0,
  "createdAt": 1760000000000,
  "content": [{ "type": "text", "text": "Also fix the lint errors." }],
  "summary": {
    "text": "Also fix the lint errors.",
    "attachments": [],
    "blockTypes": ["text"]
  }
}
```

- `placement` maps DSH inbox state: `nextTurn` -> `"queued"`; `nextStep`
  with a user-facing source (`source.kind` is `"user"` or `"retry"`) ->
  `"steering"`; other `nextStep` messages (internal context/notices) ->
  `"context"`.
- `source` is the normalized message source `{ "kind": string, "form"?: string }`
  copied from the DSH `UserMessage` (for example
  `{ "kind": "plan-mode", "form": "notice" }`). It is omitted when the message
  has no source kind (legacy snapshots).
- `internal` is `true` for non-user-facing items. The classification rule is:
  **user-facing** iff `source.kind` is `"user"` or `"retry"`; every other
  source kind (including `"plan-mode"` notices, injected context, and unknown
  or missing sources) is **internal**. Internal items remain in the snapshot
  and reach the model, but user queue UI counts/lists and controls must ignore
  them. The field is always emitted by this plugin; an older snapshot without
  it is treated as `false` and still hidden if its placement is `"context"`
  or its source kind is not user-facing.
- `mode` is the derived convenience value: `"queued" -> "queue"`,
  `"steering" -> "steer"`, `"context" -> "context"`.
- `rpcId` is present when the message source is a user prompt with `rpcId`.
- `ordinal` is zero-based in delivery order (`nextTurn` items first, then
  `nextStep` items).
- `createdAt` is the observation timestamp of the durable
  `agent/inbox/spliced` insertion (`event.time`) or live insertion time; it is
  omitted when neither the session log nor live events exposed the insertion
  time (DSH `UserMessage` itself carries no timestamp).
- `content` is the detached message content array. `summary.text` concatenates
  text blocks; `summary.attachments` lists image/file metadata (`type`,
  `attachmentId?`, `mediaType?`, `name?`, `bytes?`, `width?`, `height?`)
  without image bytes; `summary.blockTypes` lists block types in order.

**`queue.list`** (`queue/list` alias) — request `{ "sessionId": "session-a" }`.
Requires a live Agent (`ctx.agents.get`); result is a `QueueSnapshot`:

```json
{
  "sessionId": "session-a",
  "running": false,
  "nextTurn": [QueuedItem, ...],
  "nextStep": [QueuedItem, ...],
  "items": [QueuedItem, ...]
}
```

`items` is `[...nextTurn, ...nextStep]` in delivery order, including internal
items with `source`/`internal` metadata so clients can distinguish them. A
missing/non-live session returns `-32005` (`SESSION_NOT_LIVE`); missing
`ctx.agents` returns `-32003` (`FEATURE_UNAVAILABLE`, `services: ["agents"]`).

**`queue.submit`** (`queue/submit` alias; abortable via `$/cancel_request`) —
request:

```json
{
  "sessionId": "session-a",
  "requestId": "req-1",
  "mode": "queue",
  "content": [{ "type": "text", "text": "Also fix the lint errors." }],
  "clientTimeZone": "Asia/Shanghai"
}
```

`mode` defaults to `"queue"` and must be `"queue"` or `"steer"`. The handler
constructs an immutable DSH `UserMessage`
`{ id: randomUUID(), role: "user", content, source: { kind: "user", rpcId,
clientTimeZone? } }` and calls `agent.followup(message)` for `"queue"` or
`agent.steer(message)` for `"steer"`. `requestId` is optional; when omitted the
sideband generates `sideband-<base36-time>-<hex>`. `clientTimeZone` is
canonicalized with the same UTC / IANA `Area/Location` rules as DSH
`canonicalClientTimeZone`; invalid values return `-32602`
(`SESSION_INVALID_TIME_ZONE`). `requestId` is idempotent: a retry whose
`rpcId` already appears in local tracking, durable `agent/inbox/spliced`
insertions, or `user/message` records returns the existing `itemId` with
`"duplicate": true` without re-enqueueing.

Result:

```json
{
  "accepted": true,
  "sessionId": "session-a",
  "requestId": "req-1",
  "itemId": "<message id>",
  "mode": "queue",
  "clientTimeZone": "Asia/Shanghai",
  "queue": { "sessionId": "session-a", "running": false, "nextTurn": [ ... ], "nextStep": [ ... ], "items": [ ... ] }
}
```

`queue` is the snapshot after the mutation (omitted only if the Agent has no
readable inbox). Empty `content: []` (failed-session continuation) is **not
implemented**; it returns `-32602` with `data.code = "CONTINUATION_UNSUPPORTED"`.
Whitespace-only content and malformed parts return `-32602` (`INVALID_PARAMS`
or `UNSUPPORTED_CONTENT_PART`). Non-live session -> `-32005`
(`SESSION_NOT_LIVE`); subagent-origin session (`header.origin === "subagent"`)
-> `-32007` (`SUBAGENT_OWNED`; use `subagents.prompt`); missing `ctx.agents`
-> `-32003` (`services: ["agents"]`); missing image admission service ->
`-32003` (`services: ["attachments"]`). Cancellation before admission/enqueue
settles with `-32006` (`CANCELLED`); an aborted image admission is abandoned
and never enqueued. Image admission and enqueue are serialized per session.

**`queue.update`** (`queue/update` alias) — request:

```json
{ "sessionId": "session-a", "itemId": "msg_uuid", "action": { "kind": "edit", "content": [{ "type": "text", "text": "Revised." }] } }
```

`action` union:

```json
{ "kind": "edit", "content": [{ "type": "text", "text": "non-whitespace replacement" }] }
{ "kind": "remove" }
{ "kind": "steer" }
```

Result:

```json
{ "accepted": true, "sessionId": "session-a", "itemId": "msg_uuid", "action": "edit", "queue": { ...QueueSnapshot... } }
```

The handler mirrors DSH `updateQueue` against the live Agent inbox:

- `edit`: validates text-only non-whitespace content (`content` may be a string
  shorthand), then `inbox.replace(itemId, freezeMessage({...message, content}))`,
  preserving the message id, source/`rpcId`, and placement. Non-text parts ->
  `-32602` (`QUEUE_EDIT_NON_TEXT`); empty/whitespace -> `-32602`
  (`INVALID_PARAMS`).
- `remove`: `inbox.remove(itemId)`; if the removed message has a user `rpcId`,
  `ctx.fileUploads.retirePrompt(agent, rpcId)` is called best effort.
- `steer`: allowed only for a `nextTurn` item while `agent.status === "running"`;
  otherwise `-32007` (`STEER_UNAVAILABLE`, with `itemId`). Calls
  `inbox.remove(itemId)` then `agent.steer(message)` (same message identity,
  now `nextStep` / `"steering"` placement).
- Targeting an internal item (`internal: true` / non-user source, such as a
  plan-mode notice or injected context) is refused with `-32007`
  (`QUEUE_ITEM_INTERNAL`, with `sessionId`/`itemId`) and performs no mutation
  for any action (`edit`, `remove`, `steer`).
- Missing item -> `-32005` (`QUEUE_ITEM_NOT_FOUND`, with `sessionId`/`itemId`);
  non-live session -> `-32005` (`SESSION_NOT_LIVE`); subagent-owned session ->
  `-32007` (`SUBAGENT_OWNED`); missing `agents` service -> `-32003`.
  `inbox.replace`/`remove` returning `false` on a race is reported as
  `QUEUE_ITEM_NOT_FOUND`.

**`queue.clear`** (`queue/clear`, `queue.cancel`, `queue/cancel` aliases) —
request `{ "sessionId": "session-a" }`. Clears only **user-facing** pending
prompts (`source.kind` is `"user"` or `"retry"`), preserving internal/context
notices such as plan-mode narration. When internal items are present it removes
each user-facing message id via `agent.inbox.remove(messageId)` and **must
not** call `inbox.clear()` (so notices stay in the inbox for the model). When
only user-facing items are pending it uses `inbox.clear()` if available,
falling back to per-item `inbox.remove`. It returns:

```json
{ "accepted": true, "sessionId": "session-a", "cleared": 2, "queue": { ...QueueSnapshot... } }
```

`cleared` is the number of user-facing items actually removed (0 when only
internal notices remain). The returned `queue` snapshot still includes the
preserved internal items with their `source`/`internal` metadata. If the inbox
mutation API needed (`inbox.clear`/`inbox.remove`) is unavailable the request
returns `-32003` (`FEATURE_UNAVAILABLE`, `services: ["agents"]`). Active-turn
cancellation (preserving or dropping the inbox) is **not** part of this P2
slice; `session/cancel` remains planned. Subagent-owned sessions are rejected
with `SUBAGENT_OWNED`.

**Notification `queue/updated`** (channel `"queue"`): complete replacement
`QueueSnapshot` (read from the live Agent's inbox), emitted for durable
`agent/inbox/spliced` session events (`seq` set to the event seq), and for live
`agent/inbox/inserted`, `agent/inbox/claimed`, and `agent/inbox/discarded`
events (`seq` omitted unless a durable event supplied it). Identical snapshots
are deduplicated (session event + live event + explicit post-RPC publish yield
one notification):

```json
{
  "sessionId": "session-a",
  "running": false,
  "nextTurn": [QueuedItem, ...],
  "nextStep": [QueuedItem, ...],
  "items": [QueuedItem, ...],
  "seq": 33
}
```

`seq` is present when the update came from a durable session event. Durable
`agent/inbox/spliced` events also arrive via `session/event`; clients reconcile
by item id/ordinal and on reconnect re-read `queue.list`. Queue state is not
included in `resync` snapshot channels.

### 7.8 Jobs / background processes (`jobs`, ready read/control foundation)

DSH pieces: optional `ctx.jobs` (`JobRegistry`: `list(caller?)`,
`get(id, caller?)`, `readAt(id, from, caller?)`, `kill(id, caller?, reason?)`,
`events.subscribe(filter, listener)`), and durable `job/registered` /
`job/settled` session events. Manifest: `state: "ready"`,
`services: ["jobs"]`, methods `jobs.list`, `jobs.get`, `jobs.output`,
`jobs.kill`, `jobs/event`. Slash aliases `jobs/list`, `jobs/status` (for
`get`), `jobs/output`, `jobs/kill` are accepted. When `ctx.jobs` is absent the
manifest reports `servicesAvailable: false` and every method returns `-32003`
with `data: { "code": "FEATURE_UNAVAILABLE", "services": ["jobs"] }`.

Owner fencing: pass `sessionId` as `caller` when the request addresses one
Session; owned jobs are visible only to that owner, unowned jobs to every
caller. When `sessionId` is omitted, `jobs.list` aggregates unowned jobs plus
jobs visible to live Sessions (via `ctx.agents.list` / `ctx.sessions.list`),
and `jobs.get` / `jobs.output` / `jobs.kill` resolve the owning live Session
as caller. Use `readAt`, **never** `read`, so observing output does not
advance the model's consuming cursor. Unknown or foreign jobs map DSH
`JOB_NOT_FOUND` / `JOB_FOREIGN_SESSION` / `JOB_OWNER_NOT_LIVE` to `-32005`
with the DSH code in `error.data.code` and `jobId`.

`JobView`:

```json
{
  "id": "bash-1a2b3c",
  "kind": "bash",
  "label": "npm test",
  "owner": "session-a",
  "outputLimitBytes": 65536,
  "status": "running",
  "progress": "3/10",
  "detail": "optional terminal reason",
  "startedAt": 1760000000000,
  "finishedAt": 1760000005000,
  "output": { "total": 1234, "earliest": 0, "spillPaths": ["/tmp/spill-..."] }
}
```

`status` is `running | stopping | completed | killed | failed`. `owner`,
`progress`, `detail`, `finishedAt`, `outputLimitBytes`, `output.spillPaths`
are optional.

**`jobs.list`** — request `{ "sessionId"?: "session-a" }`. Result:
`{ "jobs": [JobView, ...] }`.

**`jobs.get`** (`jobs/status` alias) — request
`{ "sessionId"?: "session-a", "jobId": "bash-1a2b3c" }`. Result:
`{ "job": JobView }`.

**`jobs.output`** — request
`{ "sessionId"?: "session-a", "jobId": "bash-1a2b3c", "offset"?: 0 }`
(`from` is accepted as an alias for `offset`). Result:

```json
{
  "jobId": "bash-1a2b3c",
  "chunks": [
    { "at": 0, "text": "...", "channel": "stdout" },
    { "at": 12, "text": "...", "channel": "stderr", "gapBefore": true }
  ],
  "next": 4096,
  "lossy": false,
  "job": { /* JobView */ }
}
```

`chunks` are retained ring chunks overlapping `[offset, total)` with absolute
byte offsets `at`; `next` is the resume offset (`total`); `lossy` is true when
`offset` fell below `earliest`; `channel` is `stdout | stderr | log`;
`gapBefore` marks producer/retention loss. `job` is the current projection.
Negative/non-integer offsets return `-32602` with
`data.code = "INVALID_OFFSET"`; unknown or foreign job -> `-32005`.

**`jobs.kill`** — request
`{ "sessionId"?: "session-a", "jobId": "bash-1a2b3c", "reason"?: "user stop" }`.
Result: `{ "result": "requested" | "already-finished" }` (maps DSH
`JobRegistry.kill`). Live job becomes `stopping`; settlement follows through
`jobs/event` and durable `job/settled`.

**Notification `jobs/event`** (channel `"jobs"`), two sources:

1. Live registry events from
   `ctx.jobs.events.subscribe({ owners: "all" }, listener)` (subscribed
   lazily on first jobs request or startup; disposed in `ctx.effect` cleanup):

   ```json
   { "type": "registered", "source": "registry", "job": { /* JobView */ } }
   { "type": "progress", "source": "registry", "job": { /* JobView */ } }
   { "type": "stopping", "source": "registry", "job": { /* JobView */ } }
   { "type": "removed", "source": "registry", "job": { /* JobView */ } }
   { "type": "settled", "source": "registry", "job": { /* JobView */ }, "cause": "producer", "awaited": false }
   { "type": "output", "source": "registry", "jobId": "bash-1a2b3c", "owner": "session-a", "total": 4096 }
   ```

   `cause` is `producer | kill | teardown`; `output` carries only the new
   `total` so clients call `jobs.output` from their cursor. Notifications are
   routed using `job.owner` / `owner` when present (unowned jobs are global to
   `"jobs"` subscribers).

2. Durable `job/registered` / `job/settled` session events (in addition to
   being forwarded verbatim on `session/event`):

   ```json
   { "type": "registered", "source": "session", "sessionId": "session-a", "seq": 12, "time": 1760000000000,
     "data": { /* JobRegisteredData */ } }
   { "type": "settled", "source": "session", "sessionId": "session-a", "seq": 18, "time": 1760000005000,
     "data": { /* JobSettledData */ } }
   ```

The plugin unsubscribes from `ctx.jobs.events` during cleanup and never calls
the consuming `jobs.read` API. If `ctx.jobs` is absent, all methods return
`-32003` and the feature manifest reports `servicesAvailable: false`.

---

### 7.9 Goals (`goals`, P2, ready)

DSH pieces used (0.2.2-rc.5): optional `ctx.goals` (`GoalService`, from
`@deepseek-ai/dsh-goal`): `get(agent)`, `create(agent, { objective,
maxGoalRounds? })`, `edit(agent, ref, { objective?, maxGoalRounds? })`,
`pause(agent, ref)`, `resume(agent, ref)`, `complete(agent, ref)`,
`block(agent, ref, { code, message })`, `clear(agent, ref)`,
`disarm(agent)`. Cordis events `goal/changed` (`{ agent, change:
{ operation, ref, goal? } }`) and `goal/activation-changed` (`{ sessionId,
goal?: { id, revision, activation } }`), durable session event `goal/change`
(snapshot mutation or clear tombstone), and the optional `goal` projection
read through `ctx.sessionProjections.snapshot(session)`. Manifest:
`state: "ready"`, `services: ["goals"]`, methods `goals.get`,
`goals.control`, `goals/update`, `goals/activation`.

**GoalView** (forwarded full DSH `GoalView`; fields preserved):

```json
{
  "id": "goal-uuid",
  "revision": 2,
  "objective": "Ship P2 goals and queue",
  "phase": "active",
  "blockedReason": { "code": "needs-input", "message": "Waiting on user" },
  "maxGoalRounds": 9,
  "roundsStarted": 1,
  "createdAt": 1760000000000,
  "updatedAt": 1760000000500,
  "activation": "armed"
}
```

`phase` is `active | paused | blocked | complete`; `blockedReason` is present
only while blocked; `activation` is `armed | disarmed` and is process-local
(activation changes do not increment `revision`). A clear removes the current
goal (`goal: null`) while retaining a durable tombstone ref.

**`goals.get`** (`goals/get`, legacy `goals/state` aliases) — request
`{ "sessionId": "session-a" }`. Requires a live Agent (`ctx.agents.get`)
exactly as DSH `GoalService.get(agent)` does, and `ctx.goals.get`. Result:

```json
{ "sessionId": "session-a", "goal": GoalView, "seq": 12 }
```

`goal` is `null` when no goal is current; `seq` is present when the sideband
previously observed a durable `goal/change` for that goal state. The response
is updated into the sideband's per-session view cache (no notification is
emitted by a read). Errors: `-32602` missing `sessionId`, `-32005`
`SESSION_NOT_LIVE` when the Agent is not live, `-32005` with
`data.code = "GOAL_AGENT_NOT_LIVE"` when DSH rejects the Agent identity,
`-32003` `FEATURE_UNAVAILABLE` (`services: ["goals"]`) when `ctx.goals` is
absent.

**`goals.control`** (`goals/control` alias) — request:

```json
{
  "sessionId": "session-a",
  "action": "create",
  "objective": "Ship P2 goals and queue",
  "maxGoalRounds": 9
}
```

`action` is one of `create | edit | pause | resume | complete | block | clear
| disarm`. Action-specific fields map 1:1 to native `ctx.goals` calls:

| `action` | Required fields | Native call |
|---|---|---|
| `create` | `objective`, optional `maxGoalRounds` | `create(agent, { objective, maxGoalRounds? })` |
| `edit` | `ref { id, revision }`, at least one of `objective`/`maxGoalRounds` | `edit(agent, ref, { objective?, maxGoalRounds? })` |
| `pause` | `ref { id, revision }` | `pause(agent, ref)` |
| `resume` | `ref { id, revision }` | `resume(agent, ref)` |
| `complete` | `ref { id, revision }` | `complete(agent, ref)` |
| `block` | `ref { id, revision }`, `reason { code, message }` | `block(agent, ref, reason)` |
| `clear` | `ref { id, revision }` | `clear(agent, ref)` (returns tombstone `GoalRef`) |
| `disarm` | none | `disarm(agent)` (returns `GoalView \| undefined`) |

`ref` is the DSH compare-and-set `GoalRef`; malformed/missing `ref` returns
`-32602` (`INVALID_PARAMS`, `field: "ref"`). Semantic validation (empty
objective, invalid max rounds, invalid block reason, empty edit) is left to DSH
so its stable `GOAL_*` codes are returned. Result:

```json
{
  "sessionId": "session-a",
  "action": "edit",
  "goal": GoalView,
  "ref": { "id": "goal-uuid", "revision": 3 },
  "seq": 14
}
```

For `clear`, `goal` is `null` and `ref` is the cleared tombstone
`{ id, revision: previous + 1 }`. For `disarm` with no current goal, `goal` is
`null` and `ref` is omitted. `seq` is present when the sideband has observed
the durable event for that state. The handler also publishes a deduplicated
`goals/update` when no native event already published it (e.g. a mock or
`disarm` without a durable `goal/change`).

**Error mapping** (DSH `GoalError.code` -> JSON-RPC code / `data.code`):

| DSH code | RPC code | `data.code` |
|---|---|---|
| `GOAL_AGENT_NOT_LIVE` | `-32005` | `GOAL_AGENT_NOT_LIVE` |
| `GOAL_NOT_FOUND` | `-32005` | `GOAL_NOT_FOUND` |
| `GOAL_ALREADY_EXISTS` | `-32007` | `GOAL_ALREADY_EXISTS` |
| `GOAL_STALE_REVISION` | `-32004` | `GOAL_STALE_REVISION` |
| `GOAL_INVALID_OBJECTIVE` | `-32602` | `GOAL_INVALID_OBJECTIVE` |
| `GOAL_INVALID_MAX_ROUNDS` | `-32602` | `GOAL_INVALID_MAX_ROUNDS` |
| `GOAL_INVALID_BLOCK_REASON` | `-32602` | `GOAL_INVALID_BLOCK_REASON` |
| `GOAL_INVALID_EDIT` | `-32602` | `GOAL_INVALID_EDIT` |
| `GOAL_INVALID_TRANSITION` | `-32007` | `GOAL_INVALID_TRANSITION` |

Unknown `GoalError`s map to `-32007` with the native code preserved; other
failures map to `-32603` with any native code preserved. Missing `ctx.goals`
or a missing native method returns `-32003` with `feature: "goals"`, `services:
["goals"]`. Non-live Agent returns `-32005` (`SESSION_NOT_LIVE`).

**Notification `goals/update`** (channel `"goals"`): emitted from the durable
`goal/change` session event (authoritative, carrying `seq`), from Cordis
`goal/changed`, from activation changes when a full view is resolvable, and
from `goals.control` fallback. Duplicate/racing feeds for the same goal
state (same id, revision, fields, timestamps, activation) are deduplicated by
state fingerprint:

```json
{
  "sessionId": "session-a",
  "goal": GoalView,
  "operation": "edit",
  "ref": { "id": "goal-uuid", "revision": 3 },
  "seq": 14,
  "source": "session/event"
}
```

- `goal` is the full `GoalView`, or `null` for a clear tombstone.
- `operation` is one of `create | edit | pause | resume | complete | block |
  clear | disarm` when known; it is omitted for pure activation updates.
- `ref` is the current `GoalRef` (or cleared tombstone ref).
- `seq` is set when the notification came from (or was reconciled with) a
  durable `goal/change` session event.
- `source` records the feed: `session/event`, `goal/changed`,
  `goal/activation-changed`, or `goals.control`.
- The durable `goal/change` event still arrives verbatim through
  `session/event`.

**Notification `goals/activation`** (channel `"goals"`): emitted verbatim from
Cordis `goal/activation-changed`:

```json
{ "sessionId": "session-a", "goal": { "id": "goal-uuid", "revision": 3, "activation": "disarmed" } }
```

`goal` is omitted when DSH reports no current goal. When the activation change
refers to the current goal and a full view is available (cache, `ctx.goals.get`,
or the `goal` projection fallback), `goals/update` is also emitted with the
updated `activation` (source `goal/activation-changed`), so clients can update
armed/disarmed state without an extra `goals.get`.

**Folding and caveats:** the sideband folds `goal/change` durable data
(`GoalSnapshotChangeMeta` / tombstone) even when `ctx.goals` is not mounted
(notifications still flow), but `goals.get`/`goals.control` always require the
service and return `FEATURE_UNAVAILABLE` when it is absent. Durable folding
infers activation for `create`/`resume` (`armed`) and
`pause`/`complete`/`block` (`disarmed`), preserves the cached value for `edit`,
and uses the live `goal/changed` / `goal/activation-changed` payload when it
arrives. The read-only `goal` projection lacks activation; when used as a
fallback for activation notifications the activation from the event payload is
applied. `goals.get`, `goals.control`, and `/goal` command execution all operate
on a live Agent; cold Sessions are not resumed by the sideband, and `/goal` is
still executed through `commands.execute` (its DSH handler calls `ctx.goals`,
whose events feed these notifications). Goal mutations were mock-tested and
read paths were verified against real DSH; mutation e2e is intentionally not
run without a model/provider because arming a goal can wake the goal-round
driver.

---

### 7.10 Plan mode (`plan`, ready)

DSH pieces used (0.2.2-rc.5): optional `ctx.planMode`
(`PlanModeController` from `@deepseek-ai/dsh-plan-mode`): `get(agent)` returns
`{ active, pending? }` where `pending` is the selected target while a change
awaits the next accepted step; `set(agent, active)` returns `committed`,
`queued`, `cancelled`, or `noop`; the `plan` session projection exposes
`{ active, pending }` (`pending` is true while a selection differs from the
logged state); durable `plan/mode { active }` events; the `/plan` command; and
the `exit_plan_mode` review tool. Manifest: `state: "ready"`,
`services: ["planMode"]`, methods `plan.get`, `plan.set`, `plan/update`.
Channel `"plan"` carries `plan/update`.

Plan state wire shape (both read and notification results use the projection
convention):

```json
{ "sessionId": "session-a", "active": true, "pending": true }
```

`active` is the logged durable mode; `pending` is omitted unless true, and
means a sideband mode change is waiting for the next accepted step (the
effective target is `pending ? !active : active`). The plugin normalizes
`ctx.planMode.get`'s selected-target `pending` field into this shape and also
consults the `plan` projection when available.

**`plan.get`** (`plan/get` alias) — request `{ "sessionId": "session-a" }`.
Requires a live Agent (`ctx.agents.get`) and `ctx.planMode` (or a readable
`plan` projection). Result: `{ "sessionId", "active", "pending"? }`. Reads
update the plugin's dedupe cache without emitting a notification. Errors:
`-32602` missing `sessionId`, `-32005` `SESSION_NOT_LIVE` when the Agent is
not live, `-32003` `FEATURE_UNAVAILABLE` (`services: ["planMode"]`) when the
service is absent.

**`plan.set`** (`plan/set` alias) — request
`{ "sessionId": "session-a", "active": true }`. Requires `ctx.planMode.set`
and a live Agent. Calls native `planMode.set(agent, active)` and returns the
resulting state plus the native outcome when supplied:

```json
{ "sessionId": "session-a", "active": true, "outcome": "committed" }
```

After a native call the plugin coalesces pending plan-mode narration in the
live Agent inbox: it scans `inbox.nextStep`/`inbox.nextTurn` for messages whose
`source.kind === "plan-mode"` (form `"notice"` or omitted) and removes older
duplicates via `inbox.remove(messageId)`, leaving at most the latest notice.
User messages and notices of other source kinds are never removed. Missing
inbox/`remove` APIs or removal failures are skipped gracefully so `plan.set`
still succeeds, and a queued/pending intent (busy turn) with no immediate
notice is unaffected. Plan-mode notices are context to the model, not user
queue items: in queue snapshots they carry `source: { kind: "plan-mode",
form: "notice" }` and `internal: true`, so user queue UI hides them and
`queue.update`/`queue.clear` do not target them.

While a turn is open, a change returns `active` unchanged with
`"pending": true` and `"outcome": "queued"`. Validation errors return `-32602`
(`active` must be a boolean), non-live sessions return `-32005`
`SESSION_NOT_LIVE`, and handler failures return `-32603` with any native
`data.code` preserved. Missing service/method returns `-32003`
`FEATURE_UNAVAILABLE` with `services: ["planMode"]`.

**Notification `plan/update`** (channel `"plan"`):

```json
{ "sessionId": "session-a", "active": true, "pending": true, "seq": 12, "source": "session/event" }
```

- Emitted from durable `plan/mode` session events (`source: "session/event"`,
  carrying `seq`), from `sessionProjections.onEventChanged` for the `plan`
  projection (`source: "projection"`, `seq` of the causing event), from
  `command/run` / `command/done` projection sync, from `plan.set` when no
  durable event already published the state (`source: "plan.set"`), and from
  resync snapshots (`source: "resync"`).
- States are deduplicated per session by `(active, pending)`; the durable
  `plan/mode` event still arrives verbatim through `session/event`.
- `/plan`, `/plan off`, and `/plan <message>` executed through
  `commands.execute` drive the same native controller and therefore produce
  the same events and notifications. `exit_plan_mode` presents its review
  through `userQuestions/request` with `intent.kind = "plan-review"` (§7.2),
  so the TUI uses its native question/approval flow rather than any local
  plan handoff.

**Resync:** the `plan` snapshot channel reports
`channels.plan.states = [{ sessionId, active, pending? }, ...]` for `resync`
and `channels.plan.state` for `session/resync` (best-effort live state, with a
durable `plan/mode` fold fallback), and refreshes the plugin's dedupe cache.
**TUI integration (Crush):** `ACPWorkspace` implements `PlanModeHost`
(`PlanModeAvailable`, cached `PlanModeState`, `SetPlanMode`) over this
feature; it refreshes `plan.get` on connect/reconnect and session switches,
folds `plan/update` notifications, and clears cached state on disconnect or
session deletion. When available, Shift+Tab's plan rung calls `plan.set` (the
next rung leaves with `plan.set false` and lands on YOLO/code) and the mode
badge/editor prompt follow the effective `active`/`pending` target; failures
warn and leave the prior badge/permission unchanged. The palette shows one
"Plan Mode" entry and hides the agent `/plan` row using the preserved
descriptor `definitionId`/`source` (`@deepseek-ai/dsh-plan-mode`), not the
agent name or plain command name; typed `/plan`, `/plan off`, and
`/plan <message>` still execute through `commands.execute`. DSH's native
`exit_plan_mode` review flows through `userQuestions/request`
(`intent.kind = "plan-review"`), so the TUI does not run its local
`CRUSH_PLAN_READY` handoff/sentinel while native plan mode owns the session.
When the sideband plan feature is absent (ACP agents or older servers), the
local Shift+Tab plan mode, agent switch, sentinel handoff, and slash palette
row remain unchanged.

**Caveats:** plan operations require a live Agent; cold Sessions are not
resumed. Pending selections are process-local in DSH and can be lost on
process exit before the next accepted pre-step; clients should reapply them.
Plan mode is guidance, not an execution sandbox.

---

### 7.11 Auxiliary queries: recap and btw (`recap`, `btw`, ready)

DSH pieces used (0.2.2-rc.5): `ctx.llm.stream(GenerateOptions)` from
`@deepseek-ai/dsh-llm` (tool-less, single-answer auxiliary call); live
Agent/Session via `ctx.agents.get`; live Session events
(`snapshotEvents()`/`events`), `deriveMessages()`, `requestHeader()`,
`currentSystemText` derivation, and optional `ctx.agents.withInitiator` for
seeded side-branch attribution. The prompt/parse/activity helpers mirror the
DSH TUI's `/recap` and `/btw` contracts
(`@deepseek-harness-tui/dsh-tui`: `dsh-adapter/recap.js`,
`channel/side-prompts.js`, `dsh-adapter/channel/session-metadata.js`,
`dsh-adapter/sideQuestion.js`, and `components/sidePanel/btw/threads.js`).

Manifest entries:

```json
{
  "recap": {
    "version": 1, "state": "ready", "methods": ["recap.generate"],
    "services": ["llm", "agents"]
  },
  "btw": {
    "version": 1, "state": "ready", "methods": ["btw.ask", "btw.cancel"],
    "services": ["llm", "agents"]
  }
}
```

Both are point-to-point request/response features with **no subscription
channel** and no notifications. `servicesAvailable` requires a mounted `llm`
with a callable `stream` method and a mounted `agents` with a callable `get`
method. Both features are live-Agent only (no cold-session resume).

**Common requirements and errors.** Params are validated before service and
session lookup and return `-32602` with
`data: { code: "INVALID_PARAMS", field }`. Missing required services return
`-32003` with
`data: { code: "FEATURE_UNAVAILABLE", feature: "recap"|"btw", services: [...] }`,
where `services` lists every missing/unusable service in manifest order
(`["llm"]`, `["agents"]`, or `["llm", "agents"]`). An absent or non-live Agent
returns `-32005` with `data: { code: "SESSION_NOT_LIVE", sessionId }`. If a
live session has no resolvable provider/model route, the handler returns
`-32007` with `code: "MODEL_ROUTE_UNAVAILABLE"`. Auxiliary LLM stream failures
return `-32603` with the LLM failure code preserved when available (fallback
`AUX_LLM_FAILED`) and the safe failure message; an empty answer returns
`-32603` with `data: { code: "EMPTY_RESPONSE", feature }` and message
`"No response received"`. Aborted calls return `-32006` with
`data: { code: "CANCELLED" }`.

**No side effects.** Neither method writes session/transcript/history state:
`session.append` is never called, no message is appended or queued, the main
turn is not interrupted or steered, and no helper model tool calls are
possible. Requests pass no `tools`/`toolHistory` fields. The single transient
user message carries a fresh UUID and source `kind` (`dsh-tui-recap` for recap,
`dsh-tui-btw` for btw) and is never persisted.

**LLM request construction.** Both requests match the DSH TUI `llmRequest`
shape: `provider`/`model` come from `session.requestHeader().config`, falling
back to `agent.model.current()` then `agent.options`; when present,
`reasoningEffort`, `temperature`, `maxTokens`, and `stop` are copied from the
request header config; `sessionId` is the live parent session id; and the
request carries the handler's `AbortSignal`. For recap (`includesHistory:
false`) the system text is the legacy string `header.system` when present,
else the last derived `system`-role message text. For btw (`includesHistory:
true`) the derived history itself carries the system message, so no separate
`system` property is added (a legacy `header.system` string is still applied
when no system message is in the history). Stray `system` messages in `btw`
history are passed through as derived.

**Stream assembly.** Chunks are assembled like DSH's `BlockAssembler`: text
deltas and closed text blocks are joined in block order and trimmed; reasoning
deltas/blocks, usage, and tool-call deltas are ignored. A terminal finish with
`kind: "error"` maps to `-32603` (failure code preserved); `kind: "aborted"` or
an abort signal maps to `-32006` `CANCELLED`. Live text deltas are not
forwarded as notifications; callers receive the final result.

**Cancellation.** `$/cancel_request` with the request's JSON-RPC id aborts an
in-flight `recap.generate` or `btw.ask`; closing the connection aborts all of
its in-flight auxiliary requests. `recap` has no separate cancel RPC (use
`$/cancel_request`). `btw.ask` additionally tracks active controllers by
`(sessionId, requestId)` and JSON-RPC id, so `btw.cancel` can abort it.

#### `recap.generate`

Request:

```json
{ "sessionId": "session-a", "force": false }
```

`sessionId` is a required non-empty string; `force`, when present, must be a
boolean. `force` is accepted and ignored because the sideband keeps no recap
cache (clients may cache results). Result:

```json
{ "summary": "Added recap and btw auxiliary queries", "title": "Sideband aux queries" }
```

`title` is omitted when empty/absent. The handler snapshots the live session's
events and collects recent activity with DSH TUI `collectRecentActivity`
semantics:

- Only `user/message` (`data.content`) and `assistant/message`
  (`data.message.content`) contribute; the first non-empty text block (or a
  string payload) is used, trimmed. Tool calls/results, notices, and other
  chrome are skipped.
- Only the last 6 exchanges (last 12 user/assistant entries) are considered.
- Entries are admitted **newest first** against a 6000-character budget
  (`RECAP_RECENT_CHARS`): an entry longer than the remaining budget is sliced
  to that budget; the budget decreases by `text.length + role.length + 2`;
  admission stops once the budget is non-positive. Selected entries are then
  emitted in chronological order as `role: text` lines.
- If no activity remains, the handler returns `-32007` with
  `data: { code: "RECAP_NO_ACTIVITY" }` and message
  `"No recent activity to recap."` without calling `ctx.llm.stream` (clients
  should also tolerate an empty summary defensively).

The activity excerpt is wrapped with `wrapRecapPrompt` (the shared
`RECAP_CONTRACT` asks for one JSON object with string `title` and `summary`
fields). The answer is parsed with `parseRecapResponse`: the outermost JSON
object is extracted tolerantly from stray prose; `summary` must be a
non-empty trimmed string and `title` is optional (omitted when empty). On
missing/invalid JSON or missing summary, the entire trimmed raw response is
returned as `summary` with no `title`.

#### `btw.ask` and `btw.cancel`

`btw.ask` request:

```json
{
  "sessionId": "session-a",
  "question": "Why did the build fail?",
  "requestId": "client-req-1",
  "history": [
    { "question": "Previous side question", "answer": "Previous side answer" }
  ]
}
```

`question` must be a non-empty string (trimmed for the prompt). `requestId`
is an optional non-empty client-generated string. `history` is optional and,
when present, must be an array of objects with string `question` and `answer`
fields. Result:

```json
{ "answer": "The build failed because the test fixture was stale." }
```

Context construction mirrors DSH TUI `sideQuestion`:

1. Snapshot the live session events and compute the open-step tool-call ids
   (`turn/start`, `turn/end`, and `step/end` clear the set;
   `assistant/message` adds `tool-call` block ids; `tool/result` removes
   `data.message.source.callId`).
2. Derive main-session history through `session.deriveMessages()` (falling
   back to durable message events when unavailable). Split out unresolved tool
   calls whose result never entered the derived history: answered ids come
   from tool-role `toolCallId` or legacy `tool-result` blocks; unanswered
   `tool-call` blocks are removed from assistant messages (dropping messages
   left empty), and unresolved calls that are still in the running set are
   reported as `pending` with name and arguments.
3. Select side-thread history with DSH TUI thread budgets: the last 4
   completed pairs by default, a 24,000-character total budget, and a
   per-answer clip of `min(8000, budget/2)` (surrogate-safe ellipsis). Older
   whole pairs are dropped from the oldest end when the window or budget is
   exceeded; the count of omitted completed pairs is recorded. The selected
   pairs and omitted count are wrapped by `sideThreadQuestion` and the result
   (the new question included at the end) is wrapped by the side-question
   prompt, which also lists the pending running tool calls as one-line
   `- name <arguments>` bullets with arguments clipped to 400 code units.
4. Build the request with derived history plus one transient user message
   (`source.kind = "dsh-tui-btw"`) containing the wrapped prompt, with no
   tools. Run the call inside `ctx.agents.withInitiator(sideBranchOf(agent), …)`
   when supported (a seeded side-branch view with a `${sessionId}-btw-…` id
   and `header.parentSession`/`header.isSeeded: true` for initiator-keyed
   consumers); otherwise run directly. The `llm.stream` `sessionId` remains
   the live parent session id. The call is independent of the main turn and
   is safe while the Agent is busy. The trimmed concatenation of text blocks
   is returned as `answer`.

`btw.cancel` request:

```json
{ "sessionId": "session-a", "requestId": "client-req-1" }
```

`sessionId` is required and `requestId` optional (non-empty string when
present). The handler validates params, requires the `btw` services and a
live Agent/session, then aborts every active `btw.ask` for that session whose
`requestId` matches (or every active `btw.ask` for the session when
`requestId` is omitted). Result:

```json
{ "cancelled": true, "count": 1 }
```

`cancelled` is `false` with `count: 0` when nothing matched. Aborted
`btw.ask` calls settle with `-32006` `CANCELLED`. Concurrent `btw.ask` calls
are independent: starting a new side question does not cancel prior ones, and
cancel matching by `requestId` leaves other active requests for the same
session running.

### 7.12 Session cut: fork, rewind, fork-session (`session-cut`, ready)

DSH pieces: live `ctx.sessions` (`get`, `list`, `flush`), `ctx.agents`
(`get`, `create`), `ctx.sessionPersistence` (`stat`/`list` liveness
distinction and durable child storage), optional `ctx.workspaceRegistry`
(`resolveByPath`/`create` + `workspace.attachSession`), optional
`ctx.sessionTitle` (`rename` fallback), `AgentHandle.dispose()`, raw Session
event snapshots (`snapshotEvents()`), and the v4 event types `turn/start`,
`step/start`, `assistant/message`, `tool/call`, `tool/result`, `step/end`,
`turn/end`, `user/message`, `session/title`. Manifest:

```json
{
  "name": "session-cut",
  "version": 1,
  "state": "ready",
  "methods": ["sessions.cut"],
  "services": ["sessions", "agents", "sessionPersistence"],
  "servicesAvailable": true
}
```

`servicesAvailable` checks usable faces: `sessions.get` + `sessions.flush`,
`agents.get` + `agents.create`, and at least one persistence method
(`create`/`open`/`stat`/`list`/`flush`). Ready handlers still return `-32003`
`FEATURE_UNAVAILABLE` with `data: { "code": "FEATURE_UNAVAILABLE", "feature":
"session-cut", "services": [...missing] }` when a required service is absent
or unusable.

**`sessions.cut`** request:

```json
{ "sessionId": "session-a", "messageId": "msg-3", "mode": "fork" }
```

- `sessionId` is required (non-empty string).
- `mode` is required and one of `fork`, `rewind`, `fork-session`.
- `messageId` is required for `fork` and `rewind` and forbidden for
  `fork-session` (`INVALID_PARAMS`, `data.field = "messageId"` when supplied).
  Invalid missing/empty fields return `-32602` `INVALID_PARAMS` with
  `data.field`.

Modes and boundaries (source raw event log, contiguous seq from zero; the
source is never appended to, cancelled, or cleared):

- **`fork`** — find the `user/message` event whose `data.id === messageId`
  with a human source kind (`user`, `retry`, or `visible`; legacy source-less
  messages are accepted; injected kinds such as `plan-mode` are skipped). The
  seed is the source prefix through that event's seq **inclusive**, so the
  selected prompt and everything before it are kept. If the prefix ends
  inside an open turn, the child is closed with child-owned closer events
  (below). `prompt` is not returned.
- **`rewind`** — the same anchor lookup. The boundary is the seq just before
  the selected message's enclosing `turn/start` (`turn/start.seq - 1`); the
  selected turn and everything after it are dropped. A boundary `< 0` is
  rejected with `-32007` `CONFLICT` / `data.code = "REWIND_FIRST_TURN"` (the
  log's first turn). The restored prompt is the first text block of the first
  `user/message` in the dropped turn whose `data.source.kind === "user"`,
  trimmed (DSH TUI `turnUserText` semantics; returned as a non-empty `prompt`
  when available). The child's setup calls `agent.inbox.clear()` so inherited
  pending queue input is dropped. Closed rewind seeds (ending at the prior
  `turn/end`) need no closers.
- **`fork-session`** — whole-session fork: no message anchor and no prompt.
  The boundary is the source log's last event seq (an empty log forks an empty
  seeded child with `inheritedEventCount: 0`). A closed tail needs no closers;
  an idle source whose tail turn is open is closed safely with the same
  child-owned closers, while an open turn/step without a valid numeric marker
  is rejected with `-32007` `CONFLICT` / `data.code = "OPEN_TURN"`.

An idle source session is required. A live Agent with `status === "running"`
returns `-32007` `CONFLICT` with `data.code = "SESSION_BUSY"` and is never
cancelled. A source with an active durable compaction (`compaction/start`
without a matching `compaction/end`) also returns `-32007` `CONFLICT`
`SESSION_BUSY` with `data.reason = "compaction"` and `data.compactionId`.
Unknown live session ids distinguish a persisted cold session (`-32005`
`NOT_FOUND`, `SESSION_NOT_LIVE`, probed through `sessionPersistence.stat`/
`list`/`sessionQuery`) from an unknown id (`-32005`, `SESSION_NOT_FOUND`).

Child creation and lifecycle:

1. Mint a fresh random UUID child id distinct from the source and any live
   session; never reuse the source id.
2. Call `ctx.agents.create({ sessionId: childId, seed, inheritedEventCount:
   seed.length, meta: { cwd: sourceCwd?, parentSession: sourceSessionId,
   isSeeded: true, agentPreset? }, agentOptions: route, setup })`.
   `route` is the source Agent's current model route (`agent.model.current()`,
   falling back to `agent.options` / last `request/header` / `model/selection`,
   preserving `provider`/`model`/`reasoningEffort`). `agentPreset` preserves
   the source's last durable `agent-preset/selected` event or header value
   when observable; the ACP profile has no preset roster, so the plugin does
   not compose roster tool/prompt layers (the header value is preserved only).
3. `setup` calls `agent.model.select(route)` when available, appends closers
   for an open seed tail as child-owned events (seq after the inherited seed
   prefix), calls `agent.inbox.clear()` for `rewind`, and appends a durable
   `session/title` event (`{ title, messageSeqs: [], source: { kind: "user" }
   }`) when a title can be derived (falling back to
   `ctx.sessionTitle.rename` when the live Session cannot append directly;
   title derivation is optional). Derived titles distinguish children:
   `<source title> (fork)` / `<source title> (rewind)` for anchored cuts and
   `Fork: <source title>` for `fork-session`, with `Fork: <id prefix>` /
   `Rewind: <id prefix>` fallbacks when the source has no title.
4. Optional workspace attach (best effort, failures ignored): when
   `ctx.workspaceRegistry` is mounted, resolve or create the workspace for
   `sourceCwd` and call `workspace.attachSession(childId)`.
5. `await ctx.sessions.flush(childSession)` **then** `await
   handle.dispose()`, always disposing in a `finally` even when creation,
   validation, or flush fails. Child errors map to `-32603` with a typed
   `data.code` (preserving an underlying code or `SESSION_CUT_FAILED`). The
   flush barrier materializes the durable log and the subsequent dispose
   releases the child's live Agent/Session so a frontend can ACP
   `session/resume` the child after the result; the source remains live and
   untouched.
6. Sideband `sessions/updated kind: "disposed"` broadcasts for the
   internally-created child are suppressed until dispose completes, so a
   wildcard frontend subscriber does not delete a freshly returned branch row.
   Other child lifecycle/title notifications may be observed; clients should
   reconcile the cut result and ACP resume. Ordinary non-cut session disposal
   still broadcasts normally.

Closers (child-owned setup events; v4 format): the plugin replicates DSH TUI
`closeLiveForkTurn` / `interruptedTurnClosers` semantics without
`@deepseek-ai/*` imports. For an open tail turn it emits conservative error
`tool/result` events for unanswered assistant `tool-call` blocks in assistant
order (`TOOL_OUTCOME_UNKNOWN` with `sourceEventSeqs: [callSeq]` when the
`tool/call` start was recorded, otherwise `TOOL_NOT_STARTED` without source
refs; `surfaceOp: "append"`; `message.id =
interrupted-tool-result-<callId>-<seq>`), then an open `step/end` (if any),
then `turn/end` with `{ turn, reason: { kind: "aborted", reason: { kind:
"user" } } }`. Closer seqs continue the child's live log (after DSH's
inherited `session/end-seed` marker) and timestamps reuse the last event time.
This logic is version-specific to DSH `0.2.2-rc.5` v4 fork-repair semantics
and must be re-verified on upgrades.

Result:

```json
{
  "sessionId": "<new uuid>",
  "parentSessionId": "session-a",
  "title": "Source title (fork)",
  "cwd": "/work",
  "prompt": "Second prompt"
}
```

`title` is present when a title was durably applied, `cwd` when the source
header had one, and `prompt` only for `rewind` when non-empty (the source's
canonical restored prompt text). The source session's events, seq, header,
inbox, and model selection are unchanged; the plugin never calls
`source.append`, `source.cancel`, `source.inbox.clear`, or `source.model.select`.

**Errors:** `-32602` `INVALID_PARAMS` (`data.field`), `-32003`
`FEATURE_UNAVAILABLE` (`feature: "session-cut"`, missing `services`), `-32005`
`SESSION_NOT_FOUND` / `SESSION_NOT_LIVE` / `MESSAGE_NOT_FOUND`, `-32007`
`SESSION_BUSY` / `REWIND_FIRST_TURN` / `OPEN_TURN`, and `-32603` typed internal
failures (`data.code`, e.g. `SESSION_CUT_FAILED`). No sideband channel or
notification is added for this feature.

**Crush frontend usage:** `workspace.ACPWorkspace` requests the optional
`session-cut` feature over the sideband (no channel), reports
`CanCutSession` / `CanForkSession` true only when the ready feature has usable
services (or, for whole-session fork, ACP `session/fork` as fallback), and
calls `sessions.cut` with the caller context. Fork/rewind/fork-session
register the returned child in the local session map/order with the result
title/cwd and no copied parent messages or turn items; loading goes through
`GetSession`/`ListMessages` -> ACP `session/resume` -> sideband transcript
replay. Stored user-message IDs from replay preserve DSH `user/message`
`data.id` (local fallback on missing IDs or tool/message collisions); local
echoes keep their stable UI ID and record a local-to-DSH mapping when the
durable event is deduped. Cached snapshots carry `message_id_version`: old
snapshots without agent-native IDs are refreshed over the sideband when it is
available (falling back to the cache on error), so session-cut anchors match
DSH events. The UI's whole-session Fork Session goes through `SessionForkHost`
instead of gating on ACP's strategy table, so sideband `fork-session` works
when ACP `session/fork` is absent; typed `SESSION_BUSY` / `MESSAGE_NOT_FOUND`
/ `REWIND_FIRST_TURN` / `OPEN_TURN` errors surface as warnings without
switching sessions. Disposed notifications for freshly cut children are
ignored defensively until the child first loads; ordinary disposal is
unchanged.

**Limits:** source sessions must be live (cold persisted sessions are not
resumed or forked in this slice; `session/fork` and `session/cancel` remain
unimplemented); fork/rewind anchors must be human `user/message` ids in the
live raw log; source preset composition is not mounted when no roster exists;
workspace attach and title application are best-effort optional enrichment;
closers target the v4 `0.2.2-rc.5` repair layout. ACP child resume requires
the caller to wait for the `sessions.cut` result (flush + dispose already
completed) before resuming the child id and replaying its transcript over the
sideband.

---

## 8. Lifecycle

### 8.1 Startup

1. Loader applies `cordis.patch.yml`: inserts row
   `acp-completion-sideband` (`name: '@local/dsh-acp-completion'`) and row
   `acp-completion-tool-ask-user` (`name: '@deepseek-ai/dsh-tool-ask-user'`),
   both with `inject: [acpAppStartup]`, leaving `acp`, `acp-app-startup`,
   `hmr`, and all other base/acp-app rows untouched.
2. `dsh --profile acp` parses arguments; `acp-app` calls
   `ctx.provide('acpAppStartup', { accepted: true })` only for an accepted
   invocation. A rejected/`--help` invocation never satisfies the row
   dependencies, so no sideband listener or discovery file is created and
   `ask_user_question` is not registered.
3. Cordis resolves the sideband row's `inject`, imports `index.js`, and calls
   `apply(ctx, config)`. The ask-user row activates its plugin (which injects
   `tools` and `userQuestions`) and registers `ask_user_question` in the
   global tool catalog.
4. `apply` registers one `ctx.effect`:
   - subscribes with `{ global: true }`: `agent/assistant-stream`,
     `session/event`, `subagent/start`, `subagent/end`, `agent/created`,
     `agent/disposed`, `agent/status`, `agent/error`, `session/created`,
     `session/disposed`, `session/flush` (sync observer),
     `llm/stream` (observer waterfall wrapper for compaction summary chunks),
     `commands/change`, `permission-presets/catalog-changed`, the
     `user-questions/request` prepended waterfall answerer, the prepended
     `approval/request` metadata observer that always calls `next()`, and
     `sessionProjections.onEventChanged` (when mounted) for plan projection
     changes;
   - lazily subscribes to `ctx.jobs.events` when `ctx.jobs` is mounted;
   - creates the loopback server (Unix socket or TCP), binds it, sets
     `0600` on the socket, writes the discovery file atomically with `0600`;
   - optional `ctx.get(...)` service lookups are confined to capability
     reporting / per-request handlers and never throw at startup.
5. Listen failures are contained: the effect closes and removes any
   resources it created; there is no stdout/stderr output and no partial
   discovery file. If an automatic Unix path fails, the plugin retries TCP
   on `127.0.0.1:0` before giving up.

### 8.2 Shutdown and cleanup

The single effect disposer (invoked on plugin unload, profile teardown, ACP
connection close, stdin EOF, SIGINT/SIGTERM, or Cordis HMR reload) performs,
idempotently:

1. Cancel/reject every pending user question (with sideband-local
   `UserQuestionError` `ASK_CANCELLED`), clearing pending indexes, timers, and
   abort listeners. Unsubscribe all Cordis listeners (`agent/assistant-stream`,
   `session/event`, `subagent/start`, `subagent/end`, `agent/created`,
   `agent/disposed`, `agent/status`, `agent/error`, `session/created`,
   `session/disposed`, `session/flush`, `llm/stream`, `commands/change`,
   `permission-presets/catalog-changed`, `user-questions/request`,
   `approval/request`), the `sessionProjections.onEventChanged` subscription,
   and the `ctx.jobs.events` subscription.
2. Destroy all client sockets (aborting each connection's in-flight abortable
   requests, including `commands.execute` and `subagents.prompt`, and clearing
   subscriptions).
3. Close the listening server (accepting no new connections) and unlink the
   Unix socket path it owned.
4. Remove the discovery file only if it still contains this process's `pid`
   and `token` (never delete a newer process's discovery file).
5. All question timers, approval observers, job event subscriptions,
   compaction stream wrappers, and in-flight command/subagent-prompt signals
   are owned by the same effect; no work runs after disposal.

### 8.3 Client connect/reconnect/resync

1. **Discover:** read the discovery file (`DSH_SIDEBAND_DISCOVERY` or
   default), or use explicit env/config values. Validate `schemaVersion === 1`
   and `protocolVersion` supported by the client; check `transport`.
2. **Connect:** open the Unix socket or TCP connection; set read/write
   deadlines or heartbeat timeout appropriate to the client. Keep the
   request deadline separate from `commands.execute` (see §3.6): compaction
   can legitimately outlast short control/refresh timeouts.
3. **Authenticate + negotiate:** send `initialize` with the bearer token,
   protocol version `1`, and `requestedFeatures`. On `-32001`/`-32002` the
   server closes; re-read discovery (token/socket can change on restart) and
   retry with backoff. On success, record `negotiatedFeatures`; do not call
   methods for features omitted/planned.
4. **Subscribe:** send `subscribe` with session filter and channels. The
   result's `subscriptionId` scopes notifications on this connection; `cursors`
   is advisory only.
5. **Resync (basic snapshot):** discard live assistant-stream drafts and call
   `resync` with optional `sessions`/`channels` for current subagent,
   compaction, and session metadata snapshots, and/or `session/resync` with
   `sessionId` and optional `afterSeq` for a per-session metadata/event
   snapshot. Plan state is included in the `plan` resync channel; reconcile
   goals and queue separately with `goals.get` and `queue.list` for rendered
   sessions (neither is part of `resync` channels).
   Set the cursor to `result.cursor` (or `cursors[sessionId]`), and process
   subsequent notifications with `event.seq > cursor`. Deduplicate durable
   events by `(sessionId, seq)`. Results declare
   `limits.assistantStreamBaseline: false` and `limits.fullJournalReplay:
   false`; there is no active-attempt baseline or replay of missed events
   before `afterSeq`/current snapshot.
6. **Reconnect:** on socket close, remove in-flight requests, keep or mark
   live drafts stale, and loop from step 1 with bounded exponential backoff.
   Discovery file disappearance usually means the DSH process exited; retry
   until the user/caller gives up. Never persist the token in logs or crash
   reports.
7. **Ordering assumptions to enforce:** durable `seq` is contiguous per
   session; `afterSeq` resync yields events with seq > afterSeq up to `cursor`;
   notifications may race with snapshot response across reconnects, so always
   filter by cursor. Stream frames are only valid for the current revision; a
   revision decrease or missing attempt requires a resync. A streaming `end`
   with committed outcome references a durable `seq` that must be reconciled;
   an abandoned end has no durable record.

### 8.4 Error containment

- Observer callbacks are synchronous and wrapped in try/catch; a malformed
  event/frame or serialization failure never crashes the DSH process and never
  breaks other Cordis listeners.
- Per-connection parse/shape errors send JSON-RPC errors; parse errors do not
  close an initialized connection. Oversized lines and auth/protocol failures
  close after flushing the error.
- Feature handlers translate DSH errors to the error table with stable
  `data.code` values (for example `FEATURE_UNAVAILABLE`, `SESSION_NOT_LIVE`,
  `SESSION_NOT_FOUND`, `SESSION_TITLE_INVALID`, `SUBAGENT_NOT_FOUND`,
  `UNKNOWN_PRESET`, `BAD_ANSWER`, `REQUEST_NOT_PENDING`, `INVALID_OFFSET`,
  `COMMAND_FAILED`, `JOB_NOT_FOUND`, `GOAL_STALE_REVISION`,
  `QUEUE_ITEM_NOT_FOUND`, `STEER_UNAVAILABLE`, `CANCELLED`) and do not leak
  stack traces or tokens. Planned feature handlers must follow the same rule.
- No stdout/stderr logging anywhere in the plugin. Use no `console.*`, no
  `process.stdout.write`, and no DSH logger that writes to stdout.

---

## 9. Phasing and frontend integration points

### P0 — core completion UX

| Feature | DSH side | Crush side integration point (later slice) |
|---|---|---|
| Transport/handshake/auth | `index.js` scaffold (ready) | New Go package (suggested `internal/dsh/sideband` or similar; no Go changes in this slice): discovery reader, NDJSON JSON-RPC client, reconnect/backoff, token handling, feature gate. |
| Streaming + durable events | `agent/assistant-stream`, `session/event` (ready in scaffold) | Feed the TUI assistant message renderer from live `assistant/stream` deltas; reconcile on `end.outcome` and `session/event` (`assistant/message`, `assistant/attempt`); render tool calls from `tool/call`/`tool/result`; status/turn handling from durable events. Keep ACP for session/prompt/cancel unless the client later opts into sideband mutations. |
| Commands | `ctx.commands`, `commands/change` (ready) | Command palette/slash completion: `commands.list` for the current live session, `commands.execute` for invocation (with abort), `commands/changed` to refresh descriptors. |
| User questions / plan review | `user-questions/request`, `ctx.userQuestions.answer` (ready) | Question/plan-review modal: consume server→client `userQuestions/request`, render `detail` Markdown when `intent.kind === "plan-review"`, answer with a JSON-RPC response or `userQuestions/answer` (approve label = approve); `userQuestions/cancel` on dismiss; handle `userQuestions/resolved` / `userQuestions/cancelled`; support continued questions via `callId`. |
| Permission presets + approvals | `ctx.permissionPresets`, `approval/request` metadata observer, durable events (ready) | Permission picker in status/command surface: `permissions.catalog`/`current`/`set`, `permissions/changed`, `permissions/catalog-changed`; enrich approval dialogs from sideband `approval/request` metadata while still answering through ACP `session/request_permission`; render `intent.kind === "approval"` cards distinctly from tool approvals; audit from `session/event`. |

### P1 — complete session surfaces

| Feature | DSH side / state | Integration point |
|---|---|---|
| Resync (`resync`, `session/resync`) | Basic snapshot ready: current session metadata, subagent entries, compaction snapshots, plan state, cursors; `limits` flag snapshot-only. Full journal replay + active assistant-stream accumulator **planned**. | Reconnect path: discard live drafts, snapshot current session/subagent/compaction/plan state, dedupe racing events by seq, and re-read transcripts/surfaces when needed; reconcile goals/queue separately with `goals.get`/`queue.list`; gap detection/full stream baseline pending. |
| Subagents | Ready: `ctx.subagents` (`listDescendants`, `prompt`, `interruptByUser`/`interrupt`), `subagent/start|end`, durable `subagent/catalog|descriptor`, projections `subagentCatalog|subagentTiming|subagent`, child agent status events. | Sidebar/agent tree: `subagents/update` for lifecycle/state/capabilities, `subagents.list` for tree/catalog (including `origin: subagent` children excluded from ACP), `subagents.transcript` for child conversation view, `subagents.prompt`/`interrupt` for continuable children. |
| Compaction | Ready: durable `compaction/start|summary|end|prune`, `llm/stream` summary chunk observer, `compaction.summary` log fold. | Status/spinner and summary card: `compaction/update` (start/summary/end/prune + ACP-style status), `compaction/summaryChunk` live deltas, `compaction.summary` for latest/exact transaction; correlate with replacement `user/message` surface event. |
| Sessions metadata/title/list/rename/transcript | Ready for `sessions.list`, `sessions.metadata`, `session/metadata`, `sessions.rename`, `sessions.transcript`, `sessions/updated` (session/title/agent/session lifecycle); `session/fork`, `session/cancel`, ACP-level rewind **planned**. | Session picker/list (including archived/agentAvailable/blank/origin/parent), title editing (`sessions.rename` + `sessions/updated` `kind: "title"`), transcript viewer/history paging (`sessions.transcript` log/surface), and sideband browsing of subagent-origin sessions; keep ACP session lifecycle intact. |
| Session cut (`sessions.cut`) | Ready: live source raw logs + `ctx.agents.create` child with seed/inherited count/parent link, child-owned v4 closers, title/route/preset preservation, optional workspace attach, flush+dispose, suppressed child disposed notification (§7.12). | **Implemented in Crush:** Fork here / Rewind here / whole-session Fork Session resolve the selected stored user message ID to its DSH `user/message` ID (local echoes record a mapping; replay preserves the DSH ID; legacy cached transcripts are refetched via the cache `message_id_version` marker), call `sessions.cut`, register the returned child stub without copying the parent transcript, then load the child through ACP `session/resume` + sideband transcript replay. Rewind restores the returned prompt (falling back to the menu snapshot); the source session stays active and untouched; typed errors surface as warnings. Freshly cut children ignore a stray `sessions/updated kind: "disposed"` until loaded. |
| Goals | Ready (P2): `ctx.goals` plus `goal/changed`, `goal/activation-changed`, durable `goal/change`, optional `goal` projection (§7.9). | Goal panel: `goals.get`, `goals.control` (`create`/`edit`/`pause`/`resume`/`complete`/`block`/`clear`/`disarm`) with compare-and-set `GoalRef`, `goals/update` full GoalView and `goals/activation`; display stale-revision (`-32004`) and other typed `GOAL_*` conflicts and re-fetch. |
| Plan mode | Ready: `ctx.planMode` (`get`/`set`), `plan` projection, durable `plan/mode`, `/plan` command, `exit_plan_mode` over `userQuestions` (§7.10). | Native single plan entry: `plan.get`/`plan.set`, `plan/update` notifications, `plan` resync snapshot; TUI Shift+Tab/palette triggers DSH plan mode when the feature is available, hides the `/plan` palette row while keeping typed `/plan`, and keeps local plan fallback otherwise. |

| Queue/steer | Ready (P2): live Agent `inbox` + `followup`/`steer`, attachment admission, durable `agent/inbox/spliced`, live inbox events (§7.7). | Composer queue UI: `queue.list`, `queue.submit` (queue vs steer), `queue.update` (edit/remove/steer), `queue.clear`/`queue.cancel`, `queue/updated` replacement and durable `agent/inbox/spliced`; `session/cancel` for active turn abort remains planned. |

### P2 — goals, queue/steer, and jobs (delivered)

`goals.get`, `goals.control`, `goals/update`, `goals/activation`,
`queue.list`, `queue.submit`, `queue.update`, `queue.clear`/`queue.cancel`,
`queue/updated`, the plan batch (`plan.get`/`plan.set`/`plan/update`, `plan`
resync channel), and the auxiliary query batch (`recap.generate`, `btw.ask`,
`btw.cancel`) are implemented and advertised `ready` (§7.9, §7.7, §7.10,
§7.11).
`jobs.list`, `jobs.get` (`jobs/status` alias), `jobs.output`, `jobs.kill`, and
`jobs/event` are implemented and advertised `ready`; background work owned by
sessions is read/controlled through `ctx.jobs`. Absence of an optional service
yields `FEATURE_UNAVAILABLE`. Never use `jobs.read` (model cursor), only
`readAt`. Goals/queue are live-Agent only; ACP `session/fork`/`session/cancel`
and full journal replay remain pending (sideband session cut is delivered as
`sessions.cut`, §7.12).

### Extending the protocol

- Add feature entries to the manifest with a new version when the payload
  shape changes; keep `state: "ready"` only when handlers are implemented and
  tested.
- Add a channel name to `subscribe` when a new notification family ships;
  keep accepting only known channels and reject unknown ones with `-32602`.
- Add new RPC methods without breaking existing ones; unknown methods return
  `-32601`, unknown notifications/events must be ignorable by clients.
- Bump `protocolVersion` only for breaking framing/handshake semantics, and
  update discovery `protocolVersion` plus the handshake `supported` list.

---

## 10. Verified vs manual, residual risks

**Verified by the mock smoke tests** (`integrations/dsh-acp-completion/test/smoke.mjs`,
`integrations/dsh-acp-completion/test/p2.mjs`, and
`integrations/dsh-acp-completion/test/aux.mjs`, Node 22, no DSH process, no
`~/.dsh`): discovery schema and `0600` modes; Unix
and TCP transports; env and config option sources; pre-initialize rejection
(-32001); wrong-token and wrong-version rejection (-32001/-32002); successful
handshake and feature manifest/negotiation; `ping`/`features`; subscription
filtering and cursors; mapped `assistant/stream`
start/chunk(text, reasoning, tool-call, usage, finish)/end(committed);
`session/event` forwarding; parse/method errors; unsubscribe; cleanup of all
listeners, jobs subscription, pending questions, socket, and discovery; zero
plugin stdout bytes; P0 feature behaviors with a mock ctx:

- commands list (including `/compact`, `/plan`, `/goal`, `/permission`,
  `/feedback`, `inputHint`, `source`), execute success/error/unmatched/thrown
  error, invalid params, non-live session, `commands/changed`, and
  `$/cancel_request` aborting `commands.execute`;
- `userQuestions/request` server→client request payload, waterfall blocking,
  answer via JSON-RPC response and via `userQuestions/answer`, bad-batch
  rejection, cancel, timeout, abort, connection disconnect, continued
  `callId` answer through `ctx.userQuestions.answer`, resolved/cancelled
  notifications, and pending cleanup on sideband close;
- permissions catalog/current/set, session event changes
  (`permissions/changed`), catalog-changed, unknown/reserved preset rejection
  without state change, missing session error; approval metadata notification
  plus delegation to the downstream `approval/request` answerer exactly once
  (no `approval/decide` method);
- jobs list/get (including owner resolution and foreign/unknown errors),
  output via non-consuming `readAt` (never `read`), kill
  requested/already-finished, live registry `jobs/event`, durable
  `job/registered`/`job/settled` `jobs/event`, and absent-service
  `FEATURE_UNAVAILABLE` with `servicesAvailable: false`.

P1 feature behaviors with the mock ctx:

- subagents: `subagent/start`/`subagent/end` notifications with
  state/capabilities/label/cwd/seq/routing, continuable epoch reset and stale
  error end state `needs_action`, parent `subagent/catalog` notification,
  child `agent/created|status|disposed` updates, `subagents.list` (child +
  alias, mode/label/name/path/state/capabilities), `subagents.transcript`
  membership validation and paging (`maxMessages`, `hasMore`), `subagents.prompt`
  string/part content, `mode`/`delivery`, explicit/generated `requestId`,
  typed not-resumable error, and `$/cancel_request` abort; `subagents.interrupt`
  receipt and validation;
- compaction: `compaction/start|summary|end|prune` `compaction/update`
  start/summary/end/prune with in_progress/completed/failed/cancelled status
  mapping, live `compaction/summaryChunk` from the `llm/stream` wrapper with
  non-compaction passthrough, `compaction.summary` active/completed/exact
  transaction/unknown-id/no-compaction silence, and no updates for a session
  without compaction;
- sessions metadata/title/list/rename/transcript: `sessions.list` with
  cwd/includeSubagents filtering and cold `sessionQuery` title/updatedAt/blank/
  archived metadata, `sessions.metadata` batch order/presence, detailed
  `session/metadata` (model/permissions/queue), `session/title` event ->
  `sessions/updated` title notification, empty-title rejection, successful
  `sessions.rename`/`session/rename` metadata and user-title notification,
  missing-live rename, cold `sessions.transcript` log/surface paging and
  bounds/invalid view errors, plus `sessions/updated` created/disposed/status/
  error/flushed lifecycle notifications;
- resync: full `resync` snapshot (subagent entries, compaction snapshots,
  session-meta summaries, cursors, limits flags), channel/session filtering,
  invalid-channel rejection, `session/resync` per-session snapshot with
  `afterSeq` filtering and no active-stream baseline, and missing-id errors;
- absent-service typed `FEATURE_UNAVAILABLE` paths for every new RPC with the
  expected `data.services`, plus listener/socket/discovery cleanup after each
  scenario and zero plugin stdout bytes.

P2 feature behaviors with the mock ctx (`test/p2.mjs`):

- plan: manifest negotiation and methods, `plan.get` empty/active/pending,
  `plan.set` committed/queued/pending/noop with native calls, `plan/update`
  deduped across durable `plan/mode` events and `plan.set`, projection change
  feed updates, projection fallback for `plan.get`, resync `plan` channel
  states, errors (invalid params, non-live, thrown set) keeping state, absent
  `planMode` `FEATURE_UNAVAILABLE`, projection listener cleanup, and zero
  stdout bytes;
- goals: manifest negotiation and methods, `goals.get` empty/populated/non-live
  and `GOAL_AGENT_NOT_LIVE`, `goals.control` `create`/`edit`/`pause`/`resume`/
  `block`/`complete`/`clear`/`disarm` with CAS `ref`s and exact native argument
  shapes, full `GoalView`/revision/timestamp/ref/seq results and notifications,
  typed mapping for `GOAL_ALREADY_EXISTS`, `GOAL_STALE_REVISION`,
  `GOAL_INVALID_OBJECTIVE`, `GOAL_INVALID_MAX_ROUNDS`, `GOAL_INVALID_EDIT`,
  `GOAL_INVALID_TRANSITION`, `GOAL_INVALID_BLOCK_REASON`, `GOAL_NOT_FOUND`,
  deduped `goals/update` across session/event + `goal/changed` +
  `goal/activation-changed`, `goals/activation`, raw durable `goal/change`
  folding, `goal` projection fallback, `/goal` via `commands.execute`, and
  absent-service `FEATURE_UNAVAILABLE`;
- queue/steer: manifest and subscription, `queue.list` snapshot/placement/
  ordinal/content summary/createdAt, `queue.submit` queue and steer with
  explicit frozen DSH `UserMessage` (`id`/`role`/`content`/`source.rpcId`/
  canonical `clientTimeZone`), request-id idempotent replay, image attachment
  admission and model-capability rejection, `$/cancel_request` abort during
  pending admission (no enqueue), invalid content/time-zone/mode/file/subagent
  errors, `queue.update` edit/remove/steer (including steer unavailable when
  idle/next-step, `fileUploads.retirePrompt` on remove), `queue.clear` and
  `queue.cancel` alias, `queue/updated` deduped snapshots from durable
  `agent/inbox/spliced` plus live `inserted`/`claimed`/`discarded`, context
  placement, missing-agent/attachments typed `FEATURE_UNAVAILABLE`, and
  listener/socket/discovery cleanup plus zero stdout bytes.

Auxiliary query behaviors with the mock ctx (`test/aux.mjs`):

- manifest `recap`/`btw` entries and servicesAvailable capability checks;
- `recap.generate`: 6-exchange window / chrome skip, 6000-character
  newest-first budget, recap prompt and request shape (provider/model/effort/
  sampling/stop/system/sessionId, no tools, frozen transient user message),
  agent selection fallback, JSON parse with stray prose, raw-text and missing
  summary fallback, empty-title omission, `force` ignored/validated,
  `RECAP_NO_ACTIVITY`, empty answer `EMPTY_RESPONSE`, finish/stream errors,
  invalid params, absent session `SESSION_NOT_LIVE`, and `$/cancel_request`
  abort;
- `btw.ask`: derived history replay, unresolved tool-call splitting with
  open-step pending bullets (including 400-char one-line clipping), sealed
  side-branch initiator with `parentSession`/`isSeeded` while preserving the
  original session, multi-block answer accumulation excluding reasoning, no
  tools/session writes/main-turn cancellation, side-thread history last-4
  window, omitted-older counts, 24,000-char total and 8,000-char per-answer
  budgets, follow-up prompt wrapping, and input immutability;
- `btw.cancel`: requestId-specific and session-wide abort, unknown cancel
  no-op, independent concurrent requests, `$/cancel_request` by RPC id,
  `CANCELLED` settlement, and active-map cleanup;
- typed errors for invalid params (question/history/requestId/sessionId),
  absent session, empty answer, finish error, and missing `llm`/`agents`
  services (`services: ["llm"]`, `["agents"]`, or `["llm", "agents"]`),
  including a mounted `llm` without `stream`;
- listener/socket/discovery cleanup and zero stdout bytes.

The tests use synthetic payload shapes and mock services matching DSH
0.2.2-rc.5 APIs; `test/e2e-real-dsh.mjs` additionally exercises the isolated
real-DSH loader/read paths (including `goals.get`/`queue.list` and typed
missing queue item error), `--dump-config` for the ask-user row, `--help`
gating, and the live tool catalog (`ask_user_question`) via a test-only probe
bundle without a model request.

**Manual verification still required:**

1. Install the bundle into a disposable/real `acp` profile per README and
   restart `dsh --profile acp` (not performed in this slice).
2. Confirm the Cordis loader accepts both rows, resolves `acpAppStartup`, and
   reports the plugin active; confirm `--help` does not bind the sideband or
   register `ask_user_question`, and confirm `ask_user_question` appears in
   the live ACP agent tool catalog (verified in the isolated e2e; repeat on
   the installed profile).
3. Connect a client using the discovered socket/token and verify real
   `agent/assistant-stream` frames and `session/event` payloads match the
   contract, including assistant-stream attempt lifecycle across retries and
   cancellation.
4. Verify commands against the real registry (including `/compact`, `/plan`,
   `/goal`, `/permission`, `/feedback`), approval ordering/metadata with
   `dsh-acp`'s ACP `session/request_permission` on the same session, and real
   user-question/plan-review flows (`ask_user_question`, `exit_plan_mode`) with
   timed/continued questions. Tool registration for `ask_user_question` is
   verified in the isolated e2e; the interactive model→question→answer loop
   still needs a model-driven run or direct waterfall exercise.
5. Verify jobs against the real `dsh-jobs-local` registry (owner fencing,
   streaming output cursor, kill/settlement events), permission
   catalog/session-event folds, and native plan mode (`plan.get`, `plan.set`,
   `plan/mode` events, `plan/update`, and the plan resync snapshot; verified
   read/write without a model prompt in the isolated e2e).
6. Verify P1 against real DSH services/events: `subagent/start|end` payloads
   and scoped carrier delivery for local one-shot/continuable and external
   children; `subagent/catalog`/`descriptor` and permission-scoped
   `subagents.prompt`/`interruptByUser`; real child Session transcripts
   (including `origin: "subagent"` children excluded from ACP); real
   `compaction/start|summary|end|prune` and `llm/stream` summary deltas;
   `session/title`/rename and `session/created|disposed|flush` notifications;
   `resync`/`session/resync` against a real live/cold history.
7. Confirm cleanup on ACP disconnect/SIGTERM cancels pending questions,
   in-flight subagent prompts, and pending `queue.submit` admission,
   unsubscribes new listeners/`llm/stream`/goal/inbox listeners, removes the
   socket and discovery file, and leaves ACP stdout pure.
8. Check plugin display metadata/icon rendering in the Plugin Manager
   (locale files and SVG are present; visual rendering not verified).
9. Exercise P2 goal mutations and queue submit/update against a real
   model-capable DSH session when model-generated turns are acceptable:
   confirm `/goal` and `goals.control` emit real `goal/changed` /
   `goal/activation-changed` / `goal/change` payloads with expected activation
   transitions, and that `queue.submit`/`update`/`clear` drive real Agent inbox
   events and image admission.

**Residual risks / open points:**

- **Real DSH loader/module shape:** the package exports named `name`,
  `inject`, `apply`; the loader unwraps module namespace/default and resolves
  row `inject`. This follows DSH source but was not executed in a real DSH.
- **Real DSH loader/read-path coverage vs mutation coverage:** the isolated
  real-DSH e2e verifies the loader row, handshake, all channels, session
  creation, read paths including `goals.get`/`queue.list`, and clean shutdown;
  P0/P1/P2 mutations (including goals and queue) derive from installed
  0.2.2-rc.5 source APIs and mock tests. Service names/methods/events could
  change across DSH versions. `engines.dsh` is pinned to
  `>=0.2.2-rc.5 <0.3.0`; re-verify on upgrade. ACP
  `session/fork`/`session/cancel` remain planned and full
  journal/assistant-stream resync is not implemented; sideband session cut is
  ready and mock-tested (§7.12), with only its manifest entry checked in real
  DSH e2e.
- **Plan live-only and pending semantics:** `plan.get`/`plan.set` require a
  live Agent resolved through `ctx.agents.get` and call the exact live Agent
  through `ctx.planMode`; cold Sessions are not resumed (resync falls back to
  folding durable `plan/mode` for snapshots). DSH `planMode.get` reports
  `pending` as the selected target while the projection reports a pending
  flag; the sideband normalizes both to the projection's optional boolean.
  Pending selections are process-local and can be lost if DSH exits before the
  next accepted pre-step. `exit_plan_mode` review still flows through
  `userQuestions/request`; without a subscribed sideband client DSH fails the
  review closed, and `/plan off` remains the manual escape. Plan mode is
  guidance only, not an execution sandbox.
- **Goals live-only/CAS semantics:** `goals.get`/`goals.control` require a live
  Agent resolved via `ctx.agents.get` and pass the exact live Agent to
  `ctx.goals`; cold Sessions are not resumed. DSH `edit`/`pause`/`resume`/
  `complete`/`block`/`clear` require an explicit `ref {id, revision}` and stale
  refs return `-32004` `GOAL_STALE_REVISION`. `disarm` changes only
  process-local activation (no durable revision bump and no `goal/change`
  event); when `goal/activation-changed` arrives first, `goals/update` may carry
  no `operation`. The `goal` projection omits activation, so projection
  fallback only applies activation from the triggering event. Goal mutations
  were mock-tested and not run against real DSH to avoid waking the
  goal-round driver/model path.
- **Queue live-only and content caveats:** queue operations require a live
  Agent via `ctx.agents.get`; no cold-Session prompt resume is performed.
  Empty `content: []` failed-session continuation is unsupported
  (`CONTINUATION_UNSUPPORTED`), `file` receipt parts are rejected
  (`UNSUPPORTED_CONTENT_PART`), and subagent-origin Sessions are rejected for
  ordinary queue mutations (`SUBAGENT_OWNED`; use `subagents.prompt`). Image
  admission calls `ctx.attachments.admitPromptContent()` without a DSH
  `bindPrompt`/upload binding and checks `ctx.llm.resolveModelInfo()` when
  mounted; aborted image admission cannot cancel the underlying DSH attachment
  write, only its enqueue. DSH `UserMessage` carries no timestamp, so
  `createdAt` is omitted when the insertion event was not observable.
  `queue/updated` snapshots are deduped by item id/placement/content/running
  state across session and live inbox feeds; clients still reconcile
  `queue.list` after reconnect.
- **P1 real-event assumptions:** `subagent/start|end` are scoped to the tree
  root carrier in DSH; the plugin observes globally and reads
  `parentSessionId`/`id` from the payload, resolving root by walking live
  `SessionHeader.parentSession`. Cold/missing headers fall back to the direct
  parent. `subagentCatalog`/`subagentTiming`/`subagent` projections are read
  when `ctx.sessionProjections` is mounted; otherwise durable events/headers
  are used. Verify on a real multi-level tree and continuable child resume.
- **Subagent prompt authority:** DSH `subagents.prompt` authorizes on the
  target Session/active tree; the sideband is same-user trusted and does not
  add its own authorization. `requestId` generation is sideband-local when the
  client omits it; duplicate/echo behavior on retry must be handled by clients
  using their own idempotent `requestId`. `subagents.interrupt` accepts idle/
  absent targets per DSH and only acknowledges admission.
- **Compaction observation:** durable event folding is authoritative. Live
  `compaction/summaryChunk` depends on DSH's `llm/stream` waterfall exposing
  `options.purpose === "compaction"` and `options.sessionId`; if the engine
  changes its stream metadata, chunks are absent while durable summary
  notifications still work. `compaction/prune` has no `compactionId`;
  `compaction/end` cancellation is inferred from `/cancel|abort/i` in the
  error string, otherwise failed. On `session/disposed` the active lock is
  cleared without fabricating an end notification.
- **Auxiliary queries are model-call paths:** `recap.generate` and `btw.ask`
  derive requests from the installed DSH `llm`/Agent/Session contracts and
  DSH TUI side-query semantics, but mock tests use a fake `ctx.llm.stream`
  only; no real provider call was sent in isolated DSH e2e. A live provider
  may reject/replay messages differently (for example tool-call splitting for
  older adapters or initiator-specific compression proxies), and btw relies on
  `agents.withInitiator` when present, falling back to a direct stream call.
  Recap omits conversation history by design and sends only the recent
  activity excerpt plus system text; btw relies on the derived surface and
  removes unresolved tool calls. Neither writes session history; errors are
  surfaced with stable codes and clients should still render defensively.
- **Resync is snapshot-only:** `resync`/`session/resync` do not replay a full
  journal page series, do not track gaps, and do not seed an active assistant
  stream attempt (`limits.assistantStreamBaseline: false`). `cursors` from
  `resync` are snapshot-derived and partial when `session-meta` is not
  requested. `resync` subagent/compaction snapshots are best-effort over live
  sessions/requested ids and `listDescendants`; they are not a cross-process
  durable journal. Clients must re-read transcripts/surfaces and discard live
  drafts after reconnect.
- **Transcript paging caveat:** `maxMessages` is an event-count window in this
  batch (forward earliest page with `afterSeq`, otherwise newest page), not
  DSH's message-aligned grouping; `session/list` does not yet paginate
  (`cursor` accepted, no `nextCursor`). `sessions.metadata` requires a live
  store or `ctx.sessionQuery`; cold reads use `readSession`/`observeSession`
  and never resume Agents. Titles for cold sessions come from folded
  `session/title` events (no background title recovery like the TUI).
- **Session metadata/rename timing:** rename relies on DSH
  `sessionTitle.rename` appending `session/title`; the resulting
  `sessions/updated` notification is produced by the `session/event`
  observer (clients must not assume a second rename method notification).
  `sessions/updated` for child sessions is routed to parent/root subscribers
  as well as child subscribers; clients deduplicate by `(sessionId, seq/kind)`
  where needed. `session/flush` observation is synchronous and non-blocking.
- **Subagent child metadata:** child sessions originate from
  `sessions.list(includeSubagents: true)`/`sessions.metadata`/`subagents.list`
  and are excluded by default from `sessions.list`; clients must pass
  `includeSubagents` or use subagent endpoints to show them. `origin` is only
  emitted for `"subagent"` headers; ordinary forks that retain
  `parentSession` are not classified as subagents by DSH or this plugin.
- **Question answerer semantics:** cancel/abort reject with a locally created
  `UserQuestionError` shape (`name`/`message`/`code`) rather than importing
  `@deepseek-ai/dsh-user-questions`, to keep the plugin dependency-free. DSH's
  `restoreUserQuestionError` reconstructs it by name/message/code; verify on
  real DSH. `userQuestions/cancel` does not fall through to another answerer
  (it cancels the active sideband claim); clients that dismiss must not also
  send an answer. Mounting `dsh-tool-ask-user` adds `ask_user_question` to the
  ACP tool catalog, but without a subscribed, authenticated sideband client
  the answerer delegates and DSH fails the tool call closed (`NO_PROVIDER`);
  a live model-driven question/answer turn has not been exercised in real DSH
  (registration is verified, interaction remains mock-tested). The ask-user
  row is gated on `acpAppStartup` like the sideband, so `--help` and non-ACP
  profiles do not expose the tool.
- **Approval observer ordering:** the sideband's `approval/request` observer
  uses `{ prepend: true }` and always delegates with `next()`. If another
  prepended answerer claims the waterfall without calling `next()`, or if
  `dsh-acp`'s listener order changes in a future DSH release, metadata may be
  missing or ordered after ACP's request; metadata stays advisory and never
  determines the decision. `approvalId` lookup relies on the durable
  `approval/asked` event being appended before the waterfall dispatch.
- **Single dynamic answer route:** user-question requests are delivered to all
  eligible subscribed connections; first valid answer wins and other
  connections receive a resolved/cancelled notification rather than a JSON-RPC
  error response for their still-open server request id. Malformed JSON-RPC
  responses are ignored while the request stays pending until timeout/cancel/
  abort/answer. Server request ids (`uq-N`, `appr-N`) are not globally unique
  across processes.
- **Discovery file collision:** one well-known discovery path per user; two
  concurrent ACP processes share it (last writer wins). Socket paths include
  the PID so sockets do not collide, but clients using the default discovery
  file see only the latest process. Multi-instance deployments should set
  `DSH_SIDEBAND_DISCOVERY`/`DSH_SIDEBAND_SOCKET` per instance.
- **Same-user trust:** socket and discovery are `0600` and token-protected,
  but any same-UID process can read the discovery token and drive all
  sideband mutations (commands, permission changes, jobs kill, approvals
  metadata, questions). This is the same trust boundary as the user's
  terminal/workspace; do not expose the socket file or discovery file to
  other users.
- **Jobs without `sessionId`:** owner fencing is enforced when a caller is
  supplied; omitting `sessionId` intentionally aggregates calls across live
  Sessions (`jobs.list` loops `list(candidate)`; `jobs.get/output/kill`
  probe candidate callers). This is trusted-local convenience, not an
  authorization boundary; clients should pass `sessionId` whenever they have
  one.
- **Outbound size:** durable events with large embedded assistant streams can
  exceed the inbound line cap; clients must size read buffers accordingly.
- **Naming aliases:** canonical dotted RPC names are advertised while slash
  aliases from the scaffold contract remain accepted. Client code should use
  the manifest-advertised names; aliases may be removed in a future protocol
  bump.
- **Dependency-free value construction:** queue/steer constructs and freezes
  its own DSH `UserMessage` (`id`/`role`/`content`/`source`) instead of
  importing `createUserMessage`, and uses plain-object DSH event/error shapes;
  `file` upload receipts would need a Host resolver and are currently
  rejected. Questions answers use a local `UserQuestionError` shape. This
  follows DSH 0.2.2-rc.5 runtime shapes without `@deepseek-ai/*` imports;
  re-verify message/source/error shapes on DSH upgrades.
- **Session-cut child creation and closers are version-specific:** `sessions.cut`
  relies on DSH `0.2.2-rc.5` v4 semantics (live raw event snapshots,
  `agents.create` with `seed`/`inheritedEventCount`/`meta.isSeeded`/
  `parentSession`, `AgentHandle.dispose()`, `sessions.flush`, and
  `closeLiveForkTurn`/`interruptedTurnClosers` repair shapes). The plugin
  replicates closer generation without `@deepseek-ai/*` imports, including
  synthetic `TOOL_OUTCOME_UNKNOWN`/`TOOL_NOT_STARTED` tool results, `step/end`,
  and an aborted-user `turn/end`; an upgrade that changes v4 seed markers,
  repair wording/metadata, or agent-preset composition needs re-verification.
  Only live source sessions are cut (busy/active-compaction sources reject with
  `SESSION_BUSY` and are never cancelled); cold persisted sources are not
  resumed, and source preset composition is preserved only as header metadata
  when a roster is absent. The child is flushed and disposed before the RPC
  returns so ACP resume can load it; `sessions/updated kind: "disposed"` is
  suppressed for internally created cut children, and clients should tolerate
  other child lifecycle/title notifications plus optional workspace-attach or
  title-application failures. Real-DSH e2e checks only the `session-cut`
  manifest entry (no cut/model prompt is driven there); all cut modes, errors,
  and lifecycle behavior are mock-tested in `test/session-cut.mjs`.
- **Feature manifest servicesAvailable:** reflects optional `ctx.get()`
  presence at handshake/query time (plus callable `llm.stream`/`agents.get`
  for the `recap`/`btw` entries and usable `sessions`/`agents`/persistence
  methods for `session-cut`), not full method readiness of every
  partially implemented service face; ready handlers still return `-32003`
  when another required method is absent.
- **Context files and `systemPrompt`:** `dsh-acp` does not advertise
  `sessionCapabilities.systemPrompt`, but DSH's
  `@deepseek-ai/dsh-agent-instructions` loads workspace/user `AGENTS.md` and
  `CLAUDE.md` itself as durable model context. Crush suppresses its
  "Context files were not sent" warning for DSH (initialize flavor `dsh` or
  an active sideband) and does not double-send the block; generic ACP agents
  without `systemPrompt` still warn once.
- **Crush client integration:** the Go sideband client and ACP workspace now
  implement the `plan` host and TUI plan-mode integration; ACP remains the
  baseline session/prompt protocol and the TUI keeps local plan mode as the
  fallback when the sideband plan feature is absent.
