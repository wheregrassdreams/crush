package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/session"
)

// fakeConfigIO serves session/new and session/set_config_option without
// spawning an agent. Every new session starts from base, the way a real agent
// advertises its defaults, while set_config_option only moves the current
// value of the session it was asked about.
type fakeConfigIO struct {
	mu       sync.Mutex
	base     []acpsdk.SessionConfigOption
	session  map[acpsdk.SessionId][]acpsdk.SessionConfigOption
	newCalls int
	newReqs  []acpsdk.NewSessionRequest
	sets     []acpsdk.SetSessionConfigOptionRequest
	setErr   error
}

func (f *fakeConfigIO) NewSession(_ context.Context, req acpsdk.NewSessionRequest) (acpsdk.NewSessionResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.newCalls++
	f.newReqs = append(f.newReqs, req)
	id := acpsdk.SessionId(fmt.Sprintf("session-%d", f.newCalls))
	options := cloneSessionConfigOptions(f.base)
	f.session[id] = options
	return acpsdk.NewSessionResponse{
		SessionId:     id,
		ConfigOptions: cloneSessionConfigOptions(options),
	}, nil
}

func (f *fakeConfigIO) SetConfigOption(_ context.Context, req acpsdk.SetSessionConfigOptionRequest) (acpsdk.SetSessionConfigOptionResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sets = append(f.sets, req)
	if f.setErr != nil {
		return acpsdk.SetSessionConfigOptionResponse{}, f.setErr
	}
	var (
		sessionID acpsdk.SessionId
		optionID  acpsdk.SessionConfigId
		value     acpsdk.SessionConfigValueId
	)
	switch {
	case req.ValueId != nil:
		sessionID, optionID, value = req.ValueId.SessionId, req.ValueId.ConfigId, req.ValueId.Value
	case req.Boolean != nil:
		return acpsdk.SetSessionConfigOptionResponse{}, errors.New("fake does not support boolean options")
	default:
		return acpsdk.SetSessionConfigOptionResponse{}, errors.New("fake got an empty set request")
	}
	options := f.session[sessionID]
	for i := range options {
		if options[i].Select != nil && options[i].Select.Id == optionID {
			options[i].Select.CurrentValue = value
		}
	}
	f.session[sessionID] = options
	return acpsdk.SetSessionConfigOptionResponse{
		ConfigOptions: cloneSessionConfigOptions(options),
	}, nil
}

func (f *fakeConfigIO) newRequests() []acpsdk.NewSessionRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]acpsdk.NewSessionRequest(nil), f.newReqs...)
}

func (f *fakeConfigIO) setCalls() []acpsdk.SetSessionConfigOptionRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]acpsdk.SetSessionConfigOptionRequest(nil), f.sets...)
}

// mockAgentInfo is the negotiated identity used by selection memory tests.
var mockAgentInfo = AgentInfo{Name: "mockagent", Version: "0.1.0"}

// mockAgentKey is the capability.Scope rendering of mockAgentInfo.
const mockAgentKey = "mockagent@0.1.0"

