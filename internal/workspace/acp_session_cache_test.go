package workspace

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/sessioncache"
)

// TestACPWorkspaceFailedFlushStaysDirtyAndRetries reproduces a transient
// write failure: the session stays dirty, the failure warns once, and the
// next flush writes the latest transcript including the turn that arrived
// while the cache was unwritable.
func TestACPWorkspaceFailedFlushStaysDirtyAndRetries(t *testing.T) {
	// This test swaps the default logger to count warnings, so it must not
	// run alongside other package tests that log.
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	w, _ := newHistoryTestWorkspace(t, Capabilities{ResumeSession: true}, &fakeSessionIO{})

	// Own the session before the cache becomes unwritable. The lock is held
	// in the workspace's temporary directory, so this test keeps exercising a
	// failed save rather than a failed lock acquisition.
	require.True(t, w.ensureCacheWritable("sess"))

	// A regular file where the cache directory should be fails every write
	// with ENOTDIR, no elevated privileges required.
	blocker := filepath.Join(t.TempDir(), "data")
	require.NoError(t, os.WriteFile(blocker, []byte("not a directory"), 0o600))
	w.cache = sessioncache.New(blocker)

	w.mu.Lock()
	w.messages["sess"] = []message.Message{{
		ID:        "msg-1",
		Role:      message.User,
		SessionID: "sess",
		Parts:     []message.ContentPart{message.TextContent{Text: "first"}},
	}}
	w.mu.Unlock()
	w.markTranscriptDirty("sess")

	w.flushDirtyTranscripts()

	w.cacheMu.Lock()
	require.Contains(t, w.cacheDirty, "sess", "a failed save must leave the session dirty")
	require.True(t, w.cacheWarned["sess"])
	w.cacheMu.Unlock()
	require.Equal(t, 1, strings.Count(logs.String(), "could not cache session transcript"))

	// A second failing tick retries but must not warn again.
	w.flushDirtyTranscripts()
	require.Equal(t, 1, strings.Count(logs.String(), "could not cache session transcript"))
	w.cacheMu.Lock()
	require.Contains(t, w.cacheDirty, "sess")
	w.cacheMu.Unlock()

	// The next turn arrives while the cache is still unwritable. It must be
	// part of the retried snapshot, not dropped with the dirty marker.
	w.mu.Lock()
	w.messages["sess"] = append(w.messages["sess"], message.Message{
		ID:        "msg-2",
		Role:      message.Assistant,
		SessionID: "sess",
		Parts:     []message.ContentPart{message.TextContent{Text: "latest"}},
	})
	w.mu.Unlock()
	w.markTranscriptDirty("sess")

	require.NoError(t, os.Remove(blocker))
	w.flushDirtyTranscripts()

	w.cacheMu.Lock()
	require.NotContains(t, w.cacheDirty, "sess", "a successful retry clears the dirty marker")
	require.False(t, w.cacheWarned["sess"])
	w.cacheMu.Unlock()

	got, err := w.cache.Load("sess")
	require.NoError(t, err)
	require.Len(t, got, 2)
	require.Equal(t, "first", got[0].Content().Text)
	require.Equal(t, "latest", got[1].Content().Text, "the last turn must survive the retry")
}

