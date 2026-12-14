package sessioncache

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/turnitems"
)

func TestStoreItemsRoundTrip(t *testing.T) {
	t.Parallel()

	store := New(t.TempDir())
	msgs := []message.Message{
		textMessage("user-1", message.User, "hello"),
		{
			ID:        "assistant-1",
			Role:      message.Assistant,
			SessionID: "sess",
			Parts: []message.ContentPart{
				message.TextContent{Text: "answer"},
				message.ToolCall{ID: "call-1", Name: "bash", Input: `{"command":"ls"}`},
			},
		},
	}
	items := []turnitems.Item{
		{
			ID:        "sess:assistant_chunk:assistant-1:1",
			SessionID: "sess",
			TurnID:    turnitems.MakeTurnID("sess", 1),
			Seq:       1,
			Kind:      turnitems.AssistantChunk,
			Payload:   json.RawMessage(`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"answer"}}`),
			CreatedAt: 10,
			UpdatedAt: 11,
		},
		{
			ID:        "sess:tool_call:call-1",
			SessionID: "sess",
			TurnID:    turnitems.MakeTurnID("sess", 1),
			Seq:       2,
			Kind:      turnitems.ToolCall,
			Payload:   json.RawMessage(`{"sessionUpdate":"tool_call","toolCallId":"call-1"}`),
			CreatedAt: 12,
			UpdatedAt: 13,
		},
		{
			ID:        "sess:unknown:3",
			SessionID: "sess",
			TurnID:    turnitems.MakeTurnID("sess", 1),
			Seq:       3,
			Kind:      turnitems.Unknown,
			Payload:   json.RawMessage(`{"sessionUpdate":"future_update","value":1}`),
			CreatedAt: 14,
			UpdatedAt: 14,
		},
	}
	require.NoError(t, store.SaveWithTurnsAndItems("sess", msgs, []int{0}, items))

	gotMsgs, gotItems, meta, err := store.LoadWithItems("sess")
	require.NoError(t, err)
	require.Equal(t, msgs, gotMsgs)
	require.Equal(t, items, gotItems)
	require.Equal(t, []int{0}, meta.TurnStarts)

	raw, err := os.ReadFile(store.path("sess"))
	require.NoError(t, err)
	require.Contains(t, string(raw), `"items":[`)
	require.Contains(t, string(raw), `"kind":"unknown"`)

	itemsOnly, err := store.LoadItems("sess")
	require.NoError(t, err)
	require.Equal(t, items, itemsOnly)

	// SaveWithItems persists items with derived turn boundaries too.
	require.NoError(t, store.SaveWithItems("sess", msgs, items[:1]))
	gotMsgs, gotItems, _, err = store.LoadWithItems("sess")
	require.NoError(t, err)
	require.Equal(t, msgs, gotMsgs)
	require.Equal(t, items[:1], gotItems)
}

func TestStoreLegacySnapshotDerivesItems(t *testing.T) {
	t.Parallel()

	store := New(t.TempDir())
	path := store.path("sess")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	// A snapshot written before the additive items field existed.
	legacy := `{"version":1,"session_id":"sess","saved_at":42,"messages":[` +
		`{"id":"u-1","role":"user","parts":[{"type":"text","data":{"text":"prompt"}}]},` +
		`{"id":"a-1","role":"assistant","parts":[` +
		`{"type":"reasoning","data":{"thinking":"think"}},` +
		`{"type":"text","data":{"text":"answer"}},` +
		`{"type":"tool_call","data":{"id":"call-1","name":"bash","input":"{}"}},` +
		`{"type":"tool_result","data":{"tool_call_id":"call-1","name":"bash","content":"ok"}}]}]}`
	require.NoError(t, os.WriteFile(path, []byte(legacy), 0o600))

	msgs, items, meta, err := store.LoadWithItems("sess")
	require.NoError(t, err)
	require.Len(t, msgs, 2)
	require.Equal(t, 2, meta.TotalMessages)
	require.Len(t, items, 3)
	require.Equal(t, []turnitems.ItemKind{
		turnitems.ThoughtChunk,
		turnitems.AssistantChunk,
		turnitems.ToolCall,
	}, []turnitems.ItemKind{items[0].Kind, items[1].Kind, items[2].Kind})
	require.Equal(t, "sess:tool_call:call-1", items[2].ID)
	require.Equal(t, turnitems.MakeTurnID("sess", 1), items[0].TurnID)
	require.Contains(t, string(items[2].Payload), `"call"`)
	require.Contains(t, string(items[2].Payload), `"result"`)
	for i, item := range items {
		require.Equal(t, uint64(i+1), item.Seq)
		require.NotEmpty(t, item.Payload)
	}

	// Re-deriving from the same legacy snapshot is deterministic.
	again, err := store.LoadItems("sess")
	require.NoError(t, err)
	require.Equal(t, items, again)

	// The legacy snapshot still loads through the message-only API.
	onlyMsgs, err := store.Load("sess")
	require.NoError(t, err)
	require.Equal(t, msgs, onlyMsgs)
}

func TestStoreTrimsItemsWithDroppedTurns(t *testing.T) {
	t.Parallel()

	store := New(t.TempDir())
	total := maxMessages + 7
	msgs := make([]message.Message, total)
	items := make([]turnitems.Item, total)
	for i := 0; i < total; i++ {
		msgs[i] = textMessage(fmt.Sprintf("u-%d", i+1), message.User, fmt.Sprintf("prompt %d", i+1))
		items[i] = turnitems.Item{
			ID:        fmt.Sprintf("sess:assistant_chunk:%d", i+1),
			SessionID: "sess",
			TurnID:    turnitems.MakeTurnID("sess", uint64(i+1)),
			Seq:       uint64(i + 1),
			Kind:      turnitems.AssistantChunk,
			Payload:   json.RawMessage(`{"sessionUpdate":"agent_message_chunk"}`),
		}
	}
	require.NoError(t, store.SaveWithTurnsAndItems("sess", msgs, nil, items))

	gotMsgs, gotItems, meta, err := store.LoadWithItems("sess")
	require.NoError(t, err)
	require.Len(t, gotMsgs, maxMessages)
	require.Equal(t, 7, meta.DroppedMessages)
	require.Len(t, gotItems, maxMessages, "items of dropped turns are trimmed too")
	require.Equal(t, "sess:assistant_chunk:8", gotItems[0].ID)
	require.Equal(t, turnitems.MakeTurnID("sess", 8), gotItems[0].TurnID)
	require.Equal(t, uint64(8), gotItems[0].Seq)
	require.Equal(t, "sess:assistant_chunk:507", gotItems[len(gotItems)-1].ID)
}

func TestStoreNilLoadItems(t *testing.T) {
	t.Parallel()

	var disabled *Store
	items, err := disabled.LoadItems("sess")
	require.NoError(t, err)
	require.Empty(t, items)
	_, items, meta, err := disabled.LoadWithItems("sess")
	require.NoError(t, err)
	require.Empty(t, items)
	require.Equal(t, Meta{}, meta)
}
