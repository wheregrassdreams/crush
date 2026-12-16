# `@local/dsh-acp-completion`

Host-only DSH bundle for the ACP-completion sideband described in
[`docs/DSH_ACP_SIDEBAND.md`](../../docs/DSH_ACP_SIDEBAND.md).

The plugin listens on a loopback Unix domain socket (or `127.0.0.1` TCP
fallback), authenticates clients with a bearer token, performs the protocol
version/feature-manifest handshake, forwards live assistant-stream frames and
durable session events, and implements the P0, P1, and P2 feature batches:
commands, user questions/plan review, permission presets + observe-only
approval metadata, jobs read/control foundation, subagents, compaction, session
metadata/title/rename/list/transcript, basic snapshot resync, native plan
mode (`plan.get`/`plan.set`/`plan/update` over `ctx.planMode`, including
coalescing pending plan-mode narration notices), goals
(state/control/notifications), queue/steer (list/submit/update/clear +
notifications, with source/internal metadata and user-only clear), and
auxiliary queries (`recap.generate`, `btw.ask`/`btw.cancel` over tool-less
`ctx.llm.stream` side calls with no session/history writes). Its bundle patch
also mounts the shipped
`@deepseek-ai/dsh-tool-ask-user` row (`acp-completion-tool-ask-user`, gated on
`inject: [acpAppStartup]`), so the ACP profile's agent catalog includes the
model-facing `ask_user_question` tool over `ctx.userQuestions`; the sideband's
waterfall answerer supplies the answer path. It writes nothing to stdout: the
`acp` profile reserves stdout for ACP frames. It uses only Node built-ins (no
dependencies, no `@deepseek-ai/*` imports).

## Status: P0 + P1 + P2 incl. plan mode implemented; mock tests + isolated real-DSH e2e

