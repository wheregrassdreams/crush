package acpclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	acp "github.com/coder/acp-go-sdk"
)

// acpErrorResourceNotFound is JSON-RPC "Resource not found" (-32002). The SDK
// exposes no named error for it, so the code is compared directly.
const acpErrorResourceNotFound = -32002

// ElicitationHandler answers an elicitation/create request from an external
// Agent. The handler owns all user interaction and validation.
type ElicitationHandler func(context.Context, acp.CreateElicitationRequest) (acp.CreateElicitationResponse, error)

// PermissionHandler answers a session/request_permission request from an
// external Agent. Canceling the context means the turn was cancelled.
type PermissionHandler func(context.Context, acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error)

// ClientOption configures a Client.
type ClientOption func(*Client)

// WithCWD sets the working directory for new sessions.
func WithCWD(dir string) ClientOption {
	return func(c *Client) { c.cwd = dir }
}

// WithAutoAllowPermissions causes permission requests to be approved automatically.
func WithAutoAllowPermissions() ClientOption {
	return func(c *Client) { c.autoAllow = true }
}

// WithSystemPrompt sets an append-only system prompt for new sessions. It is
// sent only when the agent advertises sessionCapabilities.systemPrompt during
// initialize; otherwise the option is dropped with one warning, because
// sending it unadvertised violates the protocol.
func WithSystemPrompt(text string) ClientOption {
	return func(c *Client) { c.systemPrompt = text }
}

// WithLogger sets the logger used by the client. Defaults to slog.Default.
func WithLogger(l *slog.Logger) ClientOption {
	return func(c *Client) {
		if l != nil {
			c.log = l
		}
	}
}

// WithFrameLogger captures every JSON-RPC frame on the agent stdio transport
// to a JSONL file. It is enabled by CRUSH_ACP_LOG in `crush acp connect`.
func WithFrameLogger(l *FrameLogger) ClientOption {
	return func(c *Client) { c.frameLogger = l }
}

// WithElicitationHandler installs the client-side elicitation UI handler.
func WithElicitationHandler(handler ElicitationHandler) ClientOption {
	return func(c *Client) { c.elicitationHandler = handler }
}

// WithPermissionHandler installs the client-side permission UI handler.
func WithPermissionHandler(handler PermissionHandler) ClientOption {
	return func(c *Client) { c.permissionHandler = handler }
}

// WithStderrLog redirects the agent's stderr to path (created/appended) while
// still keeping the last lines in memory for exit diagnostics. The workspace
// points it at <data-dir>/logs/acp-agent-stderr.log so a crashing agent never
// writes raw output over the TUI.
func WithStderrLog(path string) ClientOption {
	return func(c *Client) { c.stderrLogPath = path }
}

// WithStderrWriter redirects the agent's stderr to w. It takes precedence over
// WithStderrLog and is mainly useful for tests and embedding callers.
func WithStderrWriter(w io.Writer) ClientOption {
	return func(c *Client) { c.stderrWriter = w }
}

// ExitHandler observes the agent subprocess exit. It runs on the client's
// wait goroutine after the exit code and stderr tail have been captured.
type ExitHandler func(ProcessExit)

// WithExitHandler installs a callback for the agent process exit. The callback
// is invoked once, even when the process fails to start.
func WithExitHandler(handler ExitHandler) ClientOption {
	return func(c *Client) { c.exitHandler = handler }
}

// ProcessExit describes how the agent subprocess ended. It implements error
// so Start can return it and callers can extract the exit code and stderr
// diagnostics with errors.As.
type ProcessExit struct {
	// Err is the process wait error, or the launch error when the process
	// never started. Nil means the agent exited cleanly with ExitCode 0.
	Err error
	// ExitCode is the process status, or -1 when unavailable (for example a
	// signal or a launch failure).
	ExitCode int
	// StderrTail holds the last lines the agent wrote to stderr.
	StderrTail []string
}

func (e ProcessExit) Error() string {
	switch {
	case e.Err != nil:
		return fmt.Sprintf("agent exited: %v", e.Err)
	case e.ExitCode > 0:
		return fmt.Sprintf("agent exited: exit code %d", e.ExitCode)
	case e.ExitCode == 0:
		return "agent exited: exit code 0"
	default:
		return "agent exited unexpectedly"
	}
}

func (e ProcessExit) Unwrap() error { return e.Err }

type permissionWaiter struct {
	cancel     context.CancelFunc
	cancelOnce sync.Once
	cancelled  chan struct{}
}

