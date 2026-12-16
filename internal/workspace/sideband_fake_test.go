package workspace

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// wsFakeSideband is a minimal in-process sideband server used by workspace
// integration tests. It speaks the same NDJSON JSON-RPC handshake/subscribe
// flow as the DSH plugin and lets tests push stream and durable events.
type wsFakeSideband struct {
	t             *testing.T
	token         string
	socketPath    string
	discoveryPath string
	listener      net.Listener
	conns         chan *wsFakeSidebandConn
	acceptDone    chan struct{}
	features      map[string]any

	// strictChannels simulates an older server that rejects channels for
	// features it does not advertise.
	strictChannels bool

	commandMu         sync.Mutex
	commandsBySession map[string][]map[string]any
	commandExec       func(sessionID, line string) (map[string]any, *wsFakeSidebandRPCError)
	commandLists      chan string
	commandExecutes   chan wsFakeCommandExecute

	planMu       sync.Mutex
	planStates   map[string]map[string]any
	planGetCalls []map[string]any
	planSetCalls []map[string]any
	planGetErr   *wsFakeSidebandRPCError
	planSetErr   *wsFakeSidebandRPCError
	planOnSet    func(sessionID string, active bool) *wsFakeSidebandRPCError

	mu         sync.Mutex
	closed     bool
	jobsList   func(sessionID string) []any
	jobsOutput func(sessionID, jobID string, offset int64) (any, *wsFakeSidebandRPCError)
	jobsKill   func(sessionID, jobID string) (any, *wsFakeSidebandRPCError)

	queueMu          sync.Mutex
	queueListFn      func(sessionID string) (any, *wsFakeSidebandRPCError)
	queueSubmitFn    func(params map[string]any) (any, *wsFakeSidebandRPCError)
	queueUpdateFn    func(params map[string]any) (any, *wsFakeSidebandRPCError)
	queueClearFn     func(sessionID string) (any, *wsFakeSidebandRPCError)
	queueListCalls   []string
	queueSubmitCalls []map[string]any
	queueUpdateCalls []map[string]any
	queueClearCalls  []string

	goalMu                  sync.Mutex
	goalGetFn               func(sessionID string) (any, *wsFakeSidebandRPCError)
	goalControlFn           func(params map[string]any) (any, *wsFakeSidebandRPCError)
	goalGetCalls            []string
	goalControlCalls        []map[string]any
	permissionMu            sync.Mutex
	permissionOptions       []map[string]any
	permissionDefaultPreset string
	permissionStates        map[string]map[string]any
	permissionCatalogCalls  []map[string]any
	permissionCurrentCalls  []string
	permissionSetCalls      []map[string]any
	permissionSetErr        *wsFakeSidebandRPCError
	subagentMu              sync.Mutex
	subagentListFn          func(parentSessionID string) ([]any, *wsFakeSidebandRPCError)
	subagentTranscriptFn    func(params map[string]any) (any, *wsFakeSidebandRPCError)
	subagentPromptFn        func(childSessionID, text, delivery string) (any, *wsFakeSidebandRPCError)
	subagentInterruptFn     func(childSessionID string) (any, *wsFakeSidebandRPCError)
	subagentListCalls       []string
	subagentTranscriptCalls []map[string]any
	subagentPromptCalls     []map[string]any
	subagentInterruptCalls  []string

	compactionMu           sync.Mutex
	compactionSummaryFn    func(sessionID string) (any, *wsFakeSidebandRPCError)
	compactionSummaryCalls []string

	recapMu    sync.Mutex
	recapFn    func(params map[string]any) (any, *wsFakeSidebandRPCError)
	recapCalls []map[string]any

	btwMu          sync.Mutex
	btwAskFn       func(params map[string]any) (any, *wsFakeSidebandRPCError)
	btwCancelFn    func(params map[string]any) (any, *wsFakeSidebandRPCError)
	btwAskCalls    []map[string]any
	btwCancelCalls []map[string]any

	sessionsMu                 sync.Mutex
	sessionsListFn             func() ([]map[string]any, *wsFakeSidebandRPCError)
	sessionsMetadataFn         func(sessionIDs []string) ([]map[string]any, *wsFakeSidebandRPCError)
	sessionsRenameFn           func(sessionID, title string) (map[string]any, *wsFakeSidebandRPCError)
	sessionsTranscriptFn       func(params map[string]any) (map[string]any, *wsFakeSidebandRPCError)
	sessionsCutFn              func(params map[string]any) (map[string]any, *wsFakeSidebandRPCError)
	sessionsListRequests       []map[string]any
	sessionsMetadataRequests   []map[string]any
	sessionsRenameRequests     []map[string]any
	sessionsTranscriptRequests []map[string]any
	sessionsCutRequests        []map[string]any
}

type wsFakeCommandExecute struct {
	SessionID string
	Line      string
}

type wsFakeSidebandRPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

type wsFakeSidebandResponse struct {
	ID     json.RawMessage
	Result json.RawMessage
	Error  *wsFakeSidebandRPCError
}

type wsFakeSidebandConn struct {
	server *wsFakeSideband
	conn   net.Conn

	writeMu      sync.Mutex
	subscribedCh chan struct{}
	subOnce      sync.Once
	closedCh     chan struct{}
	closeOnce    sync.Once
	responses    chan wsFakeSidebandResponse

	stateMu        sync.Mutex
	requested      []string
	subscribed     []string
	subscribedSess []string
}

func defaultWSFakeFeatures() map[string]any {
	return map[string]any{
		"streaming":      map[string]any{"version": 1, "state": "ready", "methods": []string{"assistant/stream"}},
		"session-events": map[string]any{"version": 1, "state": "ready", "methods": []string{"session/event"}},
		"commands": map[string]any{
			"version":           1,
			"state":             "ready",
			"methods":           []string{"commands.list", "commands.execute", "commands/changed"},
			"services":          []string{"commands"},
			"servicesAvailable": true,
		},
		"user-questions": map[string]any{
			"version": 1,
			"state":   "ready",
			"methods": []string{
				"userQuestions/request",
				"userQuestions/answer",
				"userQuestions/cancel",
				"userQuestions/resolved",
				"userQuestions/cancelled",
			},
			"services":          []string{"userQuestions"},
			"servicesAvailable": true,
		},
		"permissions": map[string]any{
			"version": 1,
			"state":   "ready",
			"methods": []string{
				"permissions.catalog",
				"permissions.current",
				"permissions.set",
				"permissions/catalog-changed",
				"permissions/changed",
				"approval/request",
			},
			"services":          []string{"permissionPresets", "approval"},
			"servicesAvailable": true,
		},
		"sessions": map[string]any{
			"version": 1,
			"state":   "ready",
			"methods": []string{
				"sessions.list",
				"sessions.metadata",
				"sessions.rename",
				"sessions.transcript",
				"sessions/updated",
			},
			"services":          []string{"sessions", "sessionQuery", "sessionTitle"},
			"servicesAvailable": true,
		},
		"plan": map[string]any{
			"version":           1,
			"state":             "ready",
			"methods":           []string{"plan.get", "plan.set", "plan/update"},
			"services":          []string{"planMode"},
			"servicesAvailable": true,
		},
		"recap": map[string]any{
			"version":           1,
			"state":             "ready",
			"methods":           []string{"recap.generate"},
			"services":          []string{"recap"},
			"servicesAvailable": true,
		},
		"btw": map[string]any{
			"version":           1,
			"state":             "ready",
			"methods":           []string{"btw.ask", "btw.cancel"},
			"services":          []string{"btw"},
			"servicesAvailable": true,
		},
	}
}

func defaultWSFakePermissionOptions() []map[string]any {
	descriptions := map[string]string{
		"read-only":          "Preset read-only",
		"workspace-write":    "Preset workspace-write",
		"danger-full-access": "Preset danger-full-access",
	}
	order := []string{"read-only", "workspace-write", "danger-full-access"}
	options := make([]map[string]any, 0, len(order))
	for _, name := range order {
		options = append(options, map[string]any{
			"value":       name,
			"name":        name,
			"description": descriptions[name],
		})
	}
	return options
}

