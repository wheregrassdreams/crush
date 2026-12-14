package workspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/capability"
	"github.com/charmbracelet/crush/internal/message"
)

func strategySet(entries ...capability.Entry) capability.Set {
	return capability.New().With(entries...)
}

func strategyObservation(name string, state capability.State, source capability.Source, reason string) capability.Entry {
	return capability.Entry{
		Name: name,
		Observation: capability.Observation{
			State:  state,
			Source: source,
			Scope:  capability.NewScope("mockagent", "1.0.0"),
			Reason: reason,
		},
	}
}

func newStrategyWorkspace(set capability.Set) *ACPWorkspace {
	return &ACPWorkspace{
		agentInfo: AgentInfo{Name: "mockagent", Version: "1.0.0"},
		capSet:    set,
		caps:      capabilitiesFromSet(set),
		messages:  map[string][]message.Message{},
		busy:      map[string]bool{},
		replay:    map[string]bool{},
		loaded:    map[string]bool{},
		queued:    map[string][]queuedPrompt{},
		commands:  map[string][]AgentCommand{},
	}
}

func TestStrategyTableCoversEveryAction(t *testing.T) {
	t.Parallel()

	actions := []Action{
		ActionResume,
		ActionFork,
		ActionCancel,
		ActionCompact,
		ActionSteer,
		ActionQueue,
		ActionPromptImages,
		ActionSystemPrompt,
	}
	for _, action := range actions {
		row, ok := strategyTable[action]
		require.True(t, ok, "missing strategy row for %s", action)
		require.NotEmpty(t, row.strategies, "strategy row for %s must not be empty", action)
	}

	// Portable fork stays documented as a consent-gated future strategy
	// but cannot be chosen until implemented.
	var portable Strategy
	for _, strategy := range strategyTable[ActionFork].strategies {
		if strategy.Kind == StrategyPortableFork {
			portable = strategy
		}
	}
	require.Equal(t, StrategyPortableFork, portable.Kind)
	require.Contains(t, portable.Requires, RequirementConsent)
	require.Contains(t, portable.Requires, RequirementImplementation)
	require.Equal(t, compactCommandName, strategyTable[ActionCompact].strategies[0].Command)
	require.Contains(t, strategyTable[ActionCompact].strategies[0].Requires, RequirementAgentCommand)
}

