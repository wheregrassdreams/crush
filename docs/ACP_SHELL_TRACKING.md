# ACP shell migration — tracking

Companion to `docs/ACP_FRONTEND.md` (target architecture) and
`docs/ACP_SHELL.md` (migrate / rebuild / delete disposition).

## Status board

| Slice | Feature | Disposition | Status | Notes |
|---|---|---|---|---|
| V1 | client/server mode | delete | **done** (`cc0c695`) | 149 files; no ACP equivalent |
| V2 | LSP | delete full vertical (≈5.5k LOC) | **done** (`41428e3`) | net −5,865 LOC; local diagnostics deferred post-V7 |
| V3a | MCP frontend | migrate config → `session/new.mcpServers`; delete status/auth/toggles/channels UI | **done** (`1c2471a`) | net −2,252 LOC; config editor; no mid-session changes |
| V3b | MCP runtime | delete | **done inside V6b** | went with `internal/agent` |
| V4 | skills / slash | migrate to `available_commands_update` | **done** (`edfcb6a`) | net −711 LOC; palette merges agent commands; no local fallback |
| V5a | model picker + auth UI | migrate to config options + `authenticate` | **done** (`3659ab3`) | net −4,247 LOC; 49 files |
| V5b | provider stack | delete | **done inside V6b/V7b** | fantasy in V6b, catwalk/oauth in V7b |
| V6a-1 | `!` + context files wiring | bang/contextfiles into `ACPWorkspace`, capability-gated `systemPrompt` | **done** (`c3105be`) | `isFirstMessage` removed |
| V6a-2 | frontend cutover | `toolmeta` carve, ACP-only boot | **done** (`3c84626`) | UI no longer depends on `agent`/`app` |
| V6b | runtime deletion | delete agent/app/hooks/shell/shellconfig/pinentry/sshaskpass/ACP server | **done** (`14e786d`) | −39.3k non-test / −36.7k test .go LOC; fantasy gone |
| V7a | session UI + history | switcher/titles, local prompt history, derived modified files | **done** (`3bcbbdb`) | `internal/db`/`history`/`filetracker` still present for V7b |
| V7b | persistence | delete DB, history, tracker, telemetry, providers | **done** (`c90ec59`..`7268fb2`) | −32,668 LOC |
| F1 | resume correctness | fix replay, timestamps, ordering, capabilities | **done** (`1ba60fb`) | prerequisite for V7a |

## Parallelism rules

1. **One writer per worktree.** Parallel slices use
   `git worktree add ../crush-acp-<slice> acp-frontend`. The main worktree
   has one active writer at a time.
2. **Never `git add -A` / `git commit -a` while another agent is active.**
   Stage explicit paths. (We lost a mixed commit to this once; see below.)
3. **Inventory tasks are read-only.** They write only to `/tmp/plan-*.md`
   and never edit the repo or run git.
4. **Merge order** after review: V2 → V4 → V3 → V5 → V6 → V7 (small and
   isolated first, entangled ones last), one at a time, rebuilding between.
5. **Every slice's definition of done** (from `ACP_SHELL.md`):
   `go build ./...`, `go vet` on ui/workspace/acp, ACP end-to-end tests
   against `test/acp-mockagent`, a pty boot capture, `gofmt -l` clean,
   one semantic commit.

## Findings from inventories

### V3 (MCP)

- **V3 cannot be one commit.** The migration is small; deleting the runtime
  does not compile while `internal/agent/tools/mcp` still has 34 importers
  (20 non-UI, 12 agent-side) and config fields it reads (`init.go` alone has
  68 OAuth references; repo-wide 46 `.OAuth`, 30 `ChannelReply`). Split into
  **V3a** (frontend surface + migration) and **V3b** (runtime, must land with
  or after V6).
- The sidebar/landing MCP panels are already gated off in ACP mode, so there
  is nothing to migrate there — but `drawSessionDetails` (`ui.go:6631`) is
  **not** gated and renders an "MCPs / None" column forever in compact mode.
- Workspace MCP surface shrinks 17 → 2 methods: keep
  `MCPSetServerConfigDisabled` and add a transport-capability query.
- Two real bugs in `ACPWorkspace` found while planning: `Config()` returns a
  stale snapshot after `SetConfigFields` swaps the store pointer, and the three
  config mutators are silent no-ops. Both matter to V5 as well.
- SDK traps to design around: `McpServer.MarshalJSON` emits `[]byte{}` for an
  all-nil element (corrupts the array); stdio decoding requires both `args` and
  `env` keys; `NewSessionRequest.McpServers` has no `omitempty`, so nil becomes
  `null` and breaks an ACP e2e fixture.
- Env/arg/url/header expansion stays client-side: ACP performs no expansion, so
  the `Resolved*` helpers survive V3a.

### V7 (sessions/persistence)

- Split **V7a** (UI/workspace/cmd migrate, build green) and **V7b** (delete
  `internal/db`, history, tracker; blocked on V6 because `agent`/`app`/`acp
  server` still read them).
