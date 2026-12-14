package cmd

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	tea "charm.land/bubbletea/v2"
	fang "charm.land/fang/v2"
	"charm.land/lipgloss/v2"
	"charm.land/tone"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/crush/internal/config"
	crushlog "github.com/charmbracelet/crush/internal/log"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/exitbanner"
	ui "github.com/charmbracelet/crush/internal/ui/model"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/crush/internal/version"
	"github.com/charmbracelet/crush/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	xstrings "github.com/charmbracelet/x/exp/strings"
	"github.com/charmbracelet/x/term"
	"github.com/pkg/browser"
	"github.com/spf13/cobra"
)

// resumeToken is the terminal's Program Resume Protocol (OSC 7577) token. See
// [takeResumeToken].
var resumeToken string

func init() {
	rootCmd.PersistentFlags().StringP("cwd", "c", "", "Current working directory")
	rootCmd.PersistentFlags().StringP("data-dir", "D", "", "Custom crush data directory")
	rootCmd.PersistentFlags().BoolP("debug", "d", false, "Debug")
	rootCmd.Flags().BoolP("help", "h", false, "Help")
	rootCmd.PersistentFlags().CountP("yolo", "y", "Skip permission prompts: -y to stop being asked and block dangerous commands, -yy to allow them too")
	rootCmd.PersistentFlags().String("acp-agent", "", "Run the TUI against an external ACP agent binary instead of Crush's own agent")
	rootCmd.PersistentFlags().StringSlice("acp-agent-arg", nil, "Arguments passed to the ACP agent binary (repeatable)")
	rootCmd.Flags().StringP("session", "s", "", "Continue a previous session by ID")
	rootCmd.Flags().BoolP("continue", "C", false, "Continue the most recent session")
	rootCmd.MarkFlagsMutuallyExclusive("session", "continue")

	rootCmd.AddCommand(
		dirsCmd,
		logsCmd,
		acpCmd,
	)
}

var rootCmd = &cobra.Command{
	Use:   "crush",
	Short: "A terminal-first AI assistant for software development",
	Long:  "A glamorous, terminal-first AI assistant for software development and adjacent tasks",
	Example: `
# Run the TUI against DSH's ACP profile in the current directory
crush acp

# Run the TUI against an external ACP agent and workspace
crush acp "dsh --profile acp" /path/to/workspace

# Run the TUI against an external ACP agent directly
crush --acp-agent /path/to/agent

# Run with debug logging in a specific directory
crush --debug --cwd /path/to/project

# Run with custom data directory
crush --data-dir /path/to/custom/.crush

# Continue a previous session
crush --session {session-id}

# Continue the most recent session
crush --continue
  `,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runTUI(cmd)
	},
}

// runTUI boots the Bubble Tea frontend against the workspace selected by the
// command's flags. Both the root command and `crush acp` end up here.
func runTUI(cmd *cobra.Command) error {
	// Bail out before loading config or reporting anything when there is
	// no terminal to draw on, e.g. package manager validators that run
	// the binary with redirected streams and no console.
	if !hasTerminal(term.IsTerminal, os.Stdin.Fd(), os.Stdout.Fd()) {
		fmt.Fprintln(cmd.ErrOrStderr(), "Crush needs an interactive terminal.")
		return nil
	}

	sessionID, _ := cmd.Flags().GetString("session")
	continueLast, _ := cmd.Flags().GetBool("continue")

	ws, cleanup, err := setupWorkspaceWithProgressBar(cmd)
	if err != nil {
		return err
	}
	defer cleanup()

	if sessionID != "" {
		sess, err := resolveWorkspaceSessionID(cmd.Context(), ws, sessionID)
		if err != nil {
			return err
		}
		sessionID = sess.ID
	}

	com := common.DefaultCommon(ws)
	model := ui.New(com, sessionID, continueLast)
	model.SetResumeCommand(resumeCommand(cmd))

	inputFilter := ui.NewFilter()
	var env uv.Environ = os.Environ()
	if resumeToken != "" {
		env = append(env, ansi.ProgramResumeTokenEnv+"="+resumeToken)
	}
	// Don't leak the errors to the TUI
	browser.Stderr = nil
	browser.Stdout = nil
	program := tea.NewProgram(
		model,
		tea.WithEnvironment(env),
		tea.WithContext(cmd.Context()),
		tea.WithFilter(inputFilter.Filter),
	)
	model.SetProgram(program)
	go ws.Subscribe(program)

	restoreStderr, err := detachStderr()
	if err != nil {
		slog.Warn("Failed to detach stderr from the terminal", "error", err)
	}
	_, err = program.Run()
	restoreStderr()
	if err != nil {
		slog.Error("TUI run error", "error", err)
		return errors.New("Crush crashed. If metrics are enabled, we were notified about it. If you'd like to report it, please copy the stacktrace above and open an issue at https://github.com/charmbracelet/crush/issues/new?template=bug.yml") //nolint:staticcheck
	}
	var banner config.ExitBanner
	if cfg := com.Config(); cfg != nil {
		banner = cfg.Options.TUI.ExitBanner
	}
	printSessionResume(model, com.Styles, banner)
	return nil
}

