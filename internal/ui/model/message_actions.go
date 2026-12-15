package model

import (
	"image"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/ui/chat"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/dialog"
)

// blockMenuActions builds the contextual action menu for one transcript
// block. It reports false when the block has nothing actionable, so a menu
// is never opened with only Close in it.
//
// The block's text is read once here and copied into every text action.
// That snapshot is what the menu showed when it opened: Copy, Copy to
// prompt and Maximize all act on it, so a streaming turn cannot change the
// selection after the fact.
func blockMenuActions(item chat.MessageItem) ([]dialog.MessageAction, bool) {
	text, hasText := chat.BlockText(item)
	var actions []dialog.MessageAction
	if hasText {
		actions = append(actions,
			dialog.MessageAction{
				Kind:  dialog.MessageActionCopy,
				Label: "Copy",
				Text:  text,
			},
			dialog.MessageAction{
				Kind:  dialog.MessageActionCopyToPrompt,
				Label: "Copy to prompt",
				Text:  text,
			},
		)
	}
	if expandable, expanded := chat.BlockExpandable(item); expandable {
		label := "Expand"
		if expanded {
			label = "Collapse"
		}
		actions = append(actions, dialog.MessageAction{
			Kind:  dialog.MessageActionToggleExpand,
			Label: label,
		})
	}
	if hasText && chat.BlockMaximizable(text) {
		actions = append(actions, dialog.MessageAction{
			Kind:  dialog.MessageActionMaximize,
			Label: "Maximize",
			Text:  text,
		})
	}
	if previewable, ok := item.(chat.ImageHoverable); ok && len(previewable.PreviewImages()) > 0 {
		actions = append(actions, dialog.MessageAction{
			Kind:  dialog.MessageActionPreviewImage,
			Label: "Preview image",
		})
	}
	// Fork here and Rewind here apply only to saved user prompt messages
	// with text. Shell commands share the user role in storage but render
	// as ShellItem, and attachment-only prompts have no prompt text to
	// restore into the composer, so both are excluded. The pending echo is
	// not a history message yet and has no real message ID to anchor on.
	if prompt, ok := userPromptSnapshot(item); ok {
		actions = append(actions,
			dialog.MessageAction{
				Kind:  dialog.MessageActionForkHere,
				Label: "Fork here",
				Text:  prompt,
			},
			dialog.MessageAction{
				Kind:  dialog.MessageActionRewindHere,
				Label: "Rewind here",
				Text:  prompt,
			},
		)
	}
	if len(actions) == 0 {
		return nil, false
	}
	actions = append(actions, dialog.MessageAction{
		Kind:  dialog.MessageActionClose,
		Label: "Close",
	})
	return actions, true
}

// userPromptSnapshot returns the prompt text of a saved user message item.
// It rejects assistant/tool/shell items, the pending echo, hidden generated
// prompts, and attachment-only messages so Fork here and Rewind here only
// appear where the anchored turn has a real user message ID and prompt text.
func userPromptSnapshot(item chat.MessageItem) (string, bool) {
	userItem, ok := item.(*chat.UserMessageItem)
	if !ok {
		return "", false
	}
	msg := userItem.Message()
	if msg == nil || msg.Role != message.User {
		return "", false
	}
	if msg.ID == "" || msg.ID == chat.PendingUserID {
		return "", false
	}
	if msg.HasShellCommand() {
		return "", false
	}
	prompt := msg.Content()
	if prompt.Hidden || strings.TrimSpace(prompt.Text) == "" {
		return "", false
	}
	return prompt.Text, true
}

// openMessageActionsAt opens the block menu for item at anchor. It reports
// whether a menu was opened.
func (m *UI) openMessageActionsAt(item chat.MessageItem, anchor image.Point) bool {
	if item == nil {
		return false
	}
	actions, ok := blockMenuActions(item)
	if !ok {
		return false
	}
	m.clearChatHover()
	m.dialog.CloseDialog(dialog.MessageActionsID)
	m.dialog.OpenDialog(dialog.NewMessageActions(m.com, anchor, item.ID(), actions))
	m.invalidateFrames()
	return true
}

