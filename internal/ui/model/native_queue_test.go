package model

import (
	"context"
	"errors"
	"image"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/pubsub"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/chat"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
	"github.com/charmbracelet/x/ansi"
)

type fakeQueueUpdateCall struct {
	sessionID string
	itemID    string
	action    string
	content   []workspace.QueueContentPart
}

type fakeQueueSubmitCall struct {
	sessionID string
	mode      string
	content   []workspace.QueueContentPart
}

type fakeQueueWorkspace struct {
	*testWorkspace

	mu            sync.Mutex
	available     bool
	items         []workspace.QueueItem
	updateCalls   []fakeQueueUpdateCall
	submitCalls   []fakeQueueSubmitCall
	clearCalls    []string
	clientClears  []string
	updateErr     error
	submitErr     error
	clearErr      error
	steerErr      error
	steerCalls    []string
	refreshCalls  []string
	queueNextItem int
}

func (w *fakeQueueWorkspace) QueueAvailable() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.available
}

func (w *fakeQueueWorkspace) QueueItems(sessionID string) []workspace.QueueItem {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.available {
		return nil
	}
	out := make([]workspace.QueueItem, len(w.items))
	copy(out, w.items)
	for i := range out {
		out[i].SessionID = sessionID
		out[i].Content = append([]workspace.QueueContentPart(nil), out[i].Content...)
	}
	return out
}

func (w *fakeQueueWorkspace) RefreshQueue(_ context.Context, sessionID string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.refreshCalls = append(w.refreshCalls, sessionID)
	return nil
}

func (w *fakeQueueWorkspace) SubmitQueueItem(_ context.Context, sessionID string, content []workspace.QueueContentPart, mode string) (workspace.QueueSubmitResult, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.submitCalls = append(w.submitCalls, fakeQueueSubmitCall{
		sessionID: sessionID,
		mode:      mode,
		content:   append([]workspace.QueueContentPart(nil), content...),
	})
	if w.submitErr != nil {
		return workspace.QueueSubmitResult{}, w.submitErr
	}
	text := ""
	if len(content) > 0 {
		text = content[0].Text
	}
	placement := workspace.QueuePlacementQueued
	if mode == workspace.QueueModeSteer {
		placement = workspace.QueuePlacementSteering
	}
	w.queueNextItem++
	item := workspace.QueueItem{
		ID:        "new-item",
		SessionID: sessionID,
		Placement: placement,
		Mode:      mode,
		Summary:   workspace.QueueItemSummary{Text: text},
	}
	w.items = append(w.items, item)
	return workspace.QueueSubmitResult{Accepted: true, ItemID: item.ID, Mode: mode}, nil
}

func (w *fakeQueueWorkspace) UpdateQueueItem(_ context.Context, sessionID, itemID, action string, content []workspace.QueueContentPart) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.updateCalls = append(w.updateCalls, fakeQueueUpdateCall{
		sessionID: sessionID,
		itemID:    itemID,
		action:    action,
		content:   append([]workspace.QueueContentPart(nil), content...),
	})
	if w.updateErr != nil {
		return w.updateErr
	}
	for i := range w.items {
		if w.items[i].ID != itemID {
			continue
		}
		switch action {
		case workspace.QueueActionEdit:
			text := ""
			if len(content) > 0 {
				text = content[0].Text
			}
			w.items[i].Summary.Text = text
			w.items[i].Content = append([]workspace.QueueContentPart(nil), content...)
		case workspace.QueueActionRemove:
			w.items = append(w.items[:i], w.items[i+1:]...)
		case workspace.QueueActionSteer:
			w.items[i].Placement = workspace.QueuePlacementSteering
			w.items[i].Mode = workspace.QueueModeSteer
		}
		break
	}
	return nil
}

func (w *fakeQueueWorkspace) ClearQueue(_ context.Context, sessionID string) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.clearCalls = append(w.clearCalls, sessionID)
	if w.clearErr != nil {
		return 0, w.clearErr
	}
	cleared := 0
	kept := make([]workspace.QueueItem, 0, len(w.items))
	for _, item := range w.items {
		if item.UserFacing() {
			cleared++
			continue
		}
		kept = append(kept, item)
	}
	if len(kept) == 0 {
		w.items = nil
	} else {
		w.items = kept
	}
	return cleared, nil
}

func (w *fakeQueueWorkspace) AgentClearQueue(string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.clientClears = append(w.clientClears, "sess")
}

func (w *fakeQueueWorkspace) AgentQueuedPrompts(string) int { return 0 }

func (w *fakeQueueWorkspace) AgentQueuedPromptsList(string) []string { return nil }

func (w *fakeQueueWorkspace) AgentIsBusy() bool { return w.agentBusy }

func (w *fakeQueueWorkspace) AgentIsSessionBusy(string) bool { return w.agentBusy }

func (w *fakeQueueWorkspace) AgentSteer(_ context.Context, _ string, prompt string, _ ...message.Attachment) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.steerCalls = append(w.steerCalls, prompt)
	return w.steerErr
}

var (
	_ workspace.QueueHost = (*fakeQueueWorkspace)(nil)
	_ workspace.SteerHost = (*fakeQueueWorkspace)(nil)
)

func queueTestItem(id, placement, text string) workspace.QueueItem {
	return workspace.QueueItem{
		ID:        id,
		SessionID: "sess",
		Placement: placement,
		Mode:      workspace.QueueModeQueue,
		Ordinal:   0,
		CreatedAt: time.Now(),
		Content:   workspace.QueueTextContent(text),
		Summary: workspace.QueueItemSummary{
			Text:       text,
			BlockTypes: []string{"text"},
		},
	}
}

