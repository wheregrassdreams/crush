# ACP shell migration — tracking

Companion to `docs/ACP_FRONTEND.md` (target architecture) and
`docs/ACP_SHELL.md` (migrate / rebuild / delete disposition).

## Status board

| Slice | Feature | Disposition | Status | Notes |
|---|---|---|---|---|
| V1 | client/server mode | delete | **in progress** | `strip-v1`; no ACP equivalent |
| V2 | LSP | delete (+ optional local diagnostics later) | inventory | smallest; validates the process |
| V3 | MCP | migrate to `session/new.mcpServers` | inventory | runtime, auth and toggles go; no mid-session add/remove |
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

## Incident and resolution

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

Resulting history: docs commit, then per-slice commits. Never force-push;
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
