# DSH command nativization audit

Status: read-only audit for `docs/command-nativization` (base `d69228b5b`).
No production code was changed by the audit itself.

## Implementation status (updated 2026-12-15)

The proposed sequence in §6 has landed on `acp-frontend`:

- **S1 Plan single entry** — native DSH plan via `commands.execute` and the
  durable plan state (`1c4118481`).
- **S1b Permission dedupe / S5 Palette cleanup and escape hatches** — one
  canonical entry per nativized capability, descriptor identity preserved,
  typed slash aliases still execute (`5e9e697dc`).
- **S2 Goal workspace + native UI** — `goals.get`/`goals.control`, goal strip
  and dialog (`d9d2fa0ed`).
- **S3 Queue/steer native controls** — sideband queue host, per-item
  edit/remove/steer/clear, internal-item filtering
  (`e16ee4458`, `eb2f09fc5`, `cb051b230`, `9e50b0c9a`).
- **S4 Subagent follow-up + discoverability** — the transcript dialog prompts
  a child through `SubagentControlHost` (`p`, queue/steer delivery, inline
  errors with preserved draft), and the palette reaches Background Jobs and
  Agents through keyboard/mouse pickers with honest empty/unavailable
  warnings.
- **S6 remains open as a product decision** — client-side Export Transcript
  already covers the local export use case; DSH registry-only `/export` and
  sideband `skills/list` discovery are intentionally not added.

The snapshot sections below describe the pre-implementation gaps at base
`d69228b5b`; keep them as audit evidence, not as a live gap list.

Scope: the commands returned by the live `acp` sideband for the project
session, the DSH 0.2.2-rc.5 command registry, the `dsh-acp-completion`
plugin's `commands`/`goals`/`queue` features, and the Crush TUI's native
entries and workspace sideband wiring.

Principle: generic, universal capabilities belong in the TUI as first-class
affordances (keys, palette actions, panels, chips). Slash commands are
reserved for special commands, externally added commands (skills, custom
agent commands), and escape-hatch aliases for nativized capabilities.

## 1. Live evidence

Read-only RPCs against the running sideband from
`/run/user/1000/dsh-acp-completion-1000.json` (token omitted). The live
project session is `ac9e7c43-8859-4839-911f-90fbb729f7c4` ("直接回复ready",
cwd `/home/zane/Workspace/code/projects/crush`); `sessions.list` showed it
as the only live session in the project.

`initialize` negotiated all ready features, including `commands`,
`user-questions`, `permissions`, `subagents`, `compaction`, `goals`,
`session-events`, `sessions`, `queue`, `jobs`, and `resync`.

`commands.list { "sessionId": "ac9e7c43-8859-4839-911f-90fbb729f7c4" }`:

```json
{
  "sessionId": "ac9e7c43-8859-4839-911f-90fbb729f7c4",
  "commands": [
    {
      "definitionId": "@deepseek-ai/dsh-command-compact",
      "name": "compact",
      "description": "Compact older conversation history",
      "source": "@deepseek-ai/dsh-command-compact"
    },
    {
      "definitionId": "@deepseek-ai/dsh-command-feedback",
      "name": "feedback",
      "description": "Record feedback about this session",
      "input": { "hint": "<text>" },
      "inputHint": "<text>",
      "source": "@deepseek-ai/dsh-command-feedback"
    },
    {
      "definitionId": "@deepseek-ai/dsh-command-goal",
      "name": "goal",
      "description": "Set or view the goal for a long-running task",
      "input": {
        "hint": "[<objective>|clear|edit <objective>|pause|resume]",
        "attachments": true
      },
      "inputHint": "[<objective>|clear|edit <objective>|pause|resume]",
      "source": "@deepseek-ai/dsh-command-goal"
    },
    {
      "definitionId": "@deepseek-ai/dsh-permission-presets",
      "name": "permission",
      "description": "Switch the permission preset (sandbox mode + approval policy)",
      "input": { "hint": "<preset>" },
      "inputHint": "<preset>",
      "source": "@deepseek-ai/dsh-permission-presets"
    },
    {
      "definitionId": "@deepseek-ai/dsh-plan-mode",
      "name": "plan",
      "description": "Enter or leave plan mode",
      "input": { "hint": "[off|message]", "attachments": true },
      "inputHint": "[off|message]",
      "source": "@deepseek-ai/dsh-plan-mode"
    }
  ]
}
```

Only `sessionId` and `commands` are shown above; no other RPC or prompt was
sent. The live command set is exactly the five commands mounted by
`dsh-base`: `/compact`, `/feedback`, `/goal`, `/permission`, `/plan`.

