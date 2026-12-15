package sideband

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type fakeServerConfig struct {
	token                 string
	protocolVersion       int
	resultProtocolVersion int
	features              map[string]Feature
	subscribeErr          *RPCError
	hangMethods           map[string]bool
	discoveryPath         string
	callHandler           func(method string, params json.RawMessage) (any, *RPCError)
}

func defaultFakeFeatures() map[string]Feature {
	return map[string]Feature{
		"streaming": {
			Version: 1,
			State:   "ready",
			Methods: []string{"assistant/stream"},
		},
		"session-events": {
			Version: 1,
			State:   "ready",
			Methods: []string{"session/event"},
		},
		"commands": {
			Version: 1,
			State:   "planned",
			Methods: []string{"commands/list"},
		},
	}
}

type fakeServer struct {
	t             *testing.T
	network       string
	address       string
	socketPath    string
	discoveryPath string
	token         string
	cfg           fakeServerConfig
	listener      net.Listener
	discovery     Discovery

	mu         sync.Mutex
	closed     bool
	conns      []*fakeConn
	nextConn   chan *fakeConn
	initParams []InitializeParams
	subParams  []SubscribeParams
	pingSeen   chan struct{}
	acceptDone chan struct{}
}

func newFakeServer(t *testing.T, network string, cfg fakeServerConfig) *fakeServer {
	t.Helper()
	if cfg.token == "" {
		cfg.token = "test-token"
	}
	if cfg.protocolVersion == 0 {
		cfg.protocolVersion = ProtocolVersion
	}
	if cfg.features == nil {
		cfg.features = defaultFakeFeatures()
	}
	if cfg.discoveryPath == "" {
		cfg.discoveryPath = filepath.Join(t.TempDir(), "dsh-acp-completion.json")
	}
	s := &fakeServer{
		t:             t,
		network:       network,
		cfg:           cfg,
		token:         cfg.token,
		discoveryPath: cfg.discoveryPath,
		nextConn:      make(chan *fakeConn, 16),
		pingSeen:      make(chan struct{}, 16),
		acceptDone:    make(chan struct{}),
	}
	if network == "unix" {
		dir := t.TempDir()
		s.socketPath = filepath.Join(dir, "sideband.sock")
		ln, err := net.Listen("unix", s.socketPath)
		require.NoError(t, err)
		require.NoError(t, os.Chmod(s.socketPath, 0o600))
		s.listener = ln
		s.address = s.socketPath
	} else {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		s.listener = ln
		addr := ln.Addr().(*net.TCPAddr)
		s.address = net.JoinHostPort("127.0.0.1", fmt.Sprintf("%d", addr.Port))
	}
	s.discovery = Discovery{
		SchemaVersion:   DiscoverySchemaVersion,
		ProtocolVersion: ProtocolVersion,
		Server:          ServerInfo{Name: "@local/dsh-acp-completion", Version: "0.1.0"},
		PID:             os.Getpid(),
		StartedAt:       time.Now().UnixMilli(),
		Transport:       network,
		Token:           s.token,
	}
	if network == "unix" {
		s.discovery.SocketPath = s.socketPath
	} else {
		s.discovery.Host = "127.0.0.1"
		_, port, err := net.SplitHostPort(s.address)
		require.NoError(t, err)
		_, _ = fmt.Sscanf(port, "%d", &s.discovery.Port)
	}
	require.NoError(t, writeTestDiscovery(s.discoveryPath, s.discovery))
	go s.acceptLoop()
	t.Cleanup(s.close)
	return s
}

func writeTestDiscovery(path string, disc Discovery) error {
	data, err := json.Marshal(disc)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	_ = os.MkdirAll(dir, 0o700)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (s *fakeServer) acceptLoop() {
	defer close(s.acceptDone)
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			return
		}
		fc := newFakeConn(s, conn)
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			_ = conn.Close()
			return
		}
		s.conns = append(s.conns, fc)
		s.mu.Unlock()
		select {
		case s.nextConn <- fc:
		default:
		}
		go fc.serve()
	}
}

func (s *fakeServer) close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	conns := append([]*fakeConn(nil), s.conns...)
	s.mu.Unlock()
	_ = s.listener.Close()
	for _, c := range conns {
		c.close()
	}
	<-s.acceptDone
	if s.network == "unix" && s.socketPath != "" {
		_ = os.Remove(s.socketPath)
	}
}

