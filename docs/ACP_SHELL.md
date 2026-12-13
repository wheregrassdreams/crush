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

## Disposition: migrate, rebuild, or delete

Not every backend feature should be deleted. Some have an ACP equivalent and
must be migrated; some are client-local and must be rebuilt thin; only the
rest go.

| Feature | ACP equivalent | Disposition |
|---|---|---|
| client/server mode | none | **delete** (no multi-client semantics in ACP) |
| LSP panels | none — code intelligence is the agent's | **delete**; optional client-local diagnostics later |
| MCP management | `session/new.mcpServers` (stdio/http/sse) | **migrate** config to session creation; delete runtime, auth and per-session toggles; adding servers needs a new session |
| Skills / slash | `available_commands_update` | **migrate** the slash menu to agent-advertised commands; delete loader, toggles, catalog |
| Providers / models | `session/new.configOptions`, `session/set_config_option` | **migrate** the model menu to agent options; delete fantasy providers, api-key and model pickers |
| Login / auth | `authenticate` | **migrate** to one auth prompt; delete oauth and api-key dialogs |
| Context files (AGENTS.md…) | `session/new.systemPrompt` (append mode) | **migrate**: read them locally, pass as append-only system prompt |
| Sessions / history | `session/list`, `session/load` | **migrate** list and restore; delete SQLite store; keep prompt history as a small client-local file |
| Modified files | `tool_call.locations` | **derive** in the frontend from tool updates; delete the tracker |
| Permissions | `session/request_permission`, modes | **keep** mode + session allow-list in the client; delete the command checker |
| Questions / forms | elicitation | **migrate** dialogs to elicitation; delete pinentry and SSH askpass |
| `!` shell | none — it is a client feature | **rebuild** thin local runner; do not route through the agent |
| Hooks, channels, compaction, stats, subagents | none | **delete** |

Three rules follow:

1. If ACP has the semantic, migrate the UI to it; do not delete the surface.
2. If the feature is local to the frontend (shell, prompt history, modified
   files), rebuild it thin instead of importing the old backend.
3. Only delete what has no equivalent and no local meaning.

## Why verticals, not files

Deleting by package explodes the build: the UI imports agent tools, config,
oauth, skills, LSP, hooks, history, app, proto. Each backend feature has a UI
surface that must be handled first, then its package. So we cut by feature
vertical and keep the tree building after every slice.

| Slice | Feature | Work | Notes |
|---|---|---|---|
| V1 | client/server mode | delete | no ACP equivalent |
| V2 | LSP | delete panels + package | smallest slice; validates the process |
| V3 | MCP | migrate config → `mcpServers`; delete runtime/auth/toggles | UI becomes a session-config editor |
| V4 | skills | migrate slash menu → `available_commands_update`; delete loader | |
| V5 | providers/auth | migrate model menu + `authenticate`; delete fantasy/oauth | |
| V6 | agent runtime | delete; rebuild `!` locally; pass context files as `systemPrompt` | |
| V7 | persistence | migrate `session/list`/`load`; derive modified files; delete DB | |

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
