package sideband

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultDialTimeout      = 5 * time.Second
	defaultHandshakeTimeout = 10 * time.Second
	defaultWriteTimeout     = 10 * time.Second
	defaultRequestTimeout   = 10 * time.Second
	defaultMaxMessageBytes  = 64 * 1024 * 1024
	readerBufferBytes       = 64 * 1024
)

// Options configures a sideband client connection and its callbacks. Zero
// values use the documented defaults and the process environment.
type Options struct {
	// DiscoveryFile overrides $DSH_SIDEBAND_DISCOVERY.
	DiscoveryFile string
	// SocketPath overrides $DSH_SIDEBAND_SOCKET. When set, discovery is not
	// read.
	SocketPath string
	// Transport overrides $DSH_SIDEBAND_TRANSPORT when SocketPath is set.
	Transport string
	// Token overrides $DSH_SIDEBAND_TOKEN for a direct socket.
	Token string

	// RequestedFeatures is sent during initialize. Nil requests the ready
	// streaming and session-events features.
	RequestedFeatures []string
	// RequiredFeatures defaults to RequestedFeatures and must be ready and
	// negotiated during initialize.
	RequiredFeatures []string
	// Sessions is the subscribe session filter. Nil subscribes to "*".
	Sessions []string
	// Channels is the subscribe channel list. Nil subscribes to stream and
	// session.
	Channels []string

	ClientName    string
	ClientVersion string

	DialTimeout      time.Duration
	HandshakeTimeout time.Duration
	WriteTimeout     time.Duration
	// RequestTimeout is the default deadline for Call, Ping and Features when
	// the caller's context has no deadline. A caller-supplied deadline is
	// honored as-is, even when it is longer, so long-running RPCs (such as
	// commands.execute awaiting compaction) can set their own bounded
	// deadline. Context cancellation is always honored.
	RequestTimeout time.Duration
	// MaxMessageBytes bounds one inbound NDJSON line. Nil uses a large
	// default (64 MiB) because durable events can exceed the plugin's 16 MiB
	// inbound limit.
	MaxMessageBytes int

	// OnStream is called on the read loop for each assistant/stream
	// notification.
	OnStream func(StreamNotification)
	// OnSessionEvent is called on the read loop for each session/event
	// notification.
	OnSessionEvent func(SessionEventNotification)
	// OnPermissionCatalogChanged is called on the read loop for each
	// permissions/catalog-changed notification.
	OnPermissionCatalogChanged func(PermissionCatalogChangedNotification)
	// OnPermissionChanged is called on the read loop for each
	// permissions/changed notification.
	OnPermissionChanged func(PermissionChangedNotification)
	// OnApprovalRequest is called on the read loop for each observe-only
	// approval/request metadata notification.
	OnApprovalRequest func(ApprovalRequestNotification)
	// OnNotification is called on the read loop for every notification before
	// typed dispatch. Keep it non-blocking.
	OnNotification func(method string, params json.RawMessage)
	// OnRequest handles server-initiated JSON-RPC requests. It runs on its own
	// goroutine so the read loop never blocks while waiting for a user. The
	// context is cancelled when the connection closes. Returning a value sends
	// a JSON-RPC result; returning an *RPCError preserves its code and data;
	// any other error becomes an internal error.
	OnRequest func(ctx context.Context, method string, params json.RawMessage) (any, error)
	// OnDisconnect is called once when the active connection ends, including
	// on Close.
	OnDisconnect func(error)
}

func (o Options) withDefaults() Options {
	if o.ClientName == "" {
		o.ClientName = "crush"
	}
	if o.ClientVersion == "" {
		o.ClientVersion = "acp-frontend"
	}
	if o.DialTimeout <= 0 {
		o.DialTimeout = defaultDialTimeout
	}
	if o.HandshakeTimeout <= 0 {
		o.HandshakeTimeout = defaultHandshakeTimeout
	}
	if o.WriteTimeout <= 0 {
		o.WriteTimeout = defaultWriteTimeout
	}
	if o.RequestTimeout <= 0 {
		o.RequestTimeout = defaultRequestTimeout
	}
	if o.MaxMessageBytes <= 0 {
		o.MaxMessageBytes = defaultMaxMessageBytes
	}
	if o.RequestedFeatures == nil {
		o.RequestedFeatures = []string{"streaming", "session-events"}
	}
	if o.RequiredFeatures == nil {
		o.RequiredFeatures = append([]string(nil), o.RequestedFeatures...)
	}
	if o.Sessions == nil {
		o.Sessions = []string{"*"}
	}
	if o.Channels == nil {
		o.Channels = []string{"stream", "session"}
	}
	return o
}