func TestResolveEveryStrategyRow(t *testing.T) {
	t.Parallel()

	scope := capability.NewScope("mockagent", "1.0.0")
	set := func(entries ...capability.Entry) capability.Set {
		return strategySet(entries...)
	}
	adv := func(name string) capability.Entry {
		return strategyObservation(name, capability.Advertised, capability.SourceInitialize, "")
	}
	deny := func(name, reason string) capability.Entry {
		return strategyObservation(name, capability.Denied, capability.SourceInitialize, reason)
	}
	unknown := func(name string) capability.Entry {
		return strategyObservation(name, capability.Unknown, capability.SourceDefault, "not observed")
	}

	tests := []struct {
		name       string
		action     Action
		set        capability.Set
		commands   map[string][]AgentCommand
		sessionID  string
		current    string
		wantKind   StrategyKind
		wantCmd    string
		wantErr    bool
		wantErrCap string
		wantState  capability.State
		wantSource capability.Source
		wantReason string
	}{
		{
			name:     "resume available prefers session/load",
			action:   ActionResume,
			set:      set(adv(capability.LoadSession), adv(capability.ResumeSession)),
			wantKind: StrategySessionLoad,
		},
		{
			name:     "resume falls back to session/resume",
			action:   ActionResume,
			set:      set(deny(capability.LoadSession, "no load"), adv(capability.ResumeSession)),
			wantKind: StrategySessionResume,
		},
		{
			name:     "resume unknown opens as new",
			action:   ActionResume,
			set:      set(unknown(capability.LoadSession), unknown(capability.ResumeSession)),
			wantKind: StrategyOpenNew,
		},
		{
			name:     "fork available uses session/fork",
			action:   ActionFork,
			set:      set(adv(capability.ForkSession)),
			wantKind: StrategySessionFork,
		},
		{
			name:       "fork unavailable reports provenance and never invents portable fork",
			action:     ActionFork,
			set:        set(deny(capability.ForkSession, "initialize did not advertise sessionCapabilities.fork")),
			wantErr:    true,
			wantErrCap: capability.ForkSession,
			wantState:  capability.Denied,
			wantSource: capability.SourceInitialize,
			wantReason: "sessionCapabilities.fork",
		},
		{
			name:       "fork unknown reports unknown",
			action:     ActionFork,
			set:        set(unknown(capability.ForkSession)),
			wantErr:    true,
			wantErrCap: capability.ForkSession,
			wantState:  capability.Unknown,
			wantSource: capability.SourceDefault,
			wantReason: "not observed",
		},
		{
			name:     "cancel is always session/cancel",
			action:   ActionCancel,
			set:      capability.New(),
			wantKind: StrategySessionCancel,
		},
		{
			name:      "compact available uses exact advertised command",
			action:    ActionCompact,
			set:       capability.New(),
			commands:  map[string][]AgentCommand{"sess": {{Name: "review"}, {Name: "Compact"}}},
			sessionID: "sess",
			wantKind:  StrategyCompactCommand,
			wantCmd:   "Compact",
		},
		{
			name:       "compact unavailable when command list has no compact",
			action:     ActionCompact,
			set:        capability.New(),
			commands:   map[string][]AgentCommand{"sess": {{Name: "review"}}},
			sessionID:  "sess",
			wantErr:    true,
			wantErrCap: "command.compact",
			wantState:  capability.Denied,
			wantSource: capability.SourceSession,
			wantReason: "no compaction command",
		},
		{
			name:       "compact unavailable before commands observed",
			action:     ActionCompact,
			set:        capability.New(),
			sessionID:  "sess",
			wantErr:    true,
			wantErrCap: "command.compact",
			wantState:  capability.Unknown,
			wantSource: capability.SourceSession,
			wantReason: "no compaction command",
		},
		{
			name:     "compact resolves current session command when no session passed",
			action:   ActionCompact,
			set:      capability.New(),
			commands: map[string][]AgentCommand{"sess": {{Name: "compact"}}},
			current:  "sess",
			wantKind: StrategyCompactCommand,
			wantCmd:  "compact",
		},
		{
			name:     "steer available uses negotiated steer",
			action:   ActionSteer,
			set:      set(adv(capability.Steer)),
			wantKind: StrategySteer,
		},
		{
			name:     "steer denied falls back to client queue",
			action:   ActionSteer,
			set:      set(deny(capability.Steer, "agent did not echo steer")),
			wantKind: StrategyClientQueue,
		},
		{
			name:     "steer unknown falls back to client queue",
			action:   ActionSteer,
			set:      set(unknown(capability.Steer)),
			wantKind: StrategyClientQueue,
		},
		{
			name:     "queue available uses native queue",
			action:   ActionQueue,
			set:      set(adv(capability.Queue)),
			wantKind: StrategyNativeQueue,
		},
		{
			name:     "queue denied falls back to client queue",
			action:   ActionQueue,
			set:      set(deny(capability.Queue, "agent did not echo queue")),
			wantKind: StrategyClientQueue,
		},
		{
			name:     "queue unknown falls back to client queue",
			action:   ActionQueue,
			set:      set(unknown(capability.Queue)),
			wantKind: StrategyClientQueue,
		},
		{
			name:     "prompt images available uses image blocks",
			action:   ActionPromptImages,
			set:      set(adv(capability.PromptImages)),
			wantKind: StrategyPromptImages,
		},
		{
			name:     "prompt images denied falls back to @path text",
			action:   ActionPromptImages,
			set:      set(deny(capability.PromptImages, "initialize did not advertise image")),
			wantKind: StrategyPromptImagePaths,
		},
		{
			name:     "prompt images unknown falls back to @path text",
			action:   ActionPromptImages,
			set:      set(unknown(capability.PromptImages)),
			wantKind: StrategyPromptImagePaths,
		},
		{
			name:     "system prompt available appends",
			action:   ActionSystemPrompt,
			set:      set(adv(capability.SystemPrompt)),
			wantKind: StrategySystemPromptAppend,
		},
		{
			name:     "system prompt denied drops",
			action:   ActionSystemPrompt,
			set:      set(deny(capability.SystemPrompt, "initialize did not advertise systemPrompt")),
			wantKind: StrategySystemPromptDrop,
		},
		{
			name:     "system prompt unknown drops",
			action:   ActionSystemPrompt,
			set:      set(unknown(capability.SystemPrompt)),
			wantKind: StrategySystemPromptDrop,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			w := newStrategyWorkspace(tt.set)
			w.commands = tt.commands
			w.current = tt.current

			var (
				strategy Strategy
				err      error
			)
			if tt.sessionID != "" {
				strategy, err = w.ResolveForSession(tt.action, tt.sessionID)
			} else {
				strategy, err = w.Resolve(tt.action)
			}

			if tt.wantErr {
				require.Error(t, err)
				var unavailable *capability.UnavailableError
				require.True(t, errors.As(err, &unavailable), "want UnavailableError, got %T: %v", err, err)
				require.Equal(t, tt.wantErrCap, unavailable.Capability)
				require.Equal(t, tt.wantState, unavailable.Observation.State)
				require.Equal(t, tt.wantSource, unavailable.Observation.Source)
				require.Equal(t, scope, unavailable.Observation.Scope)
				require.Contains(t, unavailable.Observation.Reason, tt.wantReason)
				require.Contains(t, err.Error(), "state="+tt.wantState.String())
				require.Contains(t, err.Error(), "source="+string(tt.wantSource))
				require.Contains(t, err.Error(), "scope=mockagent@1.0.0")
				require.Contains(t, err.Error(), "reason=")
				return
			}

			require.NoError(t, err)
			require.Equal(t, tt.wantKind, strategy.Kind)
			if tt.wantCmd != "" {
				require.Equal(t, tt.wantCmd, strategy.Command)
			}
		})
	}
}