func cloneFakeMap(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	out := make(map[string]any, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}

func cloneFakeMaps(in []map[string]any) []map[string]any {
	if len(in) == 0 {
		return nil
	}
	out := make([]map[string]any, len(in))
	for i, item := range in {
		out[i] = cloneFakeMap(item)
	}
	return out
}

func startWSFakeSideband(t *testing.T) *wsFakeSideband {
	t.Helper()
	return startWSFakeSidebandWithFeatures(t, nil)
}

func startWSFakeSidebandWithFeatures(t *testing.T, features map[string]any) *wsFakeSideband {
	t.Helper()
	dir := t.TempDir()
	if features == nil {
		features = defaultWSFakeFeatures()
	}
	s := &wsFakeSideband{
		t:                       t,
		token:                   "workspace-sideband-token",
		socketPath:              filepath.Join(dir, "sideband.sock"),
		discoveryPath:           filepath.Join(dir, "dsh-acp-completion.json"),
		conns:                   make(chan *wsFakeSidebandConn, 16),
		acceptDone:              make(chan struct{}),
		features:                features,
		commandsBySession:       make(map[string][]map[string]any),
		commandLists:            make(chan string, 64),
		commandExecutes:         make(chan wsFakeCommandExecute, 64),
		permissionOptions:       defaultWSFakePermissionOptions(),
		permissionDefaultPreset: "workspace-write",
		permissionStates:        make(map[string]map[string]any),
		planStates:              make(map[string]map[string]any),
	}
	ln, err := net.Listen("unix", s.socketPath)
	require.NoError(t, err)
	require.NoError(t, os.Chmod(s.socketPath, 0o600))
	s.listener = ln
	disc := map[string]any{
		"schemaVersion":   1,
		"protocolVersion": 1,
		"server":          map[string]any{"name": "@local/dsh-acp-completion", "version": "0.1.0"},
		"pid":             os.Getpid(),
		"startedAt":       time.Now().UnixMilli(),
		"transport":       "unix",
		"socketPath":      s.socketPath,
		"token":           s.token,
	}
	data, err := json.Marshal(disc)
	require.NoError(t, err)
	tmp := s.discoveryPath + ".tmp"
	require.NoError(t, os.WriteFile(tmp, data, 0o600))
	require.NoError(t, os.Rename(tmp, s.discoveryPath))
	go s.acceptLoop()
	t.Cleanup(s.close)
	return s
}

func (s *wsFakeSideband) acceptLoop() {
	defer close(s.acceptDone)
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			return
		}
		fc := &wsFakeSidebandConn{
			server:       s,
			conn:         conn,
			subscribedCh: make(chan struct{}),
			closedCh:     make(chan struct{}),
			responses:    make(chan wsFakeSidebandResponse, 32),
		}
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			_ = conn.Close()
			return
		}
		s.mu.Unlock()
		select {
		case s.conns <- fc:
		default:
		}
		go fc.serve()
	}
}

func (s *wsFakeSideband) close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.mu.Unlock()
	_ = s.listener.Close()
	<-s.acceptDone
}

func (s *wsFakeSideband) setJobsHandlers(
	list func(sessionID string) []any,
	output func(sessionID, jobID string, offset int64) (any, *wsFakeSidebandRPCError),
	kill func(sessionID, jobID string) (any, *wsFakeSidebandRPCError),
) {
	s.mu.Lock()
	s.jobsList = list
	s.jobsOutput = output
	s.jobsKill = kill
	s.mu.Unlock()
}

func (s *wsFakeSideband) setQueueHandlers(
	list func(sessionID string) (any, *wsFakeSidebandRPCError),
	submit func(params map[string]any) (any, *wsFakeSidebandRPCError),
	update func(params map[string]any) (any, *wsFakeSidebandRPCError),
	clear func(sessionID string) (any, *wsFakeSidebandRPCError),
) {
	s.queueMu.Lock()
	s.queueListFn = list
	s.queueSubmitFn = submit
	s.queueUpdateFn = update
	s.queueClearFn = clear
	s.queueMu.Unlock()
}

func (s *wsFakeSideband) queueListRequests() []string {
	s.queueMu.Lock()
	defer s.queueMu.Unlock()
	return append([]string(nil), s.queueListCalls...)
}

func (s *wsFakeSideband) queueSubmitRequests() []map[string]any {
	s.queueMu.Lock()
	defer s.queueMu.Unlock()
	out := make([]map[string]any, len(s.queueSubmitCalls))
	for i, call := range s.queueSubmitCalls {
		out[i] = cloneFakeMap(call)
	}
	return out
}

func (s *wsFakeSideband) queueUpdateRequests() []map[string]any {
	s.queueMu.Lock()
	defer s.queueMu.Unlock()
	out := make([]map[string]any, len(s.queueUpdateCalls))
	for i, call := range s.queueUpdateCalls {
		out[i] = cloneFakeMap(call)
	}
	return out
}

func (s *wsFakeSideband) queueClearRequests() []string {
	s.queueMu.Lock()
	defer s.queueMu.Unlock()
	return append([]string(nil), s.queueClearCalls...)
}

func (s *wsFakeSideband) setGoalsHandlers(
	get func(sessionID string) (any, *wsFakeSidebandRPCError),
	control func(params map[string]any) (any, *wsFakeSidebandRPCError),
) {
	s.goalMu.Lock()
	s.goalGetFn = get
	s.goalControlFn = control
	s.goalMu.Unlock()
}

func (s *wsFakeSideband) goalGetRequests() []string {
	s.goalMu.Lock()
	defer s.goalMu.Unlock()
	return append([]string(nil), s.goalGetCalls...)
}

func (s *wsFakeSideband) goalControlRequests() []map[string]any {
	s.goalMu.Lock()
	defer s.goalMu.Unlock()
	out := make([]map[string]any, len(s.goalControlCalls))
	for i, call := range s.goalControlCalls {
		out[i] = cloneFakeMap(call)
	}
	return out
}
func (s *wsFakeSideband) setSubagentHandlers(
	list func(parentSessionID string) ([]any, *wsFakeSidebandRPCError),
	transcript func(params map[string]any) (any, *wsFakeSidebandRPCError),
	prompt func(childSessionID, text, delivery string) (any, *wsFakeSidebandRPCError),
	interrupt func(childSessionID string) (any, *wsFakeSidebandRPCError),
) {
	s.subagentMu.Lock()
	s.subagentListFn = list
	s.subagentTranscriptFn = transcript
	s.subagentPromptFn = prompt
	s.subagentInterruptFn = interrupt
	s.subagentMu.Unlock()
}

func (s *wsFakeSideband) subagentLists() []string {
	s.subagentMu.Lock()
	defer s.subagentMu.Unlock()
	return append([]string(nil), s.subagentListCalls...)
}

func (s *wsFakeSideband) subagentTranscriptRequests() []map[string]any {
	s.subagentMu.Lock()
	defer s.subagentMu.Unlock()
	out := make([]map[string]any, len(s.subagentTranscriptCalls))
	for i, item := range s.subagentTranscriptCalls {
		out[i] = cloneFakeMap(item)
	}
	return out
}

func (s *wsFakeSideband) subagentPromptRequests() []map[string]any {
	s.subagentMu.Lock()
	defer s.subagentMu.Unlock()
	out := make([]map[string]any, len(s.subagentPromptCalls))
	for i, item := range s.subagentPromptCalls {
		out[i] = cloneFakeMap(item)
	}
	return out
}

func (s *wsFakeSideband) subagentInterruptRequests() []string {
	s.subagentMu.Lock()
	defer s.subagentMu.Unlock()
	return append([]string(nil), s.subagentInterruptCalls...)
}

func (s *wsFakeSideband) setCompactionSummary(fn func(sessionID string) (any, *wsFakeSidebandRPCError)) {
	s.compactionMu.Lock()
	s.compactionSummaryFn = fn
	s.compactionMu.Unlock()
}

