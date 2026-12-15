# DSH ACP-completion sideband

Status: **protocol contract + plugin P0 feature batch + Crush client**. This
branch delivers the DSH-side plugin with the first P0 feature groups (commands,
user questions, permission presets + approval metadata, jobs read/control
foundation) and the protocol contract, plus the Crush (Go) sideband client
(`internal/sideband`) and its ACP workspace integration. ACP remains
authoritative for sessions, tools, permissions, config and committed assistant
content.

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
| User questions / plan review (`userQuestions/request`, `answer`, `cancel`, `resolved`, `cancelled`) | Implemented ready as a waterfall answerer; smoke-tested with a mock ctx. |
| Permission presets + approval metadata (`permissions.catalog`/`current`/`set`, catalog/session notifications, `approval/request` observer) | Implemented ready; approvals are observed only and never answered by the sideband. |
| Jobs read/control foundation (`jobs.list`, `jobs.get`, `jobs.output`, `jobs.kill`, `jobs/event`) | Implemented ready when `ctx.jobs` is mounted; typed `FEATURE_UNAVAILABLE` when absent. |
| Loading via the Cordis loader / `inject: [acpAppStartup]` / real DSH events | **Not tested with a real DSH process.** Manual verification required. |
| Subagents, compaction, goals, session metadata/title/rename/fork/transcript, queue/steer, resync | Contract defined below; **not implemented** and advertised as `"state": "planned"`. |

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
5. The scaffold is dependency-free: Node built-ins only, no `@deepseek-ai/*`
   imports. Features that later need DSH value helpers (for example creating
   `UserMessage` values for queue/steer) will either declare explicit peer
   imports or reuse a Host service; that decision is deferred.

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
│     • ctx.jobs.events.subscribe(...) -> jobs/event           │
│     • ctx.get(...) optional services for ready/planned features │
└───────────────────────────────────────────────────────────────┘
          ▲ loopback UDS / 127.0.0.1 TCP, NDJSON JSON-RPC
          │
