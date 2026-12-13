# ACP frontend architecture

How Crush's TUI can be a frontend for an external Agent Client Protocol
agent without turning into a pile of per-feature patches.

## Why the current adapter is the wrong shape

`internal/workspace.Workspace` is a 91-method interface shaped by Crush's own
agent runtime. ACP models a much smaller contract: sessions, turns, streamed
updates, tool calls, permissions, modes and config options.

An adapter that implements all 91 methods has to lie about 55 of them
(silent no-ops). That caused the problems we hit:

- the UI cannot tell "unsupported" from "empty", so every panel needed its
  own backend check (`workspace.IsACPFrontend` in landing and sidebar);
- `session/update` projection grew a `switch` arm per feature;
- test scaffolding mirrored the confusion: a model call was modelled as a
  tool call with a permission prompt, which ACP never does.

## Semantics first

What ACP actually models, and what it deliberately leaves to the agent:

| Concept | ACP | Notes |
|---|---|---|
| Session | `session/new`, `session/load`, `session/list`, `session/close/delete` | agent owns storage and history |
| Turn | `session/prompt` → `session/update`* → `end_turn`/`cancelled` | one turn in flight per session |
| Model invocation | inside the turn | **not a tool, never asks permission** |
| Tool use | `tool_call`, `tool_call_update` | agent-owned; may request permission |
| Permission | `session/request_permission` | optional, turn-scoped, client must answer |
| Modes | `session/set_mode`, `current_mode_update` | agent-advertised |
| Config (model, …) | `session/set_config_option`, `config_option_update` | agent-advertised select/boolean |
| Client capabilities | `fs/*`, `terminal/*`, elicitation | opt-in, must be implemented if declared |
| Extensions | `_meta`, `_`-prefixed methods | escape hatch, client-specific

The client never owns the agent's internals: LSP, providers, MCP servers
(it can only pass `mcpServers` when creating a session), context compaction,
or the session store. Those are not "missing features"; they are outside the
protocol.

## Target layering

```
┌──────────────────────────────────────────────┐
│ Crush TUI                                    │
├──────────────────────────────────────────────┤
│ Core            sessions, messages, turns,   │  <- ACP implements exactly this
│                 cancel, model/mode, perms,   │
│                 events                       │
│ optional hosts  LSPHost · MCPHost ·          │  <- ACP does not implement these;
│                 SkillsHost · ConfigHost ·    │     the UI type-asserts once
│                 PromptHost                   │
├──────────────────────────────────────────────┤
│ Projection      state machine + update table │  <- one package, table-driven
├──────────────────────────────────────────────┤
│ ACP client      JSON-RPC, capabilities       │
└──────────────────────────────────────────────┘
```

### Core (portable)

The methods a frontend needs to run a conversation. Roughly:

```
CreateSession, GetSession, ListSessions, DeleteSession
ListMessages, Subscribe
AgentRun, AgentCancel, AgentIsSessionBusy
AgentModel, SetModel, SetMode
PermissionGrant, PermissionDeny, PermissionMode, PermissionSetMode
Shutdown
```

ACP can implement all of these honestly. Crush's local runtime keeps
implementing the superset.

### Optional hosts

Split the rest of the old interface by domain and let the UI assert:

```go
type LSPHost interface { LSPStart(...); LSPStopAll(...); LSPGetStates() ... }
type MCPHost interface { ... }
type SkillsHost interface { ... }
type ConfigHost interface { ... }
```

An ACP frontend simply does not implement them. The UI asks once:

```go
if h, ok := ws.(workspace.MCPHost); ok { ... }
```

and the panel disappears when the workspace is not a host. No stubs, no
`ErrACPUnsupported` sprinkled through unrelated code, and no `IsACPFrontend`
checks: the UI gates on capability, not on backend identity.

### Capabilities

Derive one struct from `initialize` and `session/new` and let the UI read it:

```go
type Capabilities struct {
    LoadSession bool
    ListSessions bool
    Modes []Mode
    ConfigOptions []ConfigOption
    ClientFS bool
    ClientTerminal bool
    Elicitation bool
}
```

Panels and commands are enabled from this struct. A backend that lacks a
capability hides the affordance instead of showing an empty section.

## Turn state machine

```
idle ──prompt──► prompting ──updates──► streaming ──► idle
                    │
                    ├─ request_permission ──► awaiting_permission
                    │        (grant/deny/timeout/cancel → resolve)
                    └─ cancel ──► cancelling ──► idle
```

Rules the adapter must enforce, not the UI:

- every `tool_call` reaches a terminal status exactly once (defer the close);
- one prompt per session in flight; extra prompts queue in the client;
- permission is turn-scoped: turn cancel resolves pending requests with
  `cancelled`, an unanswered request times out to `deny`;
- agent exit fails every in-flight turn; reconnect is a new client.

## Projection table

One place maps protocol to domain. Adding support for an update kind is a
row plus a test, not a hunt through the UI.

| ACP | Domain effect |
|---|---|
| `agent_message_chunk` | append text part to the assistant message |
| `agent_thought_chunk` | append reasoning part |
| `tool_call` | append `message.ToolCall` |
| `tool_call_update` | close the call, append `message.ToolResult` |
| `plan` | session todos |
| `available_commands_update` | command registry (slash menu) |
| `current_mode_update` | agent mode |
| `config_option_update` | model/option labels |
| `usage_update` | token/cost counters |
| `subagent_update` | child sessions in the sidebar |
| `session_info_update` | session title/timestamps |
| `request_permission` (request) | `permission.Request` → modal |
| elicitation (request) | `question.Request` → form |

## What this deletes

- ~55 no-op methods and their silent lies;
- `IsACPFrontend` and per-panel backend checks;
- ad-hoc switch arms spread across the adapter.

## Migration slices

1. **Split the interface** into Core + optional hosts; keep `AppWorkspace`
   and `ClientWorkspace` compiling by embedding; delete the ACP stubs.
2. **Move projection** into `internal/acpui` with a table test per update
   kind (no live agent needed). The turn state machine lives there too.
3. **Gate the UI on capabilities**, replacing backend identity checks.
4. **Semantic test agent**: chat-only turns, a real tool call with
   permission, cancel, resume. A model call is never a tool call.

Slice 1 is mechanical but touches every call site; slices 2–3 are where the
architecture pays off.

## Risks

- `Workspace` is also used by the CLI and by client/server mode; the split
  must keep both working and stay interface-compatible for upstream review.
- Upstream wants ACP to work in client/server mode; keeping Core and the
  optional hosts separable is what makes that possible later.
