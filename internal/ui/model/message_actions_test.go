package model

import (
	"image"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/ui/chat"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/stretchr/testify/require"
)

// blockTestUser builds a real user message item with text.
func blockTestUser(sty *styles.Styles, id, text string) chat.MessageItem {
	return chat.NewUserMessageItem(sty, &message.Message{
		ID:    id,
		Role:  message.User,
		Parts: []message.ContentPart{message.TextContent{Text: text}},
	}, nil)
}

// blockTestAssistant builds a real assistant message item, optionally with
// thinking so it is expandable.
func blockTestAssistant(sty *styles.Styles, thinking string) chat.MessageItem {
	parts := []message.ContentPart{message.TextContent{Text: "reply"}}
	if thinking != "" {
		parts = append(parts, message.ReasoningContent{Thinking: thinking})
	}
	return chat.NewAssistantMessageItem(sty, &message.Message{
		ID:    "assistant-1",
		Role:  message.Assistant,
		Parts: parts,
	})
}

// blockTestTool builds a short tool card with copyable result content.
func blockTestTool(sty *styles.Styles) chat.MessageItem {
	return blockTestToolWithContent(sty, "package main")
}

// blockTestToolWithContent builds a tool card whose result is content.
func blockTestToolWithContent(sty *styles.Styles, content string) chat.MessageItem {
	return chat.NewToolMessageItem(sty, "msg-1", message.ToolCall{
		ID:       "tool-1",
		Name:     "view",
		Input:    `{"file_path":"main.go"}`,
		Finished: true,
	}, &message.ToolResult{
		ToolCallID: "tool-1",
		Name:       "view",
		Content:    content,
	}, false, "/tmp")
}

// blockTestLongTool builds a tool card whose collapsed render hides lines,
// so it is expandable.
func blockTestLongTool(sty *styles.Styles) chat.MessageItem {
	item := blockTestToolWithContent(sty, strings.Repeat("line\n", 20))
	// CanExpand becomes truthful once the card has rendered.
	_ = item.Render(80)
	return item
}

func menuLabels(actions []dialog.MessageAction) []string {
	labels := make([]string, len(actions))
	for i, action := range actions {
		labels[i] = action.Label
	}
	return labels
}

