# ACP frontend optimization roadmap

Status: living document. Last updated 2026-12-15.

This schedules the remaining work after the ACP-only cutover and the first
round of real DSH use. It is ordered by user-visible correctness first, then
interaction quality, then polish. Each slice is sized for one subagent in an
isolated worktree and ends with tests, a semantic commit, and an integration
review.

## Current baseline

Already landed on `acp-frontend`:

| Area | Commit |
| --- | --- |
| DSH launch (`crush acp`, bare `dsh` profile, `session/resume`) | `7dacc3dd6` |
| Message hover accents and transcript mouse fixes | `2f12c4d7a` |
| Back-to-bottom pill, hover colors aligned with focus | `6bf0b3427` |
| Session resume preflight, cwd-aware titles, no invented times | `c955b7e7e` |
| Transcript block action menu (Copy / Copy to prompt / Expand) | `ad96ee334` |
| ACP-native permission options and multi-file diff review | `5fbb719ba` |
| First-prompt session titles, persisted local renames | `8c715f963` |
| `@` nil callback crash fix | `006362cf4` |
| `@` hover/scroll/click, `ctrl+n/p` navigate only | `b7de11b91` |
| Permission and reasoning-effort palette commands | `8e8de4665` |
| Session transcript cache for resume-only agents | `a7802ed10` |
| Cache race: load before first prompt | `e38008256` |
| Permission modes consolidated into one picker | `8ce4a5cf4` |
| Z-ordered mouse router foundation with modal gating | `53522a6ea` |
| Watch-and-reload Rex dev command | `5228f5e2a` |

In flight:

- Reverse-list pointer hit testing (`fix/reverse-hit-test`). Hover/click in
  the `@` popup must map through the list's `reverse` state, not a mirrored
  copy in completions.

Known ACP/DSH constraints (not backlog bugs):

