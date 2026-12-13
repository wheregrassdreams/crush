# ACP mock agent

A minimal Agent Client Protocol agent that answers through an
OpenAI-compatible gateway. It exists so the ACP frontend can be exercised
against a real model without depending on any vendor CLI's configuration.

A prompt is a plain chat turn: the agent streams the model's answer and never
asks for permission. A model call is not a tool call.

Prefix a prompt with `tool:` to exercise the tool path: the agent emits one
`tool_call` (`demo_write`, a fake file write), asks the client for permission,
and only calls the gateway when the client allows it. That is exactly what the
TUI needs to render tool cards and the permission modal. It advertises two models and two session
modes through ACP, so model and mode switching can be exercised too: the
reply is prefixed with `[model=...] [mode=...]` to make the switch visible.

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
