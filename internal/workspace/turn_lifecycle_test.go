package workspace

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/capability"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/pubsub"
	"github.com/charmbracelet/crush/internal/session"
)

// newTurnLifecycleWorkspace builds a workspace with one idle, loaded session
// and a prompt transport supplied by the test.
func newTurnLifecycleWorkspace(t *testing.T, call promptCall) *ACPWorkspace {
	t.Helper()
	w := newQueueCapabilityWorkspace(t, capability.New(), call)
	w.mu.Lock()
	w.busy["sess"] = false
	w.mu.Unlock()
	w.events = make(chan tea.Msg, 128)
	w.cancelCall = func(context.Context, acpsdk.CancelNotification) error {
		return nil
	}
	return w
}

// collectUntilRunComplete drains events until RunComplete or the deadline.
func collectUntilRunComplete(t *testing.T, w *ACPWorkspace, timeout time.Duration) (RunComplete, []tea.Msg) {
	t.Helper()
	deadline := time.After(timeout)
	var events []tea.Msg
	for {
		select {
		case raw := <-w.events:
			events = append(events, raw)
			if ev, ok := raw.(pubsub.Event[RunComplete]); ok {
				return ev.Payload, events
			}
		case <-deadline:
			t.Fatalf("timed out waiting for RunComplete; got %d events", len(events))
		}
	}
}

// stampedAssistantEvent returns the last emitted finished assistant message.
func stampedAssistantEvent(events []tea.Msg) (message.Message, bool) {
	var found message.Message
	ok := false
	for _, raw := range events {
		ev, isMsg := raw.(pubsub.Event[message.Message])
		if !isMsg || ev.Payload.Role != message.Assistant || !ev.Payload.IsFinished() {
			continue
		}
		found = ev.Payload
		ok = true
	}
	return found, ok
}

func TestFinishTurnStampsErrorAndSanitizesFailure(t *testing.T) {
	t.Parallel()

	rawErr := errors.New("prompt: {\"code\":-32603,\"message\":\"Internal error\",\"data\":{\"details\":\"line one\\nline two\"}}")
	w := newTurnLifecycleWorkspace(t, func(context.Context, acpsdk.PromptRequest) (acpsdk.PromptResponse, error) {
		return acpsdk.PromptResponse{}, rawErr
	})
	require.NoError(t, w.run(context.Background(), "sess", "hello", nil))

	complete, events := collectUntilRunComplete(t, w, 3*time.Second)
	require.NotEmpty(t, complete.Error, "RunComplete must carry the error text")
	require.NotContains(t, complete.Error, "{", "the raw JSON blob must not leak into RunComplete")
	require.NotContains(t, complete.Error, `"code"`)
	require.Contains(t, complete.Error, "Internal error")
	require.NotContains(t, complete.Error, "\n", "the error summary must be single-line")
	require.False(t, complete.Cancelled)

	stamped, ok := stampedAssistantEvent(events)
	require.True(t, ok, "the assistant message must be emitted with a Finish part")
	finish := stamped.FinishPart()
	require.NotNil(t, finish)
	require.Equal(t, message.FinishReasonError, finish.Reason)
	require.Equal(t, complete.Error, finish.Message)
	require.NotContains(t, finish.Message, "{")
	require.NotContains(t, finish.Message, "\n")
	require.True(t, stamped.IsFinished())

	// The Finish event must precede RunComplete so the UI retires the spinner
	// from a finalized message.
	finishIdx, completeIdx := -1, -1
	for i, raw := range events {
		switch ev := raw.(type) {
		case pubsub.Event[message.Message]:
			if ev.Payload.ID == stamped.ID && ev.Payload.IsFinished() {
				finishIdx = i
			}
		case pubsub.Event[RunComplete]:
			completeIdx = i
		}
	}
	require.Greater(t, finishIdx, -1)
	require.Greater(t, completeIdx, finishIdx)
	require.False(t, w.AgentIsSessionBusy("sess"), "a finished turn must clear busy before RunComplete")
}

func TestFinishTurnStampsCancelledStopReason(t *testing.T) {
	t.Parallel()

	w := newTurnLifecycleWorkspace(t, func(context.Context, acpsdk.PromptRequest) (acpsdk.PromptResponse, error) {
		return acpsdk.PromptResponse{StopReason: acpsdk.StopReasonCancelled}, nil
	})
	require.NoError(t, w.run(context.Background(), "sess", "stop me", nil))

	complete, events := collectUntilRunComplete(t, w, 3*time.Second)
	require.True(t, complete.Cancelled, "StopReasonCancelled must set RunComplete.Cancelled")
	require.Empty(t, complete.Error)
	stamped, ok := stampedAssistantEvent(events)
	require.True(t, ok)
	require.Equal(t, message.FinishReasonCanceled, stamped.FinishReason())
	require.True(t, stamped.IsFinished())
	w.mu.Lock()
	require.Equal(t, "cancelled", w.lastStop["sess"])
	w.mu.Unlock()
}

