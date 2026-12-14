package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/capability"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/session"
)

func newQueueCapabilityWorkspace(
	t *testing.T,
	set capability.Set,
	call promptCall,
) *ACPWorkspace {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return &ACPWorkspace{
		ctx:         ctx,
		cancel:      cancel,
		capSet:      set,
		caps:        capabilitiesFromSet(set),
		messages:    map[string][]message.Message{"sess": {}},
		busy:        map[string]bool{"sess": true},
		queued:      map[string][]queuedPrompt{},
		loaded:      map[string]bool{"sess": true},
		replay:      map[string]bool{},
		lastStop:    map[string]string{},
		sessions:    map[string]session.Session{},
		activeTurns: map[string][]*activeTurn{},
		loadLocks:   map[string]*sync.Mutex{},
		promptCall:  call,
	}
}

func queueSet(t *testing.T, meta string) capability.Set {
	t.Helper()
	return capabilitySetFromInitialize(
		AgentInfo{Name: "mockagent", Version: "1.0.0"},
		acpsdk.AgentCapabilities{},
		json.RawMessage(meta),
	)
}

func TestQueuePathHonorsNegotiatedCapability(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		set        capability.Set
		wantNative bool
	}{
		{
			name:       "declared and echoed uses agent queue",
			set:        queueSet(t, `{"crush":{"extensions":["queue"]}}`),
			wantNative: true,
		},
		{
			name:       "declared but not echoed falls back to client queue",
			set:        queueSet(t, `{"crush":{"extensions":[]}}`),
			wantNative: false,
		},
		{
			name:       "steer echo does not imply queue",
			set:        queueSet(t, `{"crush":{"extensions":["steer"]}}`),
			wantNative: false,
		},
		{
			name: "unobserved queue is unknown and not native",
			set: capability.New().Set(capability.Queue, capability.Observation{
				State:  capability.Unknown,
				Source: capability.SourceDefault,
				Reason: "no handshake yet",
			}),
			wantNative: false,
		},
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			started := make(chan string, 2)
			release := make(chan struct{})
			var calls atomic.Int32
			call := func(context.Context, acpsdk.PromptRequest) (acpsdk.PromptResponse, error) {
				calls.Add(1)
				started <- "prompt"
				<-release
				return acpsdk.PromptResponse{StopReason: acpsdk.StopReasonEndTurn}, nil
			}
			w := newQueueCapabilityWorkspace(t, tt.set, call)

			require.NoError(t, w.run(context.Background(), "sess", "second prompt", nil))

			if tt.wantNative {
				select {
				case <-started:
				case <-time.After(2 * time.Second):
					t.Fatal("native queue path never submitted the prompt to the agent")
				}
				require.Zero(t, w.AgentQueuedPrompts("sess"),
					"native queue must not hold the prompt client-side")
				require.Equal(t, int32(1), calls.Load())
				w.mu.Lock()
				require.Len(t, w.messages["sess"], 2, "native queued turn echoes user and assistant")
				require.Len(t, w.activeTurns["sess"], 1)
				w.mu.Unlock()
				close(release)
				require.Eventually(t, func() bool {
					return !w.AgentIsSessionBusy("sess")
				}, 2*time.Second, 5*time.Millisecond)
				require.Equal(t, int32(1), calls.Load())
				return
			}

			require.Equal(t, 1, w.AgentQueuedPrompts("sess"))
			require.Equal(t, []string{"second prompt"}, w.AgentQueuedPromptsList("sess"))
			require.Zero(t, calls.Load(), "client queue must not call session/prompt yet")
			w.mu.Lock()
			require.Empty(t, w.messages["sess"], "client queued prompt must not echo yet")
			require.Empty(t, w.activeTurns["sess"])
			w.mu.Unlock()
			close(release)
		})
	}
}

