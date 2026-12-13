// Package workspace defines the Workspace interface used by all frontends.
//
// This file adds a third implementation, ACPWorkspace, which runs the TUI
// against an external Agent Client Protocol agent instead of Crush's own
// agent runtime. The agent owns the conversation, the tools and the session
// store; this workspace only translates ACP traffic into the domain types
// the TUI already renders.
package workspace

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/catwalk/v3/pkg/catwalk"
	acpsdk "github.com/coder/acp-go-sdk"

	"github.com/charmbracelet/crush/internal/acp"
	mcptools "github.com/charmbracelet/crush/internal/agent/tools/mcp"
	"github.com/charmbracelet/crush/internal/commands"
	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/history"
	"github.com/charmbracelet/crush/internal/lsp"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/oauth"
	"github.com/charmbracelet/crush/internal/permission"
	"github.com/charmbracelet/crush/internal/proto"
	"github.com/charmbracelet/crush/internal/pubsub"
	"github.com/charmbracelet/crush/internal/question"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/skills"
)

// ErrACPUnsupported is returned by operations the external agent cannot
// provide, such as Crush's own compaction or LSP management.
var ErrACPUnsupported = errors.New("not supported by the connected ACP agent")

// pendingPermission is one in-flight session/request_permission call, held
// open until the TUI answers through PermissionGrant or PermissionDeny.
type pendingPermission struct {
	options []acpsdk.PermissionOption
	result  chan bool
}

// ACPWorkspace drives a TUI against an external ACP agent.
type ACPWorkspace struct {
	client *acp.Client
	store  *config.ConfigStore
	cfg    *config.Config
	cwd    string
	ctx    context.Context
	cancel context.CancelFunc

	mu       sync.Mutex
	models   map[string]string
	modes    map[string]string
	loaded   map[string]bool
	replay   map[string]bool
	lastStop map[string]string
	sessions map[string]session.Session
	order    []string
	messages map[string][]message.Message
	current  string
	busy     map[string]bool

	readMu    sync.Mutex
	readFiles map[string]map[string]time.Time

	permMu   sync.Mutex
	permMode permission.PermissionMode
	pending  map[string]*pendingPermission

	// permissionTimeout bounds how long a request may block the agent when
	// the modal is never answered.
	permissionTimeout time.Duration

	events chan tea.Msg
	msgSeq atomic.Uint64

	closeOnce sync.Once
}

// NewACPWorkspace starts the external agent and completes the ACP handshake.
// The returned workspace owns the subprocess: Shutdown stops it.
func NewACPWorkspace(ctx context.Context, agentPath string, args []string, store *config.ConfigStore) (*ACPWorkspace, error) {
	var cfg *config.Config
	cwd, _ := os.Getwd()
	if store != nil {
		cfg = store.Config()
		cwd = store.WorkingDir()
	}
	w := &ACPWorkspace{
		store:             store,
		cfg:               cfg,
		cwd:               cwd,
		models:            make(map[string]string),
		modes:             make(map[string]string),
		loaded:            make(map[string]bool),
		replay:            make(map[string]bool),
		lastStop:          make(map[string]string),
		sessions:          make(map[string]session.Session),
		messages:          make(map[string][]message.Message),
		busy:              make(map[string]bool),
		readFiles:         make(map[string]map[string]time.Time),
		pending:           make(map[string]*pendingPermission),
		events:            make(chan tea.Msg, 512),
		permissionTimeout: permissionTimeoutFromEnv(),
	}
	w.ctx, w.cancel = context.WithCancel(ctx)

	client, err := acp.NewClient(w.ctx, agentPath, args,
		acp.WithCWD(cwd),
		acp.WithPermissionHandler(w.handlePermission),
	)
	if err != nil {
		w.cancel()
		return nil, fmt.Errorf("create ACP client: %w", err)
	}
	w.client = client

	go func() {
		if err := client.Start(w.ctx); err != nil && w.ctx.Err() == nil {
			slog.Error("ACP agent stopped", "error", err)
		}
	}()

	if _, err := client.Initialize(w.ctx, acpsdk.InitializeRequest{
		ProtocolVersion: acpsdk.ProtocolVersionNumber,
		ClientInfo: &acpsdk.Implementation{
			Name:    "crush",
			Version: "acp-frontend",
		},
	}); err != nil {
		w.cancel()
		return nil, fmt.Errorf("ACP initialize: %w", err)
	}

	// Sessions the agent already knows about become resumable entries.
	w.mergeAgentSessions(w.ctx)

	return w, nil
}

// emit queues an event for the TUI. It never blocks: a stalled UI must not
// stall the agent.
func (w *ACPWorkspace) emit(msg tea.Msg) {
	select {
	case w.events <- msg:
	default:
	}
}

func (w *ACPWorkspace) nextID(prefix string) string {
	return fmt.Sprintf("%s-%d-%d", prefix, time.Now().UnixNano(), w.msgSeq.Add(1))
}

// --- Sessions ---

