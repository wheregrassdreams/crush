package dialog

import (
	"image"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/ui/common"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stretchr/testify/require"
)

func newTestPicker(t *testing.T, entries ...PickerEntry) *Picker {
	t.Helper()
	return NewPicker(newHoverCommon(), "Background Jobs", entries)
}

func TestPickerNavigatesAndActivatesSelectedEntry(t *testing.T) {
	t.Parallel()

	first := ActionOpenBackgroundJob{JobID: "job-1"}
	second := ActionOpenBackgroundJob{JobID: "job-2"}
	third := ActionOpenBackgroundJob{JobID: "job-3"}
	p := newTestPicker(t,
		PickerEntry{ID: "job-1", Title: "Build", Detail: "running", Action: first},
		PickerEntry{ID: "job-2", Title: "Tests", Detail: "completed", Action: second},
		PickerEntry{ID: "job-3", Title: "Lint", Detail: "failed", Action: third},
	)
	require.Equal(t, PickerID, p.ID())
	require.Equal(t, 3, p.Len())
	selected, ok := p.Selected()
	require.True(t, ok)
	require.Equal(t, "job-1", selected.ID)
	require.True(t, p.HandlesHover())

	// Enter activates the selected entry.
	require.Equal(t, first, p.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter}))

	// Navigation wraps at the edges.
	require.Nil(t, p.HandleMsg(tea.KeyPressMsg{Code: tea.KeyUp}))
	selected, _ = p.Selected()
	require.Equal(t, "job-3", selected.ID)
	require.Nil(t, p.HandleMsg(tea.KeyPressMsg{Code: tea.KeyDown}))
	selected, _ = p.Selected()
	require.Equal(t, "job-1", selected.ID)
	require.Nil(t, p.HandleMsg(tea.KeyPressMsg{Code: 'j', Text: "j"}))
	selected, _ = p.Selected()
	require.Equal(t, "job-2", selected.ID)
	require.Equal(t, second, p.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter}))

	// Home/End jump to the edges.
	require.Nil(t, p.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnd}))
	selected, _ = p.Selected()
	require.Equal(t, "job-3", selected.ID)
	require.Nil(t, p.HandleMsg(tea.KeyPressMsg{Code: tea.KeyHome}))
	selected, _ = p.Selected()
	require.Equal(t, "job-1", selected.ID)

	require.IsType(t, ActionClose{}, p.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEsc}))
}

func TestPickerDrawsRowsHandlesMouseAndScrolls(t *testing.T) {
	t.Parallel()

	entries := make([]PickerEntry, 0, 12)
	for i := 0; i < 12; i++ {
		entries = append(entries, PickerEntry{
			ID:     "sub-" + string(rune('a'+i)),
			Title:  "Subagent " + string(rune('A'+i)),
			Detail: "working",
			Action: ActionOpenSubagent{SessionID: "sub-" + string(rune('a'+i))},
		})
	}
	p := newTestPicker(t, entries...)
	area := image.Rect(0, 0, 90, 24)
	scr := uv.NewScreenBuffer(90, 24)
	p.Draw(scr, area)
	text := screenText(scr)
	require.Contains(t, text, "Background Jobs")
	require.Contains(t, text, "Subagent A")
	require.Contains(t, text, "working")
	require.Contains(t, text, "↑/↓ choose")
	require.False(t, p.listArea.Empty())

	// A click outside the dialog frame dismisses it.
	require.IsType(t, ActionClose{}, p.HandleMsg(tea.MouseClickMsg(tea.Mouse{
		X: 0, Y: 0, Button: tea.MouseLeft,
	})))

	// A click on the second visible row selects and activates it.
	rowY := p.listArea.Min.Y + 2
	require.Less(t, rowY, p.listArea.Max.Y)
	action := p.HandleMsg(tea.MouseClickMsg(tea.Mouse{
		X: p.listArea.Min.X + 1, Y: rowY, Button: tea.MouseLeft,
	}))
	open, ok := action.(ActionOpenSubagent)
	require.True(t, ok)
	require.Equal(t, "sub-b", open.SessionID)

	// Wheel scrolling moves the list viewport without changing the
	// selection, and the page keys move within the visible window.
	before, _ := p.Selected()
	p.HandleMsg(common.CoalescedWheelMsg{Mouse: tea.Mouse{X: p.listArea.Min.X + 1, Y: p.listArea.Min.Y}, DeltaY: 100})
	require.Greater(t, p.list.Offset(), 0)
	// Repainting must not snap the viewport back to the unchanged selection.
	offset := p.list.Offset()
	p.Draw(uv.NewScreenBuffer(90, 24), area)
	require.Equal(t, offset, p.list.Offset())
	after, _ := p.Selected()
	require.Equal(t, before.ID, after.ID)
	require.Nil(t, p.HandleMsg(tea.KeyPressMsg{Code: tea.KeyPgDown}))
	require.Nil(t, p.HandleMsg(tea.KeyPressMsg{Code: tea.KeyPgUp}))
}

func TestPickerEmptyDrawsNotice(t *testing.T) {
	t.Parallel()

	p := newTestPicker(t)
	scr := uv.NewScreenBuffer(90, 24)
	p.Draw(scr, image.Rect(0, 0, 90, 24))
	require.Contains(t, screenText(scr), "Nothing to choose from.")
	require.Nil(t, p.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter}))
	require.False(t, p.HandlesHover())
}

func TestPaletteExposesBackgroundJobsAndAgentsOnlyWithSession(t *testing.T) {
	t.Parallel()

	d := newGroupedCommands(t, nil, true, false)
	actions := map[string]Action{}
	for _, item := range d.list.Items() {
		cmd, ok := item.(*CommandItem)
		if !ok {
			continue
		}
		actions[cmd.title] = cmd.Action()
	}
	require.IsType(t, ActionOpenBackgroundJobs{}, actions["Background Jobs"])
	require.IsType(t, ActionOpenAgents{}, actions["Agents"])

	empty := newGroupedCommands(t, nil, false, false)
	for _, title := range commandTitles(empty) {
		require.NotEqual(t, "Background Jobs", title)
		require.NotEqual(t, "Agents", title)
	}
}
