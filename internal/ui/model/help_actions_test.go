package model

import (
	"image"
	"strings"
	"testing"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/completions"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/workspace"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

// newHelpActionsUI builds a large, non-compact chat UI with an active
// session so every short-help hint is visible and actionable.
func newHelpActionsUI(t *testing.T) *UI {
	t.Helper()
	u := newFrameTestUI(t)
	u.width, u.height = 500, 45
	u.header = newHeader(u.com)
	u.session = &session.Session{ID: "s1", Title: "Help actions"}
	u.completions = completions.New(
		u.com.Styles.Completions.Normal,
		u.com.Styles.Completions.Focused,
		u.com.Styles.Completions.Hovered,
		u.com.Styles.Completions.Match,
	)
	u.focus = uiFocusMain
	u.updateLayoutAndSize()
	return u
}

// newCompactHelpActionsUI builds a compact UI wide enough to paint every
// short-help hint, including the ctrl+d details hint.
func newCompactHelpActionsUI(t *testing.T) *UI {
	t.Helper()
	u := newHelpActionsUI(t)
	u.width, u.height = 360, 25
	u.updateLayoutAndSize()
	return u
}

// helpActionSegment draws u and returns the painted short-help segment with
// the given description.
func helpActionSegment(t *testing.T, u *UI, desc string) helpSegment {
	t.Helper()
	u.View()
	for _, seg := range u.status.helpSegments {
		if seg.binding.Help().Desc == desc {
			return seg
		}
	}
	require.FailNowf(t, "short-help segment not found",
		"desc=%q line=%q", desc,
		chromeContentLine(u.View().Content, u.status.HelpArea().Min.Y))
	return helpSegment{}
}

// clickHelpAction clicks the center of a painted short-help segment and
// returns the resulting command.
func clickHelpAction(t *testing.T, u *UI, seg helpSegment) tea.Cmd {
	t.Helper()
	area := u.status.HelpArea()
	require.False(t, area.Empty(), "help hints must publish a pointer target")
	pt := image.Pt((seg.start+seg.end)/2, area.Min.Y)
	require.True(t, image.Pt(pt.X, pt.Y).In(area), "segment click must be inside the help area")
	_, cmd := u.Update(tea.MouseClickMsg(tea.Mouse{
		X:      pt.X,
		Y:      pt.Y,
		Button: tea.MouseLeft,
	}))
	return cmd
}

func helpDescs(binds []key.Binding) []string {
	descs := make([]string, 0, len(binds))
	for _, b := range binds {
		descs = append(descs, b.Help().Desc)
	}
	return descs
}

func helpDescIndex(t *testing.T, binds []key.Binding, desc string) int {
	t.Helper()
	for i, b := range binds {
		if b.Help().Desc == desc {
			return i
		}
	}
	require.FailNowf(t, "short-help binding not found", "desc=%q descs=%v", desc, helpDescs(binds))
	return -1
}

func requireQuitHelpLast(t *testing.T, u *UI, binds []key.Binding) {
	t.Helper()
	require.GreaterOrEqual(t, len(binds), 2)
	require.Equal(t, u.keyMap.Quit.Keys(), binds[len(binds)-2].Keys(), "quit must be second to last")
	require.Equal(t, u.keyMap.Help.Keys(), binds[len(binds)-1].Keys(), "help must be last")
}

func TestEveryShortHelpBindingHasClickableSegment(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		setup func(t *testing.T) *UI
	}{
		{
			name: "main",
			setup: func(t *testing.T) *UI {
				return newHelpActionsUI(t)
			},
		},
		{
			name: "main compact",
			setup: func(t *testing.T) *UI {
				return newCompactHelpActionsUI(t)
			},
		},
		{
			name: "main busy",
			setup: func(t *testing.T) *UI {
				u := newHelpActionsUI(t)
				u.agentBusyCache.set(true)
				u.agentReady = true
				return u
			},
		},
		{
			name: "editor",
			setup: func(t *testing.T) *UI {
				u := newHelpActionsUI(t)
				u.focus = uiFocusEditor
				u.textarea.Focus()
				return u
			},
		},
		{
			name: "sidebar",
			setup: func(t *testing.T) *UI {
				u := newHelpActionsUI(t)
				u.focus = uiFocusSidebar
				u.sidebarScrollable = true
				return u
			},
		},
		{
			name: "landing",
			setup: func(t *testing.T) *UI {
				u := newHelpActionsUI(t)
				u.state = uiLanding
				u.focus = uiFocusEditor
				return u
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			u := tc.setup(t)
			u.View()

			binds := u.ShortHelp()
			var enabled []key.Binding
			for _, b := range binds {
				if b.Enabled() {
					enabled = append(enabled, b)
				}
			}
			require.Len(t, u.status.helpSegments, len(enabled),
				"every enabled short-help binding must render a clickable segment (bindings=%v)",
				helpDescs(binds))

			area := u.status.HelpArea()
			require.False(t, area.Empty())
			for i, b := range enabled {
				seg := u.status.helpSegments[i]
				require.True(t, seg.binding.Enabled())
				require.Equal(t, b.Keys(), seg.binding.Keys())
				require.Equal(t, b.Help(), seg.binding.Help())

				pt := image.Pt((seg.start+seg.end)/2, area.Min.Y)
				got, ok := u.status.HelpBindingAt(pt.X, pt.Y)
				require.True(t, ok, "HelpBindingAt must find %q", b.Help().Desc)
				require.Equal(t, b.Keys(), got.Keys())
				require.Equal(t, b.Help(), got.Help())

				msg, ok := keyPressMsgFromBinding(seg.binding)
				require.True(t, ok, "hint %q keys %v must synthesize a key press", b.Help().Desc, b.Keys())
				require.True(t, key.Matches(msg, seg.binding),
					"hint %q synthesized %q which must match its keys %v", b.Help().Desc, msg.String(), b.Keys())
			}
		})
	}
}

