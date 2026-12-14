package model

import (
	"fmt"
	"image"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
)

// handleTurnStalled records the advisory stall info for the current session
// so it can be rendered while the turn remains busy.
func (m *UI) handleTurnStalled(info workspace.TurnStalled) {
	if info.SessionID == "" || info.SessionID != m.currentSessionID() {
		return
	}
	m.stalledSessionID = info.SessionID
	m.stalledElapsed = info.Elapsed
	m.stalledIdleTimeout = info.IdleTimeout
	m.invalidateFrames()
}

// clearTurnStalled hides the stall hint after new activity or completion.
func (m *UI) clearTurnStalled(sessionID string) {
	if m.stalledSessionID == "" {
		return
	}
	if sessionID != "" && m.stalledSessionID != sessionID {
		return
	}
	m.stalledSessionID = ""
	m.stalledElapsed = 0
	m.stalledIdleTimeout = 0
	m.stalledStopArea = image.Rectangle{}
}

// stalledElapsedLabel renders the silence duration for the stall banner.
func stalledElapsedLabel(elapsed time.Duration) string {
	if elapsed < time.Second {
		return "1s"
	}
	return common.FormatDuration(elapsed)
}

// drawStalledNotice paints the "agent not responding for Ns" line with a
// clickable Stop button at the bottom of the transcript area.
func (m *UI) drawStalledNotice(scr uv.Screen, area uv.Rectangle) {
	m.stalledStopArea = image.Rectangle{}
	if m.stalledSessionID == "" || m.stalledSessionID != m.currentSessionID() ||
		!m.isAgentBusy() || area.Dy() <= 0 || area.Dx() <= 0 {
		return
	}
	t := m.com.Styles
	label := t.Status.WarnIndicator.Render("AGENT STALLED")
	stopStyle := t.Status.ErrorIndicator.SetString("Stop")
	stop := stopStyle.String()
	stopW := ansi.StringWidth(stop)
	msg := fmt.Sprintf("agent not responding for %s", stalledElapsedLabel(m.stalledElapsed))

	prefixW := ansi.StringWidth(label) + 1
	avail := area.Dx() - prefixW - stopW - 2
	if avail < 0 {
		avail = 0
	}
	msg = ansi.Truncate(msg, avail, "…")
	text := label + " " + t.Status.WarnMessage.Render(msg)
	if stopW > 0 && area.Dx() >= prefixW+stopW {
		text += "  " + stop
	}
	y := area.Max.Y - 1
	rect := image.Rect(area.Min.X, y, area.Max.X, y+1)
	uv.NewStyledString(ansi.Truncate(text, area.Dx(), "…")).Draw(scr, rect)

	if stopW > 0 && area.Dx() >= prefixW+stopW {
		stopX := area.Min.X + prefixW + ansi.StringWidth(t.Status.WarnMessage.Render(msg)) + 2
		stopX = min(stopX, area.Max.X-stopW)
		m.stalledStopArea = image.Rect(stopX, y, stopX+stopW, y+1)
	}
}

// stopStalledTurn is the clickable Stop action: it uses the same cancel path
// as the second Esc press.
func (m *UI) stopStalledTurn() tea.Cmd {
	cmd := m.cancelActiveTurn()
	if cmd == nil {
		return nil
	}
	return tea.Batch(cmd, util.ReportInfo("Stopping agent…"))
}
