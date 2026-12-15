package model

import (
	"strings"
	"testing"

	"github.com/charmbracelet/crush/internal/capability"
	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/chat"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
	"github.com/stretchr/testify/require"
)

// compactionHostWorkspace adds agent-initiated compaction state to the
// minimal test workspace.
type compactionHostWorkspace struct {
	testWorkspace
	compactions []workspace.Compaction
}

func (w *compactionHostWorkspace) Compactions(string) []workspace.Compaction {
	return w.compactions
}

func newCompactionUI(ws *compactionHostWorkspace) *UI {
	sty := styles.CharmtonePantera()
	u := newTestUI()
	u.com.Workspace = ws
	u.com.Styles = &sty
	u.session = &session.Session{ID: "s1", Title: "Compaction"}
	u.state = uiChat
	return u
}

// TestSyncCompactionsTranscript pins the card lifecycle: an in-progress card
// appears, a completed patch updates the same item in place, and the card is
// removed when no compaction exists.
func TestSyncCompactionsTranscript(t *testing.T) {
	t.Parallel()

	ws := &compactionHostWorkspace{
		testWorkspace: testWorkspace{cfg: &config.Config{}},
	}
	u := newCompactionUI(ws)
	require.Nil(t, u.chat.MessageItem(chat.CompactionItemID("cmp-1")),
		"no card exists before the agent reports a compaction")

	ws.compactions = []workspace.Compaction{{
		ID:     "cmp-1",
		Status: workspace.CompactionInProgress,
	}}
	u.syncCompactions("s1")

	item, ok := u.chat.MessageItem(chat.CompactionItemID("cmp-1")).(*chat.CompactionItem)
	require.True(t, ok, "an in-progress compaction must render a card")
	require.True(t, item.Spinning())
	require.Equal(t, chat.CompactionInProgress, item.Data().Status)

	ws.compactions[0] = workspace.Compaction{
		ID:      "cmp-1",
		Status:  workspace.CompactionCompleted,
		Summary: []workspace.CompactionSummaryBlock{{Text: "kept context"}},
	}
	u.syncCompactions("s1")

	updated, ok := u.chat.MessageItem(chat.CompactionItemID("cmp-1")).(*chat.CompactionItem)
	require.True(t, ok)
	require.Same(t, item, updated, "a status update patches the card in place")
	require.False(t, updated.Spinning())
	require.Equal(t, chat.CompactionCompleted, updated.Data().Status)
	require.Equal(t, "kept context", updated.Data().Summary)

	ws.compactions = nil
	u.syncCompactions("s1")
	require.Nil(t, u.chat.MessageItem(chat.CompactionItemID("cmp-1")),
		"a cleared compaction removes its card")

	// Another session's update must not touch the visible transcript.
	ws.compactions = []workspace.Compaction{{ID: "cmp-2", Status: workspace.CompactionInProgress}}
	u.syncCompactions("other")
	require.Nil(t, u.chat.MessageItem(chat.CompactionItemID("cmp-2")))
}

// TestSetSessionMessagesRestoresCompactionCard proves opening a session
// rebuilds the card from workspace state, which is how a replayed or
// resumed session keeps its compaction after the transcript is replaced.
func TestSetSessionMessagesRestoresCompactionCard(t *testing.T) {
	t.Parallel()

	ws := &compactionHostWorkspace{
		testWorkspace: testWorkspace{cfg: &config.Config{}},
		compactions: []workspace.Compaction{{
			ID:      "cmp-1",
			Status:  workspace.CompactionCompleted,
			Summary: []workspace.CompactionSummaryBlock{{Text: "replayed summary"}},
		}},
	}
	u := newCompactionUI(ws)

	_ = u.setSessionMessages(nil)
	item, ok := u.chat.MessageItem(chat.CompactionItemID("cmp-1")).(*chat.CompactionItem)
	require.True(t, ok, "the card is rebuilt when the session transcript is loaded")
	require.Equal(t, chat.CompactionCompleted, item.Data().Status)
	require.Equal(t, "replayed summary", item.Data().Summary)
}