## 2. Inventory

### 2.1 DSH commands in the real profile (5)

| Command | Source / owner | What it does | Current native UI entry and behavior | Duplication status | Recommendation | Suggested next slice / owner |
| --- | --- | --- | --- | --- | --- | --- |
| `/compact` | `@deepseek-ai/dsh-command-compact` (mounted by `dsh-base` `command-compact`) | Runs one manual compaction through `ctx.compaction.compactNow`; no arguments. | **Yes:** client palette "Compact Conversation" (`compact_conversation`, `ActionCompactConversation`) calls `compactConversation()`, resolves `ActionCompact`, matches the sideband `/compact`, and calls `commands.execute` directly (`internal/ui/model/compact_conversation.go:27-49`, `ui.go:2924-2926`, `sideband_commands.go:53-79`). | **Duplicated:** the same palette also shows an "Agent Commands" row `/compact` that only inserts `/compact ` (`commands.go:453-458,590-643`). "Compact Layout" also carries alias `compact` (`commands.go:509-511`), which collides when filtering for compact. | **Nativize (already done), then dedupe palette:** hide the `/compact` Agent Commands row while the native action exists; keep typed `/compact` executable; rename the layout alias to avoid the filter collision. | S5 (palette dedupe), UI dialog/model owner. |
| `/permission` | `@deepseek-ai/dsh-permission-presets` | Switches the durable sandbox + approval preset; with no argument reports current preset and available names. | **Yes, via sideband:** palette "Permission" opens `PermissionMode`; when sideband presets are cached, the picker shows DSH presets and `ActionSetPermissionPreset` calls `PermissionPresetHost.SetPermissionPreset` → `permissions.set` (`permission_mode.go:305-372`, `ui.go:2551-2555`, `permission_presets.go:32-58`, `sideband_permissions.go:93-170`). It deliberately does not send ACP `session/set_mode`. | **Duplicated and conflicted:** `/permission` also appears as an Agent Commands slash row; "Toggle Yolo Mode" / "Toggle Sysadmin Mode" (`commands.go:552-553`) and the Shift+Tab YOLO rung call the local `PermissionSetMode` → ACP `session/set_mode` with `ask`/`code` (`ui.go:5591-5630,5764-5781`, `acp_workspace.go:2365-2423`), not DSH presets. | **Nativize (picker is canonical when presets are available), dedupe:** hide the `/permission` palette row; reconcile or hide local YOLO/Sysadmin controls when sideband presets own permission policy; keep typed `/permission <preset>` as an alias. | S1b (permission dedupe), UI model + workspace owner. |
| `/plan` | `@deepseek-ai/dsh-plan-mode` | Enters/leaves durable plan mode (`plan/mode`), adds plan guidance to model steps, and exposes the `exit_plan_mode` review tool. `/plan off` exits; optional message/attachments steer entry. | **No DSH entry.** Shift+Tab "plan" is local UI-only: `toggleInputMode` → `setInputMode(uiInputModePlan)` calls `AgentSetMain("plan")`, which is a no-op on `ACPWorkspace` (`acp_workspace.go:2274-2275`), sets local prompt/badge, and looks for Crush's private `<!-- CRUSH_PLAN_READY -->` sentinel to open a handoff (`ui.go:5764-5860,7028-7118`, `common.go:28-46`). DSH never receives `/plan`, so DSH plan guidance and `exit_plan_mode` are not activated. The palette `/plan` row only inserts `/plan `; submitting it then runs `commands.execute` via `handleSidebandCommand` and displays a notice, but no native state tracks it. | **Conflicted duplicate capability:** local Shift+Tab plan mode and the sideband `/plan` command are two different implementations with the same name/mental model. | **Nativize one plan entry bound to DSH `/plan`** when the plan command is advertised (use descriptor identity, not flavor). Track active state from the command result/`plan/mode` session event; show the plan badge/chip; use `exit_plan_mode` review via user questions. Keep local plan mode only as an explicit fallback for agents without a plan command, or retire it for ACP. Hide the `/plan` palette row once the native entry exists; keep typed `/plan`, `/plan off`, `/plan <message>` as aliases. | S1 (plan single entry), workspace command capability + UI model owner. |
| `/goal` | `@deepseek-ai/dsh-command-goal` | Shows, creates, edits, pauses, resumes, or clears the durable same-session goal; accepts attachments with create/edit. | **None.** No goal UI exists in `internal/ui`; the palette `/goal` row only inserts text, and typed `/goal` executes via sideband `commands.execute`. The plugin already exposes ready `goals.get` / `goals.control` / `goals/update` / `goals/activation`, but the Crush workspace does not request the `goals` feature, subscribe to its channel, or implement a GoalHost (`internal/workspace/sideband_stream.go:182-220`, `sideband_questions.go:212-238`; no goal files in `internal/workspace` or `internal/ui`). | **Slash-only** (palette Agent Commands row + typed execution); plugin RPC is ready but unused by Crush. | **Nativize (generic control feature):** add workspace GoalHost (`goals.get`/`goals.control`, fold notifications), a native goal strip/sidebar line with edit/pause/resume/clear, and palette entry/actions. Hide the `/goal` palette row once native; keep typed `/goal ...` alias. | S2 (goal workspace + UI), workspace sideband client + UI owner. |
| `/feedback` | `@deepseek-ai/dsh-command-feedback` | Records one `feedback/record` session-log event with text; no model turn. | **None.** No native UI; `/feedback` appears as an Agent Commands slash row and typed `/feedback <text>` executes through sideband `commands.execute`. | **Slash-only by design.** | **Keep slash** (special/session feedback). Optionally add a native "Send Feedback…" palette action later, but it is not a generic workflow control. Keep row visible and typed alias working. | No nativization slice required; optional polish later. |