func queueInternalItem(id, text string) workspace.QueueItem {
	item := queueTestItem(id, workspace.QueuePlacementContext, text)
	item.Mode = "context"
	item.SourceKind = "plan-mode"
	item.SourceForm = "notice"
	item.Internal = true
	return item
}

func newNativeQueueUI(t *testing.T, items ...workspace.QueueItem) (*UI, *fakeQueueWorkspace) {
	t.Helper()
	pinTTLs(t)
	u := newFrameTestUI(t)
	ws := &fakeQueueWorkspace{
		testWorkspace: &testWorkspace{cfg: &config.Config{}, agentReady: true, agentBusy: true},
		available:     true,
		items:         items,
	}
	u.com.Workspace = ws
	u.header = newHeader(u.com)
	u.session = &session.Session{ID: "sess", Title: "Queue"}
	u.nativeQueue, u.nativeQueueActive = u.loadNativeQueue("sess")
	u.pillsExpanded = true
	u.focusedPillSection = pillSectionQueue
	u.focus = uiFocusMain
	u.mouseHover = true
	u.agentReady = true
	u.agentBusyCache.set(true)
	u.permModeCache.at = time.Now()
	u.promptQueueCheckedAt = time.Now()
	u.updateLayoutAndSize()
	return u, ws
}

func executeCmdMessages(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	var out []tea.Msg
	var walk func(tea.Msg)
	walk = func(msg tea.Msg) {
		switch msg := msg.(type) {
		case nil:
		case tea.BatchMsg:
			for _, sub := range msg {
				if sub != nil {
					walk(sub())
				}
			}
		default:
			out = append(out, msg)
		}
	}
	walk(cmd())
	return out
}

func TestNativeQueuePanelShowsItemsPlacementsAndActions(t *testing.T) {
	u, _ := newNativeQueueUI(t,
		queueTestItem("q1", workspace.QueuePlacementQueued, "first queued prompt"),
		queueTestItem("q2", workspace.QueuePlacementSteering, "steer this now"),
		queueTestItem("q3", workspace.QueuePlacementContext, "injected context block"),
		queueInternalItem("q4", "The user switched this session to plan mode."),
	)

	u.pillsExpanded = false
	u.updateLayoutAndSize()
	view := ansi.Strip(u.View().Content)
	require.Contains(t, view, "2 Queued")
	require.NotContains(t, view, "injected context block")
	require.NotContains(t, view, "plan mode")
	require.NotContains(t, ansi.Strip(u.pillsView), "queued")

	u.pillsExpanded = true
	u.focusedPillSection = pillSectionQueue
	u.updateLayoutAndSize()
	_ = u.View()

	panel := ansi.Strip(u.pillsView)
	require.Contains(t, panel, "2 Queued")
	require.Contains(t, panel, "queued")
	require.Contains(t, panel, "steering")
	require.NotContains(t, panel, "context")
	require.Contains(t, panel, "first queued prompt")
	require.Contains(t, panel, "steer this now")
	require.NotContains(t, panel, "injected context block")
	require.NotContains(t, panel, "plan mode")
	require.Contains(t, panel, "steer")
	require.Contains(t, panel, "edit")
	require.Contains(t, panel, "remove")
	require.Contains(t, panel, "clear all")
	require.Equal(t, u.pillsAreaHeight(), strings.Count(u.pillsView, "\n")+1)
	for _, line := range strings.Split(panel, "\n") {
		require.LessOrEqual(t, ansi.StringWidth(strings.TrimRight(line, " ")), u.layout.pills.Dx())
	}

	// Geometry publishes one row rect per user item plus the clear row, and
	// per-item actions; steering items do not advertise steer.
	require.False(t, u.pillsListArea.Empty())
	require.Len(t, u.queueRowRects, 3)
	var steerRows, editRows, removeRows []int
	var clearHits int
	for _, hit := range u.queueActionHits {
		require.False(t, hit.rect.Empty())
		require.True(t, hit.rect.In(u.pillsListArea))
		switch hit.action {
		case workspace.QueueActionSteer:
			steerRows = append(steerRows, hit.row)
		case workspace.QueueActionEdit:
			editRows = append(editRows, hit.row)
		case workspace.QueueActionRemove:
			removeRows = append(removeRows, hit.row)
		case queuePanelClear:
			clearHits++
		}
	}
	require.Equal(t, []int{0}, steerRows, "only queued items offer steer")
	require.Len(t, editRows, 2)
	require.Len(t, removeRows, 2)
	require.Equal(t, 1, clearHits)
}

func TestNativeQueuePanelNarrowWidthTruncates(t *testing.T) {
	u, _ := newNativeQueueUI(t,
		queueTestItem("q1", workspace.QueuePlacementQueued, strings.Repeat("a long queued prompt ", 8)),
		queueTestItem("q2", workspace.QueuePlacementSteering, strings.Repeat("a long steering prompt ", 8)),
	)
	for _, width := range []int{20, 30, 46, 80} {
		u.width = width
		u.height = 30
		u.updateLayoutAndSize()
		_ = u.View()
		panel := ansi.Strip(u.pillsView)
		require.NotEmpty(t, panel, "width %d", width)
		for _, line := range strings.Split(panel, "\n") {
			require.LessOrEqual(t, ansi.StringWidth(strings.TrimRight(line, " ")), u.layout.pills.Dx(),
				"width %d line overflow: %q", width, line)
		}
		require.Equal(t, u.pillsAreaHeight(), strings.Count(u.pillsView, "\n")+1, "width %d", width)
	}
}

