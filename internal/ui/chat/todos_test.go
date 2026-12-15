package chat

import (
	"testing"

	"github.com/charmbracelet/crush/internal/message"
	tools "github.com/charmbracelet/crush/internal/toolmeta"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

func TestTodoWriteDSHResultRendersNativeCard(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	input := `{"todos":[{"content":"读取需求并确认目标","status":"in_progress"},{"content":"实现功能","status":"pending"},{"content":"验证","status":"completed"}]}`
	result := &message.ToolResult{
		ToolCallID: "call-1",
		Content:    "Updated todo list: 1 pending, 1 in progress, 1 completed.",
	}
	opts := &ToolRenderOpts{
		ToolCall: message.ToolCall{
			ID:       "call-1",
			Name:     tools.TodoWriteToolName,
			Input:    input,
			Finished: true,
		},
		Result: result,
		Status: ToolStatusSuccess,
	}
	out := ansi.Strip((&TodosToolRenderContext{}).RenderTool(&sty, 120, opts))
	require.Contains(t, out, "To-Do")
	require.Contains(t, out, "1/3")
	require.Contains(t, out, "读取需求并确认目标")
	require.NotContains(t, out, `"todos"`)
	require.NotContains(t, out, "Updated todo list")

	// The tool factory routes DSH's todo_write name to the native renderer.
	item := NewToolMessageItem(&sty, "m1", opts.ToolCall, result, false, "/work")
	out = ansi.Strip(item.Render(120))
	require.Contains(t, out, "To-Do")
	require.Contains(t, out, "1/3")
	require.NotContains(t, out, `"todos"`)
}