func (s *wsFakeSideband) compactionSummaries() []string {
	s.compactionMu.Lock()
	defer s.compactionMu.Unlock()
	return append([]string(nil), s.compactionSummaryCalls...)
}

func (s *wsFakeSideband) setRecapHandler(fn func(params map[string]any) (any, *wsFakeSidebandRPCError)) {
	s.recapMu.Lock()
	s.recapFn = fn
	s.recapMu.Unlock()
}

func (s *wsFakeSideband) recapRequests() []map[string]any {
	s.recapMu.Lock()
	defer s.recapMu.Unlock()
	return cloneFakeMaps(s.recapCalls)
}

func (s *wsFakeSideband) setBtwHandlers(
	ask func(params map[string]any) (any, *wsFakeSidebandRPCError),
	cancel func(params map[string]any) (any, *wsFakeSidebandRPCError),
) {
	s.btwMu.Lock()
	s.btwAskFn = ask
	s.btwCancelFn = cancel
	s.btwMu.Unlock()
}

func (s *wsFakeSideband) btwAskRequests() []map[string]any {
	s.btwMu.Lock()
	defer s.btwMu.Unlock()
	return cloneFakeMaps(s.btwAskCalls)
}

func (s *wsFakeSideband) btwCancelRequests() []map[string]any {
	s.btwMu.Lock()
	defer s.btwMu.Unlock()
	return cloneFakeMaps(s.btwCancelCalls)
}

func (s *wsFakeSideband) waitConn(t *testing.T) *wsFakeSidebandConn {
	t.Helper()
	select {
	case c := <-s.conns:
		return c
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for sideband connection")
		return nil
	}
}

// supportedChannels mirrors the plugin channel-to-feature mapping for the
// strict compatibility mode.
func (s *wsFakeSideband) supportedChannels() []string {
	featuresForChannel := map[string]string{
		"stream":         "streaming",
		"session":        "session-events",
		"commands":       "commands",
		"user-questions": "user-questions",
		"permissions":    "permissions",
		"jobs":           "jobs",
		"goals":          "goals",
		"subagents":      "subagents",
		"compaction":     "compaction",
		"session-meta":   "sessions",
		"queue":          "queue",
		"plan":           "plan",
	}
	order := []string{"stream", "session", "commands", "user-questions", "permissions", "jobs", "goals", "subagents", "compaction", "session-meta", "queue", "plan"}
	var supported []string
	for _, channel := range order {
		feature, ok := s.features[featuresForChannel[channel]]
		if !ok {
			continue
		}
		if entry, ok := feature.(map[string]any); ok && entry["state"] == "ready" {
			supported = append(supported, channel)
		}
	}
	return supported
}

func (s *wsFakeSideband) setCommands(sessionID string, cmds []map[string]any) {
	s.commandMu.Lock()
	defer s.commandMu.Unlock()
	s.commandsBySession[sessionID] = cmds
}

func (s *wsFakeSideband) commandsFor(sessionID string) []map[string]any {
	s.commandMu.Lock()
	defer s.commandMu.Unlock()
	return append([]map[string]any(nil), s.commandsBySession[sessionID]...)
}

func (s *wsFakeSideband) setCommandExecute(fn func(sessionID, line string) (map[string]any, *wsFakeSidebandRPCError)) {
	s.commandMu.Lock()
	defer s.commandMu.Unlock()
	s.commandExec = fn
}

func (s *wsFakeSideband) commandExecFn() func(sessionID, line string) (map[string]any, *wsFakeSidebandRPCError) {
	s.commandMu.Lock()
	defer s.commandMu.Unlock()
	return s.commandExec
}

func (s *wsFakeSideband) waitCommandList(t *testing.T) string {
	t.Helper()
	select {
	case sessionID := <-s.commandLists:
		return sessionID
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for commands.list")
		return ""
	}
}

func (s *wsFakeSideband) waitCommandExecute(t *testing.T) wsFakeCommandExecute {
	t.Helper()
	select {
	case req := <-s.commandExecutes:
		return req
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for commands.execute")
		return wsFakeCommandExecute{}
	}
}

func (c *wsFakeSidebandConn) pushCommandsChanged() error {
	return c.notify("commands/changed", map[string]any{})
}

func (s *wsFakeSideband) setPlanState(sessionID string, active, pending bool) {
	s.planMu.Lock()
	defer s.planMu.Unlock()
	if s.planStates == nil {
		s.planStates = make(map[string]map[string]any)
	}
	state := map[string]any{"sessionId": sessionID, "active": active}
	if pending {
		state["pending"] = true
	}
	s.planStates[sessionID] = state
}

func (s *wsFakeSideband) setPlanErrs(getErr, setErr *wsFakeSidebandRPCError) {
	s.planMu.Lock()
	defer s.planMu.Unlock()
	s.planGetErr = getErr
	s.planSetErr = setErr
}

func (s *wsFakeSideband) setPlanOnSet(fn func(sessionID string, active bool) *wsFakeSidebandRPCError) {
	s.planMu.Lock()
	defer s.planMu.Unlock()
	s.planOnSet = fn
}

func (s *wsFakeSideband) planGetRequests() []map[string]any {
	s.planMu.Lock()
	defer s.planMu.Unlock()
	return cloneFakeMaps(s.planGetCalls)
}

func (s *wsFakeSideband) planSetRequests() []map[string]any {
	s.planMu.Lock()
	defer s.planMu.Unlock()
	return cloneFakeMaps(s.planSetCalls)
}

func (s *wsFakeSideband) handlePlanRequest(c *wsFakeSidebandConn, id json.RawMessage, method string, params json.RawMessage) bool {
	requestParams := map[string]any{}
	if len(params) > 0 && string(params) != "null" {
		_ = json.Unmarshal(params, &requestParams)
	}
	sendRPCError := func(rpcErr *wsFakeSidebandRPCError) {
		_ = c.send(map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"error": map[string]any{
				"code":    rpcErr.Code,
				"message": rpcErr.Message,
				"data":    rpcErr.Data,
			},
		})
	}
	switch method {
	case "plan.get", "plan/get":
		sessionID, _ := requestParams["sessionId"].(string)
		s.planMu.Lock()
		s.planGetCalls = append(s.planGetCalls, cloneFakeMap(requestParams))
		if s.planGetErr != nil {
			rpcErr := *s.planGetErr
			s.planMu.Unlock()
			sendRPCError(&rpcErr)
			return true
		}
		state, ok := s.planStates[sessionID]
		if !ok {
			state = map[string]any{"sessionId": sessionID, "active": false}
		}
		state = cloneFakeMap(state)
		s.planMu.Unlock()
		_ = c.send(map[string]any{"jsonrpc": "2.0", "id": id, "result": state})
		return true
	case "plan.set", "plan/set":
		sessionID, _ := requestParams["sessionId"].(string)
		active, _ := requestParams["active"].(bool)
		s.planMu.Lock()
		s.planSetCalls = append(s.planSetCalls, cloneFakeMap(requestParams))
		fn := s.planOnSet
		s.planMu.Unlock()
		if fn != nil {
			if rpcErr := fn(sessionID, active); rpcErr != nil {
				sendRPCError(rpcErr)
				return true
			}
		}
		s.planMu.Lock()
		if s.planSetErr != nil {
			rpcErr := *s.planSetErr
			s.planMu.Unlock()
			sendRPCError(&rpcErr)
			return true
		}
		state := map[string]any{"sessionId": sessionID, "active": active, "outcome": "committed"}
		s.planStates[sessionID] = state
		result := cloneFakeMap(state)
		s.planMu.Unlock()
		_ = c.send(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
		return true
	}
	return false
}

func (c *wsFakeSidebandConn) close() {
	c.closeOnce.Do(func() {
		_ = c.conn.Close()
		close(c.closedCh)
	})
}

func (c *wsFakeSidebandConn) waitSubscribed(t *testing.T) {
	t.Helper()
	select {
	case <-c.subscribedCh:
	case <-c.closedCh:
		t.Fatal("sideband connection closed before subscribe")
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for sideband subscribe")
	}
}

