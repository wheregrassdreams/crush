package dialog

import (
	"context"
	"errors"
	"strings"
	"time"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
)

// SubagentTranscriptID is the identifier for the child transcript dialog.
const SubagentTranscriptID = "subagent-transcript"

const (
	subagentTranscriptDialogMaxWidth  = 84
	subagentTranscriptDialogMaxHeight = 24
	subagentTranscriptMaxLines        = 16
	subagentTranscriptRequestTimeout  = 10 * time.Second
)

type subagentTranscriptLoadedMsg struct {
	childID    string
	transcript workspace.SubagentTranscript
	err        error
}

type subagentInterruptedMsg struct {
	childID string
	err     error
}

// SubagentTranscript is a scrollable overlay for one sideband child
// session transcript. It loads subagents.transcript on open and refresh,
// shows loading and inline errors, opens a follow-up prompt when the child
// accepts prompts, and can request an interrupt when the child advertises that
// capability.
type SubagentTranscript struct {
	com *common.Common

	parentSessionID string
	subagent        workspace.Subagent
	transcript      workspace.SubagentTranscript
	loading         bool
	interrupting    bool
	errText         string

	scroll    int
	maxScroll int
	help      help.Model
	backdrop

	keyMap struct {
		Close,
		Refresh,
		Interrupt,
		Prompt,
		Up,
		Down,
		PageUp,
		PageDown,
		Home,
		End key.Binding
	}
}

var (
	_ Dialog         = (*SubagentTranscript)(nil)
	_ BackdropCloser = (*SubagentTranscript)(nil)
	_ help.KeyMap    = (*SubagentTranscript)(nil)
)

// NewSubagentTranscript creates the transcript overlay for a sideband child.
// Callers should run the command returned by Load immediately so the first
// paint fills in the transcript.
func NewSubagentTranscript(com *common.Common, parentSessionID string, subagent workspace.Subagent) *SubagentTranscript {
	d := &SubagentTranscript{
		com:             com,
		parentSessionID: parentSessionID,
		subagent:        subagent,
		loading:         true,
	}
	h := help.New()
	h.Styles = com.Styles.DialogHelpStyles()
	d.help = h

	d.keyMap.Close = CloseKey
	d.keyMap.Close.SetHelp("esc", "close")
	d.keyMap.Refresh = key.NewBinding(
		key.WithKeys("r"),
		key.WithHelp("r", "refresh"),
	)
	d.keyMap.Interrupt = key.NewBinding(
		key.WithKeys("x"),
		key.WithHelp("x", "interrupt"),
	)
	d.keyMap.Prompt = key.NewBinding(
		key.WithKeys("p"),
		key.WithHelp("p", "prompt"),
	)
	d.keyMap.Up = key.NewBinding(
		key.WithKeys("up", "k"),
		key.WithHelp("↑/k", "up"),
	)
	d.keyMap.Down = key.NewBinding(
		key.WithKeys("down", "j"),
		key.WithHelp("↓/j", "down"),
	)
	d.keyMap.PageUp = key.NewBinding(
		key.WithKeys("pgup"),
		key.WithHelp("pgup", "page up"),
	)
	d.keyMap.PageDown = key.NewBinding(
		key.WithKeys("pgdown"),
		key.WithHelp("pgdown", "page down"),
	)
	d.keyMap.Home = key.NewBinding(
		key.WithKeys("home"),
		key.WithHelp("home", "top"),
	)
	d.keyMap.End = key.NewBinding(
		key.WithKeys("end"),
		key.WithHelp("end", "bottom"),
	)
	return d
}

// ID implements Dialog.
func (*SubagentTranscript) ID() string { return SubagentTranscriptID }

// Subagent returns the child projection shown by the dialog.
func (d *SubagentTranscript) Subagent() workspace.Subagent { return d.subagent }

// Transcript returns the loaded transcript.
func (d *SubagentTranscript) Transcript() workspace.SubagentTranscript { return d.transcript }