// TestCompactionStatesJoinChunks proves chunks are concatenated in order,
// without injecting presentation separators between streamed fragments.
func TestCompactionStatesJoinChunks(t *testing.T) {
	t.Parallel()

	ws := &compactionHostWorkspace{
		testWorkspace: testWorkspace{cfg: &config.Config{}},
		compactions: []workspace.Compaction{{
			ID:     "cmp-1",
			Status: workspace.CompactionCompleted,
			Summary: []workspace.CompactionSummaryBlock{
				{Text: "part one"},
				{Text: " part two"},
			},
		}},
	}
	u := newCompactionUI(ws)
	states := u.compactionStates()
	require.Len(t, states, 1)
	require.Equal(t, "part one part two", states[0].Summary)
}

// commandHostCompactionWorkspace combines the agent command list with the
// minimal workspace so command semantics can be tested without an agent.
type commandHostCompactionWorkspace struct {
	testWorkspace
	commands []workspace.AgentCommand
}

func (w *commandHostCompactionWorkspace) Commands(string) []workspace.AgentCommand {
	return w.commands
}

func (w *commandHostCompactionWorkspace) Resolve(action workspace.Action) (workspace.Strategy, error) {
	return w.ResolveForSession(action, "")
}

func (w *commandHostCompactionWorkspace) ResolveForSession(action workspace.Action, _ string) (workspace.Strategy, error) {
	if action != workspace.ActionCompact {
		return workspace.Strategy{}, &capability.UnavailableError{
			Capability: string(action),
			Observation: capability.Observation{
				State:  capability.Unknown,
				Source: capability.SourceDefault,
				Reason: "not expected in this test",
			},
		}
	}
	for _, command := range w.commands {
		if strings.EqualFold(strings.TrimSpace(command.Name), "compact") {
			return workspace.Strategy{
				Kind:    workspace.StrategyCompactCommand,
				Command: command.Name,
			}, nil
		}
	}
	return workspace.Strategy{}, &capability.UnavailableError{
		Capability: "command.compact",
		Observation: capability.Observation{
			State:  capability.Denied,
			Source: capability.SourceSession,
			Reason: "no compaction command",
		},
	}
}

func newCommandUI(ws *commandHostCompactionWorkspace) *UI {
	sty := styles.CharmtonePantera()
	u := newTestUI()
	u.com.Workspace = ws
	u.com.Styles = &sty
	u.session = &session.Session{ID: "s1", Title: "Compaction"}
	u.state = uiChat
	return u
}

// TestCompactConversationInsertsAdvertisedCommand proves the action uses the
// exact advertised command name and the ordinary agent-command insertion
// path, so the agent owns execution and the frontend sends nothing itself.
func TestCompactConversationInsertsAdvertisedCommand(t *testing.T) {
	t.Parallel()

	ws := &commandHostCompactionWorkspace{
		testWorkspace: testWorkspace{cfg: &config.Config{}},
		commands: []workspace.AgentCommand{
			{Name: "review"},
			{Name: "Compact", Hint: "optional instructions"},
		},
	}
	u := newCommandUI(ws)

	if cmd := u.compactConversation(); cmd != nil {
		_ = cmd()
	}
	require.Equal(t, "/Compact ", u.textarea.Value(),
		"the advertised name is inserted verbatim, like any agent command")
	require.Empty(t, ws.runPrompts, "the frontend never sends the prompt itself")
}