- Bugs found in the current ACP workspace, worth fixing before the UI work:
  - `CreateSession` writes `UnixMilli` while the session UI formats seconds
    (`time.Unix(UpdatedAt, 0)`), so rows render as year ~57000.
  - `mergeAgentSessions` skips IDs already known, so agent titles and
    `UpdatedAt`/`Cwd` never reach the UI; `ListSessions` is oldest-first, so
    `-C` resumes the oldest session.
  - `Initialize` discards `AgentCapabilities`, so `loadSession`/`list`/
    `delete` cannot be gated; a `-32601` becomes a dead sessions dialog.
  - Replay is broken under load: the pump starts after `session/load`, the
    per-session channel silently drops when full, `replay` is never reset (a
    live user chunk duplicates the prompt), and `loaded` is set before the RPC
    so one failure bricks the session.
  - `resumeCommand` omits `--acp-agent`, so relaunch falls back to the local
    backend.
  - `session_info_update` is unhandled and the UI always passes the title
    "New Session".
  - Modified files: `ACPWorkspace` ignores `ToolCall.Locations`, `Kind` and
    `ToolCallContent.Diff`.
- Prompt history currently scans every session; replacement is one JSONL in
  the data directory (`internal/prompthistory`).
- Deletions ≈ −7.2k LOC; `internal/message/message.go` is entirely the SQL
  service and goes, while `Message` lives in `content.go`.

### V5 (models / auth)

- Split **V5a** (UI + workspace capabilities, builds today, net ≈ −4,500 LOC)
  and **V5b** (fantasy providers, oauth, `app`/`agent` wiring; blocked on V6).
- Model picker: `dialog/models.go` reads `config.Providers`; it must read a
  `ConfigOption` list from a new `workspace.ConfigHost`. Delete `ModelType`
  (large/small), the Tab toggle, recents (and its `SetConfigField` write), the
  "Configured" badge, and the onboarding branch (ACP never onboards).
- `ACPWorkspace` gaps: `Initialize` discards `AgentInfo`/`AuthMethods` and
  sends no `ClientCapabilities`; `applyConfigOptions` keeps only the current
  value, not the option set; `UpdatePreferredModel` hardcodes the `"model"`
  option id and drops the response; `AgentModel` leaves `CatwalkCfg.Name`
  empty so the sidebar shows nothing; `PermissionSetMode` invents `"ask"`/
  `"code"` instead of using agent-advertised modes.
- Auth: replace 7 dialogs (oauth + 4 provider flows + api-key + auth-method)
  with one `dialog/auth.go` over `authenticate`; `crush login|logout`,
  `internal/login`, `internal/logout` die. Hyper credits, provider-keyed
  themes and reasoning/thinking commands go with them.
- Trap repeated from V3: `ACPWorkspace.Config()` returns a stale `w.cfg`
  pointer after any config write, so the theme dialog silently does not stick.
  Three-line fix, land it in V5a.
- Correction: `internal/ui/model/model_selection.go` and
  `internal/ui/dialog/credential_layout.go` do not exist; the flow is in
  `ui.go`, layout helpers in `dialog/common.go` and `dialog/dialog.go`.

### V2 (LSP)

- Delete the full vertical, not just panels: `internal/lsp` (2,324 LOC) has 23
  non-test importers and 15 `agent/tools` files use `*lsp.Manager` (8 LSP
  tools, diagnostics, references, notify helpers). Leaving the package would
  just hand the work to V6.
- In ACP mode the landing and sidebar already hide LSP columns; the only LSP
  pixels left are the compact-details panel (`ctrl+b`/`ctrl+d`), a 4-column
  block that must become 3.
- False positives to keep: `tools.LSParams`/`tools.LSPermissionsParams` are the
  `ls` tool, and `styles.LSP*Icon` are generic glyphs used elsewhere.
- `workspace.LSPEvent` has zero producers (dead code). Workspace drops 4
  methods and 3 types (91 → 87).
- Ordering trap: `internal/lsp` imports `config`, so `config.LSP` must go
  after the package.
- No ACP equivalent. Client-local diagnostics are out of scope and would come
  back later as the optional `LSPHost` (post-V7, not part of the shell).
- References the plan could not see without the compiler:
  `ui/dialog/permissions.go` and `acp/diff.go` switch on
  `ReplaceSymbolToolName`/`ReplaceSymbolPermissionsParams`; `config` keeps
  LSP names in `allToolNames`, the read-only set and the plan set; the coder
  prompt has a `{{if .Config.LSP}}` block (it would fail to execute once the
  field is gone); `shellconfig/template_test.go` uses `lsp add` in its
  expansion fixture. All removed in the slice.
- `loadSessionMsg.readFiles` loses its only reader with `lspFilePaths`; the
  field and `FileTrackerListReadFiles` stay for V7.

### V6 (agent runtime)

Measured, not estimated: `internal/agent` is **80 non-test files / 21,957
LOC** (plus 19,954 test LOC), `internal/app` is 1,642, and the ACP server side
in this fork is 3,640. `internal/compaction` does not exist (summarize lives
in `agent.go`/`coordinator.go`). `!` today is stateless — a fresh runner per
command — so cwd/env persistence is new behavior.

Carve-outs V6 must create before deleting anything:

- `internal/toolmeta` (~380 LOC): the 30 tool-name constants and ~40
  `*Params` structs the TUI still needs for rendering.
- `internal/bang` (~230 LOC): local `bash -c` runner with cwd/env persistence,
  no PTY, no permission, no `session/prompt`; replaces the
  `AgentRunShellCommand` stub.
- `internal/contextfiles` (~190 LOC): AGENTS.md/CRUSH.md/CLAUDE.md/GEMINI.md
  loading, passed as `systemPrompt` (append) at `session/new`, gated on the
  agent capability.
- `internal/envexpand`: `${VAR}`/`$(cmd)` expansion extracted from
  `internal/shell` because `config/resolve.go` needs it.