Crush (Go) sideband client (later slice)
```

The plugin bundle is `integrations/dsh-acp-completion/`:
`package.json` declares `"dsh": { "bundle": { "patch": "./cordis.patch.yml" } }`;
the patch inserts one row with `inject: [acpAppStartup]` and no `acp` row
override. The plugin exports `name`, `inject = []`, and
`apply(ctx, config)`.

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
needed optional services). Ready features remain callable even when
`servicesAvailable` is false; their handlers return `-32003`
(`FEATURE_UNAVAILABLE`) with the missing service names. Re-sending
`initialize` returns `-32600`.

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

Stable `error.data.code` values used by the implemented P0 handlers include
`FEATURE_UNAVAILABLE`, `SESSION_NOT_LIVE`, `INVALID_PARAMS`, `UNKNOWN_PRESET`,
`BAD_ANSWER`, `REQUEST_NOT_PENDING`, `INVALID_OFFSET`, `COMMAND_FAILED`,
`CANCELLED`, and DSH job codes (`JOB_NOT_FOUND`, `JOB_FOREIGN_SESSION`,
`JOB_LIMIT_REACHED`, …). Error `message` values are safe DSH messages; stack
traces and tokens are never included.

`$/cancel_request` notification:

```json
{ "jsonrpc": "2.0", "method": "$/cancel_request", "params": { "id": 17 } }
```

cancels the in-flight client request whose `id` is `17` for AbortSignal-backed
operations. Currently `commands.execute` is abortable: its DSH `signal` aborts
and the request settles with `-32006` (`data.code = "CANCELLED"`). The
connection also aborts its in-flight abortable requests when it closes.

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
  `approval/request`), and `"jobs"` (`jobs/event`). Default is
  `["stream", "session"]`; clients must subscribe to the other channels to
  receive their notifications or to answer user questions. Remaining planned
  channels (`"subagents"`, `"compaction"`, `"goals"`, `"queue"`,
  `"session-meta"`) are rejected with `-32602` and `data.supported` until
  implemented.
- `cursors`: best-effort live `session.seq` watermark for subscribed live
  sessions read through optional `ctx.get('sessions')`; it is advisory, not a
  history snapshot. Full resync is a planned `resync` feature (§5.4).
- No notifications are sent before `subscribe`. `unsubscribe` stops delivery.
- A notification with no `sessionId` (for example `commands/changed` or
  `permissions/catalog-changed`) is a global feature event delivered to every
  subscriber of its channel; session-scoped notifications match the
  subscription's `sessions` filter as before.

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
5. If a reconnect or gap loses frames, discard drafts and use `session/resync`
   (planned) or a fresh durable transcript read.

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

### 5.4 Resync baseline and cursor (`resync`, planned)

`subscribe` returns advisory `cursors` only. Full reconnect/resync is a
planned request:

```json
{
  "jsonrpc": "2.0",
  "id": 10,
  "method": "session/resync",
  "params": {
    "sessionId": "session-a",
    "afterSeq": 40,
    "assistantStream": true
  }
}
```

Result shape (aligned with DSH Session history snapshot + assistant-stream
baseline):

```json
{
  "sessionId": "session-a",
  "header": { "version": 4, "id": "session-a", "createdAt": 1760000000000, "cwd": "/work", "isSeeded": false },
  "cursor": 42,
  "title": "Fix the build",
  "events": [ /* durable SessionEvent envelopes, seq > afterSeq or snapshot */ ],
  "hasMore": false,
  "assistantStream": {
    "revision": 12,
    "activeAttempt": {
      "attemptId": "session-a:7",
      "startedAfterSeq": 40,
      "turn": 3,
      "step": 1,
      "nextIndex": 4,
      "stream": [ /* compact timed AssistantStreamRecord[] */ ]
    }
  }
}
```

Resync rules:

- `afterSeq` omitted (or unavailable in retained history) returns a complete
  baseline snapshot plus the current `cursor`; `afterSeq` within history
  returns events after it with no gap. `hasMore` indicates another page.
- Durable notifications with `seq <= snapshot.cursor` are duplicates
  (deduplicate by `seq`).
- Drop live `assistant/stream` frames with `revision <= assistantStream.revision`.
  If `activeAttempt` is present and the same `attemptId` continues, seed the
  draft from `stream` and ignore chunks with `index < nextIndex`; otherwise
  apply frames from the next `start`. Rebuild tool-call text from the compact
  stream or durable `tool/call` events.
- Clients reconnect by re-reading the discovery file, re-running
  `initialize`, re-subscribing, then issuing `session/resync` for active
  sessions before enabling UI mutations.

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
user questions, §7.3 permissions/approval metadata) and the jobs foundation
(§7.8) are **ready** and implemented; §7.4–§7.7 remain **planned**. All
requests that require a DSH service return `-32003` with
`data: { "code": "FEATURE_UNAVAILABLE", "services": [...] }` when that
service is not mounted.

**Method naming and aliases.** Canonical request methods use dotted names
(`commands.list`, `permissions.catalog`, `jobs.list`, …) and notification
names use the slash/camel forms shown below. For compatibility with the
earlier scaffold contract, the slash RPC aliases `commands/list`,
`commands/execute`, `permissions/catalog`, `permissions/current`,
`permissions/set`, `jobs/list`, `jobs/status`, `jobs/output`, `jobs/kill`,
`user-questions/answer`, and `user-questions/cancel` are also accepted. New
clients should use the canonical names advertised in the manifest.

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
- The handler calls `ctx.commands.execute(agent, line, attachments ?? [], signal)`
  and supports `$/cancel_request` (or connection close) by aborting `signal`.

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

### 7.4 Subagents (`subagents`, P1)

DSH pieces: `ctx.subagents` (`listDescendants(rootSessionId, signal)` returns
recursive catalog rows; `prompt(request, signal)`; `interruptByUser(
childSessionId)` / `interrupt(target, {kind:'user'})`), Cordis events
`subagent/start` (`SubagentRunInfo`), `subagent/end` (`SubagentRunEndInfo`),
session events `subagent/catalog` (parent) and `subagent/descriptor` (child),
projection `subagentCatalog`, and `ctx.sessionQuery` for child transcripts.
Providers can be local/continuable, one-shot, or external.

**Notification `subagents/update`** (channel `"subagents"`), a union:

```json
{
  "kind": "started",
  "rootSessionId": "session-root",
  "parentSessionId": "session-root",
  "childSessionId": "session-child",
  "runId": "run-1",
  "provider": "spawn",
  "local": true
}
```

```json
{
  "kind": "ended",
  "rootSessionId": "session-root",
  "parentSessionId": "session-root",
  "childSessionId": "session-child",
  "runId": "run-1",
  "provider": "spawn",
  "local": true,
  "stopReason": "completed",
  "lastAssistantMessage": [{ "type": "text", "text": "Done" }]
}
```

```json
{
  "kind": "catalog",
  "parentSessionId": "session-root",
  "childSessionId": "session-child",
  "mode": "continuable",
  "label": "Investigate tests",
  "name": "agent-1",
  "seq": 14
}
```

- `started` maps `subagent/start` info (`runId`, `provider`,
  `parentSessionId`, `id` -> `childSessionId`, `local`). `rootSessionId` is
  resolved when available.
- `ended` maps `subagent/end` plus `stopReason` and optional
  `lastAssistantMessage` content blocks.
- `catalog` maps a durable `subagent/catalog` event on a parent (fields from
  the versioned catalog event: `childId`, `mode`, `label?`, `name?`) or a
  child `subagent/descriptor` event; `mode` is `one-shot`, `continuable`,
  `external`, or `unknown`.

**`subagents/list`** — request `{ "sessionId": "session-root", "recursive"?: true }`.
Result:

```json
{
  "sessionId": "session-root",
  "entries": [
    {
      "kind": "child",
      "id": "session-child",
      "parentId": "session-root",
      "depth": 1,
      "path": "agent-1",
      "activity": "running",
      "mode": "continuable",
      "label": "Investigate tests",
      "name": "agent-1",
      "hasChildren": false
    },
    {
      "kind": "diagnostic",
      "id": "session-broken",
      "parentId": "session-child",
      "depth": 2,
      "reason": "corrupt"
    }
  ]
}
```

Maps `ctx.subagents.listDescendants(rootSessionId, signal)` (stable pre-order;
`activity` is `running` or `inactive`; diagnostic `reason` is `corrupt`,
`unsupported`, or `unavailable`). Works without resuming/cold-loading child
Agents; missing `sessionQuery`, projections, or sessions -> `-32003`.

**`subagents/transcript`** — request:

```json
{ "parentSessionId": "session-root", "childSessionId": "session-child", "afterSeq": 0, "maxMessages": 100 }
```

Result has the same shape as `session/transcript` (§7.6) for the child
Session. The parent/child catalog membership is validated; a child that does
not belong to the supplied parent or mismatched mode returns `-32005`
(`SUBAGENT_NOT_FOUND` / `SUBAGENT_UNAUTHORIZED` as appropriate).

**`subagents/prompt`** — request:

```json
{
  "childSessionId": "session-child",
  "requestId": "req-1",
  "delivery": "queue",
  "content": [{ "type": "text", "text": "Also run the integration tests." }],
  "clientTimeZone": "Asia/Shanghai"
}
```

- `requestId` is required, client-minted and persisted on the accepted
  message; `delivery` is `"queue"` (later turn) or `"steer"` (nearest step).
- `content` is `PromptContentPart[]`: text `{type:"text", text}` and optional
  image `{type:"image", mediaType, data, name?}` admitted/persisted by the
  Host attachment store before delivery.
- `clientTimeZone` optional UTC/IANA zone validated by the Host.

Result: `{ "messageId": "msg-..." }` (DSH `SubagentPromptReceipt`). Errors map
DSH codes: invalid zone/attachments `-32602`, not resumable/unauthorized/
delivery-unavailable `-32005`/`-32007`, cancellation `-32006`.

**`subagents/interrupt`** — request `{ "childSessionId": "session-child" }`.
Result: `{ "accepted": true }`. Maps
`ctx.subagents.interrupt(childSessionId, { kind: 'user' })` (or
`interruptByUser`); fire-and-return no-op for absent/idle targets. It issues
the cancel signal without dropping unclaimed inbox work or destroying the
Activation.

### 7.5 Compaction (`compaction`, P1)

DSH pieces: `ctx.compaction` (compaction engine; automatic/manual compaction),
durable session events `compaction/start`, `compaction/summary`,
`compaction/end`, `compaction/prune`.

**Notification `compaction/update`** (channel `"compaction"`), mapped from
those session events:

```json
{ "sessionId": "session-a", "type": "start", "compactionId": "cmp-1", "turn": 3, "sourceCommandId": "cmd-...", "seq": 20, "time": 1760000000000 }
```

```json
{
  "sessionId": "session-a",
  "type": "summary",
  "compactionId": "cmp-1",
  "summary": [{ "type": "text", "text": "Summary of the earlier work..." }],
  "shadowedRange": { "start": 2, "end": 18 },
  "shadowedSeqs": [2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18],
  "shadowedTokenCount": 12345,
  "provider": "deepseek-official",
  "model": "deepseek-v4-flash",
  "maxTokens": 2048,
  "usage": { "inputTokens": 1000, "outputTokens": 200 },
  "seq": 21
}
```

```json
{ "sessionId": "session-a", "type": "end", "compactionId": "cmp-1", "turn": 3, "error": "optional message", "seq": 22, "time": 1760000001000 }
```

```json
{ "sessionId": "session-a", "type": "prune", "shadowedRange": { "start": 2, "end": 5 }, "shadowedSeqs": [2, 3, 4, 5], "shadowedTokenCount": 300, "seq": 30, "time": 1760000002000 }
```

Semantics from DSH: `compaction/start` opens the lock (`turn: null` for a
standalone manual compaction, otherwise the enclosing turn);
`compaction/summary` is log-only and is immediately followed by the surface
replacement `user/message` that carries the summary; `compaction/end` closes
the lock and carries `error?` on failure; `compaction/prune` is the model-free
variant paired with its replacement. The exact durable events also arrive via
`session/event`.

**`compaction/summary`** — request `{ "sessionId": "session-a", "compactionId"?: "cmp-1" }`.
Result (latest matching compaction, active or finished):

```json
{
  "sessionId": "session-a",
  "active": false,
  "compactionId": "cmp-1",
  "summary": [{ "type": "text", "text": "Summary..." }],
  "shadowedRange": { "start": 2, "end": 18 },
  "shadowedSeqs": [2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18],
  "shadowedTokenCount": 12345,
  "provider": "deepseek-official",
  "model": "deepseek-v4-flash",
  "usage": { "inputTokens": 1000, "outputTokens": 200 },
  "seq": 21,
  "startedAt": 1760000000000,
  "endedAt": 1760000001000,
  "lastError": "optional message"
}
```

If no compaction exists, `{ "sessionId": "...", "active": false, "compactionId": null }`.
Cold-safe read from the session log/projection; `compactionId` selects an
exact historical transaction when supplied.

### 7.6 Session metadata, title, rename, fork, transcript (`sessions`, P1)

DSH pieces: `ctx.sessions`, `ctx.agents`, `ctx.sessionQuery`
(`listSessions`, `observeSession`, `readSession`, `readSurface`,
`readTitle`), `ctx.sessionTitle` (`get`, `rename`), `ctx.sessionProjections`
(`snapshot`), and Host session-controller behavior for fork semantics.

**`session/list`** — request `{ "cursor"?: string, "cwd"?: string, "includeSubagents"?: boolean }`.
Result:

```json
{
  "sessions": [
    {
      "sessionId": "session-a",
      "title": "Fix the build",
      "createdAt": 1760000000000,
      "updatedAt": 1760000005000,
      "cwd": "/work",
      "parentSessionId": "session-root",
      "origin": "subagent",
      "live": true,
      "running": false,
      "blank": false
    }
  ],
  "nextCursor": "opaque-page-token"
}
```

Cold-safe: reads `ctx.sessionQuery.listSessions()` and folds titles; never
resumes Agents. `origin` is present only for subagent Sessions; `parentSessionId`
is omitted unless the header records one. `running` is true only for a live
Agent in `running` status. `nextCursor` is omitted on the last page.

**`session/metadata`** — request `{ "sessionId": "session-a" }`. Result:

```json
{
  "sessionId": "session-a",
  "header": { "version": 4, "id": "session-a", "createdAt": 1760000000000, "cwd": "/work", "isSeeded": false },
  "title": {
    "title": "Fix the build",
    "messageSeqs": [1],
    "source": { "kind": "provider", "provider": "first-prompt", "model": { "provider": "deepseek-official", "model": "deepseek-v4-flash" } },
    "eventSeq": 5,
    "updatedAt": 1760000000100
  },
  "live": true,
  "liveAgent": true,
  "running": false,
  "model": { "provider": "deepseek-official", "model": "deepseek-v4-flash", "reasoningEffort": "medium" },
  "permissions": { "current": "workspace-write" },
  "queue": { "nextTurn": [], "nextStep": [] }
}
```

`title`, `model`, `permissions`, and `queue` are `null`/absent when
unavailable or no live Agent exists. `header` matches DSH `SessionHeader`
(`version` is the current session format version, `isSeeded`, optional
`parentSession`, `origin: "subagent"`, `delegationDepth`, `agentPreset`).

**`session/rename`** — request `{ "sessionId": "session-a", "title": "New title" }`.
Result: `{ "sessionId": "session-a", "title": "New title", "seq": 42 }`.
Maps to `ctx.sessionTitle.rename(liveSession, title)`: appends a
`session/title` event with `source: { kind: "user" }` and pins the title
(automatic title generation stops). Empty/whitespace-only normalized title ->
`-32602` with `data.code = "SESSION_TITLE_INVALID"`. Requires the Session to
be live in `ctx.sessions`; otherwise `-32005`. Invalid title bytes ->
`-32602`.

**`session/fork`** — request:

```json
{ "sessionId": "session-a", "atSeq": 17, "title": "Fork of Fix the build" }
```

Result: `{ "sessionId": "session-child-new" }`. Semantics mirror the Host
session controller's fork: `atSeq` is an inclusive source-event seq; omitted
selects the latest completed-turn prefix (synthetic fork closers are appended
for an open cut by `buildForkSeed`); the child is created through
`ctx.agents.create` with `seed`, `inheritedEventCount = boundary + 1`,
`meta.isSeeded = true`, same `cwd`/preset, and optional workspace attach;
optional `title` renames the child. `atSeq` out of range or no completed turn
-> `-32007` (`SESSION_FORK_UNAVAILABLE`); source not found -> `-32005`;
session not composed for fork (missing agents/workspace/preset plumbing) ->
`-32003`. Durable source lineage remains in the child header (`isSeeded`,
event prefix `session/end-seed { inherited: true }`).

**`session/transcript`** — request:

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
  "events": [ /* SessionEvent envelopes in ascending seq order */ ],
  "hasMore": false
}
```