func TestResolveUnknownActionReportsUnavailable(t *testing.T) {
	t.Parallel()

	w := newStrategyWorkspace(capability.New())
	_, err := w.Resolve(Action("not-an-action"))
	require.Error(t, err)
	var unavailable *capability.UnavailableError
	require.True(t, errors.As(err, &unavailable))
	require.Equal(t, capability.Unknown, unavailable.Observation.State)
	require.Equal(t, capability.SourceDefault, unavailable.Observation.Source)
	require.Equal(t, "mockagent@1.0.0", unavailable.Observation.Scope.String())
	require.Contains(t, unavailable.Observation.Reason, "unknown action")
}

// TestEnsureLoadedUsesStrategyTable proves the resume call site follows the
// strategy table: load wins when advertised, resume is the fallback, and
// neither opens the session as new without calling the agent.
func TestEnsureLoadedUsesStrategyTable(t *testing.T) {
	t.Parallel()

	cached := []message.Message{{
		ID:        "cached-1",
		Role:      message.User,
		SessionID: "sess",
		Parts:     []message.ContentPart{message.TextContent{Text: "cached prompt"}},
	}}

	tests := []struct {
		name         string
		set          capability.Set
		wantResolve  StrategyKind
		wantLoads    int
		wantResumes  int
		wantMessages int
	}{
		{
			name: "preferred load replays",
			set: strategySet(
				strategyObservation(capability.LoadSession, capability.Advertised, capability.SourceInitialize, ""),
				strategyObservation(capability.ResumeSession, capability.Advertised, capability.SourceInitialize, ""),
			),
			wantResolve:  StrategySessionLoad,
			wantLoads:    1,
			wantMessages: 0,
		},
		{
			name: "fallback resume restores local transcript",
			set: strategySet(
				strategyObservation(capability.LoadSession, capability.Denied, capability.SourceInitialize, "no load"),
				strategyObservation(capability.ResumeSession, capability.Advertised, capability.SourceInitialize, ""),
			),
			wantResolve:  StrategySessionResume,
			wantResumes:  1,
			wantMessages: 1,
		},
		{
			name: "neither capability opens as new with warning",
			set: strategySet(
				strategyObservation(capability.LoadSession, capability.Denied, capability.SourceInitialize, "no load"),
				strategyObservation(capability.ResumeSession, capability.Denied, capability.SourceInitialize, "no resume"),
			),
			wantResolve:  StrategyOpenNew,
			wantMessages: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			io := &fakeSessionIO{}
			w, cache := newHistoryTestWorkspace(t, Capabilities{}, io)
			w.capSet = tt.set
			w.caps = capabilitiesFromSet(tt.set)
			require.NoError(t, cache.Save("sess", cached))

			strategy, err := w.Resolve(ActionResume)
			require.NoError(t, err)
			require.Equal(t, tt.wantResolve, strategy.Kind)

			msgs, err := w.ListMessages(context.Background(), "sess")
			require.NoError(t, err)
			require.Len(t, msgs, tt.wantMessages)
			require.Equal(t, tt.wantLoads, io.loadCalls)
			require.Equal(t, tt.wantResumes, io.resumeCalls)
			w.mu.Lock()
			require.True(t, w.loaded["sess"])
			w.mu.Unlock()
		})
	}
}

