package workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/session"
)

func messageIDPtr(id string) *acpsdk.MessageId {
	mid := acpsdk.MessageId(id)
	return &mid
}

// scriptedTurnUpdates is the transcript both the live turn and session/load
// replay fold through the same path. UserMessageChunk is added only for the
// replay side, matching how live prompts are locally echoed.
func scriptedTurnUpdates() []acpsdk.SessionUpdate {
	return []acpsdk.SessionUpdate{
		{AgentThoughtChunk: &acpsdk.SessionUpdateAgentThoughtChunk{
			Content:   acpsdk.TextBlock("weigh options"),
			MessageId: messageIDPtr("thought-1"),
		}},
		{AgentMessageChunk: &acpsdk.SessionUpdateAgentMessageChunk{
			Content:   acpsdk.TextBlock("I'll inspect"),
			MessageId: messageIDPtr("msg-1"),
		}},
		{AgentMessageChunk: &acpsdk.SessionUpdateAgentMessageChunk{
			Content:   acpsdk.TextBlock(" the repo"),
			MessageId: messageIDPtr("msg-1"),
		}},
		{ToolCall: &acpsdk.SessionUpdateToolCall{
			ToolCallId: "call-1",
			Title:      "Bash",
			Name:       nil,
			RawInput:   json.RawMessage(`{"command":"ls"}`),
		}},
		{ToolCallUpdate: &acpsdk.SessionToolCallUpdate{
			ToolCallId: "call-1",
			RawOutput:  acpsdk.PatchSet(json.RawMessage(`"file"`)),
		}},
		{AgentMessageChunk: &acpsdk.SessionUpdateAgentMessageChunk{
			Content:   acpsdk.TextBlock("Conclusion"),
			MessageId: messageIDPtr("msg-2"),
		}},
		{Plan: &acpsdk.SessionUpdatePlan{Entries: []acpsdk.PlanEntry{
			{Content: "inspect", Status: acpsdk.PlanEntryStatusInProgress, Priority: acpsdk.PlanEntryPriorityHigh},
		}}},
		{PlanUpdate: &acpsdk.SessionPlanUpdate{Plan: acpsdk.PlanUpdateContent{
			Items: &acpsdk.PlanUpdateContentItems{
				PlanId: "plan-1",
				Entries: []acpsdk.PlanEntry{
					{Content: "follow up", Status: acpsdk.PlanEntryStatusPending},
				},
			},
		}}},
		{CompactionSummaryChunk: &acpsdk.SessionUpdateCompactionSummaryChunk{
			CompactionId: "cmp-1",
			Content:      acpsdk.TextBlock("summary "),
		}},
		{CompactionUpdate: &acpsdk.SessionCompactionUpdate{
			CompactionId: "cmp-1",
			Status:       acpsdk.CompactionStatusCompleted,
		}},
		{SubagentUpdate: &acpsdk.SessionSubagentUpdate{
			SessionId: "child-1",
			Title:     acpsdk.PatchSet("Explore parser"),
		}},
		{UsageUpdate: &acpsdk.SessionUsageUpdate{
			Used: 1234,
			Size: 200000,
			Cost: &acpsdk.Cost{Amount: 0.0123, Currency: "USD"},
		}},
		{AvailableCommandsUpdate: &acpsdk.SessionAvailableCommandsUpdate{
			AvailableCommands: []acpsdk.AvailableCommand{{Name: "review", Description: "Review"}},
		}},
		{ConfigOptionUpdate: &acpsdk.SessionConfigOptionUpdate{
			ConfigOptions: []acpsdk.SessionConfigOption{},
		}},
		{SessionInfoUpdate: &acpsdk.SessionSessionInfoUpdate{
			Title: acpsdk.PatchSet("scripted title"),
		}},
		{Notice: &acpsdk.SessionUpdateNotice{
			Title:    "future notice",
			Severity: acpsdk.NoticeSeverityInfo,
		}},
	}
}

type itemSummary struct {
	ID     string
	Kind   ItemKind
	Seq    uint64
	TurnID string
}