func TestFinishTurnSuccessStopReasons(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		stop acpsdk.StopReason
		want message.FinishReason
	}{
		{name: "end turn", stop: acpsdk.StopReasonEndTurn, want: message.FinishReasonEndTurn},
		{name: "max tokens", stop: acpsdk.StopReasonMaxTokens, want: message.FinishReasonMaxTokens},
		{name: "refusal", stop: acpsdk.StopReasonRefusal, want: message.FinishReasonContentFilter},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			w := newTurnLifecycleWorkspace(t, func(context.Context, acpsdk.PromptRequest) (acpsdk.PromptResponse, error) {
				return acpsdk.PromptResponse{StopReason: tt.stop}, nil
			})
			require.NoError(t, w.run(context.Background(), "sess", "hello", nil))
			complete, events := collectUntilRunComplete(t, w, 3*time.Second)
			require.Empty(t, complete.Error)
			require.False(t, complete.Cancelled)
			stamped, ok := stampedAssistantEvent(events)
			require.True(t, ok)
			require.Equal(t, tt.want, stamped.FinishReason())
		})
	}
}

func TestTurnStallEmitsEventWithoutFailingPrompt(t *testing.T) {
	t.Setenv("ACP_TURN_IDLE_TIMEOUT_SECONDS", "1")
	t.Setenv("ACP_CANCEL_GRACE_SECONDS", "5")

	started := make(chan struct{})
	release := make(chan struct{})
	w := newTurnLifecycleWorkspace(t, func(context.Context, acpsdk.PromptRequest) (acpsdk.PromptResponse, error) {
		close(started)
		<-release
		return acpsdk.PromptResponse{StopReason: acpsdk.StopReasonEndTurn}, nil
	})
	require.NoError(t, w.run(context.Background(), "sess", "think hard", nil))
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("prompt never started")
	}

	var stalled TurnStalled
	stallDeadline := time.After(3 * time.Second)
	for stalled.SessionID == "" {
		select {
		case raw := <-w.events:
			switch ev := raw.(type) {
			case pubsub.Event[TurnStalled]:
				stalled = ev.Payload
			case pubsub.Event[RunComplete]:
				t.Fatal("a stalled but working turn must not auto-fail")
			}
		case <-stallDeadline:
			t.Fatal("no TurnStalled event after the idle window")
		}
	}
	require.Equal(t, "sess", stalled.SessionID)
	require.GreaterOrEqual(t, stalled.Elapsed, 900*time.Millisecond)
	require.Equal(t, time.Second, stalled.IdleTimeout)
	require.True(t, w.AgentIsSessionBusy("sess"), "the turn is still running while stalled")

	close(release)
	complete, events := collectUntilRunComplete(t, w, 3*time.Second)
	require.Empty(t, complete.Error)
	require.False(t, complete.Cancelled)
	stamped, ok := stampedAssistantEvent(events)
	require.True(t, ok)
	require.Equal(t, message.FinishReasonEndTurn, stamped.FinishReason())
}

func TestCancelGraceForceRetiresHungPrompt(t *testing.T) {
	t.Setenv("ACP_CANCEL_GRACE_SECONDS", "1")
	t.Setenv("ACP_TURN_IDLE_TIMEOUT_SECONDS", "60")

	started := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releasePrompt := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releasePrompt)

	w := newTurnLifecycleWorkspace(t, func(context.Context, acpsdk.PromptRequest) (acpsdk.PromptResponse, error) {
		close(started)
		<-release // intentionally ignores cancellation
		return acpsdk.PromptResponse{StopReason: acpsdk.StopReasonEndTurn}, nil
	})
	var cancelCalls atomic.Int32
	w.cancelCall = func(context.Context, acpsdk.CancelNotification) error {
		cancelCalls.Add(1)
		return nil
	}
	require.NoError(t, w.run(context.Background(), "sess", "hang", nil))
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("prompt never started")
	}

	cancelledAt := time.Now()
	w.AgentCancel("sess")
	complete, events := collectUntilRunComplete(t, w, 3*time.Second)
	require.GreaterOrEqual(t, time.Since(cancelledAt), 700*time.Millisecond,
		"force-retire must wait for the cancel grace period")
	require.Equal(t, int32(1), cancelCalls.Load())
	require.True(t, complete.Cancelled)
	require.Empty(t, complete.Error)
	stamped, ok := stampedAssistantEvent(events)
	require.True(t, ok, "force-retire must stamp a cancelled Finish part")
	require.Equal(t, message.FinishReasonCanceled, stamped.FinishReason())
	require.False(t, w.AgentIsSessionBusy("sess"), "force-retire must clear busy")
	releasePrompt()
}

