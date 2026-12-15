package model

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/diff"
	"github.com/charmbracelet/crush/internal/fsext"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
	"github.com/charmbracelet/x/ansi"
)

// loadSessionMsg is a message indicating that a session and its files have
// been loaded.
type loadSessionMsg struct {
	session   *session.Session
	files     []SessionFile
	subagents []workspace.Subagent
	jobs      []workspace.BackgroundJob
	goal      *workspace.Goal
	messages  []message.Message
	// model is the agent and model the workspace resolves for the loaded
	// session, read after the current-session report landed. It replaces
	// the memoized value so no label keeps the previous session's model.
	model workspace.AgentModel
	// gen identifies the load that produced this result; zero for direct
	// calls in tests.
	gen uint64
}

// forkSessionMsg carries the result of a session/fork request. The update
// loop loads and selects the returned session so the user lands in the fork.
type forkSessionMsg struct {
	session *session.Session
	err     error
}

// SessionFile is one file the agent reported as modified in a session.
type SessionFile struct {
	// Path is the absolute path the agent reported.
	Path string
	// Additions and Deletions are derived from the tool-call diff. They are
	// zero when the agent reported only a location.
	Additions int
	Deletions int
}

// loadSession loads the session along with its associated files and computes
// the diff statistics (additions and deletions) for each file in the session.
// It returns a tea.Cmd that, when executed, fetches the session data and
// returns a loadSessionMsg containing the processed session files.
//
// The command reports the new current-session selection to the workspace
// before loading. The report is fire-and-forget (errors are logged at debug
// and never fail the load), but it must land first: the workspace resolves
// the per-session state it exposes without a session argument (AgentModel,
// ConfigOptions) from the session the client was last reported as viewing.
// Loading concurrently with the report let GetSession/AgentModel observe the
// previous session, so the header kept the old model label.
func (m *UI) loadSession(sessionID string) tea.Cmd {
	return m.loadSessionWithGen(sessionID, 0)
}

// loadSessionWithGen loads a session tagged with gen so a stale result can
// be discarded. Callers that start a load from Update should use
// beginSessionLoad instead.
func (m *UI) loadSessionWithGen(sessionID string, gen uint64) tea.Cmd {
	report := m.reportCurrentSession(sessionID)
	load := m.loadSessionDataWithGen(sessionID, gen)
	return func() tea.Msg {
		report()
		return load()
	}
}

// loadSessionData fetches a session and its per-session UI state. Callers
// should reach for loadSession instead so the current-session report lands
// before the load probes the workspace.
func (m *UI) loadSessionData(sessionID string) tea.Cmd {
	return m.loadSessionDataWithGen(sessionID, 0)
}

// loadSessionDataWithGen fetches a session and its per-session UI state off
// the Update goroutine under a bounded timeout. Workspace load/resume errors
// become sessionLoadFailedMsg instead of being dropped.
func (m *UI) loadSessionDataWithGen(sessionID string, gen uint64) tea.Cmd {
	ws := m.com.Workspace
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), sessionLoadTimeout)
		defer cancel()
		session, err := ws.GetSession(ctx, sessionID)
		if err != nil {
			return sessionLoadFailedMsg{gen: gen, sessionID: sessionID, err: err}
		}

		sessionFiles := m.loadSessionFiles(sessionID)
		subagents := m.loadSessionSubagents(sessionID)
		jobs := m.loadSessionJobs(sessionID)
		goal := m.loadSessionGoal(sessionID)

		// Read the transcript here, not in Update: a long session is tens
		// of megabytes and would freeze the event loop while it loads.
		messages, err := ws.ListMessages(ctx, sessionID)
		if err != nil {
			return sessionLoadFailedMsg{gen: gen, sessionID: sessionID, err: err}
		}

		// Read the model after the load: restoring a session may replay
		// the options the agent advertises for it (session/load), and the
		// workspace answers from the session the UI reported above.
		agentModel := ws.AgentModel()

		return loadSessionMsg{
			session:   &session,
			files:     sessionFiles,
			subagents: subagents,
			jobs:      jobs,
			goal:      goal,
			messages:  messages,
			model:     agentModel,
			gen:       gen,
		}
	}
}

// reportCurrentSession returns a fire-and-forget tea.Cmd that
// informs the workspace which session this client is currently
// viewing. In client/server mode the report scopes the event stream:
// permission and question prompts are only delivered to clients
// viewing the session that raised them. Errors are logged at debug
// only; the call is best-effort, not correctness-critical state.
func (m *UI) reportCurrentSession(sessionID string) tea.Cmd {
	return func() tea.Msg {
		if err := m.com.Workspace.SetCurrentSession(context.Background(), sessionID); err != nil {
			slog.Debug("Failed to report current session", "session_id", sessionID, "error", err)
		}
		return nil
	}
}

// loadSessionFiles reads the files the agent reported as modified in a
// session. A workspace without the FileChangesHost capability has no data, so
// the section stays empty instead of inventing entries.
func (m *UI) loadSessionFiles(sessionID string) []SessionFile {
	host, ok := m.com.Workspace.(workspace.FileChangesHost)
	if !ok {
		return nil
	}

	changes := host.FileChanges(sessionID)
	files := make([]SessionFile, 0, len(changes))
	for _, change := range changes {
		file := SessionFile{Path: change.Path}
		if change.OldText != "" || change.NewText != "" {
			_, additions, deletions := diff.GenerateDiff(change.OldText, change.NewText, change.Path)
			file.Additions = additions
			file.Deletions = deletions
		}
		files = append(files, file)
	}
	return files
}

