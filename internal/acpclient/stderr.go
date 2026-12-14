package acpclient

import (
	"io"
	"os"
	"strings"
	"sync"
)

const (
	// envACPAgentStderr overrides the default capture. Set it to "inherit" (or
	// "1"/"true") to pass the agent's stderr through to the terminal, which is
	// useful when debugging `crush acp connect`.
	envACPAgentStderr = "CRUSH_ACP_STDERR"

	maxAgentStderrLines   = 50
	maxAgentStderrLineLen = 2000
)

// passthroughAgentStderr reports whether the user explicitly asked for raw
// agent stderr on the terminal.
func passthroughAgentStderr() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(envACPAgentStderr))) {
	case "inherit", "passthrough", "1", "true":
		return true
	default:
		return false
	}
}

// stderrCapture keeps the last few lines of the agent's stderr and forwards
// them to an optional destination (a log file or, with the env override, the
// terminal). exec.Cmd copies stderr through Write, so a failing destination
// must never break the copy: write errors are ignored and the ring buffer
// always keeps the diagnostics.
type stderrCapture struct {
	mu      sync.Mutex
	dest    io.Writer
	max     int
	lines   []string
	partial string
}

func newStderrCapture(dest io.Writer, max int) *stderrCapture {
	if max <= 0 {
		max = maxAgentStderrLines
	}
	return &stderrCapture{dest: dest, max: max}
}

func (s *stderrCapture) Write(p []byte) (int, error) {
	if s == nil {
		return len(p), nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dest != nil {
		_, _ = s.dest.Write(p)
	}
	s.partial += string(p)
	for {
		idx := strings.IndexByte(s.partial, '\n')
		if idx < 0 {
			break
		}
		line := strings.TrimRight(s.partial[:idx], "\r")
		s.partial = s.partial[idx+1:]
		s.addLineLocked(line)
	}
	if len(s.partial) > maxAgentStderrLineLen {
		s.partial = s.partial[len(s.partial)-maxAgentStderrLineLen:]
	}
	return len(p), nil
}

func (s *stderrCapture) addLineLocked(line string) {
	line = strings.TrimRight(line, "\r")
	if strings.TrimSpace(line) == "" {
		return
	}
	if len(line) > maxAgentStderrLineLen {
		line = line[len(line)-maxAgentStderrLineLen:]
	}
	s.lines = append(s.lines, line)
	if len(s.lines) > s.max {
		s.lines = s.lines[len(s.lines)-s.max:]
	}
}

// Tail returns a copy of the buffered lines, including an unterminated last
// line that was still being written when the process exited.
func (s *stderrCapture) Tail() []string {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.lines)+1)
	out = append(out, s.lines...)
	if strings.TrimSpace(s.partial) != "" {
		line := strings.TrimRight(s.partial, "\r")
		if len(line) > maxAgentStderrLineLen {
			line = line[len(line)-maxAgentStderrLineLen:]
		}
		out = append(out, line)
	}
	if len(out) > s.max {
		out = out[len(out)-s.max:]
	}
	return out
}
