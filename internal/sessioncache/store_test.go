package sessioncache

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/lock"
	"github.com/charmbracelet/crush/internal/message"
)

func TestStoreRoundTrip(t *testing.T) {
	t.Parallel()

	store := New(t.TempDir())
	want := []message.Message{
		{
			ID:        "user-1",
			Role:      message.User,
			SessionID: "sess",
			CreatedAt: 10,
			UpdatedAt: 11,
			Parts: []message.ContentPart{
				message.TextContent{Text: "hello", Hidden: false},
				message.BinaryContent{Path: "image.png", MIMEType: "image/png", Data: []byte{1, 2, 3}},
			},
		},
		{
			ID:               "assistant-1",
			Role:             message.Assistant,
			SessionID:        "sess",
			Model:            "model-id",
			ModelName:        "Model Name",
			Provider:         "provider",
			CreatedAt:        12,
			UpdatedAt:        13,
			IsSummaryMessage: true,
			PrismModelID:     "prism-id",
			PrismModelName:   "Prism",
			Parts: []message.ContentPart{
				message.ReasoningContent{Thinking: "thinking", StartedAt: 20, FinishedAt: 21},
				message.TextContent{Text: "answer"},
				message.ToolCall{
					ID:          "call-1",
					Name:        "bash",
					Input:       `{"command":"ls"}`,
					Finished:    true,
					StartedAtMs: 30,
				},
				message.ToolResult{
					ToolCallID:   "call-1",
					Name:         "bash",
					Content:      "file.txt\n",
					IsError:      false,
					FinishedAtMs: 31,
				},
				message.Finish{Reason: message.FinishReasonEndTurn, Time: 32},
				message.ShellCommand{Command: "pwd", Output: "/tmp", ExitCode: 0},
				message.ImageURLContent{URL: "https://example.test/a.png", Detail: "high"},
			},
		},
	}

	require.NoError(t, store.Save("sess", want))
	got, err := store.Load("sess")
	require.NoError(t, err)
	require.Equal(t, want, got)
}

func TestStoreMissingIsEmpty(t *testing.T) {
	t.Parallel()

	store := New(t.TempDir())
	got, err := store.Load("absent")
	require.NoError(t, err)
	require.Empty(t, got)

	// A nil store is a no-op, which keeps tests and cache-less workspaces
	// from needing a branch at every call site.
	var disabled *Store
	require.NoError(t, disabled.Save("sess", []message.Message{{ID: "m"}}))
	got, err = disabled.Load("sess")
	require.NoError(t, err)
	require.Empty(t, got)
	require.NoError(t, disabled.Delete("sess"))
}

func TestStoreCorruptSnapshotIsReported(t *testing.T) {
	t.Parallel()

	store := New(t.TempDir())
	path := store.path("sess")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte(`{"version":1,"session_id":"sess","messages":[`), 0o600))

	got, err := store.Load("sess")
	require.ErrorIs(t, err, ErrCorrupt)
	require.Empty(t, got)

	// A snapshot for another session is not silently reused. This also
	// guards against a hash collision after the file name was shortened.
	require.NoError(t, store.Save("other", []message.Message{{ID: "m", Role: message.User}}))
	data, err := os.ReadFile(store.path("other"))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(store.path("sess"), data, 0o600))
	got, err = store.Load("sess")
	require.ErrorIs(t, err, ErrCorrupt)
	require.Empty(t, got)
}

func TestStoreDropsOldestMessages(t *testing.T) {
	t.Parallel()

	store := New(t.TempDir())
	total := maxMessages + 7
	msgs := make([]message.Message, total)
	for i := range msgs {
		msgs[i] = message.Message{
			ID:        fmt.Sprintf("msg-%d", i),
			Role:      message.User,
			SessionID: "sess",
			Parts:     []message.ContentPart{message.TextContent{Text: fmt.Sprintf("message %d", i)}},
		}
	}
	require.NoError(t, store.Save("sess", msgs))

	got, err := store.Load("sess")
	require.NoError(t, err)
	require.Len(t, got, maxMessages)
	require.Equal(t, "msg-7", got[0].ID, "the oldest messages are dropped")
	require.Equal(t, fmt.Sprintf("msg-%d", total-1), got[len(got)-1].ID)
}