- `view`: `"log"` (default) returns raw contiguous log events; `"surface"`
  returns current model-surface events (`readSurface`, with `surfaceOp`
  projection and `capturedThroughSeq` as `cursor`). `inheritedEventCount` is
  the fork-inherited prefix length.
- `throughSeq` is an inclusive cut (default latest); `afterSeq` is an
  exclusive lower bound; `beforeSeq` is an exclusive upper bound for backward
  pages; `maxMessages` bounds message-aligned pages. Invalid bounds ->
  `-32602`. Cold-safe via `ctx.sessionQuery.observeSession` (does not resume
  or mutate the Session). Missing Session -> `-32005`.
- For subagent child transcripts, use the same shape through
  `subagents/transcript`.

**`session/cancel`** — request `{ "sessionId": "session-a" }`. Result:
`{ "accepted": true }`. Calls `agent.cancel({ kind: "user" })` on the live
Agent: aborts the active turn/task but retains pending inbox work (use
`queue/update` to remove pending items; cancel with `keepInbox` semantics
matches the DSH session controller). No live Agent -> `-32005`.

**Notification `session/updated`** (channel `"session-meta"`), convenience
union mapped from `session/created`, `session/disposed`, `agent/status`,
`session/title`, and `agent/error`:

```json
{ "kind": "created", "session": { /* SessionSummary */ } }
{ "kind": "disposed", "sessionId": "session-a" }
{ "kind": "status", "sessionId": "session-a", "running": true }
{ "kind": "title", "sessionId": "session-a", "title": "Fix the build", "seq": 5, "source": { "kind": "user" } }
{ "kind": "error", "sessionId": "session-a", "message": "provider failure" }
```

