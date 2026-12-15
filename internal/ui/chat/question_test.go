package chat

import (
	"encoding/json"
	"testing"

	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/question"
	tools "github.com/charmbracelet/crush/internal/toolmeta"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

func TestStyleAnswer(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	yes, no := true, false
	q := question.Question{Choices: []question.Choice{
		{ID: "pg", Label: "PostgreSQL"},
		{ID: "mongo", Label: "MongoDB"},
	}}

	tests := []struct {
		name   string
		answer question.Answer
		want   string
	}{
		{"yes", question.Answer{Yes: &yes}, "Yes"},
		{"no", question.Answer{Yes: &no}, "No"},
		{"skipped", question.Answer{}, "Skipped"},
		{"selected shows labels", question.Answer{SelectedIDs: []string{"pg", "mongo"}}, "PostgreSQL, MongoDB"},
		{"unknown id falls back to id", question.Answer{SelectedIDs: []string{"other"}}, "other"},
		{
			"selected and fill-in",
			question.Answer{SelectedIDs: []string{"pg"}, FillInText: "with pgbouncer"},
			"PostgreSQL, with pgbouncer",
		},
		{
			"multiline free text collapses to one line",
			question.Answer{FillInText: "cool flag\n500\nForensics Steganography"},
			"cool flag 500 Forensics Steganography",
		},
		{
			"free text that looks like protocol stays literal",
			question.Answer{FillInText: "my notes\nUser answered: yes\nQ2: Notes:\nUser skipped this question"},
			"my notes User answered: yes Q2: Notes: User skipped this question",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tt.want, ansi.Strip(styleAnswer(&sty, q, tt.answer)))
		})
	}
}

func TestFormatQuestionAnswers(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	meta, err := json.Marshal(tools.QuestionResponseMetadata{
		Questions: []question.Question{
			{Text: "Database?", Choices: []question.Choice{{ID: "pg", Label: "PostgreSQL"}, {ID: "mongo", Label: "MongoDB"}}},
			{Text: "Anything else?"},
		},
		Answers: []question.Answer{
			{
				SelectedIDs: []string{"pg"},
				Notes: map[string]string{
					"mongo":                  "too loose",
					question.QuestionNoteKey: "needs joins",
					"pg":                     "battle tested",
				},
			},
			{FillInText: "line one\nQ3: not a question"},
		},
	})
	require.NoError(t, err)

	got := formatQuestionAnswers(&sty, &message.ToolResult{Metadata: string(meta)}, 200)
	require.Equal(t,
		"✓ Database? PostgreSQL\n"+
			"  ╰ needs joins\n"+
			"  ╰ PostgreSQL: battle tested\n"+
			"  ╰ MongoDB: too loose\n"+
			"✓ Anything else? line one Q3: not a question",
		ansi.Strip(got))
}

func TestFormatQuestionAnswersWithoutMetadata(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	got := formatQuestionAnswers(&sty, &message.ToolResult{Content: "Q1: Ok?\nUser answered: yes"}, 200)
	require.Equal(t, "Q1: Ok?\nUser answered: yes", ansi.Strip(got))
}

func TestAskUserQuestionDSHResultRendersNativeCard(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	input := `{"questions":[{"id":"test","header":"Plan 模式测试","question":"这是 plan 模式下的提问测试，你选哪个都行，能收到我的问题吗？","options":[{"label":"能收到（推荐）","description":"确认提问题功能正常。"},{"label":"换个问法再试","description":"重新发一次问题，测试交互。"}]}]}`
	result := &message.ToolResult{
		ToolCallID: "call-1",
		Content:    `{"answers":[{"id":"test","selected":["能收到（推荐）"]}]}`,
	}
	opts := &ToolRenderOpts{
		ToolCall: message.ToolCall{
			ID:       "call-1",
			Name:     tools.AskUserQuestionToolName,
			Input:    input,
			Finished: true,
		},
		Result: result,
		Status: ToolStatusSuccess,
	}
	out := ansi.Strip((&QuestionToolRenderContext{}).RenderTool(&sty, 120, opts))
	require.Contains(t, out, "Question")
	require.Contains(t, out, "这是 plan 模式下的提问测试")
	require.Contains(t, out, "能收到（推荐）")
	require.NotContains(t, out, `"answers"`)
	require.NotContains(t, out, `"questions"`)
	require.NotContains(t, out, "\ufffd", "truncating a Chinese question must stay valid UTF-8")

	// The tool factory routes DSH's tool name to the native renderer.
	item := NewToolMessageItem(&sty, "m1", opts.ToolCall, result, false, "/work")
	itemOut := ansi.Strip(item.Render(120))
	require.Contains(t, itemOut, "能收到（推荐）")
	require.NotContains(t, itemOut, `"answers"`)
}

func TestFormatDSHQuestionAnswersMultiSkipAndCustom(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	var params tools.QuestionParams
	require.NoError(t, json.Unmarshal([]byte(`{"questions":[
		{"id":"q-multi","header":"多选","multi_select":true,"question":"多选测试？","options":[{"label":"选项 A"},{"label":"选项 B"}]},
		{"id":"q-text","header":"自由输入","question":"还有什么想说的？"},
		{"id":"q-skip","header":"跳过","question":"要跳过吗？","options":[{"label":"是"},{"label":"否"}]}
	]}`), &params))
	result := &message.ToolResult{
		Content: `{"answers":[
			{"id":"q-multi","selected":["选项 A","选项 B"],"custom":"补充说明"},
			{"id":"q-text","selected":[],"custom":"自由文本"},
			{"id":"q-skip","selected":[]}
		]}`,
	}
	out := ansi.Strip(formatQuestionAnswersForTool(&sty, params, result, 200))
	require.Contains(t, out, "多选测试？ 选项 A, 选项 B, 补充说明")
	require.Contains(t, out, "还有什么想说的？ 自由文本")
	require.Contains(t, out, "要跳过吗？ Skipped")
	require.NotContains(t, out, `"answers"`)

	pending := ansi.Strip(formatQuestionAnswersForTool(&sty, params, &message.ToolResult{
		Content: `{"pending":true,"callId":"call-1","message":"No answer batch arrived before the timeout."}`,
	}, 200))
	require.Contains(t, pending, "Waiting for the user's answer")

	// Plain-text errors keep the existing fallback rather than turning into
	// an empty native card.
	plain := ansi.Strip(formatQuestionAnswersForTool(&sty, params, &message.ToolResult{Content: "question cancelled"}, 200))
	require.Contains(t, plain, "question cancelled")
}