func TestStoreDeleteRemovesSnapshot(t *testing.T) {
	t.Parallel()

	store := New(t.TempDir())
	require.NoError(t, store.Save("sess", []message.Message{{ID: "m", Role: message.User}}))
	require.NoError(t, store.Delete("sess"))

	got, err := store.Load("sess")
	require.NoError(t, err)
	require.Empty(t, got)

	// Deleting a missing snapshot is not an error.
	require.NoError(t, store.Delete("sess"))
}

func TestStoreDoesNotPersistReplaySignatures(t *testing.T) {
	t.Parallel()

	store := New(t.TempDir())
	msgs := []message.Message{
		textMessage("user-1", message.User, "hello"),
		{
			ID:   "assistant-1",
			Role: message.Assistant,
			Parts: []message.ContentPart{message.ReasoningContent{
				Thinking:         "visible thought",
				Signature:        "provider-signature",
				ThoughtSignature: "thought-signature",
				ToolID:           "tool-id",
				ResponsesData:    []byte(`{"secret":true}`),
			}},
		},
	}
	require.NoError(t, store.Save("sess", msgs))

	got, err := store.Load("sess")
	require.NoError(t, err)
	require.Len(t, got, 2)
	reasoning := got[1].ReasoningContent()
	require.Equal(t, "visible thought", reasoning.Thinking)
	require.Empty(t, reasoning.Signature)
	require.Empty(t, reasoning.ThoughtSignature)
	require.Empty(t, reasoning.ToolID)
	require.Nil(t, reasoning.ResponsesData)
}

func TestStoreSaveIsDurableAndLeavesNoTempFiles(t *testing.T) {
	t.Parallel()

	store := New(t.TempDir())
	require.NoError(t, store.Save("sess", []message.Message{{
		ID:        "msg-1",
		Role:      message.User,
		SessionID: "sess",
		Parts:     []message.ContentPart{message.TextContent{Text: "hello"}},
	}}))

	// The temporary file is renamed into place; a stale .tmp would mean a
	// crash could have orphaned a partial snapshot.
	entries, err := os.ReadDir(store.dir)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, hashID("sess")+".json", entries[0].Name())
	require.NotContains(t, entries[0].Name(), ".tmp")

	if runtime.GOOS != "windows" {
		info, err := os.Stat(store.dir)
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o700), info.Mode().Perm(), "the cache directory stays private")

		info, err = os.Stat(store.path("sess"))
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o600), info.Mode().Perm(), "the snapshot stays private")
	}
}

// TestStoreSaveFailureKeepsPreviousSnapshot injects a save failure and checks
// that the previous snapshot and directory stay untouched until a later save
// succeeds with the complete transcript.
func TestStoreSaveFailureKeepsPreviousSnapshot(t *testing.T) {
	t.Parallel()

	store := New(t.TempDir())
	first := []message.Message{textMessage("m1", message.User, "first")}
	require.NoError(t, store.Save("sess", first))

	wantErr := errors.New("injected write failure")
	store.writeFile = func(string, []byte, os.FileMode) error { return wantErr }
	second := []message.Message{
		textMessage("m1", message.User, "first"),
		textMessage("m2", message.Assistant, "second"),
	}
	require.ErrorIs(t, store.Save("sess", second), wantErr)

	got, err := store.Load("sess")
	require.NoError(t, err)
	require.Equal(t, first, got, "a failed save leaves the previous snapshot intact")
	entries, err := os.ReadDir(store.dir)
	require.NoError(t, err)
	require.Len(t, entries, 1, "a failed save leaves no temporary file behind")

	store.writeFile = nil
	require.NoError(t, store.Save("sess", second))
	got, err = store.Load("sess")
	require.NoError(t, err)
	require.Equal(t, second, got, "the next attempt persists the complete transcript")
}

