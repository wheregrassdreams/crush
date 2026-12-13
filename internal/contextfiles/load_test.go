package contextfiles

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"text/template"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

// upstreamBlock is the context block from the old coder.md.tpl, verbatim.
// Load must render exactly this for files that fit the size caps.
const upstreamBlock = `{{if .ContextFiles}}
# Project-Specific Context
Make sure to follow the instructions in the context below.
<project_context>
{{range .ContextFiles}}
<file path="{{.Path}}">
{{.Content}}
</file>
{{end}}
</project_context>
{{end}}
{{if .GlobalContextFiles}}

# User context
The following is personal content added by the user that they'd like you to follow no matter what project you're working in.
<user_preferences>
{{range .GlobalContextFiles}}
<file path="{{.Path}}">
{{.Content}}
</file>
{{end}}
</user_preferences>
{{end}}
`

func renderUpstream(t *testing.T, data promptData) string {
	t.Helper()
	tmpl := template.Must(template.New("upstream").Parse(upstreamBlock))
	var sb strings.Builder
	require.NoError(t, tmpl.Execute(&sb, data))
	return sb.String()
}

func write(t *testing.T, path, content string) string {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
	return path
}

func TestLoadReproducesTemplate(t *testing.T) {
	t.Parallel()

	cwd := t.TempDir()
	projectPath := write(t, filepath.Join(cwd, "AGENTS.md"), "project rules\n")
	globalDir := t.TempDir()
	globalPath := write(t, filepath.Join(globalDir, "CRUSH.md"), "user preferences\n")

	block, files := Load(cwd, []string{globalDir})
	require.Equal(t, []string{projectPath, globalPath}, files)
	require.Equal(t, renderUpstream(t, promptData{
		ContextFiles:       []File{{Path: projectPath, Content: "project rules\n"}},
		GlobalContextFiles: []File{{Path: globalPath, Content: "user preferences\n"}},
	}), block)

	// Project only.
	block, files = Load(cwd, nil)
	require.Equal(t, []string{projectPath}, files)
	require.Equal(t, renderUpstream(t, promptData{
		ContextFiles: []File{{Path: projectPath, Content: "project rules\n"}},
	}), block)

	// Global only.
	block, files = Load(t.TempDir(), []string{globalPath})
	require.Equal(t, []string{globalPath}, files)
	require.Equal(t, renderUpstream(t, promptData{
		GlobalContextFiles: []File{{Path: globalPath, Content: "user preferences\n"}},
	}), block)
}

func TestLoadSectionHeaders(t *testing.T) {
	t.Parallel()

	cwd := t.TempDir()
	write(t, filepath.Join(cwd, "CLAUDE.md"), "a")
	globalDir := t.TempDir()
	write(t, filepath.Join(globalDir, "AGENTS.md"), "b")

	block, _ := Load(cwd, []string{globalDir})
	require.Contains(t, block, "# Project-Specific Context\n")
	require.Contains(t, block, "Make sure to follow the instructions in the context below.\n")
	require.Contains(t, block, "<project_context>\n")
	require.Contains(t, block, "# User context\n")
	require.Contains(t, block, "<user_preferences>\n")
}

func TestLoadDefaultPathsAndLocalVariants(t *testing.T) {
	t.Parallel()

	cwd := t.TempDir()
	var want []string
	for _, name := range []string{
		"AGENTS.md",
		"CRUSH.local.md",
		"CLAUDE.md",
		"CLAUDE.local.md",
		"GEMINI.md",
		"AGENTS.local.md",
		"GEMINI.local.md",
		".cursorrules",
		".github/copilot-instructions.md",
	} {
		want = append(want, write(t, filepath.Join(cwd, name), name+"\n"))
	}

	block, files := Load(cwd, nil)
	require.ElementsMatch(t, want, files)
	for _, path := range want {
		require.Contains(t, block, `<file path="`+path+`">`)
	}
}

