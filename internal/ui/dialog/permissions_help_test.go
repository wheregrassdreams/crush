package dialog

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPermissionsEscapeHelpSaysDeny(t *testing.T) {
	t.Parallel()

	p := newTestPermissions(t)
	var found bool
	for _, b := range p.ShortHelp() {
		if b.Help().Key != "esc" {
			continue
		}
		found = true
		require.Equal(t, "deny", b.Help().Desc, "esc denies the request, so the help must say so")
	}
	require.True(t, found, "the esc binding must be in the permission help")
	for _, row := range p.FullHelp() {
		for _, b := range row {
			require.NotEqual(t, "exit", b.Help().Desc)
		}
	}
}