`title` may be `null` before the first title. Durable facts remain the
authoritative `session/event` stream.

### 7.7 Queue and steer (`queue`, P1)

DSH pieces: `agent.followup(message)` / `agent.steer(message)` /
`agent.inbox` (`nextTurn`, `nextStep`, `append`, `prepend`, `replace`,
`remove`, `clear`), durable `agent/inbox/spliced`, live events
`agent/inbox/inserted` / `claimed` / `discarded`, and Host session-controller
prompt/updateQueue semantics.

Prompt content parts (same as DSH `PromptContentPart`):

```json
{ "type": "text", "text": "Also fix the lint errors." }
```

```json
{ "type": "image", "mediaType": "image/png", "data": "<base64>", "name": "shot.png" }
```

Queue item (matches DSH `SessionState.queue` item):

```json
{
  "id": "msg_...",
  "placement": "queued",
  "rpcId": "req-1",
  "content": [{ "type": "text", "text": "Also fix the lint errors." }]
}
```

Placement mapping from DSH: `nextTurn` messages are `"queued"`; `nextStep`
messages with `source.kind === "user"` are `"steering"`; other `nextStep`
messages (injected context) are `"context"`.

**`queue/list`** — request `{ "sessionId": "session-a" }`. Result:

```json
{
  "sessionId": "session-a",
  "queue": { "nextTurn": [QueuedItem, ...], "nextStep": [QueuedItem, ...] }
}
```