var heartbit = lipgloss.NewStyle().Foreground(tone.Dolly).SetString(`
    ▄▄▄▄▄▄▄▄    ▄▄▄▄▄▄▄▄
  ███████████  ███████████
████████████████████████████
████████████████████████████
██████████▀██████▀██████████
██████████ ██████ ██████████
▀▀██████▄████▄▄████▄██████▀▀
  ████████████████████████
    ████████████████████
       ▀▀██████████▀▀
           ▀▀▀▀▀▀
`)

// printSessionResume prints the exit banner after the TUI exits, including the
// session title and the hint to resume it with `crush -s <id>`. The banner
// style decides how much of that is shown; see config.ExitBanner.
func printSessionResume(model *ui.UI, theme *styles.Styles, banner config.ExitBanner) {
	tw, _, _ := term.GetSize(os.Stdout.Fd())
	body := exitbanner.Render(theme, banner, model.CurrentSession(), tw)
	if body == "" {
		return
	}
	fmt.Fprintln(colorprofile.NewWriter(os.Stderr, os.Environ()), body)
}

// takeResumeToken returns the terminal's Program Resume Protocol token and
// removes it from the environment. The terminal gave it to Crush alone: the
// tools, hooks, MCP servers, and server Crush starts must not inherit it, or
// they could be resumed in Crush's place.
func takeResumeToken() string {
	token := os.Getenv(ansi.ProgramResumeTokenEnv)
	_ = os.Unsetenv(ansi.ProgramResumeTokenEnv)
	return token
}

// resumeCommand returns the command a terminal runs to bring Crush back after
// it restarts, without the session, which the UI adds. It keeps the flags
// that say where sessions live, so the session is found again, the external
// ACP agent, so the TUI keeps talking to it instead of falling back to
// Crush's own runtime, and the prompt overrides, so the agent behaves the
// same. It drops --yolo on purpose: a terminal resumes without asking the
// user, so a resumed Crush must not skip permission prompts unless the user
// opts in again.
func resumeCommand(cmd *cobra.Command) []string {
	exe := os.Args[0]
	if !filepath.IsAbs(exe) && filepath.Base(exe) != exe {
		// A relative path breaks once the terminal starts somewhere else.
		// os.Executable is only the fallback: it resolves links, and the
		// versioned file behind a Homebrew or Nix link is often gone after
		// an upgrade, which is when people restart their terminal.
		if abs, err := os.Executable(); err == nil {
			exe = abs
		}
	}
	args := []string{exe}
	if dataDir, _ := cmd.Flags().GetString("data-dir"); dataDir != "" {
		if abs, err := filepath.Abs(dataDir); err == nil {
			dataDir = abs
		}
		args = append(args, "--data-dir", dataDir)
	}
	if cwd, _ := cmd.Flags().GetString("cwd"); cwd != "" {
		args = append(args, "--cwd", cwd)
	}
	// A resumed TUI must keep running against the same external agent;
	// without this the relaunch falls back to Crush's own local runtime.
	if agent, _ := cmd.Flags().GetString("acp-agent"); agent != "" {
		args = append(args, "--acp-agent", agent)
		agentArgs, _ := cmd.Flags().GetStringSlice("acp-agent-arg")
		for _, a := range agentArgs {
			args = append(args, "--acp-agent-arg", a)
		}
	} else if activeACPAgent.path != "" {
		args = append(args, "--acp-agent", activeACPAgent.path)
		for _, a := range activeACPAgent.args {
			args = append(args, "--acp-agent-arg", a)
		}
	}
	return args
}

// copied from cobra:
const defaultVersionTemplate = `{{with .DisplayName}}{{printf "%s " .}}{{end}}{{printf "version %s" .Version}}
`

// hasTerminal reports whether the TUI has a terminal to attach to. Either
// stdin or stdout being a terminal is enough: when only stdout is (as in
// `echo foo | crush`), Bubble Tea reopens the controlling TTY for input.
func hasTerminal(isTerminal func(uintptr) bool, stdin, stdout uintptr) bool {
	return isTerminal(stdin) || isTerminal(stdout)
}