### 2.2 Registry-only commands and external slash commands

| Entry | Source / owner | What it does | Current native UI entry | Duplication / visibility | Recommendation | Next slice / owner |
| --- | --- | --- | --- | --- | --- | --- |
| `/export` (registry-only) | `@deepseek-ai/dsh-session-log-export`; listed in `dsh-commands` `BUILTINS` but mounted only by the web app (`dsh-web-app/cordis.patch.yml:68`), not by `acp`/`dsh-base`. | Requests a session log ZIP download through web HTTP routes; with arguments returns a usage error. Not in the live `commands.list` (5 commands). | Crush's "Export Transcript" (`export_transcript`) is a separate client-local transcript export, not DSH `/export` (`commands.go:470`). | Slash/registry-only; absent from live profile. | **Missing feature / needs design** if DSH session logs should be exportable in Crush: define a sideband transfer or keep it out. Do not surface a fake slash row; keep Crush Export Transcript distinct. | S6 or backlog, workspace + UI design owner. |
| Skills | DSH `dsh-skill` + `dsh-skill-filesystem` + `dsh-tool-skill`; web/TUI surface via `dsh-client-ui-skill` (`skills/list` + `/` source, host pre-step recognizes leading `/name`). Not `ctx.commands`, so not in `commands.list`. | User-invocable skills load their instructions when invoked as `/name`; `modelInvocable`/`userInvocable` policy decides surfaces. | None in Crush. Crush's palette only composes ACP `available_commands` + sideband `commands`; the sideband exposes no `skills/list`, so DSH skills do not appear as palette rows. A typed unknown slash line falls through to the normal prompt path (`ui.go:3236-3259`), which is how DSH's host-side `/name` recognition could still work. For flavors with `SkillPrefix` (`skill:` for Claude/DSH), advertised `skill:*` commands are shown under the Skills heading as insert-only rows (`commands.go:590-643`, `agents.go:122-126`). | **External slash-only** (and absent from the live palette for DSH). | **Keep slash** (externally added commands are exactly the slash use case). Optional later feature: sideband `skills/list` so Crush can show a Skills palette group; do not nativize individual skills into client actions. | Backlog (optional skills discovery), workspace + UI owner. |
| Custom Crush commands | Crush `internal/commands` (`user:` from `~/.config/crush/commands`, `~/.crush/commands`; `project:` from data dir commands). | Markdown prompt templates with `$ARG` arguments; `ActionRunCustomCommand` substitutes arguments and sends the content as a prompt, not a DSH command. | User Commands tab in the palette (`commands.go:419-436`); not in Agent Commands. | **External slash-only** by design. | **Keep slash.** No nativization; custom prompt commands are user-added commands, not built-in product capabilities. | None. |

### 2.3 Tool vs command note

`commands.list` is the `ctx.commands` registry only: `/compact`, `/feedback`,
`/goal`, `/permission`, `/plan` in the real profile. DSH tools are not
commands and never appear there. In particular:

