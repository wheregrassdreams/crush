package model

import (
	"fmt"
	"testing"

	"charm.land/bubbles/v2/textarea"
	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/ui/attachments"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/completions"
	"github.com/charmbracelet/crush/internal/ui/dialog"
)

// newThemeTestUI builds a UI with every component a theme switch restyles,
// over a stub workspace serving cfg.
func newThemeTestUI(t testing.TB, cfg *config.Config) *UI {
	t.Helper()
	if cfg == nil {
		cfg = &config.Config{Options: &config.Options{TUI: &config.TUIOptions{}}}
	}
	com := common.DefaultCommon(&themeTestWorkspace{testWorkspace: testWorkspace{cfg: cfg}})
	keyMap := DefaultKeyMap()
	u := &UI{
		com:      com,
		keyMap:   keyMap,
		dialog:   dialog.NewOverlay(),
		header:   newHeader(com),
		chat:     NewChat(com, config.ScrollbarDefault),
		textarea: textarea.New(),
		completions: completions.New(
			com.Styles.Completions.Normal,
			com.Styles.Completions.Focused,
			com.Styles.Completions.Hovered,
			com.Styles.Completions.Match,
		),
		attachments: attachments.New(attachments.NewRenderer(com.Styles.Attachments), attachments.Keymap{
			DeleteMode: keyMap.Editor.AttachmentDeleteMode,
			DeleteAll:  keyMap.Editor.DeleteAllAttachments,
			Escape:     keyMap.Editor.Escape,
		}),
		isTransparent: cfg.Options.TUI.IsTransparent(),
	}
	u.status = NewStatus(com, u)
	return u
}

// themeTestWorkspace is a [testWorkspace] whose config writes land in its
// config, the way they do once a real workspace reloads.
type themeTestWorkspace struct {
	testWorkspace
	setFields []string
}

func (w *themeTestWorkspace) SetConfigField(_ config.Scope, key string, value any) error {
	w.setFields = append(w.setFields, fmt.Sprintf("%s=%v", key, value))
	switch key {
	case "options.tui.active_theme":
		w.cfg.Options.TUI.ActiveTheme = value.(string)
	case "options.tui.transparent":
		w.cfg.Options.TUI.Transparent = new(value.(bool))
	}
	return nil
}
