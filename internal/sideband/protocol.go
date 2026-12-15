package sideband

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// JSON-RPC error codes defined by the sideband protocol.
const (
	CodeParseError          = -32700
	CodeInvalidRequest      = -32600
	CodeMethodNotFound      = -32601
	CodeInvalidParams       = -32602
	CodeInternalError       = -32603
	CodeUnauthenticated     = -32001
	CodeUnsupportedProtocol = -32002
	CodeFeatureUnavailable  = -32003
	CodeStaleRevision       = -32004
	CodeNotFound            = -32005
	CodeCancelled           = -32006
	CodeConflict            = -32007
)

// Client errors returned by Connect and request methods. Use errors.Is to
// match them; RPCError preserves the server's code and data.
var (
	// ErrClosed means the client was closed locally.
	ErrClosed = errors.New("sideband: client closed")
	// ErrDisconnected means the transport ended unexpectedly.
	ErrDisconnected = errors.New("sideband: disconnected")
	// ErrRequestTimeout means a request did not complete before its deadline.
	ErrRequestTimeout = errors.New("sideband: request timed out")
	// ErrAuthentication means the bearer token was missing or rejected.
	ErrAuthentication = errors.New("sideband: authentication failed")
	// ErrUnsupportedProtocol means the protocol version is not supported.
	ErrUnsupportedProtocol = errors.New("sideband: unsupported protocol version")
	// ErrFeatureUnavailable means a required feature was missing, planned or
	// not negotiated during initialize.
	ErrFeatureUnavailable = errors.New("sideband: required feature unavailable")
	// ErrProtocol means the peer sent malformed JSON-RPC.
	ErrProtocol = errors.New("sideband: protocol error")
)

// RPCError is a JSON-RPC error response from the sideband server.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

// Error implements error.
func (e *RPCError) Error() string {
	if e == nil {
		return "<nil>"
	}
	msg := fmt.Sprintf("sideband: rpc error %d: %s", e.Code, e.Message)
	if len(e.Data) > 0 {
		msg += ": " + strings.TrimSpace(string(e.Data))
	}
	return msg
}

// Is maps the stable sideband error codes onto the package error sentinels so
// callers can branch with errors.Is instead of comparing numbers.
func (e *RPCError) Is(target error) bool {
	if e == nil {
		return false
	}
	switch e.Code {
	case CodeUnauthenticated:
		return target == ErrAuthentication
	case CodeUnsupportedProtocol:
		return target == ErrUnsupportedProtocol
	case CodeFeatureUnavailable:
		return target == ErrFeatureUnavailable
	}
	return false
}

// ClientInfo is the advisory client metadata sent during initialize.
type ClientInfo struct {
	Name    string `json:"name,omitempty"`
	Version string `json:"version,omitempty"`
}

// Auth is the bearer authentication block sent during initialize.
type Auth struct {
	Scheme string `json:"scheme"`
	Token  string `json:"token"`
}

// InitializeParams is the first request on every sideband connection.
type InitializeParams struct {
	ProtocolVersion   int        `json:"protocolVersion"`
	Auth              Auth       `json:"auth"`
	Client            ClientInfo `json:"client,omitempty"`
	RequestedFeatures []string   `json:"requestedFeatures,omitempty"`
}

// Feature describes one entry of the server feature manifest.
type Feature struct {
	Version           int      `json:"version"`
	State             string   `json:"state"`
	Methods           []string `json:"methods,omitempty"`
	Services          []string `json:"services,omitempty"`
	ServicesAvailable bool     `json:"servicesAvailable,omitempty"`
}

// Limits reports server-side message limits.
type Limits struct {
	MaxMessageBytes int `json:"maxMessageBytes,omitempty"`
}

// InitializeResult is the server handshake result.
type InitializeResult struct {
	ProtocolVersion    int                `json:"protocolVersion"`
	Server             ServerInfo         `json:"server"`
	Authenticated      bool               `json:"authenticated"`
	NegotiatedFeatures []string           `json:"negotiatedFeatures"`
	Features           map[string]Feature `json:"features"`
	Limits             Limits             `json:"limits"`
}

// SubscribeParams selects sessions and channels for the connection's
// single subscription.
type SubscribeParams struct {
	Sessions []string `json:"sessions,omitempty"`
	Channels []string `json:"channels,omitempty"`
}

// SubscribeResult acknowledges a subscription.
type SubscribeResult struct {
	SubscriptionID string           `json:"subscriptionId"`
	Sessions       []string         `json:"sessions,omitempty"`
	Channels       []string         `json:"channels,omitempty"`
	Cursors        map[string]int64 `json:"cursors,omitempty"`
}

// FeaturesResult is returned by the features request.
type FeaturesResult struct {
	ProtocolVersion int                `json:"protocolVersion"`
	Features        map[string]Feature `json:"features"`
}

// PingResult is returned by ping.
type PingResult struct {
	Pong            bool    `json:"pong"`
	ProtocolVersion int     `json:"protocolVersion"`
	ServerTime      int64   `json:"serverTime"`
	Echo            *string `json:"echo,omitempty"`
}

// Stream frame types.
const (
	StreamFrameStart = "start"
	StreamFrameChunk = "chunk"
	StreamFrameEnd   = "end"
)

// Stream delta kinds.
const (
	DeltaBlockStart = "block-start"
	DeltaText       = "text-delta"
	DeltaReasoning  = "reasoning-delta"
	DeltaToolCall   = "tool-call-delta"
	DeltaBlockEnd   = "block-end"
	DeltaUsage      = "usage"
	DeltaFinish     = "finish"
	DeltaUnknown    = "unknown"
)