func TestKeyPressMsgFromString(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		key        string
		wantCode   rune
		wantString string
	}{
		{"tab", "tab", tea.KeyTab, "tab"},
		{"shift tab", "shift+tab", tea.KeyTab, "shift+tab"},
		{"enter", "enter", tea.KeyEnter, "enter"},
		{"shift enter", "shift+enter", tea.KeyEnter, "shift+enter"},
		{"esc", "esc", tea.KeyEscape, "esc"},
		{"alt esc", "alt+esc", tea.KeyEscape, "alt+esc"},
		{"up", "up", tea.KeyUp, "up"},
		{"down", "down", tea.KeyDown, "down"},
		{"left", "left", tea.KeyLeft, "left"},
		{"right", "right", tea.KeyRight, "right"},
		{"pgup", "pgup", tea.KeyPgUp, "pgup"},
		{"pageup alias", "pageup", tea.KeyPgUp, "pgup"},
		{"pgdown", "pgdown", tea.KeyPgDown, "pgdown"},
		{"pagedown alias", "pagedown", tea.KeyPgDown, "pgdown"},
		{"home", "home", tea.KeyHome, "home"},
		{"end", "end", tea.KeyEnd, "end"},
		{"ctrl shift p", "ctrl+shift+p", 'p', "ctrl+shift+p"},
		{"alt p", "alt+p", 'p', "alt+p"},
		{"ctrl m", "ctrl+m", 'm', "ctrl+m"},
		{"ctrl end", "ctrl+end", tea.KeyEnd, "ctrl+end"},
		{"printable", "c", 'c', "c"},
		{"shifted printable", "C", 'C', "C"},
		{"slash", "/", '/', "/"},
		{"at", "@", '@', "@"},
		{"space name", "space", tea.KeySpace, "space"},
		{"ctrl space", "ctrl+space", tea.KeySpace, "ctrl+space"},
		{"ctrl t", "ctrl+t", 't', "ctrl+t"},
		{"shift up", "shift+up", tea.KeyUp, "shift+up"},
		{"shift left", "shift+left", tea.KeyLeft, "shift+left"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			msg, ok := keyPressMsgFromString(tc.key)
			require.True(t, ok, "key %q must parse", tc.key)
			require.Equal(t, tc.wantCode, msg.Code)
			require.Equal(t, tc.wantString, msg.String())
		})
	}

	// A literal space is unusual but must still match a binding using " ".
	space, ok := keyPressMsgFromString(" ")
	require.True(t, ok)
	require.Equal(t, " ", space.String())
	require.True(t, key.Matches(space, key.NewBinding(key.WithKeys(" "))))

	for _, bad := range []string{"", "ctrl+", "shift++", "ctrl+bogus"} {
		_, ok := keyPressMsgFromString(bad)
		require.False(t, ok, "unparseable key %q must report false", bad)
	}
}

