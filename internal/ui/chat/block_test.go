package chat

import (
	"testing"
	"time"

	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/stretchr/testify/require"
)

// blockTestStyles returns a style set for block action tests.
func blockTestStyles() *styles.Styles {
	sty := styles.CharmtonePantera()
	return &sty
}

// blockTestUser builds a user message item carrying text.
func blockTestUser(sty *styles.Styles, text string) *UserMessageItem {
	return NewUserMessageItem(sty, &message.Message{
		ID:    "user-1",
		Role:  message.User,
		Parts: []message.ContentPart{message.TextContent{Text: text}},
	}, nil).(*UserMessageItem)
}

// blockTestAssistant builds an assistant message item with optional thinking.
func blockTestAssistant(sty *styles.Styles, text, thinking string) *AssistantMessageItem {
	parts := []message.ContentPart{message.TextContent{Text: text}}
	if thinking != "" {
		parts = append(parts, message.ReasoningContent{Thinking: thinking})
	}
	return NewAssistantMessageItem(sty, &message.Message{
		ID:    "assistant-1",
		Role:  message.Assistant,
		Parts: parts,
	}).(*AssistantMessageItem)
}

func TestBlockText(t *testing.T) {
	t.Parallel()

	sty := blockTestStyles()

	t.Run("user message", func(t *testing.T) {
		t.Parallel()
		text, ok := BlockText(blockTestUser(sty, "hello from the user"))
		require.True(t, ok)
		require.Equal(t, "hello from the user", text)
	})

	t.Run("assistant content", func(t *testing.T) {
		t.Parallel()
		text, ok := BlockText(blockTestAssistant(sty, "assistant reply", "private reasoning"))
		require.True(t, ok)
		require.Equal(t, "assistant reply", text, "the visible response wins over thinking")
	})

	t.Run("assistant thinking only", func(t *testing.T) {
		t.Parallel()
		text, ok := BlockText(blockTestAssistant(sty, "", "only reasoning"))
		require.True(t, ok)
		require.Equal(t, "only reasoning", text)
	})

	t.Run("tool card", func(t *testing.T) {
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
		text, ok := BlockText(item)
		require.True(t, ok)
		require.Contains(t, text, "View Tool Call")
		require.Contains(t, text, "package main")
	})

	t.Run("shell item", func(t *testing.T) {
		t.Parallel()
		text, ok := BlockText(NewShellItem(sty, "echo hi", "hi\n", 0))
		require.True(t, ok)
		require.Equal(t, "$ echo hi\nhi", text)
	})

	t.Run("notice item", func(t *testing.T) {
		t.Parallel()
		text, ok := BlockText(NewNoticeItem(sty, "local note"))
		require.True(t, ok)
		require.Equal(t, "local note", text)
	})

	t.Run("assistant info has no text", func(t *testing.T) {
		t.Parallel()
		item := NewAssistantInfoItem(sty, &message.Message{ID: "m-1"}, &config.Config{}, time.Now())
		_, ok := BlockText(item)
		require.False(t, ok)
	})

	t.Run("image-only user message has no text", func(t *testing.T) {
		t.Parallel()
		item := NewUserMessageItem(sty, &message.Message{
			ID:   "user-image",
			Role: message.User,
			Parts: []message.ContentPart{message.BinaryContent{
				Path:     "cat.png",
				MIMEType: "image/png",
				Data:     []byte("not-an-image"),
			}},
		}, nil)
		_, ok := BlockText(item)
		require.False(t, ok)
	})

	t.Run("pending assistant has no text", func(t *testing.T) {
		t.Parallel()
		item := NewPendingAssistantItem(sty, "session-1")
		_, ok := BlockText(item)
		require.False(t, ok)
	})
}

func TestBlockExpandable(t *testing.T) {
	t.Parallel()

	sty := blockTestStyles()

	t.Run("plain user message is not expandable", func(t *testing.T) {
		t.Parallel()
		expandable, expanded := BlockExpandable(blockTestUser(sty, "hello"))
		require.False(t, expandable)
		require.False(t, expanded)
	})

	t.Run("tool card reports its toggle state", func(t *testing.T) {
		t.Parallel()
		item := NewToolMessageItem(sty, "msg-1", message.ToolCall{
			ID:       "tool-1",
			Name:     "view",
			Input:    `{"file_path":"main.go"}`,
			Finished: true,
		}, &message.ToolResult{ToolCallID: "tool-1", Name: "view", Content: "package main"}, false, "/tmp")
		expandable, expanded := BlockExpandable(item)
		require.True(t, expandable)
		require.False(t, expanded)

		require.True(t, item.(Expandable).ToggleExpanded())
		expandable, expanded = BlockExpandable(item)
		require.True(t, expandable)
		require.True(t, expanded)
	})

	t.Run("shell item reports its toggle state", func(t *testing.T) {
		t.Parallel()
		item := NewShellItem(sty, "seq 1 100", "1\n2\n3", 0)
		expandable, expanded := BlockExpandable(item)
		require.True(t, expandable)
		require.False(t, expanded)

		require.True(t, item.(Expandable).ToggleExpanded())
		_, expanded = BlockExpandable(item)
		require.True(t, expanded)
	})

	t.Run("assistant expands only with thinking", func(t *testing.T) {
		t.Parallel()
		without := blockTestAssistant(sty, "reply", "")
		expandable, _ := BlockExpandable(without)
		require.False(t, expandable, "an assistant turn without thinking has nothing to expand")

		with := blockTestAssistant(sty, "reply", "reasoning")
		expandable, expanded := BlockExpandable(with)
		require.True(t, expandable)
		require.False(t, expanded)
		require.True(t, with.ToggleExpanded())
		_, expanded = BlockExpandable(with)
		require.True(t, expanded)
	})
}
