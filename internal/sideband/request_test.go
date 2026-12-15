package sideband

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestInboundRequestHandledAsynchronously(t *testing.T) {
	srv := newFakeServer(t, "unix", fakeServerConfig{})
	type seenRequest struct {
		method string
		params json.RawMessage
		ctxErr error
	}
	started := make(chan seenRequest, 1)
	release := make(chan struct{})
	client, err := Connect(context.Background(), Options{
		DiscoveryFile: srv.discoveryPath,
		OnRequest: func(ctx context.Context, method string, params json.RawMessage) (any, error) {
			started <- seenRequest{method: method, params: params, ctxErr: ctx.Err()}
			<-release
			return map[string]any{"ok": true, "echo": method}, nil
		},
	})
	require.NoError(t, err)
	defer client.Close()
	conn := srv.waitConn(t)
	conn.waitSubscribed(t)

	require.NoError(t, conn.sendRequest("req-1", "userQuestions/request", map[string]any{
		"requestId": "req-1",
		"sessionId": "sess-a",
	}))
	select {
	case seen := <-started:
		require.Equal(t, "userQuestions/request", seen.method)
		require.Contains(t, string(seen.params), `"requestId":"req-1"`)
		require.NoError(t, seen.ctxErr)
	case <-time.After(3 * time.Second):
		t.Fatal("request handler did not start")
	}

	// The read loop must keep serving responses while the handler blocks.
	pingDone := make(chan error, 1)
	go func() {
		_, err := client.Ping(context.Background(), nil)
		pingDone <- err
	}()
	select {
	case err := <-pingDone:
		require.NoError(t, err, "Ping must complete while an inbound request handler is blocked")
	case <-time.After(2 * time.Second):
		t.Fatal("read loop blocked on inbound request handler")
	}

	close(release)
	resp := conn.waitResponse(t)
	require.Empty(t, resp.Method)
	require.Nil(t, resp.Error)
	var id string
	require.NoError(t, json.Unmarshal(resp.ID, &id))
	require.Equal(t, "req-1", id)
	var result map[string]any
	require.NoError(t, json.Unmarshal(resp.Result, &result))
	require.Equal(t, true, result["ok"])
	require.Equal(t, "userQuestions/request", result["echo"])
}

func TestInboundRequestUnknownMethodAndErrors(t *testing.T) {
	t.Run("no handler returns method-not-found", func(t *testing.T) {
		srv := newFakeServer(t, "unix", fakeServerConfig{})
		client, err := Connect(context.Background(), Options{DiscoveryFile: srv.discoveryPath})
		require.NoError(t, err)
		defer client.Close()
		conn := srv.waitConn(t)
		conn.waitSubscribed(t)

		require.NoError(t, conn.sendRequest("uq-unknown", "not/a/method", map[string]any{}))
		resp := conn.waitResponse(t)
		var id string
		require.NoError(t, json.Unmarshal(resp.ID, &id))
		require.Equal(t, "uq-unknown", id)
		require.Nil(t, resp.Result)
		require.NotNil(t, resp.Error)
		require.Equal(t, CodeMethodNotFound, resp.Error.Code)
		require.Contains(t, resp.Error.Message, "not/a/method")
	})

	t.Run("handler RPCError preserves code message and data", func(t *testing.T) {
		srv := newFakeServer(t, "unix", fakeServerConfig{})
		client, err := Connect(context.Background(), Options{
			DiscoveryFile: srv.discoveryPath,
			OnRequest: func(context.Context, string, json.RawMessage) (any, error) {
				return nil, &RPCError{
					Code:    CodeInvalidParams,
					Message: "bad request",
					Data:    json.RawMessage(`{"code":"BAD_REQUEST"}`),
				}
			},
		})
		require.NoError(t, err)
		defer client.Close()
		conn := srv.waitConn(t)
		conn.waitSubscribed(t)

		require.NoError(t, conn.sendRequest(17, "userQuestions/request", map[string]any{}))
		resp := conn.waitResponse(t)
		require.Equal(t, "17", string(resp.ID))
		require.Nil(t, resp.Result)
		require.NotNil(t, resp.Error)
		require.Equal(t, CodeInvalidParams, resp.Error.Code)
		require.Equal(t, "bad request", resp.Error.Message)
		require.Contains(t, string(resp.Error.Data), `"BAD_REQUEST"`)
	})

	t.Run("handler generic error returns internal error", func(t *testing.T) {
		srv := newFakeServer(t, "unix", fakeServerConfig{})
		client, err := Connect(context.Background(), Options{
			DiscoveryFile: srv.discoveryPath,
			OnRequest: func(context.Context, string, json.RawMessage) (any, error) {
				return nil, errors.New("boom")
			},
		})
		require.NoError(t, err)
		defer client.Close()
		conn := srv.waitConn(t)
		conn.waitSubscribed(t)

		require.NoError(t, conn.sendRequest("uq-boom", "userQuestions/request", map[string]any{}))
		resp := conn.waitResponse(t)
		require.NotNil(t, resp.Error)
		require.Equal(t, CodeInternalError, resp.Error.Code)
		require.Contains(t, resp.Error.Message, "boom")
	})
}