// TestACPWorkspaceInjectedSaveFailureRetriesWithoutLosingTurn uses the save
// hook to fail flushes deterministically: the dirty flag stays set, the
// failure warns once per streak, and the next flush writes every message.
func TestACPWorkspaceInjectedSaveFailureRetriesWithoutLosingTurn(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	w, cache := newHistoryTestWorkspace(t, Capabilities{ResumeSession: true}, &fakeSessionIO{})
	require.True(t, w.ensureCacheWritable("sess"))

	w.mu.Lock()
	w.messages["sess"] = []message.Message{
		cacheTestMessage("msg-1", "first"),
		cacheTestMessage("msg-2", "second"),
	}
	w.mu.Unlock()

	failures := 1
	w.cacheSave = func(sessionID string, msgs []message.Message) error {
		if failures > 0 {
			failures--
			return errors.New("injected transient write failure")
		}
		return cache.Save(sessionID, msgs)
	}

	w.markTranscriptDirty("sess")
	w.flushDirtyTranscripts()

	w.cacheMu.Lock()
	require.Contains(t, w.cacheDirty, "sess", "a failed save must leave the session dirty")
	require.True(t, w.cacheWarned["sess"])
	w.cacheMu.Unlock()
	require.Equal(t, 1, strings.Count(logs.String(), "could not cache session transcript"))

	// A second failed tick retries the same streak without warning again.
	failures = 1
	w.flushDirtyTranscripts()
	require.Equal(t, 1, strings.Count(logs.String(), "could not cache session transcript"))
	w.cacheMu.Lock()
	require.Contains(t, w.cacheDirty, "sess")
	w.cacheMu.Unlock()

	// The retry must include a newer turn that arrived during the outage.
	w.mu.Lock()
	w.messages["sess"] = append(w.messages["sess"], cacheTestMessage("msg-3", "last"))
	w.mu.Unlock()
	w.markTranscriptDirty("sess")
	w.flushDirtyTranscripts()

	w.cacheMu.Lock()
	require.NotContains(t, w.cacheDirty, "sess", "a successful retry clears the dirty marker")
	require.False(t, w.cacheWarned["sess"], "a successful save re-arms the warning")
	w.cacheMu.Unlock()

	got, err := cache.Load("sess")
	require.NoError(t, err)
	require.Len(t, got, 3)
	require.Equal(t, "first", got[0].Content().Text)
	require.Equal(t, "second", got[1].Content().Text)
	require.Equal(t, "last", got[2].Content().Text, "the last turn must survive the retry")
}

// TestFinishTranscriptFlushKeepsNewerGeneration covers the in-flight race:
// a turn marked dirty while a snapshot is being written must keep the session
// dirty so the newest content gets another flush.
func TestFinishTranscriptFlushKeepsNewerGeneration(t *testing.T) {
	t.Parallel()

	w, _ := newHistoryTestWorkspace(t, Capabilities{ResumeSession: true}, &fakeSessionIO{})
	w.markTranscriptDirty("sess")

	w.cacheMu.Lock()
	gen := w.cacheDirty["sess"]
	w.cacheMu.Unlock()

	// Simulate streamed content arriving while Save is in progress.
	w.markTranscriptDirty("sess")
	w.finishTranscriptFlush("sess", gen)

	w.cacheMu.Lock()
	require.Contains(t, w.cacheDirty, "sess", "a newer generation must stay dirty")
	gen = w.cacheDirty["sess"]
	w.cacheMu.Unlock()

	w.finishTranscriptFlush("sess", gen)
	w.cacheMu.Lock()
	require.NotContains(t, w.cacheDirty, "sess")
	w.cacheMu.Unlock()
}

// cacheTestMessage builds a minimal message for cache tests.
func cacheTestMessage(id, text string) message.Message {
	return message.Message{
		ID:        id,
		Role:      message.User,
		SessionID: "sess",
		Parts:     []message.ContentPart{message.TextContent{Text: text}},
	}
}

// drainCacheWarnings consumes queued workspace events and returns the
// SessionCacheWarning values in them.
func drainCacheWarnings(w *ACPWorkspace) []SessionCacheWarning {
	var out []SessionCacheWarning
	for {
		select {
		case raw := <-w.events:
			if warning, ok := raw.(SessionCacheWarning); ok {
				out = append(out, warning)
			}
		default:
			return out
		}
	}
}

