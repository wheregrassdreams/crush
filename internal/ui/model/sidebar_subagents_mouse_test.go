package model

import (
	"context"
	"errors"
	"image"
	"strconv"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
	"github.com/charmbracelet/x/ansi"
)

// sidebarAgentWorkspace is a test workspace that reports child sessions and
// records session loads. The embedding workspace type is the plain one, so it
// does not advertise resume capabilities unless wrapped.
type sidebarAgentWorkspace struct {
	*testWorkspace
	subagents []workspace.Subagent
	getErr    error
	getCalls  int
	getIDs    []string
	currentID string
}

func newSidebarAgentWorkspace(subagents ...workspace.Subagent) *sidebarAgentWorkspace {
	return &sidebarAgentWorkspace{
		testWorkspace: &testWorkspace{cfg: &config.Config{}},
		subagents:     subagents,
	}
}

func (w *sidebarAgentWorkspace) Subagents(string) []workspace.Subagent {
	return w.subagents
}

func (w *sidebarAgentWorkspace) GetSession(_ context.Context, id string) (session.Session, error) {
	w.getCalls++
	w.getIDs = append(w.getIDs, id)
	if w.getErr != nil {
		return session.Session{}, w.getErr
	}
	return session.Session{ID: id, Title: "Child " + id}, nil
}

func (w *sidebarAgentWorkspace) SetCurrentSession(_ context.Context, id string) error {
	w.currentID = id
	return nil
}

// resumableSidebarAgentWorkspace adds the resume and agent-identity
// capabilities, so tests can pin the preflight decision.
type resumableSidebarAgentWorkspace struct {
	*sidebarAgentWorkspace
	load       bool
	resume     bool
	agentTitle string
}

func (w *resumableSidebarAgentWorkspace) SessionResumeCapabilities() (load, resume bool) {
	return w.load, w.resume
}

func (w *resumableSidebarAgentWorkspace) AgentIdentity() (name, title, version, flavorID string, nativeQueue bool) {
	return "test-agent", w.agentTitle, "1.0.0", "generic", false
}

func (w *resumableSidebarAgentWorkspace) AgentExtensions() []string { return nil }

func (w *resumableSidebarAgentWorkspace) AgentSkillPrefix() string { return "" }

var (
	_ workspace.SubagentHost      = (*sidebarAgentWorkspace)(nil)
	_ workspace.SessionResumeHost = (*resumableSidebarAgentWorkspace)(nil)
)

func newSidebarAgentsUI(t *testing.T, ws workspace.Workspace, subs []workspace.Subagent, files []SessionFile) *UI {
	t.Helper()
	u := newFrameTestUI(t)
	u.com.Workspace = ws
	u.session = &session.Session{ID: "parent", Title: "Parent"}
	u.sessionSubagents = subs
	u.sessionFiles = files
	u.mouseHover = true
	u.focus = uiFocusSidebar
	u.updateLayoutAndSize()
	_ = u.View()
	return u
}

func sidebarAgentFiles(n int) []SessionFile {
	files := make([]SessionFile, 0, n)
	for i := 0; i < n; i++ {
		files = append(files, SessionFile{Path: "/tmp/crush-test/file-" + string(rune('a'+i%26)) + ".go"})
	}
	return files
}

// sidebarArea finds the visible screen rectangle for a child row index.
func sidebarArea(t *testing.T, u *UI, index int) sidebarSubagentArea {
	t.Helper()
	for _, area := range u.sidebarSubagentAreas {
		if area.index == index {
			return area
		}
	}
	t.Fatalf("no visible area for child %d", index)
	return sidebarSubagentArea{}
}

func collectLeafMsgs(cmd tea.Cmd) []tea.Msg {
	var out []tea.Msg
	for _, leaf := range batchLeaves(cmd) {
		if msg := leaf(); msg != nil {
			out = append(out, msg)
		}
	}
	return out
}

func firstInfoMsg(msgs []tea.Msg) (util.InfoMsg, bool) {
	for _, msg := range msgs {
		if info, ok := msg.(util.InfoMsg); ok {
			return info, true
		}
	}
	return util.InfoMsg{}, false
}

