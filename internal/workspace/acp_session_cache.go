package workspace

import (
	"log/slog"
	"time"

	"github.com/charmbracelet/crush/internal/message"
)

// transcriptFlushInterval bounds how long streamed content stays only in
// memory. Turn boundaries flush immediately; this timer covers the chunks
// and tool updates that arrive while the turn is still running.
const transcriptFlushInterval = time.Second

// markTranscriptDirty records that a session's rendered transcript changed.
// The actual snapshot and disk write happen on the cache goroutine or inside
// a turn goroutine, never on the UI goroutine.
func (w *ACPWorkspace) markTranscriptDirty(sessionID string) {
	if w.cache == nil || sessionID == "" {
		return
	}
	w.cacheMu.Lock()
	if w.cacheDirty == nil {
		w.cacheDirty = make(map[string]struct{})
	}
	w.cacheDirty[sessionID] = struct{}{}
	w.cacheMu.Unlock()
}

// flushTranscript writes one session's current transcript immediately. It is
// called on turn completion, where blocking is safe because no UI goroutine
// is waiting. cacheFlushMu keeps snapshots ordered even when the periodic
// writer runs at the same time.
func (w *ACPWorkspace) flushTranscript(sessionID string) {
	if w.cache == nil || sessionID == "" {
		return
	}
	w.cacheFlushMu.Lock()
	defer w.cacheFlushMu.Unlock()

	w.cacheMu.Lock()
	delete(w.cacheDirty, sessionID)
	w.cacheMu.Unlock()

	msgs := w.transcriptSnapshot(sessionID)
	if len(msgs) == 0 {
		// An empty transcript is not a useful snapshot. Leaving any last
		// good copy alone is safer than deleting it mid-load.
		return
	}
	if err := w.cache.Save(sessionID, msgs); err != nil {
		slog.Warn("ACP: could not cache session transcript", "sessionId", sessionID, "error", err)
	}
}

// flushDirtyTranscripts writes every session whose transcript changed since
// the last flush.
func (w *ACPWorkspace) flushDirtyTranscripts() {
	if w.cache == nil {
		return
	}
	w.cacheMu.Lock()
	ids := make([]string, 0, len(w.cacheDirty))
	for id := range w.cacheDirty {
		ids = append(ids, id)
	}
	w.cacheMu.Unlock()
	for _, id := range ids {
		w.flushTranscript(id)
	}
}

// runTranscriptCache periodically persists streamed updates. It stops when
// the workspace context is cancelled, flushing whatever changed last.
func (w *ACPWorkspace) runTranscriptCache() {
	defer close(w.cacheDone)
	ticker := time.NewTicker(transcriptFlushInterval)
	defer ticker.Stop()
	for {
		select {
		case <-w.ctx.Done():
			w.flushDirtyTranscripts()
			return
		case <-ticker.C:
			w.flushDirtyTranscripts()
		}
	}
}

// transcriptSnapshot copies a session's messages under w.mu. Parts are value
// types, and Message.Clone gives the writer its own Parts slice; disk I/O
// never runs while w.mu is held.
func (w *ACPWorkspace) transcriptSnapshot(sessionID string) []message.Message {
	w.mu.Lock()
	defer w.mu.Unlock()
	msgs := w.messages[sessionID]
	if len(msgs) == 0 {
		return nil
	}
	out := make([]message.Message, len(msgs))
	for i, msg := range msgs {
		out[i] = msg.Clone()
	}
	return out
}

// cachedTranscript reads a session's local transcript. A missing or corrupt
// cache yields nil: the caller keeps today's empty-session behavior rather
// than failing to open the session.
func (w *ACPWorkspace) cachedTranscript(sessionID string) []message.Message {
	if w.cache == nil {
		return nil
	}
	msgs, err := w.cache.Load(sessionID)
	if err != nil {
		slog.Warn("ACP: could not read cached session transcript", "sessionId", sessionID, "error", err)
		return nil
	}
	return msgs
}

// deleteCachedTranscript removes a deleted session's snapshot and any pending
// write. It shares cacheFlushMu with the writer so a late flush cannot
// resurrect the file.
func (w *ACPWorkspace) deleteCachedTranscript(sessionID string) {
	if w.cache == nil || sessionID == "" {
		return
	}
	w.cacheFlushMu.Lock()
	defer w.cacheFlushMu.Unlock()

	w.cacheMu.Lock()
	delete(w.cacheDirty, sessionID)
	w.cacheMu.Unlock()

	if err := w.cache.Delete(sessionID); err != nil {
		slog.Warn("ACP: could not delete cached session transcript", "sessionId", sessionID, "error", err)
	}
}