`crush acp` (the ACP server in this fork) must die: it keeps `fantasy` and the
runtime alive. Keeping `crush acp connect` (client) and the client tests.

## Decisions (lead)

1. **Default agent**: `options.acp.agent` in config, overridden by
   `CRUSH_ACP_AGENT`, then by `--acp-agent`.
2. **`crush run`**: delete; a one-shot run over ACP can return later if
   needed.
3. **`crushrc`**: dies with `shellconfig`; JSON config only.
4. **`systemPrompt` on load**: send it on `session/new` only, never on load,
   to avoid double-append; document the behavior.
5. **Telemetry**: stays until V7b, dies with `session`/`stats` commands.
6. **Windows `!`**: skip env persistence there; document the limitation.

## Final state

The fork is now an ACP-only terminal frontend:

- **46 internal packages** (from 84), 60 commits, ~163 MB working tree.
- Deleted ~120,000 lines across V2/V6b/V7b (5,865 + 87,969 + 32,668), plus the
  earlier client/server slice.
- `go.mod` has no fantasy, sqlite, posthog, catwalk or goose. ACP is the only
  agent integration.
- `go test ./...` → 38 packages ok. ACP end-to-end tests still run against
  `test/acp-mockagent`.
- pty acceptance: landing renders (`via mockagent`), `!pwd` runs locally, `/`
  lists agent-advertised commands (`/review`, `/test`), no panic.

How to run:

```sh
go build -o crush .
CRUSH_ACP_AGENT=/path/to/agent ./crush
# or: ./crush --acp-agent /path/to/agent --acp-agent-arg ...
```

What it keeps: the TUI, ACP sessions with resume, permissions, model/mode
picker from agent config options, `authenticate`, MCP config forwarding at
`session/new`, `!` local shell with cwd/env persistence, context files as an
appended system prompt, prompt history, modified files derived from tool-call
locations/diffs, agent-advertised slash commands.

What it does not have: its own agent, providers/API keys, LSP, MCP runtime,
database, client/server mode, telemetry, hooks, crushrc.

Known cosmetic debt: `fff25cf` repeats the `870e592` commit message (left
as-is; history is linear and every commit is semantic).

## Conflict matrix (who touches what)

| File / area | V2 | V3a | V5a | V7a | F1 |
|---|---|---|---|---|---|
| `internal/ui/model/ui.go` | ✓ | ✓✓ | ✓✓ | ✓ | — |
| `internal/ui/model/{sidebar,landing}.go` | ✓ | ✓ | — | ✓ | — |
| `internal/ui/dialog/*` | — | ✓ | ✓✓ | ✓ | — |
| `internal/workspace/workspace.go` | ✓ | ✓ | ✓ | — | ✓ |
| `internal/workspace/acp_workspace.go` | ✓ | ✓ | ✓ | ✓ | ✓✓ |
| `internal/agent/tools/*` | ✓✓ | — | — | — | — |
| `internal/config` | ✓ | ✓ | ✓ | — | — |
| `internal/cmd/root.go` | — | — | ✓ | ✓ | ✓ |