Requires live Agent; missing -> `-32005` (`SESSION_NOT_LIVE`).

**`queue/submit`** — request:

```json
{
  "sessionId": "session-a",
  "requestId": "req-1",
  "mode": "queue",
  "content": [{ "type": "text", "text": "Also fix the lint errors." }],
  "clientTimeZone": "Asia/Shanghai"
}
```

Result: `{ "accepted": true }`. Semantics mirror the DSH session controller
prompt endpoint:

- `mode: "queue"` -> `agent.followup(message)`; `mode: "steer"` ->
  `agent.steer(message)`. `requestId` identifies the accepted message (source
  `{ kind: "user", rpcId: requestId, clientTimeZone? }`); the durable
  `user/message` / `agent/inbox/spliced` records follow.
- Content must contain non-whitespace text or an attachment. An empty
  `content: []` with `mode: "queue"` is only valid as a continuation of an
  eligible failed idle Session (same rule as the Host session controller);
  otherwise `-32602`. Image parts are admitted/persisted by the Host
  attachment store before delivery. Invalid `clientTimeZone` ->
  `-32602` (`SESSION_INVALID_TIME_ZONE`); non-live Session -> `-32005`; busy
  admission refusal -> `-32007`.

**`queue/update`** — request:

```json
{ "sessionId": "session-a", "itemId": "msg_...", "action": { "kind": "edit", "content": [{ "type": "text", "text": "Revised." }] } }
```