func TestShortHelpOrderingByFocus(t *testing.T) {
	t.Parallel()

	t.Run("main prioritizes message actions", func(t *testing.T) {
		t.Parallel()
		u := newHelpActionsUI(t)
		binds := u.ShortHelp()
		requireQuitHelpLast(t, u, binds)
		require.Equal(t, "focus editor", binds[0].Help().Desc, "tab must come first")

		copyIdx := helpDescIndex(t, binds, "copy")
		scrollIdx := helpDescIndex(t, binds, "scroll")
		scrollItemIdx := helpDescIndex(t, binds, "scroll one item")
		pageUpIdx := helpDescIndex(t, binds, "page up")
		pageDownIdx := helpDescIndex(t, binds, "page down")
		messagesIdx := helpDescIndex(t, binds, "messages")
		expandIdx := helpDescIndex(t, binds, "expand")
		actionsIdx := helpDescIndex(t, binds, "actions")
		modeIdx := helpDescIndex(t, binds, "mode")
		commandsIdx := helpDescIndex(t, binds, "commands")
		modelsIdx := helpDescIndex(t, binds, "models")
		sidebarIdx := helpDescIndex(t, binds, "toggle sidebar")

		require.Less(t, copyIdx, scrollIdx, "copy must precede navigation")
		require.Less(t, scrollIdx, scrollItemIdx)
		require.Less(t, scrollItemIdx, pageUpIdx)
		require.Less(t, pageUpIdx, pageDownIdx)
		require.Less(t, pageDownIdx, messagesIdx)
		require.Less(t, messagesIdx, expandIdx)
		require.Less(t, expandIdx, actionsIdx)
		require.Less(t, actionsIdx, modeIdx, "mode switch belongs after message actions")
		require.Less(t, actionsIdx, commandsIdx, "commands belong after message actions")
		require.Less(t, actionsIdx, modelsIdx, "models belong after message actions")
		require.Less(t, modeIdx, commandsIdx)
		require.Less(t, commandsIdx, modelsIdx)
		require.Less(t, modelsIdx, sidebarIdx)
	})

	t.Run("main compact keeps details after shared controls", func(t *testing.T) {
		t.Parallel()
		u := newCompactHelpActionsUI(t)
		require.True(t, u.isCompact)
		binds := u.ShortHelp()
		requireQuitHelpLast(t, u, binds)
		require.Equal(t, "focus editor", binds[0].Help().Desc)
		commandsIdx := helpDescIndex(t, binds, "commands")
		modelsIdx := helpDescIndex(t, binds, "models")
		detailsIdx := helpDescIndex(t, binds, "toggle details")
		require.Less(t, commandsIdx, modelsIdx)
		require.Less(t, modelsIdx, detailsIdx)
	})

	t.Run("sidebar prioritizes navigation", func(t *testing.T) {
		t.Parallel()
		u := newHelpActionsUI(t)
		u.focus = uiFocusSidebar
		binds := u.ShortHelp()
		requireQuitHelpLast(t, u, binds)
		require.Equal(t, "focus editor", binds[0].Help().Desc)
		scrollIdx := helpDescIndex(t, binds, "scroll")
		focusChatIdx := helpDescIndex(t, binds, "focus chat")
		commandsIdx := helpDescIndex(t, binds, "commands")
		modelsIdx := helpDescIndex(t, binds, "models")
		require.Less(t, 0, scrollIdx)
		require.Less(t, scrollIdx, focusChatIdx)
		require.Less(t, focusChatIdx, commandsIdx)
		require.Less(t, commandsIdx, modelsIdx)
	})

	t.Run("editor prioritizes newline and shared controls", func(t *testing.T) {
		t.Parallel()
		u := newHelpActionsUI(t)
		u.focus = uiFocusEditor
		binds := u.ShortHelp()
		requireQuitHelpLast(t, u, binds)
		require.Equal(t, "focus chat", binds[0].Help().Desc)
		newlineIdx := helpDescIndex(t, binds, "newline")
		commandsIdx := helpDescIndex(t, binds, "commands")
		modelsIdx := helpDescIndex(t, binds, "models")
		modeIdx := helpDescIndex(t, binds, "mode")
		require.Less(t, 0, newlineIdx)
		require.Less(t, newlineIdx, commandsIdx)
		require.Less(t, commandsIdx, modelsIdx)
		require.Less(t, modelsIdx, modeIdx)
	})

	t.Run("landing keeps quit and help last", func(t *testing.T) {
		t.Parallel()
		u := newHelpActionsUI(t)
		u.state = uiLanding
		u.focus = uiFocusEditor
		binds := u.ShortHelp()
		requireQuitHelpLast(t, u, binds)
		require.Equal(t, u.keyMap.Tab.Keys(), binds[0].Keys())
		newlineIdx := helpDescIndex(t, binds, "newline")
		commandsIdx := helpDescIndex(t, binds, "commands")
		modelsIdx := helpDescIndex(t, binds, "models")
		require.Less(t, newlineIdx, commandsIdx)
		require.Less(t, commandsIdx, modelsIdx)
	})

	t.Run("busy cancel stays first with queued label", func(t *testing.T) {
		t.Parallel()
		u := newHelpActionsUI(t)
		u.agentBusyCache.set(true)
		u.promptQueue.SetFetched([]string{"queued prompt"})
		binds := u.ShortHelp()
		requireQuitHelpLast(t, u, binds)
		require.Equal(t, u.keyMap.Chat.Cancel.Keys(), binds[0].Keys())
		require.Equal(t, "clear queue", binds[0].Help().Desc)

		u.isCanceling = true
		binds = u.ShortHelp()
		require.Equal(t, "press again to cancel", binds[0].Help().Desc)
	})
}