**Rule:** `ui.go`, `sidebar`, `landing`, `dialog` and `config` are the
serialization point. Only one UI slice may run at a time. Slices that touch
disjoint layers (F1 in `acp_workspace`/`client`, V2's agent-tool deletion) may
run in parallel worktrees, then merge one at a time.

### V6b — runtime deletion (`195cd00`..`43d837d`, merged)

496 files changed, **87,969 deletions** (39,332 non-test LOC across 333 Go
files). Deleted: the ACP server, `internal/agent/**` (tools, prompts,
templates, mcp), `app`, `appworkspace`, `hooks`, `notify`, `pinentry`,
`shell`, `shellconfig` (crushrc is gone; JSON only), `skills`, `sshaskpass`,
`update`, `test/acp`. `charm.land/fantasy` left `go.mod`. The deleted ACP
server is recoverable from the local tag `acp-server-final`.

One deliberate replacement: `notify.RunComplete` became
`workspace.RunComplete`, emitted when `session/prompt` returns, so the TUI can
retire its spinner.

Still present, now dead weight: `internal/db`, `projects`, `history`,
`filetracker`, `event` (posthog), `discover`, `oauth*`, provider config and
`catwalk`; `internal/acpclient`, `commands`, `toolmeta` (minus subagent
names), `mvdan.cc/sh` (for `envexpand`).

## Completed slices

### V4 — skills become agent commands (`edfcb6a`)

- New `internal/workspace/commands.go`: `AgentCommand{Name, Description, Hint}`,
  `CommandsUpdate{SessionID}` and the optional `CommandHost` capability
  (`Commands(sessionID) []AgentCommand`). No stubs: a workspace without it
  simply contributes no agent commands.
- `ACPWorkspace` stores one command list per session from
  `session/update → available_commands_update`; the update is a replacement,
  not a merge, and an empty list clears the set. DeleteSession drops the
  entry. `applyUpdate` announces it with `CommandsUpdate`, including when a
  resumed session replays one.
- `internal/acp/client.go` now buffers session updates that arrive before
  the first `Subscribe` (bounded at 64) and flushes them on subscribe.
  Agents commonly advertise commands immediately after session/new, before
  the client registers its channel; without this the first update is lost.
  `TestClientBuffersUpdateBeforeSubscribe` pins it.
- The slash/palette menu (`dialog.NewCommands`) reads `CommandHost` for the
  session and merges each command into the system list as `/name` with the
  agent's description. Selecting one emits `ActionInsertCommand`, which
  closes the palette, inserts `/name ` into the composer, disengages bang
  mode and focuses the editor; nothing is executed. `CommandsUpdate`
  refreshes a palette that is already open.
- Deleted every skills surface: sidebar section (and its ACP gate), landing
  column (landing is now a single files column), compact-details column,
  `model/skills.go` + glyph tests, `dialog/skills_toggles.go` + tests, the
  "Toggle Skills" entry, `ActionAttachSkill`/`attachSkill` skill-file
  reading, `Skill` plumbing in `ActionRunCustomCommand`, the
  `pubsub.Event[skills.Event]` handler and all skill-toggle overrides. No
  `internal/skills` import remains under `internal/ui/**`; `options.skills_paths`
  is untouched in config (V6 owns the package).
- `Workspace` loses `ListSkills`, `ReadSkill`, `SkillsDisabled`,
  `SkillSetDisabled`, `SkillsEnabled`, `SkillSetConfigDisabled`;
  `AppWorkspace` and `ACPWorkspace` lose the implementations.
- Mock agent: after `session/new` it sends one
  `available_commands_update` with `review` ("Review the current diff", hint
  "paths or refs to review") and `test` ("Run the test suite"), ungated by
  environment.
- Verified: `go build ./...`; `go vet` on ui/workspace/acp;
  `ACP_ECHO_AGENT=/tmp/acp-mockagent-v4 go test ./internal/workspace
  -run TestACPWorkspace` (`ok 46.3s`, including the new
  `TestACPWorkspaceCommands`: two advertised commands with descriptions and
  hints, a second update replaces the list); `go test ./internal/ui/...
  ./internal/acp/...`; `gofmt -l` empty. pty at 120×40 against a fresh mock:
  landing and session sidebar contain no `Skills` section, `/` lists
  `/review` and `/test` with their descriptions and no "Toggle Skills", and
  selecting `/review` leaves `/review` in the composer with no new message.
- Residual risks: agent commands have no local fallback, so a disconnected
  agent leaves the palette with local commands only; `AvailableCommand.Input`
  is stored as `Hint` but input prompts are not rendered (selection inserts
  the bare `/name `); no command list is sent on `session/load` by this
  client, so a resumed session shows the last cached list until the agent
  advertises a new one; `commands.FromSkillCatalog` survives for the ACP
  server side until V6.

### V3a — MCP config goes to the agent (`1c2471a`)

- `session/new` now carries the configured servers (`mcpServers`) instead of
  an empty slice, and `session/load` re-sends the same complete list (per
  spec, so reopening a session re-applies the current config). The mapper
  `buildMcpServers` is pure: stdio/http/sse mapping, `disabled` entries
  omitted, transport gate from `Initialize`'s `McpCapabilities`, and an
  always-non-nil slice (nil marshals to `null` and breaks the e2e fixtures).
  Resolution failures abort the session; skipped entries log one warning.
- `Initialize` captures the agent's MCP capabilities, `MCPSetServerConfigDisabled`
  is store-backed (ACP may have no store and returns `ErrACPUnsupported`), and
  `SetConfigField(s)`/`RemoveConfigField` now persist `options.*` and `mcp.*`
  instead of silently dropping them. `Config()` reads through the store, so
  the editor sees its own writes.
- `Workspace` shrank from 17 MCP methods to `MCPSetServerConfigDisabled` +
  `MCPTransportSupport`; `MCPResourceContents` is gone. `AppWorkspace` keeps
  only those two, so the legacy runtime still compiles (dies in V6).
- Deleted the whole frontend surface: MCP status/toggles/auth/channels dialogs
  and models, the Docker catalog renderer and commands, channel message
  rendering/injection, MCP prompt tabs and palette entries, and `@` resource
  completion. Landing/sidebar/compact details now show only Files and Skills
  (local mode); ACP mode renders no MCP/channel column at all.
- New `dialog/mcp_config.go` + `model/mcp_config.go`: "MCP Servers" in the
  palette. Add/edit/toggle/delete through `SetConfigFields` /
  `RemoveConfigField` / `MCPSetServerConfigDisabled`; name, transport,
  command/args/env or url/headers/disabled are editable. Every screen carries
  "Changes apply to new sessions. A running session keeps its servers.";
  unsupported transports stay listed with the reason ("not sent").
- Proof: `test/acp-mockagent` records `NewSessionRequest.McpServers` and
  prefixes replies with `[mcp=N]`. `TestACPWorkspaceMCPServersPayload` loads a
  three-entry config and asserts `[mcp=2]` (the disabled entry is absent),
  running against `ACP_ECHO_AGENT`.
- Tests: 10 `TestBuildMCPServers*` cases (stdio/http/sse, gating, disabled,
  unknown transport, empty-but-non-nil, resolution), dialog add/cycle/toggle/
  delete/validation/round-trip/draw, and editor field mapping.
- Residual risks: edits only reach the agent at the next `session/new` (ACP
  has no mid-session server add/remove); MCP OAuth is the agent's concern and
  the client no longer offers it; deprecated config keys (`oauth`,
  `channel_enabled`, tool filters, timeout) are still decoded but otherwise
  ignored until V3b; channel events are no longer subscribed by the UI even
  though `RoutesChannelEvents`/`AgentRunChannel` remain on the interface for
  V6. Runtime deletion (`internal/agent/tools/mcp`, OAuth, DB overrides) is
  V3b.

### V6a-2 — ACP-only boot (`3c84626`, merged)

- New `internal/toolmeta`: tool-name constants and the `*Params`/`*PermissionsParams`/
  `*ResponseMetadata` structs the TUI renders, moved mechanically out of
  `internal/agent/tools` (which keeps thin aliases for V6b).
- Split `internal/acp` client → `internal/acpclient`, `AppWorkspace` →
  `internal/appworkspace`, `notify` → `internal/notify`, so the TUI's
  dependency graph no longer reaches `agent`/`app`/the ACP server.
- `crush` (TUI) boots only `workspace.NewACPWorkspace`. Agent precedence:
  `--acp-agent` → `CRUSH_ACP_AGENT` → `options.acp.agent`; args similarly from
  the flag, `CRUSH_ACP_AGENT_ARGS`, or config. No agent configured exits with
  an actionable message. `resumeCommand` re-emits the resolved agent.
- Proof: `grep -rn 'internal/agent' internal/ui` empty,
  `go list -deps ./internal/ui/... | grep 'internal/(agent|app)$'` empty.
- `crush run|session|stats` and the `crush acp` server keep the local path
  until V6b; inert notify handlers and subagent rendering are dead surfaces to
  delete there.

### V7a — sessions, prompt history, modified files (`3bcbbdb`)

- `session.DisplayTitle` renders `session <hash7>` for untitled sessions; zero
  timestamps render as no time (no 1970 / "56 years ago"); the dialog keeps
  newest-first order and preselects the current session; `-s` prefix
  resolution and `-C` have regression tests.
- New `internal/prompthistory`: one JSONL under the data dir, append +
  `Recent`, 256 KiB cap → last 200 lines, consecutive dedupe, corrupt-line
  tolerant. All TUI history call sites use it; `internal/history` is no longer
  read by the UI.
- `workspace.FileChangesHost` + `ModifiedFile{Path, OldText, NewText, Kind}`:
  `applyToolCall(Update)` records `Locations` and `Content[].Diff` per session
  in memory (edits/deletes/moves; reads ignored), emits `FileChangesUpdate`,
  and `session/load` clears the map so a resumed session starts empty. Sidebar
  derives `+N/−M` and shows real paths.
- Plan corrections: timestamps are seconds (F1), the dialog has no message-count
  column, and the capability shape is narrower than planned. One real bug
  found: the `cd /tmp` → `pwd` logical-path case was fixed in `bang` during
  V6a-1, not here.
- Residual: agents that send neither locations nor diffs produce no entries;
  local (non-ACP) mode shows no modified files until V6 removes `AppWorkspace`;
  the file map is in-memory and lost on restart by design.

### V6a-1 — `!` and context files (`c3105be`, merged)

- `Workspace.AgentRunShellCommand` lost `isFirstMessage`; `ACPWorkspace` runs
  `!` through `bang.Runner` (cwd/env persist, output stored as a local
  `message.ShellCommand` and never sent to the agent, cancel kills the child
  process group only).
- Context files load per session and go into `session/new.systemPrompt`
  (append) only when the agent advertises
  `AgentCapabilities.SessionCapabilities.SystemPrompt`; `session/load` sends
  none, so no double append. `acp.WithSystemPrompt` is now gated too (it was
  an unconditional spec violation).
- `contextfiles.Load` grew a variadic `extraPaths` for `options.context_paths`;
  defaults are deduped.
- Mock agent advertises the capability (unless `ACP_MOCK_NO_SYSTEM_PROMPT=1`)
  and prefixes replies with `[sysprompt=…]`.
- Corrections: `bang.New(dataDir)` and `Run(ctx, session, cmd, onProgress)`
  (no width); `contextfiles` returns one rendered block, not two lists. A real
  bug was fixed in `bang`: `PWD` was filtered, so `cd /tmp` then `pwd` resolved
  through `getcwd` to `/private/tmp`; state now keeps `PWD` when it names the
  persisted directory.
- Left: a session created by an older agent has no context files (prompt is
  only sent on `session/new`); `toolmeta` carve and the ACP-only boot are
  V6a-2.

### V5a — models and auth (`5b533d9`, merged `947ba87`)

- New `workspace.ConfigHost`/`AuthHost` capabilities (`config_options.go`);
  `ACPWorkspace` keeps the whole advertised option set, folds the response of
  `session/set_config_option` back, sends `ClientCapabilities`, stores
  `AgentInfo`/`AuthMethods`, and reports `CatwalkCfg.Name` so the sidebar shows
  the model label.
- Picker is built from `ConfigHost`, not `config.Providers`; before the first
  session it says "Start a conversation to choose a model". Auth is one
  `dialog/auth.go` over `authenticate`.
- Deleted: 7 auth dialogs, `internal/login`, `internal/logout`,
  `crush login|logout`, Hyper credits and branding, provider-keyed themes,
  reasoning/thinking commands, large/small model types, recents, onboarding.
  The `Workspace` interface lost six provider methods.
- Fixed the stale `Config()` pointer; client-local `options.*` writes now
  persist.
- Residual risks: no model label before the first session (ACP only delivers
  options in `session/new`); `authenticate` cannot be cancelled (5-minute
  bound); terminal auth is instructions only; no logout; `SetConfigFields`/
  `SetCompactMode` remain no-ops; `usage_update` unhandled.

### V6 carve-outs — three packages (`fda84ed`, merged)

Landed before any deletion, no UI wiring yet:

- `internal/bang` (~1.2k with tests): `bash -c` runner for the `!` prompt with
  per-session cwd/env persistence (state file, parsed not sourced: 512 vars /
  256 KiB caps, NUL-framed, atomic rename), 1 MiB retained output cap,
  process-group kill on cancel. No PTY, no permission, no block list by
  design; output never reaches the agent.
- `internal/contextfiles`: AGENTS/CRUSH/CLAUDE/GEMINI (+ `.local`) loader,
  sorted defaults, `.cursor/rules`, 32K/file + 128K total caps, block is a
  byte-exact copy of the upstream template.
- `internal/envexpand`: standalone `${VAR}`/`$(cmd)` expansion;
  `config/resolve.go` now uses it. `internal/shell`'s expand.go could not be
  moved verbatim (it pulls in the interpreter and Turtle coreutils).

Reality checks recorded: `!` was stateless (persistence is new), upstream
context-file order was non-deterministic (new loader sorts), and
`export -p` decoding is ~110 lines because bash emits two quoting styles.

Wiring left for V6a: `ACPWorkspace` gains a `bang.Runner` and implements
`AgentRunShellCommand`; context files load per session and go into
`SystemPrompt` (append) on `session/new`, gated on the agent capability; pass
user `options.context_paths` and global context paths; mock agent grows a
`sysprompt:` echo probe.

### V6b — runtime deletion (`195cd00`..`14e786d`)

Ten commits, each build/vet/test green:

| Commit | Change |
|---|---|
| `195cd00` | Hyper provider descriptor moved into `config`; `provider.json` follows |
| `98f3675` | ACP server track, `crush acp`, `test/acp/` deleted; `acp connect` keeps `CRUSH_ACP_LOG` (tag `acp-server-final`) |
| `1b3c99c` | `internal/app`, `internal/appworkspace`, `internal/update`, `crush run|session|stats`, local workspace setup deleted |
| `0ae926f` | `internal/agent/**` (tools, prompts, templates, coordinator, subagents, hooks decorator), `internal/notify`, `message.ToAIMessage`/fantasy types and subagent UI deleted; `workspace.RunComplete` replaces `notify.RunComplete` |
| `3ebf389` | hooks engine, `config.Hooks`/`ValidateHooks`, shellconfig hook builtin, transcript hook indicator deleted |
| `79af150` | `internal/shell`, `internal/shellconfig`, crushrc, `options.coreutils` deleted; JSON only |
| `1021a43` | `internal/pinentry`, `internal/sshaskpass`, their dialogs/actions/stubs and options deleted |
| `8c2b394` | dead `internal/skills`, `FromSkillCatalog`, `options.skills_*` deleted |
| `a2d82fe` | last removed-runtime palette entry (`Summarize Session`) gone |
| `14e786d` | `go mod tidy`: fantasy + provider SDKs, turtle, gojq, goquery, Tangerg/acp, pty, vcr gone |

Evidence:

- `go build ./...`; `go vet ./internal/ui/... ./internal/workspace/... ./internal/acpclient/... ./internal/cmd/... ./internal/toolmeta/...`; `go test ./...` all pass.
- `ACP_ECHO_AGENT=/tmp/acp-mockagent-v4 go test ./internal/workspace -run TestACPWorkspace` → `ok 52.9s`.
- `go list -deps . | grep -E 'charm.land/fantasy|crush/internal/(agent|app|appworkspace|server)$'` empty.
- pty 120×40 against `/tmp/acp-mockagent-v4`: landing renders (`via mockagent`), `!pwd` → `/tmp/v6bproj`, `/` lists `/review` and `/test`, no panic.
- `gofmt -l .` empty. Deleted 39,332 non-test + 36,745 test `.go` LOC across 333 files.

Intentionally kept for later slices: `internal/discover` + catwalk (V5b owns provider config), `internal/db`/`projects`/`history`/`filetracker` and `internal/event`/posthog (V7b), `internal/fsext` pruning (defer), `mvdan.cc/sh` (envexpand).

### F1 — resume correctness (`1ba60fb`)

Fixed, with tests:

- All synthesized session/message timestamps are Unix seconds; `StartedAtMs`/
  `FinishedAtMs` stay milliseconds. `SessionInfo.UpdatedAt` is parsed from
  ISO 8601.
- `mergeAgentSessions` updates known sessions in place (title, timestamps,
  cwd filter) instead of skipping them; user renames win via `titleOverride`.
- `ListSessions` is newest-first, so `-C` resumes the most recent session.
- `Initialize` records `AgentCapabilities`; `session/list` and `session/load`
  are gated on the advertised capabilities, exposed through
  `(*ACPWorkspace).Capabilities()`.
- Replay is deterministic: `acp.Client.LoadSessionReplay` captures the
  notifications that precede the load response, the workspace applies them
  silently (`emit=false`) and only then starts the pump. `replay` resets,
  `loaded` is set after success, and a failed load stays retryable. Live
  `user_message_chunk` no longer duplicates the prompt.
- `resumeCommand` re-emits `--acp-agent`/`--acp-agent-arg`.
- `session_info_update` applies title/timestamp and emits the session event.

Residual risks recorded: replay assumes agents emit history before the load
response (SDK barrier); multiple user chunks become multiple user turns;
discovered sessions without `UpdatedAt` get "now"; zero timestamps are still
rendered by the UI (V7a); `session/delete` is not wired yet; `titleOverride`
has no reset path.

### V1 — client/server mode (delete) — `cc0c695`

- Deleted: `internal/server` (42), `internal/backend` (37), `internal/cmd` server
  machinery (21), `internal/proto` (18), `internal/client` (18), workspace
  client implementation (4), `internal/herdr` (4), UI host-theme/host-context
  (3), agent host context (2).
- `internal/backend` went with this slice: it is the server's workspace/client
  registry, imports `proto` in 37 files, and nothing outside `server` uses it.
- Adapted: `Workspace` lost `HostContext`; UI lost the connection banner and
  host-theme pipeline; `crush run|session|logs` use the in-process path.
- Verified: `go build ./...`, `go vet` on ui/workspace/acp, ACP tests
  (`ok 31.5s`), pty boot (`HAS_CHARM=True HAS_LSPs=False`), `gofmt -l` empty.
- Left for later: `options.experimental.client_server` config, stale docs,
  unused `HostThemeStyles`.

### V2 — LSP (delete) — `41428e3`

- Deleted the full vertical: `internal/lsp` (2,324), `app/lsp_events.go` (100),
  eight chat renderers (513), ten agent tool `.go` plus six `.md` (1,385),
  four workspace methods and three types, `config.LSP`/`LSPConfig` and the
  powernap defaults, the `shellconfig` `lsp` builtin with `debug-lsp`/
  `auto-lsp`, the `schema.json` keys, the repo's gopls block and the LSP
  README/skill/prompt text.
- UI: `ui/model/lsp.go` and its glyph test go; the header loses the `E<n>`
  pill and its parameter; landing goes 3→2 resource columns; the sidebar
  drops the section; compact details goes 4→3 (≈28 → ≈38 columns at 120).
  `FileTrackerRecordRead` stays in the send path, only `LSPStart` goes.
- Kept: `tools.LSParams` / `tools.LSPermissionsParams` (the `ls` tool) and
  `styles.LSP*Icon` (generic glyphs used by the token warning and API-key
  dialog).
- Verified: `go build ./...`; `go vet` on ui/workspace/acp/agent; ACP
  end-to-end (`ok 27.6s`); UI + ACP suites; focused config/shellconfig/tools/
  agent tests; pty capture at 120×40 shows `Modified Files`/`MCPs`/`Skills`
  at columns 3/42/80 (was 3/32/60/88) with no `LSPs`, and the landing screen
  is unchanged; `gofmt -l` empty; `grep -c powernap go.mod` is 0; schema
  regenerated and diff-clean.
- Net −5,865 LOC (132 added, 5,997 deleted); 40 files deleted, 60 modified.
- Left: two prose mentions of LSP in `acp_workspace.go` comments (that file is
  concurrently edited by F1), and `docs/server/*` (already stale after V1).
- Next: V2 must merge before V3a/V5a/V6 touch `ui`, `workspace` and `config`;
  V6's delete list shrinks by the 10 tool `.go` + 6 `.md` + `lspManager` plum.

### V5a — model picker + auth (`3659ab3`)

- New `internal/workspace/config_options.go`: `ConfigOption`,
  `ConfigOptionValue`, `ConfigOptionGroup`, and the optional capabilities
  `ConfigHost` (`ConfigOptions`, `SetConfigOption`) and `AuthHost`
  (`AuthMethods`, `Authenticate`). `ACPWorkspace` implements both; no
  stubs and no `ErrACPUnsupported`.
- `Initialize` now advertises session config-option support (including
  boolean options) with terminal auth off, and keeps `AgentInfo.Name` plus
  the advertised `AuthMethods`. `applyConfigOptions` stores the whole
  option set per session and emits it, so the UI refreshes before the busy
  probe. `SetConfigOption` keeps the caller's option ID, sends the boolean
  variant for boolean options and folds the response's option set back.
  `AgentModel` reports the current value label as `CatwalkCfg.Name` (and
  the initialize agent name in `Agent`); `AgentModel` invents no model
  before a session exists.
- `Config()` reads through `config.ConfigStore`, and `SetConfigField`
  persists client-local `options.*` keys, so theme, mouse, transparency and
  notification changes stick in ACP mode instead of silently disappearing
  behind a stale pointer.
- The model picker reads one `workspace.ConfigOption` built from the
  agent's advertisement: ungrouped values or grouped ones, labels,
  descriptions and the current value; selecting sends
  `ActionSelectConfigOption{OptionID, Value}`. `ModelType` (large/small),
  the Tab toggle, recent models and the "Configured" badge are gone, as is
  the onboarding branch. With no session there is no option, so the UI
  reports "Start a conversation to choose a model" (decision 9.1a).
- One `dialog/auth.go` lists the agent's `AuthMethods` (terminal methods
  render as instructions only) and runs `authenticate`; it is reachable
  from the command palette when methods exist and from a failed session
  creation, which reports `agent requires authentication` instead of a raw
  transport error.