// CreateSession asks the agent for a new session.
func (w *ACPWorkspace) CreateSession(ctx context.Context, title string) (session.Session, error) {
	resp, err := w.client.NewSession(ctx, acpsdk.NewSessionRequest{
		Cwd:        w.cwd,
		McpServers: []acpsdk.McpServer{},
	})
	if err != nil {
		return session.Session{}, err
	}
	id := string(resp.SessionId)
	now := time.Now().UnixMilli()
	sess := session.Session{
		ID:        id,
		Title:     title,
		CreatedAt: now,
		UpdatedAt: now,
	}
	w.mu.Lock()
	w.sessions[id] = sess
	w.order = append(w.order, id)
	w.messages[id] = nil
	w.loaded[id] = true
	w.replay[id] = false
	w.mu.Unlock()
	w.applyConfigOptions(id, resp.ConfigOptions)
	if resp.Modes != nil {
		w.mu.Lock()
		w.modes[id] = string(resp.Modes.CurrentModeId)
		w.mu.Unlock()
	}
	go w.pump(id)
	w.emit(pubsub.Event[session.Session]{Type: pubsub.CreatedEvent, Payload: sess})
	return sess, nil
}

// GetSession returns a session by ID.
func (w *ACPWorkspace) GetSession(ctx context.Context, sessionID string) (session.Session, error) {
	w.mu.Lock()
	sess, ok := w.sessions[sessionID]
	w.mu.Unlock()
	if !ok {
		w.mergeAgentSessions(ctx)
		w.mu.Lock()
		sess, ok = w.sessions[sessionID]
		w.mu.Unlock()
	}
	if !ok {
		return session.Session{}, fmt.Errorf("session %s not found", sessionID)
	}
	w.ensureLoaded(ctx, sessionID)
	return sess, nil
}

// ListSessions returns sessions in creation order.
func (w *ACPWorkspace) ListSessions(ctx context.Context) ([]session.Session, error) {
	w.mergeAgentSessions(ctx)
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make([]session.Session, 0, len(w.order))
	for _, id := range w.order {
		if sess, ok := w.sessions[id]; ok {
			out = append(out, sess)
		}
	}
	return out, nil
}

// SaveSession persists a session title locally. The agent owns the rest.
func (w *ACPWorkspace) SaveSession(_ context.Context, sess session.Session) (session.Session, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	sess.UpdatedAt = time.Now().UnixMilli()
	w.sessions[sess.ID] = sess
	return sess, nil
}

// DeleteSession closes the agent-side session and forgets it.
func (w *ACPWorkspace) DeleteSession(ctx context.Context, sessionID string) error {
	_ = w.client.CloseSession(ctx, acpsdk.CloseSessionRequest{SessionId: acpsdk.SessionId(sessionID)})
	w.mu.Lock()
	delete(w.sessions, sessionID)
	delete(w.messages, sessionID)
	for i, id := range w.order {
		if id == sessionID {
			w.order = append(w.order[:i], w.order[i+1:]...)
			break
		}
	}
	w.mu.Unlock()
	w.emit(pubsub.Event[session.Session]{Type: pubsub.DeletedEvent, Payload: session.Session{ID: sessionID}})
	return nil
}

// CreateAgentToolSessionID builds a child-session ID for an agent tool call.
func (w *ACPWorkspace) CreateAgentToolSessionID(messageID, toolCallID string) string {
	return "acp-tool:" + messageID + ":" + toolCallID
}

// ParseAgentToolSessionID reverses CreateAgentToolSessionID.
func (w *ACPWorkspace) ParseAgentToolSessionID(sessionID string) (string, string, bool) {
	rest, ok := strings.CutPrefix(sessionID, "acp-tool:")
	if !ok {
		return "", "", false
	}
	messageID, toolCallID, ok := strings.Cut(rest, ":")
	return messageID, toolCallID, ok
}

// SetCurrentSession records which session the UI is viewing.
func (w *ACPWorkspace) SetCurrentSession(_ context.Context, sessionID string) error {
	w.mu.Lock()
	w.current = sessionID
	w.mu.Unlock()
	return nil
}

// --- Messages ---

// ListMessages returns the messages accumulated for a session.
func (w *ACPWorkspace) ListMessages(ctx context.Context, sessionID string) ([]message.Message, error) {
	w.ensureLoaded(ctx, sessionID)
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]message.Message(nil), w.messages[sessionID]...), nil
}