func TestStatusHelpClickTabTogglesFocus(t *testing.T) {
	t.Parallel()

	u := newHelpActionsUI(t)
	u.chat.Focus()
	selected := u.chat.Selected()
	seg := helpActionSegment(t, u, "focus editor")
	require.Equal(t, u.keyMap.Tab.Keys(), seg.binding.Keys())
	clickHelpAction(t, u, seg)
	require.Equal(t, uiFocusEditor, u.focus)
	require.True(t, u.textarea.Focused())
	require.False(t, u.chat.Focused())
	require.Equal(t, selected, u.chat.Selected(), "the hint click must not click through to the chat")

	seg = helpActionSegment(t, u, "focus chat")
	clickHelpAction(t, u, seg)
	require.Equal(t, uiFocusMain, u.focus)
	require.True(t, u.chat.Focused())

	// Tab from the sidebar returns to the editor.
	sidebar := newHelpActionsUI(t)
	sidebar.focus = uiFocusSidebar
	seg = helpActionSegment(t, sidebar, "focus editor")
	clickHelpAction(t, sidebar, seg)
	require.Equal(t, uiFocusEditor, sidebar.focus)
	require.True(t, sidebar.textarea.Focused())
}

func TestStatusHelpClickCopyRuns(t *testing.T) {
	t.Parallel()

	u := newHelpActionsUI(t)
	u.chat.SetMessages(blockTestUser(u.com.Styles, "user-1", "copy me"))
	u.chat.ScrollToTop()
	u.chat.SetSelected(0)
	u.chat.Focus()
	u.updateLayoutAndSize()

	seg := helpActionSegment(t, u, "copy")
	require.Equal(t, u.keyMap.Chat.Copy.Keys(), seg.binding.Keys())
	cmd := clickHelpAction(t, u, seg)
	require.NotNil(t, cmd, "clicking copy must run the chat copy shortcut")
	require.Equal(t, uiFocusMain, u.focus)
	require.Equal(t, 0, u.chat.Selected())
	require.False(t, u.chat.HasHighlight())
	require.False(t, u.dialog.HasDialogs())
}

func TestStatusHelpClickNavigationMatchesKey(t *testing.T) {
	t.Parallel()

	setup := func(t *testing.T) *UI {
		t.Helper()
		u := newHelpActionsUI(t)
		u.chat.ScrollToTop()
		u.chat.ScrollBy(20)
		u.chat.SetSelected(25)
		u.updateLayoutAndSize()
		return u
	}

	clicked := setup(t)
	seg := helpActionSegment(t, clicked, "scroll")
	require.Equal(t, clicked.keyMap.Chat.UpDown.Keys(), seg.binding.Keys())
	clickHelpAction(t, clicked, seg)
	offsetBeforeKey := clicked.chat.Offset()

	pressed := setup(t)
	pressed.handleKeyPressMsg(tea.KeyPressMsg{Code: tea.KeyUp})
	require.Equal(t, offsetBeforeKey, pressed.chat.Offset(),
		"clicking scroll must move the chat like pressing its key")
	require.Less(t, offsetBeforeKey, 20)

	pageClicked := setup(t)
	seg = helpActionSegment(t, pageClicked, "page down")
	require.Equal(t, []string{"pgdown", " ", "f"}, seg.binding.Keys())
	clickHelpAction(t, pageClicked, seg)
	pageOffset := pageClicked.chat.Offset()

	pagePressed := setup(t)
	pagePressed.handleKeyPressMsg(tea.KeyPressMsg{Code: tea.KeyPgDown})
	require.Equal(t, pageOffset, pagePressed.chat.Offset(),
		"clicking page down must move the chat like pressing its key")
}