// TestAgentSteerUsesStrategyTable proves AgentSteer takes the table's
// preferred strategy when negotiated and returns its provenance-carrying
// honest failure when not, without emulating steer through the client queue.
func TestAgentSteerUsesStrategyTable(t *testing.T) {
	t.Parallel()

	adv := strategyObservation(capability.Steer, capability.Advertised, capability.SourceNegotiation, "")
	denied := strategyObservation(capability.Steer, capability.Denied, capability.SourceNegotiation, "client declared extension steer but agent did not echo it")

	t.Run("preferred steer sends prompt", func(t *testing.T) {
		t.Parallel()

		var calls atomic.Int32
		w := newQueueCapabilityWorkspace(t, capabilitySetFromInitialize(
			AgentInfo{Name: "mockagent", Version: "1.0.0"},
			acpsdk.AgentCapabilities{},
			nil,
		).Set(capability.Steer, adv.Observation), func(context.Context, acpsdk.PromptRequest) (acpsdk.PromptResponse, error) {
			calls.Add(1)
			return acpsdk.PromptResponse{StopReason: acpsdk.StopReasonEndTurn}, nil
		})
		w.messages["sess"] = nil

		strategy, err := w.Resolve(ActionSteer)
		require.NoError(t, err)
		require.Equal(t, StrategySteer, strategy.Kind)
		require.NoError(t, w.AgentSteer(context.Background(), "sess", "steer me"))
		require.Equal(t, int32(1), calls.Load())
		require.Zero(t, w.AgentQueuedPrompts("sess"))
	})

	t.Run("unavailable steer reports table honest failure", func(t *testing.T) {
		t.Parallel()

		var calls atomic.Int32
		w := newQueueCapabilityWorkspace(t, strategySet(denied), func(context.Context, acpsdk.PromptRequest) (acpsdk.PromptResponse, error) {
			calls.Add(1)
			return acpsdk.PromptResponse{}, nil
		})
		w.messages["sess"] = nil

		strategy, err := w.Resolve(ActionSteer)
		require.NoError(t, err)
		require.Equal(t, StrategyClientQueue, strategy.Kind, "table fallback is the client queue")

		err = w.AgentSteer(context.Background(), "sess", "steer me")
		require.Error(t, err)
		var unavailable *capability.UnavailableError
		require.True(t, errors.As(err, &unavailable))
		require.Equal(t, capability.Steer, unavailable.Capability)
		require.Equal(t, capability.Denied, unavailable.Observation.State)
		require.Contains(t, err.Error(), "scope=mockagent@1.0.0")
		require.Zero(t, calls.Load())
		require.Zero(t, w.AgentQueuedPrompts("sess"))
	})
}