func trimANSI(v string) string {
	lines := strings.Split(ansi.Strip(v), "\n")
	for i, line := range lines {
		lines[i] = strings.TrimRight(line, " ")
	}
	return strings.Join(lines, "\n")
}

func TestSidebarSubagentGeometryTracksOffsetsAndClipping(t *testing.T) {
	t.Parallel()

	subs := []workspace.Subagent{
		{SessionID: "c1", Title: "First child", State: workspace.SubagentWorking},
		{SessionID: "c2", Title: "Second child", State: workspace.SubagentIdle},
		{SessionID: "c3", Title: "Third child", State: workspace.SubagentNeedsAction},
	}
	ws := newSidebarAgentWorkspace(subs...)
	u := newSidebarAgentsUI(t, ws, subs, sidebarAgentFiles(60))
	require.NotEmpty(t, u.sidebarSubagentRows)
	require.Greater(t, u.sidebarMaxOffsetVal, 12, "the fixture must be scrollable across the agent rows")

	check := func(offset int) {
		u.sidebarOffset = offset
		_ = u.View()
		require.Equal(t, offset, u.sidebarOffset)

		content := u.sidebarContentRect
		require.False(t, content.Empty())
		visibleBottom := min(offset+u.sidebarContentHeight, u.sidebarTotalLines)
		want := make([]sidebarSubagentArea, 0, len(u.sidebarSubagentRows))
		visibleLines := map[int]int{}
		for _, row := range u.sidebarSubagentRows {
			top := max(row.line, offset)
			bottom := min(row.line+row.height, visibleBottom)
			if top >= bottom {
				continue
			}
			y0 := content.Min.Y + (top - offset)
			y1 := content.Min.Y + (bottom - offset)
			rect := image.Rect(content.Min.X, y0, content.Max.X, y1)
			want = append(want, sidebarSubagentArea{index: row.index, rect: rect})
			for line := top; line < bottom; line++ {
				visibleLines[line-offset] = row.index
			}
		}
		require.Equal(t, want, u.sidebarSubagentAreas, "offset %d must track exactly the visible clipped rows", offset)
		for screenLine, index := range visibleLines {
			y := content.Min.Y + screenLine
			require.Equal(t, index, u.sidebarSubagentAt(content.Min.X+1, y),
				"offset %d line %d must map to child %d", offset, screenLine, index)
		}
		for _, area := range u.sidebarSubagentAreas {
			require.True(t, area.rect.In(content), "offset %d row %d escaped the content rect: %v", offset, area.index, area.rect)
			require.Positive(t, area.rect.Dy())
		}
	}

	for _, offset := range []int{0, 1, 2, 5, 8, 12} {
		check(offset)
	}
}

func TestSidebarSubagentTruncatedRowsNotInteractive(t *testing.T) {
	t.Parallel()

	subs := make([]workspace.Subagent, 0, 8)
	for i := 0; i < 8; i++ {
		subs = append(subs, workspace.Subagent{
			SessionID: "c" + strconv.Itoa(i),
			Title:     "Child " + strconv.Itoa(i),
			State:     workspace.SubagentIdle,
		})
	}
	ws := newSidebarAgentWorkspace(subs...)
	u := newSidebarAgentsUI(t, ws, subs, nil)
	require.Contains(t, u.sidebarContent, "…and 3 more")
	require.Len(t, u.sidebarSubagentRows, 5, "the truncation hint spends the last slot")
	require.Len(t, u.sidebarSubagentAreas, 5)
	for i, row := range u.sidebarSubagentRows {
		require.Equal(t, i, row.index)
	}
	for _, area := range u.sidebarSubagentAreas {
		require.Less(t, area.index, 5, "rows hidden by truncation must not be clickable")
	}
}