- `ask_user_question` is `@deepseek-ai/dsh-tool-ask-user`, a model-facing
  tool over the `user-questions` seam; it is **not mounted in the ACP
  profile** (`dsh-base/cordis.patch.yml` has no `tool-ask-user` row; the
  package exists for presets that compose it). Its UI path is already
  native: the sideband `user-questions` waterfall answerer and ACP
  elicitation both feed the TUI question forms. Mounting the tool is the
  separate fix in progress (`fix/ask-user-tool`) and should not be folded
  into command nativization.
- `tool-goal`, `tool-jobs`, `tool-skill`, `tool-subagent`,
  `tool-subagent-control`, `tool-todo`, `tool-workflow`, and `tool-agent-team`
  are mounted by `dsh-base`; they are model tools surfaced through tool
  cards/sidebar panels, not slash commands. Generic capabilities that have
  both a tool and a command (`goal`) still need the native command-side UI
  described below.

## 3. Un-nativized count summary

Live DSH commands in the real profile: **5**.

| Classification | Count | Commands |
| --- | ---: | --- |
| Already nativized (native entry invokes the DSH command/state) | **2** | `/compact` (Compact Conversation executes sideband `/compact`), `/permission` (picker uses sideband `permissions.set`) |
| Generic commands still lacking a native DSH entry | **2** | `/plan` (only local client plan mode + slash row), `/goal` (slash-only; plugin RPC not wired into workspace/UI) |
| Should remain slash-only | **1** | `/feedback` (special session feedback) |
| Literal palette duplicates (native entry + Agent Commands slash row) | **2** | `/compact`, `/permission` |
| Capability-level conflicting duplicates | **2** | plan (Shift+Tab local mode vs `/plan`), permission (sideband presets vs local Toggle YOLO/Sysadmin + Shift+Tab YOLO) |
| Registry-only command not mounted in the profile | **1** | `/export` (web app only; not in live `commands.list`) |
| External slash-only families | **2 families** | DSH skills, Crush custom commands |

So **2 of 5 live DSH commands (40%) are generic and still lack a native
entry**; **2 of 5 are nativized but duplicated by their slash palette row**;
**1 is intentionally slash-only**; and **1 extra registry command (`/export`)
is not mounted** and needs a transport/product decision if it should exist
outside the web app. Skills and custom commands remain slash-only and should
not be nativized.

Broader generic gaps beyond the live command set (see section 4):

- Goal state/control native UI (workspace sideband client + UI absent): **1**.
- Queue/steer per-item native UI and steer entry (plugin RPC ready; native
  pill is count/list + Esc clear only; `SteerHost` unused): **1**.
- Subagent follow-up prompt UI (`PromptSubagent` workspace API has no UI
  caller): **1**.
- DSH session-log `/export` transport (registry-only): **1** design gap.
- Partial/polish: jobs already have sidebar + output/kill dialog but no
  palette entry; subagents/jobs have no keyboard-first palette entry.

## 4. Additional generic capabilities missing native UI

### 4.1 Goals (highest-priority missing native control)

The plugin marks `goals` ready with `goals.get`, `goals.control`,
`goals/update`, and `goals/activation` (`integrations/dsh-acp-completion/index.js:133-140`;
`docs/DSH_ACP_SIDEBAND.md` §7.9; plugin handlers around `index.js:4997-5167`).
`/goal` is in the live command list and works as a slash line through
`commands.execute`, but Crush's sideband connection requests neither the
`goals` feature nor its channel (`internal/workspace/sideband_stream.go:182-220`),
its notification switch has no `goals/*` cases
(`internal/workspace/sideband_questions.go:212-238`), and there is no
GoalHost or goal UI. Result: goal state is invisible and every create/edit/
pause/resume/clear is typed as `/goal ...`.

Native design target: a goal context strip/sidebar line showing objective,
phase, rounds, and activation; actions create/edit/pause/resume/clear backed
by `goals.control` with `GoalRef` CAS, updated from `goals/update` plus the
durable `goal/change` stream. A palette "Goal…" entry (with create/edit
dialogs or inline editor) replaces the palette `/goal` row while keeping
typed `/goal` as an alias. Note that DSH's own web client has
`dsh-client-ui-goal`, a composer-context strip with the same controls; this
is the precedent for a native surface.

### 4.2 Queue/steer (plugin ready, workspace + UI partial)

The plugin marks `queue` ready with `queue.list`, `queue.submit`,
`queue.update`, `queue.clear`, and `queue/updated` (`index.js:153-159`,
`docs/DSH_ACP_SIDEBAND.md` §7.7; handlers around `index.js:5349-5722`).
Crush does not request/subscribe `queue` (`sideband_stream.go:182-220`).
The existing native queue pill is the ACP/client queue only: it shows the
count and item list and Esc clears all (`queue.go:82-139`, `pills.go`,
`ui.go:6449-6465`). There is no native per-item edit/remove/steer and no
steer affordance; `SteerHost.AgentSteer` is implemented in the workspace
(`queue.go:141-148`, `steer.go:19-55`) but has no UI caller. Result: the
generic queue/steer capability is incomplete natively even before the DSH
RPC is wired.

