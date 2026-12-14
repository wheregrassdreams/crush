package dialog

import (
	"fmt"
	"image"
	"os"
	"path/filepath"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/crush/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stretchr/testify/require"
)

// filePickerWorkspace gives the picker a working directory without pulling
// in a full workspace implementation.
type filePickerWorkspace struct {
	workspace.Workspace
	dir string
}

func (w *filePickerWorkspace) WorkingDir() string { return w.dir }

// newTestFilePicker builds a picker over dir and loads its first listing the
// way the UI would: by running the init command and feeding it back.
func newTestFilePicker(t *testing.T, dir string) *FilePicker {
	t.Helper()
	sty := styles.CharmtonePantera()
	f, cmd := NewFilePicker(&common.Common{
		Workspace: &filePickerWorkspace{dir: dir},
		Styles:    &sty,
	})
	require.NotNil(t, cmd, "the picker lists its working directory on open")
	f.HandleMsg(cmd())
	return f
}

// drawFilePicker paints the picker at the standard test size.
func drawFilePicker(f *FilePicker) {
	f.Draw(uv.NewScreenBuffer(100, 40), image.Rect(0, 0, 100, 40))
}

// filePickerRowPoint returns the screen cell in the middle of a row.
func filePickerRowPoint(t *testing.T, f *FilePicker, index int) image.Point {
	t.Helper()
	require.False(t, f.listArea.Empty(), "the file list must have been laid out")
	for y := 0; y < f.list.Height(); y++ {
		if got, _ := f.list.ItemIndexAtPosition(1, y); got == index {
			return image.Pt(f.listArea.Min.X+1, f.listArea.Min.Y+y)
		}
	}
	require.FailNowf(t, "row not visible", "index %d", index)
	return image.Point{}
}

func clickFilePicker(f *FilePicker, p image.Point) Action {
	return f.HandleMsg(tea.MouseClickMsg(tea.Mouse{X: p.X, Y: p.Y, Button: tea.MouseLeft}))
}

// manyImageDir creates a directory with count images, enough to overflow
// the picker viewport.
func manyImageDir(t *testing.T, count int) string {
	t.Helper()
	dir := t.TempDir()
	for i := range count {
		name := fmt.Sprintf("%02d.png", i)
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644))
	}
	return dir
}

// twoImageDir creates a directory holding a.png and b.png.
func twoImageDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"a.png", "b.png"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("not an image"), 0o644))
	}
	return dir
}

func TestFilePickerMouseHoverHighlightsRow(t *testing.T) {
	t.Parallel()

	f := newTestFilePicker(t, twoImageDir(t))
	drawFilePicker(f)
	require.True(t, f.HandlesHover(), "rows must request motion events")

	item := f.list.ItemAt(1).(*FileItem)
	before := item.Render(f.list.Width())

	point := filePickerRowPoint(t, f, 1)
	require.Nil(t, f.HandleMsg(tea.MouseMotionMsg(tea.Mouse{X: point.X, Y: point.Y})))
	require.Same(t, item, f.list.HoverItem(), "the row under the pointer is the hover target")
	require.Equal(t, 0, f.list.Selected(), "hover must not move the selection")
	drawFilePicker(f)
	require.NotEqual(t, before, item.Render(f.list.Width()), "a hovered row renders highlighted")

	// Moving off the rows clears the highlight.
	f.HandleMsg(tea.MouseMotionMsg(tea.Mouse{X: f.listArea.Min.X, Y: f.listArea.Min.Y - 1}))
	require.Nil(t, f.list.HoverItem())
	drawFilePicker(f)
	require.Equal(t, before, item.Render(f.list.Width()))
}

func TestFilePickerMouseClickSelectsRow(t *testing.T) {
	t.Parallel()

	dir := twoImageDir(t)
	f := newTestFilePicker(t, dir)
	drawFilePicker(f)

	action := clickFilePicker(f, filePickerRowPoint(t, f, 1))
	_, confirmed := action.(ActionFilePickerSelected)
	require.False(t, confirmed, "a single click only selects")
	require.Equal(t, 1, f.list.Selected())
	require.Equal(t, filepath.Join(dir, "b.png"), f.highlightedPath())

	// Clicking outside the rows leaves the selection alone.
	selected := f.list.Selected()
	require.Nil(t, clickFilePicker(f, image.Pt(0, 0)))
	require.Equal(t, selected, f.list.Selected())
}

func TestFilePickerMouseDoubleClickConfirmsFile(t *testing.T) {
	t.Parallel()

	dir := twoImageDir(t)
	f := newTestFilePicker(t, dir)
	drawFilePicker(f)

	point := filePickerRowPoint(t, f, 1)
	clickFilePicker(f, point)
	action := clickFilePicker(f, point)
	selected, ok := action.(ActionFilePickerSelected)
	require.True(t, ok, "a double click confirms the file, got %T", action)
	require.Equal(t, filepath.Join(dir, "b.png"), selected.Path)
}

