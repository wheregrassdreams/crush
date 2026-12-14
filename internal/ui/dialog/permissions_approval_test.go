package dialog

import (
	"image"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/permission"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/styles"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
)

func newApprovalTestPermissions(t *testing.T, perm permission.PermissionRequest) *Permissions {
	t.Helper()
	s := styles.CharmtonePantera()
	com := &common.Common{Styles: &s}
	return NewPermissions(com, perm)
}

func agentPermissionOptions() []permission.PermissionOption {
	return []permission.PermissionOption{
		{ID: "allow-once", Name: "Allow once", Kind: permission.OptionKindAllowOnce},
		{ID: "allow-always", Name: "Always allow", Kind: permission.OptionKindAllowAlways},
		{ID: "reject-once", Name: "Reject once", Kind: permission.OptionKindRejectOnce},
		{ID: "reject-always", Name: "Always reject", Kind: permission.OptionKindRejectAlways},
	}
}

func diffToolCall() *permission.ToolCall {
	return &permission.ToolCall{
		Title: "Edit files",
		Kind:  "edit",
		Content: []permission.ToolCallContent{
			{
				Type: permission.ToolCallContentDiff,
				Diff: &permission.ToolCallDiff{
					Path:    "one.go",
					OldText: "one\ntwo\n",
					NewText: "one\nTWO\nthree\n",
				},
			},
			{
				Type: permission.ToolCallContentDiff,
				Diff: &permission.ToolCallDiff{
					Path:    "two.go",
					NewText: "brand new\n",
				},
			},
		},
	}
}

// TestPermissions_AgentOptionsUseLabelsAndExactIDs verifies that the dialog
// shows the agent's own labels and answers with the selected option ID.
func TestPermissions_AgentOptionsUseLabelsAndExactIDs(t *testing.T) {
	t.Parallel()

	p := newApprovalTestPermissions(t, permission.PermissionRequest{
		ID:       "perm-agent",
		ToolName: "edit",
		Options:  agentPermissionOptions(),
	})

	require.Len(t, p.buttonOpts(), 4, "every agent option becomes a button")
	buttons := ansi.Strip(p.renderButtonGroup("  "))
	for _, label := range []string{"Allow once", "Always allow", "Reject once", "Always reject"} {
		require.Contains(t, buttons, label)
	}

	// The cursor starts on the first approving option.
	require.Equal(t, 0, p.selectedOption)
	action := p.HandleMsg(tea.KeyPressMsg{Code: tea.KeyTab})
	require.Nil(t, action)
	require.Equal(t, 1, p.selectedOption)

	action = p.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	resp, ok := action.(ActionPermissionResponse)
	require.True(t, ok)
	require.Equal(t, "allow-always", resp.OptionID)
	require.Equal(t, PermissionAllowForSession, resp.Action)
}

// TestPermissions_NoOptionsKeepFallback applies the fallback path: an agent
// with no options gets the built-in buttons and no option ID on the wire.
func TestPermissions_NoOptionsKeepFallback(t *testing.T) {
	t.Parallel()

	p := newApprovalTestPermissions(t, permission.PermissionRequest{
		ID:       "perm-fallback",
		ToolName: "bash",
	})

	require.Len(t, p.buttonOpts(), len(permissionOptions))
	require.Equal(t, 0, p.selectedOption)

	action := p.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	resp, ok := action.(ActionPermissionResponse)
	require.True(t, ok)
	require.Equal(t, PermissionAllow, resp.Action)
	require.Empty(t, resp.OptionID, "the fallback has no agent option to send")
}

// TestPermissions_DiffCountsPerFile verifies the navigator data includes
// each file's additions and removals.
func TestPermissions_DiffCountsPerFile(t *testing.T) {
	t.Parallel()

	p := newApprovalTestPermissions(t, permission.PermissionRequest{
		ID:       "perm-diffs",
		ToolName: "edit",
		ToolCall: diffToolCall(),
	})

	require.Len(t, p.files, 2)
	require.Equal(t, "one.go", p.files[0].path)
	require.Equal(t, 2, p.files[0].additions)
	require.Equal(t, 1, p.files[0].removals)
	require.Equal(t, "two.go", p.files[1].path)
	require.Equal(t, 1, p.files[1].additions)
	require.Zero(t, p.files[1].removals)
}