// Client drives an external ACP agent over stdio.
type Client struct {
	conn      *acp.ClientSideConnection
	cmd       *exec.Cmd
	pipeIn    io.WriteCloser // agent stdin pipe (our writer)
	pipeOut   io.ReadCloser  // agent stdout pipe (our reader)
	log       *slog.Logger
	cwd       string
	autoAllow bool
	mu        sync.Mutex

	stderr        *stderrCapture
	stderrFile    *os.File
	stderrClose   sync.Once
	stderrLogPath string
	stderrWriter  io.Writer

	exitHandler  ExitHandler
	exitDone     chan struct{}
	exitMu       sync.Mutex
	exit         ProcessExit
	exitRecorded bool
	started      bool

	frameLogger         *FrameLogger
	systemPrompt        string
	systemPromptOK      bool
	promptWarnOnce      sync.Once
	elicitationHandler  ElicitationHandler
	permissionHandler   PermissionHandler
	terminals           *terminalRegistry
	terminalSeq         atomic.Uint64
	elicitations        map[acp.ElicitationId]struct{}
	permissionMu        sync.Mutex
	permissionWaiters   map[acp.SessionId]map[*permissionWaiter]struct{}
	permissionCancelled map[acp.SessionId]struct{}

	// Per-session update channels and the updates that arrived before a
	// subscriber existed. Agents commonly advertise slash commands right
	// after session/new, before the client has registered its channel.
	sessMu         sync.Mutex
	sessionChs     map[acp.SessionId]chan acp.SessionUpdate
	pendingUpdates map[acp.SessionId][]acp.SessionUpdate
	// captures holds the replay updates of one session/load in flight. The
	// agent sends them as notifications, so they must be collected here
	// instead of racing the live channel.
	captures map[acp.SessionId]*replayCapture
}

// replayCapture collects the updates an agent sends while session/load
// replays a transcript.
type replayCapture struct {
	updates []acp.SessionUpdate
}