- ACP has no goal concept (see [Goal support](#goal-support-decision-pending)).
  ACP v1 plans are already mapped to To-Dos.
- DSH advertises `session/resume`, not `session/load`, so the agent keeps
  context but does not replay history. The local transcript cache is a display
  cache, not a replacement for agent persistence.
- DSH's ACP server does not send `subagent_update`, so the sidebar Agents
  section is inert with DSH even though the client supports it.
- DSH's profile defaults to `deepseek-official`; without a key the first turn
  fails until a working model is picked. Model/effort memory is a client fix.

## Principles

1. **Fix at the owner, not at the call site.** Reverse geometry belongs in
   `list.List`; pointer routing belongs in `internal/ui/mouse`; transcript
   persistence belongs in `workspace`/`sessioncache`.
2. **One state.** Do not add mirrored item orders, duplicate hover owners, or
   per-widget copies of screen geometry.
3. **Capabilities, not backend identity.** Hide an affordance when the agent
   does not advertise the capability; keep a documented fallback when it does
   not.
4. **Every slice is shippable.** Build, focused tests, full suite where
   feasible, `gofmt`, and a semantic commit.
5. **Coordinate, don't serialize.** Independent slices run in worktrees; the
   lead reviews conflicts rather than letting agents edit the same file
   concurrently.

## Adapter architecture

[ACP_AGENT_ADAPTERS.md](ACP_AGENT_ADAPTERS.md) records what Orca and t3code
learned running many agents, and the decisions that follow here: an
ACP-pessimistic base plus a negotiated capability set, tri-state
version-scoped capabilities instead of agent-name checks, a flavor layer with
an explicit allowed surface, an action→strategy policy table, and one
event/item fold shared by live turns and replay. Its first two slices (P0-6,
P0-7) are the highest-leverage step and unblock the rest.

Transport direction (planned, not started): the DSH sideband client and
staged plugin features come first, then a Codex native `codex app-server`
adapter behind the transport-neutral core and optional hosts, while Claude
Code stays ACP-first with frontend ACP negotiation upgrades. Details and
sources are in [ACP_AGENT_ADAPTERS.md § Codex and Claude Code](ACP_AGENT_ADAPTERS.md#codex-and-claude-code)
and [DSH_ACP_SIDEBAND.md](DSH_ACP_SIDEBAND.md).

## Backlog

### P0 — correctness and durability

| ID | Item | Effort | Depends on | Acceptance |
| --- | --- | --- | --- | --- |
| P0-1 | Reverse-list hit testing in `list.List` | S | — | Top/bottom hover and click select the rendered row in the `@` popup, including gaps, partial items, and underfilled viewports. No mirrored state in completions. |
| P0-2 | Session cache durability | S | — | `fsync` file and directory before/after rename; Windows rename retry reuses the config helper. |
| P0-3 | Session cache flush retry | S | — | A failed save keeps the dirty flag, warns once, and retries; no silent lost turn. |
| P0-4 | Session cache multi-process policy | M | P0-2 | Two TUIs in one project either refuse a second writer or merge/refuse instead of silently overwriting a whole turn. |
| P0-5 | Turn-aware cache truncation | M | P0-3 | Trim only at turn boundaries; persist dropped counts; never start with an orphan tool result. |

### P1 — interaction and daily usability

| ID | Item | Effort | Depends on | Acceptance |
| --- | --- | --- | --- | --- |
| P1-1 | Scrollbars everywhere | M | mouse router | Chat, sidebar, dialog lists: pointer-over tracks, drag thumb, click track; no text selection when grabbing the bar. |
| P1-2 | Chrome pointer support | M | mouse router | Pills row expands/collapses on click and hover; header `ctrl+d`, status/help hints, and compact details overlay are clickable; overlay stops click-through. |
| P1-3 | File picker and image preview mouse | M | mouse router | Row hover/click/double-click/wheel; preview arrows/click; outside close. |
| P1-4 | MCP config and settings dialogs | M | mouse router | Row hover/click/wheel and field click/focus in MCP config; wheel and outside-close consistency in Themes/Notifications/Auth/Arguments. |
| P1-5 | Sidebar Agents interactivity | M | subagent data | Hover/click a child row to open its transcript; hide/disable when unavailable. |
| P1-6 | Model/effort memory per agent | M | — | Remember last working model and effort per agent; apply to new sessions; never silently use an unavailable value. |
| P1-7 | Block menu completion | S | message actions | Add Maximize for long blocks; keep copy snapshot semantics documented. |
| P1-8 | Composer pointer polish | S | mouse router | Attachment chips hover/tooltip; textarea double/triple click and drag edge auto-scroll. |

P1-5 landed on `acp-frontend` (`4814ff154`): sidebar Agents child rows are
hoverable and openable. The in-progress compaction spinner also animates
(`4da1ff2bd`).

Interaction-surface audit: [ACP_UI_INTERACTION_AUDIT.md](ACP_UI_INTERACTION_AUDIT.md)
inventories the current dialog/overlay surfaces and records Keep/Move/Hybrid
target forms plus proposed slices (plan only; not implemented). It is input for
future interaction work and does not change the slice IDs above.

### P2 — product depth

| ID | Item | Effort | Depends on | Acceptance |
| --- | --- | --- | --- | --- |
| P2-1 | [Goal UX](#goal-support-decision-pending) (decision pending) | M | decision | Option chosen in the goal-support section; first slice follows its sequence and invents no ACP method. |
| P2-2 | Subagent panel/dock | L | P1-5 | Multiple child rows, state glyphs, click to open, works only when the agent advertises subagents. |
| P2-3 | Expand-on-failure policy | S | — | Failed tool calls default expanded by policy; reads stay collapsed; tests per status. |
| P2-4 | Todo priority pills | S | — | Render existing `session.Todo.Priority` with semantic colors. |
| P2-5 | Dynamic terminal title / attention | S | — | Title names agent and cwd; flashes or marks attention while approval is pending. |
| P2-6 | `!` command risk warning | M | — | Conservative analyzer highlights destructive commands before execution; no hard block. |
| P2-7 | Searchable context help | M | — | Grouped, filterable help dialog; status bar still shows short help. |
| P2-8 | `@` tree view | S | — | Tab swaps fuzzy list and project tree while preserving query and selection. |

### Planned adapter slices

IDs continue the numbering above and map one-to-one to the implementation
sequence in
[ACP_AGENT_ADAPTERS.md](ACP_AGENT_ADAPTERS.md#implementation-sequence).

Status (2026-12-15): P0-6 (`14c6c8778`), P0-7 (`214b84f7b`), P1-9
(`c10e9c75e`), and P1-10 (`71cc498d2`, `b23cf968d`, `d07931c6d`) have landed
on `acp-frontend`. P2-9 remains open. The transport slices in the next table
are planned and not started.

| ID | Item | Effort | Depends on | Acceptance |
| --- | --- | --- | --- | --- |
| P0-6 | Capability set with provenance | M | — | Every capability carries value (advertised/denied/unknown), source and scope (`name@version`); existing bool call sites keep working; queue/steer read the set; no agent-name check can change an answer. |
| P0-7 | Action→strategy policy table | M | P0-6 | Resume, fork, cancel, compact, queue, steer, prompt images and system prompt each resolve through one table; an unavailable strategy reports a reason instead of emulating a method. |
| P1-9 | Flavor layer responsibilities | S | P0-6 | `agents.Profile` states its allowed and forbidden surface; a test proves hints cannot change the capability set. |
| P1-10 | Single event/item fold | L | P0-6 | Turn-item taxonomy with stable IDs and order; live and replayed updates share it; the cache stores items; unknown update kinds stay visible. |
| P2-9 | Client-hosted MCP tools | L | decision | One Crush-local tool reaches the agent through `mcpServers`, exposed only when the agent accepts stdio MCP; no protocol method invented. |

### Planned transport slices (not started)

Direction only; sequence and acceptance live in
[ACP_AGENT_ADAPTERS.md](ACP_AGENT_ADAPTERS.md#codex-and-claude-code).
The DSH plugin scaffold landed at `62367263c`, but real DSH activation and
the Crush/frontend sideband client are pending.

| ID | Item | Effort | Depends on | Acceptance |
| --- | --- | --- | --- | --- |
| P2-10 | DSH sideband client and staged plugin features | L | real DSH activation | Discovery/token connect, `initialize`/`subscribe`, live `assistant/stream` reconciled with durable `session/event` through the single item fold, reconnect/resync; staged commands, questions, permissions/approvals, subagents, compaction, goals, queue/steer and jobs gated by the feature manifest. ACP remains the baseline. |
| P2-11 | Codex native app-server spike | M | P2-10, Codex app-server research | Timeboxed probe behind transport-neutral core/optional hosts: initialize/version/capability cache, thread→turn→item event mapping, one approval flow, reconnect/resync, and a single-transport thread-ownership guard so `codex-acp` and native never attach the same thread. Exit decision records gaps and effort estimate. |
| P2-12 | Codex native app-server adapter | XL | P2-11 | Core adapter (fine-grained streaming, `turn/steer`, `thread/fork`/revert, approvals with native IDs/amendments, compaction, usage, model/service tiers) behind optional hosts; `codex-acp` stays the fallback; no second UI fold. Full depth (goals, background terminals, subagent threads, dynamic tools) staged after core. |
| P2-13 | Claude Code ACP negotiation upgrades | M | P0-6 | Frontend advertises/consumes session cursors and fork-at-message, negotiates `_session/steering` and `claudeCode.promptQueueing` with client-queue fallback, handles plan capability/plan-file updates and child sessions, all capability-gated. No native Claude sidecar. |

## Goal support (decision pending)

P2-1 is a decision, not an implementation. This section records what the
protocol can and cannot express, the three viable shapes, and the questions
that block a choice. Nothing here changes the ACP surface.

### What ACP provides

| Signal | What it carries | How this frontend uses it |
| --- | --- | --- |
| `plan` session update | Complete `PlanEntry` list every time: content, priority (high/medium/low), status (pending/in_progress/completed) | `internal/workspace/plan.go` folds it into `session.Todo`; `pills.go` renders the To-Do pill; priorities are kept for P2-4 |
| `tool_call` / `tool_call_update` | Name, title, kind, `rawInput`, content, locations | `chat.NewToolMessageItem` picks a renderer; an unknown name becomes `GenericToolMessageItem`, which pretty-prints the name and dumps `rawInput` as JSON |
| `config_option_update` / `set_config_option` | Agent-advertised select or boolean options (model, mode, thought level, speed) | Model and effort pickers; not a content channel, and the client cannot add an option |
| `available_commands_update` | Slash commands the agent executes | Palette inserts the advertised name into the composer; the client never runs one |
| `_meta` extensions | Names negotiated under `_meta.crush.extensions` (`queue`, `steer`) | Capability is on only after the agent echoes the name; see `internal/agents` |

There is no `goal` field, no method to set, read, or list one, and no
client-to-agent channel for intent beyond the prompt and config options. The
client also cannot write a plan: only the agent sends `plan` updates, so the
To-Do list is read-only here. A goal in this frontend can therefore have
exactly three sources: the user (client-local), an agent tool call (opaque
unless its schema is confirmed), or a negotiated extension (DSH offers none
today).

### A. Client-local goal

A user-owned goal stored by the client and rendered beside the agent's plan.
It works with every agent and never depends on an agent feature.

- **Persistence.** There is no database. Session titles already persist through
  `options.session_titles` in the global config; a goal is user content and can
  outgrow a config key, so prefer a small client-local JSON store keyed by
  session, written with the same atomic rename and lock discipline as
  `sessioncache`. A capped one-line goal can start in `options.session_goals`.
- **Commands.** Client palette entries only: Set Goal, Complete Goal, Clear
  Goal (confirmed). They live in the "Client Commands" group in
  `internal/ui/dialog/commands.go`, like Rename Session and Export. They never
  become a prompt, a slash command, or an agent round-trip.
- **UI placement.** A sidebar line under the model section is the cheapest
  honest slot; full text can open on hover or in the transcript. A third pill
  section is possible but costs a `pillSection` value, focus cycling, and
  expansion height in `pillsAreaHeight`; only do that if the daily loop needs
  the goal visible next to the To-Do pill.
- **Completion semantics.** Explicit user action only. Completing every todo
  does not complete the goal, and an empty goal is not inferred from the first
  prompt. Clear is destructive and confirmed.
- **Coexistence with plans.** The goal is the why; the plan is the next steps.
  Both render, and neither copies into the other. A goal must not be stored in
  `session.Todos`: the next `plan` update replaces todos wholesale, so the
  goal would be silently deleted and the ownership would be wrong.
- **Trade-off.** The agent does not know the goal. After `session/resume` the
  user may see a goal the agent is no longer pursuing.

### B. DSH-specific goal rendering

Recognize the tool calls behind DSH's internal goal feature, fold them into a
goal view, and render a dedicated card or panel instead of a generic tool card.

No mapping exists yet, and the names and parameters are not confirmed. Every
unrecognized call goes through `GenericToolMessageItem`, so discovery is
mechanical: record a goal-shaped DSH session and capture each `name`,
`rawInput`, and update sequence. It is possible the feature never crosses the
ACP automation surface; that is the first thing to establish.

- **Adaptation.** A `GoalToolMessageItem` selected by tool name, not by agent
  name; tolerant parsing of `rawInput`; latest-state folding beside
  `session.Todos`; generic rendering for any shape the parser does not know.
  Feature-detect from observed calls. Profiles are presentation only, and
  `NativeQueue` sets the precedent: a protocol feature turns on through
  negotiation, never through the reported agent name.
- **Coupling risks.** Tool names and parameters can change without notice;
  input may stream partially; the feature may be several tools (create,
  update, complete) or one; DSH may not send a result; and a call that arrives
  before any assistant message is dropped today by `applyToolCall`, so the
  card would not even appear in the transcript. Schema versioning is unknown.
- **Upgrade path.** The honest contract is a negotiated `_meta` extension
  (for example a `goal` name under `_meta.crush.extensions`, echoed by the
  agent), which makes typed fields and their version explicit. That needs a
  DSH change and is not available now.
- **Coverage.** DSH only, unless another agent exposes the same tool.

### C. Hybrid

The local goal is the source of truth and always works. Agent-specific
enrichment is additive: when DSH goal calls are recognized, attach the agent's
claimed state to the local goal as a status line, or show both ("goal: ship
the ACP frontend · agent: 2/5 steps"). Enrichment never creates, completes, or
overwrites a local goal, and its absence changes nothing.

This is A now with B later. It is the best long-term shape and the most work:
two sources can disagree, so the UI must label ownership, and the enrichment
is exactly as fragile as B.

### Decision matrix

| Criterion | A local | B DSH render | C hybrid |
| --- | --- | --- | --- |
| Backend independence | Full | DSH only | Full; enrichment DSH only |
| Agent coverage | Every agent | DSH, plus Crush if it shares the tool | Every agent; richer on DSH |
| Effort | M: storage, UI, commands | S–M after discovery, unknown before | L: A first, B as follow-up |
| Persistence | Client-owned; survives restart | Only as good as tool history; the agent replays no plan, and the local cache is display-only | A's persistence plus ephemeral enrichment |
| UX risk | Goal can drift from what the agent does | Card churns with an unpublished schema; may never appear | Drift plus disagreement between the two |
| Schema risk | None | High | High only in the enrichment |

**Recommended default: A for the first slice, aimed at C.** B alone should not
be scheduled until discovery confirms a stable schema. If it does not, C
collapses to A and the roadmap is still honest.

### Questions to answer before implementation

1. **Scope and storage.** Per session or per project? Config key or a dedicated
   local file with atomic writes and a lock? Do goals survive a session the
   agent deleted or no longer lists?
2. **Authority.** User only, or may the agent set and complete one? Under A
   the agent has no channel, so an agent-set goal needs B/C enrichment or a
   user confirmation step. Does an agent claim only annotate, or can it
   complete?
3. **Relation to To-Dos.** Is the goal the why above the agent's plan, or does
   one goal own the plan? What shows when the next plan no longer matches the
   goal?
4. **Persistence and resume.** `session/resume` keeps the agent's context but
   replays no plan or tool history, so the client's goal outlives the agent's
   plan. Should the next prompt mention the goal at all, and if so, in the
   system prompt or in the prompt text?
5. **DSH surface.** Which tool names, `rawInput` fields, result shapes, and
   status vocabulary does the goal feature use over ACP? Does it emit `plan`
   alongside? Would DSH echo an extension name? Answer from captured traffic,
   not documentation.
6. **Multiplicity.** One active goal per session, or a list? If a list, which
   one the sidebar shows and what Complete means for the set.

### Proposed implementation sequence

| Step | Work | Output |
| --- | --- | --- |
| 1. Discovery | Capture raw DSH tool calls and plan updates in a goal-shaped session; decide A or C. | A short note here; no code. |
| 2. Storage | Goal type, per-session store, atomic write and lock, load on open, text cap and validation. | Round-trip, missing/corrupt file, concurrent writer tests. |
| 3. UI | Sidebar goal line first, full text on hover; a pill only if the daily loop needs it. | Golden screens for empty/set/completed; no layout shift when absent. |
| 4. Commands | Set, Complete, Clear (confirmed) in the client palette. | Action tests; entries hidden without a session. |
| 5. Tests | Plan update never touches the goal; resume loads it; unknown calls stay generic. | Focused package tests plus a Rex pane check. |
| 6. Enrichment (optional) | Only if step 1 found a stable schema: recognizing renderer, ownership labels, fallback. | Follow-up commits; never a prerequisite for A. |

Explicit non-goals:

- No invented ACP method, field, or `session/update` type. The client never
  sends a goal, a plan, or a goal status to the agent.
- No second todo list. Goals do not live in `session.Todos`, do not reuse
  `TodoStatus`, and are never completed by plan progress.
- No inference from agent prose, session titles, or the first prompt.
- No agent-name gating: recognize data (observed calls or a negotiated
  extension), not "DSH means goals".
- No resurrected backend or database, no permission gate, no effect on whether
  a prompt is sent.

## Schedule

Dates are targets, not commitments. Each row is one integration batch.

| Window | Batch | Slices | Exit |
| --- | --- | --- | --- |
| Dec 15 | Stabilize | P0-1, P0-2, P0-3 | Reverse hover fixed; cache survives crash and transient write failure; full suite green. |
| Dec 16 | Scroll and chrome | P1-1, P1-2 | Scrollbars are interactive; pills/header/status/details respond; no click-through. |
| Dec 17 | Remaining dialogs | P1-3, P1-4 | Attachment and settings flows are pointer-complete. |
| Dec 18 | Daily-loop polish | P1-6, P1-7, P1-8 | Model/effort persist; block menu and composer feel finished. |
| Dec 19 | Multi-process/truncation | P0-4, P0-5 | Two TUIs and long transcripts behave predictably. |
| Dec 20 | Agents and goals | P2-1, P1-5, P2-2 | Goal decision confirmed (A or C) and scoped into slices; discovery done; child sessions openable. |
| Dec 21 | Polish | P2-3, P2-4, P2-5 | Failure expansion, priorities, terminal title. |
| Dec 22 | Frontier | P2-6, P2-7, P2-8 | Bang warnings, searchable help, unified `@`. |

Of the adapter slices, P0-6, P0-7, P1-9, and P1-10 have landed; P2-9 and the
planned transport slices (P2-10 through P2-13) have no window yet.

If capacity is short, drop in this order: P2-8, P2-7, P2-2, P2-1.

## Open decisions

1. **Goal support.** Client-local goal (A), DSH goal-tool rendering (B), or
   hybrid (C)? Recommended default is A first, aimed at C; B waits on
   discovery. The matrix, the six blocking questions, and the sequence are in
   [Goal support](#goal-support-decision-pending). P2-1 stays "decision
   pending" until they are answered.
2. **Subagent scope.** DSH emits no child updates, so the clickable panel only
   pays off for other agents. Build it anyway, or keep the sidebar read-only?
3. **Cache privacy.** Add a config/env opt-out for transcript caching? The
   cache is plaintext under the data directory.
4. **Go toolchain.** Keep the `-modfile` workaround, lower `go.mod` to 1.27.3,
   or upgrade the dev shell to Go 1.27.4. The dev script currently handles it
   transparently.

## Verification protocol

Per slice:

```sh
cp go.mod /tmp/<slice>.mod && cp go.sum /tmp/<slice>.sum
sed -i 's/^go 1\.27\.4$/go 1.27.3/' /tmp/<slice>.mod
CGO_ENABLED=0 go build -modfile=/tmp/<slice>.mod .
CGO_ENABLED=0 go test -modfile=/tmp/<slice>.mod ./... -count=1
CGO_ENABLED=0 go vet -modfile=/tmp/<slice>.mod <changed packages>
gofmt -l <changed files>
```

UI slices additionally need a Rex pane check: build with
`./scripts/dev-acp.sh --once --no-rex`, restart `/tmp/crush acp`, and exercise
the new pointer path by hand.

Integration: cherry-pick the slice commit onto `acp-frontend`, resolve only
semantic conflicts, run the full suite, then remove the worktree. Never merge
two slices that touch the same routing function without a follow-up test.

## Ownership

- Slices run in `git worktree add /tmp/crush-<slice> -b <branch> HEAD`.
- The lead writes this document and merges; subagents write code and tests.
- One active slice per overlapping file set. `internal/ui/model/ui.go` is the
  hot file: schedule pointer slices against it one at a time.