func TestLoadCursorRulesDirectory(t *testing.T) {
	t.Parallel()

	cwd := t.TempDir()
	write(t, filepath.Join(cwd, ".cursor", "rules", "b.mdc"), "b")
	write(t, filepath.Join(cwd, ".cursor", "rules", "a.mdc"), "a")
	write(t, filepath.Join(cwd, ".cursor", "rules", "nested", "c.mdc"), "c")

	_, files := Load(cwd, nil)
	require.Equal(t, []string{
		filepath.Join(cwd, ".cursor", "rules", "a.mdc"),
		filepath.Join(cwd, ".cursor", "rules", "b.mdc"),
		filepath.Join(cwd, ".cursor", "rules", "nested", "c.mdc"),
	}, files)
}

func TestLoadDeduplicatesCaseVariants(t *testing.T) {
	t.Parallel()

	cwd := t.TempDir()
	path := write(t, filepath.Join(cwd, "AGENTS.md"), "only once\n")

	block, files := Load(cwd, nil)
	require.Equal(t, []string{path}, files)
	require.Equal(t, 1, strings.Count(block, "<file path="))
}

func TestLoadGlobalDirectoryIsNotRecursive(t *testing.T) {
	t.Parallel()

	globalDir := t.TempDir()
	direct := write(t, filepath.Join(globalDir, "CRUSH.md"), "direct")
	write(t, filepath.Join(globalDir, "nested", "AGENTS.md"), "nested")

	_, files := Load(t.TempDir(), []string{globalDir})
	require.Equal(t, []string{direct}, files)
}

func TestLoadGlobalExplicitFile(t *testing.T) {
	t.Parallel()

	globalFile := write(t, filepath.Join(t.TempDir(), "notes.md"), "explicit")
	_, files := Load(t.TempDir(), []string{globalFile})
	require.Equal(t, []string{globalFile}, files)
}

func TestLoadExpandsHomeAndEnv(t *testing.T) {
	// Not parallel: t.Setenv mutates the process environment.
	home := t.TempDir()
	t.Setenv("HOME", home)
	homeFile := write(t, filepath.Join(home, "AGENTS.md"), "home")

	_, files := Load(t.TempDir(), []string{"~"})
	require.Equal(t, []string{homeFile}, files)

	envDir := t.TempDir()
	t.Setenv("V6_CONTEXT_DIR", envDir)
	envFile := write(t, filepath.Join(envDir, "CRUSH.md"), "env")
	_, files = Load(t.TempDir(), []string{"$V6_CONTEXT_DIR"})
	require.Equal(t, []string{envFile}, files)
}

func TestLoadMissingPaths(t *testing.T) {
	t.Parallel()

	block, files := Load(filepath.Join(t.TempDir(), "missing"), []string{"/definitely/not/here"})
	require.Empty(t, block)
	require.Empty(t, files)
}

func TestLoadSkipsBrokenSymlink(t *testing.T) {
	t.Parallel()

	cwd := t.TempDir()
	require.NoError(t, os.Symlink(filepath.Join(cwd, "nope.md"), filepath.Join(cwd, "AGENTS.md")))

	block, files := Load(cwd, nil)
	require.Empty(t, block)
	require.Empty(t, files)
}

func TestLoadTruncatesLargeFile(t *testing.T) {
	t.Parallel()

	cwd := t.TempDir()
	write(t, filepath.Join(cwd, "AGENTS.md"), strings.Repeat("a", MaxFileBytes*2))

	block, files := Load(cwd, nil)
	require.Len(t, files, 1)
	content := firstFileContent(t, block)
	require.True(t, strings.HasPrefix(content, strings.Repeat("a", MaxFileBytes)))
	require.True(t, strings.HasSuffix(content, "[... truncated by Crush at 32768 bytes]"))
}

func TestLoadTruncatesOnUTF8Boundary(t *testing.T) {
	t.Parallel()

	cwd := t.TempDir()
	write(t, filepath.Join(cwd, "AGENTS.md"), strings.Repeat("é", MaxFileBytes))

	block, _ := Load(cwd, nil)
	require.True(t, utf8.ValidString(block), "truncation must not split a rune")
	require.Contains(t, block, "[... truncated by Crush at 32768 bytes]")
}

