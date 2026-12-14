// Package sessioncache persists the rendered transcript of an ACP session so
// history survives a process restart even when the agent cannot replay it.
//
// DSH advertises session/resume but not session/load: reopening a session
// reattaches the agent without replaying the conversation. The frontend keeps
// this client-local copy for that case. An agent that advertises session/load
// remains the source of truth and its local copy is ignored on load.
//
// One JSON snapshot is stored per session under
// <data-directory>/session_history/. Session IDs are hashed into the file
// name, so an ID with path separators or an unusual length cannot escape the
// directory. Files are written atomically (temporary file plus rename) and
// durably (the file is synced before the rename and the directory is synced
// after it), which means a crash leaves either the previous snapshot or the
// new one, never a half-written or lost file. A damaged or truncated file is
// reported as [ErrCorrupt] and ignored by callers; the next successful write
// replaces it.
//
// The cache is bounded: it keeps the newest 500 messages or at most 8 MiB
// per session, whichever limit is reached first. It only ever cuts at a turn
// boundary, so the kept transcript starts with a real user message and never
// with a tool result orphaned from its call. Oldest turns are dropped first.
// A newest turn that alone exceeds 8 MiB is not cached at all: a snapshot that
// starts mid-turn is worse than no snapshot. After a write, only the newest
// 100 snapshots are kept, so sessions that are no longer opened eventually age
// out. Deleting a session removes its snapshot immediately.
//
// Each snapshot records what it kept: the total message count, how many were
// dropped from the front, the ID of the first kept message, and whether the
// transcript was truncated. These fields are additive: snapshots written by
// older binaries still load, and older binaries ignore the fields they do not
// know.
//
// A snapshot has at most one writer across processes. [Store.TryLock] takes
// an exclusive advisory lock on a stable per-session lock file next to the
// snapshot; a process that loses the race treats the session as read-only and
// only reads the existing snapshot. The lock file is never unlinked: flock is
// keyed by inode, so removing it could let two processes lock different inodes
// at the same path. Lock files are tiny and persist by design.
package sessioncache

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/crush/internal/fsext"
	"github.com/charmbracelet/crush/internal/lock"
	"github.com/charmbracelet/crush/internal/message"
)

const (
	// cacheVersion is the on-disk schema version. A different version is
	// treated as corrupt instead of guessed at.
	cacheVersion = 1
	// dirName is the cache directory under the frontend data directory.
	dirName = "session_history"
	// maxMessages bounds one session's rendered transcript. A long session
	// keeps its most recent turns.
	maxMessages = 500
	// maxBytes bounds one session's snapshot. It is large enough for normal
	// tool output and still small enough that a rewrite stays cheap.
	maxBytes = 8 << 20
	// maxSessions bounds the number of snapshots kept in the directory.
	maxSessions = 100
)

// ErrCorrupt is returned when a snapshot exists but cannot be decoded. The
// caller should treat the session as having no local history.
var ErrCorrupt = errors.New("session cache is corrupt")

// ErrTooLarge reports that no complete turn fits the per-session bounds. Save
// writes nothing in that case: a transcript that starts mid-turn is worse than
// no snapshot, so the previous snapshot (if any) is left untouched.
var ErrTooLarge = errors.New("session snapshot exceeds the cache bounds for every turn")

// Store is a directory of per-session transcript snapshots. The zero value is
// unusable except for the no-op behavior of a nil *Store; use [New]. A nil
// *Store is safe and no-ops.
type Store struct {
	dir string
	// mu serializes reads and writes in this process. Atomic rename keeps
	// readers in other processes safe.
	mu sync.Mutex
	// writeFile persists one encoded snapshot; tests replace it to inject a
	// save failure. Nil means [fsext.WriteFileAtomic].
	writeFile func(path string, data []byte, perm os.FileMode) error
}

// New returns a store under dataDir, the frontend data directory shared with
// prompt history and logs. An empty dataDir disables persistence.
func New(dataDir string) *Store {
	dataDir = strings.TrimSpace(dataDir)
	if dataDir == "" {
		return &Store{}
	}
	return &Store{dir: filepath.Join(dataDir, dirName)}
}