Native design target: extend the queue panel/pill to select an item and
edit/remove/clear/steer it; add an explicit "Steer" action while a turn is
in flight. Route through DSH `queue.update`/`queue.submit { mode: "steer" }`
when the sideband queue feature is ready, and fall back to the negotiated
ACP `steer` extension or client queue. No DSH slash command is involved;
this is purely a missing native affordance.

Queue snapshots now carry normalized `source` and `internal` metadata:
user-authored prompts (`source.kind` `user`/`retry`) are the only items shown
or controlled in the native queue UI, while internal context/notices (such as
DSH plan-mode narration, which the plugin also coalesces in the live inbox)
remain model-facing only and are never edited/steered/removed/cleared as user
prompts.

### 4.3 Subagents follow-up

The sidebar, transcript dialog, and interrupt control are native
(`internal/ui/model/sidebar_subagents.go`, `dialog/subagent_transcript.go:190-214`),
and `SubagentControlHost` exposes `PromptSubagent` (`sideband_subagents.go:74-78,569-600`),
but no UI calls `PromptSubagent`. A user can read/interrupt a child but
cannot send it a follow-up prompt (queue/steer) from the transcript. This is
a generic subagent-control gap, not a slash-command gap.

### 4.4 Jobs and palette discoverability

Jobs are already native: sidebar `Jobs (N)` section, output dialog,
refresh, and two-step kill (`sidebar_jobs.go`, `dialog/jobs.go:159-200`,
`jobs.go:96-105`). There is no palette action to open/fetch jobs and no
keyboard-first entry. That is polish, not an un-nativized command; the
underlying jobs capability is a tool plus sideband feature, not a slash
command.

### 4.5 User questions / plan review

Question forms and the sideband waterfall answerer are native and ready
(`sideband_questions.go`, `acp_elicitation.go`, `dialog/question_*.go`).
The missing piece is DSH-specific plan review/`ask_user_question`, which is
blocked on the ACP profile mounting `tool-ask-user` and on DSH plan mode
being entered through `/plan`; both are addressed by the plan single-entry
slice and the separate ask-user tool fix, not by adding more slash UI.

### 4.6 Session/fork/rewind status

Sessions, rename, and transcript replay are natively wired and use the
sideband when available: Sessions dialog list/rename/delete; rename calls
`SaveSession` → `sessions.rename` when the sideband is active
(`acp_workspace.go:954-968`, `sideband_sessions.go:658`);
`ListSessions` merges sideband metadata (`acp_workspace.go:910-950`);
session load replays the sideband transcript (`acp_workspace.go:3877-3916`,
`sideband_sessions.go:724-791,1051`). Fork is natively wired via
`SessionForkHost` (`ui.go:7119-7155`) and honestly reports when the agent
does not advertise `session/fork`; DSH sideband fork/cancel/rewind remain
planned, and `SessionCutHost` is ACP-unsupported (`session_cut.go:21-57`),
so Fork here/Rewind here already fail honestly rather than fabricating.
No command nativization is needed here; sideband fork/rewind is a separate
protocol slice.

## 5. Native entry design principle

1. **Generic features get first-class TUI affordances.** Compact, plan
   mode, permission/presets, goal/control, sessions, fork/rewind,
   queue/steer, jobs, subagents, and ask-user are product capabilities, not
   slash syntax. Each should have a keyboard binding, palette entry, chip,
   strip, or panel that exposes state and the main actions without typing
   `/`.
2. **Slash is for special, external, and escape-hatch use.** Keep `/feedback`
   (special), skills and custom commands (externally added), and typed
   aliases for nativized commands. Do not nativize individual skills or
   custom prompt commands.
3. **One canonical palette row per capability.** Hide an Agent Commands
   slash row from the palette when a native action already covers that
   capability, so users see one "Compact Conversation", one "Plan Mode",
   one "Permission", one "Goal" entry instead of both the native entry and
   `/compact`, `/plan`, `/permission`, `/goal`. Do not hide rows for
   slash-only capabilities (`/feedback`, skills, custom commands) or for
   unknown/external agent commands.
