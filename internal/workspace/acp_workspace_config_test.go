package workspace

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/crush/internal/config"
	"github.com/stretchr/testify/require"
)

// newConfigTestWorkspace boots the mock agent from ACP_ECHO_AGENT, skipping
// the test when it is unset. Its sessions advertise two models and honour
// session/set_config_option.
func newConfigTestWorkspace(t *testing.T) *ACPWorkspace {
	t.Helper()
	agent := os.Getenv("ACP_ECHO_AGENT")
	if agent == "" {
		t.Skip("set ACP_ECHO_AGENT to an ACP agent binary to run this test")
	}
	var args []string
	if raw := os.Getenv("ACP_AGENT_ARGS"); raw != "" {
		args = strings.Fields(raw)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)

	w, err := NewACPWorkspace(ctx, agent, args, nil)
	if err != nil {
		t.Fatalf("NewACPWorkspace: %v", err)
	}
	t.Cleanup(w.Shutdown)
	return w
}

func TestACPWorkspaceConfigOptions(t *testing.T) {
	w := newConfigTestWorkspace(t)
	ctx := context.Background()

	_, configHost := any(w).(ConfigHost)
	require.True(t, configHost, "ACPWorkspace must advertise the config host capability")
	authHost, authHostOK := any(w).(AuthHost)
	require.True(t, authHostOK, "ACPWorkspace must advertise the auth host capability")
	require.Empty(t, authHost.AuthMethods(), "mockagent advertises no auth methods")

	// Before any session exists there is nothing to list: a model is a
	// session property, and configOptions arrive in session/new.
	require.Empty(t, w.ConfigOptions())
	require.Empty(t, w.AgentModel().CatwalkCfg.Name,
		"AgentModel must not invent a model before a session exists")

	sess, err := w.CreateSession(ctx, "config test")
	require.NoError(t, err)
	require.NoError(t, w.SetCurrentSession(ctx, sess.ID))

	options := w.ConfigOptions()
	require.Len(t, options, 1)
	option := options[0]
	require.Equal(t, "model", option.ID)
	require.Equal(t, "Model", option.Name)
	require.False(t, option.Boolean)
	require.Equal(t, "zcode/GLM-5.3-Flash", option.Current)
	require.Len(t, option.Values, 2)
	require.Equal(t, ConfigOptionValue{Value: "zcode/GLM-5.3-Flash", Label: "GLM 5.3 Flash"}, option.Values[0])
	require.Equal(t, ConfigOptionValue{Value: "zcode/GLM-5.3", Label: "GLM 5.3"}, option.Values[1])

	before := w.AgentModel()
	require.Equal(t, "zcode/GLM-5.3-Flash", before.ModelCfg.Model)
	require.Equal(t, "GLM 5.3 Flash", before.CatwalkCfg.Name,
		"the sidebar name comes from the advertised value label")

	// The response's option set must be folded back, not discarded.
	require.NoError(t, w.SetConfigOption(ctx, "model", "zcode/GLM-5.3"))
	after := w.ConfigOptions()[0]
	require.Equal(t, "zcode/GLM-5.3", after.Current)
	switched := w.AgentModel()
	require.Equal(t, "zcode/GLM-5.3", switched.ModelCfg.Model)
	require.Equal(t, "GLM 5.3", switched.CatwalkCfg.Name)

	// Unknown option IDs are a client bug surfaced as an error, not a
	// silent no-op.
	require.Error(t, w.SetConfigOption(ctx, "does-not-exist", "x"))

	// The agent is authoritative about values: even an unexpected one is
	// folded back from the response rather than dropped.
	require.NoError(t, w.SetConfigOption(ctx, "model", "does-not-exist"))
	require.Equal(t, "does-not-exist", w.ConfigOptions()[0].Current)
}

func TestACPWorkspaceConfigTracksStoreWrites(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{Options: &config.Options{TUI: &config.TUIOptions{}}}
	store := config.NewTestStore(cfg)
	stale := &config.Config{}
	w := &ACPWorkspace{store: store, cfg: stale}

	require.Same(t, cfg, w.Config(),
		"Config must read through the store rather than the pointer cached at construction")

	// Every config mutator republishes a fresh config pointer; the cached
	// pointer would still show the old value.
	store.OverridePreferredModel(config.SelectedModelTypeLarge, config.SelectedModel{
		Provider: "acp",
		Model:    "agent/model",
	})

	updated := w.Config()
	require.NotSame(t, cfg, updated, "a config write must be visible through Config")
	require.Equal(t, "agent/model", updated.Models[config.SelectedModelTypeLarge].Model)
}
