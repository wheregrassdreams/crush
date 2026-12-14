package chat

import (
	"testing"

	"github.com/charmbracelet/crush/internal/message"
	"github.com/stretchr/testify/require"
)

func TestSelectionSourceText(t *testing.T) {
	t.Parallel()

	sty := blockTestStyles()

	t.Run("assistant message", func(t *testing.T) {
		t.Parallel()
		item := blockTestAssistant(sty, "response body", "private reasoning")
		require.Equal(t, "response body", SelectionSourceText(item))
	})

	t.Run("user message", func(t *testing.T) {
		t.Parallel()
		item := blockTestUser(sty, "prompt text")
		require.Equal(t, "prompt text", SelectionSourceText(item))
	})

	t.Run("notice", func(t *testing.T) {
		t.Parallel()
		item := NewNoticeItem(sty, "local note")
		require.Equal(t, "local note", SelectionSourceText(item))
	})

	t.Run("tool card has no source", func(t *testing.T) {
		t.Parallel()
		item := NewToolMessageItem(sty, "msg-1", message.ToolCall{
			ID:       "tool-1",
			Name:     "view",
			Input:    `{"file_path":"main.go"}`,
			Finished: true,
		}, &message.ToolResult{
			ToolCallID: "tool-1",
			Name:       "view",
			Content:    "package main",
		}, false, "/tmp")
		require.Empty(t, SelectionSourceText(item), "tool cards keep their rendered rows")
	})

	t.Run("shell item has no source", func(t *testing.T) {
		t.Parallel()
		item := NewShellItem(sty, "echo hi", "hi\n", 0)
		require.Empty(t, SelectionSourceText(item), "shell output keeps its rendered rows")
	})
}
