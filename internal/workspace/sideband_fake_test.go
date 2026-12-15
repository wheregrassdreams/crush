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

	mu     sync.Mutex
	closed bool
}

type wsFakeSidebandConn struct {
	server *wsFakeSideband
	conn   net.Conn

	writeMu      sync.Mutex
	subscribedCh chan struct{}
	subOnce      sync.Once
	closedCh     chan struct{}
	closeOnce    sync.Once
}

func startWSFakeSideband(t *testing.T) *wsFakeSideband {
	t.Helper()
	dir := t.TempDir()
	s := &wsFakeSideband{
		t:             t,
		token:         "workspace-sideband-token",
		socketPath:    filepath.Join(dir, "sideband.sock"),
		discoveryPath: filepath.Join(dir, "dsh-acp-completion.json"),
		conns:         make(chan *wsFakeSidebandConn, 16),
		acceptDone:    make(chan struct{}),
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
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal([]byte(line), &env); err != nil {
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
			features := map[string]any{
				"streaming":      map[string]any{"version": 1, "state": "ready", "methods": []string{"assistant/stream"}},
				"session-events": map[string]any{"version": 1, "state": "ready", "methods": []string{"session/event"}},
			}
			_ = c.send(map[string]any{
				"jsonrpc": "2.0",
				"id":      env.ID,
				"result": map[string]any{
					"protocolVersion":    1,
					"server":             map[string]any{"name": "@local/dsh-acp-completion", "version": "0.1.0"},
					"authenticated":      true,
					"negotiatedFeatures": []string{"streaming", "session-events"},
					"features":           features,
				},
			})
		case "subscribe":
			_ = c.send(map[string]any{
				"jsonrpc": "2.0",
				"id":      env.ID,
				"result": map[string]any{
					"subscriptionId": "sub-1",
					"sessions":       []string{"*"},
					"channels":       []string{"stream", "session"},
				},
			})
			c.subOnce.Do(func() { close(c.subscribedCh) })
		case "ping":
			_ = c.send(map[string]any{
				"jsonrpc": "2.0",
				"id":      env.ID,
				"result":  map[string]any{"pong": true, "protocolVersion": 1, "serverTime": time.Now().UnixMilli()},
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
