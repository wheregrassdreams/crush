package workspace

import (
	"context"
	"sync"
	"testing"

	tea "charm.land/bubbletea/v2"
	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/sessioncache"
)

// fakeSessionIO implements the session lifecycle calls ensureLoaded uses.
// Subscribe returns a closed channel so the update pump exits immediately.
type fakeSessionIO struct {
	resumeCalls int
	resumeResp  acpsdk.ResumeSessionResponse
	resumeErr   error

	loadCalls   int
	loadUpdates []acpsdk.SessionUpdate
	loadErr     error

	closeCalls int
}

func (f *fakeSessionIO) ResumeSession(context.Context, acpsdk.ResumeSessionRequest) (acpsdk.ResumeSessionResponse, error) {
	f.resumeCalls++
	return f.resumeResp, f.resumeErr
}

func (f *fakeSessionIO) LoadSessionReplay(context.Context, acpsdk.LoadSessionRequest) (acpsdk.LoadSessionResponse, []acpsdk.SessionUpdate, error) {
	f.loadCalls++
	return acpsdk.LoadSessionResponse{}, f.loadUpdates, f.loadErr
}

func (f *fakeSessionIO) Subscribe(acpsdk.SessionId) (<-chan acpsdk.SessionUpdate, error) {
	ch := make(chan acpsdk.SessionUpdate)
	close(ch)
	return ch, nil
}

func (f *fakeSessionIO) CloseSession(context.Context, acpsdk.CloseSessionRequest) error {
	f.closeCalls++
	return nil
}

