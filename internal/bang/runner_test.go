//go:build !windows

package bang

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// newTestRunner returns a Runner rooted in a temp data dir with the
// process environment as its baseline.
func newTestRunner(t *testing.T) *Runner {
	t.Helper()
	r := New(t.TempDir())
	r.baseEnv = append(os.Environ(), "BANG_TEST=1")
	return r
}

// shQuote quotes s for bash, including embedded single quotes.
func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// canonical resolves symlinks: bash may report either the logical path
// it was given or the physical one, and t.TempDir is a symlink on macOS.
func canonical(t *testing.T, dir string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(dir)
	require.NoError(t, err)
	return resolved
}

func TestRunOutputAndExitCode(t *testing.T) {
	t.Parallel()

	r := newTestRunner(t)
	res, err := r.Run(t.Context(), "s1", "echo hi; exit 3", nil)
	require.NoError(t, err)
	require.Equal(t, "hi\n", res.Output)
	require.Equal(t, 3, res.ExitCode)
}

func TestRunExitCodeThroughTrailer(t *testing.T) {
	t.Parallel()

	r := newTestRunner(t)
	res, err := r.Run(t.Context(), "s1", "printf x; false", nil)
	require.NoError(t, err)
	require.Equal(t, "x", res.Output)
	require.Equal(t, 1, res.ExitCode, "trailer must preserve the command status")
}

func TestRunStderrMerged(t *testing.T) {
	t.Parallel()

	r := newTestRunner(t)
	res, err := r.Run(t.Context(), "s1", "echo out; echo err 1>&2", nil)
	require.NoError(t, err)
	require.Contains(t, res.Output, "out")
	require.Contains(t, res.Output, "err")
}

func TestRunStreamsOutput(t *testing.T) {
	t.Parallel()

	r := newTestRunner(t)
	chunks := make(chan string, 16)
	done := make(chan Result, 1)
	go func() {
		res, err := r.Run(t.Context(), "s1", "printf start; sleep 1; printf end", func(s string) {
			chunks <- s
		})
		if err != nil {
			done <- Result{Output: "ERROR: " + err.Error()}
			return
		}
		done <- res
	}()

	select {
	case got := <-chunks:
		require.Contains(t, got, "start", "first chunk should arrive before the command finishes")
	case <-time.After(700 * time.Millisecond):
		t.Fatal("no output streamed while the command was still running")
	}

	select {
	case res := <-done:
		require.Contains(t, res.Output, "start")
		require.Contains(t, res.Output, "end")
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return")
	}
}

func TestRunCwdPersists(t *testing.T) {
	t.Parallel()

	r := newTestRunner(t)
	dir := t.TempDir()

	want := canonical(t, dir)

	res, err := r.Run(t.Context(), "s1", "cd "+shQuote(dir), nil)
	require.NoError(t, err)
	require.Equal(t, want, canonical(t, res.Dir))

	res, err = r.Run(t.Context(), "s1", "pwd", nil)
	require.NoError(t, err)
	require.Equal(t, want, canonical(t, strings.TrimSpace(res.Output)))
}

func TestRunCwdPersistsAcrossRunners(t *testing.T) {
	t.Parallel()

	dataDir := t.TempDir()
	dir := t.TempDir()

	first := New(dataDir)
	_, err := first.Run(t.Context(), "s1", "cd "+shQuote(dir), nil)
	require.NoError(t, err)

	second := New(dataDir)
	res, err := second.Run(t.Context(), "s1", "pwd", nil)
	require.NoError(t, err)
	require.Equal(t, canonical(t, dir), canonical(t, strings.TrimSpace(res.Output)))
}

func TestRunEnvPersists(t *testing.T) {
	t.Parallel()

	r := newTestRunner(t)
	_, err := r.Run(t.Context(), "s1", "export BANG_PERSISTED=yes", nil)
	require.NoError(t, err)

	res, err := r.Run(t.Context(), "s1", `printf '%s' "$BANG_PERSISTED"`, nil)
	require.NoError(t, err)
	require.Equal(t, "yes", res.Output)
}

func TestRunSessionsAreIsolated(t *testing.T) {
	t.Parallel()

	r := newTestRunner(t)
	dir := t.TempDir()
	_, err := r.Run(t.Context(), "a", "cd "+shQuote(dir), nil)
	require.NoError(t, err)

	res, err := r.Run(t.Context(), "b", "pwd", nil)
	require.NoError(t, err)
	require.NotEqual(t, dir+"\n", res.Output)
}

func TestRunHostileEnvValueIsInert(t *testing.T) {
	t.Parallel()

	r := newTestRunner(t)
	marker := filepath.Join(t.TempDir(), "pwned")
	payload := "$(touch " + marker + ")"

	_, err := r.Run(t.Context(), "s1", "export BANG_EVIL="+shQuote(payload), nil)
	require.NoError(t, err)

	res, err := r.Run(t.Context(), "s1", `printf '%s' "$BANG_EVIL"`, nil)
	require.NoError(t, err)
	require.Equal(t, payload, res.Output, "value must round-trip as data")

	_, statErr := os.Stat(marker)
	require.True(t, os.IsNotExist(statErr), "value must never be evaluated")
}

