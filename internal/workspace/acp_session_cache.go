package workspace

import (
	"errors"
	"log/slog"
	"time"

	"github.com/charmbracelet/crush/internal/lock"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/sessioncache"
	"github.com/charmbracelet/crush/internal/turnitems"
)

// transcriptFlushInterval bounds how long streamed content stays only in
// memory. Turn boundaries flush immediately; this timer covers the chunks
// and tool updates that arrive while the turn is still running.
const transcriptFlushInterval = time.Second

// SessionCacheWarning announces that this workspace cannot persist a
// session's transcript cache and is treating it as read-only. The UI shows it
// as a warning so a second frontend owner is never silent.
type SessionCacheWarning struct {
	SessionID string
	Message   string
}

// ensureCacheWritable makes sure this workspace owns the per-session write
// lock and reports whether it may write the transcript snapshot.
//
// A second frontend showing the same project must not overwrite the owner's
// snapshot. On [lock.ErrContended] (or any other lock failure) the session is
// pinned read-only: it can still Load the owner's snapshot for display, but
// markTranscriptDirty and flushTranscript leave it alone. The warning is
// emitted once per session (cacheWarned is the same one-shot set the flush
// path uses; a pinned session never flushes successfully, so it stays
// suppressed) both to the log and as a [SessionCacheWarning] event for the
// UI. cacheMu is held across the non-blocking flock so two goroutines cannot
// both think they are the first to acquire it; w.mu is never held here.
func (w *ACPWorkspace) ensureCacheWritable(sessionID string) bool {
	if w.cache == nil || sessionID == "" {
		return false
	}
	w.cacheMu.Lock()
	if w.cacheReadOnly[sessionID] {
		w.cacheMu.Unlock()
		return false
	}
	if _, ok := w.cacheLocks[sessionID]; ok {
		w.cacheMu.Unlock()
		return true
	}

	release, err := w.cache.TryLock(sessionID)
	if err != nil {
		if w.cacheReadOnly == nil {
			w.cacheReadOnly = make(map[string]bool)
		}
		w.cacheReadOnly[sessionID] = true
		if w.cacheWarned == nil {
			w.cacheWarned = make(map[string]bool)
		}
		warn := !w.cacheWarned[sessionID]
		w.cacheWarned[sessionID] = true
		w.cacheMu.Unlock()

		// Log and notify outside the lock: a slow log sink or UI must not
		// stall the cache timer.
		if warn {
			var message string
			if errors.Is(err, lock.ErrContended) {
				message = "This session is open in another window; transcript saving is read-only here."
				slog.Warn("ACP: session is open in another process; transcript cache is read-only",
					"sessionId", sessionID)
			} else {
				message = "Could not lock this session's transcript cache; transcript saving is read-only here."
				slog.Warn("ACP: could not lock session transcript cache; continuing read-only",
					"sessionId", sessionID, "error", err)
			}
			w.emit(SessionCacheWarning{SessionID: sessionID, Message: message})
		}
		return false
	}

	if w.cacheLocks == nil {
		w.cacheLocks = make(map[string]func())
	}
	w.cacheLocks[sessionID] = release
	w.cacheMu.Unlock()
	return true
}

// releaseCacheLocks drops every per-session write lock this workspace holds.
// Shutdown calls it after the final flush; the lock files stay behind. No lock
// is released while cacheMu is held, because a release can close a descriptor.
func (w *ACPWorkspace) releaseCacheLocks() {
	w.cacheMu.Lock()
	releases := make([]func(), 0, len(w.cacheLocks))
	for id, release := range w.cacheLocks {
		releases = append(releases, release)
		delete(w.cacheLocks, id)
	}
	w.cacheMu.Unlock()

	for _, release := range releases {
		release()
	}
}