// ListUserMessages returns only user messages.
func (w *ACPWorkspace) ListUserMessages(ctx context.Context, sessionID string) ([]message.Message, error) {
	msgs, err := w.ListMessages(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	out := msgs[:0]
	for _, m := range msgs {
		if m.Role == message.User {
			out = append(out, m)
		}
	}
	return out, nil
}

// ListAllUserMessages returns user messages across every session.
func (w *ACPWorkspace) ListAllUserMessages(ctx context.Context) ([]message.Message, error) {
	sessions, err := w.ListSessions(ctx)
	if err != nil {
		return nil, err
	}
	var out []message.Message
	for _, sess := range sessions {
		msgs, err := w.ListUserMessages(ctx, sess.ID)
		if err != nil {
			continue
		}
		out = append(out, msgs...)
	}
	return out, nil
}

// RoutesChannelEvents reports that this workspace injects channel messages
// itself, so frontends must not.
func (w *ACPWorkspace) RoutesChannelEvents() bool { return true }

// --- Agent ---

// AgentRun sends a prompt to the agent and streams its updates back.
func (w *ACPWorkspace) AgentRun(ctx context.Context, sessionID, prompt string, attachments ...message.Attachment) error {
	return w.run(ctx, sessionID, prompt, attachments)
}

// AgentRunChannel runs a prompt that arrived on an MCP channel.
func (w *ACPWorkspace) AgentRunChannel(ctx context.Context, _ string, sessionID, prompt string, attachments ...message.Attachment) error {
	return w.run(ctx, sessionID, prompt, attachments)
}

func (w *ACPWorkspace) run(ctx context.Context, sessionID, prompt string, attachments []message.Attachment) error {
	text := prompt
	for _, att := range attachments {
		if att.FilePath != "" {
			text += "\n\n@" + att.FilePath
		}
	}

	user := message.Message{
		ID:        w.nextID("msg"),
		Role:      message.User,
		SessionID: sessionID,
		Parts:     []message.ContentPart{message.TextContent{Text: text}},
		CreatedAt: time.Now().UnixMilli(),
	}
	assistant := message.Message{
		ID:        w.nextID("msg"),
		Role:      message.Assistant,
		SessionID: sessionID,
		Parts:     []message.ContentPart{},
		CreatedAt: time.Now().UnixMilli(),
	}

	w.mu.Lock()
	w.messages[sessionID] = append(w.messages[sessionID], user, assistant)
	w.busy[sessionID] = true
	w.replay[sessionID] = false
	w.loaded[sessionID] = true
	w.mu.Unlock()
	w.emit(pubsub.Event[message.Message]{Type: pubsub.CreatedEvent, Payload: user})
	w.emit(pubsub.Event[message.Message]{Type: pubsub.CreatedEvent, Payload: assistant})

	go func() {
		defer func() {
			w.mu.Lock()
			w.busy[sessionID] = false
			w.mu.Unlock()
			w.emit(pubsub.Event[message.Message]{
				Type:    pubsub.UpdatedEvent,
				Payload: w.messageByID(sessionID, assistant.ID),
			})
		}()

		resp, err := w.client.Prompt(w.ctx, acpsdk.PromptRequest{
			SessionId: acpsdk.SessionId(sessionID),
			Prompt:    []acpsdk.ContentBlock{acpsdk.TextBlock(text)},
		})
		w.mu.Lock()
		if err == nil {
			w.lastStop[sessionID] = string(resp.StopReason)
		} else {
			w.lastStop[sessionID] = "error"
		}
		w.mu.Unlock()
		if err != nil && w.ctx.Err() == nil {
			slog.Error("ACP prompt failed", "error", err)
		}
	}()

	return nil
}

func (w *ACPWorkspace) messageByID(sessionID, id string) message.Message {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, m := range w.messages[sessionID] {
		if m.ID == id {
			return m
		}
	}
	return message.Message{ID: id, SessionID: sessionID, Role: message.Assistant}
}

// AgentRunShellCommand is not available: the shell belongs to the TUI.
func (w *ACPWorkspace) AgentRunShellCommand(_ context.Context, _, _ string, _ int, _ func(string), _ bool) (proto.ShellCommandResponse, error) {
	return proto.ShellCommandResponse{}, ErrACPUnsupported
}

// AgentCancel asks the agent to stop the current turn.
func (w *ACPWorkspace) AgentCancel(sessionID string) {
	_ = w.client.Cancel(w.ctx, acpsdk.CancelNotification{SessionId: acpsdk.SessionId(sessionID)})
}

// AgentIsBusy reports whether any session is running a turn.
func (w *ACPWorkspace) AgentIsBusy() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, b := range w.busy {
		if b {
			return true
		}
	}
	return false
}

// AgentIsSessionBusy reports whether one session is running a turn.
func (w *ACPWorkspace) AgentIsSessionBusy(sessionID string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.busy[sessionID]
}

// AgentModel reports the model the agent currently runs for the session the
// UI is viewing, when the agent advertises one.
func (w *ACPWorkspace) AgentModel() AgentModel {
	w.mu.Lock()
	defer w.mu.Unlock()
	model := w.models[w.current]
	if model == "" {
		return AgentModel{Agent: "acp"}
	}
	return AgentModel{
		Agent: "acp",
		ModelCfg: config.SelectedModel{
			Provider: "acp",
			Model:    model,
		},
	}
}

// AgentIsReady reports whether the client is usable.
func (w *ACPWorkspace) AgentIsReady() bool { return w.ctx.Err() == nil }

// AgentReadyErr reports why the agent is unavailable, if it is.
func (w *ACPWorkspace) AgentReadyErr() error {
	if err := w.ctx.Err(); err != nil {
		return fmt.Errorf("%w: %v", ErrServerUnreachable, err)
	}
	return nil
}

// AgentQueuedPrompts is always zero: queueing is the TUI's business.
func (w *ACPWorkspace) AgentQueuedPrompts(string) int { return 0 }

// AgentQueuedPromptsList is always empty.
func (w *ACPWorkspace) AgentQueuedPromptsList(string) []string { return nil }

// AgentClearQueue is a no-op.
func (w *ACPWorkspace) AgentClearQueue(string) {}

// AgentSetMain switches the active agent. The external agent decides.
func (w *ACPWorkspace) AgentSetMain(string) error { return nil }