func TestClientCall(t *testing.T) {
	srv := newFakeServer(t, "unix", fakeServerConfig{})
	client, err := Connect(context.Background(), Options{DiscoveryFile: srv.discoveryPath})
	require.NoError(t, err)
	conn := srv.waitConn(t)
	conn.waitSubscribed(t)

	var pong PingResult
	require.NoError(t, client.Call(context.Background(), "ping", map[string]any{"echo": "via-call"}, &pong))
	require.True(t, pong.Pong)
	require.NotNil(t, pong.Echo)
	require.Equal(t, "via-call", *pong.Echo)
	waitReceive(t, srv.pingSeen)

	err = client.Call(context.Background(), "missing/method", nil, nil)
	require.Error(t, err)
	var rpcErr *RPCError
	require.ErrorAs(t, err, &rpcErr)
	require.Equal(t, CodeMethodNotFound, rpcErr.Code)

	require.NoError(t, client.Close())
	err = client.Call(context.Background(), "ping", nil, nil)
	require.ErrorIs(t, err, ErrClosed)
}

func TestInboundRequestContextCanceledOnClose(t *testing.T) {
	for _, tc := range []struct {
		name   string
		closed func(*Client, *fakeConn)
	}{
		{
			name: "client close",
			closed: func(client *Client, _ *fakeConn) {
				_ = client.Close()
			},
		},
		{
			name: "server disconnect",
			closed: func(_ *Client, conn *fakeConn) {
				conn.close()
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := newFakeServer(t, "unix", fakeServerConfig{})
			started := make(chan struct{}, 1)
			canceled := make(chan error, 1)
			client, err := Connect(context.Background(), Options{
				DiscoveryFile: srv.discoveryPath,
				OnRequest: func(ctx context.Context, _ string, _ json.RawMessage) (any, error) {
					started <- struct{}{}
					<-ctx.Done()
					canceled <- ctx.Err()
					return map[string]any{"cancelled": true}, nil
				},
			})
			require.NoError(t, err)
			defer client.Close()
			conn := srv.waitConn(t)
			conn.waitSubscribed(t)

			require.NoError(t, conn.sendRequest("uq-block", "userQuestions/request", map[string]any{}))
			select {
			case <-started:
			case <-time.After(3 * time.Second):
				t.Fatal("request handler did not start")
			}
			tc.closed(client, conn)
			select {
			case err := <-canceled:
				require.ErrorIs(t, err, context.Canceled)
			case <-time.After(3 * time.Second):
				t.Fatal("inbound request context was not canceled on close")
			}
		})
	}
}