func Execute() {
	// The file-based logger is not set up until after config is loaded
	// (the log path depends on the data directory from config), so discard
	// any slog output from the early config load instead of leaking it to
	// stderr.
	slog.SetDefault(slog.New(slog.DiscardHandler))

	resumeToken = takeResumeToken()

	// NOTE: very hacky: we create a colorprofile writer with STDOUT, then make
	// it forward to a bytes.Buffer, write the colored heartbit to it, and then
	// finally prepend it in the version template.
	// Unfortunately cobra doesn't give us a way to set a function to handle
	// printing the version, and PreRunE runs after the version is already
	// handled, so that doesn't work either.
	// This is the only way I could find that works relatively well.
	if term.IsTerminal(os.Stdout.Fd()) {
		var b bytes.Buffer
		w := colorprofile.NewWriter(os.Stdout, os.Environ())
		w.Forward = &b
		_, _ = w.WriteString(heartbit.String())
		rootCmd.SetVersionTemplate(b.String() + "\n" + defaultVersionTemplate)
	}
	ctx, stop := notifyContext(context.Background(), terminationSignals()...)
	err := fang.Execute(
		ctx,
		rootCmd,
		fang.WithVersion(version.Version),
		fang.WithErrorHandler(func(w io.Writer, styles fang.Styles, err error) {
			if ctx.Err() == nil {
				fang.DefaultErrorHandler(w, styles, err)
			}
		}),
	)
	code := signalExitCode(ctx)
	stop()
	switch {
	case code != 0:
		// A signal is not a failure worth printing; exit like a shell would.
		os.Exit(code)
	case err != nil:
		os.Exit(1)
	}
}

// supportsProgressBar tries to determine whether the current terminal supports
// progress bars by looking into environment variables.
func supportsProgressBar() bool {
	if !term.IsTerminal(os.Stderr.Fd()) {
		return false
	}
	termProg := os.Getenv("TERM_PROGRAM")
	_, isWindowsTerminal := os.LookupEnv("WT_SESSION")

	return isWindowsTerminal || xstrings.ContainsAnyOf(strings.ToLower(termProg), "ghostty", "iterm2", "rio")
}

// loadLocalConfig loads the full config for the command's working
// directory.
func loadLocalConfig(cmd *cobra.Command) (*config.ConfigStore, error) {
	debug, _ := cmd.Flags().GetBool("debug")
	dataDir, _ := cmd.Flags().GetString("data-dir")
	cwd, err := ResolveCwd(cmd)
	if err != nil {
		return nil, err
	}
	return config.Init(cmd.Context(), cwd, dataDir, debug)
}

// setupWorkspaceWithProgressBar wraps setupWorkspace with an optional
// terminal progress bar shown during initialization.
func setupWorkspaceWithProgressBar(cmd *cobra.Command) (workspace.Workspace, func(), error) {
	showProgress := supportsProgressBar()
	if showProgress {
		_, _ = fmt.Fprintf(os.Stderr, ansi.SetIndeterminateProgressBar)
	}

	ws, cleanup, err := setupWorkspace(cmd)

	if showProgress {
		_, _ = fmt.Fprintf(os.Stderr, ansi.ResetProgressBar)
	}

	return ws, cleanup, err
}

// Environment variables that configure the TUI's ACP agent. They exist for
// tests and CI, where passing flags through a terminal launcher is awkward.
const (
	envACPAgent     = "CRUSH_ACP_AGENT"
	envACPAgentArgs = "CRUSH_ACP_AGENT_ARGS"
)

// errNoACPAgent is returned by the TUI when nothing names an agent. There is
// no local fallback: after the cutover the frontend is only a shell around an
// external ACP agent.
var errNoACPAgent = errors.New("no ACP agent configured: pass --acp-agent <binary>, set " + envACPAgent + ", or add options.acp.agent to crush.json")

// activeACPAgent is the agent the TUI was booted with. resumeCommand re-emits
// it so a terminal-initiated resume keeps talking to the same agent even when
// the binary came from the environment or crush.json rather than a flag.
var activeACPAgent struct {
	path string
	args []string
}

// setupWorkspace returns the TUI's workspace. The interactive frontend is
// ACP-only, so this always starts an external agent.
func setupWorkspace(cmd *cobra.Command) (workspace.Workspace, func(), error) {
	store, err := loadLocalConfig(cmd)
	if err != nil {
		return nil, nil, err
	}
	agentPath, agentArgs, err := resolveACPAgent(cmd, store)
	if err != nil {
		return nil, nil, err
	}
	return setupACPWorkspace(cmd, store, agentPath, agentArgs)
}