// Loading reports whether a transcript load is in flight.
func (d *SubagentTranscript) Loading() bool { return d.loading }

// ErrText returns the last inline error, if any.
func (d *SubagentTranscript) ErrText() string { return d.errText }

// TranscriptText returns the sanitized rendered transcript text.
func (d *SubagentTranscript) TranscriptText() string {
	if len(d.transcript.Items) == 0 {
		return ""
	}
	var b strings.Builder
	for i, item := range d.transcript.Items {
		if i > 0 {
			b.WriteString("\n\n")
		}
		title := strings.TrimSpace(item.Title)
		if title == "" {
			title = item.Kind
		}
		b.WriteString(title)
		if body := strings.TrimSpace(item.Text); body != "" {
			b.WriteString("\n")
			b.WriteString(body)
		}
	}
	return util.SanitizeText(b.String())
}

// Load returns a command that reads the child transcript from afterSeq zero.
func (d *SubagentTranscript) Load() tea.Cmd {
	childID := d.subagent.SessionID
	parentID := d.parentSessionID
	ws := d.com.Workspace
	return func() tea.Msg {
		host, ok := ws.(workspace.SubagentTranscriptHost)
		if !ok {
			return subagentTranscriptLoadedMsg{
				childID: childID,
				err:     errors.New("child transcripts are not available"),
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), subagentTranscriptRequestTimeout)
		defer cancel()
		transcript, err := host.ReadSubagentTranscript(ctx, parentID, childID, 0)
		return subagentTranscriptLoadedMsg{childID: childID, transcript: transcript, err: err}
	}
}

func (d *SubagentTranscript) interruptCmd() tea.Cmd {
	childID := d.subagent.SessionID
	ws := d.com.Workspace
	return func() tea.Msg {
		host, ok := ws.(workspace.SubagentControlHost)
		if !ok {
			return subagentInterruptedMsg{childID: childID, err: errors.New("subagent control is not available")}
		}
		ctx, cancel := context.WithTimeout(context.Background(), subagentTranscriptRequestTimeout)
		defer cancel()
		return subagentInterruptedMsg{childID: childID, err: host.InterruptSubagent(ctx, childID)}
	}
}

func (d *SubagentTranscript) canPrompt() bool {
	if !d.subagent.CanPrompt {
		return false
	}
	if strings.TrimSpace(d.subagent.SessionID) == "" {
		return false
	}
	if d.com == nil || d.com.Workspace == nil {
		return false
	}
	_, ok := d.com.Workspace.(workspace.SubagentControlHost)
	return ok
}

func (d *SubagentTranscript) canInterrupt() bool {
	if !d.subagent.CanInterrupt {
		return false
	}
	if d.com == nil || d.com.Workspace == nil {
		return false
	}
	_, ok := d.com.Workspace.(workspace.SubagentControlHost)
	return ok
}

func (d *SubagentTranscript) setScroll(delta int) {
	d.scroll = max(0, min(d.maxScroll, d.scroll+delta))
}