func TestStatusHelpClickCommandsAndModels(t *testing.T) {
	t.Parallel()

	t.Run("commands from editor", func(t *testing.T) {
		t.Parallel()
		u := newHelpActionsUI(t)
		u.focus = uiFocusEditor
		u.textarea.Focus()
		u.textarea.SetValue("")
		u.updateLayoutAndSize()
		seg := helpActionSegment(t, u, "commands")
		clickHelpAction(t, u, seg)
		require.True(t, u.dialog.ContainsDialog(dialog.CommandsID),
			"clicking the editor commands hint must open the command palette")
		require.False(t, u.status.ShowingAll())
	})

	t.Run("commands from main", func(t *testing.T) {
		t.Parallel()
		u := newHelpActionsUI(t)
		seg := helpActionSegment(t, u, "commands")
		clickHelpAction(t, u, seg)
		require.True(t, u.dialog.ContainsDialog(dialog.CommandsID))
	})

	t.Run("models from editor", func(t *testing.T) {
		t.Parallel()
		u := newHelpActionsUI(t)
		u.com.Workspace = &configHostWorkspace{
			testWorkspace: testWorkspace{cfg: &config.Config{}},
			options: []workspace.ConfigOption{{
				ID:       "model",
				Name:     "Model",
				Category: "model",
				Current:  "agent/model-b",
				Values: []workspace.ConfigOptionValue{
					{Value: "agent/model-a", Label: "Agent Model A"},
					{Value: "agent/model-b", Label: "Agent Model B"},
				},
			}},
		}
		u.focus = uiFocusEditor
		u.textarea.Focus()
		u.updateLayoutAndSize()
		seg := helpActionSegment(t, u, "models")
		clickHelpAction(t, u, seg)
		require.True(t, u.dialog.ContainsDialog(dialog.ModelsID),
			"clicking the models hint must open the model picker")
	})
}

func TestStatusHelpClickCancelArmsAndCancels(t *testing.T) {
	t.Parallel()

	ws := &countingWorkspace{ready: true}
	u := newHelpActionsUI(t)
	u.com.Workspace = ws
	u.agentBusyCache.set(true)
	u.agentReady = true
	u.focus = uiFocusMain
	u.updateLayoutAndSize()

	seg := helpActionSegment(t, u, "cancel")
	require.Equal(t, u.keyMap.Chat.Cancel.Keys(), seg.binding.Keys())
	cmd := clickHelpAction(t, u, seg)
	require.True(t, u.isCanceling, "first click on cancel must arm cancellation")
	require.NotNil(t, cmd, "arming cancellation must schedule the cancel timer")
	require.Zero(t, ws.cancelCalls, "arming must not cancel yet")

	seg = helpActionSegment(t, u, "press again to cancel")
	clickHelpAction(t, u, seg)
	require.False(t, u.isCanceling, "second click must cancel and disarm")
	require.Equal(t, 1, ws.cancelCalls, "second click must send the cancel request")
}