func TestBlockMenuActionsPerItemType(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	sty := u.com.Styles

	t.Run("user message copies and offers fork/rewind but does not expand", func(t *testing.T) {
		t.Parallel()
		actions, ok := blockMenuActions(blockTestUser(sty, "user-1", "hello"))
		require.True(t, ok)
		require.Equal(t, []string{"Copy", "Copy to prompt", "Fork here", "Rewind here", "Close"}, menuLabels(actions))
		require.Equal(t, "hello", actions[0].Text)
		require.Equal(t, "hello", actions[1].Text)
		require.Equal(t, dialog.MessageActionForkHere, actions[2].Kind)
		require.Equal(t, "hello", actions[2].Text)
		require.Equal(t, dialog.MessageActionRewindHere, actions[3].Kind)
		require.Equal(t, "hello", actions[3].Text)
		require.Equal(t, dialog.MessageActionClose, actions[4].Kind)
	})

	t.Run("long plain message adds maximize without expand", func(t *testing.T) {
		t.Parallel()
		item := blockTestUser(sty, "user-long", strings.Repeat("long line\n", 12))
		actions, ok := blockMenuActions(item)
		require.True(t, ok)
		require.Equal(t, []string{"Copy", "Copy to prompt", "Maximize", "Fork here", "Rewind here", "Close"}, menuLabels(actions))
		require.Equal(t, dialog.MessageActionMaximize, actions[2].Kind)
		require.Equal(t, dialog.MessageActionForkHere, actions[3].Kind)
		require.Equal(t, dialog.MessageActionRewindHere, actions[4].Kind)
	})

	t.Run("assistant with long thinking adds expand", func(t *testing.T) {
		t.Parallel()
		item := blockTestAssistant(sty, strings.Repeat("reasoning line\n\n", 15))
		_ = item.Render(80)
		actions, ok := blockMenuActions(item)
		require.True(t, ok)
		require.Equal(t, []string{"Copy", "Copy to prompt", "Expand", "Close"}, menuLabels(actions))
		require.Equal(t, dialog.MessageActionToggleExpand, actions[2].Kind)
	})

	t.Run("assistant with short thinking has no expand row", func(t *testing.T) {
		t.Parallel()
		item := blockTestAssistant(sty, "one-line thought")
		_ = item.Render(80)
		actions, ok := blockMenuActions(item)
		require.True(t, ok)
		require.Equal(t, []string{"Copy", "Copy to prompt", "Close"}, menuLabels(actions))
	})

	t.Run("assistant without thinking has no expand row", func(t *testing.T) {
		t.Parallel()
		actions, ok := blockMenuActions(blockTestAssistant(sty, ""))
		require.True(t, ok)
		require.Equal(t, []string{"Copy", "Copy to prompt", "Close"}, menuLabels(actions))
	})

	t.Run("short tool card copies without expand", func(t *testing.T) {
		t.Parallel()
		item := blockTestTool(sty)
		_ = item.Render(80)
		actions, ok := blockMenuActions(item)
		require.True(t, ok)
		require.Equal(t, []string{"Copy", "Copy to prompt", "Close"}, menuLabels(actions))
		require.Contains(t, actions[0].Text, "package main")
	})

	t.Run("truncated tool card copies and expands", func(t *testing.T) {
		t.Parallel()
		actions, ok := blockMenuActions(blockTestLongTool(sty))
		require.True(t, ok)
		require.Equal(t, []string{"Copy", "Copy to prompt", "Expand", "Maximize", "Close"}, menuLabels(actions))
		require.Contains(t, actions[0].Text, "line")
		require.Equal(t, dialog.MessageActionMaximize, actions[3].Kind)
		require.Equal(t, actions[0].Text, actions[3].Text,
			"maximize must use the same open-time text snapshot as copy")
	})

	t.Run("expanded tool card labels collapse", func(t *testing.T) {
		t.Parallel()
		item := blockTestLongTool(sty)
		item.(chat.Expandable).ToggleExpanded()
		actions, ok := blockMenuActions(item)
		require.True(t, ok)
		require.Equal(t, "Collapse", actions[2].Label)
	})

	t.Run("short shell item copies without expand", func(t *testing.T) {
		t.Parallel()
		item := chat.NewShellItem(sty, "echo hi", "hi", 0)
		_ = item.Render(80)
		actions, ok := blockMenuActions(item)
		require.True(t, ok)
		require.Equal(t, []string{"Copy", "Copy to prompt", "Close"}, menuLabels(actions))
	})

	t.Run("truncated shell item copies and expands", func(t *testing.T) {
		t.Parallel()
		item := chat.NewShellItem(sty, "seq 1 20", strings.Repeat("line\n", 20), 0)
		_ = item.Render(80)
		actions, ok := blockMenuActions(item)
		require.True(t, ok)
		require.Equal(t, []string{"Copy", "Copy to prompt", "Expand", "Maximize", "Close"}, menuLabels(actions))
		require.Contains(t, actions[0].Text, "line")
	})

	t.Run("notice copies without expand", func(t *testing.T) {
		t.Parallel()
		actions, ok := blockMenuActions(chat.NewNoticeItem(sty, "local note"))
		require.True(t, ok)
		require.Equal(t, []string{"Copy", "Copy to prompt", "Close"}, menuLabels(actions))
	})

	t.Run("info footer has no menu", func(t *testing.T) {
		t.Parallel()
		item := chat.NewAssistantInfoItem(sty, &message.Message{ID: "m-1"}, &config.Config{}, time.Now())
		_, ok := blockMenuActions(item)
		require.False(t, ok)
	})

	t.Run("image-only message offers preview and close", func(t *testing.T) {
		t.Parallel()
		item := chat.NewUserMessageItem(sty, &message.Message{
			ID:   "user-image",
			Role: message.User,
			Parts: []message.ContentPart{message.BinaryContent{
				Path:     "cat.png",
				MIMEType: "image/png",
				Data:     []byte("not-an-image"),
			}},
		}, nil)
		actions, ok := blockMenuActions(item)
		require.True(t, ok)
		require.Equal(t, []string{"Preview image", "Close"}, menuLabels(actions))
		require.Equal(t, dialog.MessageActionPreviewImage, actions[0].Kind)
		require.NotContains(t, menuLabels(actions), "Fork here")
		require.NotContains(t, menuLabels(actions), "Rewind here")
	})

	t.Run("pending user echo has no fork or rewind", func(t *testing.T) {
		t.Parallel()
		item := chat.NewPendingUserItem(sty, "not saved yet", nil)
		actions, ok := blockMenuActions(item)
		require.True(t, ok)
		require.Equal(t, []string{"Copy", "Copy to prompt", "Close"}, menuLabels(actions))
		require.NotContains(t, menuLabels(actions), "Fork here")
		require.NotContains(t, menuLabels(actions), "Rewind here")
	})

	t.Run("pending spinner has no menu", func(t *testing.T) {
		t.Parallel()
		_, ok := blockMenuActions(chat.NewPendingAssistantItem(sty, "session-1"))
		require.False(t, ok)
	})
}