// Stream outcome kinds.
const (
	OutcomeCommitted = "committed"
	OutcomeAbandoned = "abandoned"
)

// StreamNotification is one assistant/stream notification. The server sends
// the frame flat in params or wrapped as {sessionId, frame}; DecodeStream
// accepts both shapes.
type StreamNotification struct {
	SessionID string
	Frame     StreamFrame
}

// StreamFrame is one live assistant-stream frame.
type StreamFrame struct {
	Type      string         `json:"type"`
	SessionID string         `json:"sessionId,omitempty"`
	AttemptID string         `json:"attemptId"`
	Revision  int            `json:"revision"`
	Turn      int            `json:"turn,omitempty"`
	Step      int            `json:"step,omitempty"`
	Index     int            `json:"index,omitempty"`
	Time      int64          `json:"time,omitempty"`
	Delta     *StreamDelta   `json:"delta,omitempty"`
	Outcome   *StreamOutcome `json:"outcome,omitempty"`
}

// StreamDelta is one mapped DSH StreamChunk delta.
type StreamDelta struct {
	Kind           string          `json:"kind"`
	Index          int             `json:"index,omitempty"`
	BlockType      string          `json:"blockType,omitempty"`
	Text           string          `json:"text,omitempty"`
	CallID         string          `json:"callId,omitempty"`
	Name           string          `json:"name,omitempty"`
	ArgumentsDelta string          `json:"argumentsDelta,omitempty"`
	Block          json.RawMessage `json:"block,omitempty"`
	Usage          json.RawMessage `json:"usage,omitempty"`
	Reason         string          `json:"reason,omitempty"`
	ReplayState    json.RawMessage `json:"replayState,omitempty"`
	Raw            json.RawMessage `json:"raw,omitempty"`
}

// StreamOutcome terminates an attempt: committed references a durable event
// seq, abandoned has no durable event.
type StreamOutcome struct {
	Kind      string `json:"kind"`
	EventType string `json:"eventType,omitempty"`
	Seq       int64  `json:"seq,omitempty"`
}

// SessionEventNotification is one durable session/event notification.
type SessionEventNotification struct {
	SessionID string       `json:"sessionId"`
	Event     SessionEvent `json:"event"`
}

// SessionEvent is the durable DSH session event envelope. Data stays raw so
// unknown event types are ignored without loss or errors.
type SessionEvent struct {
	Type            string          `json:"type"`
	Seq             int64           `json:"seq"`
	Time            int64           `json:"time"`
	Data            json.RawMessage `json:"data,omitempty"`
	SurfaceOp       json.RawMessage `json:"surfaceOp,omitempty"`
	SourceEventSeqs []int64         `json:"sourceEventSeqs,omitempty"`
	Ignorable       bool            `json:"ignorable,omitempty"`
}

// DecodeStreamNotification decodes the params of an assistant/stream
// notification, accepting both the flat frame shape emitted by the plugin and
// the {sessionId, frame} wrapper shape documented for clients.
func DecodeStreamNotification(params json.RawMessage) (StreamNotification, error) {
	var envelope struct {
		SessionID string          `json:"sessionId"`
		Type      string          `json:"type"`
		Frame     json.RawMessage `json:"frame"`
	}
	if err := json.Unmarshal(params, &envelope); err != nil {
		return StreamNotification{}, fmt.Errorf("sideband: decode assistant/stream: %w", err)
	}
	var frame StreamFrame
	if len(envelope.Frame) > 0 && envelope.Type == "" {
		if err := json.Unmarshal(envelope.Frame, &frame); err != nil {
			return StreamNotification{}, fmt.Errorf("sideband: decode assistant/stream frame: %w", err)
		}
		if frame.SessionID == "" {
			frame.SessionID = envelope.SessionID
		}
	} else {
		if err := json.Unmarshal(params, &frame); err != nil {
			return StreamNotification{}, fmt.Errorf("sideband: decode assistant/stream frame: %w", err)
		}
		if frame.SessionID == "" {
			frame.SessionID = envelope.SessionID
		}
	}
	return StreamNotification{SessionID: frame.SessionID, Frame: frame}, nil
}

type rpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      uint64 `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
	Result  json.RawMessage `json:"result"`
	Error   *RPCError       `json:"error"`
}

func parseRPCID(raw json.RawMessage) (uint64, bool) {
	raw = json.RawMessage(strings.TrimSpace(string(raw)))
	if len(raw) == 0 || string(raw) == "null" {
		return 0, false
	}
	if len(raw) > 0 && raw[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return 0, false
		}
		id, err := strconv.ParseUint(s, 10, 64)
		return id, err == nil
	}
	id, err := strconv.ParseUint(string(raw), 10, 64)
	return id, err == nil
}

func validateReadyFeatures(result InitializeResult, required, requested []string) error {
	if len(required) == 0 {
		return nil
	}
	negotiated := make(map[string]bool, len(result.NegotiatedFeatures))
	for _, name := range result.NegotiatedFeatures {
		negotiated[name] = true
	}
	for _, name := range required {
		feat, ok := result.Features[name]
		switch {
		case !ok:
			return fmt.Errorf("%w: feature %q is not in the server manifest", ErrFeatureUnavailable, name)
		case feat.State != "ready":
			return fmt.Errorf("%w: feature %q has state %q", ErrFeatureUnavailable, name, feat.State)
		case !negotiated[name]:
			return fmt.Errorf("%w: feature %q was not negotiated (requested=%v negotiated=%v)",
				ErrFeatureUnavailable, name, requested, result.NegotiatedFeatures)
		}
	}
	return nil
}
