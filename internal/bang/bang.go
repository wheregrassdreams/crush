// Package bang implements the local shell behind the TUI's `!` prompt.
//
// This is deliberately not Crush's agent bash tool. A `!` command runs on
// the user's machine, with the user's privileges, and never reaches the
// agent: it sends no session/prompt, asks for no permission and produces
// no tool call. There is no PTY, no permission check and no command block
// list. The command is exactly what the user typed, executed by bash
// (cmd.exe on Windows) in a non-interactive shell, so shell startup files
// such as ~/.bashrc are not sourced and aliases or functions defined
// there are unavailable.
//
// # Session state
//
// Working directory and exported environment persist across calls within
// a session, because users expect `!cd /tmp` to stick like it does in a
// terminal. The directory is kept as the shell saw it, so `pwd` prints
// /tmp even where /tmp is a symlink to /private/tmp. State lives in a
// small file per session under the application data directory, written
// by the shell itself after the command finishes. Only exported
// variables are captured; shell functions, aliases and non-exported
// variables are not. A command that ends the shell (`exit`, `exec`)
// skips the state write, so that call's cwd/env changes are not
// remembered.
//
// State is never sourced or evaluated. Values are parsed byte for byte
// and handed to the next process as environment entries, so a value that
// looks like shell code stays inert data.
//
// # Output
//
// Output is retained up to [MaxOutputBytes] and returned in [Result];
// everything is also streamed through the caller's callback as it
// arrives. A truncated result ends with a marker so the user knows why
// the tail is missing.
//
// # Risk warning
//
// Because a `!` command bypasses the agent's permission checks, [Assess]
// classifies the typed line as safe, a warning, or dangerous. The result
// is advisory: the TUI shows a one-line strip above the editor while the
// command is being typed, and Enter still runs it. Assessment is a token
// scan rather than a shell parse; its limits are documented on [Assess].
package bang

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
)

const (
	// MaxOutputBytes bounds the output retained in Result.Output. Live
	// streaming is not bounded by it.
	MaxOutputBytes = 1 << 20

	// truncationMarker is appended to Result.Output when the cap was hit.
	truncationMarker = "\n[... output truncated at 1 MiB]"

	// MaxStateBytes bounds the persisted environment blob.
	MaxStateBytes = 256 << 10

	// MaxStateVars bounds how many exported variables are persisted.
	MaxStateVars = 512

	// stateEnvKey tells the child shell where to write its state.
	stateEnvKey = "CRUSH_BANG_STATE"
)

// Result is the outcome of one `!` command.
type Result struct {
	// Output is stdout and stderr, interleaved in arrival order, capped at
	// MaxOutputBytes.
	Output string
	// ExitCode is the command's exit status, or -1 when it never ran to
	// completion (for example because it was killed by a signal).
	ExitCode int
	// Dir is the working directory in effect after the command.
	Dir string
	// Truncated reports whether Output was cut at MaxOutputBytes.
	Truncated bool
}

// Runner executes `!` commands and keeps per-session cwd/env state.
//
// Run holds a mutex for the whole command, so commands serialize even
// across sessions. That keeps state writes coherent and matches the
// single-user TUI; a long-running `!` command blocks other `!` commands.
type Runner struct {
	dataDir string
	baseEnv []string

	mu sync.Mutex
}

// New returns a Runner that persists session state under dataDir, the
// application data directory. An empty dataDir falls back to the user
// cache directory, then to the system temp directory.
func New(dataDir string) *Runner {
	if dataDir == "" {
		if cache, err := os.UserCacheDir(); err == nil {
			dataDir = filepath.Join(cache, "crush")
		} else {
			dataDir = os.TempDir()
		}
	}
	return &Runner{dataDir: dataDir}
}