// TestQueueAdmissionUsesStrategyTable proves the busy-prompt admission path
// takes the table's answer for native queue versus the client-queue fallback.
func TestQueueAdmissionUsesStrategyTable(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		set        capability.Set
		wantKind   StrategyKind
		wantNative bool
	}{
		{
			name:       "advertised queue is native",
			set:        strategySet(strategyObservation(capability.Queue, capability.Advertised, capability.SourceNegotiation, "")),
			wantKind:   StrategyNativeQueue,
			wantNative: true,
		},
		{
			name:       "denied queue falls back to client",
			set:        strategySet(strategyObservation(capability.Queue, capability.Denied, capability.SourceNegotiation, "not echoed")),
			wantKind:   StrategyClientQueue,
			wantNative: false,
		},
		{
			name:       "unknown queue falls back to client",
			set:        strategySet(strategyObservation(capability.Queue, capability.Unknown, capability.SourceDefault, "not observed")),
			wantKind:   StrategyClientQueue,
			wantNative: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			started := make(chan struct{}, 1)
			release := make(chan struct{})
			call := func(context.Context, acpsdk.PromptRequest) (acpsdk.PromptResponse, error) {
				started <- struct{}{}
				<-release
				return acpsdk.PromptResponse{StopReason: acpsdk.StopReasonEndTurn}, nil
			}
			w := newQueueCapabilityWorkspace(t, tt.set, call)
			w.capSet = tt.set
			w.caps = capabilitiesFromSet(tt.set)

			strategy, err := w.Resolve(ActionQueue)
			require.NoError(t, err)
			require.Equal(t, tt.wantKind, strategy.Kind)

			require.NoError(t, w.run(context.Background(), "sess", "busy prompt", nil))
			if tt.wantNative {
				select {
				case <-started:
				case <-time.After(2 * time.Second):
					t.Fatal("native queue path never reached session/prompt")
				}
				require.Zero(t, w.AgentQueuedPrompts("sess"))
				close(release)
				require.Eventually(t, func() bool {
					return !w.AgentIsSessionBusy("sess")
				}, 2*time.Second, 5*time.Millisecond)
				return
			}
			require.Equal(t, 1, w.AgentQueuedPrompts("sess"))
			close(release)
		})
	}
}

// TestPromptPayloadUsesStrategyTable proves the prompt-building call site
// follows the table's images strategy: image blocks when advertised, @path
// text on the fallback, including unknown observations.
func TestPromptPayloadUsesStrategyTable(t *testing.T) {
	t.Parallel()

	att := imageAttachment(t, "/tmp/red.png")

	tests := []struct {
		name       string
		set        capability.Set
		wantKind   StrategyKind
		wantBlocks int
		wantFall   int
	}{
		{
			name:       "advertised images become blocks",
			set:        strategySet(strategyObservation(capability.PromptImages, capability.Advertised, capability.SourceInitialize, "")),
			wantKind:   StrategyPromptImages,
			wantBlocks: 2,
			wantFall:   0,
		},
		{
			name:       "denied images fall back to @path text",
			set:        strategySet(strategyObservation(capability.PromptImages, capability.Denied, capability.SourceInitialize, "no image")),
			wantKind:   StrategyPromptImagePaths,
			wantBlocks: 1,
			wantFall:   1,
		},
		{
			name:       "unknown images fall back to @path text",
			set:        strategySet(strategyObservation(capability.PromptImages, capability.Unknown, capability.SourceDefault, "not observed")),
			wantKind:   StrategyPromptImagePaths,
			wantBlocks: 1,
			wantFall:   1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			w := newStrategyWorkspace(tt.set)
			strategy, err := w.Resolve(ActionPromptImages)
			require.NoError(t, err)
			require.Equal(t, tt.wantKind, strategy.Kind)

			turn := w.beginTurn("sess", "look at this", []message.Attachment{att})
			require.Len(t, turn.payload.Blocks, tt.wantBlocks)
			require.Equal(t, tt.wantFall, turn.payload.ImageFallbacks)
			if tt.wantFall > 0 {
				require.Contains(t, turn.payload.Text, "@"+att.FilePath)
			}
			if tt.wantFall == 0 {
				require.NotNil(t, turn.payload.Blocks[1].Image)
				require.NotContains(t, turn.payload.Text, "@"+att.FilePath)
			}
		})
	}
}