// resolveACPAgent picks the agent binary and its arguments. Precedence:
// --acp-agent, then CRUSH_ACP_AGENT, then options.acp.agent. The matching
// argument source wins too, with --acp-agent-arg and CRUSH_ACP_AGENT_ARGS
// able to override the configured arguments.
func resolveACPAgent(cmd *cobra.Command, store *config.ConfigStore) (string, []string, error) {
	// `crush acp <command>` names the agent positionally; that is more
	// explicit than any flag, environment variable or config file.
	if acpLaunchAgent.set {
		return acpLaunchAgent.path, acpLaunchAgent.args, nil
	}

	flagAgent, _ := cmd.Flags().GetString("acp-agent")
	flagArgs, _ := cmd.Flags().GetStringSlice("acp-agent-arg")
	envAgent := strings.TrimSpace(os.Getenv(envACPAgent))
	envArgs := strings.Fields(os.Getenv(envACPAgentArgs))

	var cfgAgent string
	var cfgArgs []string
	if store != nil {
		if cfg := store.Config(); cfg != nil && cfg.Options != nil && cfg.Options.ACP != nil {
			cfgAgent = strings.TrimSpace(cfg.Options.ACP.Agent)
			cfgArgs = cfg.Options.ACP.Args
		}
	}

	agentPath := cmp.Or(strings.TrimSpace(flagAgent), envAgent, cfgAgent)
	if agentPath == "" {
		return "", nil, errNoACPAgent
	}

	args := cfgArgs
	switch {
	case len(flagArgs) > 0:
		args = flagArgs
	case len(envArgs) > 0:
		args = envArgs
	}
	return agentPath, withAgentDefaults(agentPath, args), nil
}

// setupACPWorkspace runs the TUI against an external ACP agent instead of
// Crush's own agent runtime. The agent owns the model, the tools and the
// session store; the TUI only renders what the agent streams back.
func setupACPWorkspace(cmd *cobra.Command, store *config.ConfigStore, agentPath string, agentArgs []string) (workspace.Workspace, func(), error) {
	debug, _ := cmd.Flags().GetBool("debug")
	cfg := store.Config()
	if err := os.MkdirAll(cfg.Options.DataDirectory, 0o700); err != nil {
		return nil, nil, fmt.Errorf("failed to create data directory: %q %w", cfg.Options.DataDirectory, err)
	}
	gitIgnorePath := filepath.Join(cfg.Options.DataDirectory, ".gitignore")
	if _, err := os.Stat(gitIgnorePath); os.IsNotExist(err) {
		if err := os.WriteFile(gitIgnorePath, []byte("*\n"), 0o644); err != nil {
			return nil, nil, fmt.Errorf("failed to create .gitignore file: %q %w", gitIgnorePath, err)
		}
	}
	logFile := filepath.Join(cfg.Options.DataDirectory, "logs", "crush.log")
	crushlog.Setup(logFile, debug)

	activeACPAgent.path, activeACPAgent.args = agentPath, agentArgs
	ws, err := workspace.NewACPWorkspace(cmd.Context(), agentPath, agentArgs, store)
	if err != nil {
		return nil, nil, err
	}
	return ws, ws.Shutdown, nil
}

// resolveWorkspaceSessionID resolves a session ID that may be a full
// UUID, full hash, or hash prefix. Works against the Workspace interface
// so both the local and ACP paths get hash prefix support.
func resolveWorkspaceSessionID(ctx context.Context, ws workspace.Workspace, id string) (session.Session, error) {
	if sess, err := ws.GetSession(ctx, id); err == nil {
		return sess, nil
	}

	sessions, err := ws.ListSessions(ctx)
	if err != nil {
		return session.Session{}, err
	}

	var matches []session.Session
	for _, s := range sessions {
		hash := session.HashID(s.ID)
		if hash == id || strings.HasPrefix(hash, id) {
			matches = append(matches, s)
		}
	}

	switch len(matches) {
	case 0:
		return session.Session{}, fmt.Errorf("session not found: %s", id)
	case 1:
		return matches[0], nil
	default:
		return session.Session{}, fmt.Errorf("session ID %q is ambiguous (%d matches)", id, len(matches))
	}
}

// ResolveCwd changes into the --cwd directory, if one is given, and returns
// the absolute working directory. It must be absolute so a relative flag
// means what it did in the user's shell rather than what it means after
// anything changes directory.
func ResolveCwd(cmd *cobra.Command) (string, error) {
	cwd, _ := cmd.Flags().GetString("cwd")
	if cwd != "" {
		// Resolve the flag before changing into it, while a relative
		// value still means what it did in the user's shell.
		abs, err := filepath.Abs(cwd)
		if err != nil {
			return "", fmt.Errorf("failed to resolve directory: %v", err)
		}
		err = os.Chdir(abs)
		if err != nil {
			return "", fmt.Errorf("failed to change directory: %v", err)
		}
		// Store the absolute path so a later call does not resolve a
		// relative flag against the directory just changed into.
		_ = cmd.Flags().Set("cwd", abs)
		return abs, nil
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("failed to get current working directory: %v", err)
	}
	return cwd, nil
}
