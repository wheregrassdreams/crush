# Turning the fork into a pure frontend shell

This fork is not meant to be upstreamed. The goal is a terminal frontend for
external ACP agents: keep the TUI, delete Crush's own backend.

## Target tree

```
main.go                  entry: boot the TUI against an ACP agent
internal/
  ui/                    the whole Bubble Tea frontend (kept)
  acp/                   ACP client runtime (kept)
  message/               content-part types the UI renders (kept)
  session/               session/todo types the UI renders (kept)
  pubsub/                tiny event bus (kept)
  permission/            request/mode types the UI renders (kept)
  question/              elicitation request types (kept)
  config/                trimmed: paths, theme/keybindings, no providers
  workspace/             ACP-backed frontend only
  styles, util, diffview, clipboard, diff, ansiext, stringext, fsext,
  home, version, csync, version   (small helpers, kept as needed)
```

Everything else goes: the agent runtime, providers, LSP, MCP, skills,
hooks, shellconfig, database and migrations, history, file tracker,
client/server mode, telemetry, pinentry/SSH askpass, stats, login, models,
channels, subagents.

## Why verticals, not files

Deleting by package explodes the build: the UI imports agent tools, config,
oauth, skills, LSP, hooks, history, app, proto. Each backend feature has a UI
surface that must go first, then its package. So we cut by feature vertical
and keep the tree building after every slice.

| Slice | Feature | Delete | UI surface to remove |
|---|---|---|---|
| V1 | client/server mode | `internal/server`, `internal/client`, `internal/proto`, `internal/herdr`, `--host`, `crush server` | `HostContext` usage, connections banner |
| V2 | LSP | `internal/lsp`, LSP config | landing/sidebar columns, LSP dialogs |
| V3 | MCP | `internal/agent/tools/mcp`, MCP config | MCP dialogs, toggles, auth, channels |
| V4 | skills | `internal/skills`, `internal/discover` | skills panel, toggles, slash completion |
| V5 | providers/auth | fantasy backend, `internal/llm`, `internal/oauth` | models dialog, oauth/api-key dialogs, login/models commands |
| V6 | agent runtime | `internal/agent` (tools, prompts, coordinator, hooks), `internal/backend`, `internal/hooks`, `internal/shellconfig`, `internal/shell`, compaction, summarize | tool registry, `!` shell (or reimplement locally), summarize |
| V7 | persistence | `internal/db`, `internal/history`, `internal/filetracker`, migrations | session DB, history store, modified-files panel (or rebuild from ACP updates) |

After V7 the remaining `workspace` package is ACP-only and the old 91-method
interface can shrink to the core in `docs/ACP_FRONTEND.md`.

## Definition of done per slice

- `go build ./...` and `go vet ./internal/ui/... ./internal/acp/... ./internal/workspace/...` pass.
- The ACP end-to-end tests pass against `test/acp-mockagent`.
- A scripted TUI capture boots and renders the landing screen.
- One semantic commit per slice.

## Constraints

- Do not touch `test/acp-mockagent` except to keep it aligned with protocol
  semantics (model calls are never tool calls).
- Keep the ACP client fixes and tests: they are the reason this fork exists.
- No new backend features. When a UI surface depends on deleted data, remove
  the surface rather than faking data.