`action` union:

```json
{ "kind": "edit", "content": [{ "type": "text", "text": "non-whitespace replacement" }] }
{ "kind": "remove" }
{ "kind": "steer" }
```

Result: `{ "accepted": true }`. Mirrors DSH `updateQueue`: edit accepts
text-only non-whitespace content and replaces the pending message in place;
remove removes it; steer is valid only for a `next-turn` item while the Agent
is running (`inbox.remove` then `agent.steer(message)`). Errors: missing item
`-32005` (`QUEUE_ITEM_NOT_FOUND`), steer unavailable `-32007`
(`STEER_UNAVAILABLE`), invalid edit `-32602`.

**Notification `queue/updated`** (channel `"queue"`): complete replacement of
the Session's pending queue (read from the live Agent's `inbox`), emitted on
`agent/inbox/inserted`, `claimed`, `discarded`, and on durable
`agent/inbox/spliced`:

```json
{
  "sessionId": "session-a",
  "seq": 33,
  "nextTurn": [QueuedItem, ...],
  "nextStep": [QueuedItem, ...]
}
```

`seq` is the durable event seq when the update came from a session event; it
may be omitted for purely live notifications. Items preserve placement and
content order; clients reconcile by `itemId`. Durable
`agent/inbox/spliced` events also arrive via `session/event`.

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

## 8. Lifecycle

### 8.1 Startup

