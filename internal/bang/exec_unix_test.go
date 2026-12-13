//go:build !windows

package bang

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRunCancelKillsProcessGroup(t *testing.T) {
	t.Parallel()

	r := newTestRunner(t)
	pidFile := filepath.Join(t.TempDir(), "pid")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		_, err := r.Run(ctx, "s1", "echo $$ > "+shQuote(pidFile)+"; sleep 30", nil)
		done <- err
	}()

	pid := waitForPid(t, pidFile)
	cancel()

	select {
	case err := <-done:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after cancellation")
	}

	// The shell and anything it started share the process group, so the
	// group kill must reap the shell too (Run has already waited on it).
	require.Eventually(t, func() bool {
		return syscall.Kill(pid, 0) == syscall.ESRCH
	}, 2*time.Second, 25*time.Millisecond, "shell process %d still alive", pid)
}

func TestRunCancelBeforeStart(t *testing.T) {
	t.Parallel()

	r := newTestRunner(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := r.Run(ctx, "s1", "sleep 30", nil)
	require.ErrorIs(t, err, context.Canceled)
}

func TestRunCommandNotFound(t *testing.T) {
	t.Parallel()

	r := newTestRunner(t)
	res, err := r.Run(t.Context(), "s1", "definitely-not-a-command-xyz", nil)
	require.NoError(t, err)
	require.Equal(t, 127, res.ExitCode)
	require.Contains(t, res.Output, "command not found")
}

func waitForPid(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(path); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && pid > 0 {
				return pid
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", path)
	return 0
}

func TestParseExportLine(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		line      string
		wantName  string
		wantValue string
		wantOK    bool
	}{
		{
			name:      "plain double quoted",
			line:      `declare -x FOO="bar"`,
			wantName:  "FOO",
			wantValue: "bar",
			wantOK:    true,
		},
		{
			name:      "empty value",
			line:      `declare -x FOO=""`,
			wantName:  "FOO",
			wantValue: "",
			wantOK:    true,
		},
		{
			name:      "escaped double quote and dollar",
			line:      `declare -x FOO="a\"b\$c\` + "`" + `d\\e"`,
			wantName:  "FOO",
			wantValue: "a\"b$c`d\\e",
			wantOK:    true,
		},
		{
			name:      "ansi c newline",
			line:      `declare -x FOO=$'a\nb'`,
			wantName:  "FOO",
			wantValue: "a\nb",
			wantOK:    true,
		},
		{
			name:      "ansi c octal",
			line:      `declare -x FOO=$'a\001b'`,
			wantName:  "FOO",
			wantValue: "a\x01b",
			wantOK:    true,
		},
		{
			name:      "ansi c quote",
			line:      `declare -x FOO=$'a\'b'`,
			wantName:  "FOO",
			wantValue: "a'b",
			wantOK:    true,
		},
		{
			name:     "unset export rejected",
			line:     `declare -x FOO`,
			wantName: "",
			wantOK:   false,
		},
		{
			name:     "array rejected",
			line:     `declare -ax FOO=([0]="a")`,
			wantName: "",
			wantOK:   false,
		},
		{
			name:     "function rejected",
			line:     `declare -fx foo`,
			wantName: "",
			wantOK:   false,
		},
		{
			name:     "invalid name rejected",
			line:     `declare -x 1BAD="x"`,
			wantName: "",
			wantOK:   false,
		},
		{
			name:     "nul byte rejected",
			line:     `declare -x FOO=$'a\0b'`,
			wantName: "",
			wantOK:   false,
		},
		{
			name:     "garbage rejected",
			line:     `not an export`,
			wantName: "",
			wantOK:   false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			name, value, ok := parseExportLine(tc.line)
			require.Equal(t, tc.wantOK, ok)
			if !tc.wantOK {
				return
			}
			require.Equal(t, tc.wantName, name)
			require.Equal(t, tc.wantValue, value)
		})
	}
}

func TestDecodeANSI(t *testing.T) {
	t.Parallel()

	tests := []struct {
		in   string
		want string
	}{
		{`plain`, "plain"},
		{`a\nb`, "a\nb"},
		{`a\tb`, "a\tb"},
		{`a\\b`, `a\b`},
		{`a\'b`, "a'b"},
		{`a\"b`, "a\"b"},
		{`a\x41b`, "aAb"},
		{`a\101b`, "aAb"},
		{`h\u00e9`, "h\u00e9"},
	}
	for _, tc := range tests {
		got, err := decodeANSI(tc.in)
		require.NoError(t, err)
		require.Equal(t, tc.want, got)
	}

	_, err := decodeANSI(`trailing\`)
	require.Error(t, err)

	_, err = decodeANSI(`bad\q`)
	require.Error(t, err)
}

func TestDecodeExportValueRejectsMalformedQuotes(t *testing.T) {
	t.Parallel()

	_, err := decodeExportValue(`"unterminated`)
	require.Error(t, err)

	_, err = decodeExportValue(`$'unterminated`)
	require.Error(t, err)
}

func TestReadStateRejectsPartialWrites(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	write := func(content string) string {
		path := filepath.Join(dir, "state")
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
		return path
	}

	_, ok := readState(write("cwd\x00/tmp\x00env\x00declare -x A=\"1\"\n"))
	require.False(t, ok, "missing end sentinel")

	_, ok = readState(write("cwd\x00/tmp\x00env\x00"))
	require.False(t, ok, "missing end sentinel")

	_, ok = readState(write("cwd\x00/tmp\x00env\x00declare -x A=\"1\"\n\x00end\x00"))
	require.True(t, ok)

	st, ok := readState(write("cwd\x00relative/path\x00env\x00declare -x A=\"1\"\n\x00end\x00"))
	require.True(t, ok)
	require.Empty(t, st.dir, "relative cwd must be dropped")

	st, ok = readState(write("cwd\x00/tmp\x00env\x00declare -x PWD=\"/tmp\"\ndeclare -x KEPT=\"1\"\n\x00end\x00"))
	require.True(t, ok)
	require.Equal(t, []string{"KEPT=1", "PWD=/tmp"}, st.env)
	require.Equal(t, "/tmp", st.dir)

	// A PWD that does not name the persisted directory is dropped rather
	// than handed to the next shell as a label for the wrong place.
	st, ok = readState(write("cwd\x00/tmp\x00env\x00declare -x PWD=\"/elsewhere\"\ndeclare -x KEPT=\"1\"\n\x00end\x00"))
	require.True(t, ok)
	require.Equal(t, []string{"KEPT=1"}, st.env)
}
