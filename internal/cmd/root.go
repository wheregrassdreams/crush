package cmd

import (
	"bytes"
	"cmp"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"
	fang "charm.land/fang/v2"
	"charm.land/lipgloss/v2"
	"charm.land/tone"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/crush/internal/app"
	"github.com/charmbracelet/crush/internal/appworkspace"
	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/db"
	"github.com/charmbracelet/crush/internal/event"
	crushlog "github.com/charmbracelet/crush/internal/log"
	"github.com/charmbracelet/crush/internal/permission"
	"github.com/charmbracelet/crush/internal/projects"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/skills"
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
	"github.com/spf13/pflag"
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
	rootCmd.PersistentFlags().StringSlice("channels", nil, "MCP servers to enable as channels (repeatable), e.g. --channels server:webhook")
	_ = rootCmd.PersistentFlags().MarkHidden("channels")
	rootCmd.PersistentFlags().String("acp-agent", "", "Run the TUI against an external ACP agent binary instead of Crush's own agent")
	rootCmd.PersistentFlags().StringSlice("acp-agent-arg", nil, "Arguments passed to the ACP agent binary (repeatable)")
	addPromptFlag(rootCmd.PersistentFlags())
	rootCmd.Flags().StringP("session", "s", "", "Continue a previous session by ID")
	rootCmd.Flags().BoolP("continue", "C", false, "Continue the most recent session")
	rootCmd.MarkFlagsMutuallyExclusive("session", "continue")

	rootCmd.AddCommand(
		runCmd,
		dirsCmd,
		projectsCmd,
		updateProvidersCmd,
		logsCmd,
		schemaCmd,
		statsCmd,
		sessionCmd,
		acpCmd,
	)
}