// HandleMsg implements Dialog.
func (d *SubagentTranscript) HandleMsg(msg tea.Msg) Action {
	switch msg := msg.(type) {
	case subagentTranscriptLoadedMsg:
		if msg.childID != d.subagent.SessionID {
			return nil
		}
		d.loading = false
		if msg.err != nil {
			d.errText = util.FormatError(msg.err)
			return ActionCmd{Cmd: util.ReportWarn("Could not load child transcript: " + d.errText)}
		}
		d.errText = ""
		d.transcript = msg.transcript
		d.scroll = min(d.scroll, d.maxScroll)
		return nil

	case subagentInterruptedMsg:
		if msg.childID != d.subagent.SessionID {
			return nil
		}
		d.interrupting = false
		if msg.err != nil {
			d.errText = util.FormatError(msg.err)
			return ActionCmd{Cmd: util.ReportWarn("Could not interrupt subagent: " + d.errText)}
		}
		return ActionCmd{Cmd: util.ReportInfo("Interrupt requested for " + subagentTranscriptLabel(d.subagent))}

	case tea.MouseClickMsg:
		if d.backdrop.clickedOutside(msg) {
			return ActionClose{}
		}
	case common.CoalescedWheelMsg:
		if msg.DeltaY != 0 {
			d.setScroll(common.WheelLines(msg.DeltaY))
		}
	case tea.KeyPressMsg:
		switch {
		case key.Matches(msg, d.keyMap.Close):
			return ActionClose{}
		case key.Matches(msg, d.keyMap.Refresh):
			if d.loading {
				return nil
			}
			d.loading = true
			d.errText = ""
			return ActionCmd{Cmd: d.Load()}
		case key.Matches(msg, d.keyMap.Interrupt):
			if d.canInterrupt() && !d.interrupting {
				d.interrupting = true
				d.errText = ""
				return ActionCmd{Cmd: d.interruptCmd()}
			}
		case key.Matches(msg, d.keyMap.Prompt):
			if d.canPrompt() {
				return ActionOpenSubagentPrompt{
					ParentSessionID: d.parentSessionID,
					Subagent:        d.subagent,
				}
			}
		case key.Matches(msg, d.keyMap.Up):
			d.setScroll(-1)
		case key.Matches(msg, d.keyMap.Down):
			d.setScroll(1)
		case key.Matches(msg, d.keyMap.PageUp):
			d.setScroll(-max(1, min(subagentTranscriptMaxLines, d.maxScroll)))
		case key.Matches(msg, d.keyMap.PageDown):
			d.setScroll(max(1, min(subagentTranscriptMaxLines, d.maxScroll)))
		case key.Matches(msg, d.keyMap.Home):
			d.scroll = 0
		case key.Matches(msg, d.keyMap.End):
			d.scroll = d.maxScroll
		}
	}
	return nil
}

// HandlesHover implements HoverDialog. The transcript has no hoverable rows.
func (*SubagentTranscript) HandlesHover() bool { return false }

func subagentTranscriptLabel(subagent workspace.Subagent) string {
	for _, candidate := range []string{subagent.Title, subagent.Description, subagent.SessionID} {
		if label := strings.TrimSpace(candidate); label != "" {
			return label
		}
	}
	return "subagent"
}

func subagentTranscriptStateLabel(state workspace.SubagentState) string {
	switch state {
	case workspace.SubagentWorking:
		return "working"
	case workspace.SubagentIdle:
		return "idle"
	case workspace.SubagentNeedsAction:
		return "needs action"
	default:
		return "unknown"
	}
}

func (d *SubagentTranscript) statusText() string {
	status := subagentTranscriptStateLabel(d.subagent.State)
	if !d.canPrompt() && !d.canInterrupt() {
		status += " · read-only"
	}
	if d.transcript.HasMore {
		status += " · more messages available"
	}
	if d.loading {
		status += " · loading…"
	}
	if d.interrupting {
		status += " · interrupting…"
	}
	return status
}

