package workspace

import (
	"context"
	"testing"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/message"
)

// labeledModelOptions builds a model select option whose current value has a
// human-readable label distinct from its protocol identifier, like DSH sends.
func labeledModelOptions(current, label string) []acpsdk.SessionConfigOption {
	ungrouped := acpsdk.SessionConfigSelectOptionsUngrouped{{
		Value: acpsdk.SessionConfigValueId(current),
		Name:  label,
	}}
	return []acpsdk.SessionConfigOption{{
		Select: &acpsdk.SessionConfigOptionSelect{
			Id:           "model",
			Name:         "Model",
			Type:         "select",
			CurrentValue: acpsdk.SessionConfigValueId(current),
			Options:      acpsdk.SessionConfigSelectOptions{Ungrouped: &ungrouped},
		},
	}}
}

// setTestModelOptions configures the session's model option and agent name.
func setTestModelOptions(w *ACPWorkspace) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.agentName = "mockagent"
	w.options = map[string][]acpsdk.SessionConfigOption{
		"sess": labeledModelOptions("zcode/GLM-5.3-Flash", "GLM 5.3 Flash"),
	}
}

func TestBeginTurnSnapshotsAssistantMetadata(t *testing.T) {
	t.Parallel()

	w := newTurnLifecycleWorkspace(t, promptEndTurn)
	setTestModelOptions(w)

	started := w.beginTurn("sess", "hello", nil)
	require.Equal(t, "zcode/GLM-5.3-Flash", started.assistant.Model)
	require.Equal(t, "GLM 5.3 Flash", started.assistant.ModelName)
	require.Equal(t, "mockagent", started.assistant.Provider,
		"the ACP agent name is the honest identity for the via display")

	msgs := snapshotMessages(w, "sess")
	require.Len(t, msgs, 2)
	assistant := msgs[1]
	require.Equal(t, message.Assistant, assistant.Role)
	require.Equal(t, "zcode/GLM-5.3-Flash", assistant.Model)
	require.Equal(t, "GLM 5.3 Flash", assistant.ModelName)
	require.Equal(t, "mockagent", assistant.Provider)
}

func TestPostToolSplitAssistantInheritsMetadata(t *testing.T) {
	t.Parallel()

	w := newTurnLifecycleWorkspace(t, promptEndTurn)
	setTestModelOptions(w)
	w.beginTurn("sess", "hello", nil)

	w.applyUpdate("sess", agentTextUpdate("I'll inspect"), true)
	w.applyUpdate("sess", toolCallStart("call-1"), true)
	w.applyUpdate("sess", toolCallFinish("call-1"), true)
	w.applyUpdate("sess", agentTextUpdate("Conclusion"), true)

	msgs := snapshotMessages(w, "sess")
	require.Len(t, msgs, 3, "user, preamble+tool, conclusion")
	preamble, conclusion := msgs[1], msgs[2]
	require.Equal(t, message.Assistant, conclusion.Role)
	require.Equal(t, "Conclusion", conclusion.Content().Text)
	require.Equal(t, preamble.Model, conclusion.Model)
	require.Equal(t, "zcode/GLM-5.3-Flash", conclusion.Model)
	require.Equal(t, preamble.ModelName, conclusion.ModelName)
	require.Equal(t, "GLM 5.3 Flash", conclusion.ModelName)
	require.Equal(t, preamble.Provider, conclusion.Provider)
	require.Equal(t, "mockagent", conclusion.Provider)
}

func promptEndTurn(context.Context, acpsdk.PromptRequest) (acpsdk.PromptResponse, error) {
	return acpsdk.PromptResponse{StopReason: acpsdk.StopReasonEndTurn}, nil
}

func TestFinishTurnBackfillsEmptyAssistantMetadata(t *testing.T) {
	t.Parallel()

	var w *ACPWorkspace
	w = newTurnLifecycleWorkspace(t, func(context.Context, acpsdk.PromptRequest) (acpsdk.PromptResponse, error) {
		w.mu.Lock()
		for i := range w.messages["sess"] {
			msg := &w.messages["sess"][i]
			if msg.Role == message.Assistant {
				msg.Model = ""
				msg.ModelName = ""
				msg.Provider = ""
			}
		}
		w.mu.Unlock()
		return acpsdk.PromptResponse{StopReason: acpsdk.StopReasonEndTurn}, nil
	})
	setTestModelOptions(w)
	require.NoError(t, w.run(context.Background(), "sess", "hello", nil))

	_, events := collectUntilRunComplete(t, w, 3*time.Second)
	stamped, ok := stampedAssistantEvent(events)
	require.True(t, ok)
	require.Equal(t, "zcode/GLM-5.3-Flash", stamped.Model)
	require.Equal(t, "GLM 5.3 Flash", stamped.ModelName)
	require.Equal(t, "mockagent", stamped.Provider)
}

func TestFinishTurnPreservesExistingAssistantMetadata(t *testing.T) {
	t.Parallel()

	var w *ACPWorkspace
	w = newTurnLifecycleWorkspace(t, func(context.Context, acpsdk.PromptRequest) (acpsdk.PromptResponse, error) {
		w.mu.Lock()
		for i := range w.messages["sess"] {
			msg := &w.messages["sess"][i]
			if msg.Role == message.Assistant {
				msg.Model = "existing-model"
				msg.ModelName = "Existing Name"
				msg.Provider = "existing-provider"
			}
		}
		w.mu.Unlock()
		return acpsdk.PromptResponse{StopReason: acpsdk.StopReasonEndTurn}, nil
	})
	setTestModelOptions(w)
	require.NoError(t, w.run(context.Background(), "sess", "hello", nil))

	_, events := collectUntilRunComplete(t, w, 3*time.Second)
	stamped, ok := stampedAssistantEvent(events)
	require.True(t, ok)
	require.Equal(t, "existing-model", stamped.Model)
	require.Equal(t, "Existing Name", stamped.ModelName)
	require.Equal(t, "existing-provider", stamped.Provider)
}

func TestBeginTurnWithoutModelOptionLeavesMetadataEmpty(t *testing.T) {
	t.Parallel()

	w := newTurnLifecycleWorkspace(t, promptEndTurn)
	w.mu.Lock()
	w.agentName = "mockagent"
	w.options = map[string][]acpsdk.SessionConfigOption{}
	w.mu.Unlock()

	started := w.beginTurn("sess", "hello", nil)
	require.Empty(t, started.assistant.Model)
	require.Empty(t, started.assistant.ModelName)
	require.Empty(t, started.assistant.Provider)

	stamped, ok := w.stampTurnFinish("sess", started.assistant.ID, message.FinishReasonEndTurn, "", "")
	require.True(t, ok)
	require.Empty(t, stamped.Model, "finish must not fabricate a model")
	require.Empty(t, stamped.ModelName)
	require.Empty(t, stamped.Provider)
}
