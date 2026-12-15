package workspace

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestACPWorkspaceSessionCutUnsupported pins the honest degradation: standard
// ACP has no fork-at-seq or rewind, so the workspace reports the capability
// unavailable and both operations return ErrACPUnsupported instead of
// fabricating a local cut.
func TestACPWorkspaceSessionCutUnsupported(t *testing.T) {
	t.Parallel()

	w := &ACPWorkspace{}
	require.False(t, w.CanCutSession())

	_, err := w.ForkSessionFrom(context.Background(), "parent", "msg-user")
	require.ErrorIs(t, err, ErrACPUnsupported)

	_, _, err = w.RewindSessionTo(context.Background(), "parent", "msg-user")
	require.ErrorIs(t, err, ErrACPUnsupported)
}