func TestNativeQueueKeyboardSteerEditRemoveClear(t *testing.T) {
	u, ws := newNativeQueueUI(t,
		queueTestItem("q1", workspace.QueuePlacementQueued, "first"),
		queueTestItem("q2", workspace.QueuePlacementQueued, "second"),
	)
	u.session = &session.Session{ID: "sess", Title: "Queue"}
	_ = u.View()

	// Steer the selected queued item with 's': it echoes immediately and
	// leaves the queue rows.
	_, cmd := u.Update(tea.KeyPressMsg{Code: 's', Text: "s"})
	msgs := executeCmdMessages(cmd)
	require.Len(t, msgs, 1)
	result, ok := msgs[0].(queueActionResultMsg)
	require.True(t, ok)
	require.NoError(t, result.err)
	_, infoCmd := u.Update(result)
	require.Contains(t, ansi.Strip(cmdText(infoCmd)), "Steered queued prompt")
	ws.mu.Lock()
	require.Len(t, ws.updateCalls, 1)
	require.Equal(t, workspace.QueueActionSteer, ws.updateCalls[0].action)
	require.Equal(t, "q1", ws.updateCalls[0].itemID)
	ws.mu.Unlock()
	require.Len(t, u.nativeQueue, 1)
	require.Equal(t, "q2", u.nativeQueue[0].ID, "the steered row is removed immediately")
	steered, ok := u.chat.MessageItem("q1").(*chat.UserMessageItem)
	require.True(t, ok, "steering echoes a normal user message item")
	require.Equal(t, "first", steered.Message().Content().Text)

	// Editing opens the edit dialog; confirming sends the edited text.
	u.queueSelected = 0
	_, cmd = u.Update(tea.KeyPressMsg{Code: 'e', Text: "e"})
	require.Nil(t, cmd)
	require.NotNil(t, u.dialog.Dialog(dialog.QueueEditID), "edit action opens the edit dialog")

	// Clear the prefilled text and type a replacement.
	for range len("second") {
		_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyBackspace})
	}
	for _, r := range "edited" {
		_, _ = u.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	_, cmd = u.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	msgs = executeCmdMessages(cmd)
	require.Len(t, msgs, 1)
	result, ok = msgs[0].(queueActionResultMsg)
	require.True(t, ok)
	require.NoError(t, result.err)
	_, _ = u.Update(result)
	ws.mu.Lock()
	require.Len(t, ws.updateCalls, 2)
	require.Equal(t, workspace.QueueActionEdit, ws.updateCalls[1].action)
	require.Equal(t, "q2", ws.updateCalls[1].itemID)
	require.Equal(t, []workspace.QueueContentPart{{Type: "text", Text: "edited"}}, ws.updateCalls[1].content)
	ws.mu.Unlock()
	require.Nil(t, u.dialog.Dialog(dialog.QueueEditID))
	require.Equal(t, "edited", u.nativeQueue[0].Summary.Text)

	// Remove the item with 'x'.
	_, cmd = u.Update(tea.KeyPressMsg{Code: 'x', Text: "x"})
	msgs = executeCmdMessages(cmd)
	require.Len(t, msgs, 1)
	result, ok = msgs[0].(queueActionResultMsg)
	require.True(t, ok)
	require.NoError(t, result.err)
	_, _ = u.Update(result)
	ws.mu.Lock()
	require.Len(t, ws.updateCalls, 3)
	require.Equal(t, workspace.QueueActionRemove, ws.updateCalls[2].action)
	ws.mu.Unlock()
	require.Empty(t, u.nativeQueue)
	require.Zero(t, u.queueCount())
}

func TestNativeQueueKeyboardNavigationAndClear(t *testing.T) {
	u, ws := newNativeQueueUI(t,
		queueTestItem("q1", workspace.QueuePlacementQueued, "first"),
		queueTestItem("q2", workspace.QueuePlacementQueued, "second"),
	)
	require.Equal(t, 0, u.queueSelected)
	_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	require.Equal(t, 1, u.queueSelected)
	_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	require.Equal(t, 0, u.queueSelected)

	// Clear all with 'c'.
	_, cmd := u.Update(tea.KeyPressMsg{Code: 'c', Text: "c"})
	msgs := executeCmdMessages(cmd)
	require.Len(t, msgs, 1)
	result, ok := msgs[0].(queueActionResultMsg)
	require.True(t, ok)
	require.NoError(t, result.err)
	_, infoCmd := u.Update(result)
	require.Contains(t, ansi.Strip(cmdText(infoCmd)), "Cleared 2 queued prompts")
	ws.mu.Lock()
	require.Equal(t, []string{"sess"}, ws.clearCalls)
	ws.mu.Unlock()
	require.Empty(t, u.nativeQueue)
}

func cmdText(cmd tea.Cmd) string {
	if cmd == nil {
		return ""
	}
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, sub := range batch {
			if text := cmdText(sub); text != "" {
				return text
			}
		}
		return ""
	}
	if info, ok := msg.(util.InfoMsg); ok {
		return info.Msg
	}
	return ""
}