1. Loader applies `cordis.patch.yml`: inserts row
   `acp-completion-sideband` (`name: '@local/dsh-acp-completion'`) with
   `inject: [acpAppStartup]`, leaving `acp`, `acp-app-startup`, `hmr`, and all
   other base/acp-app rows untouched.
2. `dsh --profile acp` parses arguments; `acp-app` calls
   `ctx.provide('acpAppStartup', { accepted: true })` only for an accepted
   invocation. A rejected/`--help` invocation never satisfies the row
   dependency, so no sideband listener or discovery file is created.
3. Cordis resolves the row's `inject`, imports `index.js`, and calls
   `apply(ctx, config)`.
4. `apply` registers one `ctx.effect`:
   - subscribes `agent/assistant-stream`, `session/event`, `commands/change`,
     `permission-presets/catalog-changed`, and `user-questions/request`
     (prepended waterfall answerer) with `{ global: true }`, and registers the
     prepended `approval/request` observer that publishes metadata then calls
     `next()`;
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
   `session/event`, `commands/change`, `permission-presets/catalog-changed`,
   `user-questions/request`, `approval/request`) and the `ctx.jobs.events`
   subscription.
2. Destroy all client sockets (aborting each connection's in-flight abortable
   requests and clearing subscriptions).
3. Close the listening server (accepting no new connections) and unlink the
   Unix socket path it owned.
4. Remove the discovery file only if it still contains this process's `pid`
   and `token` (never delete a newer process's discovery file).
5. All question timers, approval observers, job event subscriptions, and
   in-flight command signals are owned by the same effect; no work runs after
   disposal.

### 8.3 Client connect/reconnect/resync

1. **Discover:** read the discovery file (`DSH_SIDEBAND_DISCOVERY` or
   default), or use explicit env/config values. Validate `schemaVersion === 1`
   and `protocolVersion` supported by the client; check `transport`.
2. **Connect:** open the Unix socket or TCP connection; set read/write
   deadlines or heartbeat timeout appropriate to the client.
3. **Authenticate + negotiate:** send `initialize` with the bearer token,
   protocol version `1`, and `requestedFeatures`. On `-32001`/`-32002` the
   server closes; re-read discovery (token/socket can change on restart) and
   retry with backoff. On success, record `negotiatedFeatures`; do not call
   methods for features omitted/planned.
4. **Subscribe:** send `subscribe` with session filter and channels. The
   result's `subscriptionId` scopes notifications on this connection; `cursors`
   is advisory only.
5. **Resync (planned):** for sessions the UI already knows, discard live
   drafts and call `session/resync` with the last applied durable `seq`
   (`afterSeq`) and `assistantStream: true`; apply returned snapshot/events,
   set the cursor to `result.cursor`, and process subsequent notifications with
   `event.seq > cursor`. Deduplicate durable events by `(sessionId, seq)`;
   handle assistant-stream baselines as in §5.4.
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
  `UNKNOWN_PRESET`, `BAD_ANSWER`, `REQUEST_NOT_PENDING`, `INVALID_OFFSET`,
  `COMMAND_FAILED`, `JOB_NOT_FOUND`) and do not leak stack traces or tokens.
  Planned feature handlers must follow the same rule.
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

| Feature | Integration point |
|---|---|
| Resync (`session/resync`) | Reconnect path: baseline transcript + projections + active stream accumulator; gap detection and re-snapshot. |
| Subagents | Sidebar/agent tree: `subagents/update` for lifecycle, `subagents/list` for tree/catalog, `subagents/transcript` for child conversation view, `subagents/prompt`/`interrupt` for continuable children. |
| Compaction | Status/spinner and summary card: `compaction/update` (start/summary/end/prune) and `compaction/summary` for the latest transaction; correlate with replacement `user/message` surface event. |
| Goals | Goal panel: `goals/state` notifications, `goals/get`, `goals/control` with compare-and-set `GoalRef` (`create`/`edit`/`pause`/`resume`/`complete`/`block`/`clear`); display stale-revision conflicts and re-fetch. |
| Sessions metadata/title/fork/transcript | Session picker/list, title editing (`session/rename` + `session/title` events), transcript viewer/history paging (`session/transcript`), fork action (`session/fork`), `session/updated` notifications; keep ACP session lifecycle intact unless a later slice explicitly migrates it. |
| Queue/steer | Composer queue UI: `queue/list`, `queue/submit` (queue vs steer), `queue/update` (edit/remove/steer), `queue/updated` replacement and durable `agent/inbox/spliced`; `session/cancel` for active turn abort. |