func TestRunWeirdEnvValuesRoundTrip(t *testing.T) {
	t.Parallel()

	r := newTestRunner(t)
	value := "line1\nline2 \"double\" 'single' \\ back $dollar `tick` \t tab"

	_, err := r.Run(
		t.Context(),
		"s1",
		"export BANG_WEIRD="+shQuote(value)+`; printf '%s' "$BANG_WEIRD"`,
		nil,
	)
	require.NoError(t, err)

	res, err := r.Run(t.Context(), "s1", `printf '%s' "$BANG_WEIRD"`, nil)
	require.NoError(t, err)
	require.Equal(t, value, res.Output)
}

func TestRunStateFiltersShellOwnedVars(t *testing.T) {
	t.Parallel()

	r := newTestRunner(t)
	_, err := r.Run(t.Context(), "s1", "export BANG_KEPT=1", nil)
	require.NoError(t, err)

	st, ok := readState(r.statePath("s1"))
	require.True(t, ok)

	names := make(map[string]bool, len(st.env))
	for _, kv := range st.env {
		name, _, _ := strings.Cut(kv, "=")
		names[name] = true
	}
	require.True(t, names["BANG_KEPT"])
	require.True(t, names["PATH"], "PATH should persist")
	require.True(t, names["PWD"], "PWD is kept when it names the persisted directory")
	for _, banned := range []string{"SHLVL", "_", stateEnvKey} {
		require.False(t, names[banned], "%s must not be persisted", banned)
	}
}

// A logical working directory survives the next command: the shell sees the
// path the user typed, not the symlink target.
func TestRunCwdPersistsLogicalPath(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	real := filepath.Join(root, "real")
	link := filepath.Join(root, "link")
	require.NoError(t, os.Mkdir(real, 0o755))
	require.NoError(t, os.Symlink(real, link))

	r := newTestRunner(t)
	_, err := r.Run(t.Context(), "s1", "cd "+shQuote(link), nil)
	require.NoError(t, err)

	res, err := r.Run(t.Context(), "s1", "pwd", nil)
	require.NoError(t, err)
	require.Equal(t, link+"\n", res.Output)
}

func TestRunOutputCap(t *testing.T) {
	t.Parallel()

	r := newTestRunner(t)
	var streamed int
	res, err := r.Run(t.Context(), "s1", "yes x | head -c 2097152", func(s string) {
		streamed += len(s)
	})
	require.NoError(t, err)
	require.True(t, res.Truncated)
	require.LessOrEqual(t, len(res.Output), MaxOutputBytes+len(truncationMarker))
	require.Contains(t, res.Output, "[... output truncated at 1 MiB]")
	require.Greater(t, streamed, MaxOutputBytes, "streaming is not capped, only retention")
}

func TestRunExitCommandSkipsState(t *testing.T) {
	t.Parallel()

	r := newTestRunner(t)
	dir := t.TempDir()

	before, err := os.Getwd()
	require.NoError(t, err)

	res, err := r.Run(t.Context(), "s1", "cd "+shQuote(dir)+"; exit 0", nil)
	require.NoError(t, err)
	require.Equal(t, before, res.Dir, "exit skips the state trailer")

	res, err = r.Run(t.Context(), "s1", "pwd", nil)
	require.NoError(t, err)
	require.NotEqual(t, dir+"\n", res.Output)
}

func TestRunStateSurvivesKilledShell(t *testing.T) {
	t.Parallel()

	r := newTestRunner(t)
	dir := t.TempDir()

	_, err := r.Run(t.Context(), "s1", "cd "+shQuote(dir), nil)
	require.NoError(t, err)

	res, err := r.Run(t.Context(), "s1", "kill -9 $$", nil)
	require.NoError(t, err)
	require.Equal(t, -1, res.ExitCode)

	res, err = r.Run(t.Context(), "s1", "pwd", nil)
	require.NoError(t, err)
	require.Equal(t, canonical(t, dir), canonical(t, strings.TrimSpace(res.Output)), "state from before the kill must survive")
}

func TestRunEmptyCommand(t *testing.T) {
	t.Parallel()

	r := newTestRunner(t)
	res, err := r.Run(t.Context(), "s1", "", nil)
	require.NoError(t, err)
	require.Empty(t, res.Output)
	require.Equal(t, 0, res.ExitCode)
}

func TestStatePathStaysInsideDataDir(t *testing.T) {
	t.Parallel()

	r := newTestRunner(t)
	for _, sessionID := range []string{"", "../../etc/passwd", "/abs", "a b/c"} {
		p := r.statePath(sessionID)
		rel, err := filepath.Rel(filepath.Join(r.dataDir, "shell-state"), p)
		require.NoError(t, err)
		require.False(t, strings.HasPrefix(rel, ".."), "session %q escaped data dir", sessionID)
	}
}
