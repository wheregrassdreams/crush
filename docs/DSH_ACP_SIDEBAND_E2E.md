# DSH ACP-completion sideband: real-DSH E2E (2026-12-15)

Isolated end-to-end verification of `integrations/dsh-acp-completion/`
against the real installed DSH `0.2.2-rc.5`, updated for the P1 feature set
(subagents, compaction, sessions metadata/title/list/transcript, basic
snapshot resync). No plugin `index.js` or Go source was edited; the user's
`~/.dsh`, running `dsh --profile acp` process, Nix store, and runtime
directory were not modified.

## Environment

- Worktree: `/tmp/crush-e2e-fix`, branch `fix/sideband-e2e-p1`, base
  `687d2b9b4` (`test(sideband): add isolated real-DSH e2e test and report`,
  which includes plugin P1 in `842e6d7d7`).
- DSH: `/etc/profiles/per-user/zane/bin/dsh` (`dsh --version` =
  `0.2.2-rc.5`), Node v24.22.3
  (`/nix/store/c3whhi07xzraxd4xz0q9ac8f0krcnda1-nodejs-slim-24.22.3/bin/node`;
  not on `PATH` in the test shell, so invoked by absolute path).
- Isolation: the test script creates one `mkdtemp` directory and puts
  all mutable state inside it:
  - `HOME`, `XDG_CONFIG_HOME`, `XDG_CACHE_HOME`, `XDG_DATA_HOME`,
    `XDG_STATE_HOME`;
  - `DSH_HOME` with a manually constructed `profiles/acp`;
  - `XDG_RUNTIME_DIR` (mode `0700`);
  - `DSH_AGENTS_HOME`;
  - explicit `DSH_SIDEBAND_SOCKET` and `DSH_SIDEBAND_DISCOVERY` paths.
- Profile: `package.json` lists bundles `@deepseek-ai/dsh-base`,
  `@deepseek-ai/dsh-acp-app`, `@local/dsh-acp-completion`, and a
  `file:` dependency pointing at the worktree bundle; the bundle is
  linked at `node_modules/@local/dsh-acp-completion`. No pnpm/network
  install was used. `cordis.yml` and `cordis.patch.yml` are empty.
- The temp profile has no provider credentials or user patch; the ACP
  bundle's default `deepseek-official` / `deepseek-v4-flash` route is
  present. No `session/prompt` was sent.

## Exact command

```sh
cd /tmp/crush-e2e-fix
DSH_BIN=/etc/profiles/per-user/zane/bin/dsh \
  /nix/store/c3whhi07xzraxd4xz0q9ac8f0krcnda1-nodejs-slim-24.22.3/bin/node \
  integrations/dsh-acp-completion/test/e2e-real-dsh.mjs
```

## Verified (final run: PASS)

Output of the committed script:

```text
PASS ACP stdio initialize (deepseek-harness-acp protocol 1)
PASS sideband discovery pid=2211269 transport=unix mode=0600
PASS sideband rejects wrong bearer token (-32001 UNAUTHENTICATED)
PASS sideband initialize + feature manifest (10 ready, 8 ready servicesAvailable=true, 2 planned)
PASS sideband ping + live features
PASS sideband subscribe (sub-1, channels=stream,session,commands,user-questions,permissions,jobs,subagents,compaction,session-meta)
PASS sideband rejects planned subscribe channel (goals)
PASS ACP session/new sessionId=f26f169c-bdea-4ed0-9815-3313a739250d
PASS live sideband forwarding (3 session/event, 3 permissions/changed, sessions/updated kind=created)
PASS sideband commands.list (5 commands) + unmatched commands.execute
PASS sideband permissions.catalog + permissions.current + UNKNOWN_PRESET rejection
PASS sideband jobs.list (session=0, global=0)
PASS sideband sessions.list/metadata/transcript + rename/title notifications
PASS sideband compaction.summary (no compaction: active=false, compactionId=null)
PASS sideband subagents.list + subagents/list alias (0 children)
PASS sideband resync (1 session-meta, snapshot-only) + session/resync afterSeq
PASS ACP session/close + sideband unsubscribe
PASS clean shutdown (exit 0, discovery/socket removed)
PASS ACP stdout pure NDJSON (3 frames, no plugin bytes)
PASS dsh stderr empty
dsh-acp-completion real-DSH e2e: PASS (isolated DSH 0.2.2-rc.5; handshake/features/ping/subscribe/events/commands/permissions/jobs/subagents/compaction/sessions/resync/stdout-purity/cleanup)
```