func (o Options) endpointOptions() Options {
	return Options{
		DiscoveryFile: o.DiscoveryFile,
		SocketPath:    o.SocketPath,
		Transport:     o.Transport,
		Token:         o.Token,
	}
}

type rpcResponse struct {
	result json.RawMessage
	err    error
}

type connSession struct {
	conn         net.Conn
	reader       *bufio.Reader
	writeMu      sync.Mutex
	mu           sync.Mutex
	pending      map[uint64]chan rpcResponse
	closed       bool
	err          error
	done         chan struct{}
	closeOnce    sync.Once
	nextID       atomic.Uint64
	writeTimeout time.Duration
	maxLineBytes int
	ctx          context.Context
	cancel       context.CancelFunc
}

func newConnSession(conn net.Conn, opts Options) *connSession {
	ctx, cancel := context.WithCancel(context.Background())
	return &connSession{
		conn:         conn,
		reader:       bufio.NewReaderSize(conn, readerBufferBytes),
		pending:      make(map[uint64]chan rpcResponse),
		done:         make(chan struct{}),
		writeTimeout: opts.WriteTimeout,
		maxLineBytes: opts.MaxMessageBytes,
		ctx:          ctx,
		cancel:       cancel,
	}
}

// Err returns the reason the connection ended, if any.
func (s *connSession) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

func (s *connSession) close(err error) {
	s.closeOnce.Do(func() {
		if err == nil {
			err = ErrClosed
		}
		s.mu.Lock()
		s.closed = true
		s.err = err
		pending := s.pending
		s.pending = nil
		s.mu.Unlock()
		if s.conn != nil {
			_ = s.conn.Close()
		}
		if s.cancel != nil {
			s.cancel()
		}
		for _, ch := range pending {
			select {
			case ch <- rpcResponse{err: err}:
			default:
			}
		}
		close(s.done)
	})
}

func (s *connSession) removePending(id uint64) {
	s.mu.Lock()
	delete(s.pending, id)
	s.mu.Unlock()
}

func (s *connSession) writeLine(line []byte) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.writeTimeout > 0 && s.conn != nil {
		_ = s.conn.SetWriteDeadline(time.Now().Add(s.writeTimeout))
		defer func() { _ = s.conn.SetWriteDeadline(time.Time{}) }()
	}
	_, err := s.conn.Write(append(line, '\n'))
	return err
}

func (s *connSession) request(ctx context.Context, method string, params any, result any) error {
	id := s.nextID.Add(1)
	ch := make(chan rpcResponse, 1)
	s.mu.Lock()
	if s.closed {
		err := s.err
		s.mu.Unlock()
		if err == nil {
			err = ErrClosed
		}
		return err
	}
	s.pending[id] = ch
	s.mu.Unlock()

	line, err := json.Marshal(rpcRequest{
		JSONRPC: "2.0",
		ID:      id,
		Method:  method,
		Params:  params,
	})
	if err != nil {
		s.removePending(id)
		return fmt.Errorf("sideband: encode %s request: %w", method, err)
	}
	if err := s.writeLine(line); err != nil {
		s.removePending(id)
		return fmt.Errorf("%w: write %s: %w", ErrDisconnected, method, err)
	}

	select {
	case resp := <-ch:
		if resp.err != nil {
			return resp.err
		}
		if result != nil && len(resp.result) > 0 {
			if err := json.Unmarshal(resp.result, result); err != nil {
				return fmt.Errorf("sideband: decode %s result: %w", method, err)
			}
		}
		return nil
	case <-ctx.Done():
		s.removePending(id)
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("%w: %s: %w", ErrRequestTimeout, method, ctx.Err())
		}
		return ctx.Err()
	case <-s.done:
		s.removePending(id)
		if err := s.Err(); err != nil {
			return err
		}
		return ErrDisconnected
	}
}