func (c *wsFakeSidebandConn) send(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_, err = c.conn.Write(append(data, '\n'))
	return err
}

func (c *wsFakeSidebandConn) notify(method string, params any) error {
	return c.send(map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
		"params":  params,
	})
}

func (c *wsFakeSidebandConn) sendRequest(id any, method string, params any) error {
	return c.send(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	})
}

func (c *wsFakeSidebandConn) waitResponse(t *testing.T) wsFakeSidebandResponse {
	t.Helper()
	select {
	case resp := <-c.responses:
		return resp
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for sideband client response")
		return wsFakeSidebandResponse{}
	}
}

func (c *wsFakeSidebandConn) initRequestedFeatures() []string {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	return append([]string(nil), c.requested...)
}

func (c *wsFakeSidebandConn) subscribeChannels() []string {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	return append([]string(nil), c.subscribed...)
}

func (s *wsFakeSideband) setPermissionOptions(options []map[string]any, defaultPreset string) {
	s.permissionMu.Lock()
	defer s.permissionMu.Unlock()
	s.permissionOptions = cloneFakeMaps(options)
	if defaultPreset != "" {
		s.permissionDefaultPreset = defaultPreset
	}
}

func (s *wsFakeSideband) setPermissionState(sessionID, current, sandbox, approval string) {
	s.permissionMu.Lock()
	defer s.permissionMu.Unlock()
	if s.permissionStates == nil {
		s.permissionStates = make(map[string]map[string]any)
	}
	state := map[string]any{
		"sessionId": sessionID,
		"current":   current,
		"sandbox":   sandbox,
		"approval":  approval,
	}
	if option := s.permissionOptionLocked(current); option != nil {
		state["option"] = option
	}
	s.permissionStates[sessionID] = state
}

func (s *wsFakeSideband) permissionOptionLocked(value string) map[string]any {
	for _, option := range s.permissionOptions {
		if option["value"] == value {
			return cloneFakeMap(option)
		}
	}
	return nil
}

func (s *wsFakeSideband) permissionStateLocked(sessionID string) map[string]any {
	if s.permissionStates == nil {
		s.permissionStates = make(map[string]map[string]any)
	}
	state, ok := s.permissionStates[sessionID]
	if !ok {
		current := s.permissionDefaultPreset
		state = map[string]any{
			"sessionId": sessionID,
			"current":   current,
			"sandbox":   current,
			"approval":  "ask",
		}
		if option := s.permissionOptionLocked(current); option != nil {
			state["option"] = option
		}
		s.permissionStates[sessionID] = state
	}
	return cloneFakeMap(state)
}

func (s *wsFakeSideband) permissionSetRequests() []map[string]any {
	s.permissionMu.Lock()
	defer s.permissionMu.Unlock()
	return cloneFakeMaps(s.permissionSetCalls)
}

func (s *wsFakeSideband) permissionCurrentRequests() []string {
	s.permissionMu.Lock()
	defer s.permissionMu.Unlock()
	return append([]string(nil), s.permissionCurrentCalls...)
}

func (s *wsFakeSideband) setSessionsList(fn func() ([]map[string]any, *wsFakeSidebandRPCError)) {
	s.sessionsMu.Lock()
	s.sessionsListFn = fn
	s.sessionsMu.Unlock()
}

func (s *wsFakeSideband) setSessionsMetadata(fn func(sessionIDs []string) ([]map[string]any, *wsFakeSidebandRPCError)) {
	s.sessionsMu.Lock()
	s.sessionsMetadataFn = fn
	s.sessionsMu.Unlock()
}

func (s *wsFakeSideband) setSessionsRename(fn func(sessionID, title string) (map[string]any, *wsFakeSidebandRPCError)) {
	s.sessionsMu.Lock()
	s.sessionsRenameFn = fn
	s.sessionsMu.Unlock()
}

func (s *wsFakeSideband) setSessionsTranscript(fn func(params map[string]any) (map[string]any, *wsFakeSidebandRPCError)) {
	s.sessionsMu.Lock()
	s.sessionsTranscriptFn = fn
	s.sessionsMu.Unlock()
}

func (s *wsFakeSideband) setSessionsCut(fn func(params map[string]any) (map[string]any, *wsFakeSidebandRPCError)) {
	s.sessionsMu.Lock()
	s.sessionsCutFn = fn
	s.sessionsMu.Unlock()
}

func (s *wsFakeSideband) sessionsCutRequestsSnapshot() []map[string]any {
	s.sessionsMu.Lock()
	defer s.sessionsMu.Unlock()
	return cloneFakeMaps(s.sessionsCutRequests)
}

func (s *wsFakeSideband) sessionsListRequestsSnapshot() []map[string]any {
	s.sessionsMu.Lock()
	defer s.sessionsMu.Unlock()
	return cloneFakeMaps(s.sessionsListRequests)
}

func (s *wsFakeSideband) sessionsMetadataRequestsSnapshot() []map[string]any {
	s.sessionsMu.Lock()
	defer s.sessionsMu.Unlock()
	return cloneFakeMaps(s.sessionsMetadataRequests)
}

func (s *wsFakeSideband) sessionsRenameRequestsSnapshot() []map[string]any {
	s.sessionsMu.Lock()
	defer s.sessionsMu.Unlock()
	return cloneFakeMaps(s.sessionsRenameRequests)
}

func (s *wsFakeSideband) sessionsTranscriptRequestsSnapshot() []map[string]any {
	s.sessionsMu.Lock()
	defer s.sessionsMu.Unlock()
	return cloneFakeMaps(s.sessionsTranscriptRequests)
}

func (s *wsFakeSideband) handleSessionsRequest(c *wsFakeSidebandConn, id json.RawMessage, method string, params json.RawMessage) bool {
	requestParams := map[string]any{}
	if len(params) > 0 && string(params) != "null" {
		_ = json.Unmarshal(params, &requestParams)
	}
	sendRPCError := func(rpcErr *wsFakeSidebandRPCError) {
		_ = c.send(map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"error": map[string]any{
				"code":    rpcErr.Code,
				"message": rpcErr.Message,
				"data":    rpcErr.Data,
			},
		})
	}
	switch method {
	case "sessions.list", "sessions/list", "session/list":
		s.sessionsMu.Lock()
		s.sessionsListRequests = append(s.sessionsListRequests, cloneFakeMap(requestParams))
		fn := s.sessionsListFn
		s.sessionsMu.Unlock()
		var sessions []map[string]any
		if fn != nil {
			var rpcErr *wsFakeSidebandRPCError
			sessions, rpcErr = fn()
			if rpcErr != nil {
				sendRPCError(rpcErr)
				return true
			}
		}
		if sessions == nil {
			sessions = []map[string]any{}
		}
		_ = c.send(map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"result":  map[string]any{"sessions": sessions},
		})
		return true
	case "sessions.metadata", "sessions/metadata":
		ids := []string{}
		if raw, ok := requestParams["sessionIds"].([]any); ok {
			for _, item := range raw {
				if value, ok := item.(string); ok {
					ids = append(ids, value)
				}
			}
		}
		if single, ok := requestParams["sessionId"].(string); ok && single != "" {
			ids = append(ids, single)
		}
		s.sessionsMu.Lock()
		s.sessionsMetadataRequests = append(s.sessionsMetadataRequests, cloneFakeMap(requestParams))
		fn := s.sessionsMetadataFn
		s.sessionsMu.Unlock()
		var sessions []map[string]any
		if fn != nil {
			var rpcErr *wsFakeSidebandRPCError
			sessions, rpcErr = fn(ids)
			if rpcErr != nil {
				sendRPCError(rpcErr)
				return true
			}
		}
		if sessions == nil {
			sessions = []map[string]any{}
		}
		_ = c.send(map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"result":  map[string]any{"sessions": sessions},
		})
		return true
	case "sessions.rename", "sessions/rename", "session/rename":
		sessionID, _ := requestParams["sessionId"].(string)
		title, _ := requestParams["title"].(string)
		s.sessionsMu.Lock()
		s.sessionsRenameRequests = append(s.sessionsRenameRequests, cloneFakeMap(requestParams))
		fn := s.sessionsRenameFn
		s.sessionsMu.Unlock()
		if fn == nil {
			sendRPCError(&wsFakeSidebandRPCError{Code: -32601, Message: "Method not found: " + method})
			return true
		}
		result, rpcErr := fn(sessionID, title)
		if rpcErr != nil {
			sendRPCError(rpcErr)
			return true
		}
		_ = c.send(map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"result":  result,
		})
		return true
	case "sessions.transcript", "sessions/transcript", "session/transcript":
		sessionID, _ := requestParams["sessionId"].(string)
		s.sessionsMu.Lock()
		s.sessionsTranscriptRequests = append(s.sessionsTranscriptRequests, cloneFakeMap(requestParams))
		fn := s.sessionsTranscriptFn
		s.sessionsMu.Unlock()
		var result map[string]any
		if fn != nil {
			var rpcErr *wsFakeSidebandRPCError
			result, rpcErr = fn(cloneFakeMap(requestParams))
			if rpcErr != nil {
				sendRPCError(rpcErr)
				return true
			}
		}
		if result == nil {
			result = map[string]any{
				"sessionId": sessionID,
				"cursor":    -1,
				"events":    []any{},
				"hasMore":   false,
			}
		}
		_ = c.send(map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"result":  result,
		})
		return true
	case "sessions.cut", "sessions/cut":
		s.sessionsMu.Lock()
		s.sessionsCutRequests = append(s.sessionsCutRequests, cloneFakeMap(requestParams))
		fn := s.sessionsCutFn
		s.sessionsMu.Unlock()
		if fn == nil {
			sendRPCError(&wsFakeSidebandRPCError{Code: -32601, Message: "Method not found: " + method})
			return true
		}
		result, rpcErr := fn(cloneFakeMap(requestParams))
		if rpcErr != nil {
			sendRPCError(rpcErr)
			return true
		}
		_ = c.send(map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"result":  result,
		})
		return true
	}
	return false
}

