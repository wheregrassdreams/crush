package sideband

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func waitReceive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(3 * time.Second):
		var zero T
		t.Fatalf("timed out waiting for %T", zero)
		return zero
	}
}

func TestResolveEndpointPrecedenceAndValidation(t *testing.T) {
	env := func(values map[string]string) func(string) string {
		return func(key string) string { return values[key] }
	}

	// Default discovery path: $XDG_RUNTIME_DIR/dsh-acp-completion-<uid>.json.
	got := DefaultDiscoveryPath(env(map[string]string{"XDG_RUNTIME_DIR": "/run/user/1000"}))
	require.Equal(t, filepath.Join("/run/user/1000", "dsh-acp-completion-"+processUID()+".json"), got)
	tmpDefault := DefaultDiscoveryPath(func(string) string { return "" })
	require.Equal(t, filepath.Join(os.TempDir(), "dsh-acp-completion-"+processUID()+".json"), tmpDefault)

	// Missing default discovery is ErrNotConfigured, not a hard failure.
	_, err := resolveEndpointWithEnv(Options{}, func(string) string { return "" })
	require.ErrorIs(t, err, ErrNotConfigured)

	// Discovery disabled.
	_, err = resolveEndpointWithEnv(Options{}, env(map[string]string{EnvDiscovery: "off"}))
	require.ErrorIs(t, err, ErrNotConfigured)

	// Explicit socket + token wins over discovery.
	ep, err := resolveEndpointWithEnv(Options{}, env(map[string]string{
		EnvSocket:    "/tmp/sb.sock",
		EnvToken:     "tok-direct",
		EnvDiscovery: "/nonexistent.json",
	}))
	require.NoError(t, err)
	require.Equal(t, "unix", ep.Network)
	require.Equal(t, "/tmp/sb.sock", ep.Address)
	require.Equal(t, "tok-direct", ep.Token)
	require.Equal(t, "env-socket", ep.Source)

	// Discovery is parsed from the configured file.
	dir := t.TempDir()
	path := filepath.Join(dir, "disc.json")
	disc := Discovery{
		SchemaVersion:   1,
		ProtocolVersion: 1,
		Server:          ServerInfo{Name: "srv", Version: "1"},
		Transport:       "tcp",
		Host:            "127.0.0.1",
		Port:            4567,
		Token:           "tok-disc",
	}
	require.NoError(t, writeTestDiscovery(path, disc))
	ep, err = resolveEndpointWithEnv(Options{}, env(map[string]string{EnvDiscovery: path}))
	require.NoError(t, err)
	require.Equal(t, "tcp", ep.Network)
	require.Equal(t, "127.0.0.1:4567", ep.Address)
	require.Equal(t, "tok-disc", ep.Token)
	require.Equal(t, "env-discovery", ep.Source)
	require.NotNil(t, ep.Discovery)
	require.Equal(t, "srv", ep.Discovery.Server.Name)

	// Invalid JSON, non-loopback TCP, and unsupported transport are discovery errors.
	bad := filepath.Join(dir, "bad.json")
	require.NoError(t, os.WriteFile(bad, []byte("{nope"), 0o600))
	_, err = resolveEndpointWithEnv(Options{DiscoveryFile: bad}, func(string) string { return "" })
	require.ErrorIs(t, err, ErrDiscovery)

	nonLoop := disc
	nonLoop.Host = "10.0.0.1"
	nonLoopPath := filepath.Join(dir, "nonloop.json")
	require.NoError(t, writeTestDiscovery(nonLoopPath, nonLoop))
	_, err = resolveEndpointWithEnv(Options{DiscoveryFile: nonLoopPath}, func(string) string { return "" })
	require.ErrorIs(t, err, ErrDiscovery)

	badTransport := disc
	badTransport.Transport = "udp"
	badTransportPath := filepath.Join(dir, "udp.json")
	require.NoError(t, writeTestDiscovery(badTransportPath, badTransport))
	_, err = resolveEndpointWithEnv(Options{DiscoveryFile: badTransportPath}, func(string) string { return "" })
	require.ErrorIs(t, err, ErrDiscovery)
}

