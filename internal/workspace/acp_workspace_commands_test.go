package workspace

import (
	"context"
	"testing"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"
)

// waitForCommandsUpdate drains workspace events until the agent announces a
// command list for sessionID.
func waitForCommandsUpdate(t *testing.T, w *ACPWorkspace, sessionID string) CommandsUpdate {
	t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		select {
		case msg := <-w.events:
			update, ok := msg.(CommandsUpdate)
			if ok && update.SessionID == sessionID {
				return update
			}
		case <-timeout:
			t.Fatalf("timed out waiting for a commands update for %q", sessionID)
		}
	}
}

func TestACPWorkspaceCommands(t *testing.T) {
	w := newConfigTestWorkspace(t)
	ctx := context.Background()

	host, ok := any(w).(CommandHost)
	require.True(t, ok, "ACPWorkspace must advertise the command host capability")
	require.Empty(t, host.Commands("no-such-session"))

	sess, err := w.CreateSession(ctx, "commands test")
	require.NoError(t, err)

	// The mock agent advertises its command set right after session/new.
	update := waitForCommandsUpdate(t, w, sess.ID)
	require.Equal(t, sess.ID, update.SessionID)

	commands := host.Commands(sess.ID)
	require.Equal(t, []AgentCommand{
		{
			Name:        "review",
			Description: "Review the current diff",
			Hint:        "paths or refs to review",
		},
		{
			Name:        "test",
			Description: "Run the test suite",
		},
	}, commands)

	// An update carries the complete resulting set, so it replaces rather
	// than merges.
	w.applyUpdate(sess.ID, acpsdk.SessionUpdate{
		AvailableCommandsUpdate: &acpsdk.SessionAvailableCommandsUpdate{
			AvailableCommands: []acpsdk.AvailableCommand{
				{Name: "deploy", Description: "Deploy the app"},
			},
		},
	}, true)

	waitForCommandsUpdate(t, w, sess.ID)
	require.Equal(t, []AgentCommand{
		{Name: "deploy", Description: "Deploy the app"},
	}, host.Commands(sess.ID))
}
