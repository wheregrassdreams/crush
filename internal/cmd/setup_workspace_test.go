package cmd

import (
	"context"
	"os"
	"testing"

	"github.com/charmbracelet/crush/internal/ui/common"
	ui "github.com/charmbracelet/crush/internal/ui/model"
	"github.com/charmbracelet/crush/internal/workspace"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
)

// mockACPAgent is the mock agent the workspace and boot tests run against. It
// only needs to answer initialize; no model call is made.
const mockACPAgent = "/tmp/acp-mockagent-v4"

// testWorkspaceCommand builds the flags setupWorkspace reads. Paths are
// redirected into temporary directories so a test never touches the user's
// configuration or project data directory.
func testWorkspaceCommand(t *testing.T) *cobra.Command {
	t.Helper()
	// setupWorkspace honors --cwd by changing the process directory. Restore
	// it before t.TempDir removes the directory at cleanup time.
	start, err := os.Getwd()
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.Chdir(start) })
	cmd := &cobra.Command{Use: "crush"}
	cmd.SetContext(context.Background())
	cmd.Flags().StringP("cwd", "c", "", "")
	cmd.Flags().StringP("data-dir", "D", "", "")
	cmd.Flags().BoolP("debug", "d", false, "")
	cmd.Flags().String("acp-agent", "", "")
	cmd.Flags().StringSlice("acp-agent-arg", nil, "")
	cmd.Flags().CountP("yolo", "y", "")
	cmd.Flags().StringSlice("channels", nil, "")
	require.NoError(t, cmd.Flags().Set("cwd", t.TempDir()))
	require.NoError(t, cmd.Flags().Set("data-dir", t.TempDir()))
	return cmd
}

func requireMockAgent(t *testing.T) string {
	t.Helper()
	if _, err := os.Stat(mockACPAgent); err != nil {
		t.Skipf("mock ACP agent not found at %s", mockACPAgent)
	}
	return mockACPAgent
}

func resetActiveACPAgent(t *testing.T) {
	t.Helper()
	t.Cleanup(func() {
		activeACPAgent.path = ""
		activeACPAgent.args = nil
	})
}

func TestSetupWorkspaceRequiresAnACPAgent(t *testing.T) {
	resetActiveACPAgent(t)
	t.Setenv(envACPAgent, "")
	t.Setenv(envACPAgentArgs, "")

	_, cleanup, err := setupWorkspace(testWorkspaceCommand(t))
	require.Error(t, err)
	require.ErrorContains(t, err, "no ACP agent configured")
	require.Nil(t, cleanup)
}

func TestSetupWorkspaceUsesEnvACPAgent(t *testing.T) {
	resetActiveACPAgent(t)
	agent := requireMockAgent(t)
	t.Setenv(envACPAgent, agent)
	t.Setenv(envACPAgentArgs, "")

	ws, cleanup, err := setupWorkspace(testWorkspaceCommand(t))
	require.NoError(t, err)
	require.NotNil(t, ws)
	require.NotNil(t, cleanup)
	t.Cleanup(cleanup)
	_, ok := ws.(*workspace.ACPWorkspace)
	require.True(t, ok, "the TUI must boot an ACP workspace, got %T", ws)
}

func TestBootWithEnvACPAgentReachesTheTUI(t *testing.T) {
	resetActiveACPAgent(t)
	agent := requireMockAgent(t)
	t.Setenv(envACPAgent, agent)
	t.Setenv(envACPAgentArgs, "")

	// No --acp-agent flag: the environment alone has to select the agent.
	cmd := testWorkspaceCommand(t)
	ws, cleanup, err := setupWorkspace(cmd)
	require.NoError(t, err)
	t.Cleanup(cleanup)

	com := common.DefaultCommon(ws)
	model := ui.New(com, "", false)
	require.NotNil(t, model)

	// The same resolution must reach the resume command, otherwise a terminal
	// restart would fall back to an agent-less boot.
	require.Contains(t, resumeCommand(cmd), "--acp-agent")
}
