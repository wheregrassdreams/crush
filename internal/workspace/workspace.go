// Package workspace defines the Workspace interface used by the TUI to
// interact with a running workspace. The implementation drives an external
// ACP agent.
package workspace

import (
	"context"
	"errors"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/permission"
	"github.com/charmbracelet/crush/internal/question"
	"github.com/charmbracelet/crush/internal/session"
)

// RunComplete reports that a prompt's turn ended. The frontend retires the
// pending turn, its clock and its spinner from it. It replaces the old agent
// runtime's notify.RunComplete: in ACP the agent owns the turn, so only the
// workspace knows when session/prompt returned.
type RunComplete struct {
	SessionID string
	// Text is the assistant's answer, used to detect a ready plan.
	Text      string
	Error     string
	Cancelled bool
}

// TurnStalled reports that an in-flight prompt has not produced an agent
// update for at least the configured idle window. It is advisory: the turn
// stays in flight and the UI can show the elapsed silence and offer a stop
// action. Only an explicit cancel force-retires a stalled turn.
type TurnStalled struct {
	SessionID string
	// Elapsed is how long the turn has been silent since its last update.
	Elapsed time.Duration
	// IdleTimeout is the idle window that triggered this event.
	IdleTimeout time.Duration
}

// AgentExited announces that the external agent process ended while the
// workspace was alive. In-flight turns are finalized with an error finish and
// RunComplete, and the UI shows a persistent notice with the reason and any
// stderr tail.
type AgentExited struct {
	// Err is the process exit cause (including exit code and stderr details
	// on the concrete error).
	Err error
	// StderrTail holds the last lines the agent wrote to stderr.
	StderrTail []string
}

// SessionWarning reports a non-fatal condition that the user should see for a
// session: an MCP server that was not sent, a capability downgrade, a failed
// mode switch, or a session that could not be deleted on the agent side.
type SessionWarning struct {
	SessionID string
	Message   string
	// Notice asks the UI to keep the warning in the transcript as a
	// NoticeItem as well as flashing the warning status.
	Notice bool
}

// PermissionModeWarning reports that the agent rejected a permission mode
// change and the workspace kept the previous mode, so the UI reverts its
// badge instead of claiming a mode the agent never entered.
type PermissionModeWarning struct {
	SessionID string
	Requested permission.PermissionMode
	Kept      permission.PermissionMode
	Message   string
}

// Reasons the coder agent may be unavailable, returned by
// Workspace.AgentReadyErr so callers can tell a genuinely
// uninitialized agent apart from a lost server connection.
var (
	// ErrAgentNotInitialized means the workspace exists but its coder
	// agent has not been configured/initialized (e.g. no model set).
	ErrAgentNotInitialized = errors.New("coder agent is not initialized")
	// ErrServerUnreachable means the agent backend could not be reached
	// to determine the agent's status.
	ErrServerUnreachable = errors.New("lost connection to the crush server")
)

// ShellCommandResponse is the result of a shell command run by a workspace.
// The command is always local to the frontend: it never becomes an agent
// turn. A workspace with no shell of its own returns [ErrACPUnsupported].
type ShellCommandResponse struct {
	Output   string `json:"output"`
	ExitCode int    `json:"exit_code"`
}

// AgentModel holds the active agent and its model, as exposed to the UI.
// The agent owns providers and capabilities; the frontend only renders the
// label the agent advertised for the current config option.
type AgentModel struct {
	// Agent names the active agent (config.AgentCoder or config.AgentPlan).
	Agent string
	// Name is the human-readable label of the selected model.
	Name string
	// ModelCfg carries the model's protocol identifier.
	ModelCfg ModelCfg
}

// ModelCfg is the model identifier the agent advertised.
type ModelCfg struct {
	Model string
}