- Deleted: `internal/login`, `internal/logout`, `cmd/login.go`,
  `cmd/logout.go`, their tests and root wiring; the seven provider dialogs
  (`oauth*.go`, `api_key_input.go`, `auth_method.go`), the reasoning dialog
  and the thinking/reasoning-effort palette entries; Hyper credits
  (header, sidebar, model info, polling, messages) and provider-keyed
  themes (`ThemeKeyForProvider`/`ThemeForProvider`/`ThemeForKey`,
  `HypercrushObsidiana`); the model-selection onboarding state and dialog
  draw helpers. The `Workspace` interface loses `ShouldOnboard`,
  `UpdatePreferredModel`, `SetProviderAPIKey`, `ImportCopilot`,
  `RefreshOAuthToken` and `GetDefaultSmallModel`.
- Verified: `go build ./...`; `go vet` on ui/workspace/acp; UI and ACP
  suites; `ACP_ECHO_AGENT=/tmp/mockagent/mockagent go test
  ./internal/workspace -run TestACPWorkspace`; the new
  `TestACPWorkspaceConfigOptions` (both advertised values, labels,
  response fold-back, `AgentModel().CatwalkCfg.Name`, unknown option ID
  error, empty auth list) and `TestACPWorkspaceConfigTracksStoreWrites`;
  dialog tests that the picker builds from `ConfigHost` (not
  `config.Providers`) and that the auth list runs the chosen method; pty
  boot shows `Charm™` with no `HYPERCRUSH`, `Configured` or panic;
  `gofmt -l` empty.