// TestBlockMenuCutActionsOnlyForUserPrompts pins that Fork here and Rewind
// here are present for saved user prompt messages and absent from every other
// transcript block type.
func TestBlockMenuCutActionsOnlyForUserPrompts(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	sty := u.com.Styles

	userActions, ok := blockMenuActions(blockTestUser(sty, "user-1", "prompt"))
	require.True(t, ok)
	require.Contains(t, menuLabels(userActions), "Fork here")
	require.Contains(t, menuLabels(userActions), "Rewind here")

	nonUser := map[string]chat.MessageItem{
		"assistant":     blockTestAssistant(sty, "thinking"),
		"tool":          blockTestTool(sty),
		"shell":         chat.NewShellItem(sty, "echo hi", "hi", 0),
		"notice":        chat.NewNoticeItem(sty, "local note"),
		"image-only":    blockTestUserWithParts(sty, "user-image", message.BinaryContent{Path: "cat.png", MIMEType: "image/png", Data: []byte("x")}),
		"pending echo":  chat.NewPendingUserItem(sty, "pending", nil),
		"shell storage": blockTestUserWithParts(sty, "user-shell", message.ShellCommand{Command: "echo hi", Output: "hi"}),
	}
	for name, item := range nonUser {
		actions, ok := blockMenuActions(item)
		if !ok {
			continue
		}
		labels := menuLabels(actions)
		require.NotContains(t, labels, "Fork here", "%s must not offer Fork here", name)
		require.NotContains(t, labels, "Rewind here", "%s must not offer Rewind here", name)
	}
}

// blockTestUserWithParts builds a user message item with the given parts.
func blockTestUserWithParts(sty *styles.Styles, id string, parts ...message.ContentPart) chat.MessageItem {
	return chat.NewUserMessageItem(sty, &message.Message{
		ID:    id,
		Role:  message.User,
		Parts: parts,
	}, nil)
}