func (s *wsFakeSideband) handlePermissionRequest(c *wsFakeSidebandConn, id json.RawMessage, method string, params json.RawMessage) bool {
	switch method {
	case "permissions.catalog", "permissions/catalog":
		var p struct {
			SessionID string `json:"sessionId"`
		}
		_ = json.Unmarshal(params, &p)
		s.permissionMu.Lock()
		s.permissionCatalogCalls = append(s.permissionCatalogCalls, map[string]any{"sessionId": p.SessionID})
		catalog := map[string]any{
			"options":        cloneFakeMaps(s.permissionOptions),
			"defaultOptions": cloneFakeMaps(s.permissionOptions),
			"defaultPreset":  s.permissionDefaultPreset,
		}
		if p.SessionID != "" {
			state := s.permissionStateLocked(p.SessionID)
			catalog["current"] = state["current"]
		}
		s.permissionMu.Unlock()
		_ = c.send(map[string]any{"jsonrpc": "2.0", "id": id, "result": catalog})
		return true
	case "permissions.current", "permissions/current":
		var p struct {
			SessionID string `json:"sessionId"`
		}
		_ = json.Unmarshal(params, &p)
		s.permissionMu.Lock()
		s.permissionCurrentCalls = append(s.permissionCurrentCalls, p.SessionID)
		if p.SessionID == "" {
			s.permissionMu.Unlock()
			_ = c.send(map[string]any{
				"jsonrpc": "2.0",
				"id":      id,
				"error":   map[string]any{"code": -32602, "message": "sessionId is required"},
			})
			return true
		}
		state := s.permissionStateLocked(p.SessionID)
		s.permissionMu.Unlock()
		_ = c.send(map[string]any{"jsonrpc": "2.0", "id": id, "result": state})
		return true
	case "permissions.set", "permissions/set":
		var p struct {
			SessionID string `json:"sessionId"`
			Preset    string `json:"preset"`
		}
		_ = json.Unmarshal(params, &p)
		s.permissionMu.Lock()
		s.permissionSetCalls = append(s.permissionSetCalls, map[string]any{
			"sessionId": p.SessionID,
			"preset":    p.Preset,
		})
		if s.permissionSetErr != nil {
			rpcErr := *s.permissionSetErr
			s.permissionMu.Unlock()
			_ = c.send(map[string]any{
				"jsonrpc": "2.0",
				"id":      id,
				"error": map[string]any{
					"code":    rpcErr.Code,
					"message": rpcErr.Message,
					"data":    rpcErr.Data,
				},
			})
			return true
		}
		available := make([]string, 0, len(s.permissionOptions))
		found := false
		for _, option := range s.permissionOptions {
			value, _ := option["value"].(string)
			if value != "" {
				available = append(available, value)
			}
			if value == p.Preset {
				found = true
			}
		}
		if p.Preset == "custom" || !found {
			s.permissionMu.Unlock()
			_ = c.send(map[string]any{
				"jsonrpc": "2.0",
				"id":      id,
				"error": map[string]any{
					"code":    -32602,
					"message": "Unknown or unavailable permission preset: " + p.Preset,
					"data": map[string]any{
						"code":      "UNKNOWN_PRESET",
						"preset":    p.Preset,
						"available": available,
					},
				},
			})
			return true
		}
		state := s.permissionStateLocked(p.SessionID)
		state["current"] = p.Preset
		state["sandbox"] = p.Preset
		if option := s.permissionOptionLocked(p.Preset); option != nil {
			state["option"] = option
		}
		if _, ok := state["approval"]; !ok {
			state["approval"] = "ask"
		}
		s.permissionStates[p.SessionID] = cloneFakeMap(state)
		s.permissionMu.Unlock()
		_ = c.send(map[string]any{"jsonrpc": "2.0", "id": id, "result": state})
		return true
	}
	return false
}