func TestNativeQueueRoutesConcurrentTurns(t *testing.T) {
	t.Parallel()

	set := queueSet(t, `{"crush":{"extensions":["queue"]}}`)
	started := make(chan int, 2)
	release := []chan struct{}{make(chan struct{}), make(chan struct{})}
	var mu sync.Mutex
	var calls int
	call := func(context.Context, acpsdk.PromptRequest) (acpsdk.PromptResponse, error) {
		mu.Lock()
		idx := calls
		calls++
		mu.Unlock()
		started <- idx
		<-release[idx]
		return acpsdk.PromptResponse{StopReason: acpsdk.StopReasonEndTurn}, nil
	}
	w := newQueueCapabilityWorkspace(t, set, call)
	w.messages["sess"] = nil
	w.busy["sess"] = false
	w.loaded["sess"] = false

	require.NoError(t, w.run(context.Background(), "sess", "first", nil))
	select {
	case idx := <-started:
		require.Equal(t, 0, idx)
	case <-time.After(2 * time.Second):
		t.Fatal("first turn never submitted")
	}
	require.NoError(t, w.run(context.Background(), "sess", "second", nil))
	select {
	case idx := <-started:
		require.Equal(t, 1, idx)
	case <-time.After(2 * time.Second):
		t.Fatal("native queued turn never submitted")
	}

	require.Equal(t, 1, w.AgentQueuedPrompts("sess"),
		"a native prompt waiting behind the active head is exposed as queued")
	require.Equal(t, []string{"second"}, w.AgentQueuedPromptsList("sess"))
	w.mu.Lock()
	require.Len(t, w.activeTurns["sess"], 2)
	require.Len(t, w.messages["sess"], 4)
	firstAssistantID := w.messages["sess"][1].ID
	secondAssistantID := w.messages["sess"][3].ID
	w.mu.Unlock()

	// Updates while the first turn is active land on the first assistant.
	w.applyUpdate("sess", acpsdk.SessionUpdate{
		AgentMessageChunk: &acpsdk.SessionUpdateAgentMessageChunk{
			Content: acpsdk.TextBlock("first-answer"),
		},
	}, false)

	close(release[0])
	require.Eventually(t, func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		return len(w.activeTurns["sess"]) == 1
	}, 2*time.Second, 5*time.Millisecond)

	// After the first turn retires, updates route to the second assistant.
	w.applyUpdate("sess", acpsdk.SessionUpdate{
		AgentMessageChunk: &acpsdk.SessionUpdateAgentMessageChunk{
			Content: acpsdk.TextBlock("second-answer"),
		},
	}, false)

	close(release[1])
	require.Eventually(t, func() bool {
		return !w.AgentIsSessionBusy("sess")
	}, 2*time.Second, 5*time.Millisecond)

	firstMessage := w.messageByID("sess", firstAssistantID)
	secondMessage := w.messageByID("sess", secondAssistantID)
	firstText := firstMessage.Content().Text
	secondText := secondMessage.Content().Text
	require.Equal(t, "first-answer", firstText)
	require.Equal(t, "second-answer", secondText, "queued turn updates must not fold into the first turn")
}

func TestSteerUnavailableReportsHonestFailure(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		set       capability.Set
		wantState capability.State
	}{
		{
			name:      "declared but not echoed",
			set:       queueSet(t, ""),
			wantState: capability.Denied,
		},
		{
			name: "unknown",
			set: capability.New().Set(capability.Steer, capability.Observation{
				State:  capability.Unknown,
				Source: capability.SourceDefault,
				Scope:  capability.NewScope("mockagent", "1.0.0"),
				Reason: "not observed yet",
			}),
			wantState: capability.Unknown,
		},
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var calls atomic.Int32
			call := func(context.Context, acpsdk.PromptRequest) (acpsdk.PromptResponse, error) {
				calls.Add(1)
				return acpsdk.PromptResponse{}, nil
			}
			w := newQueueCapabilityWorkspace(t, tt.set, call)
			w.messages["sess"] = nil

			err := w.AgentSteer(context.Background(), "sess", "steer me")
			require.Error(t, err)
			var unavailable *capability.UnavailableError
			require.True(t, errors.As(err, &unavailable))
			require.Equal(t, capability.Steer, unavailable.Capability)
			require.Equal(t, tt.wantState, unavailable.Observation.State)
			require.Contains(t, err.Error(), "state="+tt.wantState.String())
			require.Contains(t, err.Error(), "scope=mockagent@1.0.0")
			if tt.wantState == capability.Denied {
				require.Contains(t, err.Error(), "source=negotiation")
				require.Contains(t, err.Error(), "echo")
			}
			require.Zero(t, calls.Load(), "an unavailable steer must not call the agent")
			require.Zero(t, w.AgentQueuedPrompts("sess"), "an unavailable steer must not emulate via queue")
			require.Empty(t, w.AgentQueuedPromptsList("sess"))
			w.mu.Lock()
			require.Empty(t, w.messages["sess"], "an unavailable steer must not echo a user message")
			require.Empty(t, w.activeTurns["sess"])
			require.True(t, w.busy["sess"], "the running turn is untouched")
			w.mu.Unlock()
		})
	}
}