func TestSanitizeTurnError(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		err  error
		want string
	}{
		{
			name: "json rpc blob",
			err:  errors.New(`prompt: {"code":-32603,"message":"Internal error","data":{"details":"upstream failed"}}`),
			want: "prompt: Internal error: upstream failed",
		},
		{
			name: "multiline control and ansi",
			err:  errors.New("provider failed\x1b[31m badly\x1b[0m\nsecond\tline\r\nthird"),
			want: "provider failed badly second line third",
		},
		{
			name: "sdk request error",
			err:  acpsdk.NewInvalidParams(map[string]string{"field": "prompt"}),
			want: "Invalid params",
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := sanitizeTurnError(tt.err)
			require.Equal(t, tt.want, got)
			require.NotContains(t, got, "\n")
			require.NotContains(t, got, "{")
		})
	}
	require.Equal(t, "", sanitizeTurnError(nil))
	long := sanitizeTurnError(errors.New(strings.Repeat("x", 400)))
	require.LessOrEqual(t, len([]rune(long)), turnErrorMax+3)
}

type blockingResumeIO struct {
	*fakeSessionIO
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *blockingResumeIO) ResumeSession(context.Context, acpsdk.ResumeSessionRequest) (acpsdk.ResumeSessionResponse, error) {
	select {
	case b.started <- struct{}{}:
	default:
	}
	<-b.release
	return acpsdk.ResumeSessionResponse{}, nil
}

func (b *blockingResumeIO) releaseAll() {
	b.once.Do(func() { close(b.release) })
}

func TestEnsureLoadedFailureSurfaces(t *testing.T) {
	t.Parallel()

	io := &fakeSessionIO{resumeErr: errors.New("agent attach refused")}
	w, _ := newHistoryTestWorkspace(t, Capabilities{ResumeSession: true}, io)
	w.mu.Lock()
	w.sessions["sess"] = session.Session{ID: "sess"}
	w.mu.Unlock()

	msgs, err := w.ListMessages(context.Background(), "sess")
	require.Error(t, err)
	require.Contains(t, err.Error(), "resume session")
	require.Contains(t, err.Error(), "agent attach refused")
	require.Nil(t, msgs)
	w.mu.Lock()
	require.False(t, w.loaded["sess"], "a failed load must stay retryable")
	w.mu.Unlock()

	_, err = w.GetSession(context.Background(), "sess")
	require.Error(t, err)
	require.Contains(t, err.Error(), "agent attach refused")
}

func TestEnsureLoadedTimeoutSurfaces(t *testing.T) {
	t.Setenv("ACP_LOAD_TIMEOUT_SECONDS", "1")

	io := &blockingResumeIO{
		fakeSessionIO: &fakeSessionIO{},
		started:       make(chan struct{}, 1),
		release:       make(chan struct{}),
	}
	t.Cleanup(io.releaseAll)
	w, _ := newHistoryTestWorkspace(t, Capabilities{ResumeSession: true}, io)

	start := time.Now()
	_, err := w.ListMessages(context.Background(), "sess")
	require.Error(t, err)
	require.Contains(t, err.Error(), "timed out")
	require.Less(t, time.Since(start), 3*time.Second)
	w.mu.Lock()
	require.False(t, w.loaded["sess"])
	w.mu.Unlock()
}

func TestRunEnsureLoadedTimeoutDoesNotHoldBusy(t *testing.T) {
	t.Setenv("ACP_LOAD_TIMEOUT_SECONDS", "1")

	io := &blockingResumeIO{
		fakeSessionIO: &fakeSessionIO{},
		started:       make(chan struct{}, 1),
		release:       make(chan struct{}),
	}
	t.Cleanup(io.releaseAll)
	w, _ := newHistoryTestWorkspace(t, Capabilities{ResumeSession: true}, io)
	w.mu.Lock()
	w.sessions["sess"] = session.Session{ID: "sess"}
	w.busy = map[string]bool{"sess": false}
	w.mu.Unlock()
	var promptCalls atomic.Int32
	w.promptCall = func(context.Context, acpsdk.PromptRequest) (acpsdk.PromptResponse, error) {
		promptCalls.Add(1)
		return acpsdk.PromptResponse{StopReason: acpsdk.StopReasonEndTurn}, nil
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- w.run(context.Background(), "sess", "hello", nil)
	}()
	select {
	case <-io.started:
	case <-time.After(2 * time.Second):
		t.Fatal("ResumeSession never started")
	}
	require.False(t, w.AgentIsSessionBusy("sess"),
		"run must not hold busy while ensureLoaded is blocked")

	select {
	case err := <-errCh:
		require.Error(t, err)
		require.Contains(t, err.Error(), "timed out")
	case <-time.After(3 * time.Second):
		t.Fatal("run did not return after the load timeout")
	}
	require.Zero(t, promptCalls.Load(), "the prompt must not be sent when loading failed")
	require.False(t, w.AgentIsSessionBusy("sess"))

	var complete RunComplete
	found := false
	for !found {
		select {
		case raw := <-w.events:
			if ev, ok := raw.(pubsub.Event[RunComplete]); ok {
				complete = ev.Payload
				found = true
			}
		case <-time.After(2 * time.Second):
			t.Fatal("load timeout did not emit RunComplete")
		}
	}
	require.Equal(t, "sess", complete.SessionID)
	require.NotEmpty(t, complete.Error)
	require.Contains(t, complete.Error, "timed out")
	require.NotContains(t, complete.Error, "{")
}