// TestPermissions_RendersAgentDiffsAndNavigator verifies that the approval
// view shows the file navigator with counts and the selected file's diff.
func TestPermissions_RendersAgentDiffsAndNavigator(t *testing.T) {
	t.Parallel()

	p := newApprovalTestPermissions(t, permission.PermissionRequest{
		ID:       "perm-diffs",
		ToolName: "edit",
		ToolCall: diffToolCall(),
	})

	scr := uv.NewScreenBuffer(160, 50)
	p.Draw(scr, image.Rect(0, 0, 160, 50))
	text := ansi.Strip(scr.Render())

	require.Contains(t, text, "one.go", "the navigator lists the first file")
	require.Contains(t, text, "two.go", "the navigator lists the second file")
	require.Contains(t, text, "+2")
	require.Contains(t, text, "-1")
	require.Contains(t, text, "TWO", "the selected file's diff is visible")
	require.NotContains(t, text, "brand new", "only the selected file's diff is shown")
}

// TestPermissions_MultiFileKeyboardAndMouseNavigation verifies that arrow
// keys and clicking a navigator row switch the selected diff.
func TestPermissions_MultiFileKeyboardAndMouseNavigation(t *testing.T) {
	t.Parallel()

	p := newApprovalTestPermissions(t, permission.PermissionRequest{
		ID:       "perm-diffs",
		ToolName: "edit",
		ToolCall: diffToolCall(),
	})

	scr := uv.NewScreenBuffer(160, 50)
	p.Draw(scr, image.Rect(0, 0, 160, 50))
	require.Equal(t, 0, p.selectedFile)
	require.Len(t, p.fileRects, 2, "each navigator row is clickable")

	require.Nil(t, p.HandleMsg(tea.KeyPressMsg{Code: tea.KeyDown}))
	require.Equal(t, 1, p.selectedFile)
	require.Contains(t, ansi.Strip(p.renderFileNavigatorForTest()), "two.go")

	// Selecting the last file wraps to the first.
	require.Nil(t, p.HandleMsg(tea.KeyPressMsg{Code: tea.KeyDown}))
	require.Equal(t, 0, p.selectedFile)

	// Clicking the second navigator row selects that file.
	p.Draw(scr, image.Rect(0, 0, 160, 50))
	second := p.fileRects[1]
	require.Nil(t, p.HandleMsg(tea.MouseClickMsg(tea.Mouse{
		X:      second.rect.Min.X + 2,
		Y:      second.rect.Min.Y,
		Button: tea.MouseLeft,
	})))
	require.Equal(t, 1, p.selectedFile)

	p.Draw(scr, image.Rect(0, 0, 160, 50))
	text := ansi.Strip(p.viewport.View())
	require.Contains(t, text, "brand new", "the selected file's diff replaces the old one")
}

// renderFileNavigatorForTest renders the navigator at the dialog content
// width used by these tests.
func (p *Permissions) renderFileNavigatorForTest() string {
	navigator, _ := p.renderFileNavigator(120)
	return navigator
}

// TestPermissions_FileNavigatorWindowsAroundSelection verifies that a
// request touching many files keeps the selected one on screen.
func TestPermissions_FileNavigatorWindowsAroundSelection(t *testing.T) {
	t.Parallel()

	content := make([]permission.ToolCallContent, 10)
	for i := range content {
		content[i] = permission.ToolCallContent{
			Type: permission.ToolCallContentDiff,
			Diff: &permission.ToolCallDiff{
				Path:    "file" + strings.Repeat("x", i) + ".go",
				NewText: "line\n",
			},
		}
	}
	p := newApprovalTestPermissions(t, permission.PermissionRequest{
		ID:       "perm-many",
		ToolName: "edit",
		ToolCall: &permission.ToolCall{Content: content},
	})
	require.Len(t, p.files, 10)

	p.selectedFile = 8
	navigator, hits := p.renderFileNavigator(120)
	require.Len(t, hits, maxVisibleFileRows)
	plain := ansi.Strip(navigator)
	require.Contains(t, plain, p.files[8].path,
		"the selected file stays in the visible window")
	require.NotContains(t, plain, p.files[0].path)
}
