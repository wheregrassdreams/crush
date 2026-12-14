package dialog

import (
	"errors"
	"image"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/crush/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stretchr/testify/require"
)

func TestAuthDialogLoadingErrorAndCancel(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	d := NewAuth(&common.Common{Styles: &sty}, []workspace.AuthMethod{
		{ID: "browser", Name: "Sign in with browser"},
	})

	cmd := d.BeginAuth("browser")
	require.NotNil(t, cmd, "starting auth starts the spinner")
	require.True(t, d.Loading())

	scr := uv.NewScreenBuffer(100, 30)
	area := image.Rect(0, 0, 100, 30)
	d.Draw(scr, area)
	rendered := screenText(scr)
	require.Contains(t, rendered, "Signing in with Sign in with browser")
	require.Contains(t, rendered, "cancel")

	action := d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEscape})
	_, ok := action.(ActionCancelAuth)
	require.True(t, ok, "esc cancels in-flight auth, got %T", action)

	d.SetAuthError(errors.New("provider rejected\x1b[31m\nretry later"))
	require.False(t, d.Loading())
	require.Contains(t, d.Error(), "provider rejected")
	require.NotContains(t, d.Error(), "\x1b[31m")

	scr = uv.NewScreenBuffer(100, 30)
	d.Draw(scr, area)
	rendered = screenText(scr)
	require.Contains(t, rendered, "provider rejected")
	require.Contains(t, rendered, "retry later")
}