// TestStoreSaveFailsAndRecovers simulates an unwritable cache without needing
// root: the data directory is a regular file, so creating session_history
// fails with ENOTDIR. Removing the blocker makes the next save succeed, which
// is the recovery path the workspace retry loop relies on.
func TestStoreSaveFailsAndRecovers(t *testing.T) {
	t.Parallel()

	dataDir := filepath.Join(t.TempDir(), "data")
	require.NoError(t, os.WriteFile(dataDir, []byte("not a directory"), 0o600))
	store := New(dataDir)

	msgs := []message.Message{{
		ID:        "msg-1",
		Role:      message.User,
		SessionID: "sess",
		Parts:     []message.ContentPart{message.TextContent{Text: "hello"}},
	}}
	require.Error(t, store.Save("sess", msgs))

	require.NoError(t, os.Remove(dataDir))
	require.NoError(t, store.Save("sess", msgs))

	got, err := store.Load("sess")
	require.NoError(t, err)
	require.Equal(t, msgs, got)

	entries, err := os.ReadDir(store.dir)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, hashID("sess")+".json", entries[0].Name())
}

// TestTryLockIsPerSession checks the single-writer building block: a second
// attempt on the same session contends, a different session is independent,
// and releasing lets a later attempt through. Lock files persist by design.
func TestTryLockIsPerSession(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	store := New(dir)
	// A second Store over the same data directory models a second process:
	// it contends on the same session lock file.
	contender := New(dir)

	release, err := store.TryLock("sess")
	require.NoError(t, err)
	require.NotNil(t, release)

	_, err = contender.TryLock("sess")
	require.ErrorIs(t, err, lock.ErrContended)

	// Different sessions use different lock files and do not contend.
	otherRelease, err := contender.TryLock("other")
	require.NoError(t, err)
	otherRelease()

	lockPath := filepath.Join(store.dir, hashID("sess")+".lock")
	require.FileExists(t, lockPath, "the lock file is created next to the snapshot")

	release()
	require.FileExists(t, lockPath, "lock files persist after release; they are never unlinked")

	thirdRelease, err := contender.TryLock("sess")
	require.NoError(t, err, "release must let a later lock attempt succeed")
	thirdRelease()
	require.FileExists(t, lockPath)
}

// TestTryLockNilStore checks that a disabled store still yields a usable
// no-op release, so callers never branch on cache presence.
func TestTryLockNilStore(t *testing.T) {
	t.Parallel()

	var disabled *Store
	release, err := disabled.TryLock("sess")
	require.NoError(t, err)
	require.NotNil(t, release)
	release()

	release, err = New("").TryLock("sess")
	require.NoError(t, err)
	require.NotNil(t, release)
	release()
}

// textMessage builds one plain transcript message.
func textMessage(id string, role message.MessageRole, text string) message.Message {
	return message.Message{
		ID:        id,
		Role:      role,
		SessionID: "sess",
		Parts:     []message.ContentPart{message.TextContent{Text: text}},
	}
}

// toolTurn builds one complete three-message turn: a user prompt, an
// assistant tool call, and the tool result it produced.
func toolTurn(turn int) []message.Message {
	callID := fmt.Sprintf("call-%d", turn)
	return []message.Message{
		textMessage(fmt.Sprintf("u-%d", turn), message.User, fmt.Sprintf("prompt %d", turn)),
		{
			ID:        fmt.Sprintf("a-%d", turn),
			Role:      message.Assistant,
			SessionID: "sess",
			Parts: []message.ContentPart{
				message.ToolCall{ID: callID, Name: "bash", Input: `{"command":"ls"}`, Finished: true},
			},
		},
		{
			ID:        fmt.Sprintf("t-%d", turn),
			Role:      message.Tool,
			SessionID: "sess",
			Parts: []message.ContentPart{
				message.ToolResult{ToolCallID: callID, Name: "bash", Content: "file.txt"},
			},
		},
	}
}