Details:

- **Process/loader/stdio**: Cordis loader mounted
  `acp-completion-sideband` after `acpAppStartup` without errors. ACP
  `initialize` returned `protocolVersion: 1`,
  `agentInfo: {name: "deepseek-harness-acp", version: "0.0.1"}`. All
  ACP stdout lines were valid JSON-RPC 2.0 NDJSON (3 frames:
  `initialize`, `session/new`, `session/close` results); no plugin
  bytes, discovery token, socket path, or sideband text appeared on
  stdout; stderr was empty.
- **Discovery/socket**: discovery file appeared with `schemaVersion: 1`,
  `protocolVersion: 1`, server `@local/dsh-acp-completion` `0.1.0`,
  matching PID, `transport: "unix"`, explicit socket path, 256-bit
  token; discovery file and socket were mode `0600`. Wrong bearer token
  returned `-32001` with `data.code: "UNAUTHENTICATED"` and the
  connection closed.
- **Handshake/manifest**: `requestedFeatures` requested all 10 ready
  features plus both planned features (`goals`, `queue`);
  `negotiatedFeatures` was exactly the 10 ready names in manifest order:
  `["streaming","session-events","resync","commands",
  "user-questions","permissions","subagents","compaction","sessions",
  "jobs"]`. All 10 reported `state: "ready"` with the expected `methods`;
  all 8 service-backed ready features (`resync`, `commands`,
  `user-questions`, `permissions`, `subagents`, `compaction`, `sessions`,
  `jobs`) reported the expected `services` lists and
  `servicesAvailable: true` because the isolated ACP profile mounts all
  optional DSH services. `goals` and `queue` reported
  `state: "planned"` with boolean `servicesAvailable` (both services were
  also present, but the features were excluded from negotiation).
  `limits.maxMessageBytes` was `16777216`. `ping` echoed and `features`
  returned the matching live manifest.
- **Subscribe/events**: `subscribe` with all nine channels
  (`stream`, `session`, `commands`, `user-questions`, `permissions`,
  `jobs`, `subagents`, `compaction`, `session-meta`) and session `"*"`
  returned `sub-1` and empty advisory cursors. A subsequent `subscribe`
  requesting the planned `goals` channel was rejected with `-32602` and
  `data.supported` equal to the nine implemented channels, without
  replacing the live subscription. Creating a live ACP session
  (`session/new`, cwd absolute, `mcpServers: []`) produced 3 durable
  `session/event` frames (`permission/preset`, `sandbox/mode`,
  `approval/policy` with `seq` 0..2), 3 matching `permissions/changed`
  notifications, and a `sessions/updated` notification with
  `kind: "created"` over `session-meta`.
- **Commands**: `commands.list` for the live session returned 5
  descriptors: `compact`, `feedback`, `goal`, `permission`, `plan`;
  `permission` had `source: "@deepseek-ai/dsh-permission-presets"` and
  `inputHint: "<preset>"`. A harmless unmatched `commands.execute`
  returned `{matched: false}`. Note that the manifest uses
  `commands/changed` (slash) for the notification alongside
  `commands.list`/`commands.execute` (dot), matching the protocol doc.
- **Permissions**: `permissions.catalog` with the session returned
  `read-only`/`workspace-write`/`danger-full-access`, default and
  current `workspace-write`; without a session it omitted `current`.
  `permissions.current` returned `workspace-write` / `sandbox:
  "workspace-write"` / `approval: "ask"`. `permissions.set` with
  reserved preset `custom` was rejected with `-32602` and
  `data.code: "UNKNOWN_PRESET"` without state change.