func TestStatusHelpClickHelpQuitDetailsAndSidebar(t *testing.T) {
	t.Parallel()

	t.Run("help dialog", func(t *testing.T) {
		t.Parallel()
		u := newHelpActionsUI(t)
		seg := helpActionSegment(t, u, "more")
		require.Equal(t, u.keyMap.Help.Keys(), seg.binding.Keys())
		clickHelpAction(t, u, seg)
		require.True(t, u.dialog.ContainsDialog(dialog.HelpID))
		require.False(t, u.status.ShowingAll())
	})

	t.Run("quit dialog", func(t *testing.T) {
		t.Parallel()
		u := newHelpActionsUI(t)
		seg := helpActionSegment(t, u, "quit")
		require.Equal(t, u.keyMap.Quit.Keys(), seg.binding.Keys())
		clickHelpAction(t, u, seg)
		require.True(t, u.dialog.ContainsDialog(dialog.QuitID),
			"clicking quit must open the quit confirmation dialog")
	})

	t.Run("compact details", func(t *testing.T) {
		t.Parallel()
		u := newCompactHelpActionsUI(t)
		require.True(t, u.isCompact)
		seg := helpActionSegment(t, u, "toggle details")
		require.Equal(t, u.keyMap.Chat.Details.Keys(), seg.binding.Keys())
		clickHelpAction(t, u, seg)
		require.True(t, u.detailsOpen)
		require.False(t, u.status.ShowingAll())
	})

	t.Run("sidebar toggle", func(t *testing.T) {
		t.Parallel()
		u := newHelpActionsUI(t)
		ws := u.com.Workspace.(*testWorkspace)
		seg := helpActionSegment(t, u, "toggle sidebar")
		require.Equal(t, u.keyMap.Chat.ToggleSidebar.Keys(), seg.binding.Keys())
		clickHelpAction(t, u, seg)
		require.True(t, u.forceCompactMode)
		require.True(t, u.isCompact)
		require.Equal(t, []bool{true}, ws.compactCalls)

		seg = helpActionSegment(t, u, "toggle sidebar")
		clickHelpAction(t, u, seg)
		require.False(t, u.forceCompactMode)
		require.False(t, u.isCompact)
		require.Equal(t, []bool{true, false}, ws.compactCalls)
	})

	t.Run("editor newline", func(t *testing.T) {
		t.Parallel()
		u := newHelpActionsUI(t)
		u.focus = uiFocusEditor
		u.textarea.Focus()
		u.textarea.SetValue("hello")
		u.textarea.MoveToEnd()
		u.updateLayoutAndSize()
		seg := helpActionSegment(t, u, "newline")
		require.Equal(t, u.keyMap.Editor.Newline.Keys(), seg.binding.Keys())
		clickHelpAction(t, u, seg)
		require.Equal(t, "hello\n", u.textarea.Value(),
			"clicking newline must insert a newline like pressing its key")
		require.Equal(t, uiFocusEditor, u.focus)
	})
}

func TestStatusHelpClickSidebarNavigation(t *testing.T) {
	t.Parallel()

	u := newHelpActionsUI(t)
	u.focus = uiFocusSidebar
	u.sidebarScrollable = true
	u.sidebarOffset = 8
	for i := range 80 {
		u.sessionFiles = append(u.sessionFiles, SessionFile{
			Path:      "/tmp/crush-test/file.go",
			Additions: i + 1,
		})
	}
	u.updateLayoutAndSize()

	seg := helpActionSegment(t, u, "scroll")
	clickHelpAction(t, u, seg)
	require.Equal(t, 4, u.sidebarOffset, "clicking scroll must move the sidebar like the up key")

	seg = helpActionSegment(t, u, "focus chat")
	clickHelpAction(t, u, seg)
	require.Equal(t, uiFocusMain, u.focus)
	require.True(t, u.chat.Focused())
}

func TestStatusHelpClickSeparatorDoesNotClickThrough(t *testing.T) {
	t.Parallel()

	u := newHelpActionsUI(t)
	u.focus = uiFocusEditor
	u.textarea.Focus()
	u.textarea.SetValue("draft")
	u.updateLayoutAndSize()
	u.View()

	content := u.View().Content
	plain := ansi.Strip(content)
	require.NotContains(t, plain, "\x1b", "rendered help must not contain raw ANSI")
	require.NotContains(t, plain, "[38;2", "rendered help must not leak SGR fragments")
	require.Empty(t, sgrLiteralPattern.FindAllString(plain, -1))

	require.GreaterOrEqual(t, len(u.status.helpSegments), 2)
	first := u.status.helpSegments[0]
	second := u.status.helpSegments[1]
	require.Less(t, first.end, second.start, "neighbouring hints have a separator column")

	focusBefore := u.focus
	selectedBefore := u.chat.Selected()
	valueBefore := u.textarea.Value()
	dialogsBefore := u.dialog.HasDialogs()
	point := image.Pt(first.end, u.status.HelpArea().Min.Y)
	_, ok := u.status.HelpBindingAt(point.X, point.Y)
	require.False(t, ok, "a separator cell is not a hint")

	u.Update(tea.MouseClickMsg(tea.Mouse{X: point.X, Y: point.Y, Button: tea.MouseLeft}))
	require.Equal(t, focusBefore, u.focus, "separator click must not move focus")
	require.Equal(t, selectedBefore, u.chat.Selected(), "separator click must not reach the chat")
	require.Equal(t, valueBefore, u.textarea.Value(), "separator click must not reach the editor")
	require.Equal(t, dialogsBefore, u.dialog.HasDialogs())
	require.False(t, u.chat.HasHighlight())
	require.False(t, u.status.ShowingAll())
}