// markTranscriptDirty records that a session's rendered transcript changed.
// The actual snapshot and disk write happen on the cache goroutine or inside
// a turn goroutine, never on the UI goroutine. The counter is a generation:
// a flush only clears the marker it snapshotted, so a turn that arrives while
// a write is in flight is not forgotten.
//
// A session pinned read-only never becomes dirty: another process owns its
// snapshot and this workspace must not overwrite it.
func (w *ACPWorkspace) markTranscriptDirty(sessionID string) {
	if w.cache == nil || sessionID == "" {
		return
	}
	w.cacheMu.Lock()
	if w.cacheReadOnly[sessionID] {
		w.cacheMu.Unlock()
		return
	}
	if w.cacheDirty == nil {
		w.cacheDirty = make(map[string]uint64)
	}
	w.cacheDirty[sessionID]++
	w.cacheMu.Unlock()
}

// flushTranscript writes one session's current transcript immediately. It is
// called on turn completion, where blocking is safe because no UI goroutine
// is waiting. cacheFlushMu keeps snapshots ordered even when the periodic
// writer runs at the same time. A failed save keeps the dirty marker set so
// the next tick retries; warnings are deduplicated until a save succeeds.
func (w *ACPWorkspace) flushTranscript(sessionID string) {
	if w.cache == nil || sessionID == "" {
		return
	}
	w.cacheFlushMu.Lock()
	defer w.cacheFlushMu.Unlock()

	// Take the write lock lazily for sessions that got dirty before any
	// load path had a chance to (for example a resumed session whose
	// transcript was already in memory). A read-only session's marker is
	// dropped: retrying would only contend again.
	if !w.ensureCacheWritable(sessionID) {
		w.cacheMu.Lock()
		delete(w.cacheDirty, sessionID)
		w.cacheMu.Unlock()
		return
	}

	w.cacheMu.Lock()
	gen := w.cacheDirty[sessionID]
	w.cacheMu.Unlock()
	if gen == 0 {
		return
	}

	msgs, turnStarts, items := w.transcriptSnapshot(sessionID)
	if len(msgs) == 0 {
		// An empty transcript is not a useful snapshot. Leaving any last
		// good copy alone is safer than deleting it mid-load.
		w.finishTranscriptFlush(sessionID, gen)
		return
	}
	if err := w.saveTranscript(sessionID, msgs, turnStarts, items); err != nil {
		if errors.Is(err, sessioncache.ErrTooLarge) {
			// No complete turn fits the bounds, so there is nothing safe
			// to cache. Retrying would only re-encode the same oversized
			// turn: warn once and wait for the next transcript change,
			// which may push the oversized turn into the droppable past.
			// The warning stays armed until a save succeeds.
			w.clearTranscriptDirty(sessionID, gen)
			w.noteUncacheableTranscript(sessionID)
			return
		}
		// Do not clear the dirty marker: the transcript still only exists
		// in memory. The next periodic tick retries, so a transient disk
		// failure does not silently lose the last turn.
		w.noteTranscriptFailure(sessionID, err)
		return
	}
	w.finishTranscriptFlush(sessionID, gen)
}

// saveTranscript writes one snapshot through the optional test hook and falls
// back to the cache store in production, passing the turn boundaries recorded
// by this workspace so the cache does not have to infer them from roles.
func (w *ACPWorkspace) saveTranscript(sessionID string, msgs []message.Message, turnStarts []int, items []Item) error {
	if w.cacheSave != nil {
		return w.cacheSave(sessionID, msgs)
	}
	version := 0
	w.mu.Lock()
	if w.userMessageIDsNativeLocked(sessionID) {
		version = sessioncache.CurrentMessageIDVersion
	}
	w.mu.Unlock()
	return w.cache.SaveWithTurnsItemsAndMessageIDVersion(sessionID, msgs, turnStarts, items, version)
}

// clearTranscriptDirty drops a session's dirty marker only when no newer
// transcript change arrived while the snapshot was being checked. Unlike
// finishTranscriptFlush it leaves the one-shot warning set alone.
func (w *ACPWorkspace) clearTranscriptDirty(sessionID string, gen uint64) {
	w.cacheMu.Lock()
	if w.cacheDirty[sessionID] == gen {
		delete(w.cacheDirty, sessionID)
	}
	w.cacheMu.Unlock()
}