// AgentSummarize is not part of ACP.
func (w *ACPWorkspace) AgentSummarize(context.Context, string) error { return ErrACPUnsupported }

// UpdateAgentModel refreshes the model list. Not needed here.
func (w *ACPWorkspace) UpdateAgentModel(context.Context) error { return nil }

// InitCoderAgent is a no-op: the agent is already running.
func (w *ACPWorkspace) InitCoderAgent(context.Context) error { return nil }

// InitCoderAgentNonInteractive is a no-op.
func (w *ACPWorkspace) InitCoderAgentNonInteractive(context.Context) error { return nil }

// GetDefaultSmallModel returns the zero model.
func (w *ACPWorkspace) GetDefaultSmallModel(string) config.SelectedModel {
	return config.SelectedModel{}
}

// --- Permissions ---

// PermissionGrant approves the pending request once.
func (w *ACPWorkspace) PermissionGrant(perm permission.PermissionRequest) bool {
	return w.resolvePermission(perm.ID, true)
}

// PermissionGrantPersistent approves the pending request and remembers it.
func (w *ACPWorkspace) PermissionGrantPersistent(perm permission.PermissionRequest) bool {
	return w.resolvePermission(perm.ID, true)
}

// PermissionDeny rejects the pending request.
func (w *ACPWorkspace) PermissionDeny(perm permission.PermissionRequest) bool {
	return w.resolvePermission(perm.ID, false)
}

func (w *ACPWorkspace) resolvePermission(id string, allow bool) bool {
	w.permMu.Lock()
	p, ok := w.pending[id]
	if ok {
		delete(w.pending, id)
	}
	w.permMu.Unlock()
	if !ok {
		return false
	}
	select {
	case p.result <- allow:
	default:
	}
	return true
}

// PermissionMode reports the current mode.
func (w *ACPWorkspace) PermissionMode() permission.PermissionMode {
	w.permMu.Lock()
	defer w.permMu.Unlock()
	return w.permMode
}

// PermissionSetMode sets the current mode and, when the agent advertises
// session modes, asks it to switch as well.
func (w *ACPWorkspace) PermissionSetMode(mode permission.PermissionMode) {
	w.permMu.Lock()
	w.permMode = mode
	w.permMu.Unlock()

	modeID := "ask"
	if mode != permission.PermissionModeNormal {
		modeID = "code"
	}
	w.mu.Lock()
	sessionID := w.current
	if sessionID == "" && len(w.order) > 0 {
		sessionID = w.order[len(w.order)-1]
	}
	w.mu.Unlock()
	if sessionID == "" {
		return
	}
	if _, err := w.client.SetMode(w.ctx, acpsdk.SetSessionModeRequest{
		SessionId: acpsdk.SessionId(sessionID),
		ModeId:    acpsdk.SessionModeId(modeID),
	}); err != nil {
		slog.Warn("ACP set mode failed", "error", err, "mode", modeID)
		return
	}
	w.mu.Lock()
	w.modes[sessionID] = modeID
	w.mu.Unlock()
}

// handlePermission bridges an ACP permission request to the TUI modal.
func (w *ACPWorkspace) handlePermission(ctx context.Context, req acpsdk.RequestPermissionRequest) (acpsdk.RequestPermissionResponse, error) {
	id := string(req.ToolCall.ToolCallId)

	p := &pendingPermission{options: req.Options, result: make(chan bool, 1)}
	w.permMu.Lock()
	w.pending[id] = p
	w.permMu.Unlock()

	title := ""
	if v, ok := req.ToolCall.Title.Value(); ok {
		title = v
	}
	path := ""
	if locs, ok := req.ToolCall.Locations.Value(); ok && len(locs) > 0 {
		path = locs[0].Path
	}
	w.emit(pubsub.Event[permission.PermissionRequest]{
		Type: pubsub.CreatedEvent,
		Payload: permission.PermissionRequest{
			ID:          id,
			SessionID:   string(req.SessionId),
			ToolCallID:  id,
			ToolName:    title,
			Description: title,
			Path:        path,
		},
	})

	var allow bool
	timedOut := false
	select {
	case allow = <-p.result:
	case <-time.After(w.permissionTimeout):
		// Nobody answered: deny rather than block the agent forever. The
		// modal may have been dismissed without resolving the request.
		timedOut = true
	case <-ctx.Done():
		return acpsdk.RequestPermissionResponse{
			Outcome: acpsdk.RequestPermissionOutcome{
				Cancelled: &acpsdk.RequestPermissionOutcomeCancelled{},
			},
		}, nil
	case <-w.ctx.Done():
		return acpsdk.RequestPermissionResponse{
			Outcome: acpsdk.RequestPermissionOutcome{
				Cancelled: &acpsdk.RequestPermissionOutcomeCancelled{},
			},
		}, nil
	}

	if timedOut {
		slog.Warn("ACP permission request timed out; denying", "toolCall", id)
	}
	option := pickPermissionOption(req.Options, allow)
	w.emit(pubsub.Event[permission.PermissionNotification]{
		Type: pubsub.UpdatedEvent,
		Payload: permission.PermissionNotification{
			SessionID:  string(req.SessionId),
			ToolCallID: id,
			Granted:    allow,
			Denied:     !allow,
		},
	})
	return acpsdk.RequestPermissionResponse{
		Outcome: acpsdk.RequestPermissionOutcome{
			Selected: &acpsdk.RequestPermissionOutcomeSelected{OptionId: option},
		},
	}, nil
}

