package dialog

import (
	"fmt"
	"image"
	_ "image/jpeg" // register JPEG format
	_ "image/png"  // register PNG format
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"charm.land/bubbles/v2/filepicker"
	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/home"
	"github.com/charmbracelet/crush/internal/ui/common"
	fimage "github.com/charmbracelet/crush/internal/ui/image"
	"github.com/charmbracelet/crush/internal/ui/list"
	uv "github.com/charmbracelet/ultraviolet"
)

// FilePickerID is the identifier for the FilePicker dialog.
const FilePickerID = "filepicker"

// filePickerDoubleClickThreshold is how quickly a second click on the same
// row must follow the first to count as a double click.
const filePickerDoubleClickThreshold = 400 * time.Millisecond

// FilePicker is a dialog that allows users to select files or directories.
//
// The rows are drawn from a [list.List] so the dialog owns the geometry its
// pointer events hit-test: hover, click, double click and the wheel all read
// the rows published by the last Draw instead of re-deriving them. The
// picker has no filter input, so there is no text caret to place here.
type FilePicker struct {
	com *common.Common

	imgEnc                      fimage.Encoding
	imgPrevWidth, imgPrevHeight int
	cellSizeW, cellSizeH        int

	list   *list.List
	keyMap filepicker.KeyMap
	dir    string
	// dirStack holds the row to restore when going back up a directory.
	dirStack []int
	// pendingSelect is the row to select once the next directory listing
	// arrives; -1 selects the first row.
	pendingSelect int

	// previewKey identifies the image preview last requested, so a decode is
	// only scheduled when the highlighted file or its size changes.
	previewKey filePickerPreviewKey

	help            help.Model
	previewingImage bool // indicates if an image is being previewed
	isTmux          bool

	// listArea is the screen rectangle of the file rows, refreshed on every
	// Draw so pointer events hit-test the rows that are on screen.
	listArea  image.Rectangle
	scrollbar ListRegion

	// lastClickPath/lastClickAt detect a double click on the same row.
	lastClickPath string
	lastClickAt   time.Time

	km struct {
		Select,
		Down,
		Up,
		Forward,
		Backward,
		Navigate,
		Close key.Binding
	}
}

// filePickerPreviewKey identifies an image preview at a given size.
type filePickerPreviewKey struct {
	path          string
	width, height int
}

// filePickerDirMsg delivers the listing of one directory.
type filePickerDirMsg struct {
	dir     string
	entries []filePickerEntry
	err     error
}

// filePickerPreviewMsg reports that the highlighted image was uploaded to
// the terminal, so the next frame can draw it instead of the placeholder.
type filePickerPreviewMsg struct{ path string }

// CellSize returns the cell size used for image rendering.
func (f *FilePicker) CellSize() fimage.CellSize {
	return fimage.CellSize{
		Width:  f.cellSizeW,
		Height: f.cellSizeH,
	}
}

var (
	_ Dialog      = (*FilePicker)(nil)
	_ HoverDialog = (*FilePicker)(nil)
	_ help.KeyMap = (*FilePicker)(nil)
)

// NewFilePicker creates a new [FilePicker] dialog.
func NewFilePicker(com *common.Common) (*FilePicker, tea.Cmd) {
	f := new(FilePicker)
	f.com = com
	f.pendingSelect = -1

	help := help.New()
	help.Styles = com.Styles.DialogHelpStyles()

	f.help = help

	f.km.Select = key.NewBinding(
		key.WithKeys("enter"),
		key.WithHelp("enter", "accept"),
	)
	f.km.Down = key.NewBinding(
		key.WithKeys("down", "j"),
		key.WithHelp("down/j", "move down"),
	)
	f.km.Up = key.NewBinding(
		key.WithKeys("up", "k"),
		key.WithHelp("up/k", "move up"),
	)
	f.km.Forward = key.NewBinding(
		key.WithKeys("right", "l"),
		key.WithHelp("right/l", "move forward"),
	)
	f.km.Backward = key.NewBinding(
		key.WithKeys("left", "h"),
		key.WithHelp("left/h", "move backward"),
	)
	f.km.Navigate = key.NewBinding(
		key.WithKeys("right", "l", "left", "h", "up", "k", "down", "j"),
		key.WithHelp("↑↓←→", "navigate"),
	)
	f.km.Close = key.NewBinding(
		key.WithKeys("esc", "alt+esc"),
		key.WithHelp("esc", "close/exit"),
	)

	// Keyboard navigation keeps the file picker's own bindings (g/G, page
	// keys, enter to open or accept) so the pointer never invents a second
	// set of semantics.
	f.keyMap = filepicker.DefaultKeyMap()
	f.list = list.NewList()
	f.list.Focus()
	f.list.RegisterRenderCallback(list.FocusedRenderCallback(f.list))
	f.list.RegisterRenderCallback(list.HoverRenderCallback(f.list))
	f.dir = f.WorkingDir()

	return f, f.readDirCmd(f.dir)
}