// finishTranscriptFlush clears a session's dirty marker only when no newer
// transcript change arrived while the snapshot was being written. A newer
// generation stays dirty so the next tick writes the latest transcript. A
// successful write also re-arms the one-time warning for a future failure.
func (w *ACPWorkspace) finishTranscriptFlush(sessionID string, gen uint64) {
	w.cacheMu.Lock()
	defer w.cacheMu.Unlock()
	if w.cacheDirty[sessionID] == gen {
		delete(w.cacheDirty, sessionID)
	}
	delete(w.cacheWarned, sessionID)
}

// noteTranscriptFailure warns once per failing session and leaves the dirty
// marker in place. The periodic writer retries every transcriptFlushInterval,
// which bounds the retry rate without a spin loop.
func (w *ACPWorkspace) noteTranscriptFailure(sessionID string, err error) {
	w.cacheMu.Lock()
	if w.cacheWarned == nil {
		w.cacheWarned = make(map[string]bool)
	}
	warn := !w.cacheWarned[sessionID]
	w.cacheWarned[sessionID] = true
	w.cacheMu.Unlock()

	if warn {
		slog.Warn("ACP: could not cache session transcript; will retry",
			"sessionId", sessionID, "error", err)
		w.emit(SessionCacheWarning{
			SessionID: sessionID,
			Message:   "Could not save this session's transcript; it will not be restored after a restart unless saving recovers.",
		})
	}
}

// noteUncacheableTranscript warns once that a session cannot be cached at any
// turn boundary. It leaves the one-shot warning armed across retries so an
// oversized transcript does not log on every flush; the next successful save
// re-arms it for a future failure.
func (w *ACPWorkspace) noteUncacheableTranscript(sessionID string) {
	w.cacheMu.Lock()
	if w.cacheWarned == nil {
		w.cacheWarned = make(map[string]bool)
	}
	warn := !w.cacheWarned[sessionID]
	w.cacheWarned[sessionID] = true
	w.cacheMu.Unlock()

	if warn {
		slog.Warn("ACP: session transcript exceeds the cache bounds at every turn boundary; not caching it",
			"sessionId", sessionID)
		w.emit(SessionCacheWarning{
			SessionID: sessionID,
			Message:   "This session's transcript is too large to cache locally; it will not be restored after a restart.",
		})
	}
}

// flushDirtyTranscripts writes every session whose transcript changed since
// the last flush. Sessions whose save failed stay in the dirty set and are
// retried on the next call.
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

// transcriptSnapshot copies a session's messages and turn-boundary indexes
// under w.mu. Parts are value types, and Message.Clone gives the writer its
// own Parts slice; disk I/O never runs while w.mu is held. The indexes come
// from the message IDs this workspace recorded when each turn was opened; an
// empty result lets the store derive boundaries from roles for transcripts
// constructed outside the turn paths (tests and legacy imports).
func (w *ACPWorkspace) transcriptSnapshot(sessionID string) ([]message.Message, []int, []Item) {
	w.mu.Lock()
	defer w.mu.Unlock()
	msgs := w.messages[sessionID]
	if len(msgs) == 0 {
		return nil, nil, nil
	}
	out := make([]message.Message, len(msgs))
	for i, msg := range msgs {
		out[i] = msg.Clone()
	}
	var starts []int
	if ids := w.turnStartIDs[sessionID]; len(ids) > 0 {
		for i := range msgs {
			if ids[msgs[i].ID] {
				starts = append(starts, i)
			}
		}
	}
	items := turnitems.Clone(w.items[sessionID])
	return out, starts, items
}

// recordTurnStartLocked records that messageID opens a turn in sessionID.
// The caller holds w.mu.
func (w *ACPWorkspace) recordTurnStartLocked(sessionID, messageID string) {
	if sessionID == "" || messageID == "" {
		return
	}
	if w.turnStartIDs == nil {
		w.turnStartIDs = make(map[string]map[string]bool)
	}
	set := w.turnStartIDs[sessionID]
	if set == nil {
		set = make(map[string]bool)
		w.turnStartIDs[sessionID] = set
	}
	set[messageID] = true
}

