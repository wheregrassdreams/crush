// Package session holds the session and todo types the TUI renders. The
// agent owns the session store; this package only carries the frontend's
// view of it.
package session

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/zeebo/xxh3"
)

type TodoStatus string

const (
	TodoStatusPending    TodoStatus = "pending"
	TodoStatusInProgress TodoStatus = "in_progress"
	TodoStatusCompleted  TodoStatus = "completed"
)

// HashID returns the XXH3 hash of a session ID (UUID) as a hex string.
func HashID(id string) string {
	h := xxh3.New()
	h.WriteString(id)
	return fmt.Sprintf("%x", h.Sum(nil))
}

type Todo struct {
	Content    string     `json:"content"`
	Status     TodoStatus `json:"status"`
	ActiveForm string     `json:"active_form"`
	// Priority is the agent's ordering hint (high, medium, low). The pills
	// render it as a compact semantic badge; empty or unknown values add
	// nothing.
	Priority string `json:"priority,omitempty"`
}

// HasIncompleteTodos returns true if there are any non-completed todos.
func HasIncompleteTodos(todos []Todo) bool {
	for _, todo := range todos {
		if todo.Status != TodoStatusCompleted {
			return true
		}
	}
	return false
}

// DisplayTitle returns the title to render for a session. The agent owns the
// title, but a brand-new or unnamed session must never render blank, so an
// untitled session falls back to a short stable identifier. When the agent
// reports the session's working directory, its basename stands in for the
// missing title. The same string is used by the sessions dialog, the sidebar
// and the exit banner.
func DisplayTitle(s Session) string {
	if title := strings.TrimSpace(s.Title); title != "" {
		return title
	}
	if s.ID == "" {
		return "Untitled Session"
	}
	hash := HashID(s.ID)
	if len(hash) > 7 {
		hash = hash[:7]
	}
	if cwd := strings.TrimSpace(s.Cwd); cwd != "" {
		base := filepath.Base(cwd)
		if base != "" && base != "." && base != string(filepath.Separator) {
			return base + " · " + hash
		}
	}
	return "session " + hash
}

type Session struct {
	ID              string
	ParentSessionID string
	Title           string
	// Cwd is the working directory the agent reported for the session. It
	// is empty when the agent does not report one.
	Cwd              string
	MessageCount     int64
	PromptTokens     int64
	CompletionTokens int64
	EstimatedUsage   bool
	SummaryMessageID string
	Cost             float64
	Todos            []Todo
	Channel          string
	CreatedAt        int64
	UpdatedAt        int64
	// Running reports whether a live agent is currently running a turn for
	// the session. It is advisory metadata from the sideband sessions feature.
	Running bool
	// Blank reports whether the durable log has no user/message event.
	Blank bool
	// Origin is the session origin reported by the sideband, currently only
	// "subagent" when present. Ordinary sessions leave it empty.
	Origin string
	// Archived reports the sideband workspace archive state when reported.
	Archived bool
}