func TestNativeQueueMouseHoverAndActions(t *testing.T) {
	u, ws := newNativeQueueUI(t,
		queueTestItem("q1", workspace.QueuePlacementQueued, "first"),
		queueTestItem("q2", workspace.QueuePlacementSteering, "second"),
	)
	_ = u.View()
	require.False(t, u.pillsListArea.Empty())
	require.Len(t, u.queueRowRects, 3)

	rowPoint := image.Pt(u.queueRowRects[0].Min.X+2, u.queueRowRects[0].Min.Y)
	u.Update(tea.MouseMotionMsg(tea.Mouse{X: rowPoint.X, Y: rowPoint.Y}))
	require.Equal(t, "queue-list", u.router().Hovered())
	require.Equal(t, 1, u.queueHoverRow)

	// Clicking a row selects it.
	row1Point := image.Pt(u.queueRowRects[1].Min.X+2, u.queueRowRects[1].Min.Y)
	u.Update(tea.MouseClickMsg(tea.Mouse{X: row1Point.X, Y: row1Point.Y, Button: tea.MouseLeft}))
	require.Equal(t, 1, u.queueSelected)

	// Clicking the steer action of row 0 submits the steer action.
	_ = u.View()
	var steerHit *queueActionHit
	for i := range u.queueActionHits {
		if u.queueActionHits[i].row == 0 && u.queueActionHits[i].action == workspace.QueueActionSteer {
			steerHit = &u.queueActionHits[i]
			break
		}
	}
	require.NotNil(t, steerHit, "row 0 must publish a steer action")
	pt := image.Pt(steerHit.rect.Min.X, steerHit.rect.Min.Y)
	_, cmd := u.Update(tea.MouseClickMsg(tea.Mouse{X: pt.X, Y: pt.Y, Button: tea.MouseLeft}))
	msgs := executeCmdMessages(cmd)
	require.Len(t, msgs, 1)
	result, ok := msgs[0].(queueActionResultMsg)
	require.True(t, ok)
	require.NoError(t, result.err)
	_, _ = u.Update(result)
	ws.mu.Lock()
	require.Len(t, ws.updateCalls, 1)
	require.Equal(t, workspace.QueueActionSteer, ws.updateCalls[0].action)
	ws.mu.Unlock()

	// Clicking clear-all clears the queue.
	_ = u.View()
	var clearHit *queueActionHit
	for i := range u.queueActionHits {
		if u.queueActionHits[i].action == queuePanelClear {
			clearHit = &u.queueActionHits[i]
			break
		}
	}
	require.NotNil(t, clearHit)
	pt = image.Pt(clearHit.rect.Min.X, clearHit.rect.Min.Y)
	_, cmd = u.Update(tea.MouseClickMsg(tea.Mouse{X: pt.X, Y: pt.Y, Button: tea.MouseLeft}))
	msgs = executeCmdMessages(cmd)
	require.Len(t, msgs, 1)
	result, ok = msgs[0].(queueActionResultMsg)
	require.True(t, ok)
	require.NoError(t, result.err)
	_, _ = u.Update(result)
	ws.mu.Lock()
	require.Equal(t, []string{"sess"}, ws.clearCalls)
	ws.mu.Unlock()
	require.Empty(t, u.nativeQueue)
}

func TestNativeQueueMouseEditOpensDialog(t *testing.T) {
	u, ws := newNativeQueueUI(t, queueTestItem("q1", workspace.QueuePlacementQueued, "edit me"))
	_ = u.View()
	var editHit *queueActionHit
	for i := range u.queueActionHits {
		if u.queueActionHits[i].row == 0 && u.queueActionHits[i].action == workspace.QueueActionEdit {
			editHit = &u.queueActionHits[i]
			break
		}
	}
	require.NotNil(t, editHit, "row 0 must publish an edit action")
	pt := image.Pt(editHit.rect.Min.X, editHit.rect.Min.Y)
	_, _ = u.Update(tea.MouseClickMsg(tea.Mouse{X: pt.X, Y: pt.Y, Button: tea.MouseLeft}))
	require.NotNil(t, u.dialog.Dialog(dialog.QueueEditID), "clicking edit opens the edit dialog")
	ws.mu.Lock()
	require.Empty(t, ws.updateCalls, "clicking edit must not send an empty queue.update")
	ws.mu.Unlock()
}

func TestNativeQueueEscClearsOnlyNativeQueue(t *testing.T) {
	u, ws := newNativeQueueUI(t,
		queueTestItem("q1", workspace.QueuePlacementQueued, "native one"),
		queueTestItem("q2", workspace.QueuePlacementQueued, "native two"),
	)
	u.agentReady = true
	u.agentBusyCache.set(true)
	u.promptQueue.SetFetched([]string{"legacy prompt"})
	u.updateLayoutAndSize()

	cmd := u.cancelAgent()
	require.NotNil(t, cmd)
	msgs := executeCmdMessages(cmd)
	require.Len(t, msgs, 1)
	result, ok := msgs[0].(queueActionResultMsg)
	require.True(t, ok)
	require.NoError(t, result.err)
	_, infoCmd := u.Update(result)
	require.Contains(t, ansi.Strip(cmdText(infoCmd)), "Cleared 2 queued prompts")
	require.False(t, u.isCanceling, "clearing the native queue does not arm cancel")
	ws.mu.Lock()
	require.Equal(t, []string{"sess"}, ws.clearCalls)
	require.Empty(t, ws.clientClears, "Esc must not clear the client fallback queue when native queue is active")
	ws.mu.Unlock()
	require.Empty(t, u.nativeQueue)
	require.Equal(t, 1, u.promptQueue.Shown(), "the client fallback queue is untouched")

	// With an empty native queue, Esc never falls through to clearing the
	// client fallback queue; it arms cancel instead.
	u.agentBusyCache.set(true)
	cmd = u.cancelAgent()
	require.NotNil(t, cmd)
	require.True(t, u.isCanceling, "empty native queue esc arms cancel")
	ws.mu.Lock()
	require.Len(t, ws.clearCalls, 1)
	require.Empty(t, ws.clientClears)
	ws.mu.Unlock()
	require.Equal(t, 1, u.promptQueue.Shown())
}

