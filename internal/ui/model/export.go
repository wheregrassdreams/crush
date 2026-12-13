package model

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
)

// exportedResultLimit bounds each tool result in an exported transcript. The
// export is a readable record, not a full tool-output archive.
const exportedResultLimit = 400

// exportTranscript writes the current session's transcript to a Markdown file
// in the working directory, falling back to the data directory when the
// working directory is not writable.
func (m *UI) exportTranscript() tea.Cmd {
	if !m.hasSession() {
		return util.ReportWarn("Start a conversation to export a transcript.")
	}
	sess := *m.session
	model := m.com.Workspace.AgentModel()
	cwd := m.com.Workspace.WorkingDir()
	dataDir := ""
	if cfg := m.com.Config(); cfg != nil && cfg.Options != nil {
		dataDir = cfg.Options.DataDirectory
	}
	ws := m.com.Workspace

	return func() tea.Msg {
		msgs, err := ws.ListMessages(context.Background(), sess.ID)
		if err != nil {
			return util.NewErrorMsg(fmt.Errorf("export transcript: %w", err))
		}
		content := formatTranscript(sess, model, cwd, msgs)
		path, err := writeTranscript(cwd, dataDir, content)
		if err != nil {
			return util.NewErrorMsg(fmt.Errorf("export transcript: %w", err))
		}
		return util.NewInfoMsg("Transcript exported to " + path)
	}
}

// formatTranscript renders the frontend's view of a session as Markdown. The
// agent owns the real history; this is the part the client received.
func formatTranscript(sess session.Session, model workspace.AgentModel, cwd string, msgs []message.Message) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n", session.DisplayTitle(sess))
	fmt.Fprintf(&b, "- Session: %s\n", sess.ID)
	fmt.Fprintf(&b, "- Agent: %s\n", cmpOr(model.Agent, "unknown"))
	modelName := model.Name
	if modelName == "" {
		modelName = model.ModelCfg.Model
	}
	fmt.Fprintf(&b, "- Model: %s\n", cmpOr(modelName, "unknown"))
	fmt.Fprintf(&b, "- Directory: %s\n", cwd)
	fmt.Fprintf(&b, "- Exported: %s\n\n", time.Now().Format(time.RFC3339))

	for _, msg := range msgs {
		switch msg.Role {
		case message.User:
			text := messageText(msg)
			if text == "" {
				continue
			}
			fmt.Fprintf(&b, "## User\n\n%s\n\n", text)
		case message.Assistant:
			if text := messageText(msg); text != "" {
				fmt.Fprintf(&b, "## Assistant\n\n%s\n\n", text)
			}
			for _, call := range msg.ToolCalls() {
				fmt.Fprintf(&b, "### Tool: %s\n\n", call.Name)
				if input := strings.TrimSpace(call.Input); input != "" {
					fmt.Fprintf(&b, "```json\n%s\n```\n\n", input)
				}
			}
			for _, result := range msg.ToolResults() {
				if text := shortResult(result.Content); text != "" {
					fmt.Fprintf(&b, "**Result** (`%s`): %s\n\n", result.Name, text)
				}
			}
		}
	}
	return b.String()
}

// messageText returns a message's visible text, ignoring generated
// continuations that are hidden from the transcript.
func messageText(msg message.Message) string {
	content := msg.Content()
	if content.Hidden {
		return ""
	}
	return strings.TrimSpace(content.Text)
}

// shortResult collapses a tool result to one readable excerpt.
func shortResult(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	if len(text) > exportedResultLimit {
		return text[:exportedResultLimit] + "…"
	}
	return text
}

// writeTranscript writes content to a timestamped file, preferring dir and
// falling back to fallback. It returns the path actually written.
func writeTranscript(dir, fallback, content string) (string, error) {
	name := "crush-transcript-" + time.Now().Format("20060102-150405") + ".md"
	var firstErr error
	for _, root := range []string{dir, fallback} {
		if root == "" {
			continue
		}
		path := filepath.Join(root, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		return path, nil
	}
	if firstErr == nil {
		firstErr = fmt.Errorf("no writable directory")
	}
	return "", firstErr
}
