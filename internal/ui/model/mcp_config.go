package model

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/ui/util"
)

// mcpConfigItemsMsg delivers the current config-derived server list to an
// open editor after a write, so the dialog never shows stale state.
type mcpConfigItemsMsg struct {
	items []dialog.MCPConfigItem
}

// mcpConfigItems builds the editor's rows from the config store. ACP agents
// are told the list at session/new; the UI never probes a running server.
func (m *UI) mcpConfigItems() []dialog.MCPConfigItem {
	cfg := m.com.Config()
	if cfg == nil {
		return nil
	}
	caps := m.com.Workspace.MCPTransportSupport()
	items := make([]dialog.MCPConfigItem, 0, len(cfg.MCP))
	for _, entry := range cfg.MCP.Sorted() {
		mc := entry.MCP
		transport := strings.ToLower(strings.TrimSpace(string(mc.Type)))
		if transport == "" {
			transport = string(config.MCPStdio)
		}
		item := dialog.MCPConfigItem{
			Name:      entry.Name,
			Transport: transport,
			Command:   mc.Command,
			Args:      slices.Clone(mc.Args),
			Env:       maps.Clone(mc.Env),
			URL:       mc.URL,
			Headers:   maps.Clone(mc.Headers),
			Disabled:  mc.Disabled,
		}
		if !mc.Disabled {
			switch transport {
			case string(config.MCPStdio):
				if strings.TrimSpace(mc.Command) == "" {
					item.Warning = "No command configured; the agent will not receive this server."
				}
			case string(config.MCPHttp):
				if !caps.HTTP {
					item.Warning = "The agent does not support http transport; the next session will not receive this server."
				} else if strings.TrimSpace(mc.URL) == "" {
					item.Warning = "No url configured; the agent will not receive this server."
				}
			case string(config.MCPSSE):
				if !caps.SSE {
					item.Warning = "The agent does not support sse transport; the next session will not receive this server."
				} else if strings.TrimSpace(mc.URL) == "" {
					item.Warning = "No url configured; the agent will not receive this server."
				}
			default:
				item.Warning = fmt.Sprintf("Unknown transport %q (want stdio, http or sse); the agent will not receive this server.", mc.Type)
			}
		}
		items = append(items, item)
	}
	return items
}

// mcpConfigSupport reports the transports the connected agent accepts.
func (m *UI) mcpConfigSupport() dialog.MCPConfigSupport {
	caps := m.com.Workspace.MCPTransportSupport()
	return dialog.MCPConfigSupport{HTTP: caps.HTTP, SSE: caps.SSE}
}

// openMCPConfigDialog opens the session-config editor, or brings an open
// one to the front.
func (m *UI) openMCPConfigDialog() tea.Cmd {
	if m.dialog.ContainsDialog(dialog.MCPConfigID) {
		m.dialog.BringToFront(dialog.MCPConfigID)
		return nil
	}
	m.dialog.OpenDialog(dialog.NewMCPConfig(m.com, m.mcpConfigItems(), m.mcpConfigSupport()))
	return nil
}

// refreshMCPConfigDialog re-reads the config off the Update goroutine and
// pushes the result into the open editor.
func (m *UI) refreshMCPConfigDialog() tea.Cmd {
	return func() tea.Msg {
		return mcpConfigItemsMsg{items: m.mcpConfigItems()}
	}
}

// applyMCPConfigToggle writes the disabled flag. The write is followed by a
// refresh so the dialog and the palette agree with the config file.
func (m *UI) applyMCPConfigToggle(msg dialog.ActionMCPConfigToggle) tea.Cmd {
	write := func() tea.Msg {
		if err := m.com.Workspace.MCPSetServerConfigDisabled(context.Background(), msg.Name, msg.Disabled); err != nil {
			return util.NewErrorMsg(err)
		}
		state := "enabled"
		if msg.Disabled {
			state = "disabled"
		}
		return util.NewInfoMsg(fmt.Sprintf("MCP %q %s — new sessions only", msg.Name, state))
	}
	return tea.Sequence(write, m.refreshMCPConfigDialog())
}

// applyMCPConfigDelete removes the server entry from the global config.
func (m *UI) applyMCPConfigDelete(msg dialog.ActionMCPConfigDelete) tea.Cmd {
	write := func() tea.Msg {
		if err := m.com.Workspace.RemoveConfigField(config.ScopeGlobal, "mcp."+msg.Name); err != nil {
			return util.NewErrorMsg(err)
		}
		return util.NewInfoMsg(fmt.Sprintf("MCP %q removed — new sessions only", msg.Name))
	}
	return tea.Sequence(write, m.refreshMCPConfigDialog())
}

// applyMCPConfigSave writes every field of the draft. A rename is a set of
// the new entry followed by a delete of the old one, so a failed rename
// never loses the existing configuration.
func (m *UI) applyMCPConfigSave(msg dialog.ActionMCPConfigSave) tea.Cmd {
	draft := msg.Draft
	write := func() tea.Msg {
		if err := m.com.Workspace.SetConfigFields(config.ScopeGlobal, mcpConfigFields(draft)); err != nil {
			return util.NewErrorMsg(err)
		}
		if draft.OriginalName != "" && draft.OriginalName != draft.Name {
			if err := m.com.Workspace.RemoveConfigField(config.ScopeGlobal, "mcp."+draft.OriginalName); err != nil {
				return util.NewErrorMsg(err)
			}
		}
		return util.NewInfoMsg(fmt.Sprintf("MCP %q saved — new sessions only", draft.Name))
	}
	return tea.Sequence(write, m.refreshMCPConfigDialog())
}

// mcpConfigFields maps a draft onto dotted config keys. The transport switch
// clears the fields belonging to the other transport so a stdio entry never
// carries a stale url (and the mapper never sees a half-switched entry).
func mcpConfigFields(draft dialog.MCPConfigDraft) map[string]any {
	transport := draft.Transport
	if transport == "" {
		transport = string(config.MCPStdio)
	}
	base := "mcp." + draft.Name
	fields := map[string]any{
		base + ".type":     transport,
		base + ".disabled": draft.Disabled,
	}
	if transport == string(config.MCPStdio) {
		fields[base+".command"] = draft.Command
		fields[base+".args"] = nonNilStrings(draft.Args)
		fields[base+".env"] = nonNilStringsMap(draft.Env)
		fields[base+".url"] = ""
		fields[base+".headers"] = map[string]string{}
		return fields
	}
	fields[base+".url"] = draft.URL
	fields[base+".headers"] = nonNilStringsMap(draft.Headers)
	fields[base+".command"] = ""
	fields[base+".args"] = []string{}
	fields[base+".env"] = map[string]string{}
	return fields
}

// nonNilStrings keeps an empty args list serializing as [] rather than null.
func nonNilStrings(values []string) []string {
	if values == nil {
		return []string{}
	}
	return slices.Clone(values)
}

// nonNilStringsMap keeps an empty env/headers map serializing as {} rather
// than null, so the config file does not grow explicit nulls.
func nonNilStringsMap(values map[string]string) map[string]string {
	if values == nil {
		return map[string]string{}
	}
	return maps.Clone(values)
}
