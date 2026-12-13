// Package contextfiles loads the project and user instruction files that
// Crush reads from disk and sends to the ACP agent as an append-only
// system prompt.
//
// It reproduces the file discovery and formatting of the old agent prompt
// builder (internal/agent/prompt) and its coder.md.tpl template, with two
// differences that matter once the text travels over JSON-RPC on every
// session creation: a hard cap per file and a hard cap in total. The
// [Load] block is byte-for-byte identical to the template's output for
// files that fit the caps.
package contextfiles

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/template"
	"unicode/utf8"
)

const (
	// MaxFileBytes bounds how much of a single context file is sent.
	MaxFileBytes = 32 << 10

	// MaxTotalBytes bounds the combined size of all context files sent.
	MaxTotalBytes = 128 << 10
)

// defaultContextPaths mirrors config.defaultContextPaths, plus
// AGENTS.local.md and GEMINI.local.md: upstream only ships .local variants
// for CLAUDE and CRUSH, while the ACP frontend is specified to load the
// .local form of all four. It is copied rather than imported so this
// package stays independent of config, which keeps its dependencies
// (shell expansion, providers) out of the ACP frontend's prompt path.
var defaultContextPaths = sortedDefaultContextPaths()

// sortedDefaultContextPaths returns the defaults sorted the way config
// sorts Options.ContextPaths before the old prompt builder read them, so
// file order is deterministic and matches Crush's output.
func sortedDefaultContextPaths() []string {
	paths := []string{
		".github/copilot-instructions.md",
		".cursorrules",
		".cursor/rules/",
		"CLAUDE.md",
		"CLAUDE.local.md",
		"GEMINI.md",
		"gemini.md",
		"crush.md",
		"crush.local.md",
		"Crush.md",
		"Crush.local.md",
		"CRUSH.md",
		"CRUSH.local.md",
		"AGENTS.md",
		"agents.md",
		"Agents.md",
		"AGENTS.local.md",
		"GEMINI.local.md",
	}
	slices.Sort(paths)
	return paths
}

// File is one context file included in the block.
type File struct {
	Path    string
	Content string
}

// Load discovers context files under cwd and in globalDirs, and returns
// the system-prompt block plus the paths of every file it contains.
//
// cwd is searched for the default context paths, including directories
// like .cursor/rules/ which are walked in lexical order. extraPaths are
// searched the same way and appended after the defaults; callers pass user
// options.context_paths there, and duplicates of the defaults they usually
// carry are dropped. Each globalDirs entry may be a directory, searched
// non-recursively for the same file names, or an explicit file path. Paths
// are expanded for a leading ~ and, when they start with $, for environment
// variables; relative paths are resolved against cwd.
//
// Files are deduplicated case-insensitively by cleaned path, keep their
// discovery order, and are skipped when unreadable. Content is capped at
// [MaxFileBytes] per file and [MaxTotalBytes] overall; a truncated file
// ends with a marker, and files dropped by the total cap are replaced by
// a final "[... N more files omitted]" line inside their section.
//
// Block is empty when no files are found. Load never fails: a broken or
// missing file simply does not contribute.
func Load(cwd string, globalDirs []string, extraPaths ...string) (Block string, Files []string) {
	cwd = absPath(cwdOrDot(cwd))

	seen := make(map[string]bool)
	project := discoverPaths(cwd, defaultContextPaths, seen)
	if len(extraPaths) > 0 {
		project = append(project, discoverPaths(cwd, extraPaths, seen)...)
	}
	global := discoverGlobal(globalDirs, cwd, seen)

	entries := make([]entry, 0, len(project)+len(global))
	for _, p := range project {
		entries = append(entries, entry{path: p})
	}
	for _, p := range global {
		entries = append(entries, entry{path: p, global: true})
	}

	data := promptData{}
	remaining := MaxTotalBytes
	for i, e := range entries {
		content, ok, _ := readFile(e.path)
		if !ok {
			continue
		}
		if len(content) > remaining {
			// Omit this file and everything after it. The marker goes in
			// the section where the cap was hit.
			omitted := len(entries) - i
			if e.global {
				data.GlobalOmitted = omitted
			} else {
				data.ProjectOmitted = omitted
			}
			break
		}
		remaining -= len(content)
		file := File{Path: e.path, Content: content}
		if e.global {
			data.GlobalContextFiles = append(data.GlobalContextFiles, file)
		} else {
			data.ContextFiles = append(data.ContextFiles, file)
		}
	}

	if len(data.ContextFiles) == 0 && len(data.GlobalContextFiles) == 0 {
		return "", nil
	}

	var sb strings.Builder
	if err := blockTmpl.Execute(&sb, data); err != nil {
		// The template is a constant; this cannot happen.
		return "", nil
	}

	files := make([]string, 0, len(data.ContextFiles)+len(data.GlobalContextFiles))
	for _, f := range data.ContextFiles {
		files = append(files, f.Path)
	}
	for _, f := range data.GlobalContextFiles {
		files = append(files, f.Path)
	}
	return sb.String(), files
}