func (s *connSession) readLine() (string, error) {
	line, err := s.reader.ReadBytes('\n')
	if len(line) > s.maxLineBytes {
		return "", fmt.Errorf("%w: message exceeds %d bytes", ErrProtocol, s.maxLineBytes)
	}
	if err != nil {
		if errors.Is(err, io.EOF) && len(line) > 0 {
			return strings.TrimRight(string(line), "\r"), nil
		}
		return "", err
	}
	return strings.TrimRight(string(line), "\r\n"), nil
}

// Client is one sideband connection: authenticated, initialized and
// subscribed. Callbacks run on the connection's read goroutine; Close or
// Reconnect stops that goroutine and fails pending requests.
type Client struct {
	opts Options

	mu        sync.Mutex
	sess      *connSession
	closed    bool
	manifest  InitializeResult
	subscribe SubscribeResult
	endpoint  Endpoint
	lastErr   error
}

// Connect resolves the endpoint (using Options, environment variables and the
// discovery file), dials it, performs the authenticated initialize handshake,
// validates the protocol and required ready features, and subscribes to the
// configured sessions and channels. Missing discovery returns an error
// wrapping ErrNotConfigured.
func Connect(ctx context.Context, opts Options) (*Client, error) {
	c := &Client{opts: opts.withDefaults()}
	if err := c.connect(ctx); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *Client) connect(ctx context.Context) error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return ErrClosed
	}
	c.mu.Unlock()

	ep, err := ResolveEndpoint(c.opts.endpointOptions())
	if err != nil {
		c.setLastErr(err)
		return err
	}
	s, manifest, sub, err := c.dialAndHandshake(ctx, ep)
	if err != nil {
		c.setLastErr(err)
		return err
	}

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		s.close(ErrClosed)
		return ErrClosed
	}
	select {
	case <-s.done:
		c.mu.Unlock()
		err := s.Err()
		if err == nil {
			err = ErrDisconnected
		}
		c.setLastErr(err)
		return err
	default:
	}
	c.sess = s
	c.manifest = manifest
	c.subscribe = sub
	c.endpoint = ep
	c.lastErr = nil
	c.mu.Unlock()
	return nil
}

func (c *Client) setLastErr(err error) {
	c.mu.Lock()
	c.lastErr = err
	c.mu.Unlock()
}

func (c *Client) dialAndHandshake(ctx context.Context, ep Endpoint) (*connSession, InitializeResult, SubscribeResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, InitializeResult{}, SubscribeResult{}, err
	}
	dialer := &net.Dialer{Timeout: c.opts.DialTimeout}
	conn, err := dialer.DialContext(ctx, ep.Network, ep.Address)
	if err != nil {
		return nil, InitializeResult{}, SubscribeResult{}, fmt.Errorf("sideband: dial %s %s: %w", ep.Network, ep.Address, err)
	}
	s := newConnSession(conn, c.opts)
	if c.opts.HandshakeTimeout > 0 {
		_ = conn.SetDeadline(time.Now().Add(c.opts.HandshakeTimeout))
	}
	go c.readLoop(s)

	hsCtx, cancel := context.WithTimeout(ctx, c.opts.HandshakeTimeout)
	defer cancel()

	var initResult InitializeResult
	initParams := InitializeParams{
		ProtocolVersion:   ProtocolVersion,
		Auth:              Auth{Scheme: "bearer", Token: ep.Token},
		Client:            ClientInfo{Name: c.opts.ClientName, Version: c.opts.ClientVersion},
		RequestedFeatures: c.opts.RequestedFeatures,
	}
	if err := s.request(hsCtx, "initialize", initParams, &initResult); err != nil {
		s.close(err)
		return nil, InitializeResult{}, SubscribeResult{}, err
	}
	if initResult.ProtocolVersion != ProtocolVersion {
		err := fmt.Errorf("%w: server reported protocolVersion %d, want %d",
			ErrUnsupportedProtocol, initResult.ProtocolVersion, ProtocolVersion)
		s.close(err)
		return nil, InitializeResult{}, SubscribeResult{}, err
	}
	if !initResult.Authenticated {
		err := fmt.Errorf("%w: server reported authenticated=false", ErrAuthentication)
		s.close(err)
		return nil, InitializeResult{}, SubscribeResult{}, err
	}
	if err := validateReadyFeatures(initResult, c.opts.RequiredFeatures, c.opts.RequestedFeatures); err != nil {
		s.close(err)
		return nil, InitializeResult{}, SubscribeResult{}, err
	}

	var subResult SubscribeResult
	subParams := SubscribeParams{Sessions: c.opts.Sessions, Channels: c.opts.Channels}
	if err := s.request(hsCtx, "subscribe", subParams, &subResult); err != nil {
		s.close(err)
		return nil, InitializeResult{}, SubscribeResult{}, err
	}
	// Clear the handshake deadline so the long-lived notification stream does
	// not time out while idle. Writes still set their own deadline.
	_ = conn.SetDeadline(time.Time{})
	return s, initResult, subResult, nil
}