// pickPermissionOption chooses the option matching the user's decision.
func pickPermissionOption(options []acpsdk.PermissionOption, allow bool) acpsdk.PermissionOptionId {
	want := "reject"
	if allow {
		want = "allow"
	}
	for _, opt := range options {
		if strings.Contains(string(opt.Kind), want) {
			return opt.OptionId
		}
	}
	if len(options) > 0 {
		return options[0].OptionId
	}
	return ""
}

// --- Host context / questions / pinentry / ssh ---

// HostContext returns the zero context: Crush does not know what the host has
// in view.
func (w *ACPWorkspace) HostContext(context.Context) (proto.HostContext, error) {
	return proto.HostContext{}, nil
}

// QuestionAnswer always reports that no batch was pending.
func (w *ACPWorkspace) QuestionAnswer(string, []question.Answer) bool { return false }

// QuestionCancel always reports that no batch was pending.
func (w *ACPWorkspace) QuestionCancel(string) bool { return false }

// PinentryRespond always reports that no prompt was pending.
func (w *ACPWorkspace) PinentryRespond(string, string) bool { return false }

// PinentryCancel always reports that no prompt was pending.
func (w *ACPWorkspace) PinentryCancel(string) bool { return false }

// SSHRespond always reports that no prompt was pending.
func (w *ACPWorkspace) SSHRespond(string, string) bool { return false }

// SSHCancel always reports that no prompt was pending.
func (w *ACPWorkspace) SSHCancel(string) bool { return false }

// --- File tracker ---

// FileTrackerRecordRead remembers that a file was read.
func (w *ACPWorkspace) FileTrackerRecordRead(_ context.Context, sessionID, path string) {
	w.readMu.Lock()
	defer w.readMu.Unlock()
	if w.readFiles[sessionID] == nil {
		w.readFiles[sessionID] = make(map[string]time.Time)
	}
	w.readFiles[sessionID][path] = time.Now()
}

// FileTrackerLastReadTime reports when a file was last read.
func (w *ACPWorkspace) FileTrackerLastReadTime(_ context.Context, sessionID, path string) time.Time {
	w.readMu.Lock()
	defer w.readMu.Unlock()
	return w.readFiles[sessionID][path]
}

// FileTrackerListReadFiles lists the files read in a session.
func (w *ACPWorkspace) FileTrackerListReadFiles(_ context.Context, sessionID string) ([]string, error) {
	w.readMu.Lock()
	defer w.readMu.Unlock()
	out := make([]string, 0, len(w.readFiles[sessionID]))
	for path := range w.readFiles[sessionID] {
		out = append(out, path)
	}
	return out, nil
}

// --- History / LSP ---

// ListSessionHistory is empty: the agent keeps its own history.
func (w *ACPWorkspace) ListSessionHistory(context.Context, string) ([]history.File, error) {
	return nil, nil
}

// LSPStart is a no-op: code intelligence belongs to the agent.
func (w *ACPWorkspace) LSPStart(context.Context, string) {}

// LSPStopAll is a no-op.
func (w *ACPWorkspace) LSPStopAll(context.Context) {}

// LSPGetStates is empty.
func (w *ACPWorkspace) LSPGetStates() map[string]LSPClientInfo { return nil }

// LSPGetDiagnosticCounts returns zero counts.
func (w *ACPWorkspace) LSPGetDiagnosticCounts(string) lsp.DiagnosticCounts {
	return lsp.DiagnosticCounts{}
}

// --- Config ---

// Config returns the loaded configuration so UI panels can render.
func (w *ACPWorkspace) Config() *config.Config { return w.cfg }

// ShouldOnboard reports false: there is nothing to set up locally.
func (w *ACPWorkspace) ShouldOnboard() bool { return false }

// WorkingDir returns the session working directory.
func (w *ACPWorkspace) WorkingDir() string { return w.cwd }

// GitBranch returns an empty branch: the agent owns repository context.
func (w *ACPWorkspace) GitBranch(context.Context) (string, error) { return "", nil }

// Resolver returns the config's variable resolver.
func (w *ACPWorkspace) Resolver() config.VariableResolver {
	if w.store == nil {
		return nil
	}
	return w.store.Resolver()
}

// UpdatePreferredModel switches the agent's model through the session config
// option named "model". The value must be one the agent advertised.
func (w *ACPWorkspace) UpdatePreferredModel(_ config.Scope, _ config.SelectedModelType, model config.SelectedModel) error {
	w.mu.Lock()
	sessionID := w.current
	if sessionID == "" && len(w.order) > 0 {
		sessionID = w.order[len(w.order)-1]
	}
	w.mu.Unlock()
	if sessionID == "" || model.Model == "" {
		return nil
	}
	if _, err := w.client.SetConfigOption(w.ctx, acpsdk.SetSessionConfigOptionRequest{
		ValueId: &acpsdk.SetSessionConfigOptionValueId{
			SessionId: acpsdk.SessionId(sessionID),
			ConfigId:  "model",
			Value:     acpsdk.SessionConfigValueId(model.Model),
		},
	}); err != nil {
		return fmt.Errorf("set model: %w", err)
	}
	w.mu.Lock()
	w.models[sessionID] = model.Model
	w.mu.Unlock()
	return nil
}