func TestSidebarSubagentHoverStylesAndClears(t *testing.T) {
	t.Parallel()

	subs := []workspace.Subagent{
		{SessionID: "c1", Title: "First child", State: workspace.SubagentWorking},
		{SessionID: "c2", Title: "Second child", State: workspace.SubagentIdle},
	}
	ws := newSidebarAgentWorkspace(subs...)
	u := newSidebarAgentsUI(t, ws, subs, nil)
	before := u.View()
	area := sidebarArea(t, u, 1)
	beforeLines := strings.Count(before.Content, "\n")
	beforeContent := trimANSI(before.Content)
	beforeRows := append([]sidebarSubagentRow(nil), u.sidebarSubagentRows...)
	beforeHeight := u.sidebarContentHeight

	pt := image.Pt(area.rect.Min.X+2, area.rect.Min.Y)
	u.Update(tea.MouseMotionMsg(tea.Mouse{X: pt.X, Y: pt.Y}))
	require.Equal(t, 2, u.sidebarHoverSubagent)
	require.Zero(t, u.sidebarHoverFile)
	require.Equal(t, "sidebar-subagent-1", u.router().Hovered())

	hovered := u.View()
	require.NotEqual(t, before.Content, hovered.Content, "hover must repaint the child row")
	require.Equal(t, beforeLines, strings.Count(hovered.Content, "\n"), "hover must not change layout height")
	require.Equal(t, beforeContent, trimANSI(hovered.Content), "hover must change styling only")
	require.Equal(t, beforeRows, u.sidebarSubagentRows, "hover must not move child row geometry")
	require.Equal(t, beforeHeight, u.sidebarContentHeight)

	// Moving into the logo area leaves the row; the hover clears and the
	// frame returns to its resting styling.
	logo := image.Pt(u.layout.sidebar.Min.X+2, u.layout.sidebar.Min.Y)
	u.Update(tea.MouseMotionMsg(tea.Mouse{X: logo.X, Y: logo.Y}))
	require.Zero(t, u.sidebarHoverSubagent)
	require.Equal(t, before.Content, u.View().Content, "leave must clear the hover styling")

	// Hovering the first row and then the second swaps the highlight
	// without highlighting a file row.
	u.Update(tea.MouseMotionMsg(tea.Mouse{X: pt.X, Y: area.rect.Min.Y}))
	require.Equal(t, 2, u.sidebarHoverSubagent)
	first := sidebarArea(t, u, 0)
	u.Update(tea.MouseMotionMsg(tea.Mouse{X: first.rect.Min.X + 2, Y: first.rect.Min.Y}))
	require.Equal(t, 1, u.sidebarHoverSubagent)
	require.Zero(t, u.sidebarHoverFile)
}

func TestSidebarSubagentClickLoadsChildAsync(t *testing.T) {
	t.Parallel()

	subs := []workspace.Subagent{
		{SessionID: "c1", Title: "First child", State: workspace.SubagentWorking},
		{SessionID: "c2", Title: "Second child", State: workspace.SubagentIdle},
	}
	ws := newSidebarAgentWorkspace(subs...)
	u := newSidebarAgentsUI(t, ws, subs, nil)
	u.focus = uiFocusEditor
	area := sidebarArea(t, u, 1)

	_, cmd := u.Update(tea.MouseClickMsg(tea.Mouse{
		X: area.rect.Min.X + 1, Y: area.rect.Min.Y, Button: tea.MouseLeft,
	}))
	require.NotNil(t, cmd)
	require.Zero(t, ws.getCalls, "Update must not perform the load synchronously")
	require.True(t, u.loadingSession)
	require.Equal(t, "c2", u.loadingSessionID)
	require.Equal(t, "parent", u.session.ID, "parent stays active until the load lands")
	require.Equal(t, uiFocusEditor, u.focus, "clicking a child must not move keyboard focus")

	msgs := collectLeafMsgs(cmd)
	var loaded *loadSessionMsg
	for _, msg := range msgs {
		if m, ok := msg.(loadSessionMsg); ok {
			loaded = &m
		}
	}
	require.NotNil(t, loaded, "click must run the async session load: %#v", msgs)
	require.Equal(t, 1, ws.getCalls)
	require.Equal(t, []string{"c2"}, ws.getIDs)

	_, _ = u.Update(*loaded)
	require.False(t, u.loadingSession)
	require.Equal(t, "c2", u.session.ID, "the loaded child must become the active session")
	require.Equal(t, "c2", ws.currentID, "the workspace must be told the child is current")
}