- Residual risks: the landing screen and sidebar show no model until the
  first session, because `configOptions` only arrive in `session/new`;
  `authenticate` is opaque and cannot be cancelled, so `esc` dismisses the
  dialog while the request keeps running agent-side; terminal methods are
  instructions only (the client does not advertise `auth.terminal`); ACP
  has no logout, so `crush logout` has no replacement; `SetConfigFields`
  and `RemoveConfigField` stay no-ops; mockagent advertises no auth
  methods, so the auth flow is unit-tested only; `AppWorkspace` keeps its
  provider stack until V5b/V6.

## Incident and resolution (resolved)

`4911b48` swept a parallel agent's staged V1 deletions into a docs commit
because of `git add -A`, leaving HEAD uncompilable mid-slice. Resolution once
V1 reports done and verified:

```
git reset --mixed 870e592      # keep the working tree, unstage everything
git add docs/ACP_SHELL.md docs/ACP_SHELL_TRACKING.md
git commit -m "docs(acp): plan for stripping the fork to a pure frontend shell"
git add -A                     # V1 tree is complete and verified at this point
git commit -m "refactor: drop client/server mode from the ACP frontend"
```

Result: `870e592` → `fff25cf` (docs) → `cc0c695` (V1). `fff25cf` repeats the
`870e592` message; reword during the final history cleanup. Never force-push;
the fork is local-only.