// applyConfigOptions records the option values a session starts with.
func (w *ACPWorkspace) applyConfigOptions(sessionID string, options []acpsdk.SessionConfigOption) {
	for _, option := range options {
		if option.Select == nil || string(option.Select.Id) != "model" {
			continue
		}
		w.mu.Lock()
		w.models[sessionID] = string(option.Select.CurrentValue)
		w.mu.Unlock()
	}
}

// SetCompactMode is a no-op.
func (w *ACPWorkspace) SetCompactMode(config.Scope, bool) error { return nil }

// SetProviderAPIKey is a no-op: providers belong to the agent.
func (w *ACPWorkspace) SetProviderAPIKey(config.Scope, string, any) error { return nil }

// SetConfigField is a no-op.
func (w *ACPWorkspace) SetConfigField(config.Scope, string, any) error { return nil }

// SetConfigFields is a no-op.
func (w *ACPWorkspace) SetConfigFields(config.Scope, map[string]any) error { return nil }

// RemoveConfigField is a no-op.
func (w *ACPWorkspace) RemoveConfigField(config.Scope, string) error { return nil }

// ImportCopilot always reports no token.
func (w *ACPWorkspace) ImportCopilot() (*oauth.Token, bool) { return nil, false }

// RefreshOAuthToken is a no-op.
func (w *ACPWorkspace) RefreshOAuthToken(context.Context, config.Scope, string) error {
	return nil
}

// --- Project lifecycle ---

// ProjectNeedsInitialization always reports false.
func (w *ACPWorkspace) ProjectNeedsInitialization() (bool, error) { return false, nil }

// MarkProjectInitialized is a no-op.
func (w *ACPWorkspace) MarkProjectInitialized() error { return nil }

// InitializePrompt returns an empty prompt.
func (w *ACPWorkspace) InitializePrompt() (string, error) { return "", nil }

// ListSkills is empty: the agent advertises its own commands.
func (w *ACPWorkspace) ListSkills(context.Context) ([]skills.CatalogEntry, error) { return nil, nil }

// ReadSkill reports that no skill exists locally.
func (w *ACPWorkspace) ReadSkill(context.Context, string) ([]byte, skills.SkillReadResult, error) {
	return nil, skills.SkillReadResult{}, nil
}

// --- MCP ---

// MCPGetStates is empty: MCP servers belong to the agent.
func (w *ACPWorkspace) MCPGetStates() map[string]mcptools.ClientInfo { return nil }

// MCPRefreshPrompts is a no-op.
func (w *ACPWorkspace) MCPRefreshPrompts(context.Context, string) {}

// MCPRefreshResources is a no-op.
func (w *ACPWorkspace) MCPRefreshResources(context.Context, string) {}

// RefreshMCPTools is a no-op.
func (w *ACPWorkspace) RefreshMCPTools(context.Context, string) {}

// ReadMCPResource returns nothing.
func (w *ACPWorkspace) ReadMCPResource(context.Context, string, string) ([]MCPResourceContents, error) {
	return nil, nil
}

// ListMCPPrompts returns nothing.
func (w *ACPWorkspace) ListMCPPrompts(context.Context) ([]commands.MCPPrompt, error) {
	return nil, nil
}

// GetMCPPrompt returns an empty prompt.
func (w *ACPWorkspace) GetMCPPrompt(string, string, map[string]string) (string, error) {
	return "", nil
}

// EnableDockerMCP is a no-op.
func (w *ACPWorkspace) EnableDockerMCP(context.Context) error { return nil }

// DisableDockerMCP is a no-op.
func (w *ACPWorkspace) DisableDockerMCP() error { return nil }

// MCPServersDisabled returns nothing.
func (w *ACPWorkspace) MCPServersDisabled(context.Context) ([]string, error) { return nil, nil }

// MCPSetServerDisabled is a no-op.
func (w *ACPWorkspace) MCPSetServerDisabled(context.Context, string, bool) error { return nil }

// MCPSetServerConfigDisabled is a no-op.
func (w *ACPWorkspace) MCPSetServerConfigDisabled(context.Context, string, bool) error {
	return nil
}

// MCPServersEnabled returns nothing.
func (w *ACPWorkspace) MCPServersEnabled(context.Context) ([]string, error) { return nil, nil }

// MCPStartServer is a no-op.
func (w *ACPWorkspace) MCPStartServer(context.Context, string) error { return nil }

// MCPAuthenticate is a no-op.
func (w *ACPWorkspace) MCPAuthenticate(context.Context, string) error { return nil }

// MCPPendingAuth returns nothing.
func (w *ACPWorkspace) MCPPendingAuth() []mcptools.PendingAuthServer { return nil }

// MCPAuthURL returns an empty URL.
func (w *ACPWorkspace) MCPAuthURL(string) string { return "" }

// --- Skills toggles ---

// SkillsDisabled returns nothing.
func (w *ACPWorkspace) SkillsDisabled(context.Context) ([]string, error) { return nil, nil }