func TestSidebarSubagentUnsupportedWarnsAndKeepsParent(t *testing.T) {
	t.Parallel()

	subs := []workspace.Subagent{{SessionID: "c1", Title: "Blocked child", State: workspace.SubagentIdle}}
	base := newSidebarAgentWorkspace(subs...)
	ws := &resumableSidebarAgentWorkspace{
		sidebarAgentWorkspace: base,
		load:                  false,
		resume:                false,
		agentTitle:            "DSH",
	}
	u := newSidebarAgentsUI(t, ws, subs, nil)
	area := sidebarArea(t, u, 0)
	before := u.View()

	// Unavailable rows do not advertise hover interactivity.
	u.Update(tea.MouseMotionMsg(tea.Mouse{X: area.rect.Min.X + 1, Y: area.rect.Min.Y}))
	require.Zero(t, u.sidebarHoverSubagent, "an unavailable child row must not highlight")
	require.Equal(t, before.Content, u.View().Content)

	_, cmd := u.Update(tea.MouseClickMsg(tea.Mouse{
		X: area.rect.Min.X + 1, Y: area.rect.Min.Y, Button: tea.MouseLeft,
	}))
	require.NotNil(t, cmd)
	require.Zero(t, base.getCalls, "an unsupported agent must not receive a doomed load RPC")
	require.False(t, u.loadingSession)
	require.Equal(t, "parent", u.session.ID)
	require.Contains(t, u.sidebarContent, "Blocked child", "the blocked row must stay visible")

	info, ok := firstInfoMsg(collectLeafMsgs(cmd))
	require.True(t, ok, "blocked click must warn through the notice mechanism")
	require.Equal(t, util.InfoTypeWarn, info.Type)
	require.Contains(t, info.Msg, "cannot be opened")
	require.Contains(t, info.Msg, "cannot be resumed by DSH")
	u.Update(info)
	require.Equal(t, util.InfoTypeWarn, u.status.msg.Type)
}

func TestSidebarSubagentMissingIDWarns(t *testing.T) {
	t.Parallel()

	subs := []workspace.Subagent{{SessionID: "", Description: "No id child"}}
	ws := newSidebarAgentWorkspace(subs...)
	u := newSidebarAgentsUI(t, ws, subs, nil)
	require.Contains(t, u.sidebarContent, "No id child", "the blocked row must stay visible")
	area := sidebarArea(t, u, 0)

	_, cmd := u.Update(tea.MouseClickMsg(tea.Mouse{
		X: area.rect.Min.X + 1, Y: area.rect.Min.Y, Button: tea.MouseLeft,
	}))
	require.NotNil(t, cmd)
	require.Zero(t, ws.getCalls)
	require.False(t, u.loadingSession)
	require.Equal(t, "parent", u.session.ID)

	info, ok := firstInfoMsg(collectLeafMsgs(cmd))
	require.True(t, ok)
	require.Equal(t, util.InfoTypeWarn, info.Type)
	require.Contains(t, info.Msg, "no session ID")
}

func TestSidebarSubagentFailedLoadWarnsAndKeepsParent(t *testing.T) {
	t.Parallel()

	subs := []workspace.Subagent{{SessionID: "c1", Title: "Broken child", State: workspace.SubagentIdle}}
	ws := newSidebarAgentWorkspace(subs...)
	ws.getErr = errors.New("load session failed: child rejected")
	u := newSidebarAgentsUI(t, ws, subs, nil)
	area := sidebarArea(t, u, 0)

	_, cmd := u.Update(tea.MouseClickMsg(tea.Mouse{
		X: area.rect.Min.X + 1, Y: area.rect.Min.Y, Button: tea.MouseLeft,
	}))
	require.NotNil(t, cmd)
	msgs := collectLeafMsgs(cmd)
	var failed *sessionLoadFailedMsg
	for _, msg := range msgs {
		if m, ok := msg.(sessionLoadFailedMsg); ok {
			failed = &m
		}
	}
	require.NotNil(t, failed, "a failed child load must surface a load failure: %#v", msgs)
	require.Equal(t, "c1", failed.sessionID)

	_, follow := u.Update(*failed)
	require.False(t, u.loadingSession)
	require.Equal(t, "parent", u.session.ID, "a failed child load must leave the parent active")
	require.Error(t, u.sessionLoadErr)
	require.Equal(t, "c1", u.sessionLoadErrID)
	require.Contains(t, strings.Join(u.lifecycleNoticeLines(80), " "), "Could not load session")

	info, ok := firstInfoMsg(collectLeafMsgs(follow))
	require.True(t, ok, "the failed load must report through the error notice")
	require.Equal(t, util.InfoTypeError, info.Type)
	require.Contains(t, info.Msg, "Could not load session")
	u.Update(info)
	require.Equal(t, util.InfoTypeError, u.status.msg.Type)
}