func TestStatusHelpClickBlockedByOpenDialog(t *testing.T) {
	t.Parallel()

	u := newHelpActionsUI(t)
	u.View()
	seg := helpActionSegment(t, u, "quit")
	area := u.status.HelpArea()
	pt := image.Pt((seg.start+seg.end)/2, area.Min.Y)

	// Open a dialog and draw the frame so its opaque region is registered.
	u.openHelpDialog()
	u.View()
	u.Update(tea.MouseClickMsg(tea.Mouse{X: pt.X, Y: pt.Y, Button: tea.MouseLeft}))
	require.False(t, u.dialog.ContainsDialog(dialog.QuitID),
		"a click on the status bar behind a dialog must not reach it")
	require.False(t, u.status.ShowingAll())
}

func TestStatusHelpClickFallsBackForUnparseableBindings(t *testing.T) {
	t.Parallel()

	t.Run("help falls back to its dialog", func(t *testing.T) {
		t.Parallel()
		u := newHelpActionsUI(t)
		u.keyMap.Help = key.NewBinding(
			key.WithKeys("ctrl+bogus"),
			key.WithHelp("ctrl+bogus", "more"),
		)
		seg := helpActionSegment(t, u, "more")
		_, ok := keyPressMsgFromBinding(seg.binding)
		require.False(t, ok, "the test binding must be unparseable")
		clickHelpAction(t, u, seg)
		require.True(t, u.dialog.ContainsDialog(dialog.HelpID))
	})

	t.Run("details falls back to its toggle", func(t *testing.T) {
		t.Parallel()
		u := newCompactHelpActionsUI(t)
		u.keyMap.Chat.Details = key.NewBinding(
			key.WithKeys("ctrl+bogus"),
			key.WithHelp("ctrl+bogus", "toggle details"),
		)
		seg := helpActionSegment(t, u, "toggle details")
		_, ok := keyPressMsgFromBinding(seg.binding)
		require.False(t, ok, "the test binding must be unparseable")
		clickHelpAction(t, u, seg)
		require.True(t, u.detailsOpen)
	})

	t.Run("other unparseable bindings are a safe no-op", func(t *testing.T) {
		t.Parallel()
		u := newHelpActionsUI(t)
		u.keyMap.Models = key.NewBinding(
			key.WithKeys("ctrl+bogus"),
			key.WithHelp("ctrl+bogus", "models"),
		)
		seg := helpActionSegment(t, u, "models")
		_, ok := keyPressMsgFromBinding(seg.binding)
		require.False(t, ok, "the test binding must be unparseable")
		clickHelpAction(t, u, seg)
		require.False(t, u.dialog.HasDialogs())
		require.False(t, u.status.ShowingAll())
	})
}

func TestStatusHelpFullBarStillOpensHelp(t *testing.T) {
	t.Parallel()

	u := newHelpActionsUI(t)
	u.status.ToggleHelp()
	u.View()
	require.True(t, u.status.ShowingAll())
	area := u.status.HelpArea()
	require.False(t, area.Empty())

	_, ok := u.status.HelpBindingAt(area.Min.X, area.Min.Y)
	require.False(t, ok, "full help keeps its whole-bar behavior without per-hint bindings")
	u.Update(tea.MouseClickMsg(tea.Mouse{X: area.Min.X, Y: area.Min.Y, Button: tea.MouseLeft}))
	require.True(t, u.dialog.ContainsDialog(dialog.HelpID))
	require.True(t, u.status.ShowingAll(), "full help stays expanded while its dialog opens")

	plain := ansi.Strip(strings.TrimSpace(u.View().Content))
	require.NotContains(t, plain, "[38;2")
}