// TestACPWorkspaceSessionCacheIsSingleWriter models two frontends on the same
// project and data directory. The first owns the session and writes turns; the
// second opens the same session read-only, shows the owner's snapshot, and
// cannot overwrite it. Once the owner releases (or a crash drops) the lock, a
// new workspace takes over and writes normally.
func TestACPWorkspaceSessionCacheIsSingleWriter(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dataDir := t.TempDir()
	cache := sessioncache.New(dataDir)
	require.NoError(t, cache.Save("sess", []message.Message{cacheTestMessage("user-1", "first")}))

	owner := newHistoryTestWorkspaceWithCache(t, Capabilities{ResumeSession: true}, &fakeSessionIO{}, cache)
	msgs, err := owner.ListMessages(ctx, "sess")
	require.NoError(t, err)
	require.Len(t, msgs, 1, "the owner loads the existing snapshot")
	require.Empty(t, drainCacheWarnings(owner), "the normal write owner must not warn")

	owner.mu.Lock()
	owner.messages["sess"] = append(owner.messages["sess"], cacheTestMessage("assistant-1", "owner answer"))
	owner.mu.Unlock()
	owner.markTranscriptDirty("sess")
	owner.flushTranscript("sess")

	saved, err := cache.Load("sess")
	require.NoError(t, err)
	require.Len(t, saved, 2)
	require.Equal(t, "owner answer", saved[1].Content().Text)

	// Second frontend on the same data directory.
	second := newHistoryTestWorkspaceWithCache(t, Capabilities{ResumeSession: true}, &fakeSessionIO{}, cache)
	loaded, err := second.ListMessages(ctx, "sess")
	require.NoError(t, err)
	require.Len(t, loaded, 2, "a read-only session still shows the owner's transcript")

	second.cacheMu.Lock()
	require.True(t, second.cacheReadOnly["sess"], "the second workspace must be pinned read-only")
	second.cacheMu.Unlock()

	// The contender gets a clear user-facing warning naming the session and
	// the read-only fallback.
	warnings := drainCacheWarnings(second)
	require.Len(t, warnings, 1, "the contended workspace warns once")
	require.Equal(t, "sess", warnings[0].SessionID)
	require.Contains(t, warnings[0].Message, "read-only")
	require.Contains(t, warnings[0].Message, "another window")

	// Its flush must not overwrite the owner's snapshot.
	second.mu.Lock()
	second.messages["sess"] = append(second.messages["sess"], cacheTestMessage("intruder-1", "must not persist"))
	second.mu.Unlock()
	second.markTranscriptDirty("sess")
	second.flushTranscript("sess")

	second.cacheMu.Lock()
	require.NotContains(t, second.cacheDirty, "sess", "a read-only session never stays dirty")
	second.cacheMu.Unlock()
	require.Empty(t, drainCacheWarnings(second), "a pinned read-only session does not warn again")

	saved, err = cache.Load("sess")
	require.NoError(t, err)
	require.Len(t, saved, 2, "the read-only flush must not overwrite the snapshot")
	require.Equal(t, "assistant-1", saved[1].ID)

	// The owner exits; Shutdown releases its locks the same way.
	owner.releaseCacheLocks()

	third := newHistoryTestWorkspaceWithCache(t, Capabilities{ResumeSession: true}, &fakeSessionIO{}, cache)
	loaded, err = third.ListMessages(ctx, "sess")
	require.NoError(t, err)
	require.Len(t, loaded, 2)

	third.mu.Lock()
	third.messages["sess"] = append(third.messages["sess"], cacheTestMessage("third-1", "new owner"))
	third.mu.Unlock()
	third.markTranscriptDirty("sess")
	third.flushTranscript("sess")

	saved, err = cache.Load("sess")
	require.NoError(t, err)
	require.Len(t, saved, 3, "a later workspace takes over once the lock is free")
	require.Equal(t, "new owner", saved[2].Content().Text)

	// Lock files persist by design, one per session.
	entries, err := os.ReadDir(filepath.Join(dataDir, "session_history"))
	require.NoError(t, err)
	locks := 0
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".lock") {
			locks++
		}
	}
	require.Equal(t, 1, locks, "the per-session lock file stays behind")
}

// TestACPWorkspaceDeleteSessionRespectsCacheLock checks the delete rules: a
// read-only workspace leaves the owner's snapshot alone, a writable owner's
// delete removes it and frees the lock for the next process.
func TestACPWorkspaceDeleteSessionRespectsCacheLock(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dataDir := t.TempDir()
	cache := sessioncache.New(dataDir)
	require.NoError(t, cache.Save("sess", []message.Message{cacheTestMessage("user-1", "first")}))

	owner := newHistoryTestWorkspaceWithCache(t, Capabilities{ResumeSession: true}, &fakeSessionIO{}, cache)
	_, err := owner.ListMessages(ctx, "sess")
	require.NoError(t, err)

	other := newHistoryTestWorkspaceWithCache(t, Capabilities{ResumeSession: true}, &fakeSessionIO{}, cache)
	_, err = other.ListMessages(ctx, "sess")
	require.NoError(t, err)

	// The read-only frontend deletes the session locally; the owner's
	// snapshot must survive.
	other.deleteCachedTranscript("sess")
	saved, err := cache.Load("sess")
	require.NoError(t, err)
	require.Len(t, saved, 1, "a read-only delete must not remove the owner's snapshot")

	// The owner's delete removes the snapshot and drops its lock.
	owner.deleteCachedTranscript("sess")
	saved, err = cache.Load("sess")
	require.NoError(t, err)
	require.Empty(t, saved)

	// With the lock free, a new workspace can write the session again.
	next := newHistoryTestWorkspaceWithCache(t, Capabilities{ResumeSession: true}, &fakeSessionIO{}, cache)
	_, err = next.ListMessages(ctx, "sess")
	require.NoError(t, err)
	next.mu.Lock()
	next.messages["sess"] = append(next.messages["sess"], cacheTestMessage("user-2", "after delete"))
	next.mu.Unlock()
	next.markTranscriptDirty("sess")
	next.flushTranscript("sess")

	saved, err = cache.Load("sess")
	require.NoError(t, err)
	require.Len(t, saved, 1)
	require.Equal(t, "after delete", saved[0].Content().Text)
}

