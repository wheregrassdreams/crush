package model

import (
	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/workspace"
)

// helpBinding turns a key binding into a help row using its rendered key hint
// and description.
func helpBinding(b key.Binding) dialog.HelpEntry {
	h := b.Help()
	return dialog.HelpEntry{Keys: h.Key, Label: h.Desc}
}

// helpGroups builds the grouped shortcuts and commands shown by the
// searchable help dialog. It is derived from the active key map and current
// session context, so disabled or empty sources are omitted rather than
// invented.
func (m *UI) helpGroups() []dialog.HelpGroup {
	k := &m.keyMap
	groups := []dialog.HelpGroup{
		{
			Title: "Global",
			Entries: []dialog.HelpEntry{
				{Keys: k.Commands.Help().Key, Label: "Open command palette", Detail: "Type / in an empty composer for the same list."},
				helpBinding(k.Models),
				helpBinding(k.Sessions),
				helpBinding(k.Chat.NewSession),
				helpBinding(k.Chat.ToggleSidebar),
				helpBinding(k.Chat.TogglePills),
				{Keys: k.Chat.Details.Help().Key, Label: "Toggle compact details"},
				helpBinding(k.ShiftTab),
				helpBinding(k.ToggleYolo),
				{Keys: k.Help.Help().Key, Label: "Open searchable help"},
				helpBinding(k.Suspend),
				helpBinding(k.Quit),
			},
		},
		{
			Title: "Composer",
			Entries: []dialog.HelpEntry{
				helpBinding(k.Editor.SendMessage),
				{Keys: k.Editor.Newline.Help().Key, Label: "Insert newline", Detail: "Shift+Enter also inserts a newline on terminals that report it."},
				helpBinding(k.Editor.MentionFile),
				{Keys: k.Editor.Commands.Help().Key, Label: "Slash commands", Detail: "Shows agent-advertised commands when the composer is empty."},
				helpBinding(k.Editor.OpenEditor),
				helpBinding(k.Editor.AddImage),
				helpBinding(k.Editor.PasteImage),
				helpBinding(k.Editor.PasteText),
				helpBinding(k.Editor.SelectAll),
				helpBinding(k.Editor.CopySelection),
				helpBinding(k.Editor.CutSelection),
			},
		},
		{
			Title: "Chat",
			Entries: []dialog.HelpEntry{
				helpBinding(k.Tab),
				helpBinding(k.Chat.UpDown),
				helpBinding(k.Chat.PageDown),
				helpBinding(k.Chat.PageUp),
				helpBinding(k.Chat.FocusMessage),
				helpBinding(k.Chat.Actions),
				helpBinding(k.Chat.Expand),
				helpBinding(k.Chat.Copy),
				helpBinding(k.Chat.ClearHighlight),
			},
		},
		{
			Title: "Commands",
			Entries: []dialog.HelpEntry{
				{
					Keys:   "!",
					Label:  "Run a local shell command",
					Detail: "Stays local to the TUI and never reaches the agent. Destructive commands show an advisory warning while typing and are still run as typed.",
				},
				{
					Keys:   "/",
					Label:  "Slash commands",
					Detail: "Opens the command palette to browse client and agent commands.",
				},
				{
					Keys:   "@",
					Label:  "Mention a file",
					Detail: "Reference or attach a project file in the composer.",
				},
				{
					Keys:   "/recap",
					Label:  "Recap session",
					Detail: "Summarize the session in a native panel without sending a prompt to the agent.",
				},
				{
					Keys:   "/btw",
					Label:  "Ask a side question (BTW)",
					Detail: "Ask an auxiliary question that never interrupts, queues, or steers the main task.",
				},
				{
					Keys:   "ctrl+shift+p",
					Label:  "Command palette",
					Detail: "Search every client command and advertised agent command.",
				},
			},
		},
	}

	if group, ok := m.helpQueueGroup(); ok {
		groups = append(groups, group)
	}
	if group, ok := m.helpAgentCommandGroup(); ok {
		groups = append(groups, group)
	}
	return groups
}

// helpQueueGroup returns the native queue panel shortcuts when a queue is
// present, including the focus requirement so keys are discoverable before
// the panel has keyboard focus.
func (m *UI) helpQueueGroup() (dialog.HelpGroup, bool) {
	if m.session == nil || m.queueCount() == 0 {
		return dialog.HelpGroup{}, false
	}
	k := &m.keyMap
	entries := []dialog.HelpEntry{
		{
			Keys:   "ctrl+t",
			Label:  "Toggle queue panel",
			Detail: "Expand or collapse the queue list. The queue keys below only act when chat/sidebar has focus: press tab from the composer or click a queue row first. Typing in the composer is never intercepted.",
		},
		helpBinding(k.Chat.PillUp),
		helpBinding(k.Chat.PillDown),
		helpBinding(k.Chat.QueueSteer),
		helpBinding(k.Chat.QueueEdit),
		helpBinding(k.Chat.QueueRemove),
		helpBinding(k.Chat.QueueClear),
	}
	return dialog.HelpGroup{Title: "Queue", Entries: entries}, true
}

// helpAgentCommandGroup returns the connected agent's advertised slash
// commands as a group, when the workspace exposes the capability and the
// current session has any.
func (m *UI) helpAgentCommandGroup() (dialog.HelpGroup, bool) {
	if m.session == nil || m.session.ID == "" || m.com == nil || m.com.Workspace == nil {
		return dialog.HelpGroup{}, false
	}
	host, ok := m.com.Workspace.(workspace.CommandHost)
	if !ok {
		return dialog.HelpGroup{}, false
	}
	commands := host.Commands(m.session.ID)
	entries := make([]dialog.HelpEntry, 0, len(commands))
	for _, cmd := range commands {
		if cmd.Name == "" {
			continue
		}
		label := cmd.Description
		if label == "" {
			label = "Agent command"
		}
		detail := "Inserted into the composer; the agent runs it."
		if cmd.Hint != "" {
			detail = "Input: " + cmd.Hint + ". " + detail
		}
		entries = append(entries, dialog.HelpEntry{
			Keys:   "/" + cmd.Name,
			Label:  label,
			Detail: detail,
		})
	}
	if len(entries) == 0 {
		return dialog.HelpGroup{}, false
	}
	return dialog.HelpGroup{Title: "Agent Commands", Entries: entries}, true
}

// openHelpDialog opens the searchable context help dialog, bringing an
// already-open one to the front.
func (m *UI) openHelpDialog() tea.Cmd {
	if m.dialog.ContainsDialog(dialog.HelpID) {
		m.dialog.BringToFront(dialog.HelpID)
		return nil
	}
	m.dialog.OpenDialog(dialog.NewHelp(m.com, m.helpGroups()))
	return nil
}