func TestInboundRequestAndCallCloseCleanup(t *testing.T) {
	srv := newFakeServer(t, "unix", fakeServerConfig{hangMethods: map[string]bool{"ping": true}})
	started := make(chan struct{}, 1)
	canceled := make(chan struct{}, 1)
	client, err := Connect(context.Background(), Options{
		DiscoveryFile: srv.discoveryPath,
		OnRequest: func(ctx context.Context, _ string, _ json.RawMessage) (any, error) {
			started <- struct{}{}
			<-ctx.Done()
			close(canceled)
			return nil, ctx.Err()
		},
	})
	require.NoError(t, err)
	conn := srv.waitConn(t)
	conn.waitSubscribed(t)

	require.NoError(t, conn.sendRequest("uq-1", "userQuestions/request", map[string]any{}))
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("request handler did not start")
	}

	callErr := make(chan error, 1)
	go func() {
		callErr <- client.Call(context.Background(), "ping", nil, nil)
	}()
	waitReceive(t, srv.pingSeen)

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		select {
		case <-canceled:
		case <-time.After(3 * time.Second):
			t.Errorf("handler context not canceled")
		}
	}()
	require.NoError(t, client.Close())
	require.ErrorIs(t, waitReceive(t, callErr), ErrClosed)
	wg.Wait()
	conn.waitClosed(t)
}

func TestUserQuestionsFeatureNegotiation(t *testing.T) {
	features := defaultFakeFeatures()
	features["user-questions"] = Feature{
		Version: 1,
		State:   "ready",
		Methods: []string{"userQuestions/request", "userQuestions/answer", "userQuestions/cancel"},
	}
	srv := newFakeServer(t, "unix", fakeServerConfig{features: features})
	client, err := Connect(context.Background(), Options{
		DiscoveryFile:     srv.discoveryPath,
		RequestedFeatures: []string{"streaming", "session-events", "user-questions"},
		RequiredFeatures:  []string{"streaming", "session-events"},
		Channels:          []string{"stream", "session", "user-questions"},
	})
	require.NoError(t, err)
	conn := srv.waitConn(t)
	conn.waitSubscribed(t)
	init := srv.lastInit(t)
	require.ElementsMatch(t, []string{"streaming", "session-events", "user-questions"}, init.RequestedFeatures)
	sub := srv.lastSubscribe(t)
	require.ElementsMatch(t, []string{"stream", "session", "user-questions"}, sub.Channels)
	info := client.InitializeResult()
	require.ElementsMatch(t, []string{"streaming", "session-events", "user-questions"}, info.NegotiatedFeatures)
	require.NoError(t, client.Close())

	// An older server without user-questions still connects when the feature is
	// requested but not required.
	old := newFakeServer(t, "unix", fakeServerConfig{})
	client, err = Connect(context.Background(), Options{
		DiscoveryFile:     old.discoveryPath,
		RequestedFeatures: []string{"streaming", "session-events", "user-questions"},
		RequiredFeatures:  []string{"streaming", "session-events"},
		Channels:          []string{"stream", "session", "user-questions"},
	})
	require.NoError(t, err)
	oldConn := old.waitConn(t)
	oldConn.waitSubscribed(t)
	require.NotContains(t, client.InitializeResult().NegotiatedFeatures, "user-questions")
	require.NoError(t, client.Close())

	// Requiring it still fails closed when it is unavailable.
	_, err = Connect(context.Background(), Options{
		DiscoveryFile:     old.discoveryPath,
		RequestedFeatures: []string{"streaming", "session-events", "user-questions"},
		RequiredFeatures:  []string{"streaming", "session-events", "user-questions"},
	})
	require.ErrorIs(t, err, ErrFeatureUnavailable)
	old.waitConn(t).waitClosed(t)
}

func TestNotificationHook(t *testing.T) {
	srv := newFakeServer(t, "unix", fakeServerConfig{})
	notifications := make(chan string, 8)
	client, err := Connect(context.Background(), Options{
		DiscoveryFile: srv.discoveryPath,
		OnNotification: func(method string, params json.RawMessage) {
			notifications <- method + ":" + string(params)
		},
	})
	require.NoError(t, err)
	defer client.Close()
	conn := srv.waitConn(t)
	conn.waitSubscribed(t)

	require.NoError(t, conn.push("userQuestions/resolved", map[string]any{
		"requestId": "uq-1",
		"reason":    "answered",
	}))
	got := waitReceive(t, notifications)
	require.Contains(t, got, "userQuestions/resolved:")
	require.Contains(t, got, `"requestId":"uq-1"`)
}
