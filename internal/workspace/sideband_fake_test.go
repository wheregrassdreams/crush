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

	mu     sync.Mutex
	closed bool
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
	}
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
		t:                 t,
		token:             "workspace-sideband-token",
		socketPath:        filepath.Join(dir, "sideband.sock"),
		discoveryPath:     filepath.Join(dir, "dsh-acp-completion.json"),
		conns:             make(chan *wsFakeSidebandConn, 16),
		acceptDone:        make(chan struct{}),
		features:          features,
		commandsBySession: make(map[string][]map[string]any),
		commandLists:      make(chan string, 64),
		commandExecutes:   make(chan wsFakeCommandExecute, 64),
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
	}
	order := []string{"stream", "session", "commands", "user-questions", "permissions", "jobs"}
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
		default:
			if len(env.ID) > 0 && string(env.ID) != "null" {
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