// SetImageCapabilities sets the image capabilities for the [FilePicker].
func (f *FilePicker) SetImageCapabilities(caps *common.Capabilities) {
	if caps != nil {
		if caps.SupportsKittyGraphics() {
			f.imgEnc = fimage.EncodingKitty
		}
		f.cellSizeW, f.cellSizeH = caps.CellSize()
		_, f.isTmux = caps.Env.LookupEnv("TMUX")
	}
}

// WorkingDir returns the current working directory of the [FilePicker].
func (f *FilePicker) WorkingDir() string {
	wd := f.com.Workspace.WorkingDir()
	if len(wd) > 0 {
		return wd
	}

	cwd, err := os.Getwd()
	if err != nil {
		return home.Dir()
	}

	return cwd
}

// ShortHelp returns the short help key bindings for the [FilePicker] dialog.
func (f *FilePicker) ShortHelp() []key.Binding {
	return []key.Binding{
		f.km.Navigate,
		f.km.Select,
		f.km.Close,
	}
}

// FullHelp returns the full help key bindings for the [FilePicker] dialog.
func (f *FilePicker) FullHelp() [][]key.Binding {
	return [][]key.Binding{
		{
			f.km.Select,
			f.km.Down,
			f.km.Up,
			f.km.Forward,
		},
		{
			f.km.Backward,
			f.km.Close,
		},
	}
}

// ID returns the identifier of the [FilePicker] dialog.
func (f *FilePicker) ID() string {
	return FilePickerID
}

// HandlesHover implements [HoverDialog].
func (f *FilePicker) HandlesHover() bool {
	return hasHoverableItem(f.list)
}

// HandleMsg updates the [FilePicker] dialog based on the given message.
func (f *FilePicker) HandleMsg(msg tea.Msg) Action {
	var cmds []tea.Cmd

	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		if key.Matches(msg, f.km.Close) {
			return ActionClose{}
		}
		if action, cmd := f.handleKey(msg); action != nil {
			return action
		} else if cmd != nil {
			cmds = append(cmds, cmd)
		}
	case tea.MouseMotionMsg:
		if !f.listArea.Empty() {
			f.scrollbar.HandleMotion(f.list, f.listArea, msg)
		} else {
			f.list.ClearHover()
			f.scrollbar.ClearHover()
		}
		return nil
	case tea.MouseReleaseMsg:
		f.scrollbar.HandleRelease()
		return nil
	case tea.MouseClickMsg:
		if f.scrollbar.HandleClick(f.list, f.listArea, msg) {
			f.resetClick()
			return nil
		}
		if action, cmd := f.handleClick(msg); action != nil {
			return action
		} else if cmd != nil {
			cmds = append(cmds, cmd)
		}
	case common.CoalescedWheelMsg:
		// The wheel scrolls the rows without moving the selection: what
		// Enter accepts must not change because the pointer scrolled past
		// it. The dialog is modal, so this works wherever the pointer is.
		if msg.DeltaY != 0 {
			f.list.ScrollBy(common.WheelLines(msg.DeltaY))
		}
		return nil
	case filePickerDirMsg:
		if msg.dir != f.dir {
			// A listing for a directory the user already left.
			return nil
		}
		if msg.err != nil {
			f.setEntries(nil)
			return nil
		}
		f.setEntries(msg.entries)
	case filePickerPreviewMsg:
		if msg.path == f.highlightedPath() {
			f.previewingImage = true
		}
		return nil
	}

	if cmd := f.updatePreview(); cmd != nil {
		cmds = append(cmds, cmd)
	}
	if len(cmds) == 0 {
		return nil
	}
	return ActionCmd{tea.Batch(cmds...)}
}