// path returns the snapshot file for a session. Hashing the ID keeps the
// name stable without trusting the ID as a filename.
func (s *Store) path(sessionID string) string {
	return filepath.Join(s.dir, hashID(sessionID)+".json")
}

// hashID returns a filesystem-safe name for a session ID. The ID itself is
// kept inside the snapshot so a hash collision cannot silently mix sessions.
func hashID(sessionID string) string {
	sum := sha256.Sum256([]byte(sessionID))
	return hex.EncodeToString(sum[:])
}

// lockPath returns the per-session lock file. It uses the same hash as the
// snapshot so the pair is easy to correlate, and it sits next to the snapshot
// so both live under the same private directory.
func (s *Store) lockPath(sessionID string) string {
	return filepath.Join(s.dir, hashID(sessionID)+".lock")
}

// TryLock takes this process's exclusive write lock for one session. It
// returns [lock.ErrContended] unchanged when another process already holds
// the lock, so callers can distinguish "someone else owns this session" from
// a real I/O failure.
//
// The returned release function drops the lock and closes its file descriptor.
// Callers must call it when they stop writing the session; the kernel also
// drops the lock if the process exits or crashes, so a later process can take
// over without any stale-lock recovery.
//
// The lock file is created if needed and is never unlinked, by design. See the
// package documentation.
func (s *Store) TryLock(sessionID string) (release func(), err error) {
	if s == nil || s.dir == "" || strings.TrimSpace(sessionID) == "" {
		return func() {}, nil
	}
	// The lock lives beside the snapshot, so the directory has to exist
	// before it can be opened. Save does the same; TryLock often runs first.
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return nil, fmt.Errorf("create session cache directory: %w", err)
	}
	release, err = lock.TryFile(s.lockPath(sessionID))
	if err != nil {
		// ErrContended is returned as-is so errors.Is works for callers that
		// want to fall back to read-only instead of failing.
		return nil, err
	}
	return release, nil
}

// Load returns the cached messages for a session in their original order. A
// missing or empty cache is not an error and returns nil. A corrupt cache
// returns [ErrCorrupt] so the caller can log it and fall back to an empty
// transcript.
func (s *Store) Load(sessionID string) ([]message.Message, error) {
	msgs, _, err := s.LoadWithMeta(sessionID)
	return msgs, err
}

// LoadWithMeta is Load plus the snapshot metadata. The metadata is persisted
// in the snapshot, so callers can tell how much history was dropped without
// scanning the messages. A snapshot written before the metadata existed
// reports a total equal to its kept message count and a first-kept ID derived
// from the first message; it still loads normally.
func (s *Store) LoadWithMeta(sessionID string) ([]message.Message, Meta, error) {
	if s == nil || s.dir == "" || strings.TrimSpace(sessionID) == "" {
		return nil, Meta{}, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	snap, err := s.readSnapshotLocked(sessionID)
	if err != nil || snap == nil {
		return nil, Meta{}, err
	}
	return decodeMessages(snap.Messages), metaOf(snap), nil
}

// LoadMeta returns only the snapshot metadata. It is the cheap path for
// callers that want to know whether a cached transcript was truncated without
// rebuilding every message. A missing cache returns a zero Meta and no error.
func (s *Store) LoadMeta(sessionID string) (Meta, error) {
	if s == nil || s.dir == "" || strings.TrimSpace(sessionID) == "" {
		return Meta{}, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	snap, err := s.readSnapshotLocked(sessionID)
	if err != nil || snap == nil {
		return Meta{}, err
	}
	return metaOf(snap), nil
}

// Meta describes what a snapshot contains. It is stored alongside the messages
// and is safe to extend: older snapshots decode with zero values for fields
// they did not have, and older readers ignore fields they do not know.
type Meta struct {
	SessionID string `json:"session_id"`
	SavedAt   int64  `json:"saved_at"`
	// TotalMessages is the size of the full transcript that was saved.
	TotalMessages int `json:"total_messages"`
	// DroppedMessages is how many of the oldest messages were left out.
	// Dropped messages always come from complete leading turns.
	DroppedMessages int `json:"dropped_messages"`
	// FirstKeptMessageID identifies the first message in the snapshot.
	FirstKeptMessageID string `json:"first_kept_message_id,omitempty"`
	// Truncated reports whether any messages were dropped.
	Truncated bool `json:"truncated"`
}

// readSnapshotLocked opens, bounds-checks, and decodes one snapshot. A missing
// file returns (nil, nil). Callers hold s.mu.
func (s *Store) readSnapshotLocked(sessionID string) (*snapshot, error) {
	f, err := os.Open(s.path(sessionID))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()

	// Read one byte past the cap so a file that grew outside this package
	// is rejected rather than decoded in part.
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, nil
	}
	if len(data) > maxBytes {
		return nil, fmt.Errorf("%w: snapshot exceeds %d bytes", ErrCorrupt, maxBytes)
	}

	var snap snapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrCorrupt, err)
	}
	if snap.Version != cacheVersion {
		return nil, fmt.Errorf("%w: unsupported version %d", ErrCorrupt, snap.Version)
	}
	if snap.SessionID != sessionID {
		return nil, fmt.Errorf("%w: snapshot is for another session", ErrCorrupt)
	}
	return &snap, nil
}

