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
	"github.com/charmbracelet/crush/internal/skills"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/crush/internal/ui/util"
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

// Messages for commands
type (
	ActionNewSession              struct{}
	ActionToggleHelp              struct{}
	ActionToggleCompactMode       struct{}
	ActionTogglePills             struct{}
	ActionExternalEditor          struct{}
	ActionToggleYoloMode          struct{}
	ActionToggleSysadminMode      struct{}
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
	ActionSummarize         struct {
		SessionID string
	}
	// ActionPermissionResponse carries the user's decision on a
	// permission request.
	ActionPermissionResponse struct {
		Permission permission.PermissionRequest
		Action     PermissionAction
	}
	// Messages for the integrated pinentry dialog.
	ActionPinentrySubmit struct {
		RequestID string
		Secret    string
	}
	ActionPinentryCancel struct {
		RequestID string
	}
	// Messages for the integrated SSH askpass dialog. The secret only
	// ever travels through ActionSSHSubmit to the workspace, mirroring
	// how the permission dialog resolves its requests.
	ActionSSHSubmit struct {
		RequestID string
		Secret    string
	}
	ActionSSHCancel struct {
		RequestID string
	}
	// ActionRunCustomCommand is a message to run a custom command.
	ActionRunCustomCommand struct {
		Content   string
		Arguments []commands.Argument
		Args      map[string]string // Actual argument values
		Skill     *skills.Skill     // Set when this is a skill command
	}
	// ActionAttachSkill is sent when a skill is selected from the commands
	// dialog to be attached to the conversation as a markdown attachment.
	ActionAttachSkill struct {
		ID   string
		Name string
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