func TestMessageActionsKeyTrigger(t *testing.T) {
	t.Parallel()

	u := newFrameTestUI(t)
	u.chat.SetMessages(
		blockTestUser(u.com.Styles, "user-1", "hello"),
		blockTestUser(u.com.Styles, "user-2", "world"),
	)
	u.chat.ScrollToTop()
	u.updateLayoutAndSize()
	u.focus = uiFocusMain
	u.chat.Focus()
	u.chat.SetSelected(0)

	u.Update(tea.KeyPressMsg{Code: 'a', Mod: tea.ModCtrl | tea.ModShift})
	require.True(t, u.dialog.ContainsDialog(dialog.MessageActionsID),
		"ctrl+shift+a must open the focused block menu")

	u.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	require.False(t, u.dialog.ContainsDialog(dialog.MessageActionsID),
		"escape must close the block menu")

	// With no focused message the trigger is a no-op.
	u.chat.SetSelected(-1)
	u.Update(tea.KeyPressMsg{Code: 'a', Mod: tea.ModCtrl | tea.ModShift})
	require.False(t, u.dialog.ContainsDialog(dialog.MessageActionsID))
}

func TestMessageActionsRightClickOpensAtPointer(t *testing.T) {
	t.Parallel()

	u := newFrameTestUI(t)
	u.chat.SetMessages(blockTestUser(u.com.Styles, "user-1", "hello"))
	u.chat.ScrollToTop()
	u.updateLayoutAndSize()
	require.Equal(t, -1, u.chat.Selected())

	point := image.Pt(u.layout.main.Min.X+2, u.layout.main.Min.Y)
	u.Update(tea.MouseClickMsg(tea.Mouse{
		X:      point.X,
		Y:      point.Y,
		Button: tea.MouseRight,
	}))
	require.True(t, u.dialog.ContainsDialog(dialog.MessageActionsID))
	require.Equal(t, -1, u.chat.Selected(), "right click must not select the block")

	// A left click outside the menu dismisses it.
	u.Update(tea.MouseClickMsg(tea.Mouse{
		X:      0,
		Y:      0,
		Button: tea.MouseLeft,
	}))
	require.False(t, u.dialog.ContainsDialog(dialog.MessageActionsID))
}

// TestMessageActionsCutSnapshotCapturesAnchorAndPrompt pins that opening
// the menu snapshots the user message ID and prompt text: editing the live
// message after the menu opens must not change what Fork here or Rewind here
// act on.
func TestMessageActionsCutSnapshotCapturesAnchorAndPrompt(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		downs    int
		wantKind dialog.MessageActionKind
	}{
		{"fork", 2, dialog.MessageActionForkHere},
		{"rewind", 3, dialog.MessageActionRewindHere},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			u := newFrameTestUI(t)
			msg := &message.Message{
				ID:    "user-1",
				Role:  message.User,
				Parts: []message.ContentPart{message.TextContent{Text: "original prompt"}},
			}
			item := chat.NewUserMessageItem(u.com.Styles, msg, nil)
			require.True(t, u.openMessageActionsAt(item, image.Pt(5, 5)))
			d := u.dialog.Dialog(dialog.MessageActionsID)
			require.NotNil(t, d)

			// Mutate the live message after the menu opened; the menu's
			// action must still carry the open-time snapshot.
			msg.Parts[0] = message.TextContent{Text: "changed after menu opened"}

			for range tc.downs {
				require.Nil(t, d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyDown}))
			}
			action := d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
			got, ok := action.(dialog.ActionMessageAction)
			require.True(t, ok, "enter must activate the menu row, got %T", action)
			require.Equal(t, "user-1", got.ItemID, "the user message ID anchors the cut")
			require.Equal(t, tc.wantKind, got.Kind)
			require.Equal(t, "original prompt", got.Text, "the menu captures the prompt snapshot")
		})
	}
}

func TestMessageActionsCopyToPrompt(t *testing.T) {
	t.Parallel()

	u := newFrameTestUI(t)
	u.textarea.SetValue("draft")
	u.focus = uiFocusMain
	u.dialog.OpenDialog(dialog.NewMessageActions(u.com, image.Pt(5, 5), "item-1", []dialog.MessageAction{
		{Kind: dialog.MessageActionCopyToPrompt, Label: "Copy to prompt", Text: "block text"},
	}))

	u.handleMessageAction(dialog.ActionMessageAction{
		ItemID: "item-1",
		Kind:   dialog.MessageActionCopyToPrompt,
		Text:   "block text",
	})
	require.False(t, u.dialog.ContainsDialog(dialog.MessageActionsID),
		"the menu closes before the action runs")
	require.Equal(t, "draft\nblock text", u.textarea.Value())
	require.Equal(t, uiFocusEditor, u.focus)
	require.True(t, u.textarea.Focused(), "copy to prompt must focus the composer")
	require.False(t, u.chat.Focused())
}

