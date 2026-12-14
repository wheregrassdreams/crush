package model

import (
	"testing"

	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/ui/chat"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

// A tool result that arrives through the normal session-message path opens a
// failed card by policy, while a successful result leaves it collapsed.
func TestToolResultAutoExpandsFailedCard(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	sty := u.com.Styles

	calls := []message.ToolCall{
		{ID: "fail", Name: "bash", Input: `{"command":"false"}`, Finished: true},
		{ID: "ok", Name: "bash", Input: `{"command":"true"}`, Finished: true},
		{ID: "read", Name: "view", Input: `{"file_path":"/tmp/missing.go"}`, Finished: true},
	}
	for _, tc := range calls {
		u.chat.AppendMessages(chat.NewToolMessageItem(sty, "m1", tc, nil, false, "/tmp"))
	}

	for _, result := range []message.ToolResult{
		{ToolCallID: "fail", Name: "bash", Content: "line one\nline two", IsError: true},
		{ToolCallID: "ok", Name: "bash", Content: "all good"},
		{ToolCallID: "read", Name: "view", Content: "no such file", IsError: true},
	} {
		u.appendSessionMessage(message.Message{
			ID:        "t-" + result.ToolCallID,
			Role:      message.Tool,
			SessionID: "s1",
			Parts:     []message.ContentPart{result},
		})
	}

	failed := u.chat.MessageItem("fail")
	require.NotNil(t, failed)
	state, ok := failed.(chat.BlockExpandState)
	require.True(t, ok)
	require.True(t, state.Expanded(), "a failed call opens when its result arrives")
	out := ansi.Strip(failed.Render(80))
	require.Contains(t, out, "line one")
	require.Contains(t, out, "line two")

	success := u.chat.MessageItem("ok")
	require.NotNil(t, success)
	successState, ok := success.(chat.BlockExpandState)
	require.True(t, ok)
	require.False(t, successState.Expanded(), "a successful call stays collapsed")

	read := u.chat.MessageItem("read")
	require.NotNil(t, read)
	readState, ok := read.(chat.BlockExpandState)
	require.True(t, ok)
	require.False(t, readState.Expanded(), "a failed read stays collapsed")
}