- **Jobs**: `jobs.list` with the session and globally both returned
  `{jobs: []}` (no job was created).
- **P1 sessions**: `sessions.list` returned the live session with
  `live: true`, `running: false`, `blank: true`, `cwd` equal to the
  workspace, and numeric `createdAt`/`updatedAt`; `session/list` with
  `cwd` filter included it. `sessions.metadata` with the session id
  returned one matching summary and reported a missing id as `-32005`
  (`data.code: "SESSION_NOT_FOUND"`). `session/metadata` returned the
  header id, `live: true`, `liveAgent: true`, and matching summary.
  `sessions.transcript` returned `live: true`, 3 ascending durable events,
  `hasMore: false`, numeric `cursor`, and an `afterSeq` page containing
  only later seqs; `session/transcript` with `view: "surface"` also
  succeeded. `sessions.rename` returned the new title, numeric `seq`, and
  updated metadata, emitted the durable `session/title` event and a
  `sessions/updated` (`kind: "title"`) notification; whitespace-only
  titles were rejected with `-32602` (`SESSION_TITLE_INVALID`).
- **P1 compaction**: `compaction.summary` for the fresh session returned
  exactly `{sessionId, active: false, compactionId: null}` (no
  compaction transaction).
- **P1 subagents**: `subagents.list` for the fresh parent session
  returned matching `sessionId`/`parentSessionId` and `entries: []`;
  the `subagents/list` alias with `sessionId` and `recursive: false`
  also returned no children.
- **P1 resync**: `resync` with `sessions: [sessionId]` returned an
  `rs-N` id, numeric `generatedAt`, all three channels
  (`subagents.entries: []`, `compaction.snapshots: []`,
  `session-meta.sessions` with the renamed title), a numeric cursor for
  the session, and the exact snapshot-only limits (`snapshotOnly: true`,
  `fullJournalReplay: false`, `assistantStreamBaseline: false`).
  `resync` with `channels: ["session-meta"]` and no session filter
  returned `sessions: ["*"]` and only that channel. A `resync` with
  channel `stream` was rejected with `-32602` and
  `data.supported: ["subagents","compaction","session-meta"]`.
  `session/resync` with `sessionId` and `afterSeq: 0` returned the
  header, title/titleSnapshot, only events with `seq > 0`, `hasMore:
  false`, cursor, metadata, all three channel snapshots, and the same
  limits.
- **Shutdown/cleanup**: ACP `session/close` returned `{}`, sideband
  `unsubscribe` returned `{subscriptionId: null}`, stdin EOF exited
  cleanly with code 0, and the discovery file and socket were removed.
  The script removed its temp directory (0 leftover
  `dsh-sideband-e2e-*` directories before and after). The user's real
  `~/.dsh/profiles/acp` content/size/mtime checksum was identical before
  and after (`66cf40e3...`), and the user's existing `dsh` processes
  (including the running `--profile acp`) were untouched.

## Blockers / findings

- No blockers or plugin defects found in the exercised paths; no plugin
  source change was needed.
- The P1 feature manifest and handlers match the protocol document. The
  test expectation was corrected from the pre-P1 six-feature set to the
  ten ready features plus `goals`/`queue` planned, and the manifest's
  notification method is `sessions/updated` (slash), matching the plugin
  and protocol doc.
- All optional DSH services referenced by ready and planned feature
  manifests resolve in the isolated ACP profile, so all eight ready
  service-backed features report `servicesAvailable: true`.
- No pnpm or network install was needed; a local `node_modules` symlink
  plus `file:` dependency in the isolated profile was sufficient.

## Residual risks / not exercised

- Actual live `assistant/stream` frames and broader durable
  message/tool/compaction `session/event` payloads require
  `session/prompt` and a real model/API key; only the streaming
  handshake/subscription and session-creation events were verified here.
- Subagent lifecycle paths (`subagents/update` start/end/catalog/status,
  `subagents.prompt`, `subagents.interrupt`, `subagents.transcript` with
  a real child) were not triggered because the temp profile has no model
  turn or subagent run; only empty `subagents.list`/alias and resync
  snapshots were verified.
