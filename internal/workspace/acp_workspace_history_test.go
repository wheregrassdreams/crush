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

	forkCalls int
	forkReq   acpsdk.UnstableForkSessionRequest
	forkResp  acpsdk.UnstableForkSessionResponse
	forkErr   error

	loadCalls   int
	loadUpdates []acpsdk.SessionUpdate
	loadErr     error

	closeCalls int
	closeErr   error

	deleteCalls int
	deleteErr   error

	listCalls int
	listResp  acpsdk.ListSessionsResponse
	listErr   error

	subMu      sync.Mutex
	subscribed []acpsdk.SessionId
}

func (f *fakeSessionIO) ListSessions(context.Context, acpsdk.ListSessionsRequest) (acpsdk.ListSessionsResponse, error) {
	f.listCalls++
	return f.listResp, f.listErr
}

func (f *fakeSessionIO) ResumeSession(context.Context, acpsdk.ResumeSessionRequest) (acpsdk.ResumeSessionResponse, error) {
	f.resumeCalls++
	return f.resumeResp, f.resumeErr
}

func (f *fakeSessionIO) ForkSession(_ context.Context, req acpsdk.UnstableForkSessionRequest) (acpsdk.UnstableForkSessionResponse, error) {
	f.forkCalls++
	f.forkReq = req
	return f.forkResp, f.forkErr
}

func (f *fakeSessionIO) LoadSessionReplay(context.Context, acpsdk.LoadSessionRequest) (acpsdk.LoadSessionResponse, []acpsdk.SessionUpdate, error) {
	f.loadCalls++
	return acpsdk.LoadSessionResponse{}, f.loadUpdates, f.loadErr
}

func (f *fakeSessionIO) Subscribe(sessionID acpsdk.SessionId) (<-chan acpsdk.SessionUpdate, error) {
	f.subMu.Lock()
	f.subscribed = append(f.subscribed, sessionID)
	f.subMu.Unlock()
	ch := make(chan acpsdk.SessionUpdate)
	close(ch)
	return ch, nil
}

// subscribedIDs copies the session IDs Subscribe was called with. Pump
// goroutines call Subscribe concurrently, so tests read through this.
func (f *fakeSessionIO) subscribedIDs() []acpsdk.SessionId {
	f.subMu.Lock()
	defer f.subMu.Unlock()
	return append([]acpsdk.SessionId(nil), f.subscribed...)
}

func (f *fakeSessionIO) CloseSession(context.Context, acpsdk.CloseSessionRequest) error {
	f.closeCalls++
	return f.closeErr
}

func (f *fakeSessionIO) DeleteSession(context.Context, acpsdk.DeleteSessionRequest) (acpsdk.DeleteSessionResponse, error) {
	f.deleteCalls++
	return acpsdk.DeleteSessionResponse{}, f.deleteErr
}

// newHistoryTestWorkspace builds the minimum ACPWorkspace needed to exercise
// ensureLoaded without spawning an agent. The transcript cache lives under a
// temporary directory, never the user's data directory.
func newHistoryTestWorkspace(t *testing.T, caps Capabilities, io acpSessionIO) (*ACPWorkspace, *sessioncache.Store) {
	t.Helper()
	cache := sessioncache.New(t.TempDir())
	w := newHistoryTestWorkspaceWithCache(t, caps, io, cache)
	return w, cache
}

