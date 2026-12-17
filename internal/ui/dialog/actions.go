package dialog

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/commands"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/permission"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
)

// ActionClose is a message to close the current dialog.
type ActionClose struct{}

// ActionQuit is a message to quit the application.
type ActionQuit = tea.QuitMsg

// ActionOpenDialog is a message to open a dialog.
type ActionOpenDialog struct {
	DialogID string
}

// ActionSelectSession is a message indicating a session has been selected.
type ActionSelectSession struct {
	Session session.Session
}

// ActionSelectConfigOption is a message indicating the user chose a value
// for an agent-advertised configuration option, such as the model.
type ActionSelectConfigOption struct {
	OptionID string
	Value    string
}

// ActionAuthenticate is a message indicating the user chose an agent
// authentication method.
type ActionAuthenticate struct {
	MethodID string
}

// ActionCancelAuth asks the UI to stop waiting on an in-flight
// authentication flow and dismiss the auth dialog.
type ActionCancelAuth struct{}

// Messages for commands
type (
	ActionNewSession struct{}
	// ActionToggleHelp opens the searchable context help dialog.
	ActionToggleHelp struct{}
	// ActionToggleCompactMode switches the client's dense chat layout. It
	// is a UI preference only: ACP has no client-requested context
	// compaction, and an agent that compacts its own context reports it
	// through a compaction update. Asking the agent to compact is the
	// separate ActionCompactConversation.
	ActionToggleCompactMode struct{}
	// ActionCompactConversation asks the agent to compact the current
	// conversation through a command it advertised. It is never sent when
	// the agent advertises no "compact" command.
	ActionCompactConversation struct{}
	// ActionTogglePlanMode enters or leaves the connected workspace's native
	// DSH plan mode (Shift+Tab's plan rung uses the same path).
	ActionTogglePlanMode struct{}
	// ActionRecapSession opens the native recap panel and requests a fresh
	// recap for the current session.
	ActionRecapSession struct{}
	// ActionSideQuestion opens the native side-question (BTW) panel.
	ActionSideQuestion struct{}
	// ActionRecapApplyTitle applies the recap's suggested title through the
	// existing session rename path.
	ActionRecapApplyTitle struct {
		Title string
	}
	// ActionRecapCopy copies the recap summary to the clipboard.
	ActionRecapCopy struct {
		Text string
	}
	// ActionRecapRetry re-requests the recap.
	ActionRecapRetry struct{}
	// ActionSideQuestionAsk submits one side question from the BTW panel.
	ActionSideQuestionAsk struct {
		SessionID string
		Question  string
		History   []workspace.SideQuestionTurn
	}
	// ActionSideQuestionInsert inserts the latest side answer into the main
	// composer without sending it.
	ActionSideQuestionInsert struct {
		Text string
	}
	// ActionSideQuestionCopy copies the latest side answer to the clipboard.
	ActionSideQuestionCopy struct {
		Text string
	}
	// ActionSideQuestionReset clears the side-thread history.
	ActionSideQuestionReset struct{}
	// ActionSideQuestionCancel cancels the in-flight side question.
	ActionSideQuestionCancel struct{}
	// ActionSideQuestionFullscreen toggles the docked BTW panel between its
	// right dock and the full-screen reading scene. It has no effect while
	// the panel is presented as the narrow overlay.
	ActionSideQuestionFullscreen struct{}
	ActionTogglePills            struct{}
	ActionExternalEditor         struct{}
	ActionToggleYoloMode         struct{}
	ActionToggleSysadminMode     struct{}
	ActionSetPermissionMode      struct {
		Mode permission.PermissionMode
	}
	// ActionSetPermissionPreset selects a sideband permission preset rather
	// than an ACP permission mode.
	ActionSetPermissionPreset struct {
		SessionID string
		PresetID  string
		Name      string
	}
	ActionOpenReasoningEffort     struct{}
	ActionToggleNotifications     struct{}
	ActionSelectNotificationStyle struct {
		Style string
	}
	ActionToggleTransparentBackground struct{}
	ActionToggleMouseSupport          struct{}
	ActionSwitchTheme                 struct {
		Theme string
	}
	ActionPreviewTheme struct {
		Theme string
	}
	ActionRevertThemePreview  struct{}
	ActionPreviewThemePalette struct {
		Base    string
		Palette styles.Palette
	}
	ActionSaveThemePalette struct {
		Name    string
		Base    string
		Palette styles.Palette
	}
	ActionEditTheme struct {
		Name string
	}
	ActionRevertThemePalette    struct{}
	ActionRevertOverriddenTheme struct {
		Name string
	}
	ActionCreateTheme struct {
		Name string
		Base string
	}
	ActionRenameTheme struct {
		OldName string
		NewName string
	}
	ActionDeleteTheme struct {
		Name string
	}
	ActionInitializeProject struct{}
	// ActionPermissionResponse carries the user's decision on a
	// permission request.
	ActionPermissionResponse struct {
		Permission permission.PermissionRequest
		Action     PermissionAction
		// OptionID is the exact agent-advertised option the user chose. It
		// is empty when the agent sent no options and the dialog fell back
		// to its own buttons.
		OptionID string
	}
	// ActionRunCustomCommand is a message to run a custom command.
	ActionRunCustomCommand struct {
		Content   string
		Arguments []commands.Argument
		Args      map[string]string // Actual argument values
	}
	// ActionInsertCommand inserts an agent-advertised slash command into the
	// composer without executing it.
	ActionInsertCommand struct {
		Text string
	}
	// ActionCopyLastResponse copies the last assistant message to the
	// clipboard.
	ActionCopyLastResponse struct{}
	// ActionExportTranscript writes the current transcript to a file.
	ActionExportTranscript struct{}
	// ActionShowSessionStatus opens the read-only session status dialog.
	ActionShowSessionStatus struct{}
	// ActionShowUsage opens the read-only token usage dialog.
	ActionShowUsage struct{}
	// ActionAttachImage opens the image picker, exactly like ctrl+f.
	ActionAttachImage struct{}
	// ActionOpenRenameSession opens the session rename dialog.
	ActionOpenRenameSession struct{}
	// ActionRenameSession carries the title the user submitted.
	ActionRenameSession struct {
		Title string
	}
	// ActionForkSession asks the workspace's optional SessionForkHost to
	// create a new session from the current one. The palette keeps the
	// entry visible when the agent does not support session/fork; the
	// action reports a warning instead of failing silently.
	ActionForkSession struct{}
	// ActionSteerPrompt sends the current composer prompt as a steer into
	// the running turn through the native queue or negotiated steer host.
	ActionSteerPrompt struct{}
	// ActionClearQueue clears all pending queued prompts through the native
	// queue host or the client queue fallback.
	ActionClearQueue struct{}
	// ActionOpenSubagentPrompt opens the follow-up prompt dialog for one
	// sideband child session, on top of its transcript.
	ActionOpenSubagentPrompt struct {
		ParentSessionID string
		Subagent        workspace.Subagent
	}
	// ActionSubagentPrompt submits a follow-up prompt to a sideband child.
	ActionSubagentPrompt struct {
		ParentSessionID string
		ChildSessionID  string
		ChildLabel      string
		Text            string
		Delivery        string
	}
	// ActionOpenBackgroundJobs opens the session's background job picker.
	ActionOpenBackgroundJobs struct{}
	// ActionOpenAgents opens the session's subagent picker.
	ActionOpenAgents struct{}
	// ActionOpenBackgroundJob opens one background job's output dialog.
	ActionOpenBackgroundJob struct {
		JobID string
	}
	// ActionOpenSubagent opens one subagent transcript or child session.
	ActionOpenSubagent struct {
		SessionID string
	}
	// ActionQueueEdit carries the edited content of one queued item.
	ActionQueueEdit struct {
		ItemID  string
		Content string
	}
	// ActionShowAgentIdentity asks the frontend to show the connected
	// agent's negotiated identity as a local, non-destructive note.
	ActionShowAgentIdentity struct{}
	// ActionMessageAction carries a choice from the transcript block action
	// menu. ItemID identifies the block for actions that re-read its state
	// (Expand/Collapse), and is the anchor user message ID for Fork here
	// and Rewind here. Text is the snapshot captured when the menu opened;
	// Copy, Copy to prompt, Maximize, Fork here and Rewind here act on
	// that snapshot rather than re-reading a live-changing stream.
	ActionMessageAction struct {
		ItemID string
		Kind   MessageActionKind
		Text   string
	}
	// ActionConfirmRewind carries the user's confirmation of a Rewind here
	// action. The dialog snapshots the source session, anchor message ID
	// and prompt text when it opens so a late change cannot retarget it.
	ActionConfirmRewind struct {
		SessionID string
		MessageID string
		Prompt    string
	}
	// ActionGoalControl asks the workspace's optional GoalHost to perform one
	// goals.control action. Ref is the CAS reference captured when the dialog
	// opened; Objective and MaxGoalRounds are set for create/edit.
	ActionGoalControl struct {
		SessionID     string
		Action        workspace.GoalAction
		Objective     string
		MaxGoalRounds *int
		Ref           workspace.GoalRef
		Reason        *workspace.GoalBlockedReason
	}
)