// setTurnStartsLocked replaces sessionID's turn boundaries from the indexes
// returned by the cache. The caller holds w.mu.
func (w *ACPWorkspace) setTurnStartsLocked(sessionID string, msgs []message.Message, starts []int) {
	delete(w.turnStartIDs, sessionID)
	if len(msgs) == 0 || len(starts) == 0 {
		return
	}
	for _, start := range starts {
		if start >= 0 && start < len(msgs) {
			w.recordTurnStartLocked(sessionID, msgs[start].ID)
		}
	}
}

// copyTurnStartsLocked copies the recorded turn start IDs from one session to
// another (forking a transcript keeps its turns). The caller holds w.mu.
func (w *ACPWorkspace) copyTurnStartsLocked(from, to string) {
	delete(w.turnStartIDs, to)
	src := w.turnStartIDs[from]
	if len(src) == 0 {
		return
	}
	if w.turnStartIDs == nil {
		w.turnStartIDs = make(map[string]map[string]bool)
	}
	dst := make(map[string]bool, len(src))
	for id := range src {
		dst[id] = true
	}
	w.turnStartIDs[to] = dst
}

// cachedSnapshot reads a session's local transcript, its persisted turn
// boundaries and its item set. A snapshot from before items existed yields
// items derived from its messages. A missing or corrupt cache yields nil: the
// caller keeps today's empty-session behavior rather than failing to open the
// session.
func (w *ACPWorkspace) cachedSnapshot(sessionID string) ([]message.Message, []int, []Item, sessioncache.Meta) {
	if w.cache == nil {
		return nil, nil, nil, sessioncache.Meta{}
	}
	msgs, items, meta, err := w.cache.LoadWithItems(sessionID)
	if err != nil {
		slog.Warn("ACP: could not read cached session transcript", "sessionId", sessionID, "error", err)
		w.emit(SessionCacheWarning{
			SessionID: sessionID,
			Message:   "Could not read this session's cached transcript; it may open without earlier messages.",
		})
		return nil, nil, nil, sessioncache.Meta{}
	}
	return msgs, meta.TurnStarts, items, meta
}

// deleteCachedTranscript removes a deleted session's snapshot and any pending
// write. It shares cacheFlushMu with the writer so a late flush cannot
// resurrect the file.
//
// A session pinned read-only belongs to another process: its snapshot is left
// alone. A session this workspace never locked (for example a delete from the
// session list) is deleted only if the lock is free, so a concurrent owner's
// snapshot is never removed. Lock files themselves stay behind by design.
func (w *ACPWorkspace) deleteCachedTranscript(sessionID string) {
	if w.cache == nil || sessionID == "" {
		return
	}
	w.cacheFlushMu.Lock()
	defer w.cacheFlushMu.Unlock()

	w.cacheMu.Lock()
	delete(w.cacheDirty, sessionID)
	delete(w.cacheWarned, sessionID)
	readOnly := w.cacheReadOnly[sessionID]
	release := w.cacheLocks[sessionID]
	delete(w.cacheLocks, sessionID)
	delete(w.cacheReadOnly, sessionID)
	w.cacheMu.Unlock()

	if readOnly {
		// Another process owns the snapshot; removing it would delete the
		// only copy of its transcript.
		return
	}
	if release == nil {
		// No lock was ever taken for this session. Take it now so only a
		// snapshot this process owns is deleted.
		var err error
		release, err = w.cache.TryLock(sessionID)
		if err != nil {
			// Contended or unwritable: leave the snapshot in place.
			return
		}
	}

	if err := w.cache.Delete(sessionID); err != nil {
		slog.Warn("ACP: could not delete cached session transcript", "sessionId", sessionID, "error", err)
		w.emit(SessionCacheWarning{
			SessionID: sessionID,
			Message:   "Could not delete the cached transcript for this session.",
		})
	}
	release()
}