func TestConnectHandshakeSubscribePing(t *testing.T) {
	srv := newFakeServer(t, "unix", fakeServerConfig{})
	ctx := context.Background()
	client, err := Connect(ctx, Options{
		DiscoveryFile: srv.discoveryPath,
		ClientName:    "crush-test",
		ClientVersion: "1.2.3",
	})
	require.NoError(t, err)
	defer client.Close()

	conn := srv.waitConn(t)
	conn.waitSubscribed(t)

	init := srv.lastInit(t)
	require.Equal(t, ProtocolVersion, init.ProtocolVersion)
	require.Equal(t, "bearer", init.Auth.Scheme)
	require.Equal(t, srv.token, init.Auth.Token)
	require.Equal(t, "crush-test", init.Client.Name)
	require.Equal(t, "1.2.3", init.Client.Version)
	require.ElementsMatch(t, []string{"streaming", "session-events"}, init.RequestedFeatures)

	sub := srv.lastSubscribe(t)
	require.Equal(t, []string{"*"}, sub.Sessions)
	require.ElementsMatch(t, []string{"stream", "session"}, sub.Channels)

	info := client.InitializeResult()
	require.Equal(t, ProtocolVersion, info.ProtocolVersion)
	require.True(t, info.Authenticated)
	require.ElementsMatch(t, []string{"streaming", "session-events"}, info.NegotiatedFeatures)
	require.Equal(t, "ready", info.Features["streaming"].State)
	require.Equal(t, "planned", info.Features["commands"].State)
	require.Equal(t, "@local/dsh-acp-completion", info.Server.Name)

	ep := client.Endpoint()
	require.Equal(t, "unix", ep.Network)
	require.Equal(t, srv.socketPath, ep.Address)
	require.Equal(t, "option", ep.Source)

	echo := "hello"
	pong, err := client.Ping(ctx, &echo)
	require.NoError(t, err)
	require.True(t, pong.Pong)
	require.Equal(t, ProtocolVersion, pong.ProtocolVersion)
	require.NotNil(t, pong.Echo)
	require.Equal(t, "hello", *pong.Echo)
	waitReceive(t, srv.pingSeen)

	features, err := client.Features(ctx)
	require.NoError(t, err)
	require.Equal(t, "planned", features.Features["commands"].State)
	require.Equal(t, "ready", features.Features["streaming"].State)
}

func TestConnectAuthRejection(t *testing.T) {
	srv := newFakeServer(t, "unix", fakeServerConfig{token: "good-token"})
	client, err := Connect(context.Background(), Options{
		SocketPath: srv.socketPath,
		Token:      "bad-token",
	})
	require.Nil(t, client)
	require.ErrorIs(t, err, ErrAuthentication)
	var rpcErr *RPCError
	require.ErrorAs(t, err, &rpcErr)
	require.Equal(t, CodeUnauthenticated, rpcErr.Code)
	require.Contains(t, string(rpcErr.Data), "UNAUTHENTICATED")

	conn := srv.waitConn(t)
	conn.waitClosed(t)
}

func TestConnectUnsupportedProtocol(t *testing.T) {
	t.Run("server rejects request", func(t *testing.T) {
		srv := newFakeServer(t, "unix", fakeServerConfig{protocolVersion: 2})
		client, err := Connect(context.Background(), Options{DiscoveryFile: srv.discoveryPath})
		require.Nil(t, client)
		require.ErrorIs(t, err, ErrUnsupportedProtocol)
		var rpcErr *RPCError
		require.ErrorAs(t, err, &rpcErr)
		require.Equal(t, CodeUnsupportedProtocol, rpcErr.Code)
		require.Contains(t, string(rpcErr.Data), "supported")
		srv.waitConn(t).waitClosed(t)
	})

	t.Run("server response version mismatch", func(t *testing.T) {
		srv := newFakeServer(t, "unix", fakeServerConfig{resultProtocolVersion: 2})
		client, err := Connect(context.Background(), Options{DiscoveryFile: srv.discoveryPath})
		require.Nil(t, client)
		require.ErrorIs(t, err, ErrUnsupportedProtocol)
		srv.waitConn(t).waitClosed(t)
	})
}

