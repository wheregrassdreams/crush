package workspace

import (
	"context"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/pubsub"
	"github.com/charmbracelet/crush/internal/session"
)

func newUsageWorkspace() *ACPWorkspace {
	return &ACPWorkspace{
		sessions: map[string]session.Session{"sess": {ID: "sess"}},
		usage:    map[string]SessionUsage{},
		events:   make(chan tea.Msg, 16),
	}
}

func TestACPWorkspaceUsageFold(t *testing.T) {
	t.Parallel()

	w := newUsageWorkspace()
	w.applyUpdate("sess", acpsdk.SessionUpdate{
		UsageUpdate: &acpsdk.SessionUsageUpdate{
			Used: 1234,
			Size: 200000,
			Cost: &acpsdk.Cost{Amount: 0.0123, Currency: "USD"},
		},
	}, true)

	host, ok := any(w).(UsageHost)
	require.True(t, ok, "ACPWorkspace must advertise the usage host capability")
	usage, reported := host.Usage("sess")
	require.True(t, reported)
	require.Equal(t, SessionUsage{Used: 1234, Size: 200000, Cost: 0.0123, Currency: "USD"}, usage)
	_, reported = host.Usage("other")
	require.False(t, reported, "an unknown session has no usage")

	w.mu.Lock()
	sess := w.sessions["sess"]
	w.mu.Unlock()
	require.Equal(t, int64(1234), sess.PromptTokens)
	require.Zero(t, sess.CompletionTokens)
	require.InDelta(t, 0.0123, sess.Cost, 1e-9)

	// The sidebar redraws from the session event.
	var updated pubsub.Event[session.Session]
	found := false
	for !found {
		select {
		case msg := <-w.events:
			updated, found = msg.(pubsub.Event[session.Session])
		default:
			t.Fatal("no session update was emitted for usage")
		}
	}
	require.Equal(t, int64(1234), updated.Payload.PromptTokens)

	// A cost omitted from a later update leaves the last reported cost in
	// place, because ACP documents cost as optional, not as zero.
	w.applyUpdate("sess", acpsdk.SessionUpdate{
		UsageUpdate: &acpsdk.SessionUsageUpdate{Used: 500, Size: 200000},
	}, true)
	usage, reported = host.Usage("sess")
	require.True(t, reported)
	require.Equal(t, int64(500), usage.Used)
	require.InDelta(t, 0.0123, usage.Cost, 1e-9)
	require.Equal(t, "USD", usage.Currency)
}

func TestACPWorkspaceUsageReplayDoesNotEmit(t *testing.T) {
	t.Parallel()

	w := newUsageWorkspace()
	w.applyUpdate("sess", acpsdk.SessionUpdate{
		UsageUpdate: &acpsdk.SessionUsageUpdate{Used: 10, Size: 100},
	}, false)

	usage, reported := w.Usage("sess")
	require.True(t, reported)
	require.Equal(t, int64(10), usage.Used)
	require.Empty(t, w.events, "a replayed usage update must not re-announce the session")
}

// TestACPWorkspaceUsageFromAgent proves the mock's usage_update reaches the
// capability and the session fields through the real socket.
func TestACPWorkspaceUsageFromAgent(t *testing.T) {
	t.Setenv("ACP_MOCK_USAGE", "1")
	w := newConfigTestWorkspace(t)
	ctx := context.Background()

	sess, err := w.CreateSession(ctx, "usage test")
	require.NoError(t, err)
	require.NoError(t, w.SetCurrentSession(ctx, sess.ID))
	require.NoError(t, w.AgentRun(ctx, sess.ID, "report usage"))

	deadline := time.After(60 * time.Second)
	for {
		usage, reported := w.Usage(sess.ID)
		if reported && usage.Used == 1234 {
			require.Equal(t, int64(200000), usage.Size)
			require.InDelta(t, 0.0123, usage.Cost, 1e-9)
			require.Equal(t, "USD", usage.Currency)
			return
		}
		select {
		case <-deadline:
			t.Fatal("the agent's usage_update never reached the workspace")
		case <-time.After(20 * time.Millisecond):
		}
	}
}
