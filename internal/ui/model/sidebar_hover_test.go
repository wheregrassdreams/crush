package model

import (
	"image"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/attachments"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

// TestFileListHoverTint checks the hovered file row renders differently from
// the same row unhovered, on a full-width tint.
func TestFileListHoverTint(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	files := []SessionFile{
		{Path: "/tmp/a.go", Additions: 2},
		{Path: "/tmp/b.go", Deletions: 1},
	}
	plain := fileList(&sty, "/tmp", files, 30, 10)
	hovered := fileListWithHover(&sty, "/tmp", files, 30, 10, 1)

	require.NotEqual(t, plain, hovered, "hovered row must be styled differently")
	require.Equal(t, len(strings.Split(plain, "\n")), len(strings.Split(hovered, "\n")),
		"hover tint must not change the row count")
	trim := func(v string) string {
		lines := strings.Split(ansi.Strip(v), "\n")
		for i, line := range lines {
			lines[i] = strings.TrimRight(line, " ")
		}
		return strings.Join(lines, "\n")
	}
	require.Equal(t, trim(plain), trim(hovered),
		"hover must change styling only, not content or layout")
}

// TestSidebarFileHoverAndClick covers pointer motion over Modified Files
// rows and the click that opens the file in the external editor.
func TestSidebarFileHoverAndClick(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	u.dialog = dialog.NewOverlay()
	u.attachments = attachments.New(nil, attachments.Keymap{})
	u.mouseHover = true
	u.session = &session.Session{ID: "s1"}
	u.state = uiChat
	u.focus = uiFocusMain
	u.sessionFiles = []SessionFile{
		{Path: "/tmp/a.go"},
		{Path: "/tmp/b.go"},
	}
	u.layout.sidebar = image.Rect(0, 0, 40, 40)
	u.layout.main = image.Rect(40, 0, 120, 40)
	u.sidebarContentRect = image.Rect(0, 0, 40, 20)
	u.sidebarFileRows = []int{4, 5}

	// Motion over the second file row highlights it.
	u.Update(tea.MouseMotionMsg(tea.Mouse{X: 2, Y: 5}))
	require.Equal(t, 2, u.sidebarHoverFile)
	require.Empty(t, u.chat.HoverTargetID(), "chat hover must clear over the sidebar")

	// Motion off the rows clears it.
	u.Update(tea.MouseMotionMsg(tea.Mouse{X: 2, Y: 8}))
	require.Equal(t, 0, u.sidebarHoverFile)

	// A click on a file row returns the external-editor command without
	// changing keyboard focus.
	u.focus = uiFocusEditor
	_, cmd := u.Update(tea.MouseClickMsg(tea.Mouse{X: 2, Y: 5, Button: tea.MouseLeft}))
	require.NotNil(t, cmd, "clicking a file must launch the external editor")
	require.Equal(t, uiFocusEditor, u.focus, "keyboard focus must not move")

	// Clicking outside every row does nothing.
	_, cmd = u.Update(tea.MouseClickMsg(tea.Mouse{X: 2, Y: 10, Button: tea.MouseLeft}))
	require.Nil(t, cmd)
}