// TestACPWorkspaceCacheLockFailureIsReadOnly covers a lock failure that is not
// contention: the cache is treated as read-only, warns, and still lets the
// session open.
func TestACPWorkspaceCacheLockFailureIsReadOnly(t *testing.T) {
	t.Parallel()

	// A regular file where the data directory should be makes the lock file
	// unwritable with ENOTDIR, no elevated privileges required.
	blocker := filepath.Join(t.TempDir(), "data")
	require.NoError(t, os.WriteFile(blocker, []byte("not a directory"), 0o600))
	cache := sessioncache.New(blocker)
	w := newHistoryTestWorkspaceWithCache(t, Capabilities{ResumeSession: true}, &fakeSessionIO{}, cache)

	msgs, err := w.ListMessages(context.Background(), "sess")
	require.NoError(t, err, "a cache that cannot be locked must not block opening the session")
	require.Empty(t, msgs)

	w.cacheMu.Lock()
	require.True(t, w.cacheReadOnly["sess"])
	require.Empty(t, w.cacheLocks)
	w.cacheMu.Unlock()

	w.markTranscriptDirty("sess")
	w.flushTranscript("sess")
	w.cacheMu.Lock()
	require.NotContains(t, w.cacheDirty, "sess")
	w.cacheMu.Unlock()
}

// TestACPWorkspaceUncacheableTranscriptStopsRetrying covers the policy where
// no turn boundary fits the cache bounds: the session is not cached, the dirty
// marker is cleared so the timer does not retry the same oversized transcript,
// and the warning is emitted once until a later save succeeds.
func TestACPWorkspaceUncacheableTranscriptStopsRetrying(t *testing.T) {
	// This test swaps the default logger to count warnings, so it must not
	// run alongside other package tests that log.
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	w, cache := newHistoryTestWorkspace(t, Capabilities{ResumeSession: true}, &fakeSessionIO{})
	require.True(t, w.ensureCacheWritable("sess"))

	// A transcript that starts with an orphan tool result has no safe turn
	// boundary, so Save reports ErrTooLarge without writing anything.
	w.mu.Lock()
	w.messages["sess"] = []message.Message{{
		ID:        "orphan",
		Role:      message.Tool,
		SessionID: "sess",
		Parts: []message.ContentPart{
			message.ToolResult{ToolCallID: "call-1", Name: "bash", Content: "orphan"},
		},
	}}
	w.mu.Unlock()
	w.markTranscriptDirty("sess")
	w.flushDirtyTranscripts()

	w.cacheMu.Lock()
	require.NotContains(t, w.cacheDirty, "sess", "an uncacheable transcript must not be retried every tick")
	w.cacheMu.Unlock()
	msgs, err := cache.Load("sess")
	require.NoError(t, err)
	require.Empty(t, msgs, "nothing is written when no turn boundary fits")
	require.Equal(t, 1, strings.Count(logs.String(), "not caching it"))

	// Another change to the same uncacheable transcript warns at most once.
	w.markTranscriptDirty("sess")
	w.flushDirtyTranscripts()
	require.Equal(t, 1, strings.Count(logs.String(), "not caching it"))

	// A cacheable transcript saves normally and re-arms the warning.
	w.mu.Lock()
	w.messages["sess"] = []message.Message{
		cacheTestMessage("u-1", "prompt"),
		cacheTestMessage("a-1", "answer"),
	}
	w.mu.Unlock()
	w.markTranscriptDirty("sess")
	w.flushDirtyTranscripts()

	msgs, err = cache.Load("sess")
	require.NoError(t, err)
	require.Len(t, msgs, 2)
	w.cacheMu.Lock()
	require.False(t, w.cacheWarned["sess"], "a successful save re-arms the warning")
	w.cacheMu.Unlock()
}