// modelConfigOptions builds a "model" select option with the given current
// value and choices, the shape DSH advertises for the default route.
func modelConfigOptions(current string, values ...string) []acpsdk.SessionConfigOption {
	ungrouped := acpsdk.SessionConfigSelectOptionsUngrouped{}
	for _, value := range values {
		ungrouped = append(ungrouped, acpsdk.SessionConfigSelectOption{
			Value: acpsdk.SessionConfigValueId(value),
			Name:  value,
		})
	}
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

// effortConfigOptions builds a "reasoning_effort" thought-level select option.
func effortConfigOptions(current string, values ...string) []acpsdk.SessionConfigOption {
	category := acpsdk.SessionConfigOptionCategoryThoughtLevel
	ungrouped := acpsdk.SessionConfigSelectOptionsUngrouped{}
	for _, value := range values {
		ungrouped = append(ungrouped, acpsdk.SessionConfigSelectOption{
			Value: acpsdk.SessionConfigValueId(value),
			Name:  value,
		})
	}
	return []acpsdk.SessionConfigOption{{
		Select: &acpsdk.SessionConfigOptionSelect{
			Id:           "reasoning_effort",
			Name:         "Reasoning effort",
			Category:     &category,
			Type:         "select",
			CurrentValue: acpsdk.SessionConfigValueId(current),
			Options:      acpsdk.SessionConfigSelectOptions{Ungrouped: &ungrouped},
		},
	}}
}

// modelAndEffortOptions builds the two options a typical agent advertises,
// with model current/default and effort current/default and both choice sets.
func modelAndEffortOptions(modelCurrent, effortCurrent string) []acpsdk.SessionConfigOption {
	return append(
		modelConfigOptions(modelCurrent, "model-a", "model-b"),
		effortConfigOptions(effortCurrent, "low", "high")...,
	)
}

// cloneSessionConfigOptions copies the parts of the option set the tests
// mutate so the fake never aliases what it handed out.
func cloneSessionConfigOptions(in []acpsdk.SessionConfigOption) []acpsdk.SessionConfigOption {
	out := make([]acpsdk.SessionConfigOption, len(in))
	for i, raw := range in {
		switch {
		case raw.Select != nil:
			sel := *raw.Select
			if sel.Options.Ungrouped != nil {
				values := append(acpsdk.SessionConfigSelectOptionsUngrouped(nil), (*sel.Options.Ungrouped)...)
				sel.Options.Ungrouped = &values
			}
			out[i].Select = &sel
		case raw.Boolean != nil:
			boolean := *raw.Boolean
			out[i].Boolean = &boolean
		}
	}
	return out
}

// newSelectionMemoryWorkspace builds a workspace backed by a real config
// store under t.TempDir and a fake ACP transport, so selection memory is
// exercised end to end without spawning an agent. It returns the global
// config path too: a restore must not rewrite that file.
func newSelectionMemoryWorkspace(t *testing.T) (*ACPWorkspace, *config.ConfigStore, *fakeConfigIO, string) {
	t.Helper()
	return newSelectionMemoryWorkspaceWith(t, mockAgentInfo,
		modelConfigOptions("model-a", "model-a", "model-b"))
}

// newSelectionMemoryWorkspaceWith is newSelectionMemoryWorkspace with a
// caller-chosen agent identity and advertised option set.
func newSelectionMemoryWorkspaceWith(t *testing.T, info AgentInfo, base []acpsdk.SessionConfigOption) (*ACPWorkspace, *config.ConfigStore, *fakeConfigIO, string) {
	t.Helper()
	globalDir := t.TempDir()
	t.Setenv("CRUSH_GLOBAL_CONFIG", globalDir)
	t.Setenv("CRUSH_GLOBAL_DATA", globalDir)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	store, err := config.Init(ctx, t.TempDir(), "", false)
	require.NoError(t, err)

	w, io := attachSelectionMemory(t, store, info, base)
	return w, store, io, filepath.Join(globalDir, "crush.json")
}

// attachSelectionMemory wires a fake config transport and agent identity onto
// a workspace for an existing store. A second call simulates a restart that
// reloads the same global config from disk.
func attachSelectionMemory(t *testing.T, store *config.ConfigStore, info AgentInfo, base []acpsdk.SessionConfigOption) (*ACPWorkspace, *fakeConfigIO) {
	t.Helper()
	io := &fakeConfigIO{
		base:    base,
		session: make(map[acpsdk.SessionId][]acpsdk.SessionConfigOption),
	}
	w, _ := newHistoryTestWorkspace(t, Capabilities{}, &fakeSessionIO{})
	w.store = store
	w.cfg = store.Config()
	w.cwd = store.WorkingDir()
	w.agentInfo = info
	w.configIO = io
	return w, io
}

// currentOption returns the value the workspace has cached for one option of
// one session.
func currentOption(t *testing.T, w *ACPWorkspace, sessionID, optionID string) string {
	t.Helper()
	w.mu.Lock()
	raw := w.options[sessionID]
	w.mu.Unlock()
	option, ok := rawConfigOption(raw, optionID)
	require.True(t, ok, "option %q must be advertised", optionID)
	converted, ok := configOptionFromACP(option)
	require.True(t, ok)
	return converted.Current
}

func requireConfigFileStamp(t *testing.T, path string, stamp time.Time) {
	t.Helper()
	info, err := os.Stat(path)
	require.NoError(t, err)
	require.True(t, info.ModTime().Equal(stamp),
		"the automatic restore must not rewrite the config (mtime moved)")
}

// drainConfigNotices consumes queued workspace events and returns the
// ConfigOptionNotice values in them.
func drainConfigNotices(w *ACPWorkspace) []ConfigOptionNotice {
	var out []ConfigOptionNotice
	for {
		select {
		case raw := <-w.events:
			if notice, ok := raw.(ConfigOptionNotice); ok {
				out = append(out, notice)
			}
		default:
			return out
		}
	}
}

func TestSelectionMemoryReappliesOnNewSession(t *testing.T) {
	w, store, io, _ := newSelectionMemoryWorkspace(t)
	ctx := context.Background()

	require.NoError(t, store.SetConfigField(config.ScopeGlobal, "options.acp_selections",
		map[string]map[string]string{mockAgentKey: {"model": "model-b"}}))

	sess, err := w.CreateSession(ctx, "remembered")
	require.NoError(t, err)

	require.Equal(t, "model-b", currentOption(t, w, sess.ID, "model"),
		"a new session must start on the remembered model")
	calls := io.setCalls()
	require.Len(t, calls, 1)
	require.Equal(t, acpsdk.SessionId(sess.ID), calls[0].ValueId.SessionId,
		"the restore must target the session being created")
	require.Equal(t, acpsdk.SessionConfigId("model"), calls[0].ValueId.ConfigId)
	require.Equal(t, acpsdk.SessionConfigValueId("model-b"), calls[0].ValueId.Value)

	// The stored value is unchanged and still readable after the restore.
	require.Equal(t, "model-b", store.Config().Options.ACPSelections[mockAgentKey]["model"])
}

func TestSelectionMemorySkipsValueAlreadyCurrent(t *testing.T) {
	w, store, io, _ := newSelectionMemoryWorkspace(t)
	ctx := context.Background()

	require.NoError(t, store.SetConfigField(config.ScopeGlobal, "options.acp_selections",
		map[string]map[string]string{mockAgentKey: {"model": "model-a"}}))

	_, err := w.CreateSession(ctx, "")
	require.NoError(t, err)
	require.Empty(t, io.setCalls(),
		"a remembered value equal to the advertised current value needs no round trip")
}

func TestSelectionMemoryIgnoresStaleValue(t *testing.T) {
	w, store, io, _ := newSelectionMemoryWorkspace(t)
	ctx := context.Background()

	require.NoError(t, store.SetConfigField(config.ScopeGlobal, "options.acp_selections",
		map[string]map[string]string{mockAgentKey: {
			"model":          "retired-model", // no longer advertised
			"unknown_option": "whatever",      // never advertised
		}}))

	sess, err := w.CreateSession(ctx, "stale")
	require.NoError(t, err)
	require.Empty(t, io.setCalls(), "a value the agent no longer offers must not be sent")
	require.Equal(t, "model-a", currentOption(t, w, sess.ID, "model"),
		"the session keeps the agent's default when the memory is stale")

	notices := drainConfigNotices(w)
	require.Len(t, notices, 1, "a stale remembered value surfaces one non-blocking notice")
	require.Equal(t, mockAgentKey, notices[0].Agent)
	require.Equal(t, "model", notices[0].OptionID)
	require.Equal(t, "retired-model", notices[0].Remembered)
	require.Equal(t, "model-a", notices[0].Current)
	require.Contains(t, notices[0].Message, "retired-model")
	require.Contains(t, notices[0].Message, "model-a")

	// The stale value is kept: the agent may offer it again later.
	require.Equal(t, "retired-model", store.Config().Options.ACPSelections[mockAgentKey]["model"])

	// A second new session does not repeat the notice.
	second, err := w.CreateSession(ctx, "stale again")
	require.NoError(t, err)
	require.Equal(t, "model-a", currentOption(t, w, second.ID, "model"))
	require.Empty(t, drainConfigNotices(w), "the stale notice is one-time per value")
}

func TestSelectionMemoryPersistsUserSelection(t *testing.T) {
	w, store, io, globalPath := newSelectionMemoryWorkspace(t)
	ctx := context.Background()

	first, err := w.CreateSession(ctx, "first")
	require.NoError(t, err)
	require.NoError(t, w.SetCurrentSession(ctx, first.ID))
	require.Empty(t, io.setCalls(), "the agent default must not be persisted")

	// A user pick is persisted for this agent and option.
	require.NoError(t, w.SetConfigOption(ctx, "model", "model-b"))
	require.Equal(t, "model-b", store.Config().Options.ACPSelections[mockAgentKey]["model"])

	// A new session restores it, and the restore itself does not write the
	// config: pin the file's mtime and require it to stay put.
	stamp := time.Unix(1234, 0)
	require.NoError(t, os.Chtimes(globalPath, stamp, stamp))
	second, err := w.CreateSession(ctx, "second")
	require.NoError(t, err)
	require.Equal(t, "model-b", currentOption(t, w, second.ID, "model"))
	requireConfigFileStamp(t, globalPath, stamp)

	// Exactly two round trips: one for the user pick, one for the restore of
	// the second session. A re-apply loop would show up here.
	require.Len(t, io.setCalls(), 2)

	// Another new session restores once more, still without rewriting.
	third, err := w.CreateSession(ctx, "third")
	require.NoError(t, err)
	require.Equal(t, "model-b", currentOption(t, w, third.ID, "model"))
	require.Len(t, io.setCalls(), 3)
	requireConfigFileStamp(t, globalPath, stamp)
}

func TestSelectionMemoryResumeKeepsAgentSelection(t *testing.T) {
	w, store, io, _ := newSelectionMemoryWorkspace(t)
	ctx := context.Background()

	require.NoError(t, store.SetConfigField(config.ScopeGlobal, "options.acp_selections",
		map[string]map[string]string{mockAgentKey: {"model": "model-b"}}))

	// The agent restores an existing session on model-a; local memory says
	// model-b. Resume is agent-owned, so the agent wins and no set is sent.
	resume := &fakeSessionIO{
		resumeResp: acpsdk.ResumeSessionResponse{
			ConfigOptions: modelConfigOptions("model-a", "model-a", "model-b"),
		},
	}
	w.sessionIO = resume
	w.caps = Capabilities{ResumeSession: true}
	w.mu.Lock()
	w.sessions["existing"] = session.Session{ID: "existing", Title: "existing"}
	w.mu.Unlock()

	_, err := w.GetSession(ctx, "existing")
	require.NoError(t, err)
	require.Equal(t, 1, resume.resumeCalls)
	require.Empty(t, io.setCalls(), "resume must not override the agent-restored selection")
	require.Equal(t, "model-a", currentOption(t, w, "existing", "model"))
}

func TestSelectionMemoryRestoreFailureIsNonFatal(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	w, store, io, _ := newSelectionMemoryWorkspace(t)
	ctx := context.Background()

	require.NoError(t, store.SetConfigField(config.ScopeGlobal, "options.acp_selections",
		map[string]map[string]string{mockAgentKey: {"model": "model-b"}}))
	io.setErr = errors.New("agent refused the model")

	first, err := w.CreateSession(ctx, "first")
	require.NoError(t, err, "a failed set_config_option must not fail session/new")
	require.Equal(t, "model-a", currentOption(t, w, first.ID, "model"))
	require.Len(t, io.setCalls(), 1)

	// A second session tries again but does not add a second warning line.
	_, err = w.CreateSession(ctx, "second")
	require.NoError(t, err)
	require.Len(t, io.setCalls(), 2)
	require.Equal(t, 1, strings.Count(logs.String(), "could not restore a remembered config option"),
		"a broken agent must be logged once, not once per session")
}

func TestSelectionMemorySwitchesModelAndEffortAndPersists(t *testing.T) {
	w, store, io, globalPath := newSelectionMemoryWorkspaceWith(t, mockAgentInfo,
		modelAndEffortOptions("model-a", "low"))
	ctx := context.Background()

	first, err := w.CreateSession(ctx, "first")
	require.NoError(t, err)
	require.NoError(t, w.SetCurrentSession(ctx, first.ID))
	require.Nil(t, store.Config().Options.ACPSelections[mockAgentKey],
		"the agent's initial model/effort defaults must not be remembered")

	// Every user switch updates memory; the latest choice wins.
	require.NoError(t, w.SetConfigOption(ctx, "model", "model-b"))
	require.Equal(t, "model-b", store.Config().Options.ACPSelections[mockAgentKey]["model"])
	require.NoError(t, w.SetConfigOption(ctx, "reasoning_effort", "high"))
	require.Equal(t, "high", store.Config().Options.ACPSelections[mockAgentKey]["reasoning_effort"])
	require.NoError(t, w.SetConfigOption(ctx, "model", "model-a"))
	require.Equal(t, "model-a", store.Config().Options.ACPSelections[mockAgentKey]["model"])
	require.NoError(t, w.SetConfigOption(ctx, "model", "model-b"))
	require.NoError(t, w.SetConfigOption(ctx, "reasoning_effort", "low"))
	require.NoError(t, w.SetConfigOption(ctx, "reasoning_effort", "high"))

	// The global config file carries the identity-keyed map, non-secret and
	// small. A fresh store loaded from disk sees the same values.
	raw, err := os.ReadFile(globalPath)
	require.NoError(t, err)
	require.Contains(t, string(raw), `"acp_selections"`)
	require.Contains(t, string(raw), `"`+mockAgentKey+`"`)

	reloaded, err := config.Init(ctx, store.WorkingDir(), "", false)
	require.NoError(t, err)
	require.Equal(t, map[string]string{
		"model":            "model-b",
		"reasoning_effort": "high",
	}, reloaded.Config().Options.ACPSelections[mockAgentKey],
		"the remembered values survive a restart")

	// A new session after the restart applies both remembered values.
	w2, io2 := attachSelectionMemory(t, reloaded, mockAgentInfo,
		modelAndEffortOptions("model-a", "low"))
	stamp := time.Unix(1234, 0)
	require.NoError(t, os.Chtimes(globalPath, stamp, stamp))
	second, err := w2.CreateSession(ctx, "second")
	require.NoError(t, err)
	require.Equal(t, "model-b", currentOption(t, w2, second.ID, "model"))
	require.Equal(t, "high", currentOption(t, w2, second.ID, "reasoning_effort"))
	require.Len(t, io2.setCalls(), 2)
	require.Empty(t, drainConfigNotices(w2))
	requireConfigFileStamp(t, globalPath, stamp)

	// io remains the first fake; it only saw the user's switches.
	require.Len(t, io.setCalls(), 6)
}

func TestSelectionMemorySeparatesAgentIdentities(t *testing.T) {
	w, store, io, _ := newSelectionMemoryWorkspaceWith(t, mockAgentInfo,
		modelAndEffortOptions("model-a", "low"))
	ctx := context.Background()

	first, err := w.CreateSession(ctx, "first")
	require.NoError(t, err)
	require.NoError(t, w.SetCurrentSession(ctx, first.ID))
	require.NoError(t, w.SetConfigOption(ctx, "model", "model-b"))
	require.NoError(t, w.SetConfigOption(ctx, "reasoning_effort", "high"))
	require.Len(t, io.setCalls(), 2)

	// Same name, different version: the capability scope differs, so the old
	// memory must not leak into the new agent.
	otherVersion, otherIO := attachSelectionMemory(t, store,
		AgentInfo{Name: "mockagent", Version: "0.2.0"},
		modelAndEffortOptions("model-a", "low"))
	sess, err := otherVersion.CreateSession(ctx, "other version")
	require.NoError(t, err)
	require.Empty(t, otherIO.setCalls(), "a different agent version has its own memory")
	require.Equal(t, "model-a", currentOption(t, otherVersion, sess.ID, "model"))
	require.Equal(t, "low", currentOption(t, otherVersion, sess.ID, "reasoning_effort"))

	// Different name, same version: also separate.
	otherName, otherNameIO := attachSelectionMemory(t, store,
		AgentInfo{Name: "otheragent", Version: "0.1.0"},
		modelAndEffortOptions("model-a", "low"))
	sess, err = otherName.CreateSession(ctx, "other name")
	require.NoError(t, err)
	require.Empty(t, otherNameIO.setCalls(), "a different agent name has its own memory")
	require.Equal(t, "model-a", currentOption(t, otherName, sess.ID, "model"))
	require.Equal(t, "low", currentOption(t, otherName, sess.ID, "reasoning_effort"))

	// The original identity still restores its own selections.
	same, sameIO := attachSelectionMemory(t, store, mockAgentInfo,
		modelAndEffortOptions("model-a", "low"))
	sess, err = same.CreateSession(ctx, "same agent")
	require.NoError(t, err)
	require.Len(t, sameIO.setCalls(), 2)
	require.Equal(t, "model-b", currentOption(t, same, sess.ID, "model"))
	require.Equal(t, "high", currentOption(t, same, sess.ID, "reasoning_effort"))
}

func TestSelectionMemoryHandlesMissingAndSingleValueOptions(t *testing.T) {
	ctx := context.Background()

	t.Run("agent without a model option", func(t *testing.T) {
		w, store, io, _ := newSelectionMemoryWorkspaceWith(t, mockAgentInfo,
			effortConfigOptions("low", "low", "high"))
		require.NoError(t, store.SetConfigField(config.ScopeGlobal, "options.acp_selections",
			map[string]map[string]string{mockAgentKey: {"reasoning_effort": "high"}}))

		sess, err := w.CreateSession(ctx, "no model")
		require.NoError(t, err)
		require.Len(t, io.setCalls(), 1, "the effort option still restores")
		require.Equal(t, "high", currentOption(t, w, sess.ID, "reasoning_effort"))
		w.mu.Lock()
		_, hasModel := rawConfigOption(w.options[sess.ID], "model")
		w.mu.Unlock()
		require.False(t, hasModel)
		require.Empty(t, drainConfigNotices(w))
	})

	t.Run("model with one value", func(t *testing.T) {
		w, store, io, _ := newSelectionMemoryWorkspaceWith(t, mockAgentInfo,
			modelConfigOptions("only", "only"))
		require.NoError(t, store.SetConfigField(config.ScopeGlobal, "options.acp_selections",
			map[string]map[string]string{mockAgentKey: {"model": "retired"}}))

		sess, err := w.CreateSession(ctx, "single value")
		require.NoError(t, err)
		require.Empty(t, io.setCalls(), "a single-value option never gets a stale set")
		require.Equal(t, "only", currentOption(t, w, sess.ID, "model"))
		notices := drainConfigNotices(w)
		require.Len(t, notices, 1)
		require.Contains(t, notices[0].Message, "retired")
		require.Contains(t, notices[0].Message, "only")
	})
}

func TestAgentSelectionKey(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		info AgentInfo
		want string
	}{
		{name: "name and version", info: AgentInfo{Name: " dsh ", Title: "DeepSeek", Version: "1"}, want: "dsh@1"},
		{name: "name without version", info: AgentInfo{Name: "dsh", Version: " "}, want: "dsh"},
		{name: "version only", info: AgentInfo{Version: "1.2.3"}, want: "@1.2.3"},
		{name: "title is display-only", info: AgentInfo{Title: "DeepSeek"}, want: ""},
		{name: "no identity disables memory", info: AgentInfo{}, want: ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			w := &ACPWorkspace{agentInfo: test.info}
			require.Equal(t, test.want, w.agentSelectionKey())
		})
	}
}

func TestConfigOptionOffers(t *testing.T) {
	t.Parallel()

	option := ConfigOption{
		ID:     "model",
		Values: []ConfigOptionValue{{Value: "model-a"}},
		Groups: []ConfigOptionGroup{{Values: []ConfigOptionValue{{Value: "model-b"}}}},
	}
	require.True(t, configOptionOffers(option, "model-a"))
	require.True(t, configOptionOffers(option, "model-b"))
	require.False(t, configOptionOffers(option, "model-c"))

	boolean := ConfigOption{ID: "fast", Boolean: true}
	require.True(t, configOptionOffers(boolean, "true"))
	require.True(t, configOptionOffers(boolean, "false"))
	require.False(t, configOptionOffers(boolean, "maybe"))
}