- **Tested (Node 22, mock ctx, no DSH):** discovery file and mode `0600`,
  Unix socket and TCP fallback, bearer-token rejection, protocol-version
  rejection, `initialize`/`ping`/`features`/`subscribe`/`unsubscribe`,
  `agent/assistant-stream` mapping (`start`, `chunk` text/reasoning/tool-call/
  usage/finish, `end` committed), `session/event` forwarding, subscription
  filtering, cleanup through `ctx.effect`, stdout silence, P0 features:
  - commands list/execute (success, error, unmatched, thrown, `$/cancel_request`
    abort), `commands/changed`, `/compact` `/plan` `/goal` `/permission`
    `/feedback` descriptors;
  - `userQuestions/request` server→client request, blocking waterfall answerer,
    answer via JSON-RPC response or `userQuestions/answer`, validation, cancel,
    timeout, abort, disconnect/close cleanup, continued `callId` answers, and
    `userQuestions/resolved` / `userQuestions/cancelled`;
  - `permissions.catalog`/`current`/`set`, unknown/reserved preset rejection,
    `permissions/catalog-changed`, `permissions/changed`, and observe-only
    `approval/request` metadata that delegates to the existing approval chain
    (no sideband approval decision);
  - `jobs.list`/`get`/`output` (non-consuming `readAt` only)/`kill`,
    registry and durable `jobs/event`, and typed `FEATURE_UNAVAILABLE` when
    `ctx.jobs` is absent;

  and P1 features:
  - subagents: `subagents/update` start/end/catalog/status notifications,
    `subagents.list`, `subagents.transcript` membership/paging,
    `subagents.prompt` (queue/steer, content parts, cancellation, error
    mapping), `subagents.interrupt`;
  - compaction: `compaction/update` start/summary/end/prune with statuses,
    live `compaction/summaryChunk` from `llm/stream`, `compaction.summary`
    active/completed/failed/cancelled/no-compaction silence;
  - sessions: `sessions.list`, `sessions.metadata`, `session/metadata`,
    `sessions.rename`, `sessions.transcript` log/surface paging, and
    `sessions/updated` title/lifecycle/status/error/flush notifications;
    `test/sessions-perf.mjs` covers bounded cold-read concurrency, single-flight
    list coalescing, revision-checked caching, event/title invalidation,
    deterministic order, and corrupt/missing errors;
  - resync: `resync` snapshot (subagents/compaction/session-meta/plan/cursors/
    limits) and `session/resync` per-session snapshot with `afterSeq`;
  - plan mode: `plan.get`, `plan.set` (committed/queued/pending/cancelled/
    noop), deduped `plan/update` notifications from durable `plan/mode` and
    projection changes, projection fallback, `plan` resync snapshot, pending
    plan-mode narration coalescing (p2), typed errors and absent-service
    `FEATURE_UNAVAILABLE` (`services: ["planMode"]`);

  and P2 features (`test/p2.mjs`):
  - goals: `goals.get`, `goals.control` (`create`/`edit`/`pause`/`resume`/
    `complete`/`block`/`clear`/`disarm` with CAS `GoalRef`), `goals/update`
    full-`GoalView` notifications deduped across durable `goal/change`,
    `goal/changed`, and `goal/activation-changed`, `goals/activation`,
    projection fallback, typed `GOAL_*` error mapping, `/goal` via
    `commands.execute`, and absent-service `FEATURE_UNAVAILABLE`;
  - queue/steer: `queue.list`, `queue.submit` queue/steer with explicit frozen
    DSH `UserMessage` and request-id idempotency, image admission + model
    capability check, `$/cancel_request` abort, `queue.update`
    edit/remove/steer with steer-unavailable checks and internal-item
    rejection (`QUEUE_ITEM_INTERNAL`), `queue.clear`/`queue.cancel` clearing
    only user-facing prompts while preserving internal/context notices, and
    `source`/`internal` metadata on snapshot items, `queue/updated` deduped
    snapshots from durable `agent/inbox/spliced` and live
    `agent/inbox/inserted|claimed|discarded`, typed errors, and absent
    agents/attachments `FEATURE_UNAVAILABLE`;
  - listener/socket/discovery cleanup and zero stdout bytes across all P2
    scenarios.

  and auxiliary query features (`test/aux.mjs`):
  - `recap.generate`: last-6-exchange activity collection (tool/chrome
    skipped), 6000-character newest-first budget, DSH TUI recap prompt with a
    frozen tool-less single-user-message request (provider/model/effort/
    sampling/stop/system/sessionId, agent selection fallback), JSON parse with
    stray prose, raw-text/missing-summary fallback, empty-title omission,
    `force` validation/ignore, `RECAP_NO_ACTIVITY`, `EMPTY_RESPONSE`, finish/
    stream error mapping, invalid params, absent session, and
    `$/cancel_request` abort;
  - `btw.ask`: derived history via `session.deriveMessages()` (durable-event
    fallback), unresolved tool-call split and open-step pending bullets
    (one-line, 400-char clip), seeded side-branch `agents.withInitiator`
    attribution without mutating the live session, multi-block text answer
    accumulation excluding reasoning, no tools/session writes/main-turn
    interruption, side-thread history window (last 4 pairs), omitted counts,
    24,000-char total and 8,000-char per-answer budgets with surrogate-safe
    clipping, and follow-up prompt wrapping;
  - `btw.cancel`: requestId-specific and session-wide abort, independent
    concurrent asks, unknown-cancel no-op, `$/cancel_request` by JSON-RPC id,
    `CANCELLED` settlement, and active-map cleanup;
  - typed `FEATURE_UNAVAILABLE` for missing `llm` (`["llm"]`), missing `agents`
    (`["agents"]`), both (`["llm", "agents"]`), and a present `llm` without
    `stream`, plus listener/socket/discovery cleanup and zero stdout bytes.
