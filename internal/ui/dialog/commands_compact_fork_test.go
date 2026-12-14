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

// TestCompactCommandTogglesLayoutThroughExistingAction pins that Compact
// Layout is a first-level palette entry that reuses ActionToggleCompactMode.
// It is available on the landing screen too, where Toggle Sidebar is hidden.
func TestCompactCommandTogglesLayoutThroughExistingAction(t *testing.T) {
	t.Parallel()

	d := newGroupedCommands(t, nil, false, false)
	d.windowWidth = 140
	d.setCommandItems(SystemCommands)

	compact := commandByID(d, "compact")
	require.NotNil(t, compact, "Compact Layout must be available without a session")
	require.Equal(t, "Compact Layout", compact.title)
	_, ok := compact.Action().(ActionToggleCompactMode)
	require.True(t, ok, "Compact Layout must drive the existing layout action, got %T", compact.Action())
	for _, alias := range []string{"compact", "layout", "sidebar"} {
		require.Contains(t, compact.Filter(), alias, "Compact Layout must remain searchable as %q", alias)
	}
	require.Nil(t, commandByID(d, "toggle_sidebar"),
		"Toggle Sidebar still requires a session")
	require.Nil(t, commandByID(d, "compact_conversation"),
		"Compact Conversation needs a session to compact")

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

// TestCompactConversationCommand pins the separate agent-facing entry: it is
// listed only with a session and dispatches its own action, never the layout
// toggle.
func TestCompactConversationCommand(t *testing.T) {
	t.Parallel()

	d := newGroupedCommands(t, nil, false, false)
	d.windowWidth = 140
	d.setCommandItems(SystemCommands)
	require.Nil(t, commandByID(d, "compact_conversation"),
		"there is nothing to compact without a session")

	d = newGroupedCommands(t, nil, true, false)
	d.windowWidth = 140
	d.setCommandItems(SystemCommands)
	compact := commandByID(d, "compact_conversation")
	require.NotNil(t, compact)
	require.Equal(t, "Compact Conversation", compact.title)
	_, ok := compact.Action().(ActionCompactConversation)
	require.True(t, ok, "Compact Conversation must dispatch its own action, got %T", compact.Action())
	require.IsType(t, ActionToggleCompactMode{}, commandByID(d, "compact").Action(),
		"the two compact entries must not share an implementation")
	for _, alias := range []string{"conversation", "context", "summarize"} {
		require.Contains(t, compact.Filter(), alias,
			"Compact Conversation must remain searchable as %q", alias)
	}
}