func TestSidebarSubagentMouseLeavesFilesAndScrollbarAlone(t *testing.T) {
	t.Parallel()

	subs := []workspace.Subagent{
		{SessionID: "c1", Title: "First child", State: workspace.SubagentWorking},
		{SessionID: "c2", Title: "Second child", State: workspace.SubagentIdle},
	}
	ws := newSidebarAgentWorkspace(subs...)
	files := sidebarAgentFiles(30)
	u := newSidebarAgentsUI(t, ws, subs, files)
	require.False(t, u.sidebarScrollbarArea.Empty(), "the fixture must paint a sidebar scrollbar")

	// A modified-file row still hovers and clicks independently.
	var fileIndex, fileY int
	fileY = -1
	for i, row := range u.sidebarFileRows {
		line := row - u.sidebarOffset
		if line >= 0 && line < u.sidebarContentRect.Dy() {
			fileIndex = i
			fileY = u.sidebarContentRect.Min.Y + line
			break
		}
	}
	require.GreaterOrEqual(t, fileY, 0)
	filePt := image.Pt(u.sidebarContentRect.Min.X+1, fileY)
	u.Update(tea.MouseMotionMsg(tea.Mouse{X: filePt.X, Y: filePt.Y}))
	require.Equal(t, fileIndex+1, u.sidebarHoverFile)
	require.Zero(t, u.sidebarHoverSubagent)
	require.Equal(t, "sidebar-file-"+strconv.Itoa(fileIndex), u.router().Hovered())

	focus := u.focus
	_, fileCmd := u.Update(tea.MouseClickMsg(tea.Mouse{X: filePt.X, Y: filePt.Y, Button: tea.MouseLeft}))
	require.NotNil(t, fileCmd, "file row click must still open the external editor")
	require.Equal(t, focus, u.focus)
	require.Zero(t, ws.getCalls)
	u.Update(tea.MouseReleaseMsg(tea.Mouse{X: filePt.X, Y: filePt.Y, Button: tea.MouseLeft}))

	// On the rightmost column the scrollbar wins over a child row.
	_ = u.View()
	child := sidebarArea(t, u, 0)
	scrollX := u.sidebarScrollbarArea.Min.X
	require.Equal(t, u.sidebarContentRect.Max.X-1, scrollX)
	overlap := image.Pt(scrollX, child.rect.Min.Y)
	require.True(t, overlap.In(u.sidebarScrollbarArea))
	u.Update(tea.MouseMotionMsg(tea.Mouse{X: overlap.X, Y: overlap.Y}))
	require.Equal(t, "sidebar-scrollbar", u.router().Hovered())
	require.True(t, u.sidebarScrollbarHovered)
	require.Zero(t, u.sidebarHoverSubagent, "the scrollbar must win the hover over a child row")

	beforeOffset := u.sidebarOffset
	_, scrollCmd := u.Update(tea.MouseClickMsg(tea.Mouse{X: overlap.X, Y: overlap.Y, Button: tea.MouseLeft}))
	require.Zero(t, ws.getCalls, "a scrollbar click over a child row must not open the child")
	require.Equal(t, "parent", u.session.ID)
	require.True(t, u.sidebarScrollbarDragging || u.sidebarOffset > beforeOffset,
		"the scrollbar must receive the press (cmd=%v)", scrollCmd)
	require.Zero(t, u.sidebarHoverSubagent)

	// Sidebar keyboard navigation still works after pointer interaction.
	u.focus = uiFocusSidebar
	u.sidebarOffset = 2
	u.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	require.Greater(t, u.sidebarOffset, 2, "clicking sidebar rows must not break keyboard scrolling")
	require.Equal(t, uiFocusSidebar, u.focus)
}
