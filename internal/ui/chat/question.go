package chat

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/question"
	tools "github.com/charmbracelet/crush/internal/toolmeta"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/x/ansi"
)

// QuestionToolMessageItem renders question tool calls in the chat.
type QuestionToolMessageItem struct {
	*baseToolMessageItem
}

var _ ToolMessageItem = (*QuestionToolMessageItem)(nil)

// NewQuestionToolMessageItem creates a new [QuestionToolMessageItem].
func NewQuestionToolMessageItem(
	sty *styles.Styles,
	toolCall message.ToolCall,
	result *message.ToolResult,
	canceled bool,
) ToolMessageItem {
	return newBaseToolMessageItem(sty, toolCall, result, &QuestionToolRenderContext{}, canceled)
}

// QuestionToolRenderContext renders question tool messages.
type QuestionToolRenderContext struct{}

// RenderTool implements the [ToolRenderer] interface.
func (q *QuestionToolRenderContext) RenderTool(sty *styles.Styles, width int, opts *ToolRenderOpts) string {
	cappedWidth := cappedMessageWidth(width)
	if opts.IsStreamingInput() {
		return pendingTool(sty, "Question", opts.Anim, opts.Compact)
	}

	var params tools.QuestionParams
	if err := json.Unmarshal([]byte(opts.ToolCall.Input), &params); err != nil {
		return toolErrorContent(sty, &message.ToolResult{Content: "Invalid parameters"}, cappedWidth)
	}

	headerText := questionSummary(params)
	header := toolHeader(sty, opts.Status, "Question", cappedWidth, opts, headerText)
	if opts.Compact {
		return header
	}

	if earlyState, ok := toolEarlyStateContent(sty, opts, cappedWidth); ok {
		return joinToolParts(header, earlyState)
	}

	if opts.HasEmptyResult() {
		return header
	}

	body := formatQuestionAnswersForTool(sty, params, opts.Result, cappedWidth-toolBodyLeftPaddingTotal)
	if body == "" {
		return header
	}

	return joinToolParts(header, sty.Tool.Body.Render(body))
}

// questionSummary builds a short header summary from the question params.
func questionSummary(params tools.QuestionParams) string {
	n := len(params.Questions)
	if n == 0 {
		return ""
	}
	if n == 1 {
		return ansi.Truncate(params.Questions[0].Question, 60, "…")
	}
	first := ansi.Truncate(params.Questions[0].Question, 40, "…")
	return fmt.Sprintf("%s (+%d more)", first, n-1)
}

// formatQuestionAnswers renders each question with its answer and notes
// from the tool's structured metadata.
func formatQuestionAnswers(sty *styles.Styles, result *message.ToolResult, width int) string {
	if result == nil {
		return ""
	}
	var meta tools.QuestionResponseMetadata
	if err := json.Unmarshal([]byte(result.Metadata), &meta); err != nil {
		// Results saved before the tool emitted metadata.
		var lines []string
		for line := range strings.SplitSeq(strings.TrimSpace(result.Content), "\n") {
			lines = append(lines, sty.Tool.TodoStatusNote.Render(ansi.Truncate(line, width, "…")))
		}
		return strings.Join(lines, "\n")
	}
	return renderQuestionAnswers(sty, meta, width)
}

// renderQuestionAnswers renders structured questions and answers as one
// native answer line per question with any attached notes.
func renderQuestionAnswers(sty *styles.Styles, meta tools.QuestionResponseMetadata, width int) string {
	var lines []string
	for i, a := range meta.Answers {
		var q question.Question
		if i < len(meta.Questions) {
			q = meta.Questions[i]
		}

		line := fmt.Sprintf("%s %s %s",
			sty.Tool.IconSuccess.Render(),
			sty.Tool.TodoStatusNote.Render(q.Text),
			styleAnswer(sty, q, a),
		)
		lines = append(lines, ansi.Truncate(line, width, "…"))

		for _, note := range answerNotes(q, a) {
			lines = append(lines, ansi.Truncate(sty.Tool.TodoStatusNote.Render("  ╰ "+note), width, "…"))
		}
	}
	return strings.Join(lines, "\n")
}

// dshQuestionAnswer is one answer item in DSH ask_user_question's JSON tool
// result. Selected holds option labels; Custom is the free-text answer.
type dshQuestionAnswer struct {
	ID       string   `json:"id"`
	Selected []string `json:"selected"`
	Custom   string   `json:"custom,omitempty"`
}

// dshQuestionResult is the JSON object DSH's ask_user_question tool stores as
// its result content. A timed call can return Pending instead of Answers.
type dshQuestionResult struct {
	Answers []dshQuestionAnswer `json:"answers"`
	Pending bool                `json:"pending,omitempty"`
}

// formatQuestionAnswersForTool prefers structured result metadata. DSH's
// ask_user_question tool has no metadata part, so its JSON result is decoded
// against the questions from the tool input to render the same native card
// instead of raw JSON.
func formatQuestionAnswersForTool(sty *styles.Styles, params tools.QuestionParams, result *message.ToolResult, width int) string {
	if result == nil {
		return ""
	}
	if strings.TrimSpace(result.Metadata) != "" {
		return formatQuestionAnswers(sty, result, width)
	}
	parsed, ok := parseDSHQuestionResult(result.Content)
	if !ok {
		return formatQuestionAnswers(sty, result, width)
	}
	if parsed.Pending && len(parsed.Answers) == 0 {
		return sty.Tool.TodoStatusNote.Render(ansi.Truncate("Waiting for the user's answer…", width, "…"))
	}
	meta, ok := dshQuestionResponseMetadata(params, parsed.Answers)
	if !ok {
		return formatQuestionAnswers(sty, result, width)
	}
	return renderQuestionAnswers(sty, meta, width)
}