func TestFeatureNegotiation(t *testing.T) {
	srv := newFakeServer(t, "unix", fakeServerConfig{})
	ctx := context.Background()

	// Requested subset intersects ready features; planned stays out.
	client, err := Connect(ctx, Options{
		DiscoveryFile:     srv.discoveryPath,
		RequestedFeatures: []string{"streaming", "commands"},
		RequiredFeatures:  []string{"streaming"},
	})
	require.NoError(t, err)
	conn := srv.waitConn(t)
	conn.waitSubscribed(t)
	info := client.InitializeResult()
	require.Equal(t, []string{"streaming"}, info.NegotiatedFeatures)
	require.Equal(t, "planned", info.Features["commands"].State)
	require.NoError(t, client.Close())

	// Requiring a feature that was not negotiated fails before subscribe.
	_, err = Connect(ctx, Options{
		DiscoveryFile:     srv.discoveryPath,
		RequestedFeatures: []string{"streaming"},
		RequiredFeatures:  []string{"streaming", "session-events"},
	})
	require.ErrorIs(t, err, ErrFeatureUnavailable)
	require.Contains(t, err.Error(), "session-events")
	srv.waitConn(t).waitClosed(t)

	// Requiring a planned feature fails with its state.
	_, err = Connect(ctx, Options{
		DiscoveryFile:     srv.discoveryPath,
		RequestedFeatures: []string{"commands"},
		RequiredFeatures:  []string{"commands"},
	})
	require.ErrorIs(t, err, ErrFeatureUnavailable)
	require.Contains(t, err.Error(), "planned")
	srv.waitConn(t).waitClosed(t)
}

func TestSubscribeSelectionAndRejection(t *testing.T) {
	srv := newFakeServer(t, "unix", fakeServerConfig{})
	ctx := context.Background()

	client, err := Connect(ctx, Options{
		DiscoveryFile: srv.discoveryPath,
		Sessions:      []string{"sess-a", "sess-b"},
		Channels:      []string{"stream"},
	})
	require.NoError(t, err)
	conn := srv.waitConn(t)
	conn.waitSubscribed(t)
	sub := srv.lastSubscribe(t)
	require.Equal(t, []string{"sess-a", "sess-b"}, sub.Sessions)
	require.Equal(t, []string{"stream"}, sub.Channels)
	got := client.SubscribeResult()
	require.Equal(t, "sub-1", got.SubscriptionID)
	require.Equal(t, []string{"sess-a", "sess-b"}, got.Sessions)
	require.NoError(t, client.Close())

	reject := newFakeServer(t, "unix", fakeServerConfig{
		subscribeErr: &RPCError{
			Code:    CodeInvalidParams,
			Message: "Unsupported channel(s): nope",
			Data:    json.RawMessage(`{"supported":["stream","session"]}`),
		},
	})
	_, err = Connect(ctx, Options{
		DiscoveryFile: reject.discoveryPath,
		Channels:      []string{"stream", "nope"},
	})
	require.Error(t, err)
	var rpcErr *RPCError
	require.ErrorAs(t, err, &rpcErr)
	require.Equal(t, CodeInvalidParams, rpcErr.Code)
	reject.waitConn(t).waitClosed(t)
}