func TestNativeQueueSessionLoadAndWorkspaceUpdates(t *testing.T) {
	u := newFrameTestUI(t)
	ws := &fakeQueueWorkspace{
		testWorkspace: &testWorkspace{cfg: &config.Config{}, agentReady: true},
		available:     true,
		items:         []workspace.QueueItem{queueTestItem("q1", workspace.QueuePlacementQueued, "new session item")},
	}
	u.com.Workspace = ws
	_, _ = u.Update(loadSessionMsg{session: &session.Session{ID: "sess"}})
	require.True(t, u.nativeQueueActive)
	require.Len(t, u.nativeQueue, 1)
	require.Equal(t, "new session item", u.nativeQueue[0].Summary.Text)
	require.Zero(t, u.promptQueue.Shown())

	// Workspace QueueUpdate refreshes from the host cache.
	ws.mu.Lock()
	ws.items = []workspace.QueueItem{
		queueTestItem("q2", workspace.QueuePlacementSteering, "steered"),
		queueTestItem("q3", workspace.QueuePlacementContext, "context"),
		queueInternalItem("q4", "The user switched this session to plan mode."),
	}
	ws.mu.Unlock()
	_, _ = u.Update(workspace.QueueUpdate{SessionID: "sess"})
	require.Len(t, u.nativeQueue, 1, "context/internal items must stay hidden")
	require.Equal(t, workspace.QueuePlacementSteering, u.nativeQueue[0].Placement)

	// Updates for another session do not clobber the current view.
	ws.mu.Lock()
	ws.items = nil
	ws.mu.Unlock()
	_, _ = u.Update(workspace.QueueUpdate{SessionID: "other"})
	require.Len(t, u.nativeQueue, 1)

	// Disconnect marks the native queue inactive and clears it.
	ws.mu.Lock()
	ws.available = false
	ws.mu.Unlock()
	_, _ = u.Update(workspace.QueueUpdate{SessionID: ""})
	require.False(t, u.nativeQueueActive)
	require.Empty(t, u.nativeQueue)
}

func TestSteerComposerPrefersNativeQueueThenSteerHost(t *testing.T) {
	u, ws := newNativeQueueUI(t)
	u.probedSession = "sess"
	u.probedSessionBusy = true
	u.textarea.SetValue("steer me")

	cmd := u.steerComposerPrompt()
	msgs := executeCmdMessages(cmd)
	var steerMsg *steerPromptResultMsg
	for _, raw := range msgs {
		if msg, ok := raw.(steerPromptResultMsg); ok {
			steerMsg = &msg
		}
	}
	require.NotNil(t, steerMsg)
	require.True(t, steerMsg.usedQueue)
	require.NoError(t, steerMsg.err)
	require.Empty(t, u.textarea.Value(), "the composer draft is cleared on submission")
	ws.mu.Lock()
	require.Len(t, ws.submitCalls, 1)
	require.Equal(t, workspace.QueueModeSteer, ws.submitCalls[0].mode)
	require.Equal(t, "sess", ws.submitCalls[0].sessionID)
	require.Equal(t, []workspace.QueueContentPart{{Type: "text", Text: "steer me"}}, ws.submitCalls[0].content)
	require.Empty(t, ws.steerCalls, "native queue steer must not use the ACP steer extension")
	ws.mu.Unlock()
	_, infoCmd := u.Update(*steerMsg)
	require.Contains(t, ansi.Strip(cmdText(infoCmd)), "Steered prompt")
	require.Equal(t, "new-item", steerMsg.itemID)
	echoed, ok := u.chat.MessageItem("new-item").(*chat.UserMessageItem)
	require.True(t, ok, "composer steer echoes the returned item ID")
	require.Equal(t, "steer me", echoed.Message().Content().Text)
	require.Empty(t, u.nativeQueue, "the steering placement row is not left in the panel")

	// Falls back to SteerHost when the native queue is unavailable.
	u2 := newFrameTestUI(t)
	ws.available = false
	u2.com.Workspace = ws
	u2.session = &session.Session{ID: "sess"}
	u2.agentReady = true
	u2.probedSession = "sess"
	u2.probedSessionBusy = true
	u2.textarea.SetValue("steer via acp")
	msgs = executeCmdMessages(u2.steerComposerPrompt())
	steerMsg = nil
	for _, raw := range msgs {
		if msg, ok := raw.(steerPromptResultMsg); ok {
			steerMsg = &msg
		}
	}
	require.NotNil(t, steerMsg)
	require.False(t, steerMsg.usedQueue)
	require.NoError(t, steerMsg.err)
	require.NotEmpty(t, steerMsg.itemID)
	require.True(t, strings.HasPrefix(steerMsg.itemID, "steer-local-"))
	_, _ = u2.Update(*steerMsg)
	fallbackEcho, ok := u2.chat.MessageItem(steerMsg.itemID).(*chat.UserMessageItem)
	require.True(t, ok, "the ACP steer fallback echoes locally")
	require.Equal(t, "steer via acp", fallbackEcho.Message().Content().Text)
	ws.mu.Lock()
	require.Equal(t, []string{"steer via acp"}, ws.steerCalls)
	require.Len(t, ws.submitCalls, 1, "no native submit when the queue is unavailable")
	ws.mu.Unlock()

	// Reports an honest error when no steer path is available.
	u3 := newFrameTestUI(t)
	u3.com.Workspace = &testWorkspace{cfg: &config.Config{}, agentReady: true}
	u3.session = &session.Session{ID: "sess"}
	u3.agentReady = true
	u3.probedSession = "sess"
	u3.probedSessionBusy = true
	u3.textarea.SetValue("nowhere to steer")
	msgs = executeCmdMessages(u3.steerComposerPrompt())
	var foundErr error
	for _, raw := range msgs {
		if msg, ok := raw.(steerPromptResultMsg); ok {
			foundErr = msg.err
		}
	}
	require.Error(t, foundErr)
	require.Contains(t, foundErr.Error(), "not supported")
}