- Compaction transitions (`compaction/update` start/summary/end/prune and
  live `compaction/summaryChunk` from `llm/stream`) were not triggered;
  only the no-compaction `compaction.summary` and empty resync snapshot
  paths were verified.
- Approval waterfall observation (`approval/request`), interactive
  `userQuestions/request`/answer flow, active background `jobs` lifecycle
  (`jobs.get`/`output`/kill/events), successful `permissions.set`,
  matched/abortable `commands.execute`, and cold/persisted `sessionQuery`
  paths were not triggered (they need a model-driven turn, a live job, or
  persisted sessions).
- Unix socket transport was verified; TCP fallback remains covered only
  by the mock smoke test. `servicesAvailable: true` for P1 features is
  asserted for this DSH 0.2.2-rc.5 profile; a profile missing optional
  services would need those assertions relaxed to typed
  `FEATURE_UNAVAILABLE` checks. The user's real profile/provider
  configuration was intentionally not exercised.

## P2 update (goals + queue/steer read-only, 2026-12-15)

Re-ran the isolated e2e against the P2 branch in `/tmp/crush-plugin-p2`
with Node `v22.22.2` and
`/nix/store/za6gf39bfiiirmflav2sd8qiz7q1x5jm-dsh-0.2.2-rc.5/bin/dsh`,
using the same temp `HOME`/`DSH_HOME`/XDG/runtime isolation and no model
request:

```sh
DSH_BIN=/nix/store/za6gf39bfiiirmflav2sd8qiz7q1x5jm-dsh-0.2.2-rc.5/bin/dsh \
  /nix/store/qbj1w0y8ilv183jhdv2ws6dfhzph680p-nodejs-22.22.2/bin/node \
  integrations/dsh-acp-completion/test/e2e-real-dsh.mjs
```

Observed PASS lines include: 12 ready features with 10
`servicesAvailable: true` (goals methods `goals.get`/`goals.control`/
`goals/update`/`goals/activation`; queue methods `queue.list`/
`queue.submit`/`queue.update`/`queue.clear`/`queue.updated`), 11 subscribed
channels (adding `goals` and `queue`), rejection of unknown channel
`bogus`, `goals.get` returning `{sessionId, goal: null}` for a fresh live
session, invalid `goals.control` action rejected with `-32602`, `queue.list`
returning the empty snapshot `{sessionId, running: false, nextTurn: [],
nextStep: [], items: []}`, and `queue.update` of a missing item returning
`-32005` with `data.code = "QUEUE_ITEM_NOT_FOUND"`. Clean shutdown,
discovery/socket removal, ACP stdout purity, and empty stderr still passed.
Goal/queue mutations and model-driven paths remain covered only by the mock
tests (`test/p2.mjs`) so this run does not wake a model turn or mutate the
isolated profile sessions; no `~/.dsh` files were touched.

## Ask-user tool update (2026-12-15)

Added `acp-completion-tool-ask-user` (`@deepseek-ai/dsh-tool-ask-user`) to
`integrations/dsh-acp-completion/cordis.patch.yml`, gated on
`inject: [acpAppStartup]`, so the ACP profile's agent catalog exposes
`ask_user_question`. Re-ran the isolated real-DSH e2e in
`/tmp/crush-ask-user-tool` (branch `fix/ask-user-tool`, base `d69228b5b`) with
DSH `0.2.2-rc.5` (`/etc/profiles/per-user/zane/bin/dsh`) and Node `v24.22.3`
(`/nix/store/c3whhi07xzraxd4xz0q9ac8f0krcnda1-nodejs-slim-24.22.3/bin/node`).
The same temp `HOME`/`DSH_HOME`/XDG/runtime isolation was used; the profile
also includes a test-only probe bundle created inside the temp run directory
that writes the global tool catalog to a temp file whenever `tools/change`
fires. No `~/.dsh` file or running DSH profile was touched, and no model
prompt was sent.

