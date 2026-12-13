package envexpand

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestExpandValue(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		value string
		env   []string
		want  string
	}{
		{
			name:  "plain value round trips",
			value: "hello world",
			want:  "hello world",
		},
		{
			name:  "bare variable",
			value: "$FOO",
			env:   []string{"FOO=bar"},
			want:  "bar",
		},
		{
			name:  "braced variable embedded",
			value: "pre-${FOO}-post",
			env:   []string{"FOO=bar"},
			want:  "pre-bar-post",
		},
		{
			name:  "default on unset",
			value: "${MISSING:-fallback}",
			want:  "fallback",
		},
		{
			name:  "default on set keeps value",
			value: "${SET:-fallback}",
			env:   []string{"SET=used"},
			want:  "used",
		},
		{
			name:  "escaped dollar is literal",
			value: `\$FOO`,
			env:   []string{"FOO=bar"},
			want:  "$FOO",
		},
		{
			// The value is expanded as a document, not as a command word,
			// so quote characters are preserved verbatim and do not
			// suppress expansion. This matches internal/shell.
			name:  "quote characters are preserved",
			value: `'$FOO' "$FOO"`,
			env:   []string{"FOO=bar"},
			want:  `'bar' "bar"`,
		},
		{
			name:  "backslash escapes the dollar",
			value: `a\$FOO`,
			env:   []string{"FOO=bar"},
			want:  `a$FOO`,
		},
		{
			name:  "escaped backslash is literal",
			value: `a\\b`,
			want:  `a\b`,
		},
		{
			name:  "command substitution",
			value: "$(echo hi)",
			want:  "hi",
		},
		{
			name:  "command substitution preserves inner spaces",
			value: `$(printf '%s' 'a b')`,
			want:  "a b",
		},
		{
			name:  "command substitution strips trailing newlines only",
			value: `$(printf 'a\nb\n')`,
			want:  "a\nb",
		},
		{
			name:  "nested command substitution",
			value: "$(echo $(echo hi))",
			want:  "hi",
		},
		{
			name:  "environment reaches command substitution",
			value: `$(printf '%s' "$FOO")`,
			env:   []string{"FOO=bar"},
			want:  "bar",
		},
		{
			name:  "glob characters are not expanded",
			value: "*.go",
			want:  "*.go",
		},
		{
			name:  "tilde is not expanded",
			value: "~",
			want:  "~",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ExpandValue(t.Context(), tc.value, tc.env)
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
}

func TestExpandValue_UnknownVariables(t *testing.T) {
	t.Parallel()

	got, err := ExpandValue(t.Context(), "$MISSING", nil)
	require.NoError(t, err)
	require.Empty(t, got)

	got, err = ExpandValue(t.Context(), "a${MISSING}b", nil)
	require.NoError(t, err)
	require.Equal(t, "ab", got)

	// Unset variables inside $(...) behave the same way.
	got, err = ExpandValue(t.Context(), `$(printf '%s' "$MISSING")`, nil)
	require.NoError(t, err)
	require.Empty(t, got)
}

func TestExpandValue_RequiredVariable(t *testing.T) {
	t.Parallel()

	_, err := ExpandValue(t.Context(), "${REQUIRED:?must be set}", nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "must be set")

	got, err := ExpandValue(
		t.Context(),
		"${REQUIRED:?must be set}",
		[]string{"REQUIRED=ok"},
	)
	require.NoError(t, err)
	require.Equal(t, "ok", got)
}

func TestExpandValue_CommandSubstitutionFailure(t *testing.T) {
	t.Parallel()

	_, err := ExpandValue(t.Context(), "$(exit 7)", nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "exit status 7")

	// The inner command's stderr is surfaced but bounded.
	long := strings.Repeat("X", maxInnerStderrBytes*2)
	_, err = ExpandValue(
		t.Context(),
		`$(printf '`+long+`' 1>&2; exit 1)`,
		nil,
	)
	require.Error(t, err)
	require.Contains(t, err.Error(), "exit status 1")
	require.NotContains(
		t,
		err.Error(),
		strings.Repeat("X", maxInnerStderrBytes+1),
		"stderr should be bounded",
	)

	// Unbalanced syntax is a parse error, not a silent pass-through.
	_, err = ExpandValue(t.Context(), "$(", nil)
	require.Error(t, err)
}

func TestExpandValue_CommandSubstitutionTimeout(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()

	start := time.Now()
	// PATH is explicit: the expander uses exactly the environment the
	// caller passes, with no process-environment fallback.
	env := []string{"PATH=" + os.Getenv("PATH")}
	_, err := ExpandValue(ctx, "$(sleep 5)", env)
	elapsed := time.Since(start)

	require.Error(t, err)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Less(t, elapsed, 3*time.Second, "expander ignored the context deadline")
}

func TestExpandValueInDir(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	got, err := ExpandValueInDir(t.Context(), "$(pwd)", dir, nil)
	require.NoError(t, err)
	require.Equal(t, dir, got)
}

func TestSanitizeStderr(t *testing.T) {
	t.Parallel()

	require.Equal(t, "hi", sanitizeStderr([]byte("hi\n\n")))
	require.Equal(t, "a\tb\nc", sanitizeStderr([]byte("a\tb\nc")))
	require.Equal(t, "a?b", sanitizeStderr([]byte{'a', 0x01, 'b'}))
	require.Len(
		t,
		sanitizeStderr([]byte(strings.Repeat("x", maxInnerStderrBytes*2))),
		maxInnerStderrBytes,
	)
}