// handleKey applies the picker's keyboard bindings. It returns an action when
// the key confirms a file or opens a directory, and a command when it changes
// directory.
func (f *FilePicker) handleKey(msg tea.KeyPressMsg) (Action, tea.Cmd) {
	switch {
	case key.Matches(msg, f.keyMap.GoToTop):
		f.list.SelectFirst()
	case key.Matches(msg, f.keyMap.GoToLast):
		f.list.SelectLast()
	case key.Matches(msg, f.keyMap.Down):
		f.list.SelectNext()
	case key.Matches(msg, f.keyMap.Up):
		f.list.SelectPrev()
	case key.Matches(msg, f.keyMap.PageDown):
		f.page(1)
	case key.Matches(msg, f.keyMap.PageUp):
		f.page(-1)
	case key.Matches(msg, f.keyMap.Back):
		return nil, f.goBack()
	case key.Matches(msg, f.keyMap.Open):
		// Enter opens a directory and accepts a file; the other Open keys
		// (right/l) only open directories, exactly like the picker's own
		// key map.
		return f.activate(key.Matches(msg, f.keyMap.Select)), nil
	}
	f.list.ScrollToSelected()
	return nil, nil
}

// page moves the selection by one viewport in direction and keeps it in view.
func (f *FilePicker) page(direction int) {
	if f.list.Len() == 0 {
		return
	}
	index := f.list.Selected()
	if index < 0 {
		index = 0
	}
	index = max(0, min(index+direction*max(1, f.list.Height()), f.list.Len()-1))
	f.list.SetSelected(index)
	f.list.ScrollToSelected()
}

// activate opens the selected directory, or accepts the selected file when
// confirm is set. It is the single action Enter and a double click share.
func (f *FilePicker) activate(confirm bool) Action {
	item := f.selectedFile()
	if item == nil {
		return nil
	}
	if item.isDir {
		return f.openDir(item.path)
	}
	if !confirm || !item.selectable {
		return nil
	}
	return ActionFilePickerSelected{Path: item.path}
}

// handleClick selects the row under the pointer. A second click on the same
// row within the double-click threshold activates it, so the pointer and
// Enter agree. A directory is only entered on that second click: descending
// on the first would make a double click descend twice, into whatever row
// landed under the pointer.
func (f *FilePicker) handleClick(msg tea.MouseClickMsg) (Action, tea.Cmd) {
	if msg.Button != tea.MouseLeft {
		f.resetClick()
		return nil, nil
	}
	area := f.listArea
	// The scrollbar column is not a row; clicks there were already offered
	// to the scrollbar helper above.
	area.Max.X = min(area.Max.X, area.Min.X+f.list.Width())
	point := image.Pt(msg.X, msg.Y)
	if !point.In(area) {
		f.resetClick()
		return nil, nil
	}
	index, _ := f.list.ItemIndexAtPosition(point.X-area.Min.X, point.Y-area.Min.Y)
	item, ok := f.list.ItemAt(index).(*FileItem)
	if !ok {
		f.resetClick()
		return nil, nil
	}

	f.list.Focus()
	f.list.SetSelected(index)

	now := time.Now()
	double := f.lastClickPath == item.path && now.Sub(f.lastClickAt) <= filePickerDoubleClickThreshold
	f.lastClickPath, f.lastClickAt = item.path, now
	if !double {
		return nil, nil
	}
	f.resetClick()
	return f.activate(true), nil
}

// resetClick forgets the previous click so the next one cannot pair with it.
func (f *FilePicker) resetClick() {
	f.lastClickPath = ""
	f.lastClickAt = time.Time{}
}