func TestStreamingAndDurableNotifications(t *testing.T) {
	srv := newFakeServer(t, "unix", fakeServerConfig{})
	streams := make(chan StreamNotification, 16)
	events := make(chan SessionEventNotification, 16)
	client, err := Connect(context.Background(), Options{
		DiscoveryFile:  srv.discoveryPath,
		OnStream:       func(n StreamNotification) { streams <- n },
		OnSessionEvent: func(n SessionEventNotification) { events <- n },
	})
	require.NoError(t, err)
	defer client.Close()
	conn := srv.waitConn(t)
	conn.waitSubscribed(t)

	// Flat plugin shape: params is the frame with sessionId.
	require.NoError(t, conn.push("assistant/stream", map[string]any{
		"type":      "start",
		"sessionId": "sess-a",
		"attemptId": "sess-a:1",
		"revision":  1,
		"turn":      2,
		"step":      3,
	}))
	start := waitReceive(t, streams)
	require.Equal(t, "sess-a", start.SessionID)
	require.Equal(t, StreamFrameStart, start.Frame.Type)
	require.Equal(t, "sess-a:1", start.Frame.AttemptID)
	require.Equal(t, 2, start.Frame.Turn)
	require.Equal(t, 3, start.Frame.Step)

	require.NoError(t, conn.push("assistant/stream", map[string]any{
		"type":      "chunk",
		"sessionId": "sess-a",
		"attemptId": "sess-a:1",
		"revision":  2,
		"index":     0,
		"time":      1760000000000,
		"delta":     map[string]any{"kind": "text-delta", "index": 0, "text": "Hel"},
	}))
	chunk := waitReceive(t, streams)
	require.Equal(t, "sess-a", chunk.SessionID)
	require.Equal(t, StreamFrameChunk, chunk.Frame.Type)
	require.Equal(t, 0, chunk.Frame.Index)
	require.NotNil(t, chunk.Frame.Delta)
	require.Equal(t, DeltaText, chunk.Frame.Delta.Kind)
	require.Equal(t, "Hel", chunk.Frame.Delta.Text)

	// Wrapper shape {sessionId, frame} without frame.sessionId.
	require.NoError(t, conn.push("assistant/stream", map[string]any{
		"sessionId": "sess-b",
		"frame": map[string]any{
			"type":      "chunk",
			"attemptId": "sess-b:7",
			"revision":  4,
			"index":     1,
			"delta":     map[string]any{"kind": "reasoning-delta", "text": "think"},
		},
	}))
	reasoning := waitReceive(t, streams)
	require.Equal(t, "sess-b", reasoning.SessionID)
	require.Equal(t, "sess-b", reasoning.Frame.SessionID)
	require.Equal(t, "sess-b:7", reasoning.Frame.AttemptID)
	require.NotNil(t, reasoning.Frame.Delta)
	require.Equal(t, DeltaReasoning, reasoning.Frame.Delta.Kind)
	require.Equal(t, "think", reasoning.Frame.Delta.Text)

	require.NoError(t, conn.push("assistant/stream", map[string]any{
		"type":      "chunk",
		"sessionId": "sess-a",
		"attemptId": "sess-a:1",
		"revision":  3,
		"index":     1,
		"delta": map[string]any{
			"kind":           "tool-call-delta",
			"index":          0,
			"callId":         "call-1",
			"name":           "bash",
			"argumentsDelta": `{"command":"ls"}`,
		},
	}))
	toolDelta := waitReceive(t, streams)
	require.NotNil(t, toolDelta.Frame.Delta)
	require.Equal(t, DeltaToolCall, toolDelta.Frame.Delta.Kind)
	require.Equal(t, "call-1", toolDelta.Frame.Delta.CallID)
	require.Equal(t, `{"command":"ls"}`, toolDelta.Frame.Delta.ArgumentsDelta)

	require.NoError(t, conn.push("assistant/stream", map[string]any{
		"type":      "end",
		"sessionId": "sess-a",
		"attemptId": "sess-a:1",
		"revision":  4,
		"index":     2,
		"outcome":   map[string]any{"kind": "committed", "eventType": "assistant/message", "seq": 9},
	}))
	end := waitReceive(t, streams)
	require.Equal(t, StreamFrameEnd, end.Frame.Type)
	require.NotNil(t, end.Frame.Outcome)
	require.Equal(t, OutcomeCommitted, end.Frame.Outcome.Kind)
	require.Equal(t, "assistant/message", end.Frame.Outcome.EventType)
	require.Equal(t, int64(9), end.Frame.Outcome.Seq)

	require.NoError(t, conn.push("session/event", map[string]any{
		"sessionId": "sess-a",
		"event": map[string]any{
			"type":      "assistant/message",
			"seq":       9,
			"time":      1760000000000,
			"surfaceOp": "append",
			"data":      map[string]any{"turn": 1, "step": 1},
		},
	}))
	event := waitReceive(t, events)
	require.Equal(t, "sess-a", event.SessionID)
	require.Equal(t, "assistant/message", event.Event.Type)
	require.Equal(t, int64(9), event.Event.Seq)
	require.Contains(t, string(event.Event.Data), `"turn":1`)

	// Unknown notifications and malformed known notifications are ignored
	// without killing the connection.
	require.NoError(t, conn.push("future/notification", map[string]any{"x": 1}))
	require.NoError(t, conn.push("assistant/stream", "not-an-object"))
	pong, err := client.Ping(context.Background(), nil)
	require.NoError(t, err)
	require.True(t, pong.Pong)
}

func TestTCPDiscoveryConnectAndStreaming(t *testing.T) {
	srv := newFakeServer(t, "tcp", fakeServerConfig{})
	streams := make(chan StreamNotification, 4)
	client, err := Connect(context.Background(), Options{
		DiscoveryFile: srv.discoveryPath,
		OnStream:      func(n StreamNotification) { streams <- n },
	})
	require.NoError(t, err)
	defer client.Close()

	ep := client.Endpoint()
	require.Equal(t, "tcp", ep.Network)
	require.Equal(t, "127.0.0.1", ep.Discovery.Host)
	require.Greater(t, ep.Discovery.Port, 0)

	conn := srv.waitConn(t)
	conn.waitSubscribed(t)
	require.NoError(t, conn.push("assistant/stream", map[string]any{
		"type":      "chunk",
		"sessionId": "sess-tcp",
		"attemptId": "a",
		"revision":  2,
		"index":     0,
		"delta":     map[string]any{"kind": "text-delta", "text": "tcp"},
	}))
	n := waitReceive(t, streams)
	require.Equal(t, "sess-tcp", n.SessionID)
	require.Equal(t, "tcp", n.Frame.Delta.Text)
}