// Draw implements Dialog.
func (d *SubagentTranscript) Draw(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	t := d.com.Styles
	frame := t.Dialog.View
	width := max(0, min(subagentTranscriptDialogMaxWidth, area.Dx()-frame.GetHorizontalBorderSize()))
	innerWidth := max(0, width-frame.GetHorizontalFrameSize())

	labelView := t.Dialog.PrimaryText.Width(innerWidth).Render(
		ansi.Truncate(subagentTranscriptLabel(d.subagent), innerWidth, "…"),
	)
	statusView := t.Dialog.SecondaryText.Width(innerWidth).Render(d.statusText())
	var errView string
	if d.errText != "" {
		errView = t.Status.ErrorMessage.Width(innerWidth).Render(d.errText)
	}

	headerHeight := lipgloss.Height(labelView) + lipgloss.Height(statusView)
	if errView != "" {
		headerHeight += lipgloss.Height(errView)
	}
	titleHeight := lipgloss.Height(t.Dialog.Title.Render(" "))
	helpLine := renderDialogHelp(t, &d.help, d, innerWidth)
	helpHeight := lipgloss.Height(helpLine)
	gaps := 4 // title/label, label/status, status/transcript, transcript/help
	if errView != "" {
		gaps++
	}
	overhead := frame.GetVerticalFrameSize() + titleHeight + helpHeight +
		t.Dialog.HelpView.GetVerticalFrameSize() + headerHeight + gaps
	visibleLines := subagentTranscriptMaxLines
	if available := area.Dy() - overhead; available < visibleLines {
		visibleLines = max(1, available)
	}
	if area.Dy() <= 0 || innerWidth <= 0 {
		visibleLines = 1
	}

	text := d.TranscriptText()
	if text == "" {
		switch {
		case d.loading:
			text = "Loading transcript…"
		case d.errText != "":
			text = "Transcript unavailable."
		default:
			text = "No transcript messages yet."
		}
	}
	lines := wrapSubagentTranscript(t, text, innerWidth)
	totalLines := len(lines)
	scrollbar := totalLines > visibleLines
	if scrollbar {
		widthLines := max(1, innerWidth-1)
		lines = wrapSubagentTranscript(t, text, widthLines)
		totalLines = len(lines)
	}
	d.maxScroll = max(0, totalLines-visibleLines)
	d.scroll = max(0, min(d.scroll, d.maxScroll))
	end := min(totalLines, d.scroll+visibleLines)
	visible := strings.Join(lines[min(d.scroll, totalLines):end], "\n")
	transcriptView := visible
	if scrollbar {
		transcriptView = joinScrollbar(t, transcriptView, visibleLines, totalLines, visibleLines, d.scroll)
	}

	rc := NewRenderContext(t, width)
	rc.Title = "Subagent Transcript"
	rc.Gap = 1
	rc.AddPart(labelView)
	rc.AddPart(statusView)
	if errView != "" {
		rc.AddPart(errView)
	}
	rc.AddPart(transcriptView)
	rc.Help = helpLine

	view := rc.Render()
	d.backdrop.setFrame(area, view)
	DrawCenterCursor(scr, area, view, nil)
	return nil
}

func wrapSubagentTranscript(t *styles.Styles, text string, width int) []string {
	if width <= 0 {
		return []string{""}
	}
	rendered := t.Dialog.PrimaryText.Width(width).Render(text)
	lines := strings.Split(rendered, "\n")
	if len(lines) == 0 {
		return []string{""}
	}
	return lines
}

// ShortHelp implements help.KeyMap.
func (d *SubagentTranscript) ShortHelp() []key.Binding {
	bindings := []key.Binding{d.keyMap.Up, d.keyMap.Down, d.keyMap.Refresh}
	if d.canPrompt() {
		bindings = append(bindings, d.keyMap.Prompt)
	}
	if d.canInterrupt() && !d.interrupting {
		bindings = append(bindings, d.keyMap.Interrupt)
	}
	bindings = append(bindings, d.keyMap.Close)
	return bindings
}

// FullHelp implements help.KeyMap.
func (d *SubagentTranscript) FullHelp() [][]key.Binding {
	bindings := []key.Binding{
		d.keyMap.Up, d.keyMap.Down, d.keyMap.PageUp, d.keyMap.PageDown,
		d.keyMap.Home, d.keyMap.End, d.keyMap.Refresh,
	}
	if d.canPrompt() {
		bindings = append(bindings, d.keyMap.Prompt)
	}
	if d.canInterrupt() && !d.interrupting {
		bindings = append(bindings, d.keyMap.Interrupt)
	}
	return [][]key.Binding{bindings, {d.keyMap.Close}}
}