// TestCompactConversationWarnsWithoutAdvertisedCommand proves the action
// never fabricates a /compact prompt for an agent that did not advertise it.
func TestCompactConversationWarnsWithoutAdvertisedCommand(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		ws   workspace.Workspace
	}{
		{
			name: "no command host",
			ws:   &testWorkspace{cfg: &config.Config{}},
		},
		{
			name: "command list without compact",
			ws: &commandHostCompactionWorkspace{
				testWorkspace: testWorkspace{cfg: &config.Config{}},
				commands:      []workspace.AgentCommand{{Name: "review"}},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			sty := styles.CharmtonePantera()
			u := newTestUI()
			u.com.Workspace = tt.ws
			u.com.Styles = &sty
			u.session = &session.Session{ID: "s1"}
			u.state = uiChat

			cmd := u.compactConversation()
			require.NotNil(t, cmd)
			msg, ok := cmd().(util.InfoMsg)
			require.True(t, ok, "the action must report why nothing was sent, got %T", cmd())
			require.Equal(t, util.InfoTypeWarn, msg.Type)
			require.Contains(t, msg.Msg, "does not expose a compaction command")
			require.Empty(t, u.textarea.Value(), "no fake /compact prompt is left behind")
		})
	}
}

// TestCompactLayoutDoesNotInvokeAgent proves the renamed layout toggle stays
// a client preference even when the agent advertises compact.
func TestCompactLayoutDoesNotInvokeAgent(t *testing.T) {
	t.Parallel()

	ws := &commandHostCompactionWorkspace{
		testWorkspace: testWorkspace{cfg: &config.Config{}},
		commands:      []workspace.AgentCommand{{Name: "compact"}},
	}
	u := newCommandUI(ws)
	require.False(t, u.forceCompactMode)

	_ = u.toggleCompactMode()
	require.True(t, u.forceCompactMode)
	require.Equal(t, []bool{true}, ws.compactCalls)
	require.Empty(t, ws.runPrompts, "the layout toggle never starts an agent turn")
	require.Empty(t, u.textarea.Value(), "the layout toggle never inserts /compact")
}

// TestCompactionUpdateEventSyncsCardInPlace proves workspace CompactionUpdate
// events (including sideband-driven ones) drive the same transcript card,
// updating it in place without duplicating cards for the same compaction ID.
func TestCompactionUpdateEventSyncsCardInPlace(t *testing.T) {
	t.Parallel()

	ws := &compactionHostWorkspace{
		testWorkspace: testWorkspace{cfg: &config.Config{}},
	}
	u := newCompactionUI(ws)
	require.Nil(t, u.chat.MessageItem(chat.CompactionItemID("cmp-1")))

	ws.compactions = []workspace.Compaction{{
		ID:     "cmp-1",
		Status: workspace.CompactionInProgress,
		Summary: []workspace.CompactionSummaryBlock{
			{Text: "streamed "},
		},
	}}
	_, _ = u.Update(workspace.CompactionUpdate{SessionID: "s1"})
	item, ok := u.chat.MessageItem(chat.CompactionItemID("cmp-1")).(*chat.CompactionItem)
	require.True(t, ok)
	require.Equal(t, chat.CompactionInProgress, item.Data().Status)
	require.Equal(t, "streamed ", item.Data().Summary)
	require.Equal(t, 1, u.chat.Len())

	// A sideband/ACP update for the same ID patches the existing card and
	// does not create a duplicate.
	ws.compactions[0] = workspace.Compaction{
		ID:     "cmp-1",
		Status: workspace.CompactionCompleted,
		Summary: []workspace.CompactionSummaryBlock{
			{Text: "streamed "},
			{Text: "summary"},
		},
	}
	_, _ = u.Update(workspace.CompactionUpdate{SessionID: "s1"})
	_, _ = u.Update(workspace.CompactionUpdate{SessionID: "s1"})
	updated, ok := u.chat.MessageItem(chat.CompactionItemID("cmp-1")).(*chat.CompactionItem)
	require.True(t, ok)
	require.Same(t, item, updated)
	require.Equal(t, chat.CompactionCompleted, updated.Data().Status)
	require.Equal(t, "streamed summary", updated.Data().Summary)
	require.Equal(t, 1, u.chat.Len(), "same compaction ID must share one card")
}
