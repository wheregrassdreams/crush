package dialog

import (
	"os"
	"path/filepath"
	"sort"
	"strings"

	"charm.land/bubbles/v2/filepicker"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/ui/list"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/x/ansi"
)

// filePickerEntry is the immutable description of one file picker row. It
// is built off the UI goroutine by [readFilePickerDir] so the dialog never
// stats a path while painting or handling a message.
type filePickerEntry struct {
	name       string
	path       string
	isDir      bool
	isSymlink  bool
	linkTarget string
}

// readFilePickerDir lists dir the way the picker always has: hidden entries
// skipped, directories first, then names. The returned entries are plain
// values so no [os.File] handle outlives the command.
func readFilePickerDir(dir string) ([]filePickerEntry, error) {
	dirents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	sort.Slice(dirents, func(i, j int) bool {
		if dirents[i].IsDir() == dirents[j].IsDir() {
			return dirents[i].Name() < dirents[j].Name()
		}
		return dirents[i].IsDir()
	})

	entries := make([]filePickerEntry, 0, len(dirents))
	for _, dirent := range dirents {
		if hidden, _ := filepicker.IsHidden(dirent.Name()); hidden {
			continue
		}
		entry := filePickerEntry{
			name:  dirent.Name(),
			path:  filepath.Join(dir, dirent.Name()),
			isDir: dirent.IsDir(),
		}
		// A symlink is shown with its target, and a link to a directory
		// navigates like the directory it points at.
		if info, err := dirent.Info(); err == nil && info.Mode()&os.ModeSymlink != 0 {
			entry.isSymlink = true
			if target, err := filepath.EvalSymlinks(entry.path); err == nil {
				entry.linkTarget = target
				if info, err := os.Stat(target); err == nil && info.IsDir() {
					entry.isDir = true
				}
			}
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

// FileItem is one row of the file picker: a file or a directory.
type FileItem struct {
	*list.Versioned
	t *styles.Styles

	name       string
	path       string
	isDir      bool
	isSymlink  bool
	linkTarget string
	// selectable is false for a file the picker cannot accept, e.g. a
	// non-image when attaching images. Directories are always selectable
	// so they can be entered.
	selectable bool

	focused bool
	hovered bool
}

var (
	_ list.Item      = (*FileItem)(nil)
	_ list.Focusable = (*FileItem)(nil)
	_ list.Hoverable = (*FileItem)(nil)
)

// SetFocused implements [list.Focusable].
func (i *FileItem) SetFocused(focused bool) {
	if i.focused == focused {
		return
	}
	i.focused = focused
	i.Bump()
}

// SetHovered implements [list.Hoverable].
func (i *FileItem) SetHovered(hovered bool) {
	if i.hovered == hovered {
		return
	}
	i.hovered = hovered
	i.Bump()
}

// Render implements [list.Item]. The row is padded to the full list width so
// the selected row's background spans the whole line.
func (i *FileItem) Render(width int) string {
	style := i.t.FilePicker.File
	switch {
	case i.isDir:
		style = i.t.FilePicker.Directory
	case i.isSymlink:
		style = i.t.FilePicker.Symlink
	case !i.selectable:
		style = i.t.FilePicker.DisabledFile
	}
	switch {
	case i.focused:
		style = i.t.FilePicker.Selected
	case i.hovered:
		style = i.t.Dialog.HoveredItem
	}

	lineWidth := max(0, width-style.GetHorizontalFrameSize())
	label := " " + i.name
	if i.isSymlink && i.linkTarget != "" {
		label += " → " + i.linkTarget
	}
	label = ansi.Truncate(label, lineWidth, "…")
	if gap := lineWidth - lipgloss.Width(label); gap > 0 {
		label += strings.Repeat(" ", gap)
	}
	return style.Render(label)
}