// Workspace is the main abstraction consumed by the TUI and CLI. It
// groups every operation a frontend needs to perform against a running
// workspace, regardless of whether the workspace is in-process or
// remote.
type Workspace interface {
	// Sessions
	CreateSession(ctx context.Context, title string) (session.Session, error)
	GetSession(ctx context.Context, sessionID string) (session.Session, error)
	ListSessions(ctx context.Context) ([]session.Session, error)
	SaveSession(ctx context.Context, sess session.Session) (session.Session, error)
	DeleteSession(ctx context.Context, sessionID string) error
	CreateAgentToolSessionID(messageID, toolCallID string) string
	ParseAgentToolSessionID(sessionID string) (messageID string, toolCallID string, ok bool)
	// SetCurrentSession reports the session this client is currently
	// viewing. Empty sessionID clears the entry (e.g. landing screen).
	// In single-client local mode this is a no-op. In client/server
	// mode it informs the server's per-client presence map so other
	// observers can compute attached-client counts per session.
	SetCurrentSession(ctx context.Context, sessionID string) error

	// Messages
	ListMessages(ctx context.Context, sessionID string) ([]message.Message, error)
	ListUserMessages(ctx context.Context, sessionID string) ([]message.Message, error)
	ListAllUserMessages(ctx context.Context) ([]message.Message, error)

	// RoutesChannelEvents reports whether the workspace's backing
	// process routes MCP channel events into sessions itself. When
	// true, frontends must not inject channel messages on
	// EventChannelMessage: the agent injects each event exactly once and
	// the resulting turn arrives through the normal session/message
	// event stream. When false, the frontend owns injection.
	RoutesChannelEvents() bool

	// Agent
	AgentRun(ctx context.Context, sessionID, prompt string, attachments ...message.Attachment) error
	AgentRunChannel(ctx context.Context, channel, sessionID, prompt string, attachments ...message.Attachment) error
	AgentRunShellCommand(ctx context.Context, sessionID, command string, termWidth int, onProgress func(string)) (ShellCommandResponse, error)
	AgentCancel(sessionID string)
	AgentIsBusy() bool
	AgentIsSessionBusy(sessionID string) bool
	AgentModel() AgentModel
	AgentIsReady() bool
	// AgentReadyErr reports nil when the coder agent is ready to accept
	// work, or a descriptive error otherwise: ErrAgentNotInitialized
	// when the agent simply isn't set up, or ErrServerUnreachable
	// (wrapped) when the agent backend could not be reached to find out.
	// It lets the UI show an actionable message instead of collapsing
	// both cases into "agent offline".
	AgentReadyErr() error
	AgentQueuedPrompts(sessionID string) int
	AgentQueuedPromptsList(sessionID string) []string
	AgentClearQueue(sessionID string)
	AgentSetMain(agentID string) error
	UpdateAgentModel(ctx context.Context) error
	InitCoderAgent(ctx context.Context) error
	InitCoderAgentNonInteractive(ctx context.Context) error

	// Permissions
	//
	// PermissionGrant, PermissionGrantPersistent, and PermissionDeny
	// return true if the call resolved the pending request and false if
	// it had already been resolved by another subscriber (or is no
	// longer pending). A false return is not an error; the modal can
	// still close locally because the resolution will arrive via the
	// PermissionNotification event stream regardless of which client
	// won the race.
	PermissionGrant(perm permission.PermissionRequest) bool
	PermissionGrantPersistent(perm permission.PermissionRequest) bool
	PermissionDeny(perm permission.PermissionRequest) bool
	// PermissionSelectOption resolves a pending request with an exact
	// option ID the agent advertised. PermissionGrant and PermissionDeny
	// remain the fallback for agents that send no options.
	PermissionSelectOption(perm permission.PermissionRequest, optionID string) bool
	PermissionMode() permission.PermissionMode
	PermissionSetMode(mode permission.PermissionMode)

	// Questions
	//
	// QuestionAnswer submits responses to the pending question batch
	// with the given ID.
	QuestionAnswer(batchID string, responses []question.Answer) bool

	// QuestionCancel cancels the pending question batch with the
	// given ID.
	QuestionCancel(batchID string) bool

	// QuestionDecline explicitly declines the pending question batch
	// with the given ID, distinct from cancellation.
	QuestionDecline(batchID string) bool

	// Config (read-only data)
	Config() *config.Config
	WorkingDir() string
	GitBranch(ctx context.Context) (string, error)
	Resolver() config.VariableResolver

	// Config mutations (client-local state only; providers and models
	// belong to the agent and go through ConfigHost and AuthHost in
	// config_options.go).
	SetCompactMode(scope config.Scope, enabled bool) error
	SetConfigField(scope config.Scope, key string, value any) error
	SetConfigFields(scope config.Scope, fields map[string]any) error
	RemoveConfigField(scope config.Scope, key string) error

	// Project lifecycle
	ProjectNeedsInitialization() (bool, error)
	MarkProjectInitialized() error
	InitializePrompt() (string, error)

	// MCP session config. Servers are sent to the agent at session/new;
	// the workspace no longer runs or probes them. Only the disabled flag
	// is written back, plus the transports the agent accepts so the
	// editor can explain what will not be sent.
	MCPSetServerConfigDisabled(ctx context.Context, name string, disabled bool) error
	MCPTransportSupport() MCPTransportSupport

	// Events
	Subscribe(program *tea.Program)
	Shutdown()
}