## Post-cutover: hooking up DSH

DSH is the first real agent this frontend targets. Its ACP server is a
profile (`dsh --profile acp`), it requires an absolute `cwd` on
`session/new`, and it advertises `session/resume` instead of
`session/load`. The integration slice:

- `crush acp [agent-command] [workspace]` launches the TUI the way
  `toad acp "dsh --profile acp" /path/to/workspace` does. With no arguments
  it runs `dsh --profile acp` in the current directory. One positional
  argument is a command unless it names an existing directory.
- A bare `dsh` passed to `--acp-agent`, `CRUSH_ACP_AGENT` or
  `options.acp.agent` is expanded to `dsh --profile acp`; an explicit
  `--profile` always wins.
- `Capabilities.ResumeSession` records `sessionCapabilities.resume`.
  `ensureLoaded` now prefers `session/load` when advertised, otherwise
  `session/resume`, and only then falls back to "loaded with no history".
  Resume sends the same `cwd`, MCP list and append-only system prompt as
  load, folds the returned config options and mode, and starts the update
  pump.
- `resumeCommand` preserves `--cwd`, so a terminal-initiated restart keeps
  the project directory.
- The mock agent gained `ACP_MOCK_RESUME_ONLY=1` and a `[resumed=1]` echo,
  so the resume-only path has a protocol-level test. The dsh path itself
  was verified end to end against `dsh --profile acp`: handshake, a prompt
  after switching the model to `magpie/auto/deepseek-v4.1-flash`, process
  restart, `session/list`, `session/resume`, and a second prompt in the
  same session.