func (s *wsFakeSideband) handleRecapBtwRequest(c *wsFakeSidebandConn, id json.RawMessage, method string, params json.RawMessage) bool {
	requestParams := map[string]any{}
	if len(params) > 0 && string(params) != "null" {
		_ = json.Unmarshal(params, &requestParams)
	}
	send := func(result any, rpcErr *wsFakeSidebandRPCError) {
		if rpcErr != nil {
			_ = c.send(map[string]any{
				"jsonrpc": "2.0",
				"id":      id,
				"error":   map[string]any{"code": rpcErr.Code, "message": rpcErr.Message, "data": rpcErr.Data},
			})
			return
		}
		_ = c.send(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	}
	switch method {
	case "recap.generate":
		s.recapMu.Lock()
		s.recapCalls = append(s.recapCalls, cloneFakeMap(requestParams))
		fn := s.recapFn
		s.recapMu.Unlock()
		if fn == nil {
			send(map[string]any{"summary": "recap summary", "title": "Recap title"}, nil)
			return true
		}
		result, rpcErr := fn(cloneFakeMap(requestParams))
		send(result, rpcErr)
		return true
	case "btw.ask":
		s.btwMu.Lock()
		s.btwAskCalls = append(s.btwAskCalls, cloneFakeMap(requestParams))
		fn := s.btwAskFn
		s.btwMu.Unlock()
		if fn == nil {
			send(map[string]any{"answer": "side answer"}, nil)
			return true
		}
		result, rpcErr := fn(cloneFakeMap(requestParams))
		send(result, rpcErr)
		return true
	case "btw.cancel":
		s.btwMu.Lock()
		s.btwCancelCalls = append(s.btwCancelCalls, cloneFakeMap(requestParams))
		fn := s.btwCancelFn
		s.btwMu.Unlock()
		if fn == nil {
			send(map[string]any{"cancelled": true}, nil)
			return true
		}
		result, rpcErr := fn(cloneFakeMap(requestParams))
		send(result, rpcErr)
		return true
	}
	return false
}

func (c *wsFakeSidebandConn) serve() {
	defer c.close()
	reader := bufio.NewReader(c.conn)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var env struct {
			ID     json.RawMessage         `json:"id"`
			Method string                  `json:"method"`
			Params json.RawMessage         `json:"params"`
			Result json.RawMessage         `json:"result"`
			Error  *wsFakeSidebandRPCError `json:"error"`
		}
		if err := json.Unmarshal([]byte(line), &env); err != nil {
			continue
		}
		if env.Method == "" {
			if len(env.ID) > 0 && string(env.ID) != "null" {
				select {
				case c.responses <- wsFakeSidebandResponse{ID: env.ID, Result: env.Result, Error: env.Error}:
				default:
				}
			}
			continue
		}
		switch env.Method {
		case "initialize":
			var p struct {
				ProtocolVersion int `json:"protocolVersion"`
				Auth            struct {
					Scheme string `json:"scheme"`
					Token  string `json:"token"`
				} `json:"auth"`
				RequestedFeatures []string `json:"requestedFeatures"`
			}
			_ = json.Unmarshal(env.Params, &p)
			if p.Auth.Scheme != "bearer" || p.Auth.Token != c.server.token {
				_ = c.send(map[string]any{
					"jsonrpc": "2.0",
					"id":      env.ID,
					"error":   map[string]any{"code": -32001, "message": "Authentication failed", "data": map[string]any{"code": "UNAUTHENTICATED"}},
				})
				return
			}
			c.stateMu.Lock()
			c.requested = append([]string(nil), p.RequestedFeatures...)
			c.stateMu.Unlock()
			features := make(map[string]any, len(c.server.features))
			ready := make([]string, 0, len(c.server.features))
			for name, feat := range c.server.features {
				features[name] = feat
				if entry, ok := feat.(map[string]any); ok && entry["state"] == "ready" {
					ready = append(ready, name)
				}
			}
			negotiated := ready
			if len(p.RequestedFeatures) > 0 {
				wanted := make(map[string]bool, len(p.RequestedFeatures))
				for _, name := range p.RequestedFeatures {
					wanted[name] = true
				}
				negotiated = make([]string, 0, len(ready))
				for _, name := range ready {
					if wanted[name] {
						negotiated = append(negotiated, name)
					}
				}
			}
			_ = c.send(map[string]any{
				"jsonrpc": "2.0",
				"id":      env.ID,
				"result": map[string]any{
					"protocolVersion":    1,
					"server":             map[string]any{"name": "@local/dsh-acp-completion", "version": "0.1.0"},
					"authenticated":      true,
					"negotiatedFeatures": negotiated,
					"features":           features,
				},
			})
		case "subscribe":
			var p struct {
				Sessions []string `json:"sessions"`
				Channels []string `json:"channels"`
			}
			_ = json.Unmarshal(env.Params, &p)
			if len(p.Sessions) == 0 {
				p.Sessions = []string{"*"}
			}
			if len(p.Channels) == 0 {
				p.Channels = []string{"stream", "session"}
			}
			if c.server.strictChannels {
				supported := c.server.supportedChannels()
				allowed := make(map[string]bool, len(supported))
				for _, channel := range supported {
					allowed[channel] = true
				}
				var unsupported []string
				for _, channel := range p.Channels {
					if !allowed[channel] {
						unsupported = append(unsupported, channel)
					}
				}
				if len(unsupported) > 0 {
					_ = c.send(map[string]any{
						"jsonrpc": "2.0",
						"id":      env.ID,
						"error": map[string]any{
							"code":    -32602,
							"message": "Unsupported channel(s): " + strings.Join(unsupported, ", "),
							"data":    map[string]any{"supported": supported},
						},
					})
					continue
				}
			}
			c.stateMu.Lock()
			c.subscribed = append([]string(nil), p.Channels...)
			c.subscribedSess = append([]string(nil), p.Sessions...)
			c.stateMu.Unlock()
			_ = c.send(map[string]any{
				"jsonrpc": "2.0",
				"id":      env.ID,
				"result": map[string]any{
					"subscriptionId": "sub-1",
					"sessions":       p.Sessions,
					"channels":       p.Channels,
				},
			})
			c.subOnce.Do(func() { close(c.subscribedCh) })
		case "ping":
			_ = c.send(map[string]any{
				"jsonrpc": "2.0",
				"id":      env.ID,
				"result":  map[string]any{"pong": true, "protocolVersion": 1, "serverTime": time.Now().UnixMilli()},
			})
		case "commands.list", "commands/list":
			var p struct {
				SessionID string `json:"sessionId"`
			}
			_ = json.Unmarshal(env.Params, &p)
			select {
			case c.server.commandLists <- p.SessionID:
			default:
			}
			cmds := c.server.commandsFor(p.SessionID)
			if cmds == nil {
				cmds = []map[string]any{}
			}
			_ = c.send(map[string]any{
				"jsonrpc": "2.0",
				"id":      env.ID,
				"result":  map[string]any{"sessionId": p.SessionID, "commands": cmds},
			})
		case "commands.execute", "commands/execute":
			var p struct {
				SessionID string `json:"sessionId"`
				Line      string `json:"line"`
			}
			_ = json.Unmarshal(env.Params, &p)
			select {
			case c.server.commandExecutes <- wsFakeCommandExecute{SessionID: p.SessionID, Line: p.Line}:
			default:
			}
			fn := c.server.commandExecFn()
			if fn == nil {
				_ = c.send(map[string]any{
					"jsonrpc": "2.0",
					"id":      env.ID,
					"result": map[string]any{
						"matched":   true,
						"commandId": "cmd-fake",
						"result":    map[string]any{"kind": "success", "text": "ok"},
					},
				})
				continue
			}
			result, rpcErr := fn(p.SessionID, p.Line)
			if rpcErr != nil {
				_ = c.send(map[string]any{
					"jsonrpc": "2.0",
					"id":      env.ID,
					"error":   map[string]any{"code": rpcErr.Code, "message": rpcErr.Message, "data": rpcErr.Data},
				})
				continue
			}
			_ = c.send(map[string]any{
				"jsonrpc": "2.0",
				"id":      env.ID,
				"result":  result,
			})
		case "jobs.list":
			var p struct {
				SessionID string `json:"sessionId"`
			}
			_ = json.Unmarshal(env.Params, &p)
			c.server.mu.Lock()
			fn := c.server.jobsList
			c.server.mu.Unlock()
			if fn == nil {
				_ = c.send(map[string]any{"jsonrpc": "2.0", "id": env.ID, "error": map[string]any{"code": -32601, "message": "Method not found: jobs.list"}})
				continue
			}
			_ = c.send(map[string]any{
				"jsonrpc": "2.0",
				"id":      env.ID,
				"result":  map[string]any{"jobs": fn(p.SessionID)},
			})
		case "queue.list", "queue/list":
			var p struct {
				SessionID string `json:"sessionId"`
			}
			_ = json.Unmarshal(env.Params, &p)
			c.server.queueMu.Lock()
			c.server.queueListCalls = append(c.server.queueListCalls, p.SessionID)
			fn := c.server.queueListFn
			c.server.queueMu.Unlock()
			if fn == nil {
				_ = c.send(map[string]any{
					"jsonrpc": "2.0",
					"id":      env.ID,
					"result": map[string]any{
						"sessionId": p.SessionID,
						"running":   false,
						"nextTurn":  []any{},
						"nextStep":  []any{},
						"items":     []any{},
					},
				})
				continue
			}
			result, rpcErr := fn(p.SessionID)
			if rpcErr != nil {
				_ = c.send(map[string]any{"jsonrpc": "2.0", "id": env.ID, "error": rpcErr})
				continue
			}
			_ = c.send(map[string]any{"jsonrpc": "2.0", "id": env.ID, "result": result})
		case "queue.submit", "queue/submit":
			var params map[string]any
			_ = json.Unmarshal(env.Params, &params)
			c.server.queueMu.Lock()
			c.server.queueSubmitCalls = append(c.server.queueSubmitCalls, params)
			fn := c.server.queueSubmitFn
			c.server.queueMu.Unlock()
			if fn == nil {
				sessionID, _ := params["sessionId"].(string)
				mode, _ := params["mode"].(string)
				if mode == "" {
					mode = "queue"
				}
				_ = c.send(map[string]any{
					"jsonrpc": "2.0",
					"id":      env.ID,
					"result": map[string]any{
						"accepted":  true,
						"sessionId": sessionID,
						"requestId": "req-fake",
						"itemId":    "queued-item",
						"mode":      mode,
						"queue": map[string]any{
							"sessionId": sessionID,
							"running":   true,
							"nextTurn":  []any{},
							"nextStep":  []any{},
							"items":     []any{},
						},
					},
				})
				continue
			}
			result, rpcErr := fn(params)
			if rpcErr != nil {
				_ = c.send(map[string]any{"jsonrpc": "2.0", "id": env.ID, "error": rpcErr})
				continue
			}
			_ = c.send(map[string]any{"jsonrpc": "2.0", "id": env.ID, "result": result})
		case "queue.update", "queue/update":
			var params map[string]any
			_ = json.Unmarshal(env.Params, &params)
			c.server.queueMu.Lock()
			c.server.queueUpdateCalls = append(c.server.queueUpdateCalls, params)
			fn := c.server.queueUpdateFn
			c.server.queueMu.Unlock()
			if fn == nil {
				sessionID, _ := params["sessionId"].(string)
				itemID, _ := params["itemId"].(string)
				action := "edit"
				if raw, ok := params["action"].(map[string]any); ok {
					if kind, ok := raw["kind"].(string); ok {
						action = kind
					}
				}
				_ = c.send(map[string]any{
					"jsonrpc": "2.0",
					"id":      env.ID,
					"result": map[string]any{
						"accepted":  true,
						"sessionId": sessionID,
						"itemId":    itemID,
						"action":    action,
					},
				})
				continue
			}
			result, rpcErr := fn(params)
			if rpcErr != nil {
				_ = c.send(map[string]any{"jsonrpc": "2.0", "id": env.ID, "error": rpcErr})
				continue
			}
			_ = c.send(map[string]any{"jsonrpc": "2.0", "id": env.ID, "result": result})
		case "queue.clear", "queue/clear", "queue.cancel", "queue/cancel":
			var p struct {
				SessionID string `json:"sessionId"`
			}
			_ = json.Unmarshal(env.Params, &p)
			c.server.queueMu.Lock()
			c.server.queueClearCalls = append(c.server.queueClearCalls, p.SessionID)
			fn := c.server.queueClearFn
			c.server.queueMu.Unlock()
			if fn == nil {
				_ = c.send(map[string]any{
					"jsonrpc": "2.0",
					"id":      env.ID,
					"result": map[string]any{
						"accepted":  true,
						"sessionId": p.SessionID,
						"cleared":   0,
					},
				})
				continue
			}
			result, rpcErr := fn(p.SessionID)
			if rpcErr != nil {
				_ = c.send(map[string]any{"jsonrpc": "2.0", "id": env.ID, "error": rpcErr})
				continue
			}
			_ = c.send(map[string]any{"jsonrpc": "2.0", "id": env.ID, "result": result})
		case "jobs.output":
			var p struct {
				SessionID string `json:"sessionId"`
				JobID     string `json:"jobId"`
				Offset    *int64 `json:"offset"`
				From      *int64 `json:"from"`
			}
			_ = json.Unmarshal(env.Params, &p)
			var offset int64
			if p.Offset != nil {
				offset = *p.Offset
			} else if p.From != nil {
				offset = *p.From
			}
			c.server.mu.Lock()
			fn := c.server.jobsOutput
			c.server.mu.Unlock()
			if fn == nil {
				_ = c.send(map[string]any{"jsonrpc": "2.0", "id": env.ID, "error": map[string]any{"code": -32601, "message": "Method not found: jobs.output"}})
				continue
			}
			result, rpcErr := fn(p.SessionID, p.JobID, offset)
			if rpcErr != nil {
				_ = c.send(map[string]any{"jsonrpc": "2.0", "id": env.ID, "error": rpcErr})
				continue
			}
			_ = c.send(map[string]any{"jsonrpc": "2.0", "id": env.ID, "result": result})
		case "goals.get", "goals/get", "goals/state":
			var p struct {
				SessionID string `json:"sessionId"`
			}
			_ = json.Unmarshal(env.Params, &p)
			c.server.goalMu.Lock()
			c.server.goalGetCalls = append(c.server.goalGetCalls, p.SessionID)
			fn := c.server.goalGetFn
			c.server.goalMu.Unlock()
			if fn == nil {
				_ = c.send(map[string]any{
					"jsonrpc": "2.0",
					"id":      env.ID,
					"result":  map[string]any{"sessionId": p.SessionID, "goal": nil},
				})
				continue
			}
			result, rpcErr := fn(p.SessionID)
			if rpcErr != nil {
				_ = c.send(map[string]any{"jsonrpc": "2.0", "id": env.ID, "error": rpcErr})
				continue
			}
			_ = c.send(map[string]any{"jsonrpc": "2.0", "id": env.ID, "result": result})
		case "goals.control", "goals/control":
			var p map[string]any
			_ = json.Unmarshal(env.Params, &p)
			c.server.goalMu.Lock()
			c.server.goalControlCalls = append(c.server.goalControlCalls, cloneFakeMap(p))
			fn := c.server.goalControlFn
			c.server.goalMu.Unlock()
			if fn == nil {
				_ = c.send(map[string]any{"jsonrpc": "2.0", "id": env.ID, "error": map[string]any{"code": -32601, "message": "Method not found: " + env.Method}})
				continue
			}
			result, rpcErr := fn(cloneFakeMap(p))
			if rpcErr != nil {
				_ = c.send(map[string]any{"jsonrpc": "2.0", "id": env.ID, "error": rpcErr})
				continue
			}
			_ = c.send(map[string]any{"jsonrpc": "2.0", "id": env.ID, "result": result})
		case "jobs.kill":
			var p struct {
				SessionID string `json:"sessionId"`
				JobID     string `json:"jobId"`
			}
			_ = json.Unmarshal(env.Params, &p)
			c.server.mu.Lock()
			fn := c.server.jobsKill
			c.server.mu.Unlock()
			if fn == nil {
				_ = c.send(map[string]any{"jsonrpc": "2.0", "id": env.ID, "error": map[string]any{"code": -32601, "message": "Method not found: jobs.kill"}})
				continue
			}
			result, rpcErr := fn(p.SessionID, p.JobID)
			if rpcErr != nil {
				_ = c.send(map[string]any{"jsonrpc": "2.0", "id": env.ID, "error": rpcErr})
				continue
			}
			_ = c.send(map[string]any{"jsonrpc": "2.0", "id": env.ID, "result": result})
		case "subagents.list", "subagents/list":
			var p struct {
				ParentSessionID string `json:"parentSessionId"`
				SessionID       string `json:"sessionId"`
				Recursive       *bool  `json:"recursive"`
			}
			_ = json.Unmarshal(env.Params, &p)
			parentID := p.ParentSessionID
			if parentID == "" {
				parentID = p.SessionID
			}
			c.server.subagentMu.Lock()
			c.server.subagentListCalls = append(c.server.subagentListCalls, parentID)
			fn := c.server.subagentListFn
			c.server.subagentMu.Unlock()
			if fn == nil {
				_ = c.send(map[string]any{
					"jsonrpc": "2.0",
					"id":      env.ID,
					"result":  map[string]any{"sessionId": parentID, "parentSessionId": parentID, "entries": []any{}},
				})
				continue
			}
			entries, rpcErr := fn(parentID)
			if rpcErr != nil {
				_ = c.send(map[string]any{"jsonrpc": "2.0", "id": env.ID, "error": rpcErr})
				continue
			}
			if entries == nil {
				entries = []any{}
			}
			_ = c.send(map[string]any{
				"jsonrpc": "2.0",
				"id":      env.ID,
				"result":  map[string]any{"sessionId": parentID, "parentSessionId": parentID, "entries": entries},
			})
		case "subagents.transcript", "subagents/transcript":
			var params map[string]any
			_ = json.Unmarshal(env.Params, &params)
			c.server.subagentMu.Lock()
			c.server.subagentTranscriptCalls = append(c.server.subagentTranscriptCalls, params)
			fn := c.server.subagentTranscriptFn
			c.server.subagentMu.Unlock()
			if fn == nil {
				_ = c.send(map[string]any{
					"jsonrpc": "2.0",
					"id":      env.ID,
					"result": map[string]any{
						"sessionId": params["childSessionId"],
						"cursor":    0,
						"events":    []any{},
					},
				})
				continue
			}
			result, rpcErr := fn(params)
			if rpcErr != nil {
				_ = c.send(map[string]any{"jsonrpc": "2.0", "id": env.ID, "error": rpcErr})
				continue
			}
			_ = c.send(map[string]any{"jsonrpc": "2.0", "id": env.ID, "result": result})
		case "subagents.prompt", "subagents/prompt":
			var p struct {
				ChildSessionID string `json:"childSessionId"`
				Delivery       string `json:"delivery"`
				Content        []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			}
			_ = json.Unmarshal(env.Params, &p)
			text := ""
			if len(p.Content) > 0 {
				text = p.Content[0].Text
			}
			call := map[string]any{
				"childSessionId": p.ChildSessionID,
				"delivery":       p.Delivery,
				"text":           text,
			}
			c.server.subagentMu.Lock()
			c.server.subagentPromptCalls = append(c.server.subagentPromptCalls, call)
			fn := c.server.subagentPromptFn
			c.server.subagentMu.Unlock()
			if fn == nil {
				_ = c.send(map[string]any{
					"jsonrpc": "2.0",
					"id":      env.ID,
					"result":  map[string]any{"messageId": "msg-fake"},
				})
				continue
			}
			result, rpcErr := fn(p.ChildSessionID, text, p.Delivery)
			if rpcErr != nil {
				_ = c.send(map[string]any{"jsonrpc": "2.0", "id": env.ID, "error": rpcErr})
				continue
			}
			_ = c.send(map[string]any{"jsonrpc": "2.0", "id": env.ID, "result": result})
		case "subagents.interrupt", "subagents/interrupt":
			var p struct {
				ChildSessionID string `json:"childSessionId"`
			}
			_ = json.Unmarshal(env.Params, &p)
			c.server.subagentMu.Lock()
			c.server.subagentInterruptCalls = append(c.server.subagentInterruptCalls, p.ChildSessionID)
			fn := c.server.subagentInterruptFn
			c.server.subagentMu.Unlock()
			if fn == nil {
				_ = c.send(map[string]any{
					"jsonrpc": "2.0",
					"id":      env.ID,
					"result":  map[string]any{"accepted": true},
				})
				continue
			}
			result, rpcErr := fn(p.ChildSessionID)
			if rpcErr != nil {
				_ = c.send(map[string]any{"jsonrpc": "2.0", "id": env.ID, "error": rpcErr})
				continue
			}
			_ = c.send(map[string]any{"jsonrpc": "2.0", "id": env.ID, "result": result})
		case "compaction.summary", "compaction/summary":
			var p struct {
				SessionID    string `json:"sessionId"`
				CompactionID string `json:"compactionId"`
			}
			_ = json.Unmarshal(env.Params, &p)
			c.server.compactionMu.Lock()
			c.server.compactionSummaryCalls = append(c.server.compactionSummaryCalls, p.SessionID)
			fn := c.server.compactionSummaryFn
			c.server.compactionMu.Unlock()
			if fn == nil {
				_ = c.send(map[string]any{
					"jsonrpc": "2.0",
					"id":      env.ID,
					"result":  map[string]any{"sessionId": p.SessionID, "active": false, "compactionId": nil},
				})
				continue
			}
			result, rpcErr := fn(p.SessionID)
			if rpcErr != nil {
				_ = c.send(map[string]any{"jsonrpc": "2.0", "id": env.ID, "error": rpcErr})
				continue
			}
			_ = c.send(map[string]any{"jsonrpc": "2.0", "id": env.ID, "result": result})
		default:
			if len(env.ID) > 0 && string(env.ID) != "null" {
				if c.server.handleRecapBtwRequest(c, env.ID, env.Method, env.Params) {
					continue
				}
				if c.server.handleSessionsRequest(c, env.ID, env.Method, env.Params) {
					continue
				}
				if c.server.handlePermissionRequest(c, env.ID, env.Method, env.Params) {
					continue
				}
				if c.server.handlePlanRequest(c, env.ID, env.Method, env.Params) {
					continue
				}
				_ = c.send(map[string]any{
					"jsonrpc": "2.0",
					"id":      env.ID,
					"error":   map[string]any{"code": -32601, "message": "Method not found: " + env.Method},
				})
			}
		}
	}
}