func TestFilePickerMouseDoubleClickOpensDirectory(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	sub := filepath.Join(dir, "sub")
	require.NoError(t, os.Mkdir(sub, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(sub, "inside.png"), []byte("x"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.png"), []byte("x"), 0o644))

	f := newTestFilePicker(t, dir)
	drawFilePicker(f)
	// Directories sort first.
	require.True(t, f.list.ItemAt(0).(*FileItem).isDir)

	point := filePickerRowPoint(t, f, 0)
	// A single click only selects a directory; it cannot be accepted, so it
	// must not navigate on the first click of a double click.
	require.Nil(t, clickFilePicker(f, point))
	require.Equal(t, dir, f.dir, "one click must not descend")

	action := clickFilePicker(f, point)
	require.IsType(t, ActionCmd{}, action)
	f.HandleMsg(action.(ActionCmd).Cmd())
	require.Equal(t, sub, f.dir)
	require.Equal(t, 1, f.list.Len())
	require.Equal(t, filepath.Join(sub, "inside.png"), f.highlightedPath())
}

func TestFilePickerMouseWheelScrollsWithoutMovingSelection(t *testing.T) {
	t.Parallel()

	dir := manyImageDir(t, 20)
	f := newTestFilePicker(t, dir)
	drawFilePicker(f)
	require.Zero(t, f.list.Offset())

	f.HandleMsg(common.CoalescedWheelMsg{
		Mouse:  tea.Mouse{X: f.listArea.Min.X + 1, Y: f.listArea.Min.Y + 1},
		DeltaY: 2,
	})
	require.Equal(t, 4, f.list.Offset(), "two wheel units must scroll four rows")
	require.Equal(t, 0, f.list.Selected(), "the wheel must not move the selection")
	require.Equal(t, filepath.Join(dir, "00.png"), f.highlightedPath())

	// Rendering must preserve the offset the wheel chose.
	drawFilePicker(f)
	require.Equal(t, 4, f.list.Offset())
}

func TestFilePickerMouseScrollbarClickDoesNotSelect(t *testing.T) {
	t.Parallel()

	dir := manyImageDir(t, 20)
	f := newTestFilePicker(t, dir)
	drawFilePicker(f)

	bar := f.scrollbar.ScrollbarRect(f.listArea)
	require.False(t, bar.Empty(), "a short viewport must paint a scrollbar")

	// Clicking the track below the thumb pages the list and never selects
	// the row that happens to be beside the bar.
	action := clickFilePicker(f, image.Pt(bar.Min.X, bar.Max.Y-1))
	require.Nil(t, action)
	require.Equal(t, 0, f.list.Selected(), "a scrollbar click must not select a row")
	require.NotZero(t, f.list.Offset(), "the track click pages the list")
}

func TestFilePickerMouseDisabledFileIsNotAccepted(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("x"), 0o644))
	f := newTestFilePicker(t, dir)
	drawFilePicker(f)
	require.False(t, f.list.ItemAt(0).(*FileItem).selectable)

	point := filePickerRowPoint(t, f, 0)
	require.Nil(t, clickFilePicker(f, point))
	require.Nil(t, clickFilePicker(f, point), "an unsupported file cannot be accepted")
	require.Equal(t, 0, f.list.Selected())
}

func TestFilePickerKeyboardSemanticsUnchanged(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	sub := filepath.Join(dir, "sub")
	require.NoError(t, os.Mkdir(sub, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.png"), []byte("x"), 0o644))

	f := newTestFilePicker(t, dir)
	drawFilePicker(f)

	// Down moves the selection to the file; enter accepts it.
	f.HandleMsg(tea.KeyPressMsg{Code: tea.KeyDown})
	require.Equal(t, 1, f.list.Selected())
	action := f.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	selected, ok := action.(ActionFilePickerSelected)
	require.True(t, ok, "enter accepts the highlighted file, got %T", action)
	require.Equal(t, filepath.Join(dir, "a.png"), selected.Path)

	// Enter on a directory descends into it.
	f.HandleMsg(tea.KeyPressMsg{Code: tea.KeyUp})
	require.Equal(t, 0, f.list.Selected())
	action = f.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.IsType(t, ActionCmd{}, action)
	f.HandleMsg(action.(ActionCmd).Cmd())
	require.Equal(t, sub, f.dir)

	// Backspace goes back up and restores the row the picker left from.
	action = f.HandleMsg(tea.KeyPressMsg{Code: tea.KeyBackspace})
	require.IsType(t, ActionCmd{}, action)
	f.HandleMsg(action.(ActionCmd).Cmd())
	require.Equal(t, dir, f.dir)
	require.Equal(t, 0, f.list.Selected())
}