// MCP session-config editor actions. They only touch the config store: the
// connected agent keeps the servers it was started with, so every change
// applies to the next session.
type (
	// ActionMCPConfigToggle flips one server's disabled flag.
	ActionMCPConfigToggle struct {
		Name     string
		Disabled bool
	}
	// ActionMCPConfigDelete removes a server from the config.
	ActionMCPConfigDelete struct {
		Name string
	}
	// ActionMCPConfigSave writes a server's fields, adding or renaming it
	// when Draft.OriginalName differs from Draft.Name.
	ActionMCPConfigSave struct {
		Draft MCPConfigDraft
	}
)

// ActionCmd represents an action that carries a [tea.Cmd] to be passed to the
// Bubble Tea program loop.
type ActionCmd struct {
	Cmd tea.Cmd
}

// ActionFilePickerSelected is a message indicating a file has been selected in
// the file picker dialog.
type ActionFilePickerSelected struct {
	Path string
}

// Cmd returns a command that reads the file at path and sends a
// [message.Attachement] to the program.
func (a ActionFilePickerSelected) Cmd() tea.Cmd {
	path := a.Path
	if path == "" {
		return nil
	}
	return func() tea.Msg {
		isFileLarge, err := common.IsFileTooBig(path, common.MaxAttachmentSize)
		if err != nil {
			return util.InfoMsg{
				Type: util.InfoTypeError,
				Msg:  fmt.Sprintf("unable to read the image: %v", err),
			}
		}
		if isFileLarge {
			return util.InfoMsg{
				Type: util.InfoTypeError,
				Msg:  "file too large, max 5MB",
			}
		}

		content, err := os.ReadFile(path)
		if err != nil {
			return util.InfoMsg{
				Type: util.InfoTypeError,
				Msg:  fmt.Sprintf("unable to read the image: %v", err),
			}
		}

		mimeBufferSize := min(512, len(content))
		mimeType := http.DetectContentType(content[:mimeBufferSize])
		fileName := filepath.Base(path)

		return message.Attachment{
			FilePath: path,
			FileName: fileName,
			MimeType: mimeType,
			Content:  content,
		}
	}
}
