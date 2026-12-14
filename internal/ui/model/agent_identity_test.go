package model

import (
	"image"
	"strings"
	"testing"

	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/chat"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/ui/styles"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stretchr/testify/require"
)

// agentProfileWorkspace adds the negotiated agent-profile capability to the
// minimal test workspace.
type agentProfileWorkspace struct {
	testWorkspace
	name        string
	title       string
	version     string
	profileID   string
	nativeQueue bool
	extensions  []string
	skillPrefix string
}

func (w *agentProfileWorkspace) AgentIdentity() (string, string, string, string, bool) {
	return w.name, w.title, w.version, w.profileID, w.nativeQueue
}

func (w *agentProfileWorkspace) AgentExtensions() []string { return w.extensions }

func (w *agentProfileWorkspace) AgentSkillPrefix() string { return w.skillPrefix }

func newAgentProfileWorkspace() *agentProfileWorkspace {
	return &agentProfileWorkspace{
		testWorkspace: testWorkspace{cfg: &config.Config{}},
		name:          "Claude Code",
		title:         "Claude Code",
		version:       "1.2.3",
		profileID:     "claude-code",
		nativeQueue:   false,
		extensions:    []string{"steer"},
		skillPrefix:   "skill:",
	}
}

func TestFormatAgentIdentity(t *testing.T) {
	t.Parallel()

	out := formatAgentIdentity("Claude Code", "Claude Code", "1.2.3", "claude-code", []string{"queue", "steer"}, true)
	require.Contains(t, out, "Name:       Claude Code")
	require.Contains(t, out, "Title:      Claude Code")
	require.Contains(t, out, "Version:    1.2.3")
	require.Contains(t, out, "Profile:    claude-code")
	require.Contains(t, out, "Extensions: queue, steer")
	require.Contains(t, out, "Native queue: on")

	out = formatAgentIdentity("", "", "", "generic", nil, false)
	require.Contains(t, out, "Name:       unknown")
	require.Contains(t, out, "Title:      unknown")
	require.Contains(t, out, "Version:    unknown")
	require.Contains(t, out, "Extensions: none")
	require.Contains(t, out, "Native queue: off")
}

// TestOpenCommandsDialogShowsAgentEntry proves the palette exposes the local
// identity report instead of sending a prompt.
func TestOpenCommandsDialogShowsAgentEntry(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	ws := newAgentProfileWorkspace()
	u := &UI{
		com:    &common.Common{Workspace: ws, Styles: &sty},
		dialog: dialog.NewOverlay(),
	}

	require.Nil(t, u.openCommandsDialog(), "opening the palette is synchronous")
	d := u.dialog.Dialog(dialog.CommandsID)
	require.NotNil(t, d)

	area := image.Rect(0, 0, 120, 40)
	scr := uv.NewScreenBuffer(120, 40)
	// Draw once so the list learns its viewport height, then scroll to the
	// end: the client command list outgrew the palette, so the identity
	// entry starts below the fold.
	d.Draw(scr, area)
	d.HandleMsg(common.CoalescedWheelMsg{DeltaY: 1 << 10})
	scr = uv.NewScreenBuffer(120, 40)
	d.Draw(scr, area)
	require.Contains(t, screenBufferText(scr), "Agent")
}

// TestShowAgentIdentityRendersLocalNote checks the /agent report becomes a
// transcript note with every negotiated field, without a workspace call.
func TestShowAgentIdentityRendersLocalNote(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	ws := newAgentProfileWorkspace()
	ws.nativeQueue = true
	ws.extensions = []string{"queue", "steer"}
	com := &common.Common{Workspace: ws, Styles: &sty}
	u := &UI{
		com:     com,
		chat:    NewChat(com, ""),
		session: &session.Session{ID: "sess-1"},
	}

	require.Nil(t, u.showAgentIdentity(), "the note is synchronous")
	require.Equal(t, 1, u.chat.Len())

	item, ok := u.chat.MessageItemAt(0).(*chat.NoticeItem)
	require.True(t, ok, "the report is a local notice item")
	rendered := item.RawRender(100)
	require.Contains(t, rendered, "Name:       Claude Code")
	require.Contains(t, rendered, "Profile:    claude-code")
	require.Contains(t, rendered, "Extensions: queue, steer")
	require.Contains(t, rendered, "Native queue: on")
	require.Empty(t, ws.runPrompts, "identity never reaches the agent")
}

func TestHandleAgentCommand(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	ws := newAgentProfileWorkspace()
	com := &common.Common{Workspace: ws, Styles: &sty}
	u := &UI{com: com, chat: NewChat(com, ""), session: &session.Session{ID: "sess-1"}}

	cmd, handled := u.handleAgentCommand("  /AGENT ")
	require.True(t, handled)
	require.Nil(t, cmd)
	require.Equal(t, 1, u.chat.Len())

	_, handled = u.handleAgentCommand("/agent extra")
	require.False(t, handled, "only the exact command is intercepted")

	plain := &UI{com: &common.Common{Workspace: &testWorkspace{cfg: &config.Config{}}, Styles: &sty}}
	_, handled = plain.handleAgentCommand("/agent")
	require.False(t, handled, "workspaces without the capability keep the normal send path")
}

func TestFormatAgentIdentityTrims(t *testing.T) {
	t.Parallel()

	out := formatAgentIdentity("  ", "", "", "generic", nil, false)
	require.False(t, strings.Contains(out, "Name:         "))
}
