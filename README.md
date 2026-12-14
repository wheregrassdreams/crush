# Crush ACP

Crush ACP is a terminal frontend for external
[Agent Client Protocol](https://agentclientprotocol.com) agents. It is a fork
of [Charm's Crush](https://github.com/charmbracelet/crush) whose local agent
runtime, provider stack and persistence layer were removed; what remains is
the Bubble Tea TUI plus an ACP client.

This fork is not intended to be upstreamed. `docs/ACP_SHELL.md`,
`docs/ACP_SHELL_TRACKING.md` and the related `docs/ACP_*.md` files record how
the cutover was done and what was deliberately left behind.

## Running it

The TUI needs an ACP agent. The first agent this fork targets is
[DeepSeek Harness](https://deepseek.ai) (DSH), whose ACP server lives behind
the `acp` profile. With no arguments, `crush acp` runs
`dsh --profile acp` in the current directory:

```sh
# DSH with the current directory as the workspace.
crush acp

# Same, spelled out; the workspace is a positional argument like `toad acp`.
crush acp "dsh --profile acp" /path/to/workspace

# Any other ACP agent works too.
crush acp /path/to/agent --agent-flag
```

Alternatively, point the TUI at an agent explicitly:

```sh
# Flag.
crush --acp-agent /path/to/agent

# A bare `dsh` is expanded to `dsh --profile acp`; import it once, then pick
# a model in the UI (`ctrl+l`) when the profile's default route has no key.
crush --acp-agent dsh

# Environment variable (useful for terminals and CI).
CRUSH_ACP_AGENT=/path/to/agent crush

# Or persist it in crush.json:
# {"options": {"acp": {"agent": "/path/to/agent", "args": ["--flag"]}}}
```

Extra agent arguments can be passed with repeated `--acp-agent-arg`, or with
`CRUSH_ACP_AGENT_ARGS` (whitespace-separated) when the binary comes from the
environment. For DSH specifically, the profile's default model route may need
credentials; choose a working model from the model picker and the selection is
scoped to that session.

Other useful flags:

```sh
crush --cwd /path/to/project     # working directory
crush --data-dir /path/to/state  # local state directory
crush --debug                    # debug logging
crush --session <id>             # resume a session
crush --continue                 # resume the most recent session
```

The repository's own mock agent can be built and used for poking at the UI:

```sh
go build -o /tmp/acp-mockagent ./test/acp-mockagent
CRUSH_ACP_AGENT=/tmp/acp-mockagent ./crush
```

## What it keeps

- **The TUI.** Chat rendering, markdown, diffs, attachments, themes,
  keybindings, sidebar, status line and the command palette.
- **Sessions.** Listing, loading and resuming sessions through
  `session/list`, `session/load` and `session/resume` (agents such as DSH
  support the latter without replaying history); renaming and deleting use
  the agent's advertised session methods. The agent owns the session store.
- **Permissions.** `session/request_permission` prompts, permission modes and
  per-session allow-lists.
- **Model and mode picker.** The agent's `configOptions` from `session/new`
  are rendered as a picker; selecting sends `session/set_config_option`.
- **`!` shell.** A thin local command runner that never reaches the agent.
- **Context files.** `AGENTS.md`, `CRUSH.md`, `CLAUDE.md`, `GEMINI.md` and
  friends are read locally and, when the agent advertises support, appended to
  the `systemPrompt` of a new session.
- **Prompt history.** Up-arrow recall backed by a small JSONL file in the data
  directory.
- **MCP configuration.** Servers from `crush.json` / `.crush.json` are sent to
  the agent in `session/new`; the frontend has no MCP runtime of its own.
- **Agent authentication.** `authenticate` methods the agent advertises are
  rendered as an auth dialog.

## What it does not have

- **Its own agent runtime.** No local LLM loop, tools, hooks, skills,
  subagents, channels or compaction. Those belong to the ACP agent.
- **Providers or models.** No provider config, model catalog, OAuth login,
  API-key dialogs or model discovery. Models are whatever the agent
  advertises.
- **LSP.** Code intelligence is the agent's job.
- **An MCP runtime.** No spawning, probing or authenticating MCP servers.
- **A database.** No SQLite, migrations, history tables, file tracker or
  telemetry.
- **Client/server mode.** ACP carries the protocol between the TUI and the
  agent.

## Building and testing

Go 1.27.4 or newer is required.

```sh
go build ./...
go test ./...
go vet ./internal/ui/... ./internal/workspace/... ./internal/acpclient/...
```

The end-to-end workspace tests need an ACP agent:

```sh
ACP_ECHO_AGENT=/path/to/mock-agent \
  go test ./internal/workspace/ -run TestACPWorkspace -count=1
```

`test/acp-mockagent` is the mock agent used by the suite. It only implements
protocol semantics that the frontend relies on.

## Development

`task dev:acp` (or `./scripts/dev-acp.sh`) builds with the local Go toolchain,
watches Go sources, and restarts `crush acp` in a dedicated Rex pane. It lowers
the `go` directive to 1.27.3 in a temporary `/tmp/crush-dev.mod`; the
repository's `go.mod` is not modified. Build failures keep the running TUI.

```sh
task dev:acp                      # watch and reload beside $REX_BLOCK
task dev:acp -- --pane BLOCK      # reuse an existing Rex pane
task dev:acp -- --once --no-rex   # one build, print the run command
```

Flags: `--pane BLOCK`, `--interval SECONDS`, `--once`, `--no-rex`, `--stop`.
Pane IDs are cached in `${TMPDIR:-/tmp}/crush-dev-pane-<uid>.id`. The watcher
polls every 500 ms and requires Linux and bash.

## License

See [LICENSE.md](LICENSE.md). Crush ACP remains under the upstream project's
license; the fork's changes are released under the same terms.