// openDir descends into path and loads its listing.
func (f *FilePicker) openDir(path string) Action {
	f.dirStack = append(f.dirStack, f.list.Selected())
	return ActionCmd{Cmd: f.enterDir(path, 0)}
}

// goBack ascends to the parent directory, restoring the row the user came
// from.
func (f *FilePicker) goBack() tea.Cmd {
	restore := 0
	if n := len(f.dirStack); n > 0 {
		restore = f.dirStack[n-1]
		f.dirStack = f.dirStack[:n-1]
	}
	return f.enterDir(filepath.Dir(f.dir), restore)
}

// enterDir switches to path and returns the command that lists it. The old
// rows stay on screen until the listing arrives, so the dialog does not flash
// an empty directory.
func (f *FilePicker) enterDir(path string, restore int) tea.Cmd {
	f.dir = path
	f.pendingSelect = restore
	f.list.SetSelected(0)
	f.list.ScrollToTop()
	f.list.ClearHover()
	return f.readDirCmd(path)
}

// readDirCmd lists dir off the UI goroutine.
func (f *FilePicker) readDirCmd(dir string) tea.Cmd {
	return func() tea.Msg {
		entries, err := readFilePickerDir(dir)
		return filePickerDirMsg{dir: dir, entries: entries, err: err}
	}
}

// setEntries replaces the rows with a freshly loaded directory listing.
func (f *FilePicker) setEntries(entries []filePickerEntry) {
	if entries == nil {
		f.list.SetItems()
		f.pendingSelect = -1
		return
	}
	items := make([]list.Item, len(entries))
	for i, entry := range entries {
		items[i] = &FileItem{
			Versioned:  list.NewVersioned(),
			t:          f.com.Styles,
			name:       entry.name,
			path:       entry.path,
			isDir:      entry.isDir,
			isSymlink:  entry.isSymlink,
			linkTarget: entry.linkTarget,
			selectable: entry.isDir || f.isAllowedImage(entry.name),
		}
	}
	f.list.SetItems(items...)

	selectRow := f.pendingSelect
	f.pendingSelect = -1
	if selectRow < 0 || selectRow >= len(items) {
		selectRow = 0
	}
	if len(items) > 0 {
		f.list.SetSelected(selectRow)
		f.list.ScrollToSelected()
	}
}

// selectedFile returns the highlighted row, or nil when the directory is
// empty.
func (f *FilePicker) selectedFile() *FileItem {
	item, _ := f.list.SelectedItem().(*FileItem)
	return item
}

// highlightedPath returns the path of the highlighted row, or "" when the
// directory is empty.
func (f *FilePicker) highlightedPath() string {
	if item := f.selectedFile(); item != nil {
		return item.path
	}
	return ""
}

// isAllowedImage reports whether name has one of the image extensions the
// picker can attach.
func (f *FilePicker) isAllowedImage(name string) bool {
	lower := strings.ToLower(name)
	for _, allowedExt := range common.AllowedImageTypes {
		if strings.HasSuffix(lower, allowedExt) {
			return true
		}
	}
	return false
}

// updatePreview refreshes the preview state for the highlighted file and
// returns a command loading its image when the current size is not cached
// yet. The decode runs in the command, never on the UI goroutine.
func (f *FilePicker) updatePreview() tea.Cmd {
	path := f.highlightedPath()
	allowed := path != "" && f.isAllowedImage(path)
	f.previewingImage = allowed && fimage.HasTransmitted(path, f.imgPrevWidth, f.imgPrevHeight)

	// The preview area is sized by Draw; a load before the first frame would
	// upload an image at the wrong size.
	if !allowed || f.imgPrevWidth <= 0 || f.imgPrevHeight <= 0 {
		f.previewKey = filePickerPreviewKey{}
		return nil
	}
	key := filePickerPreviewKey{path: path, width: f.imgPrevWidth, height: f.imgPrevHeight}
	if key == f.previewKey || f.previewingImage {
		return nil
	}
	f.previewKey = key

	enc, cellSize, tmux := f.imgEnc, f.CellSize(), f.isTmux
	return func() tea.Msg {
		img, err := loadImage(path)
		if err != nil {
			return nil
		}
		if transmit := enc.Transmit(path, img, cellSize, key.width, key.height, tmux); transmit != nil {
			transmit()
		}
		return filePickerPreviewMsg{path: path}
	}
}