// entry is one discovered path, tagged with the section it belongs to.
type entry struct {
	path   string
	global bool
}

// promptData is the template's data model.
type promptData struct {
	ContextFiles       []File
	GlobalContextFiles []File
	ProjectOmitted     int
	GlobalOmitted      int
}

// discoverPaths resolves paths against cwd, in order. Directories are
// walked in lexical order; every regular file is included, matching the
// old prompt builder.
func discoverPaths(cwd string, paths []string, seen map[string]bool) []string {
	var out []string
	for _, rel := range paths {
		full := resolve(cwd, rel)
		info, err := os.Stat(full)
		if err != nil {
			continue
		}
		if !info.IsDir() {
			out = appendUnique(out, seen, full)
			continue
		}
		_ = filepath.WalkDir(full, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			out = appendUnique(out, seen, path)
			return nil
		})
	}
	return out
}

// discoverGlobal resolves each global entry: a directory contributes the
// default context file names found directly inside it, a file
// contributes itself.
func discoverGlobal(globalDirs []string, cwd string, seen map[string]bool) []string {
	var out []string
	for _, entry := range globalDirs {
		full := resolve(cwd, entry)
		info, err := os.Stat(full)
		if err != nil {
			continue
		}
		if !info.IsDir() {
			out = appendUnique(out, seen, full)
			continue
		}
		for _, name := range defaultContextPaths {
			if strings.ContainsAny(name, `/\`) {
				continue
			}
			candidate := filepath.Join(full, name)
			if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
				out = appendUnique(out, seen, candidate)
			}
		}
	}
	return out
}

// appendUnique adds path unless its case-insensitive cleaned form was
// already seen.
func appendUnique(out []string, seen map[string]bool, path string) []string {
	key := strings.ToLower(filepath.Clean(path))
	if seen[key] {
		return out
	}
	seen[key] = true
	return append(out, path)
}

// readFile reads at most MaxFileBytes from path. A larger file is cut on
// a UTF-8 boundary and tagged with a truncation marker.
func readFile(path string) (content string, ok, truncated bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", false, false
	}
	defer f.Close() //nolint:errcheck

	info, err := f.Stat()
	if err != nil || info.IsDir() {
		return "", false, false
	}

	data, err := io.ReadAll(io.LimitReader(f, MaxFileBytes+1))
	if err != nil {
		return "", false, false
	}
	if len(data) <= MaxFileBytes {
		return string(data), true, false
	}

	data = data[:MaxFileBytes]
	for len(data) > 0 && !utf8.Valid(data) {
		data = data[:len(data)-1]
	}
	content = string(data)
	if !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	content += fmt.Sprintf("[... truncated by Crush at %d bytes]", MaxFileBytes)
	return content, true, true
}

// resolve expands a config-supplied path and joins it to cwd when it is
// relative.
func resolve(cwd, p string) string {
	p = expandPath(p)
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(cwd, p)
}

// expandPath handles the two expansions the old ExpandPath performed: a
// leading ~ and, for values that start with $, environment variables.
func expandPath(p string) string {
	if p == "~" {
		if home, err := os.UserHomeDir(); err == nil {
			return home
		}
		return p
	}
	for _, prefix := range []string{"~/", `~\`} {
		if strings.HasPrefix(p, prefix) {
			if home, err := os.UserHomeDir(); err == nil {
				return filepath.Join(home, p[len(prefix):])
			}
			return p
		}
	}
	if strings.HasPrefix(p, "$") {
		return os.ExpandEnv(p)
	}
	return p
}

// absPath returns an absolute, cleaned path, falling back to the input.
func absPath(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return p
}

func cwdOrDot(cwd string) string {
	if cwd == "" {
		return "."
	}
	return cwd
}

// blockTemplateText is the context block from the old coder.md.tpl,
// verbatim, plus the omission markers the size caps need. With no
// omission the rendered bytes are identical to the template's.
const blockTemplateText = `{{if .ContextFiles}}
# Project-Specific Context
Make sure to follow the instructions in the context below.
<project_context>
{{range .ContextFiles}}
<file path="{{.Path}}">
{{.Content}}
</file>
{{end}}
{{if .ProjectOmitted}}[... {{.ProjectOmitted}} more files omitted]
{{end}}</project_context>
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
{{if .GlobalOmitted}}[... {{.GlobalOmitted}} more files omitted]
{{end}}</user_preferences>
{{end}}
`

var blockTmpl = template.Must(template.New("context").Parse(blockTemplateText))