func (c *Client) readLoop(s *connSession) {
	err := s.readLoop(c.dispatchNotification, c.opts.OnRequest)
	if err == nil {
		err = ErrDisconnected
	} else if !errors.Is(err, ErrClosed) && !errors.Is(err, ErrDisconnected) {
		err = fmt.Errorf("%w: %v", ErrDisconnected, err)
	}
	s.close(err)

	c.mu.Lock()
	active := c.sess == s
	if active {
		c.sess = nil
		c.lastErr = s.Err()
	}
	cb := c.opts.OnDisconnect
	c.mu.Unlock()
	if active && cb != nil {
		safeDisconnect(cb, s.Err())
	}
}

func (s *connSession) readLoop(dispatch func(method string, params json.RawMessage), onRequest func(context.Context, string, json.RawMessage) (any, error)) error {
	for {
		line, err := s.readLine()
		if err != nil {
			if s.isClosed() {
				return nil
			}
			if errors.Is(err, io.EOF) {
				return ErrDisconnected
			}
			return err
		}
		if strings.TrimSpace(line) == "" {
			continue
		}
		var envelope rpcEnvelope
		if err := json.Unmarshal([]byte(line), &envelope); err != nil {
			return fmt.Errorf("%w: invalid JSON line: %w", ErrProtocol, err)
		}
		if envelope.Method != "" {
			if len(envelope.ID) > 0 && string(envelope.ID) != "null" {
				// Server-initiated requests may wait for a user answer, so they
				// run off the read loop and write their own response when done.
				go s.handleRequest(envelope, onRequest)
				continue
			}
			if dispatch != nil {
				dispatch(envelope.Method, envelope.Params)
			}
			continue
		}
		id, ok := parseRPCID(envelope.ID)
		if !ok {
			continue
		}
		s.mu.Lock()
		ch := s.pending[id]
		delete(s.pending, id)
		s.mu.Unlock()
		if ch == nil {
			continue
		}
		if envelope.Error != nil {
			ch <- rpcResponse{err: envelope.Error}
			continue
		}
		ch <- rpcResponse{result: envelope.Result}
	}
}

func (s *connSession) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

func (s *connSession) writeErrorResponse(id json.RawMessage, code int, message string, data json.RawMessage) {
	payload := struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Error   struct {
			Code    int             `json:"code"`
			Message string          `json:"message"`
			Data    json.RawMessage `json:"data,omitempty"`
		} `json:"error"`
	}{
		JSONRPC: "2.0",
		ID:      id,
	}
	payload.Error.Code = code
	payload.Error.Message = message
	payload.Error.Data = data
	line, err := json.Marshal(payload)
	if err == nil {
		_ = s.writeLine(line)
	}
}

func (s *connSession) writeResultResponse(id json.RawMessage, result any) {
	payload := struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Result  any             `json:"result"`
	}{
		JSONRPC: "2.0",
		ID:      id,
		Result:  result,
	}
	line, err := json.Marshal(payload)
	if err == nil {
		_ = s.writeLine(line)
	}
}

