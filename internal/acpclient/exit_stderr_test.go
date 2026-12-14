package acpclient

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestAcpclientHelperProcess is not a real test: when invoked with
// CRUSH_ACP_TEST_HELPER=1 it behaves like a crashing agent process.
func TestAcpclientHelperProcess(t *testing.T) {
	if os.Getenv("CRUSH_ACP_TEST_HELPER") != "1" {
		return
	}
	fmt.Fprintln(os.Stderr, "helper-stderr-marker")
	code, _ := strconv.Atoi(os.Getenv("CRUSH_ACP_TEST_EXIT"))
	os.Exit(code)
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestNewClientRedirectsAgentStderr(t *testing.T) {
	t.Setenv(envACPAgentStderr, "")
	fakeAgent := filepath.Join(t.TempDir(), "agent")

	t.Run("default uses capture, not the terminal", func(t *testing.T) {
		cli, err := NewClient(context.Background(), fakeAgent, nil, WithLogger(discardLogger()))
		require.NoError(t, err)
		require.NotEqual(t, os.Stderr, cli.cmd.Stderr,
			"agent stderr must not inherit the terminal by default")
		require.IsType(t, &stderrCapture{}, cli.cmd.Stderr)
		require.Nil(t, cli.stderr.dest, "no default passthrough destination")

		_, err = cli.cmd.Stderr.Write([]byte("first line\nsecond line\n"))
		require.NoError(t, err)
		require.Equal(t, []string{"first line", "second line"}, cli.StderrTail())
	})

	t.Run("log file receives stderr", func(t *testing.T) {
		logPath := filepath.Join(t.TempDir(), "logs", "acp-agent-stderr.log")
		cli, err := NewClient(context.Background(), fakeAgent, nil,
			WithLogger(discardLogger()), WithStderrLog(logPath))
		require.NoError(t, err)
		t.Cleanup(func() { _ = cli.Close() })
		require.NotEqual(t, os.Stderr, cli.cmd.Stderr)

		_, err = cli.cmd.Stderr.Write([]byte("logged stderr line\n"))
		require.NoError(t, err)
		data, err := os.ReadFile(logPath)
		require.NoError(t, err)
		require.Contains(t, string(data), "logged stderr line")
		require.Equal(t, []string{"logged stderr line"}, cli.StderrTail())
	})

	t.Run("explicit writer receives stderr", func(t *testing.T) {
		var buf bytes.Buffer
		cli, err := NewClient(context.Background(), fakeAgent, nil,
			WithLogger(discardLogger()), WithStderrWriter(&buf))
		require.NoError(t, err)
		_, err = cli.cmd.Stderr.Write([]byte("writer line\n"))
		require.NoError(t, err)
		require.Contains(t, buf.String(), "writer line")
		require.Equal(t, []string{"writer line"}, cli.StderrTail())
	})

	t.Run("env override passes through to os.Stderr", func(t *testing.T) {
		t.Setenv(envACPAgentStderr, "inherit")
		cli, err := NewClient(context.Background(), fakeAgent, nil, WithLogger(discardLogger()))
		require.NoError(t, err)
		require.True(t, cli.stderr.dest == os.Stderr,
			"CRUSH_ACP_STDERR=inherit must forward the child's stderr to os.Stderr")
	})
}

func TestClientStartReportsProcessExit(t *testing.T) {
	t.Setenv("CRUSH_ACP_TEST_HELPER", "1")
	t.Setenv("CRUSH_ACP_TEST_EXIT", "7")
	t.Setenv(envACPAgentStderr, "")

	logPath := filepath.Join(t.TempDir(), "logs", "acp-agent-stderr.log")
	exits := make(chan ProcessExit, 1)
	cli, err := NewClient(context.Background(), os.Args[0],
		[]string{"-test.run=^TestAcpclientHelperProcess$"},
		WithLogger(discardLogger()),
		WithStderrLog(logPath),
		WithExitHandler(func(exit ProcessExit) { exits <- exit }),
	)
	require.NoError(t, err)

	err = cli.Start(context.Background())
	require.Error(t, err)
	var exitErr ProcessExit
	require.ErrorAs(t, err, &exitErr)
	require.Equal(t, 7, exitErr.ExitCode)
	require.Contains(t, exitErr.Error(), "exit status 7")
	require.Contains(t, strings.Join(exitErr.StderrTail, "\n"), "helper-stderr-marker")

	var callbackExit ProcessExit
	select {
	case callbackExit = <-exits:
	case <-time.After(2 * time.Second):
		t.Fatal("exit handler was not called")
	}
	require.Equal(t, exitErr.ExitCode, callbackExit.ExitCode)
	require.Equal(t, exitErr.StderrTail, callbackExit.StderrTail)
	require.Equal(t, callbackExit.ExitCode, cli.Wait().ExitCode)

	info, ok := cli.Exit()
	require.True(t, ok, "Exit reports the recorded process exit")
	require.Equal(t, 7, info.ExitCode)

	data, err := os.ReadFile(logPath)
	require.NoError(t, err)
	require.Contains(t, string(data), "helper-stderr-marker")
}

func TestClientLaunchFailureReportsExit(t *testing.T) {
	t.Setenv(envACPAgentStderr, "")

	exits := make(chan ProcessExit, 1)
	cli, err := NewClient(context.Background(), filepath.Join(t.TempDir(), "missing-agent"), nil,
		WithLogger(discardLogger()),
		WithExitHandler(func(exit ProcessExit) { exits <- exit }),
	)
	require.NoError(t, err)

	err = cli.Start(context.Background())
	require.Error(t, err)
	require.Contains(t, err.Error(), "start agent")
	var exitErr ProcessExit
	require.ErrorAs(t, err, &exitErr)
	require.Equal(t, -1, exitErr.ExitCode)
	require.Error(t, exitErr.Err)

	select {
	case got := <-exits:
		require.Equal(t, -1, got.ExitCode)
		require.Error(t, got.Err)
		require.Contains(t, got.Err.Error(), "start agent")
	case <-time.After(2 * time.Second):
		t.Fatal("exit handler was not called for launch failure")
	}
	info, ok := cli.Exit()
	require.True(t, ok)
	require.Equal(t, -1, info.ExitCode)
}