// Run executes command for sessionID and reports its output.
//
// onProgress, when non-nil, receives output chunks as they arrive. It is
// called with the same mutex held as the buffer write, so implementations
// should not block; they do not need their own locking.
//
// A non-zero exit status is not an error: it is reported in
// Result.ExitCode. The returned error is reserved for failures to start
// or supervise the shell and for cancellation, which wraps
// context.Canceled or context.DeadlineExceeded.
func (r *Runner) Run(ctx context.Context, sessionID, command string, onProgress func(string)) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	statePath := r.statePath(sessionID)
	if err := os.MkdirAll(filepath.Dir(statePath), 0o700); err != nil {
		return Result{}, fmt.Errorf("creating shell state directory: %w", err)
	}

	// The shell writes state to a temp file; we only replace the real
	// state file after parsing it, so a killed command can never leave a
	// half-written state behind.
	tmp, err := os.CreateTemp(filepath.Dir(statePath), "state-*.tmp")
	if err != nil {
		return Result{}, fmt.Errorf("creating shell state file: %w", err)
	}
	tmpPath := tmp.Name()
	_ = tmp.Close()
	defer os.Remove(tmpPath) // No-op after a successful rename.

	workDir := ""
	env := r.baseEnv
	if env == nil {
		env = os.Environ()
	}
	if prev, ok := readState(statePath); ok {
		if prev.dir != "" {
			if info, err := os.Stat(prev.dir); err == nil && info.IsDir() {
				workDir = prev.dir
			}
		}
		if len(prev.env) > 0 {
			env = prev.env
		}
	}
	if workDir == "" {
		workDir, _ = os.Getwd()
	}
	env = withEnv(env, stateEnvKey, tmpPath)

	cmd := newShellCommand(ctx, command, tmpPath)
	cmd.Dir = workDir
	cmd.Env = env

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return Result{}, fmt.Errorf("opening shell stdout: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return Result{}, fmt.Errorf("opening shell stderr: %w", err)
	}

	out := &boundedBuffer{limit: MaxOutputBytes}
	w := &chunkWriter{buf: out, onProgress: onProgress}

	if err := cmd.Start(); err != nil {
		return Result{}, fmt.Errorf("starting shell: %w", err)
	}

	// Drain both pipes to EOF before Wait: os/exec does not allow Wait
	// while the pipes are still being read.
	var wg sync.WaitGroup
	for _, p := range []io.ReadCloser{stdout, stderr} {
		wg.Add(1)
		go func(p io.ReadCloser) {
			defer wg.Done()
			_, _ = io.Copy(w, p)
		}(p)
	}
	wg.Wait()
	waitErr := cmd.Wait()

	result := Result{
		Output:    out.String(),
		ExitCode:  exitCode(waitErr),
		Dir:       workDir,
		Truncated: out.truncated,
	}

	// Cancellation kills the whole process group, so Wait reports a
	// signal rather than a clean exit. Report the context error instead,
	// keeping partial output for the UI.
	if ctxErr := ctx.Err(); ctxErr != nil && waitErr != nil {
		return result, fmt.Errorf("shell command cancelled: %w", ctxErr)
	}

	// Keep whatever the shell managed to record. A parse failure means
	// the command did not reach the trailer (exit, exec, syntax error) or
	// the state was corrupted; in both cases the previous state stands.
	if next, ok := readState(tmpPath); ok {
		if err := os.Rename(tmpPath, statePath); err != nil {
			return result, fmt.Errorf("saving shell state: %w", err)
		}
		if next.dir != "" {
			result.Dir = next.dir
		}
	}

	return result, nil
}

// statePath returns the per-session state file. The session ID is hashed
// rather than interpolated so a hostile ID cannot escape dataDir.
func (r *Runner) statePath(sessionID string) string {
	sum := sha256.Sum256([]byte(sessionID))
	name := hex.EncodeToString(sum[:16]) + ".state"
	return filepath.Join(r.dataDir, "shell-state", name)
}

// state is the cwd and exported environment recovered from a state file.
type state struct {
	dir string
	env []string
}

// exitCode maps an exec.Wait error onto a process exit code. A nil error
// is success; a non-ExitError (for example the process was killed) is -1.
func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	return -1
}

// withEnv returns base with key set to value, replacing any existing
// entry for that key.
func withEnv(base []string, key, value string) []string {
	prefix := key + "="
	out := make([]string, 0, len(base)+1)
	for _, kv := range base {
		if strings.HasPrefix(kv, prefix) {
			continue
		}
		out = append(out, kv)
	}
	return append(out, prefix+value)
}

// validEnvName reports whether name is a POSIX environment variable name.
// Names that do not match are dropped rather than passed to the next
// process, where they could confuse the shell.
func validEnvName(name string) bool {
	if name == "" {
		return false
	}
	for i, c := range name {
		switch {
		case c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z'):
		case i > 0 && c >= '0' && c <= '9':
		default:
			return false
		}
	}
	return true
}

// filteredEnvName reports whether a variable is excluded from persisted
// state: either owned by the runner, volatile, or able to alter how the
// next shell starts. PWD is handled separately by readState, which keeps it
// only when it names the persisted working directory.
func filteredEnvName(name string) bool {
	switch name {
	case stateEnvKey,
		// Owned by the shell and re-derived on every start.
		"SHLVL", "_",
		// Read-only or process-specific.
		"BASHOPTS", "SHELLOPTS", "UID", "EUID", "PPID", "GROUPS",
		"BASH_ARGC", "BASH_ARGV", "BASH_VERSINFO", "FUNCNAME",
		"BASH_SOURCE", "BASH_LINENO", "DIRSTACK", "RANDOM", "SECONDS",
		"LINENO",
		// Startup hooks: persisting these lets a value change how the
		// next shell behaves before the command runs.
		"BASH_ENV", "ENV", "CDPATH", "PROMPT_COMMAND":
		return true
	}
	return strings.HasPrefix(name, "BASH_FUNC_")
}

// chunkWriter tees shell output into the bounded buffer and the caller's
// progress callback.
type chunkWriter struct {
	mu         sync.Mutex
	buf        *boundedBuffer
	onProgress func(string)
}

func (w *chunkWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf.Write(p)
	if w.onProgress != nil {
		w.onProgress(string(p))
	}
	return len(p), nil
}

// boundedBuffer keeps at most limit bytes and remembers that it dropped
// the rest.
type boundedBuffer struct {
	data      []byte
	limit     int
	truncated bool
}

func (b *boundedBuffer) Write(p []byte) {
	if len(b.data) >= b.limit {
		b.truncated = true
		return
	}
	n := min(len(p), b.limit-len(b.data))
	b.data = append(b.data, p[:n]...)
	if n < len(p) {
		b.truncated = true
	}
}

// String returns the kept output, with a marker when it was truncated.
func (b *boundedBuffer) String() string {
	if b.truncated {
		return string(b.data) + truncationMarker
	}
	return string(b.data)
}