// loadSessionSubagents reads the child sessions the agent announced for a
// parent. A workspace without the SubagentHost capability has no data, so the
// section stays hidden instead of inventing entries.
func (m *UI) loadSessionSubagents(sessionID string) []workspace.Subagent {
	host, ok := m.com.Workspace.(workspace.SubagentHost)
	if !ok {
		return nil
	}
	return host.Subagents(sessionID)
}

// handleSubagentsUpdate refreshes the subagent rows after the workspace
// reports a child announcement or state change for the current session.
// Unlike files there is no diff to compute, so this stays on the update loop.
func (m *UI) handleSubagentsUpdate(update workspace.SubagentsUpdate) {
	if m.session == nil || update.SessionID != m.session.ID {
		return
	}
	m.sessionSubagents = m.loadSessionSubagents(update.SessionID)
}

// handleSessionCacheWarning surfaces a read-only transcript cache warning in
// the status bar so a second frontend owner is never silent.
func (m *UI) handleSessionCacheWarning(warning workspace.SessionCacheWarning) tea.Cmd {
	if warning.Message == "" {
		return nil
	}
	return util.ReportWarn(warning.Message)
}

// handleConfigOptionNotice surfaces a stale remembered model or effort
// notice in the status bar without blocking session creation.
func (m *UI) handleConfigOptionNotice(notice workspace.ConfigOptionNotice) tea.Cmd {
	if notice.Message == "" {
		return nil
	}
	return util.ReportWarn(notice.Message)
}

// handleFileChanges refreshes the modified-file list after the workspace
// reports a tool-call change for the current session.
func (m *UI) handleFileChanges(update workspace.FileChangesUpdate) tea.Cmd {
	if m.session == nil || update.SessionID != m.session.ID {
		return nil
	}
	return func() tea.Msg {
		return sessionFilesUpdatesMsg{
			sessionID:    update.SessionID,
			sessionFiles: m.loadSessionFiles(update.SessionID),
		}
	}
}

// filesInfo renders the modified files section for the sidebar, showing files
// with their addition/deletion counts.
func (m *UI) filesInfo(cwd string, width, maxItems int, isSection bool, hovered int) string {
	t := m.com.Styles

	title := t.Files.SectionTitle.Render("Modified Files")
	if isSection {
		title = common.Section(t, "Modified Files", width)
	}
	emptyText := "None"
	if _, ok := m.com.Workspace.(workspace.FileChangesHost); ok {
		// A resumed session legitimately starts empty: session/load
		// replays no tool-call history.
		emptyText = "None yet this session"
	}
	list := t.Files.EmptyMessage.Render(emptyText)
	if len(m.sessionFiles) > 0 {
		list = fileListWithHover(t, cwd, m.sessionFiles, width, maxItems, hovered)
	}

	return lipgloss.NewStyle().Width(width).Render(fmt.Sprintf("%s\n\n%s", title, list))
}

// fileList renders a list of files with their diff statistics, truncating to
// maxItems and showing a "...and N more" message if needed.
func fileList(t *styles.Styles, cwd string, filesWithChanges []SessionFile, width, maxItems int) string {
	return fileListWithHover(t, cwd, filesWithChanges, width, maxItems, -1)
}

// fileListWithHover renders the file rows, tinting the row under the
// pointer (0-based index, -1 for none) to the full section width.
func fileListWithHover(t *styles.Styles, cwd string, filesWithChanges []SessionFile, width, maxItems, hovered int) string {
	var renderedFiles []string

	for i, f := range filesWithChanges {
		// Build stats string with colors
		var statusParts []string
		if f.Additions > 0 {
			statusParts = append(statusParts, t.Files.Additions.Render(fmt.Sprintf("+%d", f.Additions)))
		}
		if f.Deletions > 0 {
			statusParts = append(statusParts, t.Files.Deletions.Render(fmt.Sprintf("-%d", f.Deletions)))
		}
		extraContent := strings.Join(statusParts, " ")

		// Format file path
		filePath := f.Path
		if rel, err := filepath.Rel(cwd, filePath); err == nil {
			filePath = rel
		}
		filePath = fsext.DirTrim(filePath, 2)
		suffix := ""
		if extraContent != "" {
			suffix = " " + extraContent
		}
		maxPathWidth := max(width-lipgloss.Width(suffix), 0)
		filePath = ansi.Truncate(filePath, maxPathWidth, "…")

		if i == hovered {
			plain := filePath
			if extraContent != "" {
				plain += " " + extraContent
			}
			renderedFiles = append(renderedFiles, t.Files.Hovered.Width(width).Render(ansi.Strip(plain)))
			continue
		}

		line := t.Files.Path.Render(filePath)
		if extraContent != "" {
			line = fmt.Sprintf("%s %s", line, extraContent)
		}

		renderedFiles = append(renderedFiles, line)
	}

	return lipgloss.JoinVertical(lipgloss.Left, truncateRows(renderedFiles, maxItems, t.Files.TruncationHint)...)
}
