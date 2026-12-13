//go:build windows

package bang

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// newShellCommand builds a non-interactive cmd.exe for command. Windows
// has no POSIX-style exported environment to carry across shells, so only
// the working directory persists; the trailer writes it to the state file
// named by CRUSH_BANG_STATE.
func newShellCommand(ctx context.Context, command, _ string) *exec.Cmd {
	// `cd` with no argument prints the current directory.
	script := command + "\r\ncd > \"%CRUSH_BANG_STATE%\""
	cmd := exec.CommandContext(ctx, "cmd.exe", "/C", script)
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return cmd.Process.Kill()
	}
	cmd.WaitDelay = 2 * time.Second
	return cmd
}

// readState parses the working directory written by the trailer. The
// environment is intentionally not persisted on Windows: cmd.exe does not
// have an `export` equivalent, so there is nothing portable to capture.
func readState(path string) (state, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return state{}, false
	}
	dir := strings.TrimSpace(string(data))
	if dir == "" || !filepath.IsAbs(dir) {
		return state{}, false
	}
	return state{dir: dir}, true
}