// TestStoreCountTrimStartsAtTurnBoundary checks that the message-count bound
// drops whole turns and that tool calls stay paired with their results. The
// transcript is 170 three-message turns; the raw count cut at 10 would land
// inside turn 3, so the trim must move forward to the next user message.
func TestStoreCountTrimStartsAtTurnBoundary(t *testing.T) {
	t.Parallel()

	const turns = 170
	msgs := make([]message.Message, 0, turns*3)
	for turn := 0; turn < turns; turn++ {
		msgs = append(msgs, toolTurn(turn)...)
	}
	require.Len(t, msgs, 510)

	store := New(t.TempDir())
	require.NoError(t, store.Save("sess", msgs))

	got, meta, err := store.LoadWithMeta("sess")
	require.NoError(t, err)
	require.LessOrEqual(t, len(got), maxMessages)
	require.Equal(t, message.User, got[0].Role)
	require.Equal(t, "u-4", got[0].ID, "the oldest complete fitting turn is kept")
	require.Equal(t, "u-4", meta.FirstKeptMessageID)
	require.Equal(t, 510, meta.TotalMessages)
	require.Equal(t, 12, meta.DroppedMessages)
	require.True(t, meta.Truncated)

	// Every kept turn is intact and in order: the call precedes its result
	// and the result references the call from the same turn.
	for i := 0; i < len(got); i += 3 {
		turn := 4 + i/3
		require.Equal(t, fmt.Sprintf("u-%d", turn), got[i].ID)
		calls := got[i+1].ToolCalls()
		require.Len(t, calls, 1)
		require.Equal(t, fmt.Sprintf("call-%d", turn), calls[0].ID)
		results := got[i+2].ToolResults()
		require.Len(t, results, 1)
		require.Equal(t, calls[0].ID, results[0].ToolCallID)
	}

	// Load keeps its old behavior of returning messages only.
	plain, err := store.Load("sess")
	require.NoError(t, err)
	require.Equal(t, got, plain)
}

// TestStoreByteTrimStartsAtTurnBoundary checks that the byte bound also drops
// whole turns. Three roughly 3 MiB turns exceed the 8 MiB cap, so the oldest
// turn goes and the kept transcript still starts with a user message.
func TestStoreByteTrimStartsAtTurnBoundary(t *testing.T) {
	t.Parallel()

	big := strings.Repeat("x", 3<<20)
	msgs := make([]message.Message, 0, 6)
	for turn := 0; turn < 3; turn++ {
		msgs = append(msgs,
			textMessage(fmt.Sprintf("u-%d", turn), message.User, fmt.Sprintf("prompt %d", turn)),
			textMessage(fmt.Sprintf("a-%d", turn), message.Assistant, big),
		)
	}

	store := New(t.TempDir())
	require.NoError(t, store.Save("sess", msgs))

	data, err := os.ReadFile(store.path("sess"))
	require.NoError(t, err)
	require.LessOrEqual(t, len(data), maxBytes, "the byte cap is a hard bound")

	got, meta, err := store.LoadWithMeta("sess")
	require.NoError(t, err)
	require.Len(t, got, 4)
	require.Equal(t, message.User, got[0].Role)
	require.Equal(t, "u-1", got[0].ID, "the oldest whole turn is dropped")
	require.Equal(t, "u-1", meta.FirstKeptMessageID)
	require.Equal(t, 6, meta.TotalMessages)
	require.Equal(t, 2, meta.DroppedMessages)
	require.True(t, meta.Truncated)
}

// TestStoreNeverStartsWithOrphanToolResult checks that a transcript whose
// first message is a tool result or an assistant-only tool result fragment is
// cut forward to the next user prompt instead of keeping the fragment.
func TestStoreNeverStartsWithOrphanToolResult(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		head message.Message
	}{
		{
			name: "tool role result",
			head: message.Message{
				ID:        "orphan-tool",
				Role:      message.Tool,
				SessionID: "sess",
				Parts: []message.ContentPart{
					message.ToolResult{ToolCallID: "call-dropped", Name: "bash", Content: "orphan"},
				},
			},
		},
		{
			name: "assistant tool result only",
			head: message.Message{
				ID:        "orphan-assistant",
				Role:      message.Assistant,
				SessionID: "sess",
				Parts: []message.ContentPart{
					message.ToolResult{ToolCallID: "call-dropped", Name: "bash", Content: "orphan"},
				},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			msgs := []message.Message{
				tc.head,
				textMessage("u-1", message.User, "real prompt"),
				textMessage("a-1", message.Assistant, "real answer"),
			}

			store := New(t.TempDir())
			require.NoError(t, store.Save("sess", msgs))

			got, meta, err := store.LoadWithMeta("sess")
			require.NoError(t, err)
			require.Len(t, got, 2)
			require.Equal(t, "u-1", got[0].ID, "the kept transcript starts at the user prompt")
			require.Empty(t, got[0].ToolResults())
			require.Equal(t, 3, meta.TotalMessages)
			require.Equal(t, 1, meta.DroppedMessages)
			require.True(t, meta.Truncated)
		})
	}
}