4. **Typed `/...` still executes.** Hiding a row is presentation-only.
   `handleSidebandCommand` should continue to match every advertised
   sideband command (including hidden ones) and call `commands.execute`, so
   `/compact`, `/plan off`, `/plan <message>`, `/goal edit ...`, and
   `/permission <preset>` remain valid escape hatches and support argument
   forms the native UI may not cover. Unknown slash text keeps falling
   through to the normal prompt path (skills/agent behavior).
5. **Key hiding off descriptor identity, not flavor or name.** The sideband
   returns `definitionId` and `source` (`index.js:2290-2303`), but
   `sidebandCommandsFromDescriptors` currently drops both and keeps only
   Name/Description/Hint (`sideband_commands.go:283-306`). Preserve
   `DefinitionID`/`Source` on `workspace.AgentCommand` and map nativized
   capabilities from those stable ids (`@deepseek-ai/dsh-command-compact`,
   `@deepseek-ai/dsh-permission-presets`, `@deepseek-ai/dsh-plan-mode`,
   `@deepseek-ai/dsh-command-goal`). Never gate on agent name/flavor, and
   keep ACP `available_commands` rows insert-only as today.
6. **Keep aliases discoverable.** A native item's description can mention
   its slash alias (for example "Compact Conversation (alias /compact)"),
   and Help can list remaining/aliased slash commands so hiding a palette
   row does not make the escape hatch undiscoverable.
7. **Fallback honestly.** If the native capability is unavailable for the
   connected workspace/agent (for example no sideband plan command), keep
   the existing client fallback if it is genuinely equivalent, or show the
   slash row/explanation; never fake an agent feature.

## 6. Concrete proposed sequence

| Slice | Work | Acceptance | Suggested owner |
| --- | --- | --- | --- |
| **S1: Plan single entry** | Detect the sideband `plan` command by `definitionId`/`source` (preserve descriptor identity in workspace). Make Shift+Tab plan rung and a palette "Plan Mode" action call `commands.execute` `/plan` / `/plan off` when DSH plan mode is available; track state from the command result and durable `plan/mode` session event (or a future plan projection); show plan badge/chip and route plan review through user questions/`exit_plan_mode`. Keep the local plan sentinel only as an explicit fallback for agents without a plan command (or retire it for ACP). Hide `/plan` palette row when native active; typed `/plan [off|message]` still executes. | Shift+Tab enters/leaves DSH plan mode; status badge matches DSH state; no local sentinel/handoff fires for DSH; `/plan off` and `/plan <message>` still work; tests cover sideband/non-sideband paths. | Workspace command capability + UI model/dialog owner. |
| **S1b: Permission dedupe** | When sideband permission presets are present, make the Permission picker the canonical entry. Reconcile or hide "Toggle Yolo Mode"/"Toggle Sysadmin Mode" and the Shift+Tab YOLO rung so they either select an explicit DSH preset through `permissions.set` or explain why they are unavailable; stop silently routing DSH permission changes through ACP `session/set_mode`. Hide `/permission` palette row once native; keep typed `/permission <preset>`. | No conflicting permission affordances; picker reflects sideband catalog/current; local mode path remains only when no sideband presets. | UI model/dialog owner. |
| **S2: Goal workspace + native UI** | Request/subscribe `goals` in `sideband_stream.go` and implement GoalHost (`goals.get`, `goals.control` with CAS refs, fold `goals/update`/`goals/activation`/durable `goal/change`). Add a goal strip/sidebar line with create/edit/pause/resume/clear and a palette "Goal…" entry; hide `/goal` palette row once native. | Goal survives reconnect via `goals.get` snapshot; all controls work via `goals.control`; errors (stale revision, already exists) shown inline; typed `/goal` still works; tests with sideband fake and real-shape fixtures. | Workspace sideband client + UI owner. |
| **S3: Queue/steer native controls** | Request/subscribe `queue` and implement QueueHost (`queue.list/submit/update/clear`, fold `queue/updated`). Extend the queue pill/panel with per-item edit/remove/clear and a Steer action; wire the existing `SteerHost.AgentSteer` to a UI entry for agents negotiating steer. Route to DSH queue RPC when available, else ACP steer/client queue. | A queued prompt can be edited, removed, cleared, or steered from the TUI; state reconciles from snapshots/events and reconnect; no fake steer when unavailable (honest capability warning). | Workspace sideband client + UI model/pills owner. |
| **S4: Subagent follow-up + discoverability** | Wire `PromptSubagent` (queue/steer delivery) into the subagent transcript dialog; add palette actions for Background Jobs and Agents/Subagents where useful. Keep sidebar/dialog behavior intact. | Follow-up prompt reaches the child through sideband and reports capability errors honestly; palette/keyboard can reach jobs and subagents without slash. | UI dialog/model owner (workspace API already present). |
| **S5: Palette cleanup and escape hatches** | Preserve `definitionId`/`source` in `workspace.AgentCommand`; map nativized commands and hide their palette rows while keeping typed execution via `handleSidebandCommand`; keep `/feedback`, skills, and custom commands visible; update Help/alias copy and golden tests. | Palette shows one row per generic capability; typed hidden commands still execute; skills/custom/special rows remain; tests cover dedupe and visibility mapping. | UI dialog/model owner + workspace command fields. |
| **S6: Optional export / skills discovery** | Decide whether DSH `/export` (currently web-only) needs a sideband transport; if yes add a native Export Session Log action. Optionally add sideband `skills/list` to populate a Skills palette group; keep skills slash-invoked. | Explicit design decision recorded; if implemented, export works without web routes and skills remain slash-only. | Product decision, then workspace + UI owner. |