// newHistoryTestWorkspace builds the minimum ACPWorkspace needed to exercise
// ensureLoaded without spawning an agent. The transcript cache lives under a
// temporary directory, never the user's data directory.
func newHistoryTestWorkspace(t *testing.T, caps Capabilities, io acpSessionIO) (*ACPWorkspace, *sessioncache.Store) {
	t.Helper()
	cache := sessioncache.New(t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return &ACPWorkspace{
		ctx:        ctx,
		cancel:     cancel,
		cwd:        t.TempDir(),
		caps:       caps,
		cache:      cache,
		cacheDirty: make(map[string]struct{}),
		sessionIO:  io,
		options:    make(map[string][]acpsdk.SessionConfigOption),
		modes:      make(map[string]string),
		loaded:     make(map[string]bool),
		replay:     make(map[string]bool),
		sessions:   make(map[string]session.Session),
		messages:   make(map[string][]message.Message),
		files:      make(map[string]map[string]modifiedFile),
		loadLocks:  make(map[string]*sync.Mutex),
		events:     make(chan tea.Msg, 32),
	}, cache
}

func TestACPWorkspaceResumeOnlyLoadsCachedTranscript(t *testing.T) {
	t.Parallel()

	io := &fakeSessionIO{}
	w, cache := newHistoryTestWorkspace(t, Capabilities{ResumeSession: true}, io)

	cached := []message.Message{
		{
			ID:        "user-1",
			Role:      message.User,
			SessionID: "sess",
			CreatedAt: 100,
			Parts:     []message.ContentPart{message.TextContent{Text: "old prompt"}},
		},
		{
			ID:        "assistant-1",
			Role:      message.Assistant,
			SessionID: "sess",
			CreatedAt: 101,
			Parts: []message.ContentPart{
				message.ToolCall{ID: "call-1", Name: "bash", Input: `{"command":"ls"}`, Finished: true},
				message.ToolResult{ToolCallID: "call-1", Name: "bash", Content: "file"},
				message.TextContent{Text: "old answer"},
			},
		},
	}
	require.NoError(t, cache.Save("sess", cached))

	msgs, err := w.ListMessages(context.Background(), "sess")
	require.NoError(t, err)
	require.Equal(t, cached, msgs, "the local transcript must be restored in order with its IDs intact")
	require.Equal(t, 1, io.resumeCalls)

	w.mu.Lock()
	require.True(t, w.loaded["sess"])
	require.False(t, w.replay["sess"])
	w.mu.Unlock()

	// Reading again is a snapshot, not a second resume.
	again, err := w.ListMessages(context.Background(), "sess")
	require.NoError(t, err)
	require.Equal(t, cached, again)
	require.Equal(t, 1, io.resumeCalls)
}

func TestACPWorkspaceResumeOnlyWithoutCacheStaysEmpty(t *testing.T) {
	t.Parallel()

	io := &fakeSessionIO{}
	w, _ := newHistoryTestWorkspace(t, Capabilities{ResumeSession: true}, io)

	msgs, err := w.ListMessages(context.Background(), "sess")
	require.NoError(t, err)
	require.Empty(t, msgs, "a resume-only agent with no local cache keeps the empty-session behavior")
	require.Equal(t, 1, io.resumeCalls)

	w.mu.Lock()
	require.True(t, w.loaded["sess"])
	w.mu.Unlock()
}

func TestACPWorkspaceLoadReplayWinsOverCache(t *testing.T) {
	t.Parallel()

	io := &fakeSessionIO{loadUpdates: []acpsdk.SessionUpdate{
		{UserMessageChunk: &acpsdk.SessionUpdateUserMessageChunk{
			Content: acpsdk.TextBlock("agent prompt"),
		}},
		{AgentMessageChunk: &acpsdk.SessionUpdateAgentMessageChunk{
			Content: acpsdk.TextBlock("agent answer"),
		}},
	}}
	w, cache := newHistoryTestWorkspace(t, Capabilities{LoadSession: true}, io)

	require.NoError(t, cache.Save("sess", []message.Message{{
		ID:        "cached",
		Role:      message.User,
		SessionID: "sess",
		Parts:     []message.ContentPart{message.TextContent{Text: "stale cached prompt"}},
	}}))

	msgs, err := w.ListMessages(context.Background(), "sess")
	require.NoError(t, err)
	require.Len(t, msgs, 2, "the replayed turn must not be merged with the cache")
	require.Equal(t, 1, countMessages(msgs, message.User, "agent prompt"))
	require.Equal(t, 0, countMessages(msgs, message.User, "stale cached prompt"))
	require.Equal(t, 1, countMessages(msgs, message.Assistant, "agent answer"))
	require.Equal(t, 1, io.loadCalls)

	// A second read must not replay or append the same messages again.
	again, err := w.ListMessages(context.Background(), "sess")
	require.NoError(t, err)
	require.Equal(t, msgs, again)
	require.Equal(t, 1, io.loadCalls)
}

func TestACPWorkspaceDeleteSessionRemovesCache(t *testing.T) {
	t.Parallel()

	io := &fakeSessionIO{}
	w, cache := newHistoryTestWorkspace(t, Capabilities{ResumeSession: true}, io)
	require.NoError(t, cache.Save("sess", []message.Message{{
		ID:        "msg-1",
		Role:      message.User,
		SessionID: "sess",
		Parts:     []message.ContentPart{message.TextContent{Text: "hello"}},
	}}))

	require.NoError(t, w.DeleteSession(context.Background(), "sess"))
	require.Equal(t, 1, io.closeCalls)

	msgs, err := cache.Load("sess")
	require.NoError(t, err)
	require.Empty(t, msgs, "deleting a session must remove its cached transcript")
}

func TestACPWorkspaceFlushWritesCachedTranscript(t *testing.T) {
	t.Parallel()

	w, cache := newHistoryTestWorkspace(t, Capabilities{ResumeSession: true}, &fakeSessionIO{})
	w.messages["sess"] = []message.Message{{
		ID:        "msg-1",
		Role:      message.User,
		SessionID: "sess",
		Parts:     []message.ContentPart{message.TextContent{Text: "hello"}},
	}}
	w.markTranscriptDirty("sess")
	w.flushDirtyTranscripts()

	msgs, err := cache.Load("sess")
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	require.Equal(t, "msg-1", msgs[0].ID)
}