// TestStoreDoesNotCacheOversizedNewestTurn checks the documented policy: when
// the newest turn alone is over the byte cap, nothing is cached rather than a
// transcript that starts mid-turn. An existing snapshot is left untouched.
func TestStoreDoesNotCacheOversizedNewestTurn(t *testing.T) {
	t.Parallel()

	store := New(t.TempDir())
	old := []message.Message{
		textMessage("u-old", message.User, "old prompt"),
		textMessage("a-old", message.Assistant, "old answer"),
	}
	require.NoError(t, store.Save("sess", old))

	huge := textMessage("a-huge", message.Assistant, strings.Repeat("y", maxBytes+(1<<20)))
	msgs := append(append([]message.Message{}, old...), textMessage("u-new", message.User, "new prompt"), huge)

	err := store.Save("sess", msgs)
	require.ErrorIs(t, err, ErrTooLarge, "an oversized newest turn must not be cached mid-turn")

	got, err := store.Load("sess")
	require.NoError(t, err)
	require.Equal(t, old, got, "the previous good snapshot is preserved")

	// A transcript with no user boundary and no safe start has nothing to
	// cache either.
	onlyTool := []message.Message{{
		ID:        "tool-only",
		Role:      message.Tool,
		SessionID: "sess",
		Parts:     []message.ContentPart{message.ToolResult{ToolCallID: "c", Content: "x"}},
	}}
	require.ErrorIs(t, New(t.TempDir()).Save("other", onlyTool), ErrTooLarge)
}

// TestStoreTurnMetadataRoundTrip checks that the kept turn starts are
// persisted in the snapshot and reloaded with the metadata, and that a
// snapshot can start with an explicitly recorded boundary that role detection
// would place elsewhere.
func TestStoreTurnMetadataRoundTrip(t *testing.T) {
	t.Parallel()

	store := New(t.TempDir())
	msgs := []message.Message{
		textMessage("u-1", message.User, "first prompt"),
		textMessage("a-1", message.Assistant, "first answer"),
		textMessage("u-2", message.User, "second prompt"),
		textMessage("a-2", message.Assistant, "second answer"),
	}
	require.NoError(t, store.SaveWithTurns("sess", msgs, []int{0, 2}))

	got, meta, err := store.LoadWithMeta("sess")
	require.NoError(t, err)
	require.Equal(t, msgs, got)
	require.Equal(t, []int{0, 2}, meta.TurnStarts)

	raw, err := os.ReadFile(store.path("sess"))
	require.NoError(t, err)
	require.Contains(t, string(raw), `"turn_starts":[0,2]`)

	onlyMeta, err := store.LoadMeta("sess")
	require.NoError(t, err)
	require.Equal(t, meta, onlyMeta)
}

