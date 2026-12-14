package model

import (
	"image"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/pubsub"
	"github.com/charmbracelet/crush/internal/workspace"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

func stalledEvent(sessionID string, elapsed time.Duration) pubsub.Event[workspace.TurnStalled] {
	return pubsub.Event[workspace.TurnStalled]{
		Type: pubsub.UpdatedEvent,
		Payload: workspace.TurnStalled{
			SessionID:   sessionID,
			Elapsed:     elapsed,
			IdleTimeout: time.Minute,
		},
	}
}

func TestTurnStalledHintAndClickableStop(t *testing.T) {
	ws := &lifecycleWorkspace{countingWorkspace: &countingWorkspace{ready: true}}
	u := newLifecycleUI(t, ws)
	u.agentReady = true
	u.agentBusyCache.set(true)
	u.status.SetHideHelp(true)
	u.updateLayoutAndSize()

	_, _ = u.Update(stalledEvent("s1", 12*time.Second))
	view := ansi.Strip(u.View().Content)
	require.Contains(t, view, "agent not responding for 12s")
	require.Contains(t, view, "Stop")
	stopArea := u.stalledStopArea
	require.False(t, stopArea.Empty(), "the Stop affordance has a clickable area")

	// Clicking Stop calls the existing cancel path directly.
	point := stopArea.Min.Add(image.Pt(stopArea.Dx()/2, 0))
	_, _ = u.Update(tea.MouseClickMsg(tea.Mouse{X: point.X, Y: point.Y, Button: tea.MouseLeft}))
	require.Equal(t, 1, ws.cancelCalls, "clicking Stop cancels the running turn")

	// The hint remains until an update or RunComplete arrives, then clears.
	_, _ = u.Update(pubsub.Event[message.Message]{
		Type:    pubsub.UpdatedEvent,
		Payload: message.Message{ID: "a1", Role: message.Assistant, SessionID: "s1", Parts: []message.ContentPart{message.TextContent{Text: "still here"}}},
	})
	require.Empty(t, u.stalledSessionID, "new agent output clears the stall hint")
	view = ansi.Strip(u.View().Content)
	require.NotContains(t, view, "agent not responding")
	require.True(t, u.stalledStopArea.Empty())

	// RunComplete clears it too.
	_, _ = u.Update(stalledEvent("s1", 20*time.Second))
	require.NotEmpty(t, u.stalledSessionID)
	_, _ = u.Update(pubsub.Event[workspace.RunComplete]{
		Type:    pubsub.UpdatedEvent,
		Payload: workspace.RunComplete{SessionID: "s1"},
	})
	require.Empty(t, u.stalledSessionID)
	require.False(t, strings.Contains(ansi.Strip(u.View().Content), "agent not responding"))
}

func TestTurnStalledIgnoresOtherSession(t *testing.T) {
	ws := &lifecycleWorkspace{countingWorkspace: &countingWorkspace{ready: true}}
	u := newLifecycleUI(t, ws)
	u.agentBusyCache.set(true)
	u.status.SetHideHelp(true)
	u.updateLayoutAndSize()

	_, _ = u.Update(stalledEvent("other", 5*time.Second))
	require.Empty(t, u.stalledSessionID)
	require.NotContains(t, ansi.Strip(u.View().Content), "agent not responding")
}
