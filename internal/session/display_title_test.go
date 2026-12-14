package session

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDisplayTitle(t *testing.T) {
	t.Parallel()

	require.Equal(t, "agent title", DisplayTitle(Session{ID: "abc", Title: "agent title"}))
	require.Equal(t, "agent title", DisplayTitle(Session{ID: "abc", Title: "  agent title  "}))

	untitled := DisplayTitle(Session{ID: "abc"})
	require.True(t, len(untitled) > len("session "))
	require.Equal(t, "session "+HashID("abc")[:7], untitled)

	withCwd := DisplayTitle(Session{ID: "abc", Cwd: "/home/clover/projects/crush"})
	require.Equal(t, "crush · "+HashID("abc")[:7], withCwd)

	// A root cwd has no basename to stand in for the title.
	require.Equal(t, "session "+HashID("abc")[:7], DisplayTitle(Session{ID: "abc", Cwd: "/"}))

	require.Equal(t, "Untitled Session", DisplayTitle(Session{}))
}