// SkillSetDisabled is a no-op.
func (w *ACPWorkspace) SkillSetDisabled(context.Context, string, bool) error { return nil }

// SkillsEnabled returns nothing.
func (w *ACPWorkspace) SkillsEnabled(context.Context) ([]string, error) { return nil, nil }

// SkillSetConfigDisabled is a no-op.
func (w *ACPWorkspace) SkillSetConfigDisabled(context.Context, string, bool) error { return nil }

// --- Events ---

// Subscribe forwards agent updates to the TUI until the workspace shuts down.
func (w *ACPWorkspace) Subscribe(program *tea.Program) {
	for {
		select {
		case <-w.ctx.Done():
			return
		case msg := <-w.events:
			if msg != nil {
				program.Send(msg)
			}
		}
	}
}

// Shutdown stops the agent subprocess.
func (w *ACPWorkspace) Shutdown() {
	w.closeOnce.Do(func() {
		w.cancel()
		_ = w.client.Close()
	})
}

// --- ACP update pump ---

// pump consumes session updates for one session and folds them into messages.
func (w *ACPWorkspace) pump(sessionID string) {
	ch, err := w.client.Subscribe(acpsdk.SessionId(sessionID))
	if err != nil {
		return
	}
	for {
		select {
		case <-w.ctx.Done():
			return
		case update, ok := <-ch:
			if !ok {
				return
			}
			w.applyUpdate(sessionID, update)
		}
	}
}

// applyUpdate translates one ACP session update into domain messages.
func (w *ACPWorkspace) applyUpdate(sessionID string, u acpsdk.SessionUpdate) {
	switch {
	case u.AgentMessageChunk != nil:
		text := contentText(u.AgentMessageChunk.Content)
		if text == "" {
			return
		}
		w.appendText(sessionID, message.Assistant, text, false)
	case u.AgentThoughtChunk != nil:
		text := contentText(u.AgentThoughtChunk.Content)
		if text == "" {
			return
		}
		w.appendText(sessionID, message.Assistant, text, true)
	case u.UserMessageChunk != nil:
		// Live prompts are rendered locally; replay rebuilds them.
		if w.isReplaying(sessionID) {
			w.appendReplayUser(sessionID, contentText(u.UserMessageChunk.Content))
		}
	case u.ToolCall != nil:
		w.applyToolCall(sessionID, u.ToolCall)
	case u.ToolCallUpdate != nil:
		w.applyToolCallUpdate(sessionID, u.ToolCallUpdate)
	case u.ConfigOptionUpdate != nil:
		w.applyConfigOptions(sessionID, u.ConfigOptionUpdate.ConfigOptions)
	case u.CurrentModeUpdate != nil:
		w.mu.Lock()
		w.modes[sessionID] = string(u.CurrentModeUpdate.CurrentModeId)
		w.mu.Unlock()
	}
}

// contentText extracts the text of a content block.
func contentText(block acpsdk.ContentBlock) string {
	if block.Text != nil {
		return block.Text.Text
	}
	return ""
}

// lastAssistant returns the index of the assistant message being streamed.
func (w *ACPWorkspace) lastAssistantLocked(sessionID string) int {
	msgs := w.messages[sessionID]
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == message.Assistant {
			return i
		}
	}
	return -1
}

func (w *ACPWorkspace) appendText(sessionID string, role message.MessageRole, text string, reasoning bool) {
	w.mu.Lock()
	var idx int
	if role == message.Assistant {
		idx = w.lastAssistantLocked(sessionID)
	}
	if idx < 0 && w.replay[sessionID] {
		w.messages[sessionID] = append(w.messages[sessionID], message.Message{
			ID:        w.nextID("msg"),
			Role:      message.Assistant,
			SessionID: sessionID,
			CreatedAt: time.Now().UnixMilli(),
		})
		idx = len(w.messages[sessionID]) - 1
	}
	if idx < 0 {
		w.mu.Unlock()
		return
	}
	msg := &w.messages[sessionID][idx]
	updated := false
	for i, part := range msg.Parts {
		if reasoning {
			if rc, ok := part.(message.ReasoningContent); ok {
				rc.Thinking += text
				msg.Parts[i] = rc
				updated = true
			}
		} else if tc, ok := part.(message.TextContent); ok {
			tc.Text += text
			msg.Parts[i] = tc
			updated = true
		}
	}
	if !updated {
		if reasoning {
			msg.Parts = append(msg.Parts, message.ReasoningContent{Thinking: text, StartedAt: time.Now().UnixMilli()})
		} else {
			msg.Parts = append(msg.Parts, message.TextContent{Text: text})
		}
	}
	msg.UpdatedAt = time.Now().UnixMilli()
	snapshot := *msg
	w.mu.Unlock()
	w.emit(pubsub.Event[message.Message]{Type: pubsub.UpdatedEvent, Payload: snapshot})
}