```sh
cd /tmp/crush-ask-user-tool
DSH_BIN=/etc/profiles/per-user/zane/bin/dsh \
  /nix/store/c3whhi07xzraxd4xz0q9ac8f0krcnda1-nodejs-slim-24.22.3/bin/node \
  integrations/dsh-acp-completion/test/e2e-real-dsh.mjs
```

Output (`PASS`):

```text
PASS --dump-config shows acp-completion-tool-ask-user row
PASS --help skips sideband and ask_user_question (acpAppStartup gate)
PASS ACP stdio initialize (deepseek-harness-acp protocol 1)
PASS sideband discovery pid=2876942 transport=unix mode=0600
PASS ask_user_question registered in agent tool catalog (30 tools)
PASS sideband rejects wrong bearer token (-32001 UNAUTHENTICATED)
PASS sideband initialize + feature manifest (12 ready, 10 ready servicesAvailable=true)
PASS sideband ping + live features
PASS sideband subscribe (sub-1, channels=stream,session,commands,user-questions,permissions,jobs,subagents,compaction,session-meta,goals,queue)
PASS sideband rejects unknown subscribe channel (bogus)
PASS ACP session/new sessionId=1a50a685-dd2d-4f7e-9cde-6f002f3e3c78
PASS live sideband forwarding (3 session/event, 3 permissions/changed, sessions/updated kind=created)
PASS sideband commands.list (5 commands) + unmatched commands.execute
PASS sideband permissions.catalog + permissions.current + UNKNOWN_PRESET rejection
PASS sideband goals.get + queue.list + missing queue item error
PASS sideband jobs.list (session=0, global=0)
PASS sideband sessions.list/metadata/transcript + rename/title notifications
PASS sideband compaction.summary (no compaction: active=false, compactionId=null)
PASS sideband subagents.list + subagents/list alias (0 children)
PASS sideband resync (1 session-meta, snapshot-only) + session/resync afterSeq
PASS ACP session/close + sideband unsubscribe
PASS clean shutdown (exit 0, discovery/socket removed)
PASS ACP stdout pure NDJSON (3 frames, no plugin bytes)
PASS dsh stderr empty
dsh-acp-completion real-DSH e2e: PASS (isolated DSH 0.2.2-rc.5; dump-config/help-gate/ask_user_question-catalog/handshake/features/ping/subscribe/events/commands/permissions/goals/queue/jobs/subagents/compaction/sessions/resync/stdout-purity/cleanup)
```

Details:

- **Row/config**: `--dump-config` (no stderr, empty probe file) includes:

  ```yaml
  - id: acp-completion-tool-ask-user
    name: '@deepseek-ai/dsh-tool-ask-user'
    inject:
      - acpAppStartup
  ```

  The package resolves from the DSH installation (it is a dependency of
  `@deepseek-ai/dsh`), so the bundle declares no extra dependency. The row
  uses the tool's default blocking mode and leaves all `acp`/`dsh-base` rows
  untouched.
- **`--help` gate**: `dsh --profile acp --help` exited 0 with no discovery
  file and no `ask_user_question` in the probe catalog snapshot, confirming
  the `acpAppStartup` gate (the probe bundle itself activates on `tools` and
  wrote the available pre-startup tools without the ask-user row).
- **Catalog**: On the accepted `dsh --profile acp` run, the probe file showed
  30 global tool schemas including `ask_user_question` and `exit_plan_mode`
  (previously only `exit_plan_mode` was present). Sideband handshake,
  features, channels, session and cleanup checks all still passed; ACP
  stdout remained pure NDJSON (3 frames) and stderr was empty.
- **Residual risk**: no model prompt was sent, so a live model tool call and
  interactive `userQuestions/request`/answer turn remain covered by the mock
  tests (tool registration and the sideband answerer path are verified
  separately). If a future DSH release stops shipping
  `@deepseek-ai/dsh-tool-ask-user` in the `@deepseek-ai/dsh` installation,
  the bundle would need an explicit dependency or profile-level install; the
  e2e would catch the loader failure.