// metaOf normalizes metadata read from disk. Snapshots written before the
// metadata fields existed have no total or first-kept ID; deriving them from
// the kept messages is truthful for those files.
func metaOf(snap *snapshot) Meta {
	meta := snap.Meta
	if meta.TotalMessages == 0 {
		meta.TotalMessages = len(snap.Messages)
	}
	if meta.FirstKeptMessageID == "" && len(snap.Messages) > 0 {
		meta.FirstKeptMessageID = snap.Messages[0].ID
	}
	meta.Truncated = meta.Truncated || meta.DroppedMessages > 0
	return meta
}

// Save writes a complete snapshot for a session, trimming the transcript at
// turn boundaries when it exceeds the per-session bounds. An empty transcript
// is not written; use Delete when a session goes away. Save is atomic and safe
// to call concurrently with Load.
//
// Trimming drops the oldest complete turns first and never starts the kept
// transcript mid-turn. If even the newest turn alone exceeds the bounds, Save
// returns [ErrTooLarge] and writes nothing, leaving any previous snapshot in
// place.
//
// Save serializes writers inside this process but not across processes. A
// caller that shares the data directory with another process must hold the
// session's [Store.TryLock] first.
func (s *Store) Save(sessionID string, msgs []message.Message) error {
	if s == nil || s.dir == "" || strings.TrimSpace(sessionID) == "" {
		return nil
	}
	if len(msgs) == 0 {
		return nil
	}

	data, err := encodeSnapshot(sessionID, msgs)
	if err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return fmt.Errorf("create session cache directory: %w", err)
	}
	write := s.writeFile
	if write == nil {
		write = fsext.WriteFileAtomic
	}
	// The helper writes a temporary file alongside the snapshot, syncs it,
	// renames it into place, and (on Unix) syncs the directory entry. The
	// snapshot is therefore complete and durable before Save returns.
	if err := write(s.path(sessionID), data, 0o600); err != nil {
		return fmt.Errorf("write session snapshot: %w", err)
	}
	s.pruneSessionsLocked()
	return nil
}

// Delete removes a session's cached transcript. A missing file is not an
// error. Callers that share the data directory across processes should hold
// the session's [Store.TryLock] so they cannot delete a snapshot another
// process is still writing.
func (s *Store) Delete(sessionID string) error {
	if s == nil || s.dir == "" || strings.TrimSpace(sessionID) == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	err := os.Remove(s.path(sessionID))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// pruneSessionsLocked removes the oldest snapshots once the directory holds
// more than maxSessions. Callers hold mu. Failures are ignored: pruning is
// best effort and must never fail a save.
func (s *Store) pruneSessionsLocked() {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return
	}
	type fileInfo struct {
		path    string
		modTime time.Time
	}
	files := make([]fileInfo, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		files = append(files, fileInfo{
			path:    filepath.Join(s.dir, entry.Name()),
			modTime: info.ModTime(),
		})
	}
	if len(files) <= maxSessions {
		return
	}
	sort.Slice(files, func(i, j int) bool {
		return files[i].modTime.Before(files[j].modTime)
	})
	for _, file := range files[:len(files)-maxSessions] {
		_ = os.Remove(file.path)
	}
}