// openMessageActionsAtPointer opens the block menu for the item under a
// screen cell. It reports whether a menu was opened.
func (m *UI) openMessageActionsAtPointer(x, y int) bool {
	if m.state != uiChat || !image.Pt(x, y).In(m.layout.main) {
		return false
	}
	item := m.chat.MessageItemAtPosition(x-m.layout.main.Min.X, y-m.layout.main.Min.Y)
	return m.openMessageActionsAt(item, image.Pt(x, y))
}

// openMessageActionsForFocused opens the block menu for the keyboard-focused
// message, anchored to that message's top-left corner. It reports whether a
// menu was opened.
func (m *UI) openMessageActionsForFocused() bool {
	idx := m.chat.Selected()
	if idx < 0 {
		return false
	}
	item := m.chat.MessageItemAt(idx)
	if item == nil {
		return false
	}
	top, _, ok := m.chat.ItemViewportBounds(idx)
	if !ok {
		return false
	}
	anchor := image.Pt(
		m.layout.main.Min.X+2,
		m.layout.main.Min.Y+max(0, top),
	)
	return m.openMessageActionsAt(item, anchor)
}

// handleMessageAction dismisses the block menu and runs the chosen action.
// Dismissal happens first so copy-to-prompt lands in a focused editor with
// nothing left on top of it.
func (m *UI) handleMessageAction(action dialog.ActionMessageAction) tea.Cmd {
	m.dialog.CloseDialog(dialog.MessageActionsID)
	return m.applyMessageAction(action)
}

// applyMessageAction runs a block menu choice. The text and item ID were
// captured when the menu opened, so a streaming item cannot change what the
// user selected after the fact: Copy, Copy to prompt, Maximize, Fork here
// and Rewind here operate on that snapshot, while Expand/Collapse re-reads
// the block state by ID.
func (m *UI) applyMessageAction(action dialog.ActionMessageAction) tea.Cmd {
	switch action.Kind {
	case dialog.MessageActionCopy:
		if strings.TrimSpace(action.Text) == "" {
			return nil
		}
		return common.CopyToClipboard(action.Text, "Message copied to clipboard")
	case dialog.MessageActionCopyToPrompt:
		return m.copyBlockToPrompt(action.Text)
	case dialog.MessageActionMaximize:
		if strings.TrimSpace(action.Text) == "" {
			return nil
		}
		m.clearChatHover()
		m.dialog.CloseDialog(dialog.MaximizedBlockID)
		m.dialog.OpenDialog(dialog.NewMaximizedBlock(m.com, "Block", action.Text))
		m.invalidateFrames()
	case dialog.MessageActionToggleExpand:
		m.chat.ToggleExpandedMessage(action.ItemID)
		m.invalidateFrames()
	case dialog.MessageActionPreviewImage:
		item := m.chat.MessageItem(action.ItemID)
		if item == nil {
			return nil
		}
		return m.openImagePreview(chat.ImagePreviewMsg{ItemID: item.ID(), Index: 0})
	case dialog.MessageActionForkHere:
		return m.forkSessionFromMessage(action.ItemID, action.Text)
	case dialog.MessageActionRewindHere:
		return m.requestRewindSessionTo(action.ItemID, action.Text)
	}
	return nil
}

// copyBlockToPrompt inserts a block's text at the composer cursor and
// focuses the editor, separating it from any existing draft with a newline.
func (m *UI) copyBlockToPrompt(text string) tea.Cmd {
	text = strings.TrimRight(text, "\n")
	if strings.TrimSpace(text) == "" {
		return nil
	}
	prevHeight := m.textarea.Height()
	if current := m.textarea.Value(); current != "" && !strings.HasSuffix(current, "\n") {
		m.textarea.InsertString("\n")
	}
	m.textarea.InsertString(text)
	m.textarea.MoveToEnd()
	m.syncBangModeFromTextarea()
	m.focus = uiFocusEditor
	m.chat.Blur()
	m.invalidateFrames()
	return tea.Batch(m.textarea.Focus(), m.handleTextareaHeightChange(prevHeight))
}
