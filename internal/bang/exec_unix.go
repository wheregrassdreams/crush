//go:build !windows

package bang

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

// stateTrailer runs after the user's command in the same shell and dumps
// the working directory plus every exported variable. Only shell
// builtins are used, so it keeps working when the command changed PATH.
// The final `exit` preserves the command's status; commands that exit
// the shell themselves (`exit`, `exec`) skip it, which is documented
// behaviour.
const stateTrailer = `
__crush_bang_status=$?
{ printf 'cwd\0%s\0env\0' "$PWD"; export -p; printf '\0end\0'; } > "$CRUSH_BANG_STATE" 2>/dev/null
exit $__crush_bang_status`

// newShellCommand builds a non-interactive bash for command. The child
// gets its own process group so cancellation kills everything it spawned,
// not just the shell.
func newShellCommand(ctx context.Context, command, _ string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "bash", "-c", command+stateTrailer)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = 2 * time.Second
	return cmd
}

// readState parses a state file written by stateTrailer. The format is a
// NUL-separated header followed by bash's `export -p` output:
//
//	cwd\0<dir>\0env\0<export -p output>\0end\0
//
// The end sentinel makes a partial write detectable. Values are decoded,
// never evaluated: a value that looks like shell code is inert data.
func readState(path string) (state, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return state{}, false
	}
	fields := strings.Split(string(data), "\x00")
	last := len(fields) - 1
	for last >= 0 && fields[last] == "" {
		last--
	}
	if last < 4 || fields[0] != "cwd" || fields[2] != "env" || fields[last] != "end" {
		return state{}, false
	}

	st := state{}
	if dir := fields[1]; filepath.IsAbs(dir) {
		st.dir = dir
	}

	// export -p is line oriented; bash escapes control characters with
	// $'...', so values never contain a literal newline here.
	blob := strings.Join(fields[3:last], "\x00")
	total := 0
	for _, line := range strings.Split(blob, "\n") {
		name, value, ok := parseExportLine(line)
		if !ok {
			continue
		}
		if name == "PWD" {
			// Keep the logical working directory: bash re-derives PWD
			// from getcwd when it is absent, which resolves symlinks, so
			// `cd /tmp` followed by `pwd` would print /private/tmp on
			// macOS. Only a PWD naming the persisted directory is kept;
			// bash ignores it if it does not match the real cwd.
			if value != st.dir {
				continue
			}
		} else if filteredEnvName(name) {
			continue
		}
		entry := name + "=" + value
		if len(st.env) >= MaxStateVars || total+len(entry) > MaxStateBytes {
			continue
		}
		st.env = append(st.env, entry)
		total += len(entry)
	}
	if len(st.env) == 0 {
		return state{}, false
	}
	slices.Sort(st.env)
	return st, true
}

// parseExportLine decodes one `declare -x NAME=value` line from
// `export -p`. Lines for arrays, functions and unset exports are
// rejected.
func parseExportLine(line string) (name, value string, ok bool) {
	const prefix = "declare -x "
	line = strings.TrimSuffix(line, "\r")
	if !strings.HasPrefix(line, prefix) {
		return "", "", false
	}
	name, raw, found := strings.Cut(strings.TrimPrefix(line, prefix), "=")
	if !found || !validEnvName(name) {
		return "", "", false
	}
	decoded, err := decodeExportValue(raw)
	if err != nil || strings.IndexByte(decoded, 0) >= 0 {
		// A NUL cannot be passed to a child process; reject it rather
		// than failing the next exec.
		return "", "", false
	}
	return name, decoded, true
}

// decodeExportValue decodes the right-hand side of an export line. Bash
// uses plain double quotes for printable values and ANSI-C quoting
// ($'...') when the value contains control characters or a single quote
// needs escaping.
func decodeExportValue(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	if raw[0] == '"' {
		if len(raw) < 2 || raw[len(raw)-1] != '"' {
			return "", errors.New("unterminated double quote")
		}
		return decodeDoubleQuoted(raw[1 : len(raw)-1])
	}
	if strings.HasPrefix(raw, "$'") {
		if len(raw) < 3 || raw[len(raw)-1] != '\'' {
			return "", errors.New("unterminated ANSI-C quote")
		}
		return decodeANSI(raw[2 : len(raw)-1])
	}
	return raw, nil
}

// decodeDoubleQuoted undoes the escapes bash applies inside double
// quotes: \" \\ \$ and \`. Unknown escapes keep their backslash, which is
// what bash itself does.
func decodeDoubleQuoted(s string) (string, error) {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != '\\' || i+1 >= len(s) {
			b.WriteByte(c)
			continue
		}
		next := s[i+1]
		switch next {
		case '"', '\\', '$', '`':
			b.WriteByte(next)
			i++
		default:
			b.WriteByte(c)
		}
	}
	return b.String(), nil
}

// decodeANSI decodes bash's $'...' quoting. It handles the escape set
// bash itself emits when printing exported values, including octal byte
// escapes and \u/\U code points.
func decodeANSI(s string) (string, error) {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != '\\' {
			out = append(out, c)
			continue
		}
		i++
		if i >= len(s) {
			return "", errors.New("trailing backslash")
		}
		switch s[i] {
		case 'a':
			out = append(out, '\a')
		case 'b':
			out = append(out, '\b')
		case 'e', 'E':
			out = append(out, 0x1b)
		case 'f':
			out = append(out, '\f')
		case 'n':
			out = append(out, '\n')
		case 'r':
			out = append(out, '\r')
		case 't':
			out = append(out, '\t')
		case 'v':
			out = append(out, '\v')
		case '\\', '\'', '"', '?':
			out = append(out, s[i])
		case 'c':
			if i+1 >= len(s) {
				return "", errors.New("truncated \\c escape")
			}
			i++
			out = append(out, s[i]&0x1f)
		case 'x', 'u', 'U':
			esc := s[i]
			maxDigits := 2
			switch esc {
			case 'u':
				maxDigits = 4
			case 'U':
				maxDigits = 8
			}
			r, n, err := decodeHexRune(s[i+1:], maxDigits)
			if err != nil {
				return "", err
			}
			i += n
			if esc == 'x' {
				out = append(out, byte(r))
			} else {
				out = utf8.AppendRune(out, r)
			}
		case '0', '1', '2', '3', '4', '5', '6', '7':
			j := i
			for j < len(s) && j < i+3 && s[j] >= '0' && s[j] <= '7' {
				j++
			}
			v, err := strconv.ParseUint(s[i:j], 8, 8)
			if err != nil {
				return "", err
			}
			out = append(out, byte(v))
			i = j - 1
		default:
			return "", fmt.Errorf("unsupported escape \\%c", s[i])
		}
	}
	return string(out), nil
}

// decodeHexRune reads between one and maxDigits hex digits and returns
// the value and how many digits were consumed.
func decodeHexRune(s string, maxDigits int) (rune, int, error) {
	n := 0
	for n < len(s) && n < maxDigits && isHex(s[n]) {
		n++
	}
	if n == 0 {
		return 0, 0, errors.New("missing hex digits")
	}
	v, err := strconv.ParseUint(s[:n], 16, 32)
	if err != nil {
		return 0, 0, err
	}
	return rune(v), n, nil
}

func isHex(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}