// encodeSnapshot serializes a session, applying the per-session message and
// byte bounds at turn boundaries. It returns [ErrTooLarge] when no complete
// turn fits, which means the newest turn alone is over the byte or message
// cap.
//
// The kept transcript always starts at a turn start: the first message of the
// original transcript (when it is not an orphaned tool result) or a user
// message. Assistant and tool messages are never used as a cut point, so a
// tool call and its result stay together.
func encodeSnapshot(sessionID string, msgs []message.Message) ([]byte, error) {
	total := len(msgs)
	if total == 0 {
		return nil, nil
	}
	savedAt := time.Now().Unix()

	// No start before this can fit the message bound. Walk forward to the
	// first safe boundary: turning at anything else could cut mid-turn.
	first := total - maxMessages
	if first < 0 {
		first = 0
	}
	for first < total && !turnStart(msgs, first) {
		first++
	}
	if first >= total {
		return nil, ErrTooLarge
	}

	// Only the keepable tail is encoded; a very long live transcript does
	// not cost a marshal of history that can never be kept.
	kept := total - first
	wire := make([]wireMessage, kept)
	sizes := make([]int, kept)
	for i := range wire {
		wire[i] = encodeMessage(msgs[first+i])
		encoded, err := json.Marshal(wire[i])
		if err != nil {
			return nil, fmt.Errorf("encode message %q: %w", msgs[first+i].ID, err)
		}
		sizes[i] = len(encoded)
	}

	// suffix[i] is what kept messages i..kept-1 add to an otherwise empty
	// snapshot: their bodies plus one separator each. The exact snapshot
	// length is base + suffix[i] - 1, because an empty snapshot already
	// spends two bytes on "[]".
	suffix := make([]int, kept+1)
	for i := kept - 1; i >= 0; i-- {
		suffix[i] = suffix[i+1] + sizes[i] + 1
	}

	for off := 0; off < kept; off++ {
		start := first + off
		if !turnStart(msgs, start) {
			continue
		}
		meta := Meta{
			SessionID:          sessionID,
			SavedAt:            savedAt,
			TotalMessages:      total,
			DroppedMessages:    start,
			FirstKeptMessageID: msgs[start].ID,
			Truncated:          start > 0,
		}
		empty, err := marshalSnapshot(nil, meta)
		if err != nil {
			return nil, err
		}
		if len(empty)+suffix[off]-1 > maxBytes {
			continue
		}
		return marshalSnapshot(wire[off:], meta)
	}
	return nil, ErrTooLarge
}

// turnStart reports whether msgs[i] is a safe place to begin the kept
// transcript. A turn begins at a real user prompt. The start of the original
// transcript also qualifies, because nothing before it was dropped, as long
// as it does not look like a fragment cut from a dropped turn: a bare tool
// result (tool role) or an assistant message holding only tool results.
//
// Local `!` shell commands use the user role but are not prompts. They can be
// recorded while a turn is running, so treating one as a turn boundary could
// split an assistant/tool exchange; they stay inside the surrounding turn.
func turnStart(msgs []message.Message, i int) bool {
	if i == 0 {
		return safeTranscriptStart(msgs[0])
	}
	msg := msgs[i]
	if msg.Role != message.User {
		return false
	}
	if len(msg.Parts) == 0 {
		return true
	}
	for _, part := range msg.Parts {
		if _, ok := part.(message.ShellCommand); !ok {
			return true
		}
	}
	return false
}

// safeTranscriptStart reports whether the first message of a transcript can
// stand on its own. A tool result with no visible tool call before it would
// render as an orphan, which is what a cut mid-turn looks like.
func safeTranscriptStart(msg message.Message) bool {
	if msg.Role == message.Tool {
		return false
	}
	if msg.Role == message.Assistant && len(msg.ToolResults()) > 0 && len(msg.ToolCalls()) == 0 {
		return false
	}
	return true
}

// marshalSnapshot encodes one snapshot. An empty message slice is written as
// an empty array, not null, so the size accounting in encodeSnapshot holds.
func marshalSnapshot(msgs []wireMessage, meta Meta) ([]byte, error) {
	if msgs == nil {
		msgs = []wireMessage{}
	}
	return json.Marshal(snapshot{
		Version:  cacheVersion,
		Meta:     meta,
		Messages: msgs,
	})
}