func TestMessageActionsCopyLeavesComposerAlone(t *testing.T) {
	t.Parallel()

	u := newFrameTestUI(t)
	u.textarea.SetValue("draft")
	u.focus = uiFocusMain

	cmd := u.handleMessageAction(dialog.ActionMessageAction{
		ItemID: "item-1",
		Kind:   dialog.MessageActionCopy,
		Text:   "block text",
	})
	require.NotNil(t, cmd, "copy must return the clipboard command")
	require.Equal(t, "draft", u.textarea.Value())
	require.Equal(t, uiFocusMain, u.focus, "copy must not move focus")
}

func TestMessageActionsToggleExpand(t *testing.T) {
	t.Parallel()

	u := newFrameTestUI(t)
	item := blockTestLongTool(u.com.Styles)
	u.chat.SetMessages(item)
	u.chat.ScrollToTop()
	u.updateLayoutAndSize()

	require.Nil(t, u.handleMessageAction(dialog.ActionMessageAction{
		ItemID: item.ID(),
		Kind:   dialog.MessageActionToggleExpand,
	}))
	_, expanded := chat.BlockExpandable(item)
	require.True(t, expanded, "the action must toggle the block by ID")
}

func TestMessageActionsMaximizeOpensSnapshotOverlay(t *testing.T) {
	t.Parallel()

	u := newFrameTestUI(t)
	streamed := strings.TrimSpace(strings.Repeat("streamed line\n", 20))
	msg := &message.Message{
		ID:    "assistant-1",
		Role:  message.Assistant,
		Parts: []message.ContentPart{message.TextContent{Text: streamed}},
	}
	item := chat.NewAssistantMessageItem(u.com.Styles, msg)
	u.chat.SetMessages(item)
	u.chat.ScrollToTop()
	u.updateLayoutAndSize()

	actions, ok := blockMenuActions(item)
	require.True(t, ok)
	var maximize dialog.MessageAction
	for _, action := range actions {
		if action.Kind == dialog.MessageActionMaximize {
			maximize = action
		}
	}
	require.Equal(t, "Maximize", maximize.Label)
	require.Equal(t, streamed, maximize.Text)
	require.True(t, u.openMessageActionsAt(item, image.Pt(5, 5)))

	// A streaming update after the menu opened must not change what the
	// action captured: Copy, Copy to prompt and Maximize all use the
	// snapshot from when the user opened the menu.
	msg.Parts[0] = message.TextContent{Text: "changed after menu opened"}
	for _, action := range actions {
		require.NotContains(t, action.Text, "changed after menu opened")
	}
	require.Equal(t, streamed, actions[0].Text, "copy keeps its open-time snapshot")

	u.handleMessageAction(dialog.ActionMessageAction{
		ItemID: item.ID(),
		Kind:   maximize.Kind,
		Text:   maximize.Text,
	})
	require.False(t, u.dialog.ContainsDialog(dialog.MessageActionsID),
		"the menu closes before the overlay opens")
	require.True(t, u.dialog.ContainsDialog(dialog.MaximizedBlockID))
	overlay, ok := u.dialog.Dialog(dialog.MaximizedBlockID).(*dialog.MaximizedBlock)
	require.True(t, ok, "maximize must open the scrollable block overlay")
	require.Equal(t, streamed, overlay.Text(),
		"the overlay shows the text captured when the menu opened")

	u.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	require.False(t, u.dialog.ContainsDialog(dialog.MaximizedBlockID),
		"escape must close the maximize overlay")
}
