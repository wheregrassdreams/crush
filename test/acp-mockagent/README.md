# ACP mock agent

A minimal Agent Client Protocol agent that answers through an
OpenAI-compatible gateway. It exists so the ACP frontend can be exercised
against a real model without depending on any vendor CLI's configuration.

A prompt is a plain chat turn: the agent streams the model's answer and never
asks for permission. A model call is not a tool call.

Every reply is prefixed with `[mcp=N]`, the number of servers the client sent
in `session/new.mcpServers` (0 when it sent none). That is the echo probe the
MCP payload test asserts on: a config with two enabled servers produces
`[mcp=2]`.

Replies are also prefixed with `[sysprompt=...]`, the first 24 characters of
the `systemPrompt` the client sent on `session/new` (whitespace collapsed), or
`none` when it sent none. That is the echo probe the context-file tests assert
on: a workspace with an `AGENTS.md` produces
`[sysprompt=# Project-Specific Conte]`.

The agent advertises `sessionCapabilities.systemPrompt`. Set
`ACP_MOCK_NO_SYSTEM_PROMPT=1` to make it look like an agent that does not, so
the client-side capability gate can be tested: the client must then send no
system prompt at all.

Prefix a prompt with `tool:` to exercise the tool path: the agent emits one
`tool_call` (`demo_write`, a fake file write), asks the client for permission,
and only calls the gateway when the client allows it. That is exactly what the
TUI needs to render tool cards and the permission modal. It advertises two models and two session
modes through ACP, so model and mode switching can be exercised too: the
reply is prefixed with `[model=...] [mode=...]` to make the switch visible.

The agent advertises `promptCapabilities.image`. Set
`ACP_MOCK_NO_IMAGE_CAP=1` to make it look image-unaware, so the outbound gate
can be tested: images then go to the agent as `@path` text instead of image
blocks. Every reply is prefixed with `[images=N]`, the number of image blocks
the client sent in `session/prompt`.

Containing `image:` in a prompt makes the agent stream one 8x8 red PNG image
block before its text reply, which exercises inbound image rendering without
a vision model.

Set `ACP_MOCK_USAGE=1` to make the agent send a `usage_update` (1234 of
200000 tokens, 0.0123 USD) on every prompt turn, which exercises the client's
usage fold and its `/usage` display.

Set `ACP_MOCK_SUBAGENTS=1` to announce two child sessions right after
`session/new` (`Explore parser`, running, and `Write tests`, idle), then send
a state-only patch 1.5 seconds later that turns the first child into
"needs action". A client that merges patches keeps the title; one that resets
on every update loses it. This exercises the sidebar's Agents section.

||||||| parent of b82282f (feat(ui): group agent commands and badge skills)

## Identity and extension knobs

- `ACP_MOCK_AGENT_NAME` changes the `agentInfo.name` reported in
  `initialize` (default `mockagent`). Use it to exercise profile detection,
  e.g. `dsh`.
- `ACP_MOCK_META=1` turns on the protocol echo used by the tests.
- `ACP_MOCK_NATIVE_QUEUE=1`, together with `ACP_MOCK_META=1`, adds
  `_meta: {"crush": {"extensions": ["queue"]}}` to the initialize response.
  That echo is the only way a client may enable native queueing; the name
  alone never does.

## Build and run

```sh
cd test/acp-mockagent
go build -o /tmp/acp-mockagent .

ACP_MOCK_GATEWAY=http://127.0.0.1:3425/v1/chat/completions \
ACP_MOCK_MODEL=zcode/GLM-5.3-Flash \
  /tmp/acp-mockagent
```

`ACP_MOCK_GATEWAY` is the full completions URL, not a base URL.

## Drive the frontend with it

```sh
crush --acp-agent /tmp/acp-mockagent
```

Or run the headless test:

```sh
ACP_ECHO_AGENT=/tmp/acp-mockagent ACP_EXPECT='*' \
  go test ./internal/workspace -run TestACPWorkspaceEchoAgent -count=1 -v
```