func TestSteerComposerRequiresTurnInFlight(t *testing.T) {
	u, ws := newNativeQueueUI(t)
	u.probedSession = "sess"
	u.probedSessionBusy = false
	u.textarea.SetValue("steer me")
	cmd := u.steerComposerPrompt()
	require.NotNil(t, cmd)
	info, ok := cmd().(util.InfoMsg)
	require.True(t, ok)
	require.Contains(t, info.Msg, "No turn is in flight")
	ws.mu.Lock()
	require.Empty(t, ws.submitCalls)
	require.Empty(t, ws.steerCalls)
	ws.mu.Unlock()
	require.Equal(t, "steer me", u.textarea.Value(), "an unavailable steer keeps the draft")
}

func TestSteerComposerErrorShown(t *testing.T) {
	u, ws := newNativeQueueUI(t, queueTestItem("q1", workspace.QueuePlacementQueued, "keep me"))
	u.chat.ClearMessages()
	u.probedSession = "sess"
	u.probedSessionBusy = true
	u.textarea.SetValue("bad steer")
	ws.submitErr = errors.New("steer rejected")
	msgs := executeCmdMessages(u.steerComposerPrompt())
	var steerMsg *steerPromptResultMsg
	for _, raw := range msgs {
		if msg, ok := raw.(steerPromptResultMsg); ok {
			steerMsg = &msg
		}
	}
	require.NotNil(t, steerMsg)
	require.Error(t, steerMsg.err)
	_, cmd := u.Update(*steerMsg)
	result := executeCmdMessages(cmd)
	require.NotEmpty(t, result)
	require.Contains(t, result[0].(util.InfoMsg).Msg, "steer rejected")
	require.Len(t, u.nativeQueue, 1, "failure leaves the queue intact")
	require.Equal(t, "q1", u.nativeQueue[0].ID)
	require.Empty(t, transcriptIDs(u), "failure must not echo a bogus message")
	require.Equal(t, "bad steer", u.textarea.Value(), "failure restores the composer draft")
}

func TestNativeQueueInternalItemsHiddenAndNeverTargeted(t *testing.T) {
	u, ws := newNativeQueueUI(t,
		queueTestItem("q1", workspace.QueuePlacementQueued, "user queued"),
		queueTestItem("q2", workspace.QueuePlacementSteering, "user steering"),
		queueInternalItem("plan-notice", "The user switched this session to plan mode."),
	)
	require.Len(t, u.nativeQueue, 2, "only user prompts become queue rows")
	require.Equal(t, 2, u.queueCount())
	require.Equal(t, []string{"q1", "q2"}, []string{u.nativeQueue[0].ID, u.nativeQueue[1].ID})

	_ = u.View()
	require.NotContains(t, ansi.Strip(u.pillsView), "plan mode")

	// Steer and remove only ever target user-facing ids.
	msgs := executeCmdMessages(u.queueItemActionCmd(0, workspace.QueueActionSteer))
	require.Len(t, msgs, 1)
	result, ok := msgs[0].(queueActionResultMsg)
	require.True(t, ok)
	require.NoError(t, result.err)
	_, _ = u.Update(result)
	require.Len(t, u.nativeQueue, 1, "the steered queued row is removed")
	require.Equal(t, "q2", u.nativeQueue[0].ID)
	require.NotNil(t, u.chat.MessageItem("q1"))

	msgs = executeCmdMessages(u.queueItemActionCmd(0, workspace.QueueActionRemove))
	require.Len(t, msgs, 1)
	result, ok = msgs[0].(queueActionResultMsg)
	require.True(t, ok)
	require.NoError(t, result.err)
	_, _ = u.Update(result)
	require.Empty(t, u.nativeQueue)
	require.Zero(t, u.queueCount())

	// Clearing user prompts preserves the internal notice in the host cache.
	msgs = executeCmdMessages(u.clearNativeQueueCmd())
	require.Len(t, msgs, 1)
	result, ok = msgs[0].(queueActionResultMsg)
	require.True(t, ok)
	require.NoError(t, result.err)
	require.Equal(t, 1, result.cleared)
	_, _ = u.Update(result)
	require.Empty(t, u.nativeQueue)
	require.Zero(t, u.queueCount())
	ws.mu.Lock()
	require.Equal(t, []string{"sess"}, ws.clearCalls)
	require.Len(t, ws.items, 1)
	require.Equal(t, "plan-notice", ws.items[0].ID)
	require.True(t, ws.items[0].Internal)
	require.Len(t, ws.updateCalls, 2, "actions must not issue queue.update for internal items")
	for _, call := range ws.updateCalls {
		require.NotEqual(t, "plan-notice", call.itemID)
	}
	ws.mu.Unlock()
}