func (s *fakeServer) waitConn(t *testing.T) *fakeConn {
	t.Helper()
	select {
	case c := <-s.nextConn:
		return c
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for sideband connection")
		return nil
	}
}

func (s *fakeServer) lastInit(t *testing.T) InitializeParams {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	require.NotEmpty(t, s.initParams)
	return s.initParams[len(s.initParams)-1]
}

func (s *fakeServer) lastSubscribe(t *testing.T) SubscribeParams {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	require.NotEmpty(t, s.subParams)
	return s.subParams[len(s.subParams)-1]
}

type fakeConn struct {
	server  *fakeServer
	conn    net.Conn
	writeMu sync.Mutex

	initCh       chan struct{}
	initOnce     sync.Once
	subscribedCh chan struct{}
	subOnce      sync.Once
	closedCh     chan struct{}
	closeOnce    sync.Once
	responses    chan rpcEnvelope

	mu          sync.Mutex
	initialized bool
	initialize  InitializeParams
}

func newFakeConn(server *fakeServer, conn net.Conn) *fakeConn {
	return &fakeConn{
		server:       server,
		conn:         conn,
		initCh:       make(chan struct{}),
		subscribedCh: make(chan struct{}),
		closedCh:     make(chan struct{}),
		responses:    make(chan rpcEnvelope, 32),
	}
}

func (c *fakeConn) markInit() {
	c.initOnce.Do(func() { close(c.initCh) })
}

func (c *fakeConn) markSubscribed() {
	c.subOnce.Do(func() { close(c.subscribedCh) })
}

func (c *fakeConn) close() {
	c.closeOnce.Do(func() {
		_ = c.conn.Close()
		close(c.closedCh)
	})
}

func (c *fakeConn) waitSubscribed(t *testing.T) {
	t.Helper()
	select {
	case <-c.subscribedCh:
	case <-c.closedCh:
		t.Fatal("connection closed before subscribe completed")
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for subscribe")
	}
}

func (c *fakeConn) waitClosed(t *testing.T) {
	t.Helper()
	select {
	case <-c.closedCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for server connection close")
	}
}

func (c *fakeConn) send(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_, err = c.conn.Write(append(data, '\n'))
	return err
}

func (c *fakeConn) push(method string, params any) error {
	return c.send(map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
		"params":  params,
	})
}

func (c *fakeConn) sendRequest(id any, method string, params any) error {
	return c.send(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	})
}

func (c *fakeConn) waitResponse(t *testing.T) rpcEnvelope {
	t.Helper()
	select {
	case env := <-c.responses:
		return env
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for client response")
		return rpcEnvelope{}
	}
}

func (c *fakeConn) sendResult(id json.RawMessage, result any) {
	_ = c.send(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"result":  result,
	})
}

func (c *fakeConn) sendError(id json.RawMessage, code int, message string, data any) {
	errObj := map[string]any{"code": code, "message": message}
	if data != nil {
		errObj["data"] = data
	}
	_ = c.send(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"error":   errObj,
	})
}