## 7. Evidence references

### Crush frontend and workspace

- Palette defaults and agent rows: `internal/ui/dialog/commands.go:446-580`
  (`defaultCommands`; permission line 466, export line 470, fork line 479,
  compact layout line 509, compact conversation line 515, YOLO/Sysadmin
  lines 552-553), `:590-643` (`agentCommandItems`, insert-only
  `ActionInsertCommand` at line 610), `:90-110` (skill prefix).
- Palette action routing: `internal/ui/model/ui.go:2487-2960`
  (`handleDialogMsg`; compact at 2924-2926, insert command at 2918-2923,
  permission preset at 2551-2555, YOLO/Sysadmin at 2533-2550); command
  palette open at `ui.go:6688-6710`; agent command refresh at
  `ui.go:6668-6686`.
- Slash routing/execution: `internal/ui/model/ui.go:3236-3259` (typed
  `/agent`, sideband commands, prompt fallthrough);
  `internal/ui/model/sideband_commands.go:53-120` (match/execute/result).
- Compact conversation: `internal/ui/model/compact_conversation.go:27-49`;
  it executes sideband `/compact` through `ExecuteCommand`
  (`internal/workspace/sideband_commands.go:96-124`).
- Permission picker: `internal/ui/dialog/permission_mode.go:305-372`
  (`setItems`/`sidebandOptions`), `internal/ui/model/permission_presets.go:32-58`
  (`setPermissionPresetAndReport`), `internal/workspace/sideband_permissions.go:93-170`
  (`PermissionPresetHost`, `SetPermissionPreset` → `permissions.set`);
  local mode path `internal/ui/model/ui.go:5591-5630,5764-5808` and
  `internal/workspace/acp_workspace.go:2365-2423` (`PermissionSetMode` →
  ACP `session/set_mode`).
- Plan mode: `internal/ui/model/ui.go:5764-5860` (`toggleInputMode`,
  `setInputMode`, `applyModeSwitch`), `:7028-7118` (`handlePlanHandoff`,
  `resetPlanModeState`, `openPlanHandoff`); `internal/ui/common/common.go:23-80`
  (plan sentinels); `internal/workspace/acp_workspace.go:2274-2275`
  (`AgentSetMain` no-op).
- Sideband feature negotiation and notification switch:
  `internal/workspace/sideband_stream.go:182-220` (requested features and
  channels: commands, user-questions, permissions, jobs, subagents,
  compaction, sessions; no goals/queue); `internal/workspace/sideband_questions.go:212-238`
  (notification switch; no goal/queue cases).
- Commands sideband: `internal/workspace/commands.go:46-110`
  (`SidebandCommandHost`/`CommandHost`/`mergeCommands`);
  `internal/workspace/sideband_commands.go:60-124,159-238,283-306`
  (`SidebandCommands`, `ExecuteCommand`, refresh, changed, descriptor
  mapping that drops `definitionId`/`source`); `internal/workspace/acp_workspace.go:3109-3129`
  (`Commands` merge).
- Goals/queue absence: no goal or queue sideband files/protocol calls in
  `internal/workspace` or `internal/sideband`; `internal/workspace/queue.go:82-148`
  and `internal/workspace/steer.go:19-55` implement only the ACP/client
  queue and negotiated steer; `internal/ui/model/ui.go:6449-6465` (Esc
  clears queue), `internal/ui/model/pills.go` (queue pill UI). Sideband
  goals/queue exist only in the plugin: `integrations/dsh-acp-completion/index.js:133-159,4997-5722`
  and `docs/DSH_ACP_SIDEBAND.md` §7.7, §7.9.