// TestStoreExplicitTurnStartsDriveTrimming checks that an explicit boundary
// list is authoritative: a user-role message that was not recorded as a turn
// start (for example a continuation inside a long turn) is never used as a
// cut point, even though role-only detection would pick it. The trim drops the
// whole first turn and persists the kept boundary.
func TestStoreExplicitTurnStartsDriveTrimming(t *testing.T) {
	t.Parallel()

	msgs := make([]message.Message, 0, 510)
	msgs = append(msgs, textMessage("u-0", message.User, "first turn"))
	for i := 1; i < 507; i++ {
		if i == 10 {
			// A user-role message inside the turn that was not recorded as
			// a turn boundary. Role-only detection would cut here.
			msgs = append(msgs, textMessage("continuation", message.User, "continuation"))
			continue
		}
		msgs = append(msgs, textMessage(fmt.Sprintf("a-0-%d", i), message.Assistant, "body"))
	}
	// Final complete turn starts at index 507.
	msgs = append(msgs,
		textMessage("u-1", message.User, "second turn"),
		textMessage("a-1", message.Assistant, "answer"),
		textMessage("a-1b", message.Assistant, "more"),
	)
	require.Len(t, msgs, 510)

	store := New(t.TempDir())
	require.NoError(t, store.SaveWithTurns("sess", msgs, []int{0, 507}))

	got, meta, err := store.LoadWithMeta("sess")
	require.NoError(t, err)
	require.Len(t, got, 3, "only the last complete turn fits")
	require.Equal(t, "u-1", got[0].ID)
	require.Equal(t, 510, meta.TotalMessages)
	require.Equal(t, 507, meta.DroppedMessages)
	require.Equal(t, "u-1", meta.FirstKeptMessageID)
	require.Equal(t, []int{0}, meta.TurnStarts)
	require.True(t, meta.Truncated)

	// A transcript with only an explicit assistant boundary has no safe start
	// and is refused rather than cached with an orphan chunk.
	orphan := []message.Message{
		textMessage("a-1", message.Assistant, "orphan"),
		textMessage("u-1", message.User, "prompt"),
	}
	require.ErrorIs(t, New(t.TempDir()).SaveWithTurns("sess", orphan, []int{0}), ErrTooLarge)
}

// TestStoreLegacyOrphanSnapshotIsTrimmedOnLoad checks that an old snapshot
// file with an orphan leading tool result or assistant chunk still loads, but
// is repaired by trimming forward to the next real user prompt. The dropped
// count, first kept ID, and turn starts in the normalized metadata all reflect
// the trim.
func TestStoreLegacyOrphanSnapshotIsTrimmedOnLoad(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		head string
	}{
		{
			name: "tool role result",
			head: `{"id":"orphan-tool","role":"tool","parts":[{"type":"tool_result","data":{"tool_call_id":"call-dropped","name":"bash","content":"orphan"}}]},`,
		},
		{
			name: "assistant chunk",
			head: `{"id":"orphan-assistant","role":"assistant","parts":[{"type":"text","data":{"text":"orphan chunk"}}]},`,
		},
		{
			name: "assistant tool result only",
			head: `{"id":"orphan-assistant","role":"assistant","parts":[{"type":"tool_result","data":{"tool_call_id":"call-dropped","name":"bash","content":"orphan"}}]},`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			store := New(t.TempDir())
			path := store.path("sess")
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
			legacy := `{"version":1,"session_id":"sess","saved_at":42,"messages":[` +
				tc.head +
				`{"id":"u-1","role":"user","parts":[{"type":"text","data":{"text":"real prompt"}}]},` +
				`{"id":"a-1","role":"assistant","parts":[{"type":"text","data":{"text":"real answer"}}]}]}`
			require.NoError(t, os.WriteFile(path, []byte(legacy), 0o600))

			got, meta, err := store.LoadWithMeta("sess")
			require.NoError(t, err)
			require.Len(t, got, 2)
			require.Equal(t, "u-1", got[0].ID, "the loaded transcript starts at the real user prompt")
			require.Empty(t, got[0].ToolResults())
			require.Equal(t, 3, meta.TotalMessages)
			require.Equal(t, 1, meta.DroppedMessages)
			require.Equal(t, "u-1", meta.FirstKeptMessageID)
			require.Equal(t, []int{0}, meta.TurnStarts)
			require.True(t, meta.Truncated)

			onlyMeta, err := store.LoadMeta("sess")
			require.NoError(t, err)
			require.Equal(t, meta, onlyMeta)

			// Saving the normalized transcript migrates the file to explicit
			// turn metadata while dropping the orphan for good.
			require.NoError(t, store.SaveWithTurns("sess", got, meta.TurnStarts))
			migrated, migratedMeta, err := store.LoadWithMeta("sess")
			require.NoError(t, err)
			require.Equal(t, got, migrated)
			require.Equal(t, []int{0}, migratedMeta.TurnStarts)
			require.Equal(t, 0, migratedMeta.DroppedMessages, "the rewritten snapshot starts at its first turn")
			raw, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Contains(t, string(raw), `"turn_starts":[0]`)
		})
	}
}