func summarizeItems(items []Item) []itemSummary {
	out := make([]itemSummary, len(items))
	for i, item := range items {
		out[i] = itemSummary{ID: item.ID, Kind: item.Kind, Seq: item.Seq, TurnID: item.TurnID}
	}
	return out
}

func TestACPWorkspaceLiveAndReplayItemParity(t *testing.T) {
	t.Parallel()

	io := &fakeSessionIO{}
	w, _ := newHistoryTestWorkspace(t, Capabilities{LoadSession: true}, io)
	w.mu.Lock()
	w.sessions["sess"] = session.Session{ID: "sess"}
	w.mu.Unlock()

	// Live turn: beginTurn opens turn 1 and creates the projection messages,
	// then every scripted update travels the same fold as a live pump.
	w.beginTurn("sess", "inspect the repo", nil)
	liveUpdates := scriptedTurnUpdates()
	for _, update := range liveUpdates {
		w.applyUpdate("sess", update, true)
	}
	liveItems := w.Items("sess")
	require.NotEmpty(t, liveItems)

	// Clear the in-memory state and replay the same transcript through
	// session/load with emit=false.
	w.mu.Lock()
	w.activeTurns["sess"] = nil
	w.busy["sess"] = false
	w.loaded["sess"] = false
	w.messages["sess"] = nil
	w.replay["sess"] = false
	w.mu.Unlock()

	io.loadUpdates = append([]acpsdk.SessionUpdate{{
		UserMessageChunk: &acpsdk.SessionUpdateUserMessageChunk{
			Content: acpsdk.TextBlock("inspect the repo"),
		},
	}}, liveUpdates...)
	replayed, err := w.ListMessages(context.Background(), "sess")
	require.NoError(t, err)
	require.NotEmpty(t, replayed)
	replayItems := w.Items("sess")

	require.Equal(t, summarizeItems(liveItems), summarizeItems(replayItems),
		"replay must produce the same item IDs, kinds, sequence and turn IDs as the live turn")

	// Every item ID is unique and identifiers are derived from ACP IDs where
	// available.
	seen := make(map[string]bool, len(liveItems))
	var toolID, chunkID, planID string
	for _, item := range liveItems {
		require.False(t, seen[item.ID], "duplicate item ID %q", item.ID)
		seen[item.ID] = true
		require.NotEmpty(t, item.SessionID)
		require.NotEmpty(t, item.Payload)
		switch item.Kind {
		case ItemToolCall:
			toolID = item.ID
		case ItemAssistantChunk:
			if strings.Contains(item.ID, "msg-1") {
				chunkID = item.ID
			}
		case ItemPlan:
			if strings.Contains(item.ID, "plan-1") {
				planID = item.ID
			}
		}
	}
	require.Contains(t, toolID, "call-1")
	require.Contains(t, chunkID, "msg-1")
	require.Contains(t, planID, "plan-1")
	require.Equal(t, "inspect the repo", replayed[0].Content().Text)
	require.Equal(t, "I'll inspect the repo", replayed[1].Content().Text)
	require.Equal(t, "Conclusion", replayed[2].Content().Text)
}

func TestACPWorkspaceUnknownUpdateRecordedAndLoggedOnce(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	w := newMessageOrderWorkspace()
	notice := acpsdk.SessionUpdate{Notice: &acpsdk.SessionUpdateNotice{
		Title:    "unsupported notice",
		Severity: acpsdk.NoticeSeverityWarning,
	}}
	w.applyUpdate("sess", notice, true)
	w.applyUpdate("sess", notice, true)
	// An update with no variant set is also preserved, never dropped.
	w.applyUpdate("sess", acpsdk.SessionUpdate{}, true)

	items := w.Items("sess")
	require.Len(t, items, 3)
	for _, item := range items[:2] {
		require.Equal(t, ItemUnknown, item.Kind)
		require.Contains(t, string(item.Payload), "unsupported notice")
		require.Contains(t, string(item.Payload), "notice")
	}
	require.Equal(t, ItemUnknown, items[2].Kind)
	require.JSONEq(t, `{}`, string(items[2].Payload))

	// The first sighting of the unknown variant logs once with kind=unknown;
	// the second occurrence stays in the item set without spamming the log.
	require.Equal(t, 1, strings.Count(logs.String(), "unknown session update recorded")-1,
		"the repeated notice variant logs once; the empty update variant logs separately")
	require.Contains(t, logs.String(), "kind=unknown")
	require.Equal(t, 1, strings.Count(logs.String(), "variant=notice"))
	require.Equal(t, 1, strings.Count(logs.String(), "variant=unknown"))

	host, ok := any(w).(ItemHost)
	require.True(t, ok, "ACPWorkspace must advertise the item host capability")
	require.Len(t, host.Items("sess"), 3)
}