// newHistoryTestWorkspaceWithCache is newHistoryTestWorkspace with a shared
// cache directory, so two workspaces can model two frontends on one data
// directory.
func newHistoryTestWorkspaceWithCache(t *testing.T, caps Capabilities, io acpSessionIO, cache *sessioncache.Store) *ACPWorkspace {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	w := &ACPWorkspace{
		ctx:           ctx,
		cancel:        cancel,
		cwd:           t.TempDir(),
		caps:          caps,
		cache:         cache,
		cacheDirty:    make(map[string]uint64),
		cacheWarned:   make(map[string]bool),
		cacheLocks:    make(map[string]func()),
		cacheReadOnly: make(map[string]bool),
		sessionIO:     io,
		options:       make(map[string][]acpsdk.SessionConfigOption),
		modes:         make(map[string]string),
		loaded:        make(map[string]bool),
		replay:        make(map[string]bool),
		sessions:      make(map[string]session.Session),
		messages:      make(map[string][]message.Message),
		files:         make(map[string]map[string]modifiedFile),
		loadLocks:     make(map[string]*sync.Mutex),
		events:        make(chan tea.Msg, 32),
	}
	// Release write locks when the test ends so a later test on the same
	// directory (and the kernel) sees them free.
	t.Cleanup(w.releaseCacheLocks)
	return w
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

// TestACPWorkspacePromptBeforeReadKeepsCachedTranscript reproduces a fast
// submit during session opening: AgentRun reaches a resume-only session
// before any read has called ensureLoaded. The prompt must attach and restore
// the cached transcript instead of marking the session loaded and flushing
// just the new turn over the cache.
func TestACPWorkspacePromptBeforeReadKeepsCachedTranscript(t *testing.T) {
	t.Setenv("ACP_MOCK_RESUME_ONLY", "1")
	t.Setenv("ACP_MOCK_META", "1")
	w := newConfigTestWorkspace(t)
	// The helper boots without a config store, so give the workspace the same
	// temporary cache a real data directory would provide before any session
	// exists and the cache writer could observe the swap.
	w.cache = sessioncache.New(t.TempDir())
	w.cacheDirty = make(map[string]uint64)
	w.cacheWarned = make(map[string]bool)
	w.cacheLocks = make(map[string]func())
	w.cacheReadOnly = make(map[string]bool)
	ctx := context.Background()

	sess, err := w.CreateSession(ctx, "prompt before read")
	require.NoError(t, err)
	require.True(t, w.caps.ResumeSession, "the agent must advertise session/resume")
	require.False(t, w.caps.LoadSession, "the agent must not advertise session/load")

	cached := []message.Message{
		{
			ID:        "user-1",
			Role:      message.User,
			SessionID: sess.ID,
			CreatedAt: 100,
			Parts:     []message.ContentPart{message.TextContent{Text: "old prompt"}},
		},
		{
			ID:        "assistant-1",
			Role:      message.Assistant,
			SessionID: sess.ID,
			CreatedAt: 101,
			Parts:     []message.ContentPart{message.TextContent{Text: "old answer"}},
		},
	}
	require.NoError(t, w.cache.Save(sess.ID, cached))

	// Simulate a fresh process that has reattached but not read anything.
	w.mu.Lock()
	w.loaded[sess.ID] = false
	w.messages[sess.ID] = nil
	w.replay[sess.ID] = false
	w.mu.Unlock()

	// Submit directly, bypassing GetSession and ListMessages: this is the
	// path that skipped ensureLoaded.
	require.NoError(t, w.AgentRun(ctx, sess.ID, "new prompt"))

	// beginTurn echoed synchronously, so the cached history must already be
	// in memory behind the new turn.
	msgs, err := w.ListMessages(ctx, sess.ID)
	require.NoError(t, err)
	require.Len(t, msgs, len(cached)+2, "the new turn must be appended to the cached history")
	require.Equal(t, "user-1", msgs[0].ID)
	require.Equal(t, "assistant-1", msgs[1].ID)
	require.Equal(t, 1, countMessages(msgs, message.User, "new prompt"))

	waitIdle(t, w, sess.ID)

	// The turn-completion flush must persist the whole transcript, not only
	// the new turn.
	flushed, err := w.cache.Load(sess.ID)
	require.NoError(t, err)
	require.Len(t, flushed, len(cached)+2, "the flush must not overwrite the cached history")
	require.Equal(t, 1, countMessages(flushed, message.User, "old prompt"))
	require.Equal(t, 1, countMessages(flushed, message.User, "new prompt"))
	require.Equal(t, 1, countMessages(flushed, message.Assistant, "old answer"))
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
