package cmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
)

// defaultACPAgentCommand is what `crush acp` runs when no command is given.
// DSH ships its ACP server as a profile rather than as the default app, so a
// bare `dsh` would boot the interactive TUI instead of speaking ACP.
const defaultACPAgentCommand = "dsh --profile acp"

// acpLaunchAgent is the command `crush acp` selected. resolveACPAgent checks
// it before the flags, the environment and crush.json, because the positional
// command is the most explicit source.
var acpLaunchAgent struct {
	path string
	args []string
	set  bool
}

// runACPTUI is `crush acp`: it parses the agent command and workspace, points
// the root command's flags at them, and boots the same TUI as a bare `crush`.
func runACPTUI(cmd *cobra.Command, args []string) error {
	command, workspace := parseACPLaunchArgs(args)
	if workspace == "" {
		// `crush acp --cwd /path` is the flag spelling of the same thing.
		workspace, _ = cmd.Flags().GetString("cwd")
	}

	parts, err := splitAgentCommand(command)
	if err != nil {
		return err
	}
	if len(parts) == 0 {
		return errors.New("no ACP agent command given")
	}

	workspace, err = resolveACPWorkspace(workspace)
	if err != nil {
		return err
	}

	acpLaunchAgent.path = parts[0]
	acpLaunchAgent.args = withAgentDefaults(parts[0], parts[1:])
	acpLaunchAgent.set = true
	defer func() {
		acpLaunchAgent.path = ""
		acpLaunchAgent.args = nil
		acpLaunchAgent.set = false
	}()

	// The TUI reads its working directory from the root flag. Setting it here
	// keeps `crush acp <command> <workspace>` honest about where the agent
	// runs.
	if err := rootCmd.PersistentFlags().Set("cwd", workspace); err != nil {
		return fmt.Errorf("set workspace: %w", err)
	}
	return runTUI(rootCmd)
}

// parseACPLaunchArgs separates the optional command and workspace. One
// positional argument is a command unless it names an existing directory,
// which makes `crush acp /path/to/project` mean what it looks like.
func parseACPLaunchArgs(args []string) (command, workspace string) {
	switch len(args) {
	case 0:
		return defaultACPAgentCommand, ""
	case 1:
		if isDirectory(args[0]) {
			return defaultACPAgentCommand, args[0]
		}
		return args[0], ""
	default:
		return args[0], args[1]
	}
}

// resolveACPWorkspace turns the positional workspace into an absolute
// directory, defaulting to the current directory. The agent requires an
// absolute cwd in session/new.
func resolveACPWorkspace(workspace string) (string, error) {
	if workspace == "" {
		return os.Getwd()
	}
	abs, err := filepath.Abs(workspace)
	if err != nil {
		return "", fmt.Errorf("resolve workspace: %w", err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("workspace: %w", err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("workspace is not a directory: %s", abs)
	}
	return abs, nil
}

func isDirectory(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// withAgentDefaults adds the arguments an agent needs when it is named
// without them. DSH is the one built-in: its ACP server lives behind
// `--profile acp`, and a bare `dsh` would speak the wrong protocol. Agent
// arguments from the caller always win.
func withAgentDefaults(agentPath string, args []string) []string {
	if filepath.Base(agentPath) != "dsh" {
		return args
	}
	for _, arg := range args {
		if arg == "--profile" || strings.HasPrefix(arg, "--profile=") {
			return args
		}
	}
	return append([]string{"--profile", "acp"}, args...)
}

// splitAgentCommand splits a command string into argv without invoking a
// shell. It supports single and double quotes and backslash escapes, which
// covers `crush acp "dsh --profile acp"`. It never expands variables,
// globs or command substitutions.
func splitAgentCommand(command string) ([]string, error) {
	var (
		args    []string
		current strings.Builder
		quote   rune
		escaped bool
		started bool
	)

	flush := func() {
		if started {
			args = append(args, current.String())
			current.Reset()
			started = false
		}
	}

	for _, r := range command {
		switch {
		case escaped:
			current.WriteRune(r)
			started = true
			escaped = false
		case r == '\\':
			escaped = true
			started = true
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				current.WriteRune(r)
			}
			started = true
		case r == '\'' || r == '"':
			quote = r
			started = true
		case r == ' ' || r == '\t' || r == '\n':
			flush()
		default:
			current.WriteRune(r)
			started = true
		}
	}

	if escaped {
		return nil, errors.New("agent command ends with a trailing backslash")
	}
	if quote != 0 {
		return nil, errors.New("agent command has an unterminated quote")
	}
	flush()
	return args, nil
}