### P2 — jobs (read/control foundation delivered)

`jobs.list`, `jobs.get` (`jobs/status` alias), `jobs.output`, `jobs.kill`, and
`jobs/event` are implemented and advertised `ready`; background work owned by
sessions is read/controlled through `ctx.jobs`. Absence of `ctx.jobs` yields
`FEATURE_UNAVAILABLE`. Never use `jobs.read` (model cursor), only `readAt`.
Follow-up work could add richer streaming/coalescing or job metadata controls,
but the read/control foundation is available now.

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

**Verified by the mock smoke test** (`integrations/dsh-acp-completion/test/smoke.mjs`,
Node 22, no DSH process, no `~/.dsh`): discovery schema and `0600` modes; Unix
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

The test uses synthetic payload shapes and mock services matching DSH
0.2.2-rc.5 APIs, not a live DSH process.

**Manual verification still required:**

1. Install the bundle into a disposable/real `acp` profile per README and
   restart `dsh --profile acp` (not performed in this slice).
2. Confirm the Cordis loader accepts the row, resolves `acpAppStartup`, and
   reports the plugin active; confirm `--help` does not bind the sideband.
3. Connect a client using the discovered socket/token and verify real
   `agent/assistant-stream` frames and `session/event` payloads match the
   contract, including assistant-stream attempt lifecycle across retries and
   cancellation.
4. Verify commands against the real registry (including `/compact`, `/plan`,
   `/goal`, `/permission`, `/feedback`), approval ordering/metadata with
   `dsh-acp`'s ACP `session/request_permission` on the same session, and real
   user-question/plan-review flows (`ask_user_question`, `exit_plan_mode`) with
   timed/continued questions.
5. Verify jobs against the real `dsh-jobs-local` registry (owner fencing,
   streaming output cursor, kill/settlement events) and permission
   catalog/session-event folds.
6. Confirm cleanup on ACP disconnect/SIGTERM cancels pending questions,
   unsubscribes jobs/listeners, removes the socket and discovery file, and
   leaves ACP stdout pure.
7. Check plugin display metadata/icon rendering in the Plugin Manager
   (locale files and SVG are present; visual rendering not verified).

**Residual risks / open points:**

- **Real DSH loader/module shape:** the package exports named `name`,
  `inject`, `apply`; the loader unwraps module namespace/default and resolves
  row `inject`. This follows DSH source but was not executed in a real DSH.
- **No e2e coverage of P0 features:** their contracts derive from installed
  0.2.2-rc.5 source APIs and mock tests; service names/methods/events could
  change across DSH versions. `engines.dsh` is pinned to
  `>=0.2.2-rc.5 <0.3.0`; re-verify on upgrade. P1 features remain planned.
- **Question answerer semantics:** cancel/abort reject with a locally created
  `UserQuestionError` shape (`name`/`message`/`code`) rather than importing
  `@deepseek-ai/dsh-user-questions`, to keep the plugin dependency-free. DSH's
  `restoreUserQuestionError` reconstructs it by name/message/code; verify on
  real DSH. `userQuestions/cancel` does not fall through to another answerer
  (it cancels the active sideband claim); clients that dismiss must not also
  send an answer.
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
- **Dependency-free constraint for future mutations:** planned queue/steer,
  questions answers, and fork creation may need DSH value helpers (e.g.
  `createUserMessage`) or Host service calls. This slice avoids
  `@deepseek-ai/*` imports; a later slice must either declare explicit peer
  dependencies or route through existing Host services, and retest.
- **Feature manifest servicesAvailable:** reflects optional `ctx.get()`
  presence at handshake/query time, not full method readiness of a partially
  implemented service face; ready handlers still return `-32003` when a
  required method is absent.
- **No Go changes in this slice:** Crush's sideband client, reconnect UX, and
  rendering integration are pending and must treat ACP as the existing
  baseline until tested end to end.