- Jobs: `internal/workspace/jobs.go:96-105,342-430` (JobHost,
  `JobOutput`, `KillJob`), `internal/ui/model/sidebar_jobs.go:53-79`,
  `internal/ui/dialog/jobs.go:159-200`.
- Subagents: `internal/workspace/sideband_subagents.go:65-78,569-617`
  (`PromptSubagent`/`InterruptSubagent`); `internal/ui/dialog/subagent_transcript.go:171-214`
  (loads transcript, interrupt only; no `PromptSubagent` caller);
  `internal/ui/model/sidebar_subagents.go`.
- Compaction/session sideband: `internal/ui/model/compaction.go`,
  `internal/workspace/compaction.go:51-56`, `internal/workspace/sideband_sessions.go:307,423,658,724-791,1051`,
  `internal/workspace/acp_workspace.go:910-968,3877-3916`.
- User questions/elicitation: `internal/workspace/sideband_questions.go:181-238`,
  `internal/workspace/acp_elicitation.go:82-290`, `internal/ui/dialog/question_*.go`.
- Skills/custom commands: `internal/workspace/agent_identity.go:33-63`
  (`AgentSkillPrefix`), `internal/agents/agents.go:122-126` (DSH/Claude
  `skill:` prefix), `internal/commands/commands.go:17-160` (custom markdown
  commands), `internal/ui/dialog/commands.go:419-436` (User Commands tab).

### Plugin and DSH sources

- Plugin feature manifest and commands handlers:
  `integrations/dsh-acp-completion/index.js:41,79-83,133-159,1952,2271-2360`
  (`commands.list`/`execute`/`changed`, descriptor passthrough and
  `source` derivation); `:4997-5722` (goals and queue handlers).
- Plugin docs: `docs/DSH_ACP_SIDEBAND.md:783-877` (§7.1 commands),
  `:1885` (§7.7 queue/steer), `:2221` (§7.9 goals), `:33-36` status table
  (goals/queue ready; fork/cancel/rewind planned); `docs/DSH_ACP_SIDEBAND_E2E.md`
  P2 update (goals/queue read-only e2e verified; mutations not e2e-run).
- DSH command registry: `dsh-commands/src/builtin.ts:5-11` (builtins:
  goal, plan, feedback, compact, permission, export; zh aliases),
  `dsh-commands/src/index.ts:125` (`parseCommand`), `:285,315,361`
  (`register`/`list`/`execute`).
- DSH command implementations:
  `dsh-command-compact/src/index.ts:85-106`;
  `dsh-command-feedback/src/index.ts:73-125`;
  `dsh-command-goal/src/index.ts:126-196`;
  `dsh-plan-mode/src/index.ts:233-270` (plan command registration);
  `dsh-permission-presets/src/index.ts:255-275` (permission command
  registration);
  `dsh-session-log-export/src/index.ts:81-90` (export registration).
- DSH profile composition: `dsh-base/cordis.patch.yml:312-337,361`
  (skill, tool-skill, commands, command-feedback, goal, command-goal,
  plan-mode, command-compact); permission preset row at `:264-273`;
  no `tool-ask-user` row in `dsh-base`; `dsh-web-app/cordis.patch.yml:68`
  mounts `dsh-session-log-export`, `:433-438` mounts `ui-schedule`/`ui-goal`,
  `:488-489` mounts `ui-plan`.
- DSH native UI precedents: `dsh-client-ui-plan/README.md` (plan chip,
  enter via `/plan`, leave via chip), `dsh-client-ui-goal/README.md`
  (composer-context goal strip with edit/clear/pause/resume),
  `dsh-client-ui-permission-presets/README.md` (composer and `/permission`
  pickers), `dsh-client-ui-commands/README.md` (command menu Add section:
  File/Goal/Plan/Feedback; Commands section: Compact/Permission/Model/
  Export), `dsh-client-ui-jobs/README.md`, `dsh-client-ui-subagent/README.md`,
  `dsh-client-ui-user-questions/README.md`.
- DSH skills: `dsh-client-ui-skill/README.md` (skills are a `/` input
  source from `skills/list`; pick/type `/name`; host pre-step recognizes
  leading `/name`; names shared with host commands resolve to commands),
  `dsh-skill/README.md` (`modelInvocable` vs `userInvocable`),
  `dsh-tool-skill` (pre-step loading), `dsh-tool-ask-user/README.md`
  (`ask_user_question` tool over user-questions).