func (c *fakeConn) serve() {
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
		var env rpcEnvelope
		if err := json.Unmarshal([]byte(line), &env); err != nil {
			continue
		}
		if env.Method == "" {
			if len(env.ID) > 0 && string(env.ID) != "null" {
				select {
				case c.responses <- env:
				default:
				}
			}
			continue
		}
		if env.Method == "initialize" {
			c.handleInitialize(env)
			continue
		}
		if !c.isInitialized() {
			c.sendError(env.ID, CodeUnauthenticated, "Not authenticated: send initialize first", map[string]any{"code": "UNAUTHENTICATED"})
			c.close()
			return
		}
		switch env.Method {
		case "subscribe":
			var params SubscribeParams
			if err := json.Unmarshal(env.Params, &params); err != nil {
				c.sendError(env.ID, CodeInvalidParams, "invalid params", nil)
				continue
			}
			if c.server.cfg.subscribeErr != nil {
				e := c.server.cfg.subscribeErr
				c.sendError(env.ID, e.Code, e.Message, rawJSON(e.Data))
				continue
			}
			c.server.mu.Lock()
			c.server.subParams = append(c.server.subParams, params)
			c.server.mu.Unlock()
			sessions := params.Sessions
			if len(sessions) == 0 {
				sessions = []string{"*"}
			}
			channels := params.Channels
			if len(channels) == 0 {
				channels = []string{"stream", "session"}
			}
			c.sendResult(env.ID, SubscribeResult{
				SubscriptionID: "sub-1",
				Sessions:       sessions,
				Channels:       channels,
				Cursors:        map[string]int64{},
			})
			c.markSubscribed()
		case "ping":
			select {
			case c.server.pingSeen <- struct{}{}:
			default:
			}
			if c.server.cfg.hangMethods["ping"] {
				continue
			}
			var p struct {
				Echo *string `json:"echo,omitempty"`
			}
			_ = json.Unmarshal(env.Params, &p)
			res := map[string]any{
				"pong":            true,
				"protocolVersion": c.server.cfg.protocolVersion,
				"serverTime":      time.Now().UnixMilli(),
			}
			if p.Echo != nil {
				res["echo"] = *p.Echo
			}
			c.sendResult(env.ID, res)
		case "features":
			c.server.mu.Lock()
			features := map[string]Feature{}
			for k, v := range c.server.cfg.features {
				features[k] = v
			}
			c.server.mu.Unlock()
			c.sendResult(env.ID, FeaturesResult{
				ProtocolVersion: c.server.cfg.protocolVersion,
				Features:        features,
			})
		default:
			if c.server.cfg.callHandler != nil {
				result, rpcErr := c.server.cfg.callHandler(env.Method, env.Params)
				if rpcErr != nil {
					c.sendError(env.ID, rpcErr.Code, rpcErr.Message, rawJSON(rpcErr.Data))
					continue
				}
				c.sendResult(env.ID, result)
				continue
			}
			c.sendError(env.ID, CodeMethodNotFound, "Method not found: "+env.Method, nil)
		}
	}
}

func (c *fakeConn) isInitialized() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.initialized
}

func (c *fakeConn) handleInitialize(env rpcEnvelope) {
	var params InitializeParams
	if err := json.Unmarshal(env.Params, &params); err != nil {
		c.sendError(env.ID, CodeInvalidParams, "invalid params", nil)
		return
	}
	c.mu.Lock()
	if c.initialized {
		c.mu.Unlock()
		c.sendError(env.ID, CodeInvalidRequest, "Already initialized", nil)
		return
	}
	c.initialize = params
	c.mu.Unlock()

	c.server.mu.Lock()
	c.server.initParams = append(c.server.initParams, params)
	c.server.mu.Unlock()
	c.markInit()

	if params.Auth.Scheme != "bearer" || params.Auth.Token != c.server.token {
		c.sendError(env.ID, CodeUnauthenticated, "Authentication failed", map[string]any{"code": "UNAUTHENTICATED"})
		c.close()
		return
	}
	if params.ProtocolVersion != c.server.cfg.protocolVersion {
		c.sendError(env.ID, CodeUnsupportedProtocol,
			fmt.Sprintf("Unsupported protocol version: %d", params.ProtocolVersion),
			map[string]any{"supported": []int{c.server.cfg.protocolVersion}})
		c.close()
		return
	}
	c.server.mu.Lock()
	features := make(map[string]Feature, len(c.server.cfg.features))
	for k, v := range c.server.cfg.features {
		features[k] = v
	}
	c.server.mu.Unlock()
	ready := make([]string, 0, len(features))
	for name, feat := range features {
		if feat.State == "ready" {
			ready = append(ready, name)
		}
	}
	negotiated := make([]string, 0, len(ready))
	requested := params.RequestedFeatures
	if len(requested) == 0 {
		negotiated = append(negotiated, ready...)
	} else {
		wanted := make(map[string]bool, len(requested))
		for _, name := range requested {
			wanted[name] = true
		}
		for _, name := range ready {
			if wanted[name] {
				negotiated = append(negotiated, name)
			}
		}
	}
	c.mu.Lock()
	c.initialized = true
	c.mu.Unlock()
	resultProtocolVersion := c.server.cfg.protocolVersion
	if c.server.cfg.resultProtocolVersion != 0 {
		resultProtocolVersion = c.server.cfg.resultProtocolVersion
	}
	c.sendResult(env.ID, InitializeResult{
		ProtocolVersion:    resultProtocolVersion,
		Server:             ServerInfo{Name: "@local/dsh-acp-completion", Version: "0.1.0"},
		Authenticated:      true,
		NegotiatedFeatures: negotiated,
		Features:           features,
		Limits:             Limits{MaxMessageBytes: 16 * 1024 * 1024},
	})
}

func rawJSON(raw json.RawMessage) any {
	if len(raw) == 0 {
		return nil
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return string(raw)
	}
	return v
}