func (s *connSession) handleRequest(envelope rpcEnvelope, onRequest func(context.Context, string, json.RawMessage) (any, error)) {
	if onRequest == nil {
		if !s.isClosed() {
			s.writeErrorResponse(envelope.ID, CodeMethodNotFound, "Method not found: "+envelope.Method, nil)
		}
		return
	}
	ctx := s.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	result, err := callOnRequest(onRequest, ctx, envelope.Method, envelope.Params)
	if s.isClosed() {
		return
	}
	if err != nil {
		var rpcErr *RPCError
		switch {
		case errors.As(err, &rpcErr):
			s.writeErrorResponse(envelope.ID, rpcErr.Code, rpcErr.Message, rpcErr.Data)
		case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
			s.writeErrorResponse(envelope.ID, CodeCancelled, err.Error(), nil)
		default:
			s.writeErrorResponse(envelope.ID, CodeInternalError, err.Error(), nil)
		}
		return
	}
	s.writeResultResponse(envelope.ID, result)
}

func callOnRequest(fn func(context.Context, string, json.RawMessage) (any, error), ctx context.Context, method string, params json.RawMessage) (result any, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("sideband: request handler panic: %v", r)
		}
	}()
	return fn(ctx, method, params)
}

func (c *Client) dispatchNotification(method string, params json.RawMessage) {
	if c.opts.OnNotification != nil {
		safeNotification(c.opts.OnNotification, method, params)
	}
	switch method {
	case "assistant/stream":
		notification, err := DecodeStreamNotification(params)
		if err != nil {
			slog.Debug("Sideband: ignoring malformed assistant/stream notification", "error", err)
			return
		}
		if notification.SessionID == "" {
			notification.SessionID = notification.Frame.SessionID
		}
		if c.opts.OnStream != nil {
			callStream(c.opts.OnStream, notification)
		}
	case "session/event":
		var notification SessionEventNotification
		if err := json.Unmarshal(params, &notification); err != nil || notification.SessionID == "" {
			slog.Debug("Sideband: ignoring malformed session/event notification", "error", err)
			return
		}
		if c.opts.OnSessionEvent != nil {
			callSessionEvent(c.opts.OnSessionEvent, notification)
		}
	case "permissions/catalog-changed":
		var notification PermissionCatalogChangedNotification
		if err := json.Unmarshal(params, &notification); err != nil {
			slog.Debug("Sideband: ignoring malformed permissions/catalog-changed notification", "error", err)
			return
		}
		if c.opts.OnPermissionCatalogChanged != nil {
			callPermissionCatalogChanged(c.opts.OnPermissionCatalogChanged, notification)
		}
	case "permissions/changed":
		var notification PermissionChangedNotification
		if err := json.Unmarshal(params, &notification); err != nil || notification.SessionID == "" {
			slog.Debug("Sideband: ignoring malformed permissions/changed notification", "error", err)
			return
		}
		if c.opts.OnPermissionChanged != nil {
			callPermissionChanged(c.opts.OnPermissionChanged, notification)
		}
	case "approval/request":
		var notification ApprovalRequestNotification
		if err := json.Unmarshal(params, &notification); err != nil {
			slog.Debug("Sideband: ignoring malformed approval/request notification", "error", err)
			return
		}
		if c.opts.OnApprovalRequest != nil {
			callApprovalRequest(c.opts.OnApprovalRequest, notification)
		}
	default:
		// Unknown notification methods are ignored for forward compatibility.
	}
}

func callStream(fn func(StreamNotification), n StreamNotification) {
	defer func() { _ = recover() }()
	fn(n)
}

func callSessionEvent(fn func(SessionEventNotification), n SessionEventNotification) {
	defer func() { _ = recover() }()
	fn(n)
}

func callPermissionCatalogChanged(fn func(PermissionCatalogChangedNotification), n PermissionCatalogChangedNotification) {
	defer func() { _ = recover() }()
	fn(n)
}