// TestACPWorkspacePersistsRecordedTurnBoundaries checks the workspace path for
// cache turn metadata: the IDs recorded when a turn opens become persisted
// turn-start indexes, and a later trim keeps them relative to the kept
// messages. A transcript with a mid-turn local shell command demonstrates why
// roles alone are not the source of truth.
func TestACPWorkspacePersistsRecordedTurnBoundaries(t *testing.T) {
	t.Parallel()

	dataDir := t.TempDir()
	cache := sessioncache.New(dataDir)
	w := newHistoryTestWorkspaceWithCache(t, Capabilities{ResumeSession: true}, &fakeSessionIO{}, cache)
	w.appendReplayUser("sess", "first prompt", "", false)
	w.appendLocalShell("sess", "pwd", "/tmp", 0)
	w.appendReplayUser("sess", "second prompt", "", false)
	require.Empty(t, drainCacheWarnings(w), "a single writer never emits a cache warning")

	w.flushDirtyTranscripts()

	got, meta, err := cache.LoadWithMeta("sess")
	require.NoError(t, err)
	require.Len(t, got, 5, "two user/assistant turns plus the shell command")
	require.Equal(t, []int{0, 3}, meta.TurnStarts, "the shell command stays inside the first turn")
	require.Equal(t, "first prompt", got[0].Content().Text)
	require.Equal(t, "second prompt", got[3].Content().Text)

	entries, err := os.ReadDir(filepath.Join(dataDir, "session_history"))
	require.NoError(t, err)
	var snapshot string
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".json") {
			snapshot = filepath.Join(dataDir, "session_history", entry.Name())
		}
	}
	require.NotEmpty(t, snapshot)
	raw, err := os.ReadFile(snapshot)
	require.NoError(t, err)
	require.Contains(t, string(raw), `"turn_starts":[0,3]`)
}

// TestACPWorkspaceLegacyCacheMigrationKeepsTurns checks that a cached
// transcript written without turn metadata (and with an orphan leading tool
// result) is repaired on load and re-saved with explicit boundaries.
func TestACPWorkspaceLegacyCacheMigrationKeepsTurns(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dataDir := t.TempDir()
	cache := sessioncache.New(dataDir)
	// Create the snapshot under its hashed name, then replace it with the
	// raw shape an older binary wrote: an orphan tool result leading a
	// complete turn, with no turn metadata.
	require.NoError(t, cache.Save("sess", []message.Message{
		cacheTestMessage("u-1", "real prompt"),
		{
			ID:        "a-1",
			Role:      message.Assistant,
			SessionID: "sess",
			Parts:     []message.ContentPart{message.TextContent{Text: "answer"}},
		},
	}))
	entries, err := os.ReadDir(filepath.Join(dataDir, "session_history"))
	require.NoError(t, err)
	var snapshot string
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".json") {
			snapshot = filepath.Join(dataDir, "session_history", entry.Name())
		}
	}
	require.NotEmpty(t, snapshot)
	legacy := `{"version":1,"session_id":"sess","saved_at":42,"messages":[` +
		`{"id":"orphan-tool","role":"tool","parts":[{"type":"tool_result","data":{"tool_call_id":"call-dropped","name":"bash","content":"orphan"}}]},` +
		`{"id":"u-1","role":"user","parts":[{"type":"text","data":{"text":"real prompt"}}]},` +
		`{"id":"a-1","role":"assistant","parts":[{"type":"text","data":{"text":"answer"}}]}]}`
	require.NoError(t, os.WriteFile(snapshot, []byte(legacy), 0o600))

	w := newHistoryTestWorkspaceWithCache(t, Capabilities{ResumeSession: true}, &fakeSessionIO{}, cache)
	msgs, err := w.ListMessages(ctx, "sess")
	require.NoError(t, err, "a resume-only session still loads a legacy cache")
	require.Len(t, msgs, 2, "the legacy orphan is trimmed on load")
	require.Equal(t, "u-1", msgs[0].ID)
	require.Equal(t, "answer", msgs[1].Content().Text)

	// The next turn records its boundary and the flush migrates the file.
	w.appendReplayUser("sess", "next prompt", "", false)
	w.flushDirtyTranscripts()
	reloaded, meta, err := cache.LoadWithMeta("sess")
	require.NoError(t, err)
	require.Len(t, reloaded, 4)
	require.Equal(t, []int{0, 2}, meta.TurnStarts)
	raw, err := os.ReadFile(snapshot)
	require.NoError(t, err)
	require.Contains(t, string(raw), `"turn_starts":[0,2]`)
}