func TestLoadTotalCap(t *testing.T) {
	t.Parallel()

	cwd := t.TempDir()
	names := []string{"AGENTS.md", "CLAUDE.md", "CRUSH.md", "GEMINI.md", ".cursorrules"}
	for _, name := range names {
		write(t, filepath.Join(cwd, name), strings.Repeat("x", MaxFileBytes))
	}

	block, files := Load(cwd, nil)
	require.Len(t, files, MaxTotalBytes/MaxFileBytes)
	require.Contains(t, block, "[... 1 more files omitted]")
	require.NotContains(t, block, "GEMINI.md")

	// Four full files fit exactly; the fifth is dropped.
	contents := fileContents(t, block)
	require.Len(t, contents, MaxTotalBytes/MaxFileBytes)
	total := 0
	for _, content := range contents {
		require.Equal(t, MaxFileBytes, len(content))
		total += len(content)
	}
	require.Equal(t, MaxTotalBytes, total)
}

func TestLoadIsDeterministic(t *testing.T) {
	t.Parallel()

	cwd := t.TempDir()
	for _, name := range []string{"AGENTS.md", "CRUSH.md", "GEMINI.md"} {
		write(t, filepath.Join(cwd, name), name)
	}
	globalDir := t.TempDir()
	write(t, filepath.Join(globalDir, "CLAUDE.md"), "global")

	block1, files1 := Load(cwd, []string{globalDir})
	block2, files2 := Load(cwd, []string{globalDir})
	require.Equal(t, block1, block2)
	require.Equal(t, files1, files2)
}

func TestLoadOrderFollowsSortedDefaults(t *testing.T) {
	t.Parallel()

	cwd := t.TempDir()
	var want []string
	seen := make(map[string]bool)
	for _, name := range defaultContextPaths {
		if strings.ContainsAny(name, `/\`) {
			continue
		}
		path := write(t, filepath.Join(cwd, name), name)
		key := strings.ToLower(path)
		if seen[key] {
			continue
		}
		seen[key] = true
		want = append(want, path)
	}

	_, files := Load(cwd, nil)
	// Case variants collapse onto the first sorted path, so the expected
	// order is the first occurrence in the sorted default list.
	require.Equal(t, want, files)
}

// firstFileContent returns the content of the first <file> element.
func firstFileContent(t *testing.T, block string) string {
	t.Helper()
	contents := fileContents(t, block)
	require.NotEmpty(t, contents)
	return contents[0]
}

// fileContents extracts the content of every <file> element in block.
func fileContents(t *testing.T, block string) []string {
	t.Helper()
	var out []string
	rest := block
	for {
		start := strings.Index(rest, "<file path=\"")
		if start < 0 {
			return out
		}
		rest = rest[start:]
		open := strings.Index(rest, ">\n")
		require.GreaterOrEqual(t, open, 0)
		rest = rest[open+2:]
		end := strings.Index(rest, "\n</file>")
		require.GreaterOrEqual(t, end, 0)
		out = append(out, rest[:end])
		rest = rest[end+len("\n</file>"):]
	}
}

// User options.context_paths are searched like project files and merged
// after the defaults.
func TestLoadExtraContextPaths(t *testing.T) {
	t.Parallel()

	cwd := t.TempDir()
	agents := write(t, filepath.Join(cwd, "AGENTS.md"), "project rules\n")
	extra := write(t, filepath.Join(cwd, "docs", "style.md"), "style rules\n")

	block, files := Load(cwd, nil, "docs/style.md")
	require.Equal(t, []string{agents, extra}, files)
	require.Contains(t, block, "style rules")
	require.Len(t, fileContents(t, block), 2)
}

// options.context_paths carries the defaults too, because config prepends
// them; passing them back must not duplicate anything.
func TestLoadExtraContextPathsDeduplicatesDefaults(t *testing.T) {
	t.Parallel()

	cwd := t.TempDir()
	agents := write(t, filepath.Join(cwd, "AGENTS.md"), "project rules\n")

	block, files := Load(cwd, nil, "AGENTS.md", "CRUSH.md")
	require.Equal(t, []string{agents}, files)
	require.Len(t, fileContents(t, block), 1)
}