func callPermissionChanged(fn func(PermissionChangedNotification), n PermissionChangedNotification) {
	defer func() { _ = recover() }()
	fn(n)
}

func callApprovalRequest(fn func(ApprovalRequestNotification), n ApprovalRequestNotification) {
	defer func() { _ = recover() }()
	fn(n)
}

func safeDisconnect(fn func(error), err error) {
	defer func() { _ = recover() }()
	fn(err)
}

func safeNotification(fn func(string, json.RawMessage), method string, params json.RawMessage) {
	defer func() { _ = recover() }()
	fn(method, params)
}

// Close closes the connection, fails pending requests and invokes
// OnDisconnect with ErrClosed. It is safe to call more than once.
func (c *Client) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	s := c.sess
	c.sess = nil
	c.lastErr = ErrClosed
	cb := c.opts.OnDisconnect
	c.mu.Unlock()
	if s != nil {
		s.close(ErrClosed)
		if cb != nil {
			safeDisconnect(cb, ErrClosed)
		}
	}
	return nil
}

// Reconnect closes the current transport and establishes a fresh connection
// by re-resolving the endpoint (re-reading the discovery file, which may carry
// a new socket path and token after a server restart), re-running initialize
// and re-subscribing.
func (c *Client) Reconnect(ctx context.Context) error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return ErrClosed
	}
	old := c.sess
	c.sess = nil
	c.mu.Unlock()
	if old != nil {
		old.close(ErrDisconnected)
	}
	return c.connect(ctx)
}

// Done returns a channel closed when the current connection ends.
func (c *Client) Done() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sess == nil {
		ch := make(chan struct{})
		close(ch)
		return ch
	}
	return c.sess.done
}

// Err returns the last connection/request error, or nil while connected.
func (c *Client) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sess != nil {
		return c.sess.Err()
	}
	return c.lastErr
}

// Endpoint returns the endpoint the client connected to.
func (c *Client) Endpoint() Endpoint {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.endpoint
}

// InitializeResult returns the handshake manifest from the current
// connection.
func (c *Client) InitializeResult() InitializeResult {
	c.mu.Lock()
	defer c.mu.Unlock()
	res := c.manifest
	res.NegotiatedFeatures = append([]string(nil), res.NegotiatedFeatures...)
	if res.Features != nil {
		features := make(map[string]Feature, len(res.Features))
		for name, feat := range res.Features {
			feat.Methods = append([]string(nil), feat.Methods...)
			feat.Services = append([]string(nil), feat.Services...)
			features[name] = feat
		}
		res.Features = features
	}
	return res
}

// SubscribeResult returns the active subscription acknowledgement.
func (c *Client) SubscribeResult() SubscribeResult {
	c.mu.Lock()
	defer c.mu.Unlock()
	res := c.subscribe
	res.Sessions = append([]string(nil), res.Sessions...)
	res.Channels = append([]string(nil), res.Channels...)
	if res.Cursors != nil {
		cursors := make(map[string]int64, len(res.Cursors))
		for id, seq := range res.Cursors {
			cursors[id] = seq
		}
		res.Cursors = cursors
	}
	return res
}

// withRequestTimeout applies Options.RequestTimeout only when ctx has no
// deadline. Caller-supplied deadlines are honored as-is and never shortened.
func (c *Client) withRequestTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, c.opts.RequestTimeout)
}

// Call sends a JSON-RPC request on the active connection and decodes its
// result into result when non-nil. A caller context with a deadline bounds the
// request; otherwise Options.RequestTimeout is the default bound.
func (c *Client) Call(ctx context.Context, method string, params any, result any) error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return ErrClosed
	}
	s := c.sess
	c.mu.Unlock()
	if s == nil {
		return ErrDisconnected
	}
	if ctx == nil {
		ctx = context.Background()
	}
	reqCtx, cancel := c.withRequestTimeout(ctx)
	defer cancel()
	return s.request(reqCtx, method, params, result)
}