- **Verified against a real DSH process (isolated e2e, no model request):**
  `test/e2e-real-dsh.mjs` runs against DSH `0.2.2-rc.5` with temp
  `HOME`/`DSH_HOME`/XDG dirs and verifies Cordis loader mounting plus
  `inject: [acpAppStartup]` gating for both rows; `--dump-config` shows the
  `acp-completion-tool-ask-user` row; `--help` activates neither the sideband
  nor `ask_user_question`; the live agent tool catalog includes
  `ask_user_question` (and `exit_plan_mode`), observed with a test-only probe
  bundle in the isolated profile without sending a model prompt;
  discovery/socket permissions and bearer auth; the fifteen-feature ready
  manifest (`streaming`, `session-events`,
  `resync`, `commands`, `user-questions`, `permissions`, `subagents`,
  `compaction`, `goals`, `plan`, `sessions`, `queue`, `jobs`, `recap`, `btw`)
  with all thirteen service-backed features reporting
  `servicesAvailable: true`; subscription to all twelve implemented channels;
  ACP `session/new`/`session/close`; live
  `session/event`, `permissions/changed`, and `sessions/updated`
  notifications; commands, permissions, jobs, read-only `goals.get` /
  `queue.list`, `plan.get`/`plan.set` with `plan/mode` events and
  `plan/update`, and a typed missing queue item error; P1
  `sessions.list`/`metadata`/detail/transcript (log + surface)/rename and
  title notifications; no-compaction `compaction.summary`; empty
  `subagents.list`; `resync`/`session/resync` snapshots with limits; and the
  `recap`/`btw` manifest entries (`services: ["llm", "agents"]`) with live
  `servicesAvailable: true`. See
  [`docs/DSH_ACP_SIDEBAND_E2E.md`](../../docs/DSH_ACP_SIDEBAND_E2E.md) for
  the full run report.
- **Still not exercised in real DSH (model/turn-driven paths):** live
  `assistant/stream` frames and broader durable message/tool/compaction
  events, subagent lifecycle/prompt/interrupt/transcript with a real child,
  compaction start/summary/end/prune and live `llm/stream` summary chunks,
  approval waterfall ordering with `dsh-acp`, interactive
  `userQuestions/request`/answer flow (tool registration and the mock answerer
  are verified, but no model-driven question has been sent), active background
  `jobs` lifecycle,
  successful `permissions.set`, matched/abortable `commands.execute`, goal
  mutations/arming (`goals.control`/`/goal`), queue submit/update/clear and
  image admission (`queue.*`), actual model-provider calls for
  `recap.generate`/`btw.ask` (request construction, parsing, cancellation, and
  no-write behavior are covered by the fake `ctx.llm.stream` tests in
  `test/aux.mjs`), cold/persisted `sessionQuery` reads, and TCP fallback on a
  real DSH process (TCP and all P2 mutations are covered by the mock tests).
  Those payload shapes come from the installed DSH `0.2.2-rc.5`
  sources and the mock tests. Goal mutations are intentionally not e2e-mutated
  without a model/provider because arming a goal can wake the goal-round
  driver.
- **Planned (advertised as `planned` in the handshake):** none currently; plan
  mode, goals, queue/steer, and recap/btw are `ready`, while session
  fork/cancel/rewind remain unimplemented and are not advertised. Full journal
  replay and active
  assistant-stream resync baseline are not included (basic snapshot only);
  `session/list` pagination and message-aligned transcript paging are not yet
  implemented. Queue is live-Agent only (no cold resume, empty continuation
  prompts, or file-receipt parts).

## Files

| File | Purpose |
|---|---|
| `package.json` | Bundle manifest (`dsh.bundle.patch`, ESM entry, locale/icon exports, `engines.dsh`). |
| `cordis.patch.yml` | Inserts `acp-completion-sideband` and `acp-completion-tool-ask-user` (`@deepseek-ai/dsh-tool-ask-user`), both with `inject: [acpAppStartup]`; does not touch `acp` or disable any row. |
| `index.js` | Cordis plugin (`name`, `inject = []`, `apply(ctx, config)`), sideband server, event mapping, cleanup. |
| `test/smoke.mjs` | Dependency-free Node 22 smoke test with a mock ctx (P0/P1). |
| `test/p2.mjs` | Dependency-free Node 22 P2 test for goals, plan mode (get/set/events/projection/resync), and queue/steer with a mock ctx. |
| `test/aux.mjs` | Dependency-free Node 22 test for `recap.generate` and `btw.ask`/`btw.cancel` with a fake `ctx.llm.stream`/live Agent/Session (activity/budgets, prompt/parse, history split/history budgets, errors, cancellation, absent services). |
| `test/sessions-perf.mjs` | Dependency-free Node 22 test for `sessions.list` cold-read latency, bounded concurrency, single-flight, caching, and invalidation. |
| `test/e2e-real-dsh.mjs` | Isolated real-DSH e2e test (temp `HOME`/`DSH_HOME`/XDG/runtime; no `~/.dsh` access), including `--dump-config`, `--help` gating, and a temp probe bundle that snapshots the live agent tool catalog. |
| `locale/en.json`, `locale/zh.json` | Plugin Manager title and description. |
| `icon.svg` | Original icon. |