const (
	filePickerMinWidth  = 70
	filePickerMinHeight = 10
)

// Draw renders the [FilePicker] dialog as a string.
func (f *FilePicker) Draw(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	t := f.com.Styles
	width := max(0, min(filePickerMinWidth, area.Dx()-t.Dialog.View.GetHorizontalBorderSize()))
	height := max(0, min(10, area.Dy()-t.Dialog.View.GetVerticalBorderSize()))
	innerWidth := width - t.Dialog.View.GetHorizontalFrameSize()

	// Scale down image preview on small screens. Hide it entirely
	// when the dialog is too short to show both preview and files.
	imgPrevHeight := 0
	if height > 5 {
		imgPrevHeight = filePickerMinHeight*2 - t.Dialog.ImagePreview.GetVerticalFrameSize()
	}
	imgPrevWidth := innerWidth - t.Dialog.ImagePreview.GetHorizontalFrameSize()
	f.imgPrevWidth = imgPrevWidth
	f.imgPrevHeight = imgPrevHeight

	// The scrollbar column is reserved only when the rows overflow the
	// viewport, so the rows otherwise span the full content width.
	listHeight := height
	listTotalHeight := f.list.TotalHeight()
	listWidth := innerWidth
	if listTotalHeight > listHeight {
		listWidth = max(0, innerWidth-1)
	}
	f.list.SetSize(listWidth, listHeight)

	rc := NewRenderContext(t, width)
	rc.Gap = 1
	rc.Title = "Add Image"
	rc.Help = renderDialogHelp(t, &f.help, f, innerWidth)

	if imgPrevHeight > 0 {
		imgPreview := t.Dialog.ImagePreview.Align(lipgloss.Center).Width(innerWidth).Render(f.imagePreview(imgPrevWidth, imgPrevHeight))
		rc.AddPart(imgPreview)
	}

	var listView string
	if f.list.Len() == 0 {
		empty := t.FilePicker.EmptyDirectory.Height(listHeight).MaxHeight(listHeight)
		listView = t.Dialog.List.Height(listHeight).Render(empty.String())
	} else {
		listView = t.Dialog.List.Height(listHeight).Render(f.list.Render())
	}
	listView = f.scrollbar.JoinScrollbar(t, listView, listHeight, listTotalHeight, listHeight, f.list.Offset())
	rc.AddPart(listView)

	view := rc.Render()
	// Publish the row rectangle so hover and clicks hit-test the rows that
	// were just painted.
	f.listArea = dialogListArea(area, view, listView, rc.Help, rc.ViewStyle, t.Dialog.List, innerWidth, listHeight)

	DrawCenter(scr, area, view)
	return nil
}

var (
	imagePreviewCache = map[string]string{}
	imagePreviewMutex sync.RWMutex
)

// imagePreview returns the image preview section of the [FilePicker] dialog.
func (f *FilePicker) imagePreview(imgPrevWidth, imgPrevHeight int) string {
	if !f.previewingImage {
		key := fmt.Sprintf("%dx%d", imgPrevWidth, imgPrevHeight)
		imagePreviewMutex.RLock()
		cached, ok := imagePreviewCache[key]
		imagePreviewMutex.RUnlock()
		if ok {
			return cached
		}

		var sb strings.Builder
		for y := range imgPrevHeight {
			for range imgPrevWidth {
				sb.WriteRune('█')
			}
			if y < imgPrevHeight-1 {
				sb.WriteRune('\n')
			}
		}

		imagePreviewMutex.Lock()
		imagePreviewCache[key] = sb.String()
		imagePreviewMutex.Unlock()

		return sb.String()
	}

	if id := f.highlightedPath(); id != "" {
		r := f.imgEnc.Render(id, imgPrevWidth, imgPrevHeight)
		return r
	}

	return ""
}

func loadImage(path string) (img image.Image, err error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	img, _, err = image.Decode(file)
	if err != nil {
		return nil, err
	}

	return img, nil
}