func TestNativeQueueHiddenButLegacyFallbackStillShows(t *testing.T) {
	u, _ := newNativeQueueUI(t) // no native items
	u.nativeQueueActive = false
	u.promptQueue.SetFetched([]string{"legacy queued prompt"})
	u.updateLayoutAndSize()
	_ = u.View()
	panel := ansi.Strip(u.pillsView)
	require.Contains(t, panel, "1 Queued")
	require.Contains(t, panel, "legacy queued prompt")
	require.NotContains(t, panel, "clear all")
}

func TestNativeQueuePanelActionHintsAreSeparateAndWrap(t *testing.T) {
	u, _ := newNativeQueueUI(t,
		queueTestItem("q1", workspace.QueuePlacementQueued, "first queued prompt"),
		queueTestItem("q2", workspace.QueuePlacementSteering, "steer this now"),
	)
	_ = u.View()

	panel := ansi.Strip(u.pillsView)
	lines := strings.Split(panel, "\n")
	var previewLine string
	actionLines := make([]string, 0, 4)
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.Contains(line, "first queued prompt"):
			previewLine = line
		case strings.Contains(line, "s steer") || strings.Contains(line, "e edit") || strings.Contains(line, "x remove"):
			actionLines = append(actionLines, trimmed)
		}
	}
	require.NotEmpty(t, previewLine)
	require.NotContains(t, previewLine, "steer", "action controls must not share the preview line")
	require.NotContains(t, previewLine, "edit")
	require.NotContains(t, previewLine, "remove")
	require.NotEmpty(t, actionLines)
	require.Contains(t, panel, "s steer")
	require.Contains(t, panel, "e edit")
	require.Contains(t, panel, "x remove")
	require.Contains(t, panel, "c clear all")
	require.Contains(t, panel, "↑/↓ select")

	queuedActions := strings.Join(actionLines[:max(1, len(actionLines)-1)], "\n")
	require.Contains(t, queuedActions, "s steer", "queued rows expose steer")
	require.Equal(t, 1, strings.Count(panel, "s steer"), "steering rows do not expose steer")

	for _, width := range []int{20, 30, 46, 80} {
		u.width = width
		u.height = 30
		u.updateLayoutAndSize()
		_ = u.View()
		narrow := ansi.Strip(u.pillsView)
		require.Contains(t, narrow, "s steer", "width %d must keep steer", width)
		require.Contains(t, narrow, "e edit", "width %d must keep edit", width)
		require.Contains(t, narrow, "x remove", "width %d must keep remove", width)
		require.Contains(t, narrow, "c clear all", "width %d must keep clear all", width)
		require.Equal(t, u.pillsAreaHeight(), strings.Count(u.pillsView, "\n")+1, "width %d height", width)
		for _, line := range strings.Split(narrow, "\n") {
			require.LessOrEqual(t, ansi.StringWidth(strings.TrimRight(line, " ")), u.layout.pills.Dx(),
				"width %d overflow: %q", width, line)
		}
		// Geometry matches painted rows: every action hit lies in its row.
		require.Len(t, u.queueRowRects, 3)
		for _, hit := range u.queueActionHits {
			require.False(t, hit.rect.Empty())
			require.True(t, hit.rect.In(u.pillsListArea))
			rowRect := u.queueRowRects[hit.row]
			require.True(t, hit.rect.Min.Y >= rowRect.Min.Y && hit.rect.Max.Y <= rowRect.Max.Y,
				"width %d action %s outside row rect", width, hit.action)
			if hit.row < len(u.nativeQueue) {
				require.GreaterOrEqual(t, rowRect.Dy(), 2, "two-line item rows")
			}
		}
	}
}

func TestNativeQueuePanelHintsFocusStateWithoutInterceptingEditor(t *testing.T) {
	u, ws := newNativeQueueUI(t, queueTestItem("q1", workspace.QueuePlacementQueued, "first"))
	u.focus = uiFocusEditor
	u.textarea.Focus()
	u.updateLayoutAndSize()
	_ = u.View()
	panel := ansi.Strip(u.pillsView)
	require.Contains(t, panel, "s steer")
	require.Contains(t, panel, "tab to focus")

	// Typing in the composer must never be intercepted by queue keys.
	_, _ = u.Update(tea.KeyPressMsg{Code: 's', Text: "s"})
	require.Equal(t, "s", u.textarea.Value())
	ws.mu.Lock()
	require.Empty(t, ws.updateCalls)
	ws.mu.Unlock()
	require.NotNil(t, u.chat)

	// Tab focuses chat, making the advertised keys reachable.
	_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	require.Equal(t, uiFocusMain, u.focus)
	_, cmd := u.Update(tea.KeyPressMsg{Code: 's', Text: "s"})
	msgs := executeCmdMessages(cmd)
	require.Len(t, msgs, 1)
	result, ok := msgs[0].(queueActionResultMsg)
	require.True(t, ok)
	require.Equal(t, workspace.QueueActionSteer, result.action)
	ws.mu.Lock()
	require.Len(t, ws.updateCalls, 1)
	ws.mu.Unlock()
}