// TestSystemPromptCallSiteUsesStrategyTable proves session creation resolves
// the system-prompt action through the table: advertised appends context
// files, unavailable drops them without sending a prompt.
func TestSystemPromptCallSiteUsesStrategyTable(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		set        capability.Set
		wantKind   StrategyKind
		wantPrompt bool
	}{
		{
			name:       "advertised appends system prompt",
			set:        strategySet(strategyObservation(capability.SystemPrompt, capability.Advertised, capability.SourceInitialize, "")),
			wantKind:   StrategySystemPromptAppend,
			wantPrompt: true,
		},
		{
			name:       "denied drops system prompt",
			set:        strategySet(strategyObservation(capability.SystemPrompt, capability.Denied, capability.SourceInitialize, "no system prompt")),
			wantKind:   StrategySystemPromptDrop,
			wantPrompt: false,
		},
		{
			name:       "unknown drops system prompt",
			set:        strategySet(strategyObservation(capability.SystemPrompt, capability.Unknown, capability.SourceDefault, "not observed")),
			wantKind:   StrategySystemPromptDrop,
			wantPrompt: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			io := &fakeSessionIO{}
			w, _ := newHistoryTestWorkspace(t, Capabilities{}, io)
			w.capSet = tt.set
			w.caps = capabilitiesFromSet(tt.set)
			require.NoError(t, os.WriteFile(
				filepath.Join(w.cwd, "AGENTS.md"),
				[]byte("project rules"),
				0o644,
			))
			configIO := &fakeConfigIO{
				base:    modelConfigOptions("model-a", "model-a"),
				session: make(map[acpsdk.SessionId][]acpsdk.SessionConfigOption),
			}
			w.configIO = configIO

			strategy, err := w.Resolve(ActionSystemPrompt)
			require.NoError(t, err)
			require.Equal(t, tt.wantKind, strategy.Kind)

			_, err = w.CreateSession(context.Background(), "system prompt")
			require.NoError(t, err)
			reqs := configIO.newRequests()
			require.Len(t, reqs, 1)
			if tt.wantPrompt {
				require.NotNil(t, reqs[0].SystemPrompt)
				require.Equal(t, acpsdk.SystemPromptModeAppend, reqs[0].SystemPrompt.Mode)
				require.Contains(t, reqs[0].SystemPrompt.Content[0].Text.Text, "project rules")
				return
			}
			require.Nil(t, reqs[0].SystemPrompt)
		})
	}
}

// TestCompactCallSiteUsesStrategyTable proves compact resolution takes the
// advertised command from the session and reports "no compaction command"
// when it is absent, never inventing a prompt.
func TestCompactCallSiteUsesStrategyTable(t *testing.T) {
	t.Parallel()

	w := newStrategyWorkspace(capability.New())
	w.commands["sess"] = []AgentCommand{{Name: "review"}, {Name: "Compact"}}
	strategy, err := w.ResolveForSession(ActionCompact, "sess")
	require.NoError(t, err)
	require.Equal(t, StrategyCompactCommand, strategy.Kind)
	require.Equal(t, "Compact", strategy.Command)

	w.commands["sess"] = []AgentCommand{{Name: "review"}}
	_, err = w.ResolveForSession(ActionCompact, "sess")
	require.Error(t, err)
	var unavailable *capability.UnavailableError
	require.True(t, errors.As(err, &unavailable))
	require.Equal(t, capability.Denied, unavailable.Observation.State)
	require.Equal(t, capability.SourceSession, unavailable.Observation.Source)
	require.Equal(t, "mockagent@1.0.0", unavailable.Observation.Scope.String())
	require.Equal(t, "no compaction command", unavailable.Observation.Reason)
	require.Contains(t, err.Error(), "no compaction command")
}