## Configuration and discovery

Explicit plugin config wins over environment variables, which win over
defaults. The row's `config` can hold any of these fields:

| Config field | Env var | Default | Meaning |
|---|---|---|---|
| `transport` | `DSH_SIDEBAND_TRANSPORT` | `unix` on POSIX, `tcp` on Windows | `unix` or `tcp`; anything else uses the platform default. |
| `socketPath` | `DSH_SIDEBAND_SOCKET` | `$XDG_RUNTIME_DIR/dsh-acp-completion-<uid>-<pid>.sock` (else `os.tmpdir()`) | Unix socket path (mode `0600`). |
| `tcpPort` | `DSH_SIDEBAND_TCP_PORT` | `0` (ephemeral) | Loopback TCP port; host is always `127.0.0.1`. |
| `token` | `DSH_SIDEBAND_TOKEN` | random 256-bit base64url | Bearer token required by `initialize`. |
| `discoveryFile` | `DSH_SIDEBAND_DISCOVERY` | `$XDG_RUNTIME_DIR/dsh-acp-completion-<uid>.json` (else `os.tmpdir()`) | Discovery file path (mode `0600`); `false`/`off` disables writing. |
| `discovery` | — | `true` | Set `false` to disable the discovery file. |
| `maxMessageBytes` | `DSH_SIDEBAND_MAX_MESSAGE_BYTES` | `16777216` (16 MiB) | Inbound NDJSON line limit. |
| `questionTimeoutMs` | `DSH_SIDEBAND_QUESTION_TIMEOUT_MS` | `0` (disabled) | Sideband fallback wait for pending `userQuestions/request`; DSH's own `signal` still applies. |

If an automatically chosen Unix socket path cannot be bound, the plugin falls
back to loopback TCP. An explicitly configured socket path never falls back.

The discovery file is written atomically after the listener is bound and is
removed on cleanup only if it still carries this process's PID and token:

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

For TCP, `transport` is `"tcp"` and `socketPath` becomes `"host": "127.0.0.1",
"port": <number>`. Treat the discovery file and socket as credentials for the
same user.

## Mounted ask-user tool

`cordis.patch.yml` inserts a second Host row in addition to the sideband:

```yaml
- id: acp-completion-tool-ask-user
  name: '@deepseek-ai/dsh-tool-ask-user'
  inject: [acpAppStartup]
```

- `@deepseek-ai/dsh-tool-ask-user` ships with DSH `0.2.2-rc.5` as a
  dependency of `@deepseek-ai/dsh`, so the loader resolves it from the DSH
  installation; the bundle declares no extra dependency.
- The row's `inject: [acpAppStartup]` gates activation to an accepted ACP
  profile invocation. Its plugin also injects `tools` and `userQuestions`
  from `dsh-base`. `dsh --profile acp --help` and non-ACP profiles do not
  register the tool.
- Default blocking mode is used (no row `config`); `ctx.userQuestions` is the
  DSH waterfall answered by this bundle's `user-questions/request` handler
  when a subscribed sideband client is connected. Without an answerer DSH's
  own fail-closed `NO_PROVIDER` path applies.
- The real-DSH e2e verifies the composed config row, the `--help` gate, and
  `ask_user_question` in the live agent tool catalog. A model-driven
  question/answer turn is still not sent (interactive flow remains covered by
  the mock tests).

## Manual installation (not performed in this slice)

Nothing here modified `~/.dsh` or the `acp` profile. To install manually later,
from the repository root:

```sh
# Record the absolute bundle directory.
BUNDLE="$(pwd)/integrations/dsh-acp-completion"

# Install into the acp profile (forwards to pnpm; use file:$BUNDLE if the
# installed pnpm rejects a bare absolute path).
dsh plugin --profile acp add "$BUNDLE"

# Optional: inspect the composed layer without starting ACP.
dsh --profile acp --dump-config | grep -A4 'acp-completion-sideband\|acp-completion-tool-ask-user'

# Restart any running `dsh --profile acp` process to load the new bundle.
```

The profile `package.json` should list `@local/dsh-acp-completion` in
`dsh.profile.bundles` and link the checkout. Remove with:

