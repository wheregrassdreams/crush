package model

import (
	"context"
	"image"
	"slices"
	"strings"
	"testing"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"charm.land/catwalk/v3/pkg/catwalk"
	"github.com/charmbracelet/crush/internal/agent/notify"
	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/csync"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/permission"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/attachments"
	"github.com/charmbracelet/crush/internal/ui/chat"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

func TestCurrentModelSupportsImages(t *testing.T) {
	t.Parallel()

	t.Run("returns false when config is nil", func(t *testing.T) {
		t.Parallel()

		ui := newTestUIWithConfig(t, nil)
		require.False(t, ui.currentModelSupportsImages())
	})

	t.Run("returns false when coder agent is missing", func(t *testing.T) {
		t.Parallel()

		cfg := &config.Config{
			Providers: csync.NewMap[string, config.ProviderConfig](),
			Agents:    map[string]config.Agent{},
		}
		ui := newTestUIWithConfig(t, cfg)
		require.False(t, ui.currentModelSupportsImages())
	})

	t.Run("returns false when model is not found", func(t *testing.T) {
		t.Parallel()

		cfg := &config.Config{
			Providers: csync.NewMap[string, config.ProviderConfig](),
			Agents: map[string]config.Agent{
				config.AgentCoder: {Model: config.SelectedModelTypeLarge},
			},
		}
		ui := newTestUIWithConfig(t, cfg)
		require.False(t, ui.currentModelSupportsImages())
	})

	t.Run("returns true when current model supports images", func(t *testing.T) {
		t.Parallel()

		providers := csync.NewMap[string, config.ProviderConfig]()
		providers.Set("test-provider", config.ProviderConfig{
			ID: "test-provider",
			Models: []catwalk.Model{
				{ID: "test-model", Capabilities: catwalk.Capabilities{Vision: true}},
			},
		})

		cfg := &config.Config{
			Models: map[config.SelectedModelType]config.SelectedModel{
				config.SelectedModelTypeLarge: {
					Provider: "test-provider",
					Model:    "test-model",
				},
			},
			Providers: providers,
			Agents: map[string]config.Agent{
				config.AgentCoder: {Model: config.SelectedModelTypeLarge},
			},
		}

		ui := newTestUIWithConfig(t, cfg)
		require.True(t, ui.currentModelSupportsImages())
	})
}

func TestCurrentModelSupportsAudio(t *testing.T) {
	t.Parallel()

	t.Run("returns false when config is nil", func(t *testing.T) {
		t.Parallel()

		ui := newTestUIWithConfig(t, nil)
		require.False(t, ui.currentModelSupportsAudio())
	})

	t.Run("returns false when coder agent is missing", func(t *testing.T) {
		t.Parallel()

		cfg := &config.Config{
			Providers: csync.NewMap[string, config.ProviderConfig](),
			Agents:    map[string]config.Agent{},
		}
		ui := newTestUIWithConfig(t, cfg)
		require.False(t, ui.currentModelSupportsAudio())
	})

	t.Run("returns false when model is not found", func(t *testing.T) {
		t.Parallel()

		cfg := &config.Config{
			Providers: csync.NewMap[string, config.ProviderConfig](),
			Agents: map[string]config.Agent{
				config.AgentCoder: {Model: config.SelectedModelTypeLarge},
			},
		}
		ui := newTestUIWithConfig(t, cfg)
		require.False(t, ui.currentModelSupportsAudio())
	})

	t.Run("returns true when current model supports audio", func(t *testing.T) {
		t.Parallel()

		providers := csync.NewMap[string, config.ProviderConfig]()
		providers.Set("test-provider", config.ProviderConfig{
			ID: "test-provider",
			Models: []catwalk.Model{
				{ID: "test-model", Capabilities: catwalk.Capabilities{Audio: true}},
			},
		})

		cfg := &config.Config{
			Models: map[config.SelectedModelType]config.SelectedModel{
				config.SelectedModelTypeLarge: {
					Provider: "test-provider",
					Model:    "test-model",
				},
			},
			Providers: providers,
			Agents: map[string]config.Agent{
				config.AgentCoder: {Model: config.SelectedModelTypeLarge},
			},
		}

		ui := newTestUIWithConfig(t, cfg)
		require.True(t, ui.currentModelSupportsAudio())
	})

	t.Run("returns false when audio capability is unset", func(t *testing.T) {
		t.Parallel()

		providers := csync.NewMap[string, config.ProviderConfig]()
		providers.Set("test-provider", config.ProviderConfig{
			ID: "test-provider",
			Models: []catwalk.Model{
				{ID: "test-model", Capabilities: catwalk.Capabilities{Vision: true}},
			},
		})

		cfg := &config.Config{
			Models: map[config.SelectedModelType]config.SelectedModel{
				config.SelectedModelTypeLarge: {
					Provider: "test-provider",
					Model:    "test-model",
				},
			},
			Providers: providers,
			Agents: map[string]config.Agent{
				config.AgentCoder: {Model: config.SelectedModelTypeLarge},
			},
		}

		ui := newTestUIWithConfig(t, cfg)
		require.False(t, ui.currentModelSupportsAudio())
	})
}

func TestAttachmentsLimit(t *testing.T) {
	t.Parallel()

	newCfg := func(maxAttachments int) *config.Config {
		providers := csync.NewMap[string, config.ProviderConfig]()
		providers.Set("test-provider", config.ProviderConfig{
			ID: "test-provider",
			Models: []catwalk.Model{
				{ID: "test-model", MaxAttachments: maxAttachments},
			},
		})
		return &config.Config{
			Models: map[config.SelectedModelType]config.SelectedModel{
				config.SelectedModelTypeLarge: {
					Provider: "test-provider",
					Model:    "test-model",
				},
			},
			Providers: providers,
			Agents: map[string]config.Agent{
				config.AgentCoder: {Model: config.SelectedModelTypeLarge},
			},
		}
	}

	t.Run("no limit when the model does not set max_attachments", func(t *testing.T) {
		t.Parallel()

		ui := newTestUIWithConfig(t, newCfg(0))
		require.Zero(t, ui.currentModelMaxAttachments())
		require.False(t, ui.attachmentsLimitReached())
	})

	t.Run("limit reached when pending attachments hit max_attachments", func(t *testing.T) {
		t.Parallel()

		ui := newTestUIWithConfig(t, newCfg(2))
		ui.attachments = attachments.New(nil, attachments.Keymap{})
		require.False(t, ui.attachmentsLimitReached())

		ui.attachments.Update(message.Attachment{FileName: "a.png"})
		require.False(t, ui.attachmentsLimitReached())

		ui.attachments.Update(message.Attachment{FileName: "b.png"})
		require.True(t, ui.attachmentsLimitReached())
	})
}

func TestMouseMode(t *testing.T) {
	t.Parallel()

	t.Run("returns no mouse mode when disabled", func(t *testing.T) {
		t.Parallel()

		require.Equal(t, tea.MouseModeNone, mouseMode(false, false))
		require.Equal(t, tea.MouseModeNone, mouseMode(false, true))
	})

	t.Run("returns cell motion when enabled and no inline editor is active", func(t *testing.T) {
		t.Parallel()

		require.Equal(t, tea.MouseModeCellMotion, mouseMode(true, false))
	})

	t.Run("returns all motion when enabled and an inline editor is active", func(t *testing.T) {
		t.Parallel()

		require.Equal(t, tea.MouseModeAllMotion, mouseMode(true, true))
	})
}

func newTestUIWithConfig(t *testing.T, cfg *config.Config) *UI {
	t.Helper()

	return &UI{
		com: &common.Common{
			Workspace: &testWorkspace{cfg: cfg},
		},
	}
}

// testWorkspace is a minimal [workspace.Workspace] stub for unit tests.
type testWorkspace struct {
	workspace.Workspace
	cfg               *config.Config
	setMainCalledWith string
	updateCalls       int
	agentReady        bool
	agentBusy         bool
	runPrompts        []string
	permMode          permission.PermissionMode
	runHidden         []bool
	compactCalls      []bool
}

func (w *testWorkspace) Config() *config.Config {
	return w.cfg
}

func (w *testWorkspace) WorkingDir() string {
	return "/tmp/crush-test"
}

func (w *testWorkspace) AgentSetMain(agentID string) error {
	w.setMainCalledWith = agentID
	return nil
}

func (w *testWorkspace) UpdateAgentModel(context.Context) error {
	w.updateCalls++
	return nil
}

func (w *testWorkspace) PermissionMode() permission.PermissionMode {
	return w.permMode
}

func (w *testWorkspace) PermissionSetMode(mode permission.PermissionMode) {
	w.permMode = mode
}

func (w *testWorkspace) AgentIsReady() bool {
	return w.agentReady
}

func (w *testWorkspace) AgentIsBusy() bool {
	return w.agentBusy
}

func (w *testWorkspace) AgentReadyErr() error {
	if !w.agentReady {
		return workspace.ErrAgentNotInitialized
	}
	return nil
}

func (w *testWorkspace) AgentRun(ctx context.Context, _ string, prompt string, _ ...message.Attachment) error {
	w.runPrompts = append(w.runPrompts, prompt)
	w.runHidden = append(w.runHidden, message.HiddenUserMessage(ctx))
	return nil
}

func (w *testWorkspace) SetCompactMode(scope config.Scope, compact bool) error {
	w.compactCalls = append(w.compactCalls, compact)
	return nil
}

func TestDefaultKeyMapHasShiftTab(t *testing.T) {
	t.Parallel()

	km := DefaultKeyMap()
	require.Equal(t, []string{"shift+tab"}, km.ShiftTab.Keys())
}

func TestToggleInputMode(t *testing.T) {
	t.Parallel()
	ui, ws := newPlanUI(t, "sess-1")
	ui.mode = uiInputModeCode
	// The Shift+Tab cycle: code -> plan -> YOLO -> code. Only the input-mode
	// changes switch agents, which is what the update count tracks.
	for _, want := range []struct {
		mode    uiInputMode
		perm    permission.PermissionMode
		updates int
	}{
		{uiInputModePlan, permission.PermissionModeNormal, 1},
		{uiInputModeCode, permission.PermissionModeYolo, 2},
		{uiInputModeCode, permission.PermissionModeNormal, 2},
		{uiInputModePlan, permission.PermissionModeNormal, 3},
	} {
		applyModeSwitchMsg(ui, ui.toggleInputMode())
		require.Equal(t, want.mode, ui.mode)
		require.Equal(t, want.perm, ws.permMode)
		require.Equal(t, want.updates, ws.updateCalls)
	}
}

func newPlanUI(t *testing.T, sessionID string) (*UI, *testWorkspace) {
	t.Helper()
	sty := styles.CharmtonePantera()
	cfg := &config.Config{
		Providers: csync.NewMap[string, config.ProviderConfig](),
	}
	ws := &testWorkspace{cfg: cfg}
	var sess *session.Session
	if sessionID != "" {
		s := session.Session{ID: sessionID}
		sess = &s
	}
	com := &common.Common{
		Workspace: ws,
		Styles:    &sty,
	}
	u := &UI{
		com:      com,
		mode:     uiInputModePlan,
		textarea: textarea.New(),
		dialog:   dialog.NewOverlay(),
		session:  sess,
		chat:     NewChat(com, config.ScrollbarDefault),
	}
	u.status = NewStatus(com, u)
	return u, ws
}

// seedYolo puts the workspace and the UI's memoized permission mode in the
// same state the running UI keeps them in: every write goes through
// setPermissionMode, so the cache never trails the workspace.
func seedYolo(u *UI, ws *testWorkspace, on bool) {
	mode := permission.PermissionModeNormal
	if on {
		mode = permission.PermissionModeYolo
	}
	ws.PermissionSetMode(mode)
	u.permModeCache.set(mode)
}

// applyModeSwitchMsg runs a setInputMode command to completion the way the
// real event loop does: execute the async switch, then feed the resulting
// modeSwitchedMsg through the finalizer. Returns the finalizer's cmds so
// tests can execute them when they care about the queued work.
func applyModeSwitchMsg(u *UI, cmd tea.Cmd) []tea.Cmd {
	t := cmd()
	switched, ok := t.(modeSwitchedMsg)
	if !ok {
		return nil
	}
	u.modeSwitching = false
	return u.applyModeSwitch(switched)
}

func isPlanHandoffInline(u *UI) bool {
	_, ok := u.activeInline.(*dialog.PlanHandoffInline)
	return ok
}

func TestHandlePlanHandoff_MarkerOpensInline(t *testing.T) {
	t.Parallel()
	u, _ := newPlanUI(t, "sess-1")
	u.handlePlanHandoff(notify.RunComplete{
		SessionID: "sess-1",
		Text:      "Here is the plan.\n<!-- CRUSH_PLAN_READY -->",
	})
	require.True(t, isPlanHandoffInline(u))
}

func TestToggleSidebarKeyBinding(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	ws := &testWorkspace{cfg: &config.Config{
		Providers: csync.NewMap[string, config.ProviderConfig](),
	}}
	com := &common.Common{Workspace: ws, Styles: &sty}
	keyMap := DefaultKeyMap()
	att := attachments.New(nil, attachments.Keymap{
		DeleteMode: keyMap.Editor.AttachmentDeleteMode,
		DeleteAll:  keyMap.Editor.DeleteAllAttachments,
		Escape:     keyMap.Editor.Escape,
	})
	u := &UI{
		com:         com,
		keyMap:      keyMap,
		state:       uiChat,
		focus:       uiFocusSidebar,
		session:     &session.Session{ID: "sess-1"},
		chat:        NewChat(com, config.ScrollbarDefault),
		textarea:    textarea.New(),
		dialog:      dialog.NewOverlay(),
		attachments: att,
		width:       140,
		height:      45,
	}
	u.status = NewStatus(com, u)

	// Ctrl+b hides the sidebar and moves focus off it, persisting compact
	// mode.
	u.handleKeyPressMsg(tea.KeyPressMsg{Code: 'b', Mod: tea.ModCtrl})
	require.True(t, u.forceCompactMode)
	require.True(t, u.isCompact)
	require.Equal(t, uiFocusEditor, u.focus)
	require.Equal(t, []bool{true}, ws.compactCalls)

	// Ctrl+b again shows the sidebar.
	u.handleKeyPressMsg(tea.KeyPressMsg{Code: 'b', Mod: tea.ModCtrl})
	require.False(t, u.forceCompactMode)
	require.False(t, u.isCompact)
	require.Equal(t, []bool{true, false}, ws.compactCalls)

	// The binding is advertised in the help bar while the sidebar is
	// available.
	var shortHelp []string
	for _, b := range u.ShortHelp() {
		shortHelp = append(shortHelp, b.Help().Desc)
	}
	require.Contains(t, shortHelp, "toggle sidebar")

	var fullHelp []string
	for _, row := range u.FullHelp() {
		for _, b := range row {
			fullHelp = append(fullHelp, b.Help().Desc)
		}
	}
	require.Contains(t, fullHelp, "toggle sidebar")
}

func TestInitializeHelpListsQuitOnce(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	u.keyMap = DefaultKeyMap()
	u.attachments = attachments.New(nil, attachments.Keymap{})
	u.state = uiInitialize

	quits := func(binds []key.Binding) int {
		n := 0
		for _, b := range binds {
			if b.Help().Desc == "quit" {
				n++
			}
		}
		return n
	}
	require.Equal(t, 1, quits(u.ShortHelp()))
	require.Equal(t, 1, quits(slices.Concat(u.FullHelp()...)))
}

func TestHandlePlanHandoff_NoMarkerNoInline(t *testing.T) {
	t.Parallel()
	u, _ := newPlanUI(t, "sess-1")
	u.handlePlanHandoff(notify.RunComplete{
		SessionID: "sess-1",
		Text:      "Here is the plan without marker.",
	})
	require.Nil(t, u.activeInline)
}

func TestHandlePlanHandoff_MarkerInProseNoInline(t *testing.T) {
	t.Parallel()
	u, _ := newPlanUI(t, "sess-1")
	// The marker mentioned mid-sentence must not trigger a handoff; it
	// only counts when emitted on a line by itself.
	u.handlePlanHandoff(notify.RunComplete{
		SessionID: "sess-1",
		Text:      "I will end with <!-- CRUSH_PLAN_READY --> once the plan is done.",
	})
	require.Nil(t, u.activeInline)
}

func TestHandlePlanHandoff_MarkerOwnLineWithTrailingText(t *testing.T) {
	t.Parallel()
	u, _ := newPlanUI(t, "sess-1")
	// Marker on its own line still triggers even with trailing notes.
	u.handlePlanHandoff(notify.RunComplete{
		SessionID: "sess-1",
		Text:      "Here is the plan.\n<!-- CRUSH_PLAN_READY -->\nLet me know if anything is off.",
	})
	require.True(t, isPlanHandoffInline(u))
}

func TestHandlePlanHandoff_ErrorRunNoInline(t *testing.T) {
	t.Parallel()
	u, _ := newPlanUI(t, "sess-1")
	u.handlePlanHandoff(notify.RunComplete{
		SessionID: "sess-1",
		Text:      "plan\n<!-- CRUSH_PLAN_READY -->",
		Error:     "something went wrong",
	})
	require.Nil(t, u.activeInline)
}

func TestHandlePlanHandoff_CancelledRunNoInline(t *testing.T) {
	t.Parallel()
	u, _ := newPlanUI(t, "sess-1")
	u.handlePlanHandoff(notify.RunComplete{
		SessionID: "sess-1",
		Text:      "plan\n<!-- CRUSH_PLAN_READY -->",
		Cancelled: true,
	})
	require.Nil(t, u.activeInline)
}

func TestHandlePlanHandoff_SessionMismatchNoInline(t *testing.T) {
	t.Parallel()
	u, _ := newPlanUI(t, "sess-1")
	u.handlePlanHandoff(notify.RunComplete{
		SessionID: "sess-OTHER",
		Text:      "plan\n<!-- CRUSH_PLAN_READY -->",
	})
	require.Nil(t, u.activeInline)
}

func TestHandlePlanHandoff_CodeModeNoInline(t *testing.T) {
	t.Parallel()
	u, _ := newPlanUI(t, "sess-1")
	u.mode = uiInputModeCode
	u.handlePlanHandoff(notify.RunComplete{
		SessionID: "sess-1",
		Text:      "plan\n<!-- CRUSH_PLAN_READY -->",
	})
	require.Nil(t, u.activeInline)
}

func TestHandlePlanHandoff_DuplicateGuard(t *testing.T) {
	t.Parallel()
	u, _ := newPlanUI(t, "sess-1")
	rc := notify.RunComplete{
		SessionID: "sess-1",
		Text:      "plan\n<!-- CRUSH_PLAN_READY -->",
	}
	u.handlePlanHandoff(rc)
	require.True(t, isPlanHandoffInline(u))
	first := u.activeInline
	u.handlePlanHandoff(rc) // guard: must not replace the existing inline
	require.Same(t, first, u.activeInline)
}

func TestHandlePlanHandoff_RequestChangesSendsFeedbackInPlanMode(t *testing.T) {
	t.Parallel()
	u, ws := newPlanUI(t, "sess-1")
	ws.agentReady = true
	u.handlePlanHandoff(notify.RunComplete{
		SessionID: "sess-1",
		Text:      "Here is the plan.\n<!-- CRUSH_PLAN_READY -->",
	})

	inline, ok := u.activeInline.(*dialog.PlanHandoffInline)
	require.True(t, ok)
	require.NotNil(t, inline.OnRequestChanges)
	require.NotNil(t, inline.OnConfirm)

	cmd := inline.OnRequestChanges("Revise the scope")
	require.NotNil(t, cmd)
	require.Equal(t, uiInputModePlan, u.mode)

	batch, ok := cmd().(tea.BatchMsg)
	require.True(t, ok)
	for _, nested := range batch {
		if nested != nil {
			nested()
		}
	}
	require.Equal(t, []string{"Revise the scope"}, ws.runPrompts)
	require.Equal(t, uiInputModePlan, u.mode)
}

func TestPlanHandoffBlurPreservesAndRestoresInline(t *testing.T) {
	t.Parallel()

	u, _ := newPlanUI(t, "sess-1")
	u.keyMap = DefaultKeyMap()
	u.state = uiChat
	u.handlePlanHandoff(notify.RunComplete{
		SessionID: "sess-1",
		Text:      "Here is the plan.\n<!-- CRUSH_PLAN_READY -->",
	})
	inline := u.activeInline

	done, collapseCmd := inline.HandleKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	require.False(t, done)
	require.NotNil(t, collapseCmd)
	u.Update(collapseCmd())

	require.Same(t, inline, u.activeInline)
	require.Equal(t, uiFocusMain, u.focus)
	blurredHelp := u.ShortHelp()
	require.Equal(t, "focus editor", blurredHelp[0].Help().Desc)
	for _, binding := range blurredHelp {
		require.NotEqual(t, "confirm", binding.Help().Desc)
	}

	u.handleKeyPressMsg(tea.KeyPressMsg{Code: tea.KeyTab})
	require.Same(t, inline, u.activeInline)
	require.Equal(t, uiFocusEditor, u.focus)
	require.Equal(t, "confirm", u.ShortHelp()[1].Help().Desc)
}

func TestPlanHandoffCollapsedClickRestoresFocus(t *testing.T) {
	t.Parallel()

	u, _ := newPlanUI(t, "sess-1")
	u.state = uiChat
	u.handlePlanHandoff(notify.RunComplete{
		SessionID: "sess-1",
		Text:      "Here is the plan.\n<!-- CRUSH_PLAN_READY -->",
	})
	u.focusActiveInline(uiFocusMain)
	u.layout.editor = image.Rect(0, 5, 80, 7)

	u.handleClickFocus(tea.MouseClickMsg{X: 1, Y: 5})

	require.True(t, isPlanHandoffInline(u))
	require.Equal(t, uiFocusEditor, u.focus)
}

func TestPlanHandoffRequestChangesAllowsChatTextSelection(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	u.com.Workspace = &testWorkspace{cfg: &config.Config{
		Providers: csync.NewMap[string, config.ProviderConfig](),
	}}
	u.dialog = dialog.NewOverlay()
	u.attachments = attachments.New(nil, attachments.Keymap{})
	u.layout.main = image.Rect(0, 0, 60, 10)
	u.chat.SetSize(u.layout.main.Dx(), u.layout.main.Dy())
	u.chat.SetMessages(chat.NewAssistantMessageItem(u.com.Styles, &message.Message{
		ID:   "plan",
		Role: message.Assistant,
		Parts: []message.ContentPart{
			message.TextContent{Text: "Selectable plan text"},
		},
	}))

	inline := dialog.NewPlanHandoffInline(u.com)
	inline.SetFocused(true)
	inline.HandleKey(tea.KeyPressMsg{Code: 'n', Text: "n"})
	u.activeInline = inline
	u.focus = uiFocusEditor

	startY := -1
	for y := 0; y < u.layout.main.Dy(); y++ {
		if handled, _ := u.chat.HandleMouseDown(4, y); handled {
			startY = y
			break
		}
	}
	require.NotEqual(t, -1, startY, "expected selectable plan content in the chat viewport")

	u.Update(tea.MouseMotionMsg{X: 18, Y: startY})

	require.True(t, u.chat.HasHighlight(),
		"request changes must not suppress chat selection dragging")
}

func TestPlanHandoffRequestChangesRoutesEditorTextSelection(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	u.dialog = dialog.NewOverlay()
	inline := dialog.NewPlanHandoffInline(u.com)
	inline.SetFocused(true)
	inline.HandleKey(tea.KeyPressMsg{Code: 'n', Text: "n"})
	inline.HandlePaste(tea.PasteMsg{Content: "copy me"})
	u.activeInline = inline
	u.layout.editor = image.Rect(0, 10, 80, 10+inline.Height(80))
	scr := uv.NewScreenBuffer(80, u.layout.editor.Max.Y)
	inline.Draw(scr, u.layout.editor)

	u.Update(tea.MouseClickMsg{X: 4, Y: 12})
	u.Update(tea.MouseMotionMsg{X: 8, Y: 12})
	_, cmd := u.Update(tea.MouseReleaseMsg{X: 8, Y: 12})

	require.Equal(t, "copy", inline.SelectedText())
	require.NotNil(t, cmd)
}

func TestSetInputMode_SwitchesToCode(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{Providers: csync.NewMap[string, config.ProviderConfig]()}
	ws := &testWorkspace{cfg: cfg}
	u := &UI{
		com:      &common.Common{Workspace: ws},
		mode:     uiInputModePlan,
		textarea: textarea.New(),
	}
	applyModeSwitchMsg(u, u.setInputMode(uiInputModeCode))
	require.Equal(t, uiInputModeCode, u.mode)
	require.Equal(t, config.AgentCoder, ws.setMainCalledWith)
}

func TestSetInputMode_SwitchesToPlan(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{Providers: csync.NewMap[string, config.ProviderConfig]()}
	ws := &testWorkspace{cfg: cfg}
	u := &UI{
		com:      &common.Common{Workspace: ws},
		mode:     uiInputModeCode,
		textarea: textarea.New(),
	}
	applyModeSwitchMsg(u, u.setInputMode(uiInputModePlan))
	require.Equal(t, uiInputModePlan, u.mode)
	require.Equal(t, config.AgentPlan, ws.setMainCalledWith)
}

func TestToggleInputMode_BlockedWhileAgentBusy(t *testing.T) {
	t.Parallel()
	u, ws := newPlanUI(t, "sess-1")
	ws.agentReady = true
	ws.agentBusy = true
	// isAgentBusy reads the memoized cache, so seed it with the same value
	// the workspace stub reports.
	u.agentBusyCache.set(true)

	msg := u.toggleInputMode()()
	require.Equal(t, uiInputModePlan, u.mode, "mode must not change while the agent is busy")
	require.Empty(t, ws.setMainCalledWith)
	info, ok := msg.(util.InfoMsg)
	require.True(t, ok)
	require.Equal(t, util.InfoTypeWarn, info.Type)
}

func TestSetInputMode_TracksModeSwitching(t *testing.T) {
	t.Parallel()
	u, _ := newPlanUI(t, "sess-1")

	cmd := u.setInputMode(uiInputModeCode)
	require.True(t, u.modeSwitching, "flag must be set until the async model update completes")

	msg, ok := cmd().(modeSwitchedMsg)
	require.True(t, ok)
	require.NoError(t, msg.err)
	require.Equal(t, uiInputModeCode, msg.mode)
	require.Equal(t, permission.PermissionModeNormal, msg.perm)
}

func TestHandlePlanHandoff_SetsPendingPlan(t *testing.T) {
	t.Parallel()
	u, _ := newPlanUI(t, "sess-1")
	u.handlePlanHandoff(notify.RunComplete{
		SessionID: "sess-1",
		Text:      "plan\n<!-- CRUSH_PLAN_READY -->",
	})
	require.Equal(t, "sess-1", u.planReadySessionID)
}

func TestHandlePlanHandoff_DismissKeepsPendingAndReopens(t *testing.T) {
	t.Parallel()
	u, _ := newPlanUI(t, "sess-1")
	u.handlePlanHandoff(notify.RunComplete{
		SessionID: "sess-1",
		Text:      "plan\n<!-- CRUSH_PLAN_READY -->",
	})
	require.True(t, isPlanHandoffInline(u))

	// "Keep editing" dismisses the inline prompt but keeps the plan pending.
	u.activeInline = nil
	require.Equal(t, "sess-1", u.planReadySessionID)

	// Enter on an empty editor reopens the prompt via openPlanHandoff.
	u.openPlanHandoff()
	require.True(t, isPlanHandoffInline(u))
}

func TestPlanHandoffConfirm_ClearsPendingAndSwitchesMode(t *testing.T) {
	t.Parallel()
	u, ws := newPlanUI(t, "sess-1")
	ws.agentReady = true
	u.handlePlanHandoff(notify.RunComplete{
		SessionID: "sess-1",
		Text:      "plan\n<!-- CRUSH_PLAN_READY -->",
	})
	inline, ok := u.activeInline.(*dialog.PlanHandoffInline)
	require.True(t, ok)

	cmd := inline.OnConfirm(false)
	require.NotNil(t, cmd)
	// The switch is async: the mode only changes once the backend settles.
	require.Equal(t, uiInputModePlan, u.mode)
	cmds := applyModeSwitchMsg(u, cmd)
	require.Equal(t, uiInputModeCode, u.mode)
	require.Equal(t, config.AgentCoder, ws.setMainCalledWith)
	require.Empty(t, u.planReadySessionID)

	// The confirmed plan continues with a hidden implement prompt.
	for _, c := range cmds {
		if c == nil {
			continue
		}
		if batch, ok := c().(tea.BatchMsg); ok {
			for _, nested := range batch {
				if nested != nil {
					nested()
				}
			}
		}
	}
	require.Equal(t, []string{"Implement the plan."}, ws.runPrompts)
	require.Equal(t, []bool{true}, ws.runHidden)
}

func TestSendMessage_ClearsPendingPlan(t *testing.T) {
	t.Parallel()
	u, ws := newPlanUI(t, "sess-1")
	ws.agentReady = true
	u.setPlanReadyPending("sess-1")

	cmd := u.sendMessage("a new prompt that supersedes the plan")
	require.NotNil(t, cmd)
	require.Empty(t, u.planReadySessionID)
}

func TestResetPlanModeState(t *testing.T) {
	t.Parallel()
	u, ws := newPlanUI(t, "sess-1")
	u.setPlanReadyPending("sess-1")
	u.openPlanHandoff()
	require.True(t, isPlanHandoffInline(u))

	cmd := u.resetPlanModeState()
	require.NotNil(t, cmd)
	applyModeSwitchMsg(u, cmd)
	require.Equal(t, uiInputModeCode, u.mode)
	require.Equal(t, config.AgentCoder, ws.setMainCalledWith)
	require.Empty(t, u.planReadySessionID)
	require.Nil(t, u.activeInline)
}

func TestResetPlanModeState_NoopInCodeMode(t *testing.T) {
	t.Parallel()
	u, ws := newPlanUI(t, "sess-1")
	u.mode = uiInputModeCode

	cmd := u.resetPlanModeState()
	require.Nil(t, cmd)
	require.Equal(t, uiInputModeCode, u.mode)
	require.Empty(t, ws.setMainCalledWith)
}

// probeMainAgent applies a busy probe result reporting agent as the
// workspace's main agent, which is how another client's switch arrives.
func probeMainAgent(u *UI, agent string) []tea.Cmd {
	return u.applyBusyState(busyStateMsg{
		gen:   u.busyFetchGen,
		ready: true,
		model: workspace.AgentModel{Agent: agent},
	})
}

// Every client of a server workspace shares its main agent, so a switch to
// or from plan mode in one client must show in the others, or they would
// run the plan agent while claiming code mode (and the other way round).
func TestBusyProbeFollowsMainAgent(t *testing.T) {
	t.Parallel()
	u, ws := newPlanUI(t, "sess-1")
	u.mode = uiInputModeCode
	u.textarea.SetWidth(40)
	u.textarea.Focus()

	require.Empty(t, probeMainAgent(u, config.AgentPlan), "following must not switch the agent")
	require.Equal(t, uiInputModePlan, u.mode)
	require.Contains(t, u.textarea.View(), "⏸")
	require.Nil(t, u.activeInline, "following must not open the plan handoff")

	require.Empty(t, probeMainAgent(u, config.AgentCoder), "following must not switch the agent")
	require.Equal(t, uiInputModeCode, u.mode)
	require.NotContains(t, u.textarea.View(), "⏸")

	// A server too old to report the agent leaves the mode alone.
	u.mode = uiInputModePlan
	probeMainAgent(u, "")
	require.Equal(t, uiInputModePlan, u.mode)
	require.Empty(t, ws.setMainCalledWith)
}

// This client's own switch owns the mode until it lands, and a probe that
// read the agent before it landed must not switch the mode back.
func TestBusyProbeDoesNotOverrideLocalModeSwitch(t *testing.T) {
	t.Parallel()
	u, ws := newPlanUI(t, "sess-1")
	u.mode = uiInputModeCode
	stale := busyStateMsg{
		gen:   u.busyFetchGen,
		ready: true,
		model: workspace.AgentModel{Agent: config.AgentCoder},
	}

	cmd := u.setInputMode(uiInputModePlan)
	probeMainAgent(u, config.AgentPlan)
	require.Equal(t, uiInputModeCode, u.mode, "the switch in flight owns the mode")

	applyModeSwitchMsg(u, cmd)
	require.Equal(t, uiInputModePlan, u.mode)
	require.Equal(t, config.AgentPlan, ws.setMainCalledWith)

	u.applyBusyState(stale)
	require.Equal(t, uiInputModePlan, u.mode, "a probe from before the switch must not undo it")
}

// Leaving a session ends plan mode this client turned on, but not plan mode
// it only follows: the agent is shared, so switching it back would end
// planning in the client that turned it on.
func TestResetPlanModeState_KeepsFollowedPlanMode(t *testing.T) {
	t.Parallel()
	u, ws := newPlanUI(t, "sess-1")
	u.mode = uiInputModeCode
	probeMainAgent(u, config.AgentPlan)
	u.setPlanReadyPending("sess-1")

	require.Nil(t, u.resetPlanModeState())
	require.Equal(t, uiInputModePlan, u.mode)
	require.Empty(t, ws.setMainCalledWith)
	require.Empty(t, u.planReadySessionID, "the session's pending plan is still dropped")
}

func TestPlanHandoffExplicitPermissionMode(t *testing.T) {
	t.Parallel()
	for _, yolo := range []bool{false, true} {
		u, ws := newPlanUI(t, "sess-1")
		seedYolo(u, ws, !yolo)
		u.openPlanHandoff()
		inline := u.activeInline.(*dialog.PlanHandoffInline)
		cmd := inline.OnConfirm(yolo)
		require.Equal(t, yolo, ws.permMode != permission.PermissionModeNormal)
		require.Empty(t, ws.runPrompts, "wait for the coder model to finish switching")
		switched := cmd().(modeSwitchedMsg)
		require.NoError(t, switched.err)
		require.Equal(t, "sess-1", switched.continueSessionID)
	}
}

func TestPlanPromptIgnoresYOLO(t *testing.T) {
	t.Parallel()
	u, _ := newPlanUI(t, "sess-1")
	u.textarea.SetWidth(40)
	u.textarea.Focus()
	u.setEditorPrompt(permission.PermissionModeYolo)
	require.Contains(t, u.textarea.View(), "⏸")
	require.NotContains(t, u.textarea.View(), " ! ")
}

func TestGeneratedPlanContinuationIsHidden(t *testing.T) {
	t.Parallel()
	u, ws := newPlanUI(t, "sess-1")
	ws.agentReady = true
	for _, hidden := range []bool{true, false} {
		batch := u.sendMessageInternal("Implement the plan.", hidden)().(tea.BatchMsg)
		for _, cmd := range batch {
			if cmd != nil {
				cmd()
			}
		}
	}
	require.Equal(t, []bool{true, false}, ws.runHidden)
	require.Equal(t, []string{"Implement the plan.", "Implement the plan."}, ws.runPrompts)
}

// A permissive mode picked outside the cycle (Ctrl+Y, or sysadmin from the
// palette) closes the ring back to code; sysadmin is never a stop.
func TestToggleInputModeCycleCompletesFromExplicitMode(t *testing.T) {
	t.Parallel()
	for _, start := range []permission.PermissionMode{permission.PermissionModeYolo, permission.PermissionModeSysadmin} {
		u, ws := newPlanUI(t, "sess-1")
		u.mode = uiInputModeCode
		u.setPermissionMode(start)

		for _, want := range []struct {
			mode uiInputMode
			perm permission.PermissionMode
		}{
			{uiInputModeCode, permission.PermissionModeNormal},
			{uiInputModePlan, permission.PermissionModeNormal},
			{uiInputModeCode, permission.PermissionModeYolo},
		} {
			applyModeSwitchMsg(u, u.toggleInputMode())
			require.Equal(t, want.mode, u.mode)
			require.Equal(t, want.perm, ws.permMode)
		}
	}
}

// Leaving plan mode pulls the user into YOLO coding, but a session already
// on the sysadmin rung keeps it rather than being knocked down to YOLO.
func TestToggleInputModeKeepsSysadminLeavingPlan(t *testing.T) {
	t.Parallel()
	u, ws := newPlanUI(t, "sess-1")
	u.setPermissionMode(permission.PermissionModeSysadmin)

	applyModeSwitchMsg(u, u.toggleInputMode())
	require.Equal(t, uiInputModeCode, u.mode)
	require.Equal(t, permission.PermissionModeSysadmin, ws.permMode)
}

func TestSwitchPlanToYolo(t *testing.T) {
	t.Parallel()
	for _, carriedYolo := range []bool{false, true} {
		u, ws := newPlanUI(t, "sess-1")
		seedYolo(u, ws, carriedYolo)

		applyModeSwitchMsg(u, u.switchPlanToYolo())
		require.Equal(t, uiInputModeCode, u.mode, "activating YOLO leaves plan mode")
		require.Equal(t, permission.PermissionModeYolo, ws.permMode, "YOLO ends up enabled regardless of the carried state")
		require.Equal(t, config.AgentCoder, ws.setMainCalledWith)
	}
}

func TestStatusModeBadge(t *testing.T) {
	t.Parallel()
	u, _ := newPlanUI(t, "sess-1")
	s := &Status{com: u.com}
	for _, tc := range []struct {
		name  string
		mode  uiInputMode
		perm  permission.PermissionMode
		badge string
	}{
		{"code", uiInputModeCode, permission.PermissionModeNormal, ""},
		{"yolo", uiInputModeCode, permission.PermissionModeYolo, "YOLO MODE"},
		{"sysadmin", uiInputModeCode, permission.PermissionModeSysadmin, "SYSADMIN MODE"},
		{"plan wins", uiInputModePlan, permission.PermissionModeSysadmin, "PLAN MODE"},
	} {
		s.SetMode(tc.mode, tc.perm)
		require.Contains(t, ansi.Strip(s.modeBadge()), tc.badge, tc.name)
	}
}

// configHostWorkspace advertises agent-advertised config options and auth
// methods on top of the minimal test workspace.
type configHostWorkspace struct {
	testWorkspace
	options  []workspace.ConfigOption
	methods  []workspace.AuthMethod
	setCalls []string
}

func (w *configHostWorkspace) ConfigOptions() []workspace.ConfigOption { return w.options }

func (w *configHostWorkspace) SetConfigOption(_ context.Context, optionID, value string) error {
	w.setCalls = append(w.setCalls, optionID+"="+value)
	return nil
}

func (w *configHostWorkspace) AuthMethods() []workspace.AuthMethod { return w.methods }

func (w *configHostWorkspace) Authenticate(context.Context, string) error { return nil }

// newConfigHostUI builds a UI whose workspace advertises one agent model
// option with two values and whose local provider catalog is empty.
func newConfigHostUI(t *testing.T) (*UI, *configHostWorkspace) {
	t.Helper()
	sty := styles.CharmtonePantera()
	cfg := &config.Config{Providers: csync.NewMap[string, config.ProviderConfig]()}
	ws := &configHostWorkspace{
		testWorkspace: testWorkspace{cfg: cfg},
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
	u := &UI{
		com:    &common.Common{Workspace: ws, Styles: &sty},
		dialog: dialog.NewOverlay(),
	}
	return u, ws
}

func TestOpenModelsDialogBuildsFromConfigHost(t *testing.T) {
	t.Parallel()

	u, _ := newConfigHostUI(t)
	require.Nil(t, u.openModelsDialog(), "opening the picker is synchronous")

	d := u.dialog.Dialog(dialog.ModelsID)
	require.NotNil(t, d, "the picker must open from the agent's advertised options")

	scr := uv.NewScreenBuffer(100, 30)
	d.Draw(scr, image.Rect(0, 0, 100, 30))
	rendered := screenBufferText(scr)
	require.Contains(t, rendered, "Agent Model A")
	require.Contains(t, rendered, "Agent Model B")
	require.Contains(t, rendered, "Switch Model")
}

func TestOpenModelsDialogBeforeSessionExplains(t *testing.T) {
	t.Parallel()

	u, ws := newConfigHostUI(t)
	ws.options = nil

	cmd := u.openModelsDialog()
	require.NotNil(t, cmd, "with no advertised option the UI reports instead of opening")
	require.Nil(t, u.dialog.Dialog(dialog.ModelsID))

	msg, ok := cmd().(util.InfoMsg)
	require.True(t, ok)
	require.Contains(t, msg.Msg, "Start a conversation")
}

func TestHandleSelectConfigOptionUsesConfigHost(t *testing.T) {
	t.Parallel()

	u, ws := newConfigHostUI(t)
	cmd := u.handleSelectConfigOption(dialog.ActionSelectConfigOption{
		OptionID: "model",
		Value:    "agent/model-a",
	})
	require.NotNil(t, cmd)

	msg, ok := cmd().(configOptionSetMsg)
	require.True(t, ok)
	require.NoError(t, msg.err)
	require.Equal(t, []string{"model=agent/model-a"}, ws.setCalls)
}

// screenBufferText flattens a screen buffer into newline-separated rows.
func screenBufferText(scr uv.ScreenBuffer) string {
	bounds := scr.Bounds()
	rows := make([]string, bounds.Dy())
	for y := range bounds.Dy() {
		var b strings.Builder
		for x := range bounds.Dx() {
			if cell := scr.CellAt(x, y); cell != nil {
				b.WriteString(cell.Content)
			}
		}
		rows[y] = b.String()
	}
	return strings.Join(rows, "\n")
}