func (w *ACPWorkspace) applyToolCall(sessionID string, call *acpsdk.SessionUpdateToolCall) {
	name := ""
	if call.Name != nil {
		name = *call.Name
	}
	if name == "" {
		name = call.Title
	}
	w.mu.Lock()
	idx := w.lastAssistantLocked(sessionID)
	if idx < 0 {
		w.mu.Unlock()
		return
	}
	msg := &w.messages[sessionID][idx]
	msg.Parts = append(msg.Parts, message.ToolCall{
		ID:          string(call.ToolCallId),
		Name:        name,
		Input:       string(call.RawInput),
		StartedAtMs: time.Now().UnixMilli(),
	})
	msg.UpdatedAt = time.Now().UnixMilli()
	snapshot := *msg
	w.mu.Unlock()
	w.emit(pubsub.Event[message.Message]{Type: pubsub.UpdatedEvent, Payload: snapshot})
}

func (w *ACPWorkspace) applyToolCallUpdate(sessionID string, update *acpsdk.SessionToolCallUpdate) {
	id := string(update.ToolCallId)
	w.mu.Lock()
	idx := w.lastAssistantLocked(sessionID)
	if idx < 0 {
		w.mu.Unlock()
		return
	}
	msg := &w.messages[sessionID][idx]
	var name string
	var isError bool
	out := ""
	if raw, ok := update.RawOutput.Value(); ok && len(raw) > 0 {
		out = string(raw)
	}
	for i, part := range msg.Parts {
		if tc, ok := part.(message.ToolCall); ok && tc.ID == id {
			tc.Finished = true
			msg.Parts[i] = tc
			name = tc.Name
		}
	}
	if name == "" {
		if v, ok := update.Title.Value(); ok {
			name = v
		}
	}
	if v, ok := update.Status.Value(); ok && strings.Contains(strings.ToLower(string(v)), "fail") {
		isError = true
	}
	msg.Parts = append(msg.Parts, message.ToolResult{
		ToolCallID:   id,
		Name:         name,
		Content:      out,
		IsError:      isError,
		FinishedAtMs: time.Now().UnixMilli(),
	})
	msg.UpdatedAt = time.Now().UnixMilli()
	snapshot := *msg
	w.mu.Unlock()
	w.emit(pubsub.Event[message.Message]{Type: pubsub.UpdatedEvent, Payload: snapshot})
}

// isReplaying reports whether a session is still being rebuilt from
// session/load.
func (w *ACPWorkspace) isReplaying(sessionID string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.replay[sessionID]
}

// ensureLoaded replays a session's history from the agent the first time the
// UI opens it, then keeps streaming its updates.
func (w *ACPWorkspace) ensureLoaded(ctx context.Context, sessionID string) {
	w.mu.Lock()
	if w.loaded[sessionID] {
		w.mu.Unlock()
		return
	}
	w.loaded[sessionID] = true
	w.replay[sessionID] = true
	w.mu.Unlock()

	if _, err := w.client.LoadSession(ctx, acpsdk.LoadSessionRequest{
		SessionId:  acpsdk.SessionId(sessionID),
		Cwd:        w.cwd,
		McpServers: []acpsdk.McpServer{},
	}); err != nil {
		slog.Warn("ACP load session failed", "error", err, "sessionId", sessionID)
	}
	go w.pump(sessionID)
}

// mergeAgentSessions adds sessions the agent reports to the local list.
func (w *ACPWorkspace) mergeAgentSessions(ctx context.Context) {
	resp, err := w.client.ListSessions(ctx, acpsdk.ListSessionsRequest{})
	if err != nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, info := range resp.Sessions {
		id := string(info.SessionId)
		if _, ok := w.sessions[id]; ok {
			continue
		}
		title := ""
		if info.Title != nil {
			title = *info.Title
		}
		w.sessions[id] = session.Session{ID: id, Title: title}
		w.order = append(w.order, id)
	}
}

// appendReplayUser rebuilds one user message and the assistant message that
// answers it while replaying session history.
func (w *ACPWorkspace) appendReplayUser(sessionID, text string) {
	if text == "" {
		return
	}
	user := message.Message{
		ID:        w.nextID("msg"),
		Role:      message.User,
		SessionID: sessionID,
		Parts:     []message.ContentPart{message.TextContent{Text: text}},
		CreatedAt: time.Now().UnixMilli(),
	}
	assistant := message.Message{
		ID:        w.nextID("msg"),
		Role:      message.Assistant,
		SessionID: sessionID,
		CreatedAt: time.Now().UnixMilli(),
	}
	w.mu.Lock()
	w.messages[sessionID] = append(w.messages[sessionID], user, assistant)
	w.mu.Unlock()
	w.emit(pubsub.Event[message.Message]{Type: pubsub.CreatedEvent, Payload: user})
	w.emit(pubsub.Event[message.Message]{Type: pubsub.CreatedEvent, Payload: assistant})
}

// permissionTimeoutFromEnv reads ACP_PERMISSION_TIMEOUT_SECONDS, defaulting
// to two minutes.
func permissionTimeoutFromEnv() time.Duration {
	if v := os.Getenv("ACP_PERMISSION_TIMEOUT_SECONDS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return time.Duration(n) * time.Second
		}
	}
	return 2 * time.Minute
}

// IsACPFrontend reports whether the workspace is driven by an external ACP
// agent. Crush-local panels (LSP, MCP, skills) have no data in that mode, so
// frontends hide them instead of rendering empty sections.
func IsACPFrontend(ws Workspace) bool {
	_, ok := ws.(*ACPWorkspace)
	return ok
}

// ensure catwalk stays an import until model reporting lands.
var _ catwalk.Model