// TestAgentCancelUsesStrategyTable proves cancel resolves through the table
// and still reaches the agent's session/cancel notification.
func TestAgentCancelUsesStrategyTable(t *testing.T) {
	t.Parallel()

	w := newStrategyWorkspace(capability.New())
	w.ctx = context.Background()
	var got acpsdk.CancelNotification
	var calls atomic.Int32
	w.cancelCall = func(_ context.Context, notification acpsdk.CancelNotification) error {
		calls.Add(1)
		got = notification
		return nil
	}

	strategy, err := w.Resolve(ActionCancel)
	require.NoError(t, err)
	require.Equal(t, StrategySessionCancel, strategy.Kind)
	w.AgentCancel("sess")
	require.Equal(t, int32(1), calls.Load())
	require.Equal(t, acpsdk.SessionId("sess"), got.SessionId)
}

// TestForkUnavailableUsesStrategyTable proves the fork call site resolves
// through the table, preserves the honest failure provenance, and never
// invents a portable fork when session/fork is unavailable.
func TestForkUnavailableUsesStrategyTable(t *testing.T) {
	t.Parallel()

	set := strategySet(strategyObservation(
		capability.ForkSession,
		capability.Denied,
		capability.SourceInitialize,
		"initialize did not advertise sessionCapabilities.fork",
	))
	io := &fakeSessionIO{}
	w, _ := newHistoryTestWorkspace(t, Capabilities{}, io)
	w.capSet = set
	w.caps = capabilitiesFromSet(set)

	strategy, err := w.Resolve(ActionFork)
	require.Error(t, err)
	require.Equal(t, Strategy{}, strategy, "portable fork must not be selected")
	var unavailable *capability.UnavailableError
	require.True(t, errors.As(err, &unavailable))
	require.Equal(t, capability.ForkSession, unavailable.Capability)
	require.Equal(t, capability.Denied, unavailable.Observation.State)
	require.Contains(t, unavailable.Observation.Scope.String(), "mock")
	require.Contains(t, unavailable.Observation.Reason, "fork")

	require.False(t, w.CanForkSession())
	_, forkErr := w.ForkSession(context.Background(), "parent")
	require.ErrorIs(t, forkErr, ErrACPUnsupported)
	var forkUnavailable *capability.UnavailableError
	require.True(t, errors.As(forkErr, &forkUnavailable))
	require.Equal(t, capability.ForkSession, forkUnavailable.Capability)
	require.Contains(t, forkErr.Error(), "sessionCapabilities.fork")
	require.Zero(t, io.forkCalls)
}

// TestStrategyForkAvailableUsesTable proves the available fork path still
// resolves to session/fork and dispatches to the agent.
func TestStrategyForkAvailableUsesTable(t *testing.T) {
	t.Parallel()

	io := &fakeSessionIO{forkResp: acpsdk.UnstableForkSessionResponse{SessionId: "child"}}
	w := forkTestWorkspace(t, Capabilities{}, io)
	set := strategySet(strategyObservation(capability.ForkSession, capability.Advertised, capability.SourceInitialize, ""))
	w.capSet = set
	w.caps = capabilitiesFromSet(set)

	strategy, err := w.Resolve(ActionFork)
	require.NoError(t, err)
	require.Equal(t, StrategySessionFork, strategy.Kind)
	require.True(t, w.CanForkSession())
	forked, err := w.ForkSession(context.Background(), "parent")
	require.NoError(t, err)
	require.Equal(t, "child", forked.ID)
	require.Equal(t, 1, io.forkCalls)
}
