package workspace

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/agents"
	"github.com/charmbracelet/crush/internal/capability"
)

func newContextFilesWarningWorkspace(t *testing.T, name string) *ACPWorkspace {
	t.Helper()
	w := newSidebandStreamWorkspace(t)
	w.cwd = t.TempDir()
	require.NoError(t, os.WriteFile(
		filepath.Join(w.cwd, "AGENTS.md"),
		[]byte("Project rule: be concise.\n"),
		0o644,
	))
	w.agentName = name
	w.agentInfo = AgentInfo{Name: name, Version: "0.1.0"}
	w.agentFlavor = agents.Detect(&acpsdk.Implementation{Name: name}, nil)
	// The agent does not advertise sessionCapabilities.systemPrompt. Every
	// context-files warning test uses this same initialize observation.
	w.capSet = capabilitySetFromInitialize(w.agentInfo, acpsdk.AgentCapabilities{}, nil)
	w.caps = capabilitiesFromSet(w.capSet)
	return w
}

func captureContextWarningLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &logs
}

func drainContextFileWarnings(w *ACPWorkspace) []SessionWarning {
	var warnings []SessionWarning
	for {
		select {
		case raw := <-w.events:
			if warning, ok := raw.(SessionWarning); ok {
				warnings = append(warnings, warning)
			}
		default:
			return warnings
		}
	}
}

// TestContextFilesWarningGenericACPOnce proves a generic ACP agent that does
// not advertise systemPrompt still gets the dropped-context warning, and only
// once across sessions.
func TestContextFilesWarningGenericACPOnce(t *testing.T) {
	logs := captureContextWarningLog(t)
	w := newContextFilesWarningWorkspace(t, "mockagent")

	prompt, sent := w.buildSystemPrompt("sess-1")
	require.Nil(t, prompt)
	require.False(t, sent)

	warnings := drainContextFileWarnings(w)
	require.Len(t, warnings, 1)
	require.Equal(t, "sess-1", warnings[0].SessionID)
	require.True(t, warnings[0].Notice)
	require.Equal(
		t,
		"Context files were not sent because the agent does not support systemPrompt.",
		warnings[0].Message,
	)
	require.Contains(t, logs.String(), "ACP agent does not accept systemPrompt; context files are not sent")

	// A second session must not repeat the warning or the log line.
	prompt, sent = w.buildSystemPrompt("sess-2")
	require.Nil(t, prompt)
	require.False(t, sent)
	require.Empty(t, drainContextFileWarnings(w))
	require.Equal(t, 1, strings.Count(logs.String(), "ACP agent does not accept systemPrompt"))
}

// TestContextFilesWarningSuppressedForDSHFlavor proves DSH's initialize flavor
// suppresses the dropped-context warning and log while leaving the capability
// observation honest: systemPrompt is still recorded as denied.
func TestContextFilesWarningSuppressedForDSHFlavor(t *testing.T) {
	logs := captureContextWarningLog(t)
	w := newContextFilesWarningWorkspace(t, "deepseek-harness-acp")
	require.Equal(t, agents.DSHID, w.agentFlavor.ID)

	prompt, sent := w.buildSystemPrompt("sess-1")
	require.Nil(t, prompt, "DSH owns context assembly; Crush must not send a duplicate prompt")
	require.False(t, sent)
	require.Empty(t, drainContextFileWarnings(w), "DSH self-manages context files and must not warn")
	require.Empty(t, logs.String(), "DSH must not log a dropped-context warning")

	// The capability observation stays accurate rather than being faked open.
	obs := w.CapabilitySet().Get(capability.SystemPrompt)
	require.Equal(t, capability.Denied, obs.State)
	require.Equal(t, capability.SourceInitialize, obs.Source)
	require.Equal(
		t,
		"initialize did not advertise sessionCapabilities.systemPrompt",
		obs.Reason,
	)

	// Repeated sessions remain silent for the same self-managing agent.
	prompt, sent = w.buildSystemPrompt("sess-2")
	require.Nil(t, prompt)
	require.False(t, sent)
	require.Empty(t, drainContextFileWarnings(w))
	require.Empty(t, logs.String())
}

// TestContextFilesWarningSuppressedBySideband proves a live DSH sideband is an
// independent self-managing signal for an agent whose identity does not match
// a DSH flavor, and that suppressing the warning does not consume
// promptWarnOnce: if the sideband goes away and the agent turns out not to
// self-manage, a later session still warns once.
func TestContextFilesWarningSuppressedBySideband(t *testing.T) {
	srv := startWSFakeSideband(t)
	logs := captureContextWarningLog(t)
	w := newContextFilesWarningWorkspace(t, "mockagent")
	require.Equal(t, agents.GenericID, w.agentFlavor.ID)

	connectWorkspaceSideband(t, w, srv)
	require.True(t, w.SidebandActive())
	drainContextFileWarnings(w)

	prompt, sent := w.buildSystemPrompt("sess-1")
	require.Nil(t, prompt)
	require.False(t, sent)
	require.Empty(t, drainContextFileWarnings(w), "active sideband means DSH owns context files")
	require.Empty(t, logs.String())

	// Stop the sideband so the generic identity no longer self-manages.
	w.cancel()
	w.shutdownSideband()
	require.False(t, w.SidebandActive())

	prompt, sent = w.buildSystemPrompt("sess-2")
	require.Nil(t, prompt)
	require.False(t, sent)
	warnings := drainContextFileWarnings(w)
	require.Len(t, warnings, 1, "the suppressed call must not have consumed promptWarnOnce")
	require.Equal(t, "sess-2", warnings[0].SessionID)
	require.Contains(t, logs.String(), "ACP agent does not accept systemPrompt")

	prompt, sent = w.buildSystemPrompt("sess-3")
	require.Nil(t, prompt)
	require.False(t, sent)
	require.Empty(t, drainContextFileWarnings(w), "later warning still fires only once")
}

// TestContextFilesWarningLateSidebandDoesNotRepeat proves the once guard keeps
// a warning emitted before sideband discovery from repeating after a sideband
// attaches later; unknown agents warn only while self-management is unknown.
func TestContextFilesWarningLateSidebandDoesNotRepeat(t *testing.T) {
	srv := startWSFakeSideband(t)
	logs := captureContextWarningLog(t)
	w := newContextFilesWarningWorkspace(t, "mockagent")

	prompt, sent := w.buildSystemPrompt("sess-1")
	require.Nil(t, prompt)
	require.False(t, sent)
	require.Len(t, drainContextFileWarnings(w), 1)
	require.Equal(t, 1, strings.Count(logs.String(), "ACP agent does not accept systemPrompt"))

	connectWorkspaceSideband(t, w, srv)
	require.True(t, w.SidebandActive())

	prompt, sent = w.buildSystemPrompt("sess-2")
	require.Nil(t, prompt)
	require.False(t, sent)
	require.Empty(t, drainContextFileWarnings(w), "sideband discovery must not re-warn")
	require.Equal(t, 1, strings.Count(logs.String(), "ACP agent does not accept systemPrompt"))
}