- DSH's profile still defaults to `deepseek-official`; without a
  `DEEPSEEK_API_KEY` the first turn fails until a working model is picked
  (`ctrl+l`). Patching the profile's `acp` config is the durable fix; the
  frontend only reflects the agent's advertisement.

Verified: `go build .`; `go vet` on `cmd`, `acpclient` and `workspace`;
`go test ./internal/cmd ./internal/acpclient`; the workspace suite with
`ACP_ECHO_AGENT=/tmp/acp-mockagent-v4` (the only failure was the mock
gateway at `127.0.0.1:3425` being down, unrelated to this change); pty
boots of `crush acp`, `crush --acp-agent dsh` and `crush acp --cwd /tmp`
all render `via deepseek-harness-acp`; `gofmt -l` clean on changed files.

## Per-slice checklist

Copy this block per slice when starting.

```
Slice: V?
Worktree: ../crush-acp-V?
Disposition: migrate | rebuild | delete
UI surfaces removed/changed:
Packages deleted:
Migration mapping (if any):
Verification:
  [ ] go build ./...
  [ ] go vet ./internal/ui/... ./internal/workspace/... ./internal/acp/...
  [ ] ACP_ECHO_AGENT=/tmp/mockagent/mockagent go test ./internal/workspace -run TestACPWorkspace
  [ ] pty boot capture renders the landing screen
  [ ] gofmt -l on changed files is empty
Commit: <hash>
```
