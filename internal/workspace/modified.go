package workspace

import (
	"path/filepath"
	"sort"

	acpsdk "github.com/coder/acp-go-sdk"
)

// ModifiedFile is one file a tool call reported as changed. The text fields
// are the before and after contents from the tool call's diff, when the agent
// sends one; a location-only update still lists the path with empty text.
type ModifiedFile struct {
	// Path is the absolute path the agent reported.
	Path string
	// OldText is the content before the change. Empty for a new file and
	// when the agent sent no diff.
	OldText string
	// NewText is the content after the change. Empty for a deleted file
	// and when the agent sent no diff.
	NewText string
	// Kind is the ACP tool kind that touched the file: "edit", "delete" or
	// "move". Diff-only updates without a kind are reported as "edit".
	Kind string
}

// FileChangesHost is the optional capability a workspace implements when it
// can report the files a session modified. A frontend type-asserts for it and
// hides the section when the workspace cannot answer.
//
// The list is session-scoped and in memory: session/load replays no tool-call
// history, so a resumed session honestly starts with no entries.
type FileChangesHost interface {
	FileChanges(sessionID string) []ModifiedFile
}

// FileChangesUpdate announces that a session's modified-file set changed. The
// UI refreshes the current session from the FileChangesHost capability instead
// of carrying a second copy of the data.
type FileChangesUpdate struct {
	SessionID string
}

// modifiedFile is the stored form: the protocol-facing value plus the order it
// was last touched in, which FileChanges sorts by.
type modifiedFile struct {
	ModifiedFile
	seq uint64
}

// modifiedToolKinds are the tool kinds that count as a file modification.
// "read", "search", "execute" and "other" do not.
var modifiedToolKinds = map[acpsdk.ToolKind]bool{
	acpsdk.ToolKindEdit:   true,
	acpsdk.ToolKindDelete: true,
	acpsdk.ToolKindMove:   true,
}

// recordToolCallFiles folds the locations and diffs of a tool call into the
// session's modified-file map. It reports whether anything changed, so the
// caller can announce it only when it did.
//
// A location is recorded only for a modification kind, or when the same call
// carries a diff for that path (some agents omit the kind), or when the path
// is already tracked (a follow-up update may carry locations without a kind).
// A diff always records its path: it is unambiguous evidence of a change.
func (w *ACPWorkspace) recordToolCallFiles(
	sessionID string,
	kind acpsdk.ToolKind,
	locations []acpsdk.ToolCallLocation,
	content []acpsdk.ToolCallContent,
) bool {
	if sessionID == "" || (len(locations) == 0 && len(content) == 0) {
		return false
	}

	diffs := make(map[string]*acpsdk.ToolCallContentDiff, len(content))
	for i := range content {
		diff := content[i].Diff
		if diff == nil {
			continue
		}
		if path := w.absolutePath(diff.Path); path != "" {
			diffs[path] = diff
		}
	}

	// Diff paths are visited in sorted order so a call carrying several
	// diffs without locations produces a deterministic order.
	diffPaths := make([]string, 0, len(diffs))
	for path := range diffs {
		diffPaths = append(diffPaths, path)
	}
	sort.Strings(diffPaths)

	w.mu.Lock()
	defer w.mu.Unlock()

	track := w.files[sessionID]
	if track == nil {
		track = make(map[string]modifiedFile)
		w.files[sessionID] = track
	}

	seen := make(map[string]bool, len(locations)+len(diffs))
	changed := false
	record := func(path string) {
		if path == "" || seen[path] {
			return
		}
		diff := diffs[path]
		entry, known := track[path]
		if !modifiedToolKinds[kind] && diff == nil && !known {
			// A read/search/execute location, or an unknown kind with no
			// diff, is not evidence that the file changed.
			return
		}
		seen[path] = true

		if !known {
			entry = modifiedFile{ModifiedFile: ModifiedFile{
				Path: path,
				Kind: fileChangeKind(kind, diff),
			}}
		}
		switch {
		case diff != nil:
			entry.OldText = ""
			if diff.OldText != nil {
				entry.OldText = *diff.OldText
			}
			entry.NewText = diff.NewText
			entry.Kind = fileChangeKind(kind, diff)
		case modifiedToolKinds[kind]:
			entry.Kind = string(kind)
		}
		w.fileSeq++
		entry.seq = w.fileSeq
		track[path] = entry
		changed = true
	}

	for _, location := range locations {
		record(w.absolutePath(location.Path))
	}
	for _, path := range diffPaths {
		record(path)
	}
	return changed
}

// fileChangeKind names the kind stored for an entry. A diff always means an
// edit, even when the agent sent no kind or an unrelated one.
func fileChangeKind(kind acpsdk.ToolKind, diff *acpsdk.ToolCallContentDiff) string {
	if modifiedToolKinds[kind] {
		return string(kind)
	}
	if diff != nil {
		return string(acpsdk.ToolKindEdit)
	}
	if kind != "" {
		return string(kind)
	}
	return string(acpsdk.ToolKindOther)
}

// absolutePath resolves a reported path against the workspace directory.
func (w *ACPWorkspace) absolutePath(path string) string {
	if path == "" {
		return ""
	}
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	if w.cwd == "" {
		return filepath.Clean(path)
	}
	return filepath.Join(w.cwd, path)
}

// FileChanges returns the files the session modified, most recently touched
// first. It implements FileChangesHost.
func (w *ACPWorkspace) FileChanges(sessionID string) []ModifiedFile {
	if sessionID == "" {
		return nil
	}
	w.mu.Lock()
	track := w.files[sessionID]
	entries := make([]modifiedFile, 0, len(track))
	for _, entry := range track {
		entries = append(entries, entry)
	}
	w.mu.Unlock()

	sort.SliceStable(entries, func(i, j int) bool {
		return entries[i].seq > entries[j].seq
	})
	out := make([]ModifiedFile, len(entries))
	for i, entry := range entries {
		out[i] = entry.ModifiedFile
	}
	return out
}

// emitFileChanges announces a session's modified-file change to the UI.
func (w *ACPWorkspace) emitFileChanges(sessionID string) {
	w.emit(FileChangesUpdate{SessionID: sessionID})
}
