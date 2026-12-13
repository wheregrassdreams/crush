# ACP shell migration — tracking

Companion to `docs/ACP_FRONTEND.md` (target architecture) and
`docs/ACP_SHELL.md` (migrate / rebuild / delete disposition).

## Status board

| Slice | Feature | Disposition | Status | Notes |
|---|---|---|---|---|
| V1 | client/server mode | delete | **done** (`cc0c695`) | 149 files; no ACP equivalent |
| V2 | LSP | delete (+ optional local diagnostics later) | inventory | smallest; validates the process |
| V3a | MCP frontend | migrate config → `session/new.mcpServers`; delete status/auth/toggles/channels UI | **plan ready** (`/tmp/plan-v3-mcp.md`) | ≈ −2,800 LOC; no mid-session add/remove |
| V3b | MCP runtime | delete `internal/agent/tools/mcp` + config fields | **blocked on V6** | 34 importers; must land with/after the agent runtime |
| V4 | skills / slash | migrate to `available_commands_update` | planned | loader, toggles and catalog go |
| V5 | providers / auth | migrate to config options + `authenticate` | inventory | fantasy/oauth/api-key UI go |
| V6 | agent runtime | delete; rebuild `!`; `systemPrompt` | planned | biggest deletion |
| V7 | persistence | migrate `session/list` + `load`; derive modified files | inventory | SQLite and tracker go |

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

## Completed slices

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
