package cmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
)

func TestSplitAgentCommand(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		command string
		want    []string
		wantErr string
	}{
		{
			name:    "plain command with arguments",
			command: "dsh --profile acp",
			want:    []string{"dsh", "--profile", "acp"},
		},
		{
			name:    "extra whitespace",
			command: "  dsh\t--profile   acp\n",
			want:    []string{"dsh", "--profile", "acp"},
		},
		{
			name:    "double quoted argument with spaces",
			command: `agent --title "my project"`,
			want:    []string{"agent", "--title", "my project"},
		},
		{
			name:    "single quoted argument",
			command: `agent --name 'a b'`,
			want:    []string{"agent", "--name", "a b"},
		},
		{
			name:    "escaped space outside quotes",
			command: `agent my\ project`,
			want:    []string{"agent", "my project"},
		},
		{
			name:    "empty quoted argument is preserved",
			command: `agent ""`,
			want:    []string{"agent", ""},
		},
		{
			name:    "unterminated quote",
			command: `agent "oops`,
			wantErr: "unterminated quote",
		},
		{
			name:    "trailing backslash",
			command: `agent \`,
			wantErr: "trailing backslash",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := splitAgentCommand(tt.command)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestParseACPLaunchArgs(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	file := filepath.Join(dir, "agent")
	require.NoError(t, os.WriteFile(file, []byte("#!/bin/sh\n"), 0o755))

	tests := []struct {
		name      string
		args      []string
		wantCmd   string
		wantSpace string
	}{
		{
			name:    "no arguments uses the dsh profile",
			wantCmd: defaultACPAgentCommand,
		},
		{
			name:    "one command",
			args:    []string{"my-agent --flag"},
			wantCmd: "my-agent --flag",
		},
		{
			name:      "one existing directory is a workspace",
			args:      []string{dir},
			wantCmd:   defaultACPAgentCommand,
			wantSpace: dir,
		},
		{
			name:      "an existing file is a command",
			args:      []string{file},
			wantCmd:   file,
			wantSpace: "",
		},
		{
			name:      "command and workspace",
			args:      []string{"dsh --profile acp", dir},
			wantCmd:   "dsh --profile acp",
			wantSpace: dir,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			command, workspace := parseACPLaunchArgs(tt.args)
			require.Equal(t, tt.wantCmd, command)
			require.Equal(t, tt.wantSpace, workspace)
		})
	}
}

func TestWithAgentDefaults(t *testing.T) {
	t.Parallel()

	require.Equal(t, []string{"--profile", "acp"}, withAgentDefaults("dsh", nil))
	require.Equal(t, []string{"--profile", "acp"}, withAgentDefaults("/usr/local/bin/dsh", nil))
	require.Equal(t, []string{"--profile", "acp", "--debug"}, withAgentDefaults("dsh", []string{"--debug"}))
	require.Equal(t, []string{"--profile", "tui"}, withAgentDefaults("dsh", []string{"--profile", "tui"}))
	require.Equal(t, []string{"--profile=tui"}, withAgentDefaults("dsh", []string{"--profile=tui"}))
	require.Equal(t, []string{"--verbose"}, withAgentDefaults("other-agent", []string{"--verbose"}))
	require.Empty(t, withAgentDefaults("other-agent", nil))
}

func TestResolveACPWorkspace(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	got, err := resolveACPWorkspace(dir)
	require.NoError(t, err)
	require.Equal(t, dir, got)

	file := filepath.Join(dir, "not-a-dir")
	require.NoError(t, os.WriteFile(file, nil, 0o644))
	_, err = resolveACPWorkspace(file)
	require.ErrorContains(t, err, "not a directory")

	_, err = resolveACPWorkspace(filepath.Join(dir, "missing"))
	require.Error(t, err)
}

func TestResolveACPAgentUsesLaunchCommand(t *testing.T) {
	t.Parallel()

	acpLaunchAgent.path = "dsh"
	acpLaunchAgent.args = []string{"--profile", "acp"}
	acpLaunchAgent.set = true
	t.Cleanup(func() {
		acpLaunchAgent.path = ""
		acpLaunchAgent.args = nil
		acpLaunchAgent.set = false
	})

	// The command is positional and wins over flags, so the command's flags
	// are never read.
	path, args, err := resolveACPAgent(&cobra.Command{}, nil)
	require.NoError(t, err)
	require.Equal(t, "dsh", path)
	require.Equal(t, []string{"--profile", "acp"}, args)
}