// snapshot is the on-disk shape of one session transcript. Meta is embedded so
// its fields sit at the top level next to version and messages.
type snapshot struct {
	Version int `json:"version"`
	Meta
	Messages []wireMessage `json:"messages"`
}

// wireMessage is message.Message without the interface-typed Parts field.
type wireMessage struct {
	ID                      string              `json:"id"`
	Role                    message.MessageRole `json:"role"`
	SessionID               string              `json:"session_id,omitempty"`
	Parts                   []wirePart          `json:"parts,omitempty"`
	Model                   string              `json:"model,omitempty"`
	ModelName               string              `json:"model_name,omitempty"`
	Provider                string              `json:"provider,omitempty"`
	CreatedAt               int64               `json:"created_at,omitempty"`
	UpdatedAt               int64               `json:"updated_at,omitempty"`
	IsSummaryMessage        bool                `json:"is_summary_message,omitempty"`
	PrismModelID            string              `json:"prism_model_id,omitempty"`
	PrismModelName          string              `json:"prism_model_name,omitempty"`
	PrismHypercreditSavings *float64            `json:"prism_hypercredit_savings,omitempty"`
	PrismDollarSavings      *float64            `json:"prism_dollar_savings,omitempty"`
}

// wirePart tags one rendered content part with its concrete type.
type wirePart struct {
	Type string          `json:"type"`
	Data json.RawMessage `json:"data,omitempty"`
}

// Part type names in the cache. Keeping them stable matters: a newer binary
// may read a snapshot written by an older one.
const (
	partText         = "text"
	partReasoning    = "reasoning"
	partImageURL     = "image_url"
	partBinary       = "binary"
	partToolCall     = "tool_call"
	partToolResult   = "tool_result"
	partFinish       = "finish"
	partShellCommand = "shell_command"
)

// encodeMessage converts a message into its cache representation.
func encodeMessage(msg message.Message) wireMessage {
	out := wireMessage{
		ID:                      msg.ID,
		Role:                    msg.Role,
		SessionID:               msg.SessionID,
		Model:                   msg.Model,
		ModelName:               msg.ModelName,
		Provider:                msg.Provider,
		CreatedAt:               msg.CreatedAt,
		UpdatedAt:               msg.UpdatedAt,
		IsSummaryMessage:        msg.IsSummaryMessage,
		PrismModelID:            msg.PrismModelID,
		PrismModelName:          msg.PrismModelName,
		PrismHypercreditSavings: msg.PrismHypercreditSavings,
		PrismDollarSavings:      msg.PrismDollarSavings,
	}
	for _, part := range msg.Parts {
		if encoded, ok := encodePart(part); ok {
			out.Parts = append(out.Parts, encoded)
		}
	}
	return out
}

// encodePart converts one content part. Provider-only replay data such as
// reasoning signatures is deliberately not persisted: the cache exists to
// render the transcript, not to rebuild a provider request.
func encodePart(part message.ContentPart) (wirePart, bool) {
	switch p := part.(type) {
	case message.TextContent:
		return marshalPart(partText, struct {
			Text   string `json:"text"`
			Hidden bool   `json:"hidden,omitempty"`
		}{Text: p.Text, Hidden: p.Hidden})
	case message.ReasoningContent:
		return marshalPart(partReasoning, struct {
			Thinking   string `json:"thinking,omitempty"`
			StartedAt  int64  `json:"started_at,omitempty"`
			FinishedAt int64  `json:"finished_at,omitempty"`
		}{Thinking: p.Thinking, StartedAt: p.StartedAt, FinishedAt: p.FinishedAt})
	case message.ImageURLContent:
		return marshalPart(partImageURL, p)
	case message.BinaryContent:
		return marshalPart(partBinary, struct {
			Path     string `json:"path,omitempty"`
			MIMEType string `json:"mime_type,omitempty"`
			Data     []byte `json:"data,omitempty"`
		}{Path: p.Path, MIMEType: p.MIMEType, Data: p.Data})
	case message.ToolCall:
		return marshalPart(partToolCall, p)
	case message.ToolResult:
		return marshalPart(partToolResult, p)
	case message.Finish:
		return marshalPart(partFinish, p)
	case message.ShellCommand:
		return marshalPart(partShellCommand, p)
	default:
		return wirePart{}, false
	}
}