// parseDSHQuestionResult decodes DSH's ask_user_question JSON result. Other
// plain-text results (errors, cancelled calls) are rejected so they keep the
// existing text fallback.
func parseDSHQuestionResult(content string) (dshQuestionResult, bool) {
	trimmed := strings.TrimSpace(content)
	if trimmed == "" || !strings.HasPrefix(trimmed, "{") {
		return dshQuestionResult{}, false
	}
	var parsed dshQuestionResult
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return dshQuestionResult{}, false
	}
	if parsed.Answers == nil && !parsed.Pending {
		return dshQuestionResult{}, false
	}
	return parsed, true
}

// dshQuestionResponseMetadata maps DSH's label-based answers onto the native
// question/answer metadata shape using the question input for text and
// choices.
func dshQuestionResponseMetadata(params tools.QuestionParams, answers []dshQuestionAnswer) (tools.QuestionResponseMetadata, bool) {
	if len(answers) == 0 {
		return tools.QuestionResponseMetadata{}, false
	}
	meta := tools.QuestionResponseMetadata{
		Questions: make([]question.Question, 0, len(answers)),
		Answers:   make([]question.Answer, 0, len(answers)),
	}
	used := make(map[int]bool, len(answers))
	for i, answer := range answers {
		idx := dshAnswerQuestionIndex(params.Questions, answer.ID, i, used)
		var item tools.QuestionItem
		if idx >= 0 {
			item = params.Questions[idx]
			used[idx] = true
		}
		q := questionFromItem(item)
		q.ID = answer.ID
		meta.Questions = append(meta.Questions, q)
		meta.Answers = append(meta.Answers, question.Answer{
			QuestionID:  answer.ID,
			SelectedIDs: append([]string(nil), answer.Selected...),
			FillInText:  answer.Custom,
		})
	}
	return meta, true
}

// dshAnswerQuestionIndex matches an answer id to its question, falling back to
// positional order for older tool inputs without ids.
func dshAnswerQuestionIndex(items []tools.QuestionItem, id string, fallback int, used map[int]bool) int {
	if id != "" {
		for i, item := range items {
			if item.ID == id && !used[i] {
				return i
			}
		}
	}
	if fallback >= 0 && fallback < len(items) && !used[fallback] {
		return fallback
	}
	for i := range items {
		if !used[i] {
			return i
		}
	}
	return -1
}

// questionFromItem converts a tool input question into the UI question model.
// DSH options carry labels and optional descriptions but no separate ids, so
// the label doubles as the choice id echoed by the tool result.
func questionFromItem(item tools.QuestionItem) question.Question {
	label := item.Label
	if label == "" {
		label = item.Header
	}
	q := question.Question{
		ID:          item.ID,
		Label:       label,
		Text:        item.Question,
		Description: item.Description,
	}
	if q.Text == "" {
		q.Text = item.Header
	}
	for _, choice := range item.GetChoices() {
		id := choice.ID
		if id == "" {
			id = choice.Label
		}
		q.Choices = append(q.Choices, question.Choice{
			ID:          id,
			Label:       choice.Label,
			Description: choice.Description,
		})
	}
	return q
}

// styleAnswer renders an answer on a single line.
func styleAnswer(sty *styles.Styles, q question.Question, a question.Answer) string {
	switch {
	case a.Yes != nil && *a.Yes:
		return sty.Tool.TodoCompletedIcon.Render("Yes")
	case a.Yes != nil:
		return sty.Tool.StateCancelled.Render("No")
	case len(a.SelectedIDs) == 0 && a.FillInText == "":
		return sty.Tool.StateCancelled.Render("Skipped")
	}

	parts := make([]string, 0, len(a.SelectedIDs)+1)
	for _, id := range a.SelectedIDs {
		parts = append(parts, sty.Tool.ParamMain.Render(choiceLabel(q, id)))
	}
	if a.FillInText != "" {
		parts = append(parts, sty.Tool.ParamMain.Render(strings.Join(strings.Fields(a.FillInText), " ")))
	}
	return strings.Join(parts, sty.Tool.TodoStatusNote.Render(", "))
}

// answerNotes lists the question's own note first, then choice notes in
// choice order.
func answerNotes(q question.Question, a question.Answer) []string {
	var notes []string
	if note, ok := a.Notes[question.QuestionNoteKey]; ok {
		notes = append(notes, note)
	}
	keys := make([]string, 0, len(a.Notes))
	for key := range a.Notes {
		if key != question.QuestionNoteKey {
			keys = append(keys, key)
		}
	}
	slices.SortFunc(keys, func(x, y string) int { return choiceIndex(q, x) - choiceIndex(q, y) })
	for _, key := range keys {
		notes = append(notes, choiceLabel(q, key)+": "+a.Notes[key])
	}
	return notes
}

func choiceLabel(q question.Question, id string) string {
	if i := choiceIndex(q, id); i < len(q.Choices) && q.Choices[i].Label != "" {
		return q.Choices[i].Label
	}
	return id
}

// choiceIndex returns the position of id in q.Choices, or len(q.Choices) if
// it is not a choice.
func choiceIndex(q question.Question, id string) int {
	if i := slices.IndexFunc(q.Choices, func(c question.Choice) bool { return c.ID == id }); i >= 0 {
		return i
	}
	return len(q.Choices)
}
