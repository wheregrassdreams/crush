package workspace

import (
	"bytes"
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