func TestCloseCleanupFailsPendingAndNotifiesDisconnect(t *testing.T) {
	srv := newFakeServer(t, "unix", fakeServerConfig{hangMethods: map[string]bool{"ping": true}})
	disconnected := make(chan error, 1)
	client, err := Connect(context.Background(), Options{
		DiscoveryFile: srv.discoveryPath,
		OnDisconnect:  func(err error) { disconnected <- err },
	})
	require.NoError(t, err)
	conn := srv.waitConn(t)
	conn.waitSubscribed(t)

	pingErr := make(chan error, 1)
	go func() {
		_, err := client.Ping(context.Background(), nil)
		pingErr <- err
	}()
	waitReceive(t, srv.pingSeen)

	require.NoError(t, client.Close())
	require.NoError(t, client.Close(), "close must be idempotent")
	err = waitReceive(t, pingErr)
	require.True(t, errors.Is(err, ErrClosed), "pending request should fail with ErrClosed, got %v", err)
	require.ErrorIs(t, waitReceive(t, disconnected), ErrClosed)
	select {
	case <-client.Done():
	default:
		t.Fatal("Done must be closed after Close")
	}
	conn.waitClosed(t)
	require.ErrorIs(t, client.Err(), ErrClosed)
	_, err = client.Ping(context.Background(), nil)
	require.ErrorIs(t, err, ErrClosed)
}

func TestServerDisconnectCleanup(t *testing.T) {
	srv := newFakeServer(t, "unix", fakeServerConfig{})
	disconnected := make(chan error, 1)
	client, err := Connect(context.Background(), Options{
		DiscoveryFile: srv.discoveryPath,
		OnDisconnect:  func(err error) { disconnected <- err },
	})
	require.NoError(t, err)
	defer client.Close()
	conn := srv.waitConn(t)
	conn.waitSubscribed(t)

	conn.close()
	require.ErrorIs(t, waitReceive(t, disconnected), ErrDisconnected)
	select {
	case <-client.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("Done not closed after server disconnect")
	}
	require.ErrorIs(t, client.Err(), ErrDisconnected)
	_, err = client.Ping(context.Background(), nil)
	require.ErrorIs(t, err, ErrDisconnected)
}

func TestReconnectReReadsDiscovery(t *testing.T) {
	dir := t.TempDir()
	discoveryPath := filepath.Join(dir, "dsh-acp-completion.json")
	srvA := newFakeServer(t, "unix", fakeServerConfig{
		token:         "token-a",
		discoveryPath: discoveryPath,
	})
	streams := make(chan StreamNotification, 8)
	client, err := Connect(context.Background(), Options{
		DiscoveryFile: discoveryPath,
		OnStream:      func(n StreamNotification) { streams <- n },
	})
	require.NoError(t, err)
	defer client.Close()
	connA := srvA.waitConn(t)
	connA.waitSubscribed(t)
	require.Equal(t, srvA.socketPath, client.Endpoint().Address)

	// Start a replacement server that overwrites the discovery file with a
	// new socket path and token.
	srvB := newFakeServer(t, "unix", fakeServerConfig{
		token:         "token-b",
		discoveryPath: discoveryPath,
	})
	require.NoError(t, writeTestDiscovery(discoveryPath, srvB.discovery))

	require.NoError(t, client.Reconnect(context.Background()))
	connB := srvB.waitConn(t)
	connB.waitSubscribed(t)
	require.Equal(t, "token-b", srvB.lastInit(t).Auth.Token)
	require.Equal(t, srvB.socketPath, client.Endpoint().Address)
	require.Equal(t, "token-b", client.Endpoint().Token)
	connA.waitClosed(t)

	require.NoError(t, connB.push("assistant/stream", map[string]any{
		"type":      "chunk",
		"sessionId": "sess-reconnect",
		"attemptId": "a",
		"revision":  2,
		"index":     0,
		"delta":     map[string]any{"kind": "text-delta", "text": "reconnected"},
	}))
	n := waitReceive(t, streams)
	require.Equal(t, "reconnected", n.Frame.Delta.Text)
	pong, err := client.Ping(context.Background(), nil)
	require.NoError(t, err)
	require.True(t, pong.Pong)
}

func TestConnectDiscoveryFileMissing(t *testing.T) {
	client, err := Connect(context.Background(), Options{
		DiscoveryFile: filepath.Join(t.TempDir(), "missing.json"),
	})
	require.Nil(t, client)
	require.ErrorIs(t, err, ErrNotConfigured)
}
