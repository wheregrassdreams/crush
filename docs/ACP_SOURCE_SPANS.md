# Exact partial-copy source spans

Status: landed on `acp-frontend` at `5e907fd4b` (vertical slice). Last updated
2026-12-15.

## Problem

Copying a mouse selection used to rejoin the rendered rows with a width
heuristic: a row that reached roughly 60% of the viewport was treated as a
renderer word wrap and joined with a space, anything shorter as a real
newline. That guess is wrong whenever the renderer wraps to a content width
that is not the viewport: capped message widths, indented lists, nested
blockquotes, and code blocks all wrap short of the terminal width.

`internal/ui/list/highlight_source.go` added a second pass that aligned every
rendered row against the source text by stripping markdown decoration and
searching forward. It fixed the common wrapped-paragraph case, but it was
still a heuristic:

- alignment was global, so repeated words and blocks could match the wrong
  source position;
- it only recorded a line number, not a source range, so it could not tell
  which part of a line a row covered;
- rows spanning more than one source line, and renderer-rewritten blocks
  (tables, images, links), could not be represented at all;
- every copy re-searched the whole document.

## Model

`internal/ui/sourcemap` is a dependency-free model of rendered rows to source
byte ranges. Byte offsets were chosen over rune offsets because Go string
slicing and goldmark's `text.Segment` are byte based; the bytes are preserved
verbatim and no renderer transformation is applied to a span.

```go
type Span struct{ Start, End int } // half-open source bytes

type Kind uint8 // Unmapped, Margin, Content

type Run struct {
    Text      string // visible text, ANSI-free
    Source    Span   // source bytes that produced Text (synthetic runs: zero)
    Synthetic bool   // bullet, bar, renderer-inserted space
}

type Line struct {
    Kind Kind
    Flow int   // logical source line; same Flow == renderer wrap
    Runs []Run // ordered pieces of the row's visible text
}

type Map struct {
    Source string // exact source the rows were rendered from
    Lines  []Line // one per rendered row
}
```

`Line.First`/`Last` return the first and last source-backed run, and
`Line.OffsetAt(col)` maps a byte column in the visible row to a source byte
offset. `Map.WithOffset(n)` shifts a section map into item coordinates by
prefixing margin rows.

`sourcemap.JoinRows` is the only consumer-facing join. Rows and lines are
parallel slices of the selected rows. It reports `false` as soon as a row
with visible text is unmapped, which is the signal for the caller to fall
back.

### Boundary rules

- Rows with the same `Flow` are pieces of one logical line: the renderer
  wrapped them. They are joined with a space when the source gap contains
  whitespace, and with nothing when the renderer split a long token.
- Rows with different `Flow`s are separate lines. The join emits one newline
  plus one for every blank source line strictly between the two rows' spans.
  Markdown syntax lines (code fences, table rules, list markers) are not
  blank and do not leak into copied text.
- Blank content rows (an empty line inside a code block) are skipped; the
  source gap between the surrounding kept rows carries the newline.
- Renderer margins are skipped. A non-blank row classified `Margin` is a
  contradiction and forces a fallback.

## Renderer integration

Dependencies: `charm.land/glamour/v2 v2.0.1` and `github.com/yuin/goldmark
v1.7.17`. Goldmark was already a transitive dependency of glamour; it is now
a direct dependency because the mapper parses the same AST glamour parses.
No new module is added.

Glamour does not expose row-to-source spans. Its `ANSIRenderer` keeps the
block stack and the output buffers unexported (`RenderContext.blockStack`),
and its node renderer flushes buffers internally; an external renderer cannot
observe where a source segment lands. Two shortcuts were rejected:

- reimplementing glamour's renderer on top of exported `NewElement` /
  `BlockStack` pieces: the block stack itself is not reachable, and the copy
  would drift from upstream;
- aligning rows to the whole document by text search: that is the old
  heuristic with extra steps.

The chosen mechanism is a controlled **block-by-block render** in
`common.BuildMarkdownSourceMap`:

1. Parse the source with goldmark using glamour's extensions (`GFM`,
   `DefinitionList`, `WithAutoHeadingID`).
2. Record every top-level block's raw source slice, including fences, list
   markers, heading hashes, and table rules.
