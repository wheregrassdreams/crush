# ACP agent adapters: Orca, t3code, and our design direction

Status: research note and design direction. Last updated 2026-12-15.
Companion to [ACP_FRONTEND.md](ACP_FRONTEND.md) (target layering) and
[ACP_OPTIMIZATION_ROADMAP.md](ACP_OPTIMIZATION_ROADMAP.md) (scheduling).

> **External research; verify before relying.** Orca and t3code are separate
> products and nothing below was executed in this repository. Claims come from
> their published docs and source, spot-checked 2026-12-14 where linked.
> Statements about *our* code are checked against `internal/workspace` and
> `internal/agents`. **(inference)** marks a conclusion, not a quoted fact;
> **(reported)** marks a claim from the research pass that was not re-verified
> in source.

## Purpose and scope

We support several ACP agents and will keep meeting ones that advertise
different subsets and are occasionally wrong about themselves. Orca and t3code
have shipped multi-agent frontends far enough to have opinions about that. This
note records those opinions, compares them, and turns them into decisions for
this frontend. In scope: capability negotiation, per-agent flavors, action
fallbacks, and event normalization. Out of scope: copying their UI, adding
native transports, proposing protocol extensions.

## Orca

Orca is the broadest integration here. Any CLI agent can be launched as a
terminal; a subset gets "structured chat" over ACP (its DeepSeek Harness entry
is literally `dsh --profile acp`); a few first-party agents get native
transports ([supported agents](https://orca.dev/docs/agents/supported)). The
layering is tiered — **structured (ACP) > native > terminal** — and the
terminal tier keeps hooks, status and session history rather than pretending to
be protocol-shaped.

Everything structured sits behind one `StructuredAgentSessionAdapter`
([source](https://github.com/stablyai/orca/blob/main/src/main/native-chat/agent-session-wire/providers/structured-agent-session-adapter.ts)).
Almost every optional behavior is an optional *method*: `rewind?`,
`forkForRewind?`, `compact?`, `changeThreadGoal?`, `steeringMode?`,
`manageMcp?`, `mcpApps?`, `readCommands?`. A provider implements only what it
can honor; the host consults a capability record before calling one.

That record is flat and small
([source](https://github.com/stablyai/orca/blob/main/src/shared/agent-session/capabilities/agent-session-capabilities.ts)):
`rewind` and `portableRewind`; `fork` as `checkpoint | tip | portable`;
`compact` plus optional `compactInstructions`; `steering` as `inject | queue`;
`approvalEnforcement` as `provider | orca`; and booleans for `threadGoal`,
`contextUsage`, `imagePrompts` and `mcpServers`. Every field is a strategy
selector, and a few are enums rather than booleans because "yes" has more than
one meaning **(inference)**.

Two rules in the type's header matter more than the fields: branch on declared
capabilities, never names; and **sessions may narrow capabilities but never
widen them**. The adapter follows through — rewind support is narrowed per
session (`rewindSupport?`) and an idle probe may answer `unknown` instead of
guessing. The research pass also reports version-scoped negative observations;
the capability type only shows per-session narrowing, so treat version scoping
as a pattern to adopt, not a copied mechanism **(reported)**.

Orca journals session state with item identity (`AgentJournalTurnItem`,
`AgentJournalItemIdentity`; "the host owns journal/lease authority"); the
research pass describes that store as SQLite **(reported)**. Its docs are blunt
about the boundary: "a worktree is an isolated checkout, not a security
sandbox".

## t3code

t3code separates *how to talk* from *what is running*: `ProviderDriver` (spawn
and protocol), `ProviderInstance` (one running connection, own state and
credentials), `ProviderAdapterV2` (versioned adapter surface) and
`SessionRuntime` (turns and item streaming)
([providers](https://github.com/pingdotgg/t3code/blob/main/docs/internals/03_providers.md),
[architecture](https://github.com/pingdotgg/t3code/blob/main/docs/internals/01_architecture.md)).
Orchestration reads "declared capabilities, never provider names"; a capability
left enabled that fails at runtime is called a bug.

Its ACP handling is deliberately boring: a generic core that follows the spec
strictly for non-first-party agents, with no agent-id checks, vendor extensions
or driver-specific workarounds. A dedicated ACP "flavor" is reserved for
first-party drivers needing behavior outside the spec; native
`ProviderAdapterV2` adapters exist only for non-ACP protocols. That is the
cleanest statement in either project of what a flavor may and may not do.

The capability record is the opposite of Orca's: 12 groups, 70+ fields, quality
enums, and an enforcement field per capability (`native` vs
`client-boundary`) ([contracts](https://github.com/pingdotgg/t3code/blob/main/packages/contracts/src/orchestrationV2.ts)).
The same file defines the event side: a 17-variant event union normalized into
a ~30-kind turn-item taxonomy **(reported; not re-counted here)**.

Fallbacks are explicit and non-emulating: absent fork degrades to portable
context handoff ([handoffs](https://github.com/pingdotgg/t3code/blob/main/docs/user/portable-handoffs.md)),
absent rollback is rejected *before* touching files, an offered-but-unenforced
permission mode is never faked by auto-answering, and native approval/question
option IDs pass through unchanged (negotiated `loadSession`, `fork` and
`promptCapabilities` come straight from initialize —
[ACP](https://github.com/pingdotgg/t3code/blob/main/docs/user/providers-acp.md)).
T3 also injects its own authenticated MCP server so agents can reach T3 tools:
a superset without a protocol change.

## Comparison

| Concern | Orca | t3code | What we take |
| --- | --- | --- | --- |
| Transport tiers | ACP structured > native > terminal | ACP core + first-party flavors; native for non-ACP | Stay ACP-only; make tiering data when a second tier exists |
| Common interface | one adapter, optional methods | driver/instance/adapter/runtime split | Keep `Workspace` + optional hosts; split only with a second transport |
| Capability model | flat, boolean/enum, session-narrowed | 12 groups, 70+ fields, quality + enforcement | Start flat; add a field when a strategy needs it |
| Unknown | `unknown` where no correlated answer | absent/unknown degrade conservatively | Tri-state; never read "false" as "unsupported" |
| Event normalization | journal turn items with identity | 17-event union → ~30 turn items | One fold into stable items; replay reuses it |
| Resume | `session/load` / resume | negotiated `loadSession` | Ordered load → resume → local copy |
| Fork | agent fork, tip, portable | portable context handoff | Agent fork today; portable fork is its own decision |
| Compact | offered `/compact`, optional instructions | adapter `compact?` admission | Only an agent-advertised command |
| Permissions | provider vs client enforcement | native vs client-boundary, IDs unchanged | Agent enforces; we answer requests |
| Not abstracted | auth, accounts, usage per agent | install, auth, usage, model catalogs, instruction files | Same non-goals |

## What this means for us

### D1. ACP-pessimistic base, negotiated additions

Assume nothing until `initialize` answers: no session list/load/resume/fork/
delete, no system prompt, text-only prompts, no compaction, subagents, usage or
commands. `workspace.Capabilities` is already that list and `Capabilities()`
already reads it; `ErrACPUnsupported` is already the failure shape. The change
is making the set the *only* input to strategy selection. Client capabilities
are the other direction: we already advertise compaction, config options,
subagents and `_meta.crush.extensions`, and declaring one must not create
behavior on our side.

### D2. Tri-state, version-scoped, with provenance

Three values per capability: **advertised**, **denied**, **unknown**. Unknown
is not false: it selects a conservative strategy and may be probed by reading,
rarely by calling. A denial carries the identity that produced it
(`name@version`) and expires with that version — a "no" from 0.4.x must not
silence the affordance on 0.5.0. One table, one row per observation:
`capability | value | scope (name@version) | source | note`.

We already capture `AgentInfo.Version`, and `agents.Profile.NativeQueue` is
already set from the extension echo rather than the name. Missing: recording
scope next to each answer and exposing `(value, source, scope)` to the UI.
Names may select a row of *hints*; they must never answer a capability.

### D3. A flavor layer with a written job description

`internal/agents.Flavor` is the flavor layer (Orca's `AcpDialect` is the same
idea **(reported)**). Allowed: display name/title fallbacks, skill command
prefix, `_meta` namespaces to inspect, preferred renderers for known tool names
(presentation only), context-file conventions that only affect what we append
when the agent advertises `systemPrompt`, and future launch/transport hints.
Forbidden: toggling a capability, choosing a protocol method, changing
permission semantics, rewriting prompt text the agent did not ask for, or
overriding a tri-state answer. The guard is a test: a flavor with every hint
set must leave the negotiated capability set identical.

### D4. Actions get strategies, not branches

| Action | Preferred | Fallback | Honest failure | Today |
| --- | --- | --- | --- | --- |
| resume | `session/load` (replay) | `session/resume` + local transcript | open as new, warn | implemented |
| fork | `session/fork` | portable fork, consent-gated | command explains why | agent only |
| cancel | `session/cancel` | — | report error | always |
| compact | agent-advertised `compact` command | none | "no compaction command" | implemented |
| steer | negotiated `_meta` `steer` | client queue | warn | declared, unused |
| queue | negotiated `queue` | client queue | — | client only |
| prompt images | advertised `promptCapabilities.image` | `@path` text | — | implemented |
| system prompt | advertised, append | drop + warn once | — | implemented |

Two rows are a real gap: `queue` and `steer` are negotiated and displayed, but
no strategy branches on them; `internal/workspace/queue.go` always holds
prompts client-side. Either honor the negotiation or stop declaring it —
"declared and ignored" is the failure mode both projects warn about.

### D5. One fold, stable items, replay-safe

Both projects normalize into items before rendering. We fold `session/update`
straight into `message.Message`, and `applyUpdate(..., emit bool)` already
separates silent replay from live emission — that is the seed. Make it
explicit:

- a per-session turn-item set (`assistant_chunk`, `thought_chunk`,
  `tool_call`, `plan`, `compaction`, `subagent`, `usage`, `config_option`,
  `commands`, `session_info`, `unknown`) with `Seq`, `TurnID`, stable ID and
  raw payload;
- renderers consume items; `message.Message` stays the persisted projection;
- live and replayed updates travel the same fold with `emit=false/true`; a
  replayed transcript must be indistinguishable in IDs and order, or
  resume-only agents keep producing duplicate or missing rows;
- unknown update kinds become an `unknown` item (debug-visible), never a
  silent drop;
- `sessioncache` stores items and stays labelled a client-local copy; `load`
  replay always wins over it.

### D6. Superset through MCP and commands, never new methods

There is no `session/goal` and we will not invent one. Three legitimate
channels:

- **client-hosted MCP tools** passed in `mcpServers` at `session/new` —
  clipboard, editor, file picker, a goal store. The agent calls a tool it was
  told about; both projects do this (Orca's MCP apps, t3code's T3 MCP server).
- **agent-advertised commands** — the composer inserts the exact name and the
  agent executes it.
- **negotiated `_meta` extensions** — only when we declare and the agent
  echoes; `_meta.crush.extensions` already works this way.

Orca's `threadGoal` is instructive for our pending goal decision: the user
sets a goal on the thread, and the agent channel is a separate optional method
(`changeThreadGoal?`) that agent config can disable — the client owns the
record and the agent only receives changes **(inference)**. That supports
option A with optional C enrichment and no protocol change. A client-hosted
tool runs with the client's cwd and credentials, so "worktree is not a sandbox"
applies to us too.

### D7. Honest degradation and non-goals

Non-goals for now: native adapters per agent, PTY fallback, unified
auth/install/usage/model catalogs, merging instruction files beyond the
advertised `systemPrompt`, provider-level permission enforcement, any sandbox
guarantee. When the agent cannot do X, hide or disable the affordance with a
reason and say it once; never emulate X with a prompt shaped like the method.
For data we cannot hide (a resumed session with no replay), label it "local
copy" rather than implying agent history.

## Implementation sequence

The first two slices are deliberately small and unblock the rest.

Status (2026-12-15): slices 1–4 have landed on `acp-frontend`: P0-6 capability
set with provenance (`14c6c8778`), P0-7 action-to-strategy policy table
(`214b84f7b`), P1-9 flavor layer responsibilities (`c10e9c75e`), and P1-10
single event/item fold (`71cc498d2`, `b23cf968d`, `d07931c6d`). Slice 5
(P2-9 client-hosted MCP tools) remains open.

| # | Slice | Roadmap | Exit |
| --- | --- | --- | --- |
| 1 | Capability set: tri-state, provenance, version scope; bool helpers kept for existing call sites | P0-6 | A name cannot set a capability; queue/steer read the set |
| 2 | Strategy table: action → ordered strategy + honest failure | P0-7 | Table-driven tests; resume/fork/compact/queue/steer wired |
| 3 | Flavor layer: `Profile` → flavor with allowed/forbidden surface | P1-9 | Guard test: hints never change capabilities |
| 4 | Single fold: turn-item taxonomy, replay/live parity, cache stores items | P1-10 | Replay and live transcripts identical by ID and order |
| 5 | Client-hosted MCP tool surface, one tool end to end | P2-9 | Tool works only when the agent accepts stdio MCP |

## Open questions

1. **Where does the capability record live?** Grow `workspace.Capabilities`
   (cheap, already read by the UI) or a `capability` package shared by
   workspace and `agents`? Provenance needs a home before P0-6 code.
2. **Are negative observations persisted?** In-code table, config, or the data
   directory, and who prunes rows for versions that no longer exist?
3. **Do we ever probe an unknown?** Reading a capability back is safe; calling
   a mutating method to learn "method not found" is not.
4. **Portable fork.** Consent prompt, seed format (summary vs kept turns), cost
   visibility, and whether the UI calls it a fork at all.
5. **Client-hosted MCP scope.** Always on or opt-in per session, which tools
   first, and a security note since the tools run as the user.
6. **Turn-item persistence and goals.** Extend `sessioncache` or add a store;
   if client goals land (P2-1), are they replayable items or client config?