func (c *wsFakeSidebandConn) pushStart(sessionID, attemptID string, revision int) error {
	return c.notify("assistant/stream", map[string]any{
		"type":      "start",
		"sessionId": sessionID,
		"attemptId": attemptID,
		"revision":  revision,
		"turn":      1,
		"step":      1,
	})
}

func (c *wsFakeSidebandConn) pushChunk(sessionID, attemptID string, revision, index int, kind, text string) error {
	return c.notify("assistant/stream", map[string]any{
		"type":      "chunk",
		"sessionId": sessionID,
		"attemptId": attemptID,
		"revision":  revision,
		"index":     index,
		"delta":     map[string]any{"kind": kind, "index": 0, "text": text},
	})
}

func (c *wsFakeSidebandConn) pushEnd(sessionID, attemptID string, revision, index int, outcomeKind string) error {
	outcome := map[string]any{"kind": outcomeKind}
	if outcomeKind == "committed" {
		outcome["eventType"] = "assistant/message"
		outcome["seq"] = 9
	}
	return c.notify("assistant/stream", map[string]any{
		"type":      "end",
		"sessionId": sessionID,
		"attemptId": attemptID,
		"revision":  revision,
		"index":     index,
		"outcome":   outcome,
	})
}

func (c *wsFakeSidebandConn) pushSessionEvent(sessionID, eventType string, seq int64) error {
	return c.notify("session/event", map[string]any{
		"sessionId": sessionID,
		"event": map[string]any{
			"type":      eventType,
			"seq":       seq,
			"time":      time.Now().UnixMilli(),
			"surfaceOp": "append",
			"data":      map[string]any{"seq": seq},
		},
	})
}