// Ping sends a ping request and validates the pong. An optional echo value is
// echoed back by the server.
func (c *Client) Ping(ctx context.Context, echo *string) (PingResult, error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return PingResult{}, ErrClosed
	}
	s := c.sess
	c.mu.Unlock()
	if s == nil {
		return PingResult{}, ErrDisconnected
	}
	if ctx == nil {
		ctx = context.Background()
	}
	pingCtx, cancel := c.withRequestTimeout(ctx)
	defer cancel()
	params := map[string]any{}
	if echo != nil {
		params["echo"] = *echo
	}
	var res PingResult
	if err := s.request(pingCtx, "ping", params, &res); err != nil {
		return PingResult{}, err
	}
	if !res.Pong {
		return PingResult{}, fmt.Errorf("%w: ping returned pong=false", ErrProtocol)
	}
	return res, nil
}

// Features fetches the live feature manifest.
func (c *Client) Features(ctx context.Context) (FeaturesResult, error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return FeaturesResult{}, ErrClosed
	}
	s := c.sess
	c.mu.Unlock()
	if s == nil {
		return FeaturesResult{}, ErrDisconnected
	}
	if ctx == nil {
		ctx = context.Background()
	}
	reqCtx, cancel := c.withRequestTimeout(ctx)
	defer cancel()
	var res FeaturesResult
	if err := s.request(reqCtx, "features", nil, &res); err != nil {
		return FeaturesResult{}, err
	}
	return res, nil
}

// PermissionsCatalog fetches the permission preset catalog. sessionID is
// optional; when set the result includes the session's current preset.
func (c *Client) PermissionsCatalog(ctx context.Context, sessionID string) (PermissionCatalog, error) {
	params := map[string]any{}
	if sessionID != "" {
		params["sessionId"] = sessionID
	}
	var res PermissionCatalog
	if err := c.Call(ctx, "permissions.catalog", params, &res); err != nil {
		return PermissionCatalog{}, err
	}
	return res, nil
}

// PermissionsCurrent fetches the effective permission state for a session.
func (c *Client) PermissionsCurrent(ctx context.Context, sessionID string) (PermissionState, error) {
	var res PermissionState
	if err := c.Call(ctx, "permissions.current", map[string]any{"sessionId": sessionID}, &res); err != nil {
		return PermissionState{}, err
	}
	return res, nil
}

// PermissionsSet selects a permission preset for a session and returns the
// resulting effective state.
func (c *Client) PermissionsSet(ctx context.Context, sessionID, preset string) (PermissionState, error) {
	var res PermissionState
	params := map[string]any{"sessionId": sessionID, "preset": preset}
	if err := c.Call(ctx, "permissions.set", params, &res); err != nil {
		return PermissionState{}, err
	}
	return res, nil
}

// PlanGet reads the durable plan mode state and pending selection for a
// session through plan.get.
func (c *Client) PlanGet(ctx context.Context, sessionID string) (PlanState, error) {
	var res PlanState
	params := map[string]any{"sessionId": sessionID}
	if err := c.Call(ctx, "plan.get", params, &res); err != nil {
		return PlanState{}, err
	}
	return res, nil
}

// PlanSet selects whether plan mode should be active through plan.set and
// returns the server's resulting state and native outcome.
func (c *Client) PlanSet(ctx context.Context, sessionID string, active bool) (PlanSetResult, error) {
	var res PlanSetResult
	params := map[string]any{"sessionId": sessionID, "active": active}
	if err := c.Call(ctx, "plan.set", params, &res); err != nil {
		return PlanSetResult{}, err
	}
	return res, nil
}

// PermissionCatalog is a convenience alias for [Client.PermissionsCatalog].
func (c *Client) PermissionCatalog(ctx context.Context, sessionID string) (PermissionCatalog, error) {
	return c.PermissionsCatalog(ctx, sessionID)
}

// PermissionCurrent is a convenience alias for [Client.PermissionsCurrent].
func (c *Client) PermissionCurrent(ctx context.Context, sessionID string) (PermissionState, error) {
	return c.PermissionsCurrent(ctx, sessionID)
}

// PermissionSet is a convenience alias for [Client.PermissionsSet].
func (c *Client) PermissionSet(ctx context.Context, sessionID, preset string) (PermissionState, error) {
	return c.PermissionsSet(ctx, sessionID, preset)
}
