# ACP frontend optimization roadmap

Status: living document. Last updated 2026-12-14.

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

- ACP has no goal concept. ACP v1 plans are already mapped to To-Dos.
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

### P2 — product depth

| ID | Item | Effort | Depends on | Acceptance |
| --- | --- | --- | --- | --- |
| P2-1 | Goal UX | M | decision | Decide local goal panel vs DSH goal tool card. No invented ACP method. |
| P2-2 | Subagent panel/dock | L | P1-5 | Multiple child rows, state glyphs, click to open, works only when the agent advertises subagents. |
| P2-3 | Expand-on-failure policy | S | — | Failed tool calls default expanded by policy; reads stay collapsed; tests per status. |
| P2-4 | Todo priority pills | S | — | Render existing `session.Todo.Priority` with semantic colors. |
| P2-5 | Dynamic terminal title / attention | S | — | Title names agent and cwd; flashes or marks attention while approval is pending. |
| P2-6 | `!` command risk warning | M | — | Conservative analyzer highlights destructive commands before execution; no hard block. |
| P2-7 | Searchable context help | M | — | Grouped, filterable help dialog; status bar still shows short help. |
| P2-8 | `@` tree view | S | — | Tab swaps fuzzy list and project tree while preserving query and selection. |

## Schedule

Dates are targets, not commitments. Each row is one integration batch.

| Window | Batch | Slices | Exit |
| --- | --- | --- | --- |
| Dec 15 | Stabilize | P0-1, P0-2, P0-3 | Reverse hover fixed; cache survives crash and transient write failure; full suite green. |
| Dec 16 | Scroll and chrome | P1-1, P1-2 | Scrollbars are interactive; pills/header/status/details respond; no click-through. |
| Dec 17 | Remaining dialogs | P1-3, P1-4 | Attachment and settings flows are pointer-complete. |
| Dec 18 | Daily-loop polish | P1-6, P1-7, P1-8 | Model/effort persist; block menu and composer feel finished. |
| Dec 19 | Multi-process/truncation | P0-4, P0-5 | Two TUIs and long transcripts behave predictably. |
| Dec 20 | Agents and goals | P2-1, P1-5, P2-2 | Decision recorded; child sessions openable; goal UX scoped. |
| Dec 21 | Polish | P2-3, P2-4, P2-5 | Failure expansion, priorities, terminal title. |
| Dec 22 | Frontier | P2-6, P2-7, P2-8 | Bang warnings, searchable help, unified `@`. |

If capacity is short, drop in this order: P2-8, P2-7, P2-2, P2-1.

## Open decisions

1. **Goal UX.** Local client goal panel, or a dedicated renderer for DSH's
   goal tool calls? The former is backend-independent; the latter depends on
   tool names/schema that DSH may change.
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