func TestNativeQueueMouseClickFocusesListForKeyboard(t *testing.T) {
	u, _ := newNativeQueueUI(t,
		queueTestItem("q1", workspace.QueuePlacementQueued, "first"),
		queueTestItem("q2", workspace.QueuePlacementQueued, "second"),
	)
	u.focus = uiFocusEditor
	u.textarea.Focus()
	u.updateLayoutAndSize()
	_ = u.View()
	// Clicking the second row selects it and focuses chat for s/e/x/c.
	pt := image.Pt(u.queueRowRects[1].Min.X+2, u.queueRowRects[1].Min.Y)
	u.Update(tea.MouseClickMsg(tea.Mouse{X: pt.X, Y: pt.Y, Button: tea.MouseLeft}))
	require.Equal(t, 1, u.queueSelected)
	require.Equal(t, uiFocusMain, u.focus)
	_, cmd := u.Update(tea.KeyPressMsg{Code: 's', Text: "s"})
	msgs := executeCmdMessages(cmd)
	require.Len(t, msgs, 1)
	result, ok := msgs[0].(queueActionResultMsg)
	require.True(t, ok)
	require.Equal(t, "q2", result.itemID)
	require.Equal(t, workspace.QueueActionSteer, result.action)
}

func TestNativeQueueSteerEchoesAndDedupesStoredMessage(t *testing.T) {
	u, ws := newNativeQueueUI(t, queueTestItem("q1", workspace.QueuePlacementQueued, "steer me"))
	u.chat.ClearMessages()
	_ = u.View()
	msgs := executeCmdMessages(u.queueItemActionCmd(0, workspace.QueueActionSteer))
	require.Len(t, msgs, 1)
	result, ok := msgs[0].(queueActionResultMsg)
	require.True(t, ok)
	require.NoError(t, result.err)
	_, _ = u.Update(result)

	require.Empty(t, u.nativeQueue)
	item := u.chat.MessageItem("q1")
	require.NotNil(t, item, "per-item steer echoes immediately with the queue item ID")
	userItem, ok := item.(*chat.UserMessageItem)
	require.True(t, ok)
	require.Equal(t, "steer me", userItem.Message().Content().Text)
	require.Equal(t, "steer me", userItem.BlockText())
	actions, ok := blockMenuActions(item)
	require.True(t, ok)
	require.Contains(t, actions, dialog.MessageAction{Kind: dialog.MessageActionCopy, Label: "Copy", Text: "steer me"})

	// The durable stored user/message carries the same ID and must not double.
	_, cmd := u.Update(pubsub.Event[message.Message]{
		Type:    pubsub.CreatedEvent,
		Payload: userMessage("q1", "sess", "steer me"),
	})
	_ = executeCmdMessages(cmd)
	require.Equal(t, []string{"q1"}, transcriptIDs(u))
	require.Len(t, u.nativeQueue, 0)

	// A stale queue snapshot carrying the steered item as steering is hidden.
	ws.mu.Lock()
	ws.items = []workspace.QueueItem{
		queueTestItem("q1", workspace.QueuePlacementSteering, "steer me"),
		queueTestItem("q2", workspace.QueuePlacementQueued, "next"),
	}
	ws.mu.Unlock()
	_, _ = u.Update(workspace.QueueUpdate{SessionID: "sess"})
	require.Len(t, u.nativeQueue, 1)
	require.Equal(t, "q2", u.nativeQueue[0].ID)
}

func TestNativeQueueSteerFailureLeavesQueueAndNoBogusEcho(t *testing.T) {
	u, ws := newNativeQueueUI(t, queueTestItem("q1", workspace.QueuePlacementQueued, "keep me"))
	u.chat.ClearMessages()
	ws.updateErr = errors.New("steer rejected")
	msgs := executeCmdMessages(u.queueItemActionCmd(0, workspace.QueueActionSteer))
	require.Len(t, msgs, 1)
	result, ok := msgs[0].(queueActionResultMsg)
	require.True(t, ok)
	require.Error(t, result.err)
	cmd := u.applyQueueActionResult(result)
	require.Contains(t, ansi.Strip(cmdText(cmd)), "steer rejected")
	require.Len(t, u.nativeQueue, 1)
	require.Equal(t, "q1", u.nativeQueue[0].ID)
	require.Nil(t, u.chat.MessageItem("q1"))
	require.Empty(t, transcriptIDs(u))
}

func TestStoredQueuedFollowupMessageEchoesInTranscript(t *testing.T) {
	u, _ := newNativeQueueUI(t, queueTestItem("q1", workspace.QueuePlacementQueued, "follow up"))
	u.chat.ClearMessages()
	_ = u.View()
	// The durable user/message event for a queued followup arrives from the
	// workspace and appends as a normal user message once.
	_, cmd := u.Update(pubsub.Event[message.Message]{
		Type:    pubsub.CreatedEvent,
		Payload: userMessage("followup-id", "sess", "follow up"),
	})
	_ = executeCmdMessages(cmd)
	item, ok := u.chat.MessageItem("followup-id").(*chat.UserMessageItem)
	require.True(t, ok)
	require.Equal(t, "follow up", item.Message().Content().Text)
	require.Equal(t, []string{"followup-id"}, transcriptIDs(u))
}