func TestACPWorkspaceItemsPersistAndRestore(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	io := &fakeSessionIO{}
	w, cache := newHistoryTestWorkspace(t, Capabilities{ResumeSession: true}, io)
	w.mu.Lock()
	w.sessions["sess"] = session.Session{ID: "sess"}
	w.mu.Unlock()
	w.beginTurn("sess", "persist me", nil)
	w.applyUpdate("sess", agentTextUpdate("hello"), false)
	w.applyUpdate("sess", toolCallStart("call-1"), false)
	w.applyUpdate("sess", acpsdk.SessionUpdate{Notice: &acpsdk.SessionUpdateNotice{
		Title: "persist unknown", Severity: acpsdk.NoticeSeverityInfo,
	}}, false)
	w.mu.Lock()
	w.busy["sess"] = false
	w.mu.Unlock()

	liveItems := w.Items("sess")
	require.Len(t, liveItems, 3)
	w.markTranscriptDirty("sess")
	w.flushDirtyTranscripts()

	_, cachedItems, _, err := cache.LoadWithItems("sess")
	require.NoError(t, err)
	require.Equal(t, liveItems, cachedItems, "items must persist alongside the message snapshot")

	// A fresh resume-only workspace restores the transcript and the same
	// item identities from the cache.
	w.releaseCacheLocks()
	w2 := newHistoryTestWorkspaceWithCache(t, Capabilities{ResumeSession: true}, &fakeSessionIO{}, cache)
	msgs, err := w2.ListMessages(ctx, "sess")
	require.NoError(t, err)
	require.Len(t, msgs, 2)
	require.Equal(t, liveItems, w2.Items("sess"))

	// Continuing the resumed session does not reuse an existing sequence.
	w2.beginTurn("sess", "next", nil)
	w2.applyUpdate("sess", agentTextUpdate("world"), false)
	after := w2.Items("sess")
	require.Len(t, after, 4)
	require.Greater(t, after[3].Seq, liveItems[len(liveItems)-1].Seq)
	seen := make(map[string]bool)
	for _, item := range after {
		require.False(t, seen[item.ID], "resumed session reused item ID %q", item.ID)
		seen[item.ID] = true
	}
}

func TestACPWorkspaceLoadReplayWinsOverCachedItems(t *testing.T) {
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

	cachedMsgs := []message.Message{{
		ID:        "cached",
		Role:      message.User,
		SessionID: "sess",
		Parts:     []message.ContentPart{message.TextContent{Text: "stale cached prompt"}},
	}}
	cachedItems := []Item{{
		ID:        "sess:unknown:cached",
		SessionID: "sess",
		Seq:       1,
		Kind:      ItemUnknown,
		Payload:   json.RawMessage(`{"sessionUpdate":"stale"}`),
	}}
	require.NoError(t, cache.SaveWithItems("sess", cachedMsgs, cachedItems))

	_, err := w.ListMessages(context.Background(), "sess")
	require.NoError(t, err)
	items := w.Items("sess")
	require.Len(t, items, 1)
	require.Equal(t, ItemAssistantChunk, items[0].Kind)
	require.NotEqual(t, "sess:unknown:cached", items[0].ID,
		"session/load replay must replace cached items rather than merge them")
	require.Contains(t, string(items[0].Payload), "agent answer")
}