func TestSteerAdvertisedUsesPromptWithoutQueueing(t *testing.T) {
	t.Parallel()

	set := queueSet(t, `{"crush":{"extensions":["steer"]}}`)
	var got acpsdk.PromptRequest
	var calls atomic.Int32
	call := func(_ context.Context, req acpsdk.PromptRequest) (acpsdk.PromptResponse, error) {
		calls.Add(1)
		got = req
		return acpsdk.PromptResponse{StopReason: acpsdk.StopReasonEndTurn}, nil
	}
	w := newQueueCapabilityWorkspace(t, set, call)
	w.messages["sess"] = nil

	require.NoError(t, w.AgentSteer(context.Background(), "sess", "steer me"))
	require.Equal(t, int32(1), calls.Load())
	require.Zero(t, w.AgentQueuedPrompts("sess"))
	require.Equal(t, acpsdk.SessionId("sess"), got.SessionId)
	require.NotEmpty(t, got.Prompt)
	var text strings.Builder
	for _, block := range got.Prompt {
		if block.Text != nil {
			text.WriteString(block.Text.Text)
		}
	}
	require.Equal(t, "steer me", text.String())
	w.mu.Lock()
	require.Empty(t, w.messages["sess"], "steer does not create a new local turn")
	require.Empty(t, w.activeTurns["sess"])
	w.mu.Unlock()

	// Steering with no turn in flight reports an honest error instead of
	// starting a new turn or queueing.
	w.mu.Lock()
	w.busy["sess"] = false
	w.mu.Unlock()
	err := w.AgentSteer(context.Background(), "sess", "late steer")
	require.Error(t, err)
	require.Contains(t, err.Error(), "no turn")
	require.Equal(t, int32(1), calls.Load())
}

func TestNativeQueueExposesAndClearsQueuedPrompts(t *testing.T) {
	t.Parallel()

	set := queueSet(t, `{"crush":{"extensions":["queue"]}}`)
	started := make(chan int, 2)
	release := []chan struct{}{make(chan struct{}), make(chan struct{})}
	var mu sync.Mutex
	var calls int
	call := func(context.Context, acpsdk.PromptRequest) (acpsdk.PromptResponse, error) {
		mu.Lock()
		idx := calls
		calls++
		mu.Unlock()
		started <- idx
		<-release[idx]
		return acpsdk.PromptResponse{StopReason: acpsdk.StopReasonEndTurn}, nil
	}
	w := newQueueCapabilityWorkspace(t, set, call)
	w.messages["sess"] = nil
	w.busy["sess"] = false
	w.loaded["sess"] = false

	require.NoError(t, w.run(context.Background(), "sess", "first", nil))
	select {
	case idx := <-started:
		require.Equal(t, 0, idx)
	case <-time.After(2 * time.Second):
		t.Fatal("first turn never submitted")
	}
	require.NoError(t, w.run(context.Background(), "sess", "second", nil))
	select {
	case idx := <-started:
		require.Equal(t, 1, idx)
	case <-time.After(2 * time.Second):
		t.Fatal("native queued turn never submitted")
	}

	require.Equal(t, 1, w.AgentQueuedPrompts("sess"))
	require.Equal(t, []string{"second"}, w.AgentQueuedPromptsList("sess"))

	w.AgentClearQueue("sess")
	require.Zero(t, w.AgentQueuedPrompts("sess"), "clear hides native queued prompts")
	require.Empty(t, w.AgentQueuedPromptsList("sess"))
	require.True(t, w.AgentIsSessionBusy("sess"), "clearing the queue leaves the running turn alone")

	close(release[0])
	close(release[1])
	require.Eventually(t, func() bool {
		return !w.AgentIsSessionBusy("sess")
	}, 2*time.Second, 5*time.Millisecond)
}
