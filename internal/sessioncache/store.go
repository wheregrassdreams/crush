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
// per session, whichever limit is reached first. Oldest messages are dropped
// first. A transcript with a single message larger than 8 MiB is not cached
// at all. After a write, only the newest 100 snapshots are kept, so sessions
// that are no longer opened eventually age out. Deleting a session removes
// its snapshot immediately.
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

// Store is a directory of per-session transcript snapshots. The zero value is
// unusable except for the no-op behavior of a nil *Store; use [New]. A nil
// *Store is safe and no-ops.
type Store struct {
	dir string
	// mu serializes reads and writes in this process. Atomic rename keeps
	// readers in other processes safe.
	mu sync.Mutex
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
	if s == nil || s.dir == "" || strings.TrimSpace(sessionID) == "" {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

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
	return decodeMessages(snap.Messages), nil
}

// Save writes a complete snapshot for a session, trimming the oldest messages
// when the transcript exceeds the per-session bounds. An empty transcript is
// not written; use Delete when a session goes away. Save is atomic and safe to
// call concurrently with Load.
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
	// The helper writes a temporary file alongside the snapshot, syncs it,
	// renames it into place, and (on Unix) syncs the directory entry. The
	// snapshot is therefore complete and durable before Save returns.
	if err := fsext.WriteFileAtomic(s.path(sessionID), data, 0o600); err != nil {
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
// byte bounds. It drops the oldest messages until the snapshot fits.
func encodeSnapshot(sessionID string, msgs []message.Message) ([]byte, error) {
	if len(msgs) > maxMessages {
		msgs = msgs[len(msgs)-maxMessages:]
	}
	for {
		data, err := marshalSnapshot(sessionID, msgs)
		if err != nil {
			return nil, err
		}
		if len(data) <= maxBytes {
			return data, nil
		}
		if len(msgs) <= 1 {
			return nil, fmt.Errorf("session snapshot exceeds %d bytes for one message", maxBytes)
		}
		// Drop a quarter at a time so a very large transcript does not
		// need one full marshal per message.
		cut := len(msgs) / 4
		if cut < 1 {
			cut = 1
		}
		msgs = msgs[cut:]
	}
}

// marshalSnapshot encodes one snapshot with no bounds applied.
func marshalSnapshot(sessionID string, msgs []message.Message) ([]byte, error) {
	snap := snapshot{
		Version:   cacheVersion,
		SessionID: sessionID,
		SavedAt:   time.Now().Unix(),
		Messages:  make([]wireMessage, 0, len(msgs)),
	}
	for _, msg := range msgs {
		snap.Messages = append(snap.Messages, encodeMessage(msg))
	}
	return json.Marshal(snap)
}

// snapshot is the on-disk shape of one session transcript.
type snapshot struct {
	Version   int           `json:"version"`
	SessionID string        `json:"session_id"`
	SavedAt   int64         `json:"saved_at"`
	Messages  []wireMessage `json:"messages"`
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
