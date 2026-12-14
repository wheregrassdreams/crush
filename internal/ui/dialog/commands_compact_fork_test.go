package dialog

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// commandByID returns the palette item with the given ID.
func commandByID(d *Commands, id string) *CommandItem {
	for _, item := range d.list.Items() {
		if cmd, ok := item.(*CommandItem); ok && cmd.ID() == id {
			return cmd
		}
	}
	return nil
}

// TestCompactCommandTogglesLayoutThroughExistingAction pins that Compact is
// a first-level palette entry that reuses ActionToggleCompactMode. It is
// available on the landing screen too, where Toggle Sidebar is hidden.
func TestCompactCommandTogglesLayoutThroughExistingAction(t *testing.T) {
	t.Parallel()

	d := newGroupedCommands(t, nil, false, false)
	d.windowWidth = 140
	d.setCommandItems(SystemCommands)

	compact := commandByID(d, "compact")
	require.NotNil(t, compact, "Compact must be available without a session")
	require.Equal(t, "Compact", compact.title)
	_, ok := compact.Action().(ActionToggleCompactMode)
	require.True(t, ok, "Compact must drive the existing layout action, got %T", compact.Action())
	for _, alias := range []string{"compact", "layout", "sidebar"} {
		require.Contains(t, compact.Filter(), alias, "Compact must remain searchable as %q", alias)
	}
	require.Nil(t, commandByID(d, "toggle_sidebar"),
		"Toggle Sidebar still requires a session")

	// With a session both discoverability paths exist, and both run the
	// exact same action: there is no second layout implementation.
	d = newGroupedCommands(t, nil, true, false)
	d.windowWidth = 140
	d.setCommandItems(SystemCommands)
	compact = commandByID(d, "compact")
	sidebar := commandByID(d, "toggle_sidebar")
	require.NotNil(t, compact)
	require.NotNil(t, sidebar)
	require.IsType(t, ActionToggleCompactMode{}, compact.Action())
	require.IsType(t, ActionToggleCompactMode{}, sidebar.Action())
}

// TestCompactCommandNeedsWideLayout mirrors the existing sidebar gate: the
// compact layout cannot be toggled on a terminal that is already compact.
func TestCompactCommandNeedsWideLayout(t *testing.T) {
	t.Parallel()

	d := newGroupedCommands(t, nil, true, false)
	d.windowWidth = sidebarCompactModeBreakpoint - 1
	d.setCommandItems(SystemCommands)
	require.Nil(t, commandByID(d, "compact"))
	require.Nil(t, commandByID(d, "toggle_sidebar"))

	d.windowWidth = sidebarCompactModeBreakpoint
	d.setCommandItems(SystemCommands)
	require.NotNil(t, commandByID(d, "compact"))
}

// TestForkSessionCommandStaysVisibleWithoutCapability pins the honest
// degradation contract: the palette cannot know whether the agent advertised
// session/fork, so the entry is always listed and the action reports why.
func TestForkSessionCommandStaysVisibleWithoutCapability(t *testing.T) {
	t.Parallel()

	d := newGroupedCommands(t, nil, true, false)
	fork := commandByID(d, "fork_session")
	require.NotNil(t, fork, "Fork Session must not be hidden behind the capability")
	require.Equal(t, "Fork Session", fork.title)
	_, ok := fork.Action().(ActionForkSession)
	require.True(t, ok, "Fork Session must dispatch ActionForkSession, got %T", fork.Action())
	for _, alias := range []string{"fork", "branch", "duplicate"} {
		require.Contains(t, fork.Filter(), alias, "Fork Session must remain searchable as %q", alias)
	}
}