func (c *wsFakeSidebandConn) pushSubagentUpdate(params map[string]any) error {
	return c.notify("subagents/update", params)
}

func (c *wsFakeSidebandConn) pushCompactionUpdate(params map[string]any) error {
	return c.notify("compaction/update", params)
}

func (c *wsFakeSidebandConn) pushCompactionSummaryChunk(sessionID, compactionID string, index int, text string) error {
	return c.notify("compaction/summaryChunk", map[string]any{
		"sessionId":    sessionID,
		"compactionId": compactionID,
		"index":        index,
		"text":         text,
		"time":         time.Now().UnixMilli(),
	})
}

func (c *wsFakeSidebandConn) pushPermissionCatalogChanged(catalog map[string]any) error {
	return c.notify("permissions/catalog-changed", map[string]any{"catalog": catalog})
}

func (c *wsFakeSidebandConn) pushPermissionChanged(state map[string]any) error {
	return c.notify("permissions/changed", state)
}

func (c *wsFakeSidebandConn) pushApprovalRequest(params map[string]any) error {
	return c.notify("approval/request", params)
}

func (c *wsFakeSidebandConn) pushSessionUpdated(params map[string]any) error {
	return c.notify("sessions/updated", params)
}

func (c *wsFakeSidebandConn) pushQueueUpdated(snapshot map[string]any) error {
	return c.notify("queue/updated", snapshot)
}

func (c *wsFakeSidebandConn) pushPlanUpdate(params map[string]any) error {
	return c.notify("plan/update", params)
}
