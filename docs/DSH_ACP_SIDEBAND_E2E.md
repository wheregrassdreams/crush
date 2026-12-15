# DSH ACP-completion sideband: real-DSH E2E (2026-12-15)

Isolated end-to-end verification of `integrations/dsh-acp-completion/`
against the real installed DSH `0.2.2-rc.5`. No plugin `index.js` or Go
source was edited; the user's `~/.dsh`, running `dsh --profile acp`
process, Nix store, and runtime directory were not modified.

## Environment

- Worktree: `/tmp/crush-sb-e2e`, branch `test/sideband-e2e`, base
  `8afd569ae` (`feat(sideband): support inbound userQuestions requests
  and client calls`).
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
cd /tmp/crush-sb-e2e
DSH_BIN=/etc/profiles/per-user/zane/bin/dsh \
  /nix/store/c3whhi07xzraxd4xz0q9ac8f0krcnda1-nodejs-slim-24.22.3/bin/node \
  integrations/dsh-acp-completion/test/e2e-real-dsh.mjs
```

The config composition was also checked read-only first with an
equivalent temp environment:

```sh
dsh --profile acp --dump-config
# composed tree contains:
# - id: acp-completion-sideband
#   name: '@local/dsh-acp-completion'
#   inject: [acpAppStartup]
#   config: {}
```

## Verified (final run: PASS)

Output of the committed script:

```text
PASS ACP stdio initialize (deepseek-harness-acp protocol 1)
PASS sideband discovery pid=1966232 transport=unix mode=0600
PASS sideband rejects wrong bearer token (-32001 UNAUTHENTICATED)
PASS sideband initialize + feature manifest (6 ready, 4 ready servicesAvailable=true, 6 planned)
PASS sideband ping + live features
PASS sideband subscribe (sub-1, channels=stream,session,commands,user-questions,permissions,jobs)
PASS ACP session/new sessionId=bc3aa190-b545-4d27-8b87-e03cf5018b41
PASS live sideband forwarding (3 session/event, 3 permissions/changed)
PASS sideband commands.list (5 commands) + unmatched commands.execute
PASS sideband permissions.catalog + permissions.current + UNKNOWN_PRESET rejection
PASS sideband jobs.list (session=0, global=0)
PASS ACP session/close + sideband unsubscribe
PASS clean shutdown (exit 0, discovery/socket removed)
PASS ACP stdout pure NDJSON (3 frames, no plugin bytes)
PASS dsh stderr empty
dsh-acp-completion real-DSH e2e: PASS ...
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
- **Handshake/manifest**: `requestedFeatures` included the six ready
  names plus planned `resync`; `negotiatedFeatures` was exactly
  `["streaming","session-events","commands","user-questions",
  "permissions","jobs"]` (planned `resync` excluded). All six are
  `state: "ready"`; `commands`, `user-questions`, `permissions`, and
  `jobs` reported `servicesAvailable: true` against the real mounted
  DSH services. `resync`, `subagents`, `compaction`, `goals`,
  `sessions`, and `queue` are `state: "planned"`. Limits advertised
  `maxMessageBytes: 16777216`. `ping` echoed and `features` returned the
  live manifest.
- **Subscribe/events**: `subscribe` with all six channels and session
  `"*"` returned `sub-1` and empty advisory cursors. Creating a live ACP
  session (`session/new`, cwd absolute, `mcpServers: []`) produced 3
  durable `session/event` frames (`permission/preset`,
  `sandbox/mode`, `approval/policy` with `seq` 0..2) and 3 matching
  `permissions/changed` notifications over the sideband.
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
- **Shutdown/cleanup**: ACP `session/close` returned `{}`, sideband
  `unsubscribe` returned `{subscriptionId: null}`, stdin EOF exited
  cleanly with code 0, and the discovery file and socket were removed.
  The script removed its temp directory. The user's real
  `~/.dsh/profiles/acp` checksums were identical before and after, and
  the user's existing `dsh --profile acp` process was not touched.

## Blockers / findings

- No blockers or plugin defects found in the exercised paths.
- No pnpm or network install was needed; a local `node_modules` symlink
  plus `file:` dependency in the isolated profile was sufficient.
- **Suggested follow-up (not changed in this slice)**:
  - Update `integrations/dsh-acp-completion/README.md`, whose "Status"
    still says "tested only against a mock ctx" / loader not tested with
    a real DSH process; link this report and optionally add a
    `test:e2e` package script.
  - Consider documenting the explicit `DSH_SIDEBAND_SOCKET` /
    `DSH_SIDEBAND_DISCOVERY` isolation requirement for tests that share
    an `XDG_RUNTIME_DIR` with a real profile.

## Residual risks / not exercised

- Actual live `assistant/stream` frames and broader durable
  message/tool `session/event` payloads require `session/prompt` and a
  real model/API key; only the streaming handshake/subscription and
  session-creation events were verified here.
- Approval waterfall observation (`approval/request`), interactive
  `userQuestions/request`/answer flow, active background `jobs` lifecycle
  (`jobs.get`/`output`/kill/events), successful `permissions.set`,
  and abortable `commands.execute` were not triggered (they need a
  model-driven turn or a live job).
- Unix socket transport was verified; TCP fallback remains covered only
  by the mock smoke test. The user's real profile/provider configuration
  was intentionally not exercised.