var rootCmd = &cobra.Command{
	Use:   "crush",
	Short: "A terminal-first AI assistant for software development",
	Long:  "A glamorous, terminal-first AI assistant for software development and adjacent tasks",
	PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
		return resolveFlagPaths(cmd)
	},
	Example: `
# Run in interactive mode
crush

# Run non-interactively
crush run "Guess my 5 favorite Pokémon"

# Run a non-interactively with pipes and redirection
cat README.md | crush run "make this more glamorous" > GLAMOROUS_README.md

# Run with debug logging in a specific directory
crush --debug --cwd /path/to/project

# Run in yolo mode (skip permission prompts, block dangerous commands)
crush -y

# Run in sysadmin mode (skip prompts and allow dangerous commands too)
crush -yy

# Run with custom data directory
crush --data-dir /path/to/custom/.crush

# Continue a previous session
crush --session {session-id}

# Continue the most recent session
crush --continue
  `,
	RunE: func(cmd *cobra.Command, args []string) error {
		// Bail out before loading config or reporting anything when there is
		// no terminal to draw on, e.g. package manager validators that run
		// the binary with redirected streams and no console.
		if !hasTerminal(term.IsTerminal, os.Stdin.Fd(), os.Stdout.Fd()) {
			fmt.Fprintln(cmd.ErrOrStderr(), "Crush needs an interactive terminal. Use `crush run` for non-interactive use.")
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

		event.AppInitialized()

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
			event.Error(err)
			slog.Error("TUI run error", "error", err)
			return errors.New("Crush crashed. If metrics are enabled, we were notified about it. If you'd like to report it, please copy the stacktrace above and open an issue at https://github.com/charmbracelet/crush/issues/new?template=bug.yml") //nolint:staticcheck
		}
		var banner config.ExitBanner
		if cfg := com.Config(); cfg != nil {
			banner = cfg.Options.TUI.ExitBanner
		}
		printSessionResume(model, com.Styles, banner)
		return nil
	},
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
// same. It drops --yolo and --channels on purpose: a terminal resumes without
// asking the user, so a resumed Crush must not skip permission prompts or act
// on outside events unless the user opts in again.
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
	// resolveFlagPaths already made these paths absolute.
	prompts, _ := cmd.Flags().GetStringArray("prompt")
	for _, p := range prompts {
		args = append(args, "--prompt", p)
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
	// FIXME: config.Load uses slog internally during provider resolution,
	// but the file-based logger isn't set up until after config is loaded
	// (because the log path depends on the data directory from config).
	// This creates a window where slog calls in config.Load leak to
	// stderr. We discard early logs here as a workaround. The proper
	// fix is to remove slog calls from config.Load and have it return
	// warnings/diagnostics instead of logging them as a side effect.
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
// ACP-only, so this always starts an external agent. The local in-process
// runtime (AppWorkspace) stays for `crush run`, `crush session`, `crush stats`
// and the `crush acp` server until V6b deletes it; see setupLocalWorkspace.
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
	return agentPath, args, nil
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

// sysadminModeWarning is printed to stderr whenever -yy puts a session in
// sysadmin mode.
const sysadminModeWarning = "Warning: sysadmin mode is active. Every command is auto-approved, and the block list that catches dangerous commands at run time is switched off."

// setupLocalWorkspace creates an in-process app.App and wraps it in an
// AppWorkspace. A nil store is loaded here.
//
// The interactive TUI never calls this: after the cutover `crush` is an
// ACP-only frontend. The in-process runtime stays reachable for `crush run`,
// `crush session`, `crush stats` and the `crush acp` server until V6b deletes
// it.
func setupLocalWorkspace(cmd *cobra.Command, store *config.ConfigStore) (workspace.Workspace, func(), error) {
	debug, _ := cmd.Flags().GetBool("debug")
	yoloCount, _ := cmd.Flags().GetCount("yolo")
	channels, _ := cmd.Flags().GetStringSlice("channels")
	ctx := cmd.Context()

	prompts, err := promptOverrides(cmd)
	if err != nil {
		return nil, nil, err
	}

	if store == nil {
		if store, err = loadLocalConfig(cmd); err != nil {
			return nil, nil, err
		}
	}
	cwd := store.WorkingDir()

	cfg := store.Config()
	store.Overrides().EnabledChannels = channels
	store.Overrides().Prompts = prompts
	if yoloCount > 1 {
		store.Overrides().PermissionMode = permission.PermissionModeSysadmin
		fmt.Fprintln(os.Stderr, sysadminModeWarning)
	} else if yoloCount == 1 {
		store.Overrides().PermissionMode = permission.PermissionModeYolo
	}

	if err := os.MkdirAll(cfg.Options.DataDirectory, 0o700); err != nil {
		return nil, nil, fmt.Errorf("failed to create data directory: %q %w", cfg.Options.DataDirectory, err)
	}

	gitIgnorePath := filepath.Join(cfg.Options.DataDirectory, ".gitignore")
	if _, err := os.Stat(gitIgnorePath); os.IsNotExist(err) {
		if err := os.WriteFile(gitIgnorePath, []byte("*\n"), 0o644); err != nil {
			return nil, nil, fmt.Errorf("failed to create .gitignore file: %q %w", gitIgnorePath, err)
		}
	}

	if err := projects.Register(cwd, cfg.Options.DataDirectory); err != nil {
		slog.Warn("Failed to register project", "error", err)
	}

	conn, err := db.Connect(ctx, cfg.Options.DataDirectory)
	if err != nil {
		return nil, nil, err
	}

	logFile := filepath.Join(cfg.Options.DataDirectory, "logs", "crush.log")
	crushlog.Setup(logFile, debug)

	// Discover skills once before app.New. Local mode hosts a single
	// workspace per process, so WithGlobalMirror keeps the package
	// globals (which the TUI reads via skills.GetLatestStates) in sync
	// with the manager.
	discoveryCfg := localSkillsDiscoveryConfig(store)
	allSkills, activeSkills, skillStates := skills.DiscoverFromConfig(discoveryCfg)
	skillsMgr := skills.NewManager(
		allSkills, activeSkills, skillStates,
		skills.WithGlobalMirror(),
		skills.WithResolvedPaths(discoveryCfg.ResolvePaths()),
		skills.WithWorkingDir(discoveryCfg.WorkingDir),
	)

	appInstance, err := app.New(ctx, conn, store, skillsMgr)
	if err != nil {
		_ = conn.Close()
		slog.Error("Failed to create app instance", "error", err)
		return nil, nil, err
	}

	if shouldEnableMetrics(cfg) {
		event.Init()
	}

	ws := appworkspace.NewAppWorkspace(appInstance, store)
	cleanup := func() { appInstance.Shutdown() }
	return ws, cleanup, nil
}

// localSkillsDiscoveryConfig adapts a *config.ConfigStore to the inputs
// skills.DiscoverFromConfig expects.
func localSkillsDiscoveryConfig(store *config.ConfigStore) skills.DiscoveryConfig {
	opts := store.Config().Options
	var paths, disabled []string
	if opts != nil {
		paths = opts.SkillsPaths
		disabled = opts.DisabledSkills
	}
	var resolver func(string) (string, error)
	if r := store.Resolver(); r != nil {
		resolver = r.ResolveValue
	}
	return skills.DiscoveryConfig{
		SkillsPaths:    paths,
		DisabledSkills: disabled,
		WorkingDir:     store.WorkingDir(),
		Resolver:       resolver,
	}
}

func shouldEnableMetrics(cfg *config.Config) bool {
	if v, _ := strconv.ParseBool(os.Getenv("CRUSH_DISABLE_METRICS")); v {
		return false
	}
	if v, _ := strconv.ParseBool(os.Getenv("DO_NOT_TRACK")); v {
		return false
	}
	if cfg.Options.DisableMetrics {
		return false
	}
	return true
}

func MaybePrependStdin(prompt string) (string, error) {
	if term.IsTerminal(os.Stdin.Fd()) {
		return prompt, nil
	}
	fi, err := os.Stdin.Stat()
	if err != nil {
		return prompt, err
	}
	// Check if stdin is a named pipe ( | ) or regular file ( < ).
	if fi.Mode()&os.ModeNamedPipe == 0 && !fi.Mode().IsRegular() {
		return prompt, nil
	}
	bts, err := io.ReadAll(os.Stdin)
	if err != nil {
		return prompt, err
	}
	return string(bts) + "\n\n" + prompt, nil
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

// resolveFlagPaths makes the relative prompt paths absolute against the
// directory crush was started in, which is what they mean on the command
// line. It runs before anything changes into --cwd.
func resolveFlagPaths(cmd *cobra.Command) error {
	prompts, err := promptOverrides(cmd)
	if err != nil || len(prompts) == 0 {
		return err
	}
	values := make([]string, 0, len(prompts))
	for name, path := range prompts {
		values = append(values, name+"="+path)
	}
	slices.Sort(values)
	if f, ok := cmd.Flags().Lookup("prompt").Value.(pflag.SliceValue); ok {
		return f.Replace(values)
	}
	return nil
}

func createDotCrushDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("failed to create data directory: %q %w", dir, err)
	}

	gitIgnorePath := filepath.Join(dir, ".gitignore")
	content, err := os.ReadFile(gitIgnorePath)

	// create or update if old version
	if os.IsNotExist(err) || string(content) == oldGitIgnore {
		if err := os.WriteFile(gitIgnorePath, []byte(defaultGitIgnore), 0o644); err != nil {
			return fmt.Errorf("failed to create .gitignore file: %q %w", gitIgnorePath, err)
		}
	}

	return nil
}

//go:embed gitignore/old
var oldGitIgnore string

//go:embed gitignore/default
var defaultGitIgnore string