// TestStoreLegacyOrphanOnlySnapshotLoadsEmpty checks a legacy file with no
// real user prompt at all: loading yields no transcript rather than exposing
// an orphan chunk.
func TestStoreLegacyOrphanOnlySnapshotLoadsEmpty(t *testing.T) {
	t.Parallel()

	store := New(t.TempDir())
	path := store.path("sess")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	legacy := `{"version":1,"session_id":"sess","saved_at":42,"messages":[` +
		`{"id":"a-1","role":"assistant","parts":[{"type":"text","data":{"text":"orphan"}}]}]}`
	require.NoError(t, os.WriteFile(path, []byte(legacy), 0o600))

	got, meta, err := store.LoadWithMeta("sess")
	require.NoError(t, err)
	require.Empty(t, got)
	require.Equal(t, 1, meta.TotalMessages)
	require.Equal(t, 1, meta.DroppedMessages)
	require.True(t, meta.Truncated)
	require.Empty(t, meta.TurnStarts)
}

// TestStoreMetaBackwardCompatible checks that a snapshot written before the
// metadata fields existed still loads and reports derived, truthful metadata.
func TestStoreMetaBackwardCompatible(t *testing.T) {
	t.Parallel()

	store := New(t.TempDir())
	path := store.path("sess")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	legacy := `{"version":1,"session_id":"sess","saved_at":42,"messages":[` +
		`{"id":"m1","role":"user","parts":[{"type":"text","data":{"text":"hi"}}]},` +
		`{"id":"m2","role":"assistant","parts":[{"type":"text","data":{"text":"hello"}}]}]}`
	require.NoError(t, os.WriteFile(path, []byte(legacy), 0o600))

	got, meta, err := store.LoadWithMeta("sess")
	require.NoError(t, err)
	require.Len(t, got, 2)
	require.Equal(t, "hi", got[0].Content().Text)
	require.Equal(t, 2, meta.TotalMessages, "an old snapshot reports its kept count as the total")
	require.Equal(t, 0, meta.DroppedMessages)
	require.Equal(t, "m1", meta.FirstKeptMessageID)
	require.False(t, meta.Truncated)
	require.Equal(t, []int{0}, meta.TurnStarts, "a legacy snapshot derives its turn starts on read")

	onlyMeta, err := store.LoadMeta("sess")
	require.NoError(t, err)
	require.Equal(t, meta, onlyMeta)

	// LoadMeta on a missing snapshot is zero metadata, not an error.
	emptyMeta, err := store.LoadMeta("absent")
	require.NoError(t, err)
	require.Equal(t, Meta{}, emptyMeta)
}

// TestStoreMetaRoundTrips checks the persisted metadata fields for an
// untrimmed snapshot and for LoadMeta on a nil store.
func TestStoreMetaRoundTrips(t *testing.T) {
	t.Parallel()

	store := New(t.TempDir())
	msgs := []message.Message{
		textMessage("m1", message.User, "hello"),
		textMessage("m2", message.Assistant, "hi"),
	}
	require.NoError(t, store.Save("sess", msgs))

	meta, err := store.LoadMeta("sess")
	require.NoError(t, err)
	require.Equal(t, "sess", meta.SessionID)
	require.NotZero(t, meta.SavedAt)
	require.Equal(t, 2, meta.TotalMessages)
	require.Zero(t, meta.DroppedMessages)
	require.Equal(t, "m1", meta.FirstKeptMessageID)
	require.False(t, meta.Truncated)

	// The raw snapshot carries the fields so another reader can use them
	// without decoding the messages.
	raw, err := os.ReadFile(store.path("sess"))
	require.NoError(t, err)
	for _, field := range []string{`"total_messages":2`, `"dropped_messages":0`, `"first_kept_message_id":"m1"`, `"truncated":false`} {
		require.Contains(t, string(raw), field)
	}

	var disabled *Store
	meta, err = disabled.LoadMeta("sess")
	require.NoError(t, err)
	require.Equal(t, Meta{}, meta)
	msgsOut, meta, err := disabled.LoadWithMeta("sess")
	require.NoError(t, err)
	require.Empty(t, msgsOut)
	require.Equal(t, Meta{}, meta)
}
