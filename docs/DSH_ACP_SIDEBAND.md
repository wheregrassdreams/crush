# DSH ACP-completion sideband

Status: **protocol contract + plugin scaffold + Crush client**. This branch
delivers the DSH-side plugin scaffold and protocol contract plus the Crush
(Go) sideband client (`internal/sideband`) and its ACP workspace integration.
ACP remains authoritative for sessions, tools, permissions, config and
committed assistant content.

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
| Loading via the Cordis loader / `inject: [acpAppStartup]` / real DSH events | **Not tested with a real DSH process.** Manual verification required. |
| Commands, user-questions, permissions/approvals, subagents, compaction, goals, session metadata/title/rename/fork/transcript, queue/steer, resync | Contract defined below; **not implemented** in the scaffold and advertised as `"state": "planned"`. |
| Jobs | P2 forward-compatible contract; not implemented. |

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
│     • ctx.get(...) optional services for planned features     │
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
  "negotiatedFeatures": ["streaming", "session-events"],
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
      "state": "planned",
      "methods": ["commands/list", "commands/execute", "commands/changed"],
      "services": ["commands"],
      "servicesAvailable": true
    }
  },
  "limits": { "maxMessageBytes": 16777216 }
}
```

Each manifest entry has `version`, `state` (`"ready"` or `"planned"`),
`methods`, and for planned features `services` plus a live
`servicesAvailable` boolean computed with `ctx.get(...)` (never used to fail
startup; it tells a client whether the deployment currently mounts the
needed optional services). Re-sending `initialize` returns `-32600`.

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

`$/cancel_request` notification:

```json
{ "jsonrpc": "2.0", "method": "$/cancel_request", "params": { "id": 17 } }
```

cancels the in-flight client request whose `id` is `17` (AbortSignal-backed
operations only; the scaffold accepts it as a no-op because none of its
implemented requests are long-running).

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
- `channels`: implemented values are `"stream"` (live assistant frames) and
  `"session"` (durable `session/event`). Default is both. Planned channels are
  named after their feature (`"commands"`, `"user-questions"`,
  `"permissions"`, `"subagents"`, `"compaction"`, `"goals"`, `"queue"`,
  `"jobs"`, `"session-meta"`); the scaffold rejects channels it does not
  implement with `-32602` and `data.supported`.
- `cursors`: best-effort live `session.seq` watermark for subscribed live
  sessions read through optional `ctx.get('sessions')`; it is advisory, not a
  history snapshot. Full resync is a planned `resync` feature (§6.1.4).
- No notifications are sent before `subscribe`. `unsubscribe` stops delivery.

---

## 4. Event channels and subscription semantics

Notifications are named by domain and carry a `sessionId` (and more fields
where relevant). A connection receives a notification only if it is
initialized, subscribed to the notification's channel, and its session filter
matches (`"*"` or the exact `sessionId`). Interactive requests
(`user-questions/request`, `approval/request`) require their feature channel
once implemented.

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
concrete JSON-RPC methods/notifications. Unless noted, these are **planned**
and not implemented in the scaffold. All requests that mutate state require
the corresponding DSH service; if it is not mounted, return `-32003` with
`data: { "code": "FEATURE_UNAVAILABLE", "services": [...] }`.

### 7.1 Commands (`commands`, P0)

DSH services/events: `ctx.commands` (`list(agent)`, `find(agent, name)`,
`execute(agent, line, submittedAttachments, signal)`), `commands/change`,
session events `command/run` / `command/done`.

Command descriptor (matches DSH `CommandDescriptor`):

```json
{
  "definitionId": "@deepseek-ai/dsh-permission-presets",
  "name": "permission",
  "description": "Switch the permission preset (sandbox mode + approval policy)",
  "input": { "hint": "<preset>", "attachments": false }
}
```

`definitionId` and `input` are optional (`input.attachments` defaults false).
Descriptors are sorted by `name` and already include scoped shadowing for the
receiving live Agent.

**`commands/list`** — request:

```json
{ "sessionId": "session-a" }
```

Result: `{ "sessionId": "session-a", "commands": [CommandDescriptor, ...] }`.
Requires the live Agent for `sessionId` (commands are scoped per Agent);
if absent, `-32005` with `data.code = "SESSION_NOT_LIVE"`.

**`commands/execute`** — request:

```json
{
  "sessionId": "session-a",
  "line": "/permission workspace-write",
  "attachments": [
    { "type": "image", "mediaType": "image/png", "data": "<base64>", "name": "shot.png" }
  ],
  "requestId": "req-1"
}
```

- `line` is the complete slash line; DSH's `parseCommand` requires leading `/`
  and a known command name (lowercase, `[a-z][a-z0-9_-]*`).
- `attachments` optional `CommandSubmitAttachment[]`: image
  `{type:"image", mediaType, data, name?}` or staged file receipt
  `{type:"file", receiptId}`. A command without `input.attachments` rejects
  them with a `kind:"error"` result.
- `requestId` optional correlation id passed through to message/source
  metadata where applicable.

Result:

```json
{
  "matched": true,
  "commandId": "cmd-1a2b3c4d-7",
  "result": { "kind": "success", "text": "preset workspace-write" }
}
```

- `result.kind` is `"success"` (`text?`, `sourceEventSeq?`) or `"error"`
  (`text` non-empty). Unknown/unparsed command lines return
  `{ "matched": false }` (DSH `execute` returns `undefined` and logs nothing).
- The durable `command/run` and `command/done` events are forwarded by
  `session/event`; clients may correlate with `commandId`.
- `$/cancel_request` with the request `id` aborts the execution signal.

**Notification `commands/changed`** (channel `"commands"`), mapped from
`commands/change`:

```json
{ "sessionId": "session-a" }
```

`sessionId` may be absent when the global registry changed; clients refetch
`commands/list` for affected live sessions.

### 7.2 User questions (`user-questions`, P0)

DSH pieces: Cordis waterfall `user-questions/request` (request carries
`questions`, `agent?`, `signal?`, `wait?: { callId, timed? }`), service
`ctx.userQuestions` (`answer(agent, callId, answer)` for continued timed
questions; projection `userQuestions` with `active`/`settled`), and the
`ask_user_question` tool. Answers are `{ "answers": [{ "id", "selected":
string[], "custom"?: string }] }`.

Question item:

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
- **Approval intent:** `{ "kind": "approval", "approve": "<label>",
  "reject": "<label>", "always"?: "<label>", "subject"?: { "name": string,
  "icon"?: string }, "display"?: { "question": { "en": string, ... },
  "detail"?: { "en": string, ... }, "approve"?: { "en": string, ... } } }`.
  Exactly one question, non-multi-select, no `wait`, distinct labels, options
  exactly matching action labels; option labels are answer values. Fixed
  action wording comes from the UI; `subject.icon` is presentation metadata,
  never an authorization identity.

**Server notification `user-questions/request`** (channel
`"user-questions"`):

```json
{
  "requestId": "uq-1",
  "sessionId": "session-a",
  "callId": "call_1",
  "timed": false,
  "questions": [ /* AskUserQuestionItem[] */ ],
  "wait": { "callId": "call_1", "timed": false },
  "expiresAt": 1760000060000
}
```

`callId`/`wait`/`expiresAt`/`timed` are present only when known (for timed
`ask_user_question`, `wait.timed === true` and `wait.callId` is the tool-call
card key). The server-side waterfall listener waits for a response until the
DSH `signal` aborts or the client answers/cancels. First valid answer among
authenticated subscribed clients wins; subsequent answers receive `-32005`.
If no sideband client is subscribed, the listener delegates with `next()`.

**`user-questions/answer`** — request:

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

Result: `{ "accepted": true, "mode": "request" }` or, for a continued timed
question, `{ "accepted": true, "mode": "continued", "stillContinued":
<boolean> }`.

- With a pending `requestId`, the answer batch must name each question of that
  request exactly once (`id` set matches; `selected` is an array of option
  labels, `custom` optional). It resolves the DSH waterfall with
  `{ "answers": [...] }`. Bad batch -> `-32602` with
  `data.code = "BAD_ANSWER"`. Unknown/expired/cancelled `requestId` ->
  `-32005` with `data.code = "REQUEST_NOT_PENDING"`.
- Without `requestId`, `callId` addresses a `continued` pending question from
  the `userQuestions` projection; the host calls
  `ctx.userQuestions.answer(agent, callId, { answers })`. The reply is steered
  into the agent as a durable `user-question-reply` user message. If not
  found/not continued -> `-32005`.
- For `plan-review`, the UI should normally answer with the `approve` label to
  approve or another offered label to decline; it is still a valid answer
  batch under the same schema.

**`user-questions/cancel`** — request:

```json
{ "requestId": "uq-1", "sessionId": "session-a", "callId": "call_1", "reason": "dismissed" }
```

Result: `{ "accepted": true, "mode": "request" }` (or `"continued"` when
addressing a continued call). Cancelling a pending request withdraws this
sideband client's participation and delegates the waterfall to `next()`; it
does **not** synthesize an answer. If no other answerer exists, DSH fails the
tool request closed (`NO_PROVIDER`), and if the original signal aborted the
caller observes `ASK_ABORTED`. Cancelling a continued call cannot retract an
already queued reply; it is a client-side dismissal acknowledged for symmetry.

**Server notification `user-questions/cancelled`** (channel
`"user-questions"`), sent when the DSH request aborts/expires or another
client answered:

```json
{ "requestId": "uq-1", "sessionId": "session-a", "callId": "call_1", "reason": "aborted" }
```

`reason` is one of `"aborted"`, `"answered"`, `"expired"`. Clients dismiss the
matching request UI; late answers return `REQUEST_NOT_PENDING`.

### 7.3 Permission presets and approval metadata (`permissions`, P0)

DSH pieces: `ctx.permissionPresets` (`catalog()`, `current(session)`,
`set(session, name)`, `resolve`, `optionOf`; events
`permission-presets/catalog-changed`), `ctx.shell.sandboxMode` /
`ctx.approval` (`setPolicy`, `config.policy`), durable events
`permission/preset`, `sandbox/mode`, `approval/policy`, `approval/asked`,
`approval/decided`; Cordis waterfall `approval/request` returning
`'allowed-once' | 'rejected' | 'cancelled' | 'unavailable'`.

`PresetOption`:

```json
{ "value": "workspace-write", "name": "workspace-write", "description": "Write inside the workspace and permitted temporary directories; wider retries require approval." }
```

Derived values: `"custom"` (knobs match no preset; never a switch target) and
`"auto"` (only while the Auto review integration is live).

**`permissions/catalog`** — request `{ "sessionId"?: "session-a" }`. Result
(DSH `PermissionCatalog`, plus `current` when `sessionId` is supplied):

```json
{
  "options": [PresetOption, ...],
  "defaultOptions": [PresetOption, ...],
  "defaultPreset": "workspace-write",
  "current": "workspace-write"
}
```

**`permissions/current`** — request `{ "sessionId": "session-a" }`. Result:

```json
{
  "sessionId": "session-a",
  "current": "workspace-write",
  "option": { "value": "workspace-write", "name": "workspace-write", "description": "..." },
  "sandbox": "workspace-write",
  "approval": "ask"
}
```

`current` is `ctx.permissionPresets.current(session)`. `sandbox` is one of
`read-only`, `workspace-write`, `danger-full-access`; `approval` is `ask` or
`never`, both effective for the Session (folded from session events with
composition defaults). `option` is `optionOf(current)` when resolvable.

**`permissions/set`** — request `{ "sessionId": "session-a", "preset": "read-only" }`.
Result:

```json
{
  "sessionId": "session-a",
  "current": "read-only",
  "sandbox": "read-only",
  "approval": "ask",
  "option": { "value": "read-only", "name": "read-only", "description": "..." }
}
```

Maps to `ctx.permissionPresets.set(agent.session, preset)`, which appends
`permission/preset` only if changed and then writes changed knobs via
`sandbox/mode` and `approval/policy` setters. Unknown preset, reserved
`"custom"`, unregistered `"auto"`, or non-live session -> error (`-32602` for
invalid preset with `data.code = "UNKNOWN_PRESET"`; `-32005` for non-live
session; `-32003` if the service is absent). Permissions are session-scoped;
setting changes the current Session only.

**Notification `permissions/catalog-changed`** (channel `"permissions"`),
mapped from `permission-presets/catalog-changed`: params `{ "catalog":
{ options, defaultOptions, defaultPreset } }` (the current catalog read at
notification time; the DSH event itself is payload-free).

**Notification `permissions/changed`** (channel `"permissions"`), raised when
`permission/preset`, `sandbox/mode`, or `approval/policy` commits (and when an
Agent creation pins initial permission):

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

The same facts remain available as durable `session/event` records.

**Approval metadata and decision:**

`approval/request` is the tool-approval waterfall `approval/request` (distinct
from the `user-questions` `intent.kind === "approval"` fixed-action card).
Server notification (channel `"permissions"`):

```json
{
  "requestId": "appr-1",
  "sessionId": "session-a",
  "toolName": "bash",
  "callId": "call_1",
  "reason": "writes outside the workspace",
  "displayReason": { "en": "Writes outside the workspace", "zh": "写入工作区之外" },
  "policy": "ask"
}
```

Fields `callId`, `reason`, `displayReason` are optional (copy from the DSH
`ApprovalRequestEvent`). `policy` is the effective policy (`ask` or `never`);
with `never`, DSH rejects approval-requiring operations automatically and no
request should reach the sideband. The sideband listener must not infer a
persistent grant from a response.

**`approval/decide`** — request:

```json
{ "requestId": "appr-1", "sessionId": "session-a", "outcome": "allowed-once" }
```

`outcome` is `"allowed-once" | "rejected" | "cancelled"`. Result:
`{ "accepted": true }`. The waterfall resolves with that outcome; `cancelled`
is reported when the DSH signal aborts (the server also sends
`approval/cancelled` with `{requestId, sessionId, reason?}`). Unknown/expired
`requestId` -> `-32005`. If the sideband is the only answerer and the signal
aborts or the listener delegates, fail closed as DSH specifies (eventually
`unavailable` if no answerer). First valid decision wins.

The durable audit pair `approval/asked` (`id`, `toolName`, `callId?`,
`reason?`) and `approval/decided` (`id`, `outcome`) arrives through
`session/event`; clients must render approval cards from the request/decision
flow and use those events only as audit history.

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

### 7.8 Jobs (`jobs`, P2, forward-compatible)

DSH pieces: optional `ctx.jobs` (`JobRegistry`: `list(caller?)`,
`get(id, caller?)`, `readAt(id, from, caller?)`, `kill(id, caller?, reason?)`,
`events.subscribe(filter, listener)`), durable `job/registered` /
`job/settled` events. Owner fencing: pass `sessionId` as `caller` when the
request addresses one Session; owned jobs are visible only to that owner,
unowned jobs to every caller. Use `readAt`, **never `read`**, so observing
output does not advance the model's consuming cursor.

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

**`jobs/list`** — request `{ "sessionId"?: "session-a" }`. Result:
`{ "jobs": [JobView, ...] }`.

**`jobs/status`** — request `{ "sessionId"?: "session-a", "jobId": "bash-1a2b3c" }`.
Result: `{ "job": JobView }`.

**`jobs/output`** — request `{ "sessionId"?: "session-a", "jobId": "bash-1a2b3c", "from"?: 0 }`.
Result:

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

`chunks` are retained ring chunks overlapping `[from, total)` with absolute
byte offsets `at`; `next` is the resume offset (`total`); `lossy` is true when
`from` fell below `earliest`; `channel` is `stdout | stderr | log`; `gapBefore`
marks producer/retention loss. `job` is the current projection. Unknown or
foreign job -> `-32005`.

**`jobs/kill`** — request `{ "sessionId"?: "session-a", "jobId": "bash-1a2b3c", "reason"?: "user stop" }`.
Result: `{ "result": "requested" | "already-finished" }` (maps DSH
`JobRegistry.kill`). Live job becomes `stopping`; settlement follows through
`jobs/event` and durable `job/settled`.

**Notification `jobs/event`** (channel `"jobs"`), mapped from
`ctx.jobs.events.subscribe({ owners: "all" }, ...)` into the DSH `JobEvent`
union:

```json
{ "type": "registered", "job": { /* JobView */ } }
{ "type": "progress", "job": { /* JobView */ } }
{ "type": "stopping", "job": { /* JobView */ } }
{ "type": "removed", "job": { /* JobView */ } }
{ "type": "settled", "job": { /* JobView */ }, "cause": "producer", "awaited": false }
{ "type": "output", "jobId": "bash-1a2b3c", "owner": "session-a", "total": 4096 }
```

`cause` is `producer | kill | teardown`; `output` carries only the new
`total` so clients call `jobs/output` from their cursor. The plugin must
unsubscribe from `ctx.jobs.events` in cleanup. This entry is P2 and
forward-compatible: if `ctx.jobs` is absent, all methods return `-32003` and
the feature manifest reports `servicesAvailable: false`.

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
   - subscribes `agent/assistant-stream` and `session/event` with
     `{ global: true }`;
   - creates the loopback server (Unix socket or TCP), binds it, sets
     `0600` on the socket, writes the discovery file atomically with `0600`;
   - optional `ctx.get(...)` service lookups are confined to capability
     reporting / per-request planned handlers and never throw at startup.
5. Listen failures are contained: the effect closes and removes any
   resources it created; there is no stdout/stderr output and no partial
   discovery file. If an automatic Unix path fails, the plugin retries TCP
   on `127.0.0.1:0` before giving up.

### 8.2 Shutdown and cleanup

The single effect disposer (invoked on plugin unload, profile teardown, ACP
connection close, stdin EOF, SIGINT/SIGTERM, or Cordis HMR reload) performs,
idempotently:

1. Unsubscribe the `agent/assistant-stream` / `session/event` listeners (and
   any feature listeners later added).
2. Destroy all client sockets and clear subscriptions.
3. Close the listening server (accepting no new connections) and unlink the
   Unix socket path it owned.
4. Remove the discovery file only if it still contains this process's `pid`
   and `token` (never delete a newer process's discovery file).
5. Future feature timers/streams (approval/question waits, job event
   subscriptions) must be owned by the same effect; no work may run after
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
- Planned feature handlers must translate DSH errors to the error table with
  stable `data.code` values (for example `GOAL_STALE_REVISION`,
  `QUEUE_ITEM_NOT_FOUND`, `BAD_ANSWER`) and must not leak stack traces or
  tokens.
- No stdout/stderr logging anywhere in the plugin. Use no `console.*`, no
  `process.stdout.write`, and no DSH logger that writes to stdout.

---

## 9. Phasing and frontend integration points

### P0 — core completion UX

| Feature | DSH side | Crush side integration point (later slice) |
|---|---|---|
| Transport/handshake/auth | `index.js` scaffold (ready) | New Go package (suggested `internal/dsh/sideband` or similar; no Go changes in this slice): discovery reader, NDJSON JSON-RPC client, reconnect/backoff, token handling, feature gate. |
| Streaming + durable events | `agent/assistant-stream`, `session/event` (ready in scaffold) | Feed the TUI assistant message renderer from live `assistant/stream` deltas; reconcile on `end.outcome` and `session/event` (`assistant/message`, `assistant/attempt`); render tool calls from `tool/call`/`tool/result`; status/turn handling from durable events. Keep ACP for session/prompt/cancel unless the client later opts into sideband mutations. |
| Commands | `ctx.commands`, `commands/change` (planned) | Command palette/slash completion: `commands/list` for the current live session, `commands/execute` for invocation, `commands/changed` to refresh descriptors. |
| User questions / plan review | `user-questions/request`, `ctx.userQuestions.answer` (planned) | Question/plan-review modal: consume `user-questions/request`, render `detail` Markdown when `intent.kind === "plan-review"`, return `user-questions/answer` with selected option labels (approve label = approve); `user-questions/cancel` on dismiss; handle `user-questions/cancelled`; support continued questions via `callId`. |
| Permission presets + approvals | `ctx.permissionPresets`, `approval/request`, durable events (planned) | Permission picker in status/command surface: `permissions/catalog`/`current`/`set`, `permissions/changed`, `permissions/catalog-changed`; approval dialog from `approval/request` with `approval/decide`; render `intent.kind === "approval"` cards distinctly from tool approvals; audit from `session/event`. |

### P1 — complete session surfaces

| Feature | Integration point |
|---|---|
| Resync (`session/resync`) | Reconnect path: baseline transcript + projections + active stream accumulator; gap detection and re-snapshot. |
| Subagents | Sidebar/agent tree: `subagents/update` for lifecycle, `subagents/list` for tree/catalog, `subagents/transcript` for child conversation view, `subagents/prompt`/`interrupt` for continuable children. |
| Compaction | Status/spinner and summary card: `compaction/update` (start/summary/end/prune) and `compaction/summary` for the latest transaction; correlate with replacement `user/message` surface event. |
| Goals | Goal panel: `goals/state` notifications, `goals/get`, `goals/control` with compare-and-set `GoalRef` (`create`/`edit`/`pause`/`resume`/`complete`/`block`/`clear`); display stale-revision conflicts and re-fetch. |
| Sessions metadata/title/fork/transcript | Session picker/list, title editing (`session/rename` + `session/title` events), transcript viewer/history paging (`session/transcript`), fork action (`session/fork`), `session/updated` notifications; keep ACP session lifecycle intact unless a later slice explicitly migrates it. |
| Queue/steer | Composer queue UI: `queue/list`, `queue/submit` (queue vs steer), `queue/update` (edit/remove/steer), `queue/updated` replacement and durable `agent/inbox/spliced`; `session/cancel` for active turn abort. |

### P2 — jobs (forward-compatible)

`jobs/list`, `jobs/status`, `jobs/output`, `jobs/kill`, and `jobs/event`
expose background work owned by sessions. Build on the same subscription and
feature-manifest machinery; treat absence of `ctx.jobs` as
`FEATURE_UNAVAILABLE`. Never use `jobs.read` (model cursor), only `readAt`.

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
Node 22, no DSH, no `~/.dsh`): discovery schema and `0600` modes; Unix and TCP
transports; env and config option sources; pre-initialize rejection (-32001);
wrong-token and wrong-version rejection (-32001/-32002); successful handshake
and feature manifest/negotiation; `ping`/`features`; subscription filtering
and cursors; mapped `assistant/stream` start/chunk(text, reasoning, tool-call,
usage, finish)/end(committed); `session/event` forwarding; parse/method errors;
unsubscribe; cleanup of listeners, socket, and discovery; zero plugin stdout
bytes. The test uses synthetic payload shapes copied from DSH 0.2.2-rc.5 type
definitions, not a live DSH process.

**Manual verification still required:**

1. Install the bundle into a disposable/real `acp` profile per README and
   restart `dsh --profile acp` (not performed in this slice).
2. Confirm the Cordis loader accepts the row, resolves `acpAppStartup`, and
   reports the plugin active; confirm `--help` does not bind the sideband.
3. Connect a client using discovered socket/token and verify real
   `agent/assistant-stream` frames and `session/event` payloads match the
   contract, including assistant-stream attempt lifecycle across retries and
   cancellation.
4. Confirm cleanup on ACP disconnect/SIGTERM removes the socket and discovery
   file and leaves ACP stdout pure.
5. Check plugin display metadata/icon rendering in the Plugin Manager
   (locale files and SVG are present; visual rendering not verified).

**Residual risks / open points:**

- **Real DSH loader/module shape:** the package exports named `name`,
  `inject`, `apply`; the loader unwraps module namespace/default and resolves
  row `inject`. This follows DSH source but was not executed in a real DSH.
- **No e2e coverage of planned features:** their contracts derive from
  installed 0.2.2-rc.5 source APIs; service names/methods could change across
  DSH versions. `engines.dsh` is pinned to `>=0.2.2-rc.5 <0.3.0`; re-verify on
  upgrade.
- **Discovery file collision:** one well-known discovery path per user; two
  concurrent ACP processes share it (last writer wins). Socket paths include
  the PID so sockets do not collide, but clients using the default discovery
  file see only the latest process. Multi-instance deployments should set
  `DSH_SIDEBAND_DISCOVERY`/`DSH_SIDEBAND_SOCKET` per instance.
- **Same-user trust:** socket and discovery are `0600` and token-protected,
  but any same-UID process can read the discovery token and drive all
  sideband mutations once implemented (including approvals/questions). This is
  the same trust boundary as the user's terminal/workspace; do not expose the
  socket file or discovery file to other users.
- **Outbound size:** durable events with large embedded assistant streams can
  exceed the inbound line cap; clients must size read buffers accordingly.
- **Dependency-free constraint for future mutations:** planned queue/steer,
  questions answers, and fork creation need DSH value helpers (e.g.
  `createUserMessage`) or Host service calls. The scaffold avoids
  `@deepseek-ai/*` imports; a later slice must either declare explicit peer
  dependencies or route through existing Host services, and retest.
- **Feature manifest is advisory for planned features:** `servicesAvailable`
  reflects optional `ctx.get()` presence at handshake/query time, not full
  readiness of the unimplemented handlers.
- **No Go changes in this slice:** Crush's sideband client, reconnect UX, and
  rendering integration are pending and must treat ACP as the existing
  baseline until tested end to end.
