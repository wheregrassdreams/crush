// Package envexpand expands the shell-style substitutions that Crush
// accepts inside configuration values.
//
// It is a small, self-contained duplicate of the value expansion that
// lives in internal/shell. That package is an mvdan.cc/sh interpreter
// with background jobs, jq/coreutils emulation, gpg and ssh support,
// none of which config expansion needs; keeping a copy here lets config
// resolution stop depending on the interpreter so the interpreter can be
// deleted without touching the resolver contract. Once internal/shell is
// gone this package becomes the single implementation.
//
// Supported constructs:
//
//   - $VAR and ${VAR}.
//   - ${VAR:-default}, ${VAR:+alt}, ${VAR:?message}.
//   - $(command) with full quoting and nesting, run by mvdan.cc/sh's
//     interpreter (builtins plus external commands).
//   - Quoted strings and backslash escapes. Quote characters are kept
//     verbatim and do not suppress expansion, because the value is
//     expanded as a document rather than as a command word; this matches
//     internal/shell.ExpandValue.
//
// Divergences from internal/shell.ExpandValue are deliberate and small:
// there is no global nounset escape hatch (callers use ${VAR:?msg}), and
// $(...) runs without the Turtle coreutils middleware or the block
// functions that the agent shell injects. Neither affects configuration
// values.
package envexpand

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/interp"
	"mvdan.cc/sh/v3/syntax"
)

// maxInnerStderrBytes bounds how much stderr from a failing $(...) is
// surfaced in the returned error, to avoid leaking a secret that happened
// to be embedded in a failing inner command.
const maxInnerStderrBytes = 512

// ExpandValue expands shell-style substitutions in a single config value.
// Command substitutions run in the process working directory.
//
// The returned string is exactly one value: there is no field splitting,
// no globbing, and no pathname generation. Unset variables expand to the
// empty string, matching bash; use ${VAR:?message} to require a value.
// Command-substitution failures are hard errors that wrap the inner
// command's exit status and a bounded prefix of its stderr.
func ExpandValue(ctx context.Context, value string, env []string) (string, error) {
	return ExpandValueInDir(ctx, value, "", env)
}

// ExpandValueInDir is ExpandValue with $(...) command substitution run in
// dir instead of the process working directory. An empty dir means the
// process working directory.
func ExpandValueInDir(ctx context.Context, value, dir string, env []string) (string, error) {
	// Fast path: a value with no shell metacharacters expands to itself.
	// Parsing and running it through the interpreter would produce the
	// same string at significant cost. Most config values (literal API
	// keys, fixed URLs) hit this path, which matters because expansion
	// runs over every provider/MCP value on each config reload.
	if !strings.ContainsAny(value, "$`\\'\"") {
		return value, nil
	}

	// Parse the value as a here-doc style word: no word splitting, no
	// globbing, but full support for $VAR, ${VAR...}, $(...), and
	// quoted/escaped strings.
	word, err := syntax.NewParser().Document(strings.NewReader(value))
	if err != nil {
		return "", fmt.Errorf("parse: %w", err)
	}

	cwd := dir
	var stderrBuf bytes.Buffer
	cfg := &expand.Config{
		Env: expand.ListEnviron(env...),
		CmdSubst: func(w io.Writer, cs *syntax.CmdSubst) error {
			if cwd == "" {
				cwd, _ = os.Getwd()
			}
			stderrBuf.Reset()
			runner, rerr := interp.New(
				interp.StdIO(nil, w, &stderrBuf),
				interp.Env(expand.ListEnviron(env...)),
				interp.Dir(cwd),
			)
			if rerr != nil {
				return rerr
			}
			if rerr := runner.Run(ctx, &syntax.File{Stmts: cs.Stmts}); rerr != nil {
				return wrapCmdSubstErr(rerr, stderrBuf.Bytes())
			}
			return nil
		},
		// ReadDir / ReadDir2 left nil: globbing is disabled.
	}

	return expand.Document(cfg, word)
}

// wrapCmdSubstErr attaches a bounded prefix of the inner command's stderr
// to the original error, if any.
func wrapCmdSubstErr(err error, stderrBytes []byte) error {
	msg := sanitizeStderr(stderrBytes)
	if msg == "" {
		return err
	}
	return fmt.Errorf("%w: %s", err, msg)
}

// sanitizeStderr trims, bounds, and scrubs non-printable bytes from the
// stderr of a failing command so the result is safe to include in an
// error message shown to the user.
func sanitizeStderr(b []byte) string {
	b = bytes.TrimRight(b, "\n")
	if len(b) > maxInnerStderrBytes {
		b = b[:maxInnerStderrBytes]
	}
	out := make([]byte, len(b))
	for i, c := range b {
		if c == '\t' || c == '\n' || (c >= 0x20 && c < 0x7f) {
			out[i] = c
		} else {
			out[i] = '?'
		}
	}
	return string(out)
}