```sh
dsh plugin --profile acp remove @local/dsh-acp-completion
```

Both rows are gated by `inject: [acpAppStartup]`, so `dsh --profile acp --help`
neither binds a sideband nor registers `ask_user_question`. Install changes
plugin code in the Host process; report actual DSH verification separately from
the mock smoke test.

## Local smoke test

Run with Node 22+ (Node built-ins only; uses `mkdtemp` under `os.tmpdir()`,
never reads or writes `~/.dsh`, and does not start DSH):

```sh
node integrations/dsh-acp-completion/test/smoke.mjs
node integrations/dsh-acp-completion/test/p2.mjs
node integrations/dsh-acp-completion/test/aux.mjs
node integrations/dsh-acp-completion/test/sessions-perf.mjs
# or: cd integrations/dsh-acp-completion && npm test
```

The scripts apply the plugin to a mock ctx, read the discovery file, and
check authentication, handshake features, ping/features, subscription
filtering, every mapped streaming delta kind, committed end reconciliation,
durable `session/event` forwarding, TCP fallback, socket/discovery permissions,
stdout silence, socket/listener cleanup, and the P0/P1/P2 feature matrices
(commands, user questions, permissions/approval metadata, jobs, subagents,
compaction, sessions metadata/title/rename/transcript, resync, plan mode,
goals, queue/steer, recap/btw auxiliary queries, and typed unavailable errors
when services are absent). Successful runs print:

```text
dsh-acp-completion smoke: PASS (unix+tcp, auth/handshake/subscribe/stream/events/cleanup, P0 commands/questions/permissions/approvals/jobs, P1 subagents/compaction/sessions/resync, stdout silent)
dsh-acp-completion p2: PASS (goals state/control/events/errors/absent, plan get/set/pending/events/projection/resync/errors/absent, queue list/submit/update/clear/events/errors/absent, internal queue metadata/clear/coalescing, recap/btw absent, cleanup, stdout silent)
dsh-acp-completion aux: PASS (recap activity/prompt/parse/errors/cancel, btw history/split/tools/cancel, services, cleanup, stdout silent)
dsh-acp-completion sessions-perf: PASS (bounded concurrency, single-flight, cache/invalidation, order/errors, stdout silent)
```

### Session list latency and caching

Live sessions are summarized in memory. Cold sessions prefer DSH
`sessionQuery.observeSession({ projectionMode: 'none' })` (which skips the
replay-clone work of `readSession`) and fall back to `readSession` when
`observeSession` is absent. Cold reads run with bounded concurrency (8 at a
time; logs of 512 KiB or larger use a 2-at-a-time memory-limited sub-pool)
while preserving input/filter order and deterministic sort.

Cold summaries are cached per session and checked against the optional
`sessionPersistence.identity` plus `revision` when available (so an external
log change invalidates without waiting for an event); durable
`session/event`, `session/title`, `session/created`, `session/disposed`, and
`session/flush` events invalidate the affected session immediately, and
agent status transitions clear in-flight list snapshots. Concurrent identical
`sessions.list`/`sessions.metadata` calls coalesce onto one in-flight pass.
The cached base summary is re-stamped with the current `archived` set on each
read, and failed/corrupt reads are never cached. This preserves the documented
SessionSummary fields (`titleSnapshot`, `updatedAt`, `blank`, `seq`, lineage,
and archive filtering) while avoiding repeated full-log reads.

The mock does not exercise Cordis loader row activation or real DSH event
payloads. For real-loader and subscriber coverage without a model request,
run the isolated e2e test (requires Node 22+ and a local DSH
`0.2.2-rc.5`):

```sh
DSH_BIN=/path/to/dsh node integrations/dsh-acp-completion/test/e2e-real-dsh.mjs
```

It uses temp `HOME`/`DSH_HOME`/XDG dirs and never reads or writes `~/.dsh`;
the test also adds a temporary probe bundle to that isolated profile to check
that `ask_user_question` is registered in the agent tool catalog. Model-driven
paths listed under Status remain unexercised.

## Protocol

See [`docs/DSH_ACP_SIDEBAND.md`](../../docs/DSH_ACP_SIDEBAND.md) for the
transport, security model, JSON-RPC framing, event/feature contract, lifecycle,
phasing, and frontend integration points.