// marshalPart pairs a type tag with its encoded payload.
func marshalPart(kind string, value any) (wirePart, bool) {
	data, err := json.Marshal(value)
	if err != nil {
		return wirePart{}, false
	}
	return wirePart{Type: kind, Data: data}, true
}

// decodeMessages rebuilds messages in file order.
func decodeMessages(wire []wireMessage) []message.Message {
	if len(wire) == 0 {
		return nil
	}
	out := make([]message.Message, 0, len(wire))
	for _, wm := range wire {
		out = append(out, message.Message{
			ID:                      wm.ID,
			Role:                    wm.Role,
			SessionID:               wm.SessionID,
			Parts:                   decodeParts(wm.Parts),
			Model:                   wm.Model,
			ModelName:               wm.ModelName,
			Provider:                wm.Provider,
			CreatedAt:               wm.CreatedAt,
			UpdatedAt:               wm.UpdatedAt,
			IsSummaryMessage:        wm.IsSummaryMessage,
			PrismModelID:            wm.PrismModelID,
			PrismModelName:          wm.PrismModelName,
			PrismHypercreditSavings: wm.PrismHypercreditSavings,
			PrismDollarSavings:      wm.PrismDollarSavings,
		})
	}
	return out
}

// decodeParts rebuilds content parts. An unknown or undecodable part is
// skipped so one bad part does not discard the rest of the transcript.
func decodeParts(wire []wirePart) []message.ContentPart {
	if len(wire) == 0 {
		return nil
	}
	parts := make([]message.ContentPart, 0, len(wire))
	for _, wp := range wire {
		if part, ok := decodePart(wp); ok {
			parts = append(parts, part)
		}
	}
	return parts
}

// decodePart rebuilds one content part.
func decodePart(wp wirePart) (message.ContentPart, bool) {
	switch wp.Type {
	case partText:
		var v struct {
			Text   string `json:"text"`
			Hidden bool   `json:"hidden,omitempty"`
		}
		if !decodeInto(wp.Data, &v) {
			return nil, false
		}
		return message.TextContent{Text: v.Text, Hidden: v.Hidden}, true
	case partReasoning:
		var v struct {
			Thinking   string `json:"thinking,omitempty"`
			StartedAt  int64  `json:"started_at,omitempty"`
			FinishedAt int64  `json:"finished_at,omitempty"`
		}
		if !decodeInto(wp.Data, &v) {
			return nil, false
		}
		return message.ReasoningContent{
			Thinking:   v.Thinking,
			StartedAt:  v.StartedAt,
			FinishedAt: v.FinishedAt,
		}, true
	case partImageURL:
		var v message.ImageURLContent
		if !decodeInto(wp.Data, &v) {
			return nil, false
		}
		return v, true
	case partBinary:
		var v struct {
			Path     string `json:"path,omitempty"`
			MIMEType string `json:"mime_type,omitempty"`
			Data     []byte `json:"data,omitempty"`
		}
		if !decodeInto(wp.Data, &v) {
			return nil, false
		}
		return message.BinaryContent{Path: v.Path, MIMEType: v.MIMEType, Data: v.Data}, true
	case partToolCall:
		var v message.ToolCall
		if !decodeInto(wp.Data, &v) {
			return nil, false
		}
		return v, true
	case partToolResult:
		var v message.ToolResult
		if !decodeInto(wp.Data, &v) {
			return nil, false
		}
		return v, true
	case partFinish:
		var v message.Finish
		if !decodeInto(wp.Data, &v) {
			return nil, false
		}
		return v, true
	case partShellCommand:
		var v message.ShellCommand
		if !decodeInto(wp.Data, &v) {
			return nil, false
		}
		return v, true
	default:
		return nil, false
	}
}

// decodeInto decodes one part payload, reporting false instead of panicking.
func decodeInto(data json.RawMessage, dst any) bool {
	if len(data) == 0 {
		return false
	}
	return json.Unmarshal(data, dst) == nil
}