3. Render the document normally (the item's existing render) and render each
   block on its own with the same `*glamour.TermRenderer` at the same width.
   Standalone content rows are identical to the document's rows for that
   block; only margins differ.
4. Locate each block's standalone rows in the document rows in source order.
   Searching all blocks (including unsupported ones) keeps the cursor moving
   past tables and other rewritten blocks. A block whose rows do not appear
   is left unmapped.
5. For supported blocks, derive logical `flow`s from the AST: inline text
   segments keep their source ranges, soft/hard breaks become flow
   boundaries or spaces depending on the renderer, code lines become flows,
   and list/blockquote containers contribute their item flows.
6. Align each standalone row to its flow, stripping renderer decoration
   (bullets, ordered markers, heading hashes, quote bars, task checkboxes)
   and recording source-backed runs. A row that cannot be aligned leaves its
   whole block unmapped rather than guessing.

The map is built lazily when a copy begins, not on the streaming hot path.
`Chat.HighlightContent` calls it once per item; items cache the result keyed
by the rendered text, source text, width, and (for the assistant) content row
offset. A render change invalidates the key naturally.

### Selection plumbing

`chat.SelectionSourceMapper` (implemented by assistant, user, and notice
items) exposes `SelectionSourceMap() *sourcemap.Map`. `list.
HighlightContentWithMap` renders the selected rows into a screen buffer as
before, attaches the map line for each selected row, and calls
`sourcemap.JoinRows`.

`Chat.HighlightContent` keeps the existing precedence:

1. a selection covering the whole item copies `BlockText` (the source);
2. a partial selection uses `HighlightContentWithMap` when the map covers
   every selected content row;
3. otherwise it uses the old rendered-row heuristic (`list.HighlightContent`).

Tool cards, shell output, attachments, and whole-item copy are unchanged.

## Coverage

Exact (row-to-source spans) for the content body of assistant, user, and
notice items:

| Block | Notes |
| --- | --- |
| Paragraph | Assistant output collapses source soft/hard breaks to spaces, as glamour does; user output (`WithPreservedNewLines`) keeps every source line as its own flow. Renderer wraps join with a space or nothing based on the source gap. |
| Heading (all levels) | Renderer-added `#` marks/leading space are synthetic; the heading text maps to its source segment. |
| Unordered list | Bullet glyph is synthetic; items are separate flows; nested items keep their indentation. |
| Ordered list | Enumeration marker is stripped as decoration; item text maps to its segment. |
| Blockquote | Quote bars are synthetic; soft breaks follow the paragraph rules. |
| Fenced/indented code block | One flow per source line; code-block indent and syntax color are synthetic. Wrapped code lines stay one flow and rejoin without a layout newline; blank code lines survive through the source gap. |
| Notice | Plain text: one flow per source line, no markdown parsing or decoration stripping. |

Fallback (rendered-row heuristic) when a selected row has no mapping:

- tables, including their borders and rewritten cells;
- images and image sections;
- links and autolinks whose rendered text includes the URL;
- raw HTML and HTML blocks;
- definition lists, footnotes, task checkboxes (the block is left unmapped);
- plan cards and bordered/streamed plan boxes;
- thinking/reasoning boxes, error/refusal/truncation banners, spinners;
- image attachments and user-message attachment blocks;
- tool and shell cards.

A selection that begins in a mapped paragraph and ends in a table falls back
for the whole item. That is intentional: mixing exact and heuristic
boundaries in one copied block makes the result harder to reason about than
a predictable fallback.

## Limits

- Mapping is block-scoped. If a block's standalone render is not found in the
  document rows (for example because a streaming render glued a partial tail
  differently), the block falls back.
- Text a style transforms (upper/title case) or a renderer rewrites cannot be
  matched; the block falls back.
- Runs are byte-accurate for untouched source text. HTML entities are
  unescaped before matching, so a run that spans an entity may have a source
  span wider than its visible bytes; column mapping is approximate there.
- Renderer decoration that looks like markdown (a list item whose text
  starts with `1. `) can be stripped twice, which falls back rather than
  corrupting text.
- Multiple spaces collapse to one when a wrap boundary falls inside them;
  the visible rendered text is the copy source, so this matches what the
  terminal showed.
- The map covers only the content section an item renders through the
  markdown renderer. Thinking, images, banners, attachments, and plan cards
  are deliberately unmapped.

## Tests

- `internal/ui/sourcemap/sourcemap_test.go`: join rules (wrap, hard token
  break, hard newline, paragraph break, code fence, blank code line, margin,
  unmapped fallback, synthetic prefix), column mapping, offsetting.
- `internal/ui/common/sourcemap_test.go`: real glamour renders for wrapped
  paragraphs, user newlines, code blocks (including blank lines and hard
  wraps), unordered/ordered/nested lists, headings, blockquotes, paragraph
  breaks, tables, images, links, and an ANSI/corruption audit.
- `internal/ui/chat/selection_test.go`: assistant (with thinking offset),
  user, notice maps; tool and shell items expose none.
- `internal/ui/model/chat_copy_source_test.go`: end-to-end mouse selections
  for wrapped paragraphs, partial columns across wrapped rows, user hard
  newlines, list and code blocks, table fallback, and no ANSI/sentinel
  corruption.

## Remaining work

This branch is a coherent vertical slice; the interface and the renderer
integration are in place for every item that renders markdown. Follow-ups:

1. **Tables and images** (M): map cells and image regions instead of
   unmapping the whole block. Tables need a cell-level row map; images need a
   decision on copying alt text versus a placeholder.
2. **Plan cards and thinking boxes** (S each): the content is markdown, but
   the box border/padding and inner width shift rows and columns. Reuse
   `BuildMarkdownSourceMap` at the inner width and offset by the box frame.
3. **Streaming map reuse** (M): build the map alongside the stable-prefix
   render instead of lazily at copy time, so very large transcripts do not
   pay N+1 renders on the first copy. Cache the per-block row ranges in
   `streamingMarkdown`.
4. **Attachments** (S): user-message attachment labels could map to the
   original file names.
5. **Source slicing** (S): `Line.OffsetAt` already exposes column-to-source
   mapping; a future copy mode could slice the raw source (including markdown
   syntax) for users who want the literal author text instead of the rendered
   text.