// NewClient prepares an external ACP agent process and returns a Client ready
// to drive it. The context bounds the subprocess, so both the caller and its
// cancellation propagate to the agent. Call Start before using other methods.
func NewClient(ctx context.Context, agentPath string, args []string, opts ...ClientOption) (*Client, error) {
	c := &Client{
		cwd:                 ".",
		log:                 slog.Default(),
		sessionChs:          make(map[acp.SessionId]chan acp.SessionUpdate),
		pendingUpdates:      make(map[acp.SessionId][]acp.SessionUpdate),
		captures:            make(map[acp.SessionId]*replayCapture),
		terminals:           newTerminalRegistry(),
		elicitations:        make(map[acp.ElicitationId]struct{}),
		permissionWaiters:   make(map[acp.SessionId]map[*permissionWaiter]struct{}),
		permissionCancelled: make(map[acp.SessionId]struct{}),
		exitDone:            make(chan struct{}),
	}
	for _, opt := range opts {
		opt(c)
	}

	// Resolve a bare command name before starting so a missing agent reports
	// the binary, not an opaque stdio failure after the handshake begins.
	if !strings.ContainsAny(agentPath, `/\`) {
		if _, err := exec.LookPath(agentPath); err != nil {
			return nil, fmt.Errorf("find ACP agent %q: %w", agentPath, err)
		}
	}

	cmd := exec.CommandContext(ctx, agentPath, args...)
	c.stderr = c.configureStderr()
	cmd.Stderr = c.stderr

	in, err := cmd.StdinPipe()
	if err != nil {
		c.closeStderrFile()
		return nil, fmt.Errorf("stdin pipe: %w", err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		c.closeStderrFile()
		return nil, fmt.Errorf("stdout pipe: %w", err)
	}

	impl := &crushClient{client: c}
	var connIn io.Writer = in
	var connOut io.Reader = out
	if c.frameLogger != nil {
		connIn = c.frameLogger.Writer(in)
		connOut = c.frameLogger.Reader(out)
	}
	c.conn = acp.NewClientSideConnection(impl, connIn, connOut)
	c.pipeIn = in
	c.pipeOut = out
	c.cmd = cmd

	return c, nil
}

// configureStderr builds the agent stderr destination: an explicit writer or
// the CRUSH_ACP_STDERR passthrough override, else the log file when one was
// configured, else the bounded in-memory ring alone.
func (c *Client) configureStderr() *stderrCapture {
	var dest io.Writer
	switch {
	case c.stderrWriter != nil:
		dest = c.stderrWriter
	case passthroughAgentStderr():
		dest = os.Stderr
	case c.stderrLogPath != "":
		if err := os.MkdirAll(filepath.Dir(c.stderrLogPath), 0o755); err != nil {
			c.log.Warn("ACP client: could not create agent stderr log directory; capturing in memory only",
				"path", c.stderrLogPath, "err", err)
		} else if f, err := os.OpenFile(c.stderrLogPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); err != nil {
			c.log.Warn("ACP client: could not open agent stderr log; capturing in memory only",
				"path", c.stderrLogPath, "err", err)
		} else {
			c.stderrFile = f
			dest = f
		}
	}
	return newStderrCapture(dest, maxAgentStderrLines)
}

// StderrTail returns the last lines the agent wrote to stderr.
func (c *Client) StderrTail() []string {
	if c == nil || c.stderr == nil {
		return nil
	}
	return c.stderr.Tail()
}

// Launch starts the agent subprocess and begins capturing its exit status. It
// returns as soon as the process has started; use Wait, Start or an exit
// handler to observe when it ends.
func (c *Client) Launch() error {
	c.mu.Lock()
	if c.started {
		c.mu.Unlock()
		return errors.New("agent process already started")
	}
	c.started = true
	c.mu.Unlock()

	if err := c.cmd.Start(); err != nil {
		exit := ProcessExit{
			Err:        fmt.Errorf("start agent: %w", err),
			ExitCode:   -1,
			StderrTail: c.StderrTail(),
		}
		c.recordExit(exit)
		return exit
	}
	c.log.Info("ACP client: agent process started", "pid", c.cmd.Process.Pid)

	go func() {
		exit := ProcessExit{ExitCode: -1}
		err := c.cmd.Wait()
		if err != nil {
			exit.Err = err
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				exit.ExitCode = ee.ExitCode()
			}
		} else {
			exit.ExitCode = 0
		}
		exit.StderrTail = c.StderrTail()
		c.recordExit(exit)
	}()
	return nil
}

// recordExit stores the exit outcome once, closes the session update channels
// so pumps stop, and invokes the exit handler.
func (c *Client) recordExit(exit ProcessExit) {
	c.exitMu.Lock()
	if c.exitRecorded {
		c.exitMu.Unlock()
		return
	}
	c.exitRecorded = true
	c.exit = exit
	close(c.exitDone)
	handler := c.exitHandler
	c.exitMu.Unlock()

	c.closeSessionChannels()
	c.closeStderrFile()
	if exit.Err != nil {
		c.log.Warn("ACP client: agent exited with error",
			"err", exit.Err, "exitCode", exit.ExitCode, "stderrTail", exit.StderrTail)
	} else {
		c.log.Info("ACP client: agent exited", "exitCode", exit.ExitCode)
	}
	if handler != nil {
		handler(exit)
	}
}

// Wait blocks until the agent process has exited and returns its exit info.
func (c *Client) Wait() ProcessExit {
	if c == nil || c.exitDone == nil {
		return ProcessExit{Err: errors.New("agent not started"), ExitCode: -1}
	}
	<-c.exitDone
	c.exitMu.Lock()
	defer c.exitMu.Unlock()
	return c.exit
}

// Exit returns the recorded process exit without blocking.
func (c *Client) Exit() (ProcessExit, bool) {
	if c == nil || c.exitDone == nil {
		return ProcessExit{}, false
	}
	select {
	case <-c.exitDone:
		return c.Wait(), true
	default:
		return ProcessExit{}, false
	}
}

// Start launches the agent subprocess and blocks until it exits or ctx is
// cancelled. A process exit (normal or abnormal) is reported as a
// ProcessExit error; cancellation reports ctx.Err().
func (c *Client) Start(ctx context.Context) error {
	if err := c.Launch(); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		_ = c.pipeIn.Close()
		return ctx.Err()
	case <-c.exitDone:
		return c.Wait()
	}
}

// closeSessionChannels closes and removes every live session update channel.
// It is idempotent: a second call sees an empty map.
func (c *Client) closeSessionChannels() {
	c.sessMu.Lock()
	for id, ch := range c.sessionChs {
		close(ch)
		delete(c.sessionChs, id)
	}
	c.pendingUpdates = make(map[acp.SessionId][]acp.SessionUpdate)
	c.sessMu.Unlock()
}

// Close shuts down the client gracefully.
func (c *Client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.closeSessionChannels()
	c.cancelPermissionRequests("")

	if c.cmd != nil && c.cmd.Process != nil {
		if err := c.cmd.Process.Signal(os.Interrupt); err != nil {
			c.log.Warn("ACP client: failed to send interrupt", "err", err)
		}
	}
	c.closeStderrFile()
	return nil
}

// closeStderrFile closes the optional stderr log file once.
func (c *Client) closeStderrFile() {
	if c.stderrFile != nil {
		c.stderrClose.Do(func() { _ = c.stderrFile.Close() })
	}
}

// Initialize sends the ACP initialize request and returns the agent's response.
func (c *Client) Initialize(ctx context.Context, req acp.InitializeRequest) (acp.InitializeResponse, error) {
	resp, err := c.conn.Initialize(ctx, req)
	if err != nil {
		return acp.InitializeResponse{}, fmt.Errorf("initialize: %w", err)
	}
	agentName := ""
	if resp.AgentInfo != nil {
		agentName = resp.AgentInfo.Name
	}
	// The spec forbids sending a system prompt unless the agent advertises
	// support for it, so remember what it said.
	c.systemPromptOK = resp.AgentCapabilities.SessionCapabilities.SystemPrompt != nil
	c.log.Info("ACP client: initialized", "version", resp.ProtocolVersion, "agent", agentName)
	return resp, nil
}

// NewSession creates a new session with the agent.
func (c *Client) NewSession(ctx context.Context, req acp.NewSessionRequest) (acp.NewSessionResponse, error) {
	c.clearPermissionCancel("")
	if req.SystemPrompt == nil && c.systemPrompt != "" {
		if c.systemPromptOK {
			req.SystemPrompt = &acp.SystemPrompt{
				Mode:    acp.SystemPromptModeAppend,
				Content: []acp.ContentBlock{acp.TextBlock(c.systemPrompt)},
			}
		} else {
			c.promptWarnOnce.Do(func() {
				c.log.Warn("ACP agent does not accept systemPrompt; the client system prompt is not sent")
			})
		}
	}
	resp, err := c.conn.NewSession(ctx, req)
	if err != nil {
		return acp.NewSessionResponse{}, fmt.Errorf("new session: %w", err)
	}
	c.sessMu.Lock()
	ch := make(chan acp.SessionUpdate, 64)
	c.sessionChs[resp.SessionId] = ch
	c.sessMu.Unlock()
	c.clearPermissionCancel(resp.SessionId)
	c.log.Info("ACP client: new session", "sessionId", resp.SessionId)
	return resp, nil
}

// ForkSession creates a new session from an existing session's context. It
// wraps the unstable session/fork method, which an agent must advertise
// through sessionCapabilities.fork before the workspace calls it.
//
// The new session gets its own live update channel here, before the caller
// subscribes. Agents may announce commands or a mode immediately after the
// response, and those updates would otherwise be dropped.
func (c *Client) ForkSession(ctx context.Context, req acp.UnstableForkSessionRequest) (acp.UnstableForkSessionResponse, error) {
	c.clearPermissionCancel("")
	if req.SystemPrompt == nil && c.systemPrompt != "" {
		if c.systemPromptOK {
			req.SystemPrompt = &acp.SystemPrompt{
				Mode:    acp.SystemPromptModeAppend,
				Content: []acp.ContentBlock{acp.TextBlock(c.systemPrompt)},
			}
		} else {
			c.promptWarnOnce.Do(func() {
				c.log.Warn("ACP agent does not accept systemPrompt; the client system prompt is not sent")
			})
		}
	}
	resp, err := c.conn.UnstableForkSession(ctx, req)
	if err != nil {
		return acp.UnstableForkSessionResponse{}, fmt.Errorf("fork session: %w", err)
	}
	c.sessMu.Lock()
	if _, ok := c.sessionChs[resp.SessionId]; !ok {
		c.sessionChs[resp.SessionId] = make(chan acp.SessionUpdate, 64)
	}
	c.sessMu.Unlock()
	c.clearPermissionCancel(resp.SessionId)
	c.log.Info("ACP client: forked session", "sessionId", resp.SessionId, "sourceSessionId", req.SessionId)
	return resp, nil
}

// ListSessions lists active sessions on the agent.
func (c *Client) ListSessions(ctx context.Context, req acp.ListSessionsRequest) (acp.ListSessionsResponse, error) {
	return c.conn.ListSessions(ctx, req)
}

// LoadSessionReplay resumes an existing session and returns the updates the
// agent replays instead of pushing them through the live update channel. The
// SDK finishes handling every notification that precedes the load response
// before the call returns, so the returned slice is the complete transcript
// and the caller can apply it in order without racing live traffic.
//
// The live channel is registered before the call as well: updates that arrive
// after the response but before the caller subscribes wait there.
func (c *Client) LoadSessionReplay(ctx context.Context, req acp.LoadSessionRequest) (acp.LoadSessionResponse, []acp.SessionUpdate, error) {
	c.sessMu.Lock()
	if c.captures == nil {
		c.captures = make(map[acp.SessionId]*replayCapture)
	}
	c.captures[req.SessionId] = &replayCapture{}
	if _, ok := c.sessionChs[req.SessionId]; !ok {
		c.sessionChs[req.SessionId] = make(chan acp.SessionUpdate, 256)
	}
	c.sessMu.Unlock()

	resp, err := c.conn.LoadSession(ctx, req)

	c.sessMu.Lock()
	capture := c.captures[req.SessionId]
	delete(c.captures, req.SessionId)
	c.sessMu.Unlock()

	if err != nil {
		return acp.LoadSessionResponse{}, nil, fmt.Errorf("load session: %w", err)
	}
	c.clearPermissionCancel(req.SessionId)
	return resp, capture.updates, nil
}

// ResumeSession reattaches to a session the agent already knows about,
// without replaying its transcript. Agents that advertise
// sessionCapabilities.resume (DSH, for example) use this instead of
// session/load. The live update channel is registered before the call, so
// updates sent right after the response are not lost.
func (c *Client) ResumeSession(ctx context.Context, req acp.ResumeSessionRequest) (acp.ResumeSessionResponse, error) {
	c.sessMu.Lock()
	if _, ok := c.sessionChs[req.SessionId]; !ok {
		c.sessionChs[req.SessionId] = make(chan acp.SessionUpdate, 64)
	}
	c.sessMu.Unlock()

	resp, err := c.conn.ResumeSession(ctx, req)
	if err != nil {
		return acp.ResumeSessionResponse{}, fmt.Errorf("resume session: %w", err)
	}
	c.clearPermissionCancel(req.SessionId)
	c.log.Info("ACP client: resumed session", "sessionId", req.SessionId)
	return resp, nil
}

// SetMode switches the session to another agent-advertised mode.
func (c *Client) SetMode(ctx context.Context, req acp.SetSessionModeRequest) (acp.SetSessionModeResponse, error) {
	return c.conn.SetSessionMode(ctx, req)
}

// SetConfigOption sets a session config option, such as the model.
func (c *Client) SetConfigOption(ctx context.Context, req acp.SetSessionConfigOptionRequest) (acp.SetSessionConfigOptionResponse, error) {
	return c.conn.SetSessionConfigOption(ctx, req)
}

// Authenticate runs one authentication method the agent advertised during
// initialize. The agent owns the flow, so this may block for a while.
func (c *Client) Authenticate(ctx context.Context, req acp.AuthenticateRequest) (acp.AuthenticateResponse, error) {
	resp, err := c.conn.Authenticate(ctx, req)
	if err != nil {
		return acp.AuthenticateResponse{}, fmt.Errorf("authenticate: %w", err)
	}
	c.log.Info("ACP client: authenticated", "method", req.MethodId)
	return resp, nil
}

// CloseSession closes an existing session.
func (c *Client) CloseSession(ctx context.Context, req acp.CloseSessionRequest) error {
	_, err := c.conn.CloseSession(ctx, req)
	if err != nil {
		return fmt.Errorf("close session: %w", err)
	}
	c.forgetSession(req.SessionId)
	return nil
}

// DeleteSession permanently removes an existing session on the agent.
func (c *Client) DeleteSession(ctx context.Context, req acp.DeleteSessionRequest) (acp.DeleteSessionResponse, error) {
	resp, err := c.conn.DeleteSession(ctx, req)
	if err != nil {
		return acp.DeleteSessionResponse{}, fmt.Errorf("delete session: %w", err)
	}
	c.forgetSession(req.SessionId)
	return resp, nil
}

// forgetSession drops the local per-session state after a session is closed
// or deleted on the agent.
func (c *Client) forgetSession(id acp.SessionId) {
	c.sessMu.Lock()
	if ch, ok := c.sessionChs[id]; ok {
		close(ch)
		delete(c.sessionChs, id)
	}
	delete(c.pendingUpdates, id)
	c.sessMu.Unlock()
	c.cancelPermissionRequests(id)
	c.clearPermissionCancel(id)
}

// Cancel cancels an ongoing prompt turn for the given session.
func (c *Client) Cancel(ctx context.Context, req acp.CancelNotification) error {
	c.cancelPermissionRequests(req.SessionId)
	return c.conn.Cancel(ctx, req)
}

// Prompt sends a prompt to the agent and waits for the response.
func (c *Client) Prompt(ctx context.Context, req acp.PromptRequest) (acp.PromptResponse, error) {
	c.clearPermissionCancel(req.SessionId)
	resp, err := c.conn.Prompt(ctx, req)
	if err != nil {
		return acp.PromptResponse{}, fmt.Errorf("prompt: %w", err)
	}
	c.log.Info("ACP client: prompt done", "sessionId", req.SessionId, "stopReason", resp.StopReason)
	return resp, nil
}

// Subscribe returns a channel that receives session updates for the given session.
// The caller is responsible for draining the channel. The channel is closed when
// the session is closed or the client disconnects.
func (c *Client) Subscribe(sessionID acp.SessionId) (<-chan acp.SessionUpdate, error) {
	c.sessMu.Lock()
	defer c.sessMu.Unlock()
	ch, ok := c.sessionChs[sessionID]
	if !ok {
		return nil, fmt.Errorf("no session %s", sessionID)
	}
	// Deliver anything the agent announced before this subscriber
	// existed, so an early available_commands_update is not lost.
	for _, update := range c.pendingUpdates[sessionID] {
		select {
		case ch <- update:
		default:
		}
	}
	delete(c.pendingUpdates, sessionID)
	return ch, nil
}

// --- acp.Client implementation (callbacks from agent) ---

type crushClient struct {
	client *Client
}

func (c *Client) connDone() <-chan struct{} {
	if c.conn == nil {
		return nil
	}
	return c.conn.Done()
}

func (cc *crushClient) SessionUpdate(_ context.Context, params acp.SessionNotification) error {
	cc.client.sessMu.Lock()
	if capture, ok := cc.client.captures[params.SessionId]; ok {
		capture.updates = append(capture.updates, params.Update)
		cc.client.sessMu.Unlock()
		return nil
	}
	ch, ok := cc.client.sessionChs[params.SessionId]
	if !ok {
		// Hold the update until someone subscribes. The agent may be
		// announcing commands before session/new even returned. The
		// buffer is bounded like the live channel; an agent that floods
		// an unknown session cannot grow it without limit.
		const maxPending = 64
		pending := cc.client.pendingUpdates[params.SessionId]
		if len(pending) >= maxPending {
			pending = pending[len(pending)-maxPending+1:]
		}
		cc.client.pendingUpdates[params.SessionId] = append(pending, params.Update)
		cc.client.sessMu.Unlock()
		return nil
	}
	// Send while holding sessMu: closeSessionChannels closes channels under
	// the same lock, so an exit cannot close ch between unlock and send.
	select {
	case ch <- params.Update:
	default:
		// Drop updates if the buffer is full.
	}
	cc.client.sessMu.Unlock()
	return nil
}

func (cc *crushClient) RequestPermission(ctx context.Context, params acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	return cc.client.requestPermission(ctx, params)
}

func (c *Client) requestPermission(ctx context.Context, params acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	c.log.Info("ACP client: permission requested", "sessionId", params.SessionId, "toolCall", params.ToolCall.Title)
	c.permissionMu.Lock()
	_, cancelled := c.permissionCancelled[params.SessionId]
	c.permissionMu.Unlock()
	if cancelled {
		return cancelledPermission(), nil
	}
	if c.permissionHandler == nil {
		return c.immediatePermission(params), nil
	}

	handlerCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	waiter := &permissionWaiter{cancel: cancel, cancelled: make(chan struct{})}
	type result struct {
		resp acp.RequestPermissionResponse
		err  error
	}
	answered := make(chan result, 1)

	c.permissionMu.Lock()
	if c.permissionWaiters[params.SessionId] == nil {
		c.permissionWaiters[params.SessionId] = make(map[*permissionWaiter]struct{})
	}
	c.permissionWaiters[params.SessionId][waiter] = struct{}{}
	c.permissionMu.Unlock()
	defer func() {
		c.permissionMu.Lock()
		delete(c.permissionWaiters[params.SessionId], waiter)
		if len(c.permissionWaiters[params.SessionId]) == 0 {
			delete(c.permissionWaiters, params.SessionId)
		}
		c.permissionMu.Unlock()
	}()

	go func() {
		resp, err := c.permissionHandler(handlerCtx, params)
		answered <- result{resp: resp, err: err}
	}()

	done := c.connDone()
	select {
	case res := <-answered:
		select {
		case <-waiter.cancelled:
			return cancelledPermission(), nil
		default:
		}
		if handlerCtx.Err() != nil {
			return cancelledPermission(), nil
		}
		return res.resp, res.err
	case <-waiter.cancelled:
		return cancelledPermission(), nil
	case <-ctx.Done():
		return cancelledPermission(), nil
	case <-done:
		return cancelledPermission(), nil
	}
}

func (c *Client) immediatePermission(params acp.RequestPermissionRequest) acp.RequestPermissionResponse {
	if c.autoAllow {
		c.log.Info("ACP client: auto-allowing permission")
		var chosen acp.PermissionOptionId
		for _, opt := range params.Options {
			if opt.Kind == acp.PermissionOptionKindAllowOnce || opt.Kind == acp.PermissionOptionKindAllowAlways {
				chosen = opt.OptionId
				break
			}
		}
		return acp.RequestPermissionResponse{
			Outcome: acp.NewRequestPermissionOutcomeSelected(chosen),
		}
	}
	// Default: allow once on first option.
	if len(params.Options) > 0 {
		return acp.RequestPermissionResponse{
			Outcome: acp.NewRequestPermissionOutcomeSelected(params.Options[0].OptionId),
		}
	}
	return cancelledPermission()
}

func cancelledPermission() acp.RequestPermissionResponse {
	return acp.RequestPermissionResponse{
		Outcome: acp.NewRequestPermissionOutcomeCancelled(),
	}
}

func (c *Client) cancelPermissionRequests(sessionID acp.SessionId) {
	c.permissionMu.Lock()
	if sessionID == "" {
		for id, waiters := range c.permissionWaiters {
			c.cancelWaitersLocked(waiters)
			delete(c.permissionWaiters, id)
		}
		c.permissionCancelled = make(map[acp.SessionId]struct{})
	} else {
		c.cancelWaitersLocked(c.permissionWaiters[sessionID])
		delete(c.permissionWaiters, sessionID)
		c.permissionCancelled[sessionID] = struct{}{}
	}
	c.permissionMu.Unlock()
}

func (c *Client) cancelWaitersLocked(waiters map[*permissionWaiter]struct{}) {
	for waiter := range waiters {
		waiter.cancelOnce.Do(func() {
			close(waiter.cancelled)
			waiter.cancel()
		})
	}
}

func (c *Client) clearPermissionCancel(sessionID acp.SessionId) {
	c.permissionMu.Lock()
	if sessionID == "" {
		c.permissionCancelled = make(map[acp.SessionId]struct{})
	} else {
		delete(c.permissionCancelled, sessionID)
	}
	c.permissionMu.Unlock()
}

func (cc *crushClient) ReadTextFile(_ context.Context, params acp.ReadTextFileRequest) (acp.ReadTextFileResponse, error) {
	data, err := os.ReadFile(params.Path)
	if err != nil {
		// A missing file is a referenced resource that does not exist, which
		// the spec answers with -32002 rather than a generic failure
		// (error.md:38,60).
		if errors.Is(err, fs.ErrNotExist) {
			return acp.ReadTextFileResponse{}, acp.NewRequestError(
				acpErrorResourceNotFound,
				"Resource not found",
				map[string]any{"path": params.Path},
			)
		}
		return acp.ReadTextFileResponse{}, fmt.Errorf("read file: %w", err)
	}
	content := string(data)
	if params.Line != nil || params.Limit != nil {
		lines := strings.Split(content, "\n")
		start := int64(0)
		if params.Line != nil {
			start = *params.Line - 1
			if start < 0 {
				start = 0
			}
		}
		end := int64(len(lines))
		if params.Limit != nil {
			end = start + *params.Limit
			if end > int64(len(lines)) {
				end = int64(len(lines))
			}
		}
		if start > int64(len(lines)) {
			start = int64(len(lines))
		}
		content = strings.Join(lines[start:end], "\n")
	}
	return acp.ReadTextFileResponse{Content: content}, nil
}

func (cc *crushClient) WriteTextFile(_ context.Context, params acp.WriteTextFileRequest) (acp.WriteTextFileResponse, error) {
	dir := params.Path
	if i := strings.LastIndex(dir, "/"); i >= 0 {
		dir = dir[:i]
	}
	if dir == "" {
		dir = "."
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return acp.WriteTextFileResponse{}, fmt.Errorf("mkdir: %w", err)
	}
	if err := os.WriteFile(params.Path, []byte(params.Content), 0o644); err != nil {
		return acp.WriteTextFileResponse{}, fmt.Errorf("write file: %w", err)
	}
	return acp.WriteTextFileResponse{}, nil
}

func (cc *crushClient) CreateTerminal(ctx context.Context, params acp.CreateTerminalRequest) (acp.CreateTerminalResponse, error) {
	cwd := cc.client.cwd
	if params.Cwd != nil {
		cwd = *params.Cwd
	}
	if !filepath.IsAbs(cwd) {
		return acp.CreateTerminalResponse{}, acp.NewInvalidParams(map[string]any{"cwd": cwd})
	}
	if !withinRoot(cwd, cc.client.cwd) {
		return acp.CreateTerminalResponse{}, acp.NewInvalidParams(map[string]any{"cwd": cwd})
	}
	id := acp.TerminalId(fmt.Sprintf("term-%d", cc.client.terminalSeq.Add(1)))
	if _, err := cc.client.terminals.create(ctx, id, params.Command, params.Args, params.Env, cwd, params.OutputByteLimit); err != nil {
		return acp.CreateTerminalResponse{}, err
	}
	return acp.CreateTerminalResponse{TerminalId: id}, nil
}

func terminalNotFound(id acp.TerminalId) error {
	return acp.NewRequestError(-32002, "Terminal not found", map[string]any{"terminalId": string(id)})
}

func withinRoot(target, root string) bool {
	if root == "" {
		return true
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return false
	}
	targetAbs, err := filepath.Abs(target)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(rootAbs, targetAbs)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (cc *crushClient) KillTerminal(_ context.Context, params acp.KillTerminalRequest) (acp.KillTerminalResponse, error) {
	if !cc.client.terminals.kill(params.TerminalId) {
		return acp.KillTerminalResponse{}, terminalNotFound(params.TerminalId)
	}
	return acp.KillTerminalResponse{}, nil
}

func (cc *crushClient) TerminalOutput(_ context.Context, params acp.TerminalOutputRequest) (acp.TerminalOutputResponse, error) {
	output, truncated, status, ok := cc.client.terminals.output(params.TerminalId)
	if !ok {
		return acp.TerminalOutputResponse{}, terminalNotFound(params.TerminalId)
	}
	return acp.TerminalOutputResponse{Output: output, Truncated: truncated, ExitStatus: status}, nil
}

func (cc *crushClient) WaitForTerminalExit(ctx context.Context, params acp.WaitForTerminalExitRequest) (acp.WaitForTerminalExitResponse, error) {
	code, signal, ok := cc.client.terminals.wait(ctx, params.TerminalId)
	if !ok {
		return acp.WaitForTerminalExitResponse{}, terminalNotFound(params.TerminalId)
	}
	return acp.WaitForTerminalExitResponse{ExitCode: code, Signal: signal}, nil
}

func (cc *crushClient) ReleaseTerminal(_ context.Context, params acp.ReleaseTerminalRequest) (acp.ReleaseTerminalResponse, error) {
	if !cc.client.terminals.release(params.TerminalId) {
		return acp.ReleaseTerminalResponse{}, terminalNotFound(params.TerminalId)
	}
	return acp.ReleaseTerminalResponse{}, nil
}

// CreateElicitation dispatches to the installed client handler. The handler
// may block until the user responds; the SDK dispatches each incoming request
// in its own goroutine.
func (cc *crushClient) CreateElicitation(ctx context.Context, req acp.CreateElicitationRequest) (acp.CreateElicitationResponse, error) {
	if cc.client.elicitationHandler == nil {
		return acp.CreateElicitationResponse{}, acp.NewMethodNotFound("elicitation/create")
	}
	if req.Url != nil {
		cc.client.sessMu.Lock()
		if _, exists := cc.client.elicitations[req.Url.ElicitationId]; exists {
			cc.client.sessMu.Unlock()
			return acp.CreateElicitationResponse{}, acp.NewInvalidParams(map[string]any{"elicitationId": string(req.Url.ElicitationId)})
		}
		cc.client.elicitations[req.Url.ElicitationId] = struct{}{}
		cc.client.sessMu.Unlock()
	}
	return cc.client.elicitationHandler(ctx, req)
}

// CompleteElicitation acknowledges the end of a URL-based elicitation.
func (cc *crushClient) CompleteElicitation(_ context.Context, notification acp.CompleteElicitationNotification) error {
	return cc.client.completeElicitation(notification)
}

func (c *Client) completeElicitation(notification acp.CompleteElicitationNotification) error {
	c.sessMu.Lock()
	delete(c.elicitations, notification.ElicitationId)
	c.sessMu.Unlock()
	return nil
}

// parseToolCall extracts raw input from a tool call update as a map.
func parseToolCall(update acp.SessionUpdate) (map[string]any, bool) {
	if update.ToolCall == nil || len(update.ToolCall.RawInput) == 0 {
		return nil, false
	}
	var input map[string]any
	if err := json.Unmarshal(update.ToolCall.RawInput, &input); err != nil {
		return nil, false
	}
	return input, true
}

// drain reads all available updates from a channel until it is closed.
func drain(ch <-chan acp.SessionUpdate) []acp.SessionUpdate {
	var updates []acp.SessionUpdate
	for u := range ch {
		updates = append(updates, u)
	}
	return updates
}
