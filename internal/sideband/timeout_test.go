package sideband

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCallHonorsLongerCallerDeadline(t *testing.T) {
	srv := newFakeServer(t, "unix", fakeServerConfig{
		callHandler: func(method string, _ json.RawMessage) (any, *RPCError) {
			time.Sleep(100 * time.Millisecond)
			return map[string]any{"method": method}, nil
		},
	})
	client, err := Connect(context.Background(), Options{
		DiscoveryFile:  srv.discoveryPath,
		RequestTimeout: 50 * time.Millisecond,
	})
	require.NoError(t, err)
	defer client.Close()
	conn := srv.waitConn(t)
	conn.waitSubscribed(t)

	// The response takes longer than RequestTimeout but arrives within the
	// caller's own deadline, which must be honored as-is.
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	start := time.Now()
	var result map[string]any
	require.NoError(t, client.Call(ctx, "slow/works", nil, &result))
	require.GreaterOrEqual(t, time.Since(start), 80*time.Millisecond)
	require.Equal(t, "slow/works", result["method"])
}

func TestCallUsesRequestTimeoutWithoutCallerDeadline(t *testing.T) {
	release := make(chan struct{})
	srv := newFakeServer(t, "unix", fakeServerConfig{
		callHandler: func(string, json.RawMessage) (any, *RPCError) {
			select {
			case <-release:
			case <-time.After(300 * time.Millisecond):
			}
			return map[string]any{"ok": true}, nil
		},
	})
	client, err := Connect(context.Background(), Options{
		DiscoveryFile:  srv.discoveryPath,
		RequestTimeout: 50 * time.Millisecond,
	})
	require.NoError(t, err)
	defer client.Close()
	conn := srv.waitConn(t)
	conn.waitSubscribed(t)

	start := time.Now()
	err = client.Call(context.Background(), "slow/hangs", nil, nil)
	elapsed := time.Since(start)
	close(release)
	require.ErrorIs(t, err, ErrRequestTimeout)
	require.Contains(t, err.Error(), "slow/hangs")
	require.GreaterOrEqual(t, elapsed, 30*time.Millisecond)
}

func TestCallHonorsCallerCancellation(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	defer close(release)
	srv := newFakeServer(t, "unix", fakeServerConfig{
		callHandler: func(string, json.RawMessage) (any, *RPCError) {
			close(started)
			<-release
			return map[string]any{"ok": true}, nil
		},
	})
	client, err := Connect(context.Background(), Options{
		DiscoveryFile:  srv.discoveryPath,
		RequestTimeout: 5 * time.Second,
	})
	require.NoError(t, err)
	defer client.Close()
	conn := srv.waitConn(t)
	conn.waitSubscribed(t)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- client.Call(ctx, "slow/cancel", nil, nil)
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("slow request did not reach the server")
	}
	cancel()
	err = waitReceive(t, done)
	require.ErrorIs(t, err, context.Canceled)
	require.NotErrorIs(t, err, ErrRequestTimeout)
}

func TestPingTimeoutSemantics(t *testing.T) {
	srv := newFakeServer(t, "unix", fakeServerConfig{hangMethods: map[string]bool{"ping": true}})
	client, err := Connect(context.Background(), Options{
		DiscoveryFile:  srv.discoveryPath,
		RequestTimeout: 50 * time.Millisecond,
	})
	require.NoError(t, err)
	defer client.Close()
	conn := srv.waitConn(t)
	conn.waitSubscribed(t)

	// No caller deadline uses RequestTimeout.
	start := time.Now()
	_, err = client.Ping(context.Background(), nil)
	require.ErrorIs(t, err, ErrRequestTimeout)
	require.GreaterOrEqual(t, time.Since(start), 30*time.Millisecond)

	// A longer caller deadline is honored instead of being shortened to the
	// RequestTimeout default.
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start = time.Now()
	_, err = client.Ping(ctx, nil)
	require.ErrorIs(t, err, ErrRequestTimeout)
	require.GreaterOrEqual(t, time.Since(start), 150*time.Millisecond)

	// Normal ping still succeeds with a small RequestTimeout.
	healthy := newFakeServer(t, "unix", fakeServerConfig{})
	healthyClient, err := Connect(context.Background(), Options{
		DiscoveryFile:  healthy.discoveryPath,
		RequestTimeout: 50 * time.Millisecond,
	})
	require.NoError(t, err)
	defer healthyClient.Close()
	healthyConn := healthy.waitConn(t)
	healthyConn.waitSubscribed(t)
	pong, err := healthyClient.Ping(context.Background(), nil)
	require.NoError(t, err)
	require.True(t, pong.Pong)
}
