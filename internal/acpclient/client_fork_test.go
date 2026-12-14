package acpclient

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"
)

// forkTestAgent answers only session/fork. Embedding the interface leaves
// every other method unimplemented, which is fine because this test never
// calls them.
type forkTestAgent struct {
	acp.Agent

	req  acp.UnstableForkSessionRequest
	resp acp.UnstableForkSessionResponse
	err  error
}

func (a *forkTestAgent) UnstableForkSession(_ context.Context, params acp.UnstableForkSessionRequest) (acp.UnstableForkSessionResponse, error) {
	a.req = params
	return a.resp, a.err
}

// newInProcessClient wires a real ClientSideConnection to an in-process
// agent so the Client wrappers can be tested without spawning a process.
func newInProcessClient(t *testing.T, agent acp.Agent) *Client {
	t.Helper()

	clientToAgentR, clientToAgentW := io.Pipe()
	agentToClientR, agentToClientW := io.Pipe()
	t.Cleanup(func() {
		_ = clientToAgentW.Close()
		_ = agentToClientW.Close()
	})

	cli := &Client{
		log:            slog.New(slog.NewTextHandler(io.Discard, nil)),
		sessionChs:     make(map[acp.SessionId]chan acp.SessionUpdate),
		pendingUpdates: make(map[acp.SessionId][]acp.SessionUpdate),
		captures:       make(map[acp.SessionId]*replayCapture),
		systemPromptOK: true,
	}
	cli.conn = acp.NewClientSideConnection(&crushClient{client: cli}, clientToAgentW, agentToClientR)
	acp.NewAgentSideConnection(agent, agentToClientW, clientToAgentR)
	return cli
}

func TestClientForkSession(t *testing.T) {
	values := acp.SessionConfigSelectOptionsUngrouped{{
		Value: "model-b",
		Name:  "Model B",
	}}
	agent := &forkTestAgent{resp: acp.UnstableForkSessionResponse{
		SessionId: "child",
		ConfigOptions: []acp.SessionConfigOption{{
			Select: &acp.SessionConfigOptionSelect{
				Id:           "model",
				Name:         "Model",
				Type:         "select",
				CurrentValue: "model-b",
				Options:      acp.SessionConfigSelectOptions{Ungrouped: &values},
			},
		}},
	}}
	cli := newInProcessClient(t, agent)

	req := acp.UnstableForkSessionRequest{
		SessionId:  "parent",
		Cwd:        "/tmp/work",
		McpServers: []acp.McpServer{},
		SystemPrompt: &acp.SystemPrompt{
			Mode:    acp.SystemPromptModeAppend,
			Content: []acp.ContentBlock{acp.TextBlock("rules")},
		},
	}
	resp, err := cli.ForkSession(context.Background(), req)
	require.NoError(t, err)
	require.Equal(t, acp.SessionId("child"), resp.SessionId)
	require.Equal(t, req.SessionId, agent.req.SessionId)
	require.Equal(t, req.Cwd, agent.req.Cwd)
	require.Equal(t, req.SystemPrompt, agent.req.SystemPrompt,
		"the wrapper must forward the request unchanged")
	require.Len(t, resp.ConfigOptions, 1)

	// The forked session gets a live channel before the caller subscribes,
	// so updates arriving right after the response are not lost.
	cli.sessMu.Lock()
	ch, ok := cli.sessionChs["child"]
	cli.sessMu.Unlock()
	require.True(t, ok, "fork must register a session update channel")
	require.NotNil(t, ch)
}

func TestClientForkSessionErrorWrapped(t *testing.T) {
	agent := &forkTestAgent{err: errors.New("agent said no")}
	cli := newInProcessClient(t, agent)

	_, err := cli.ForkSession(context.Background(), acp.UnstableForkSessionRequest{
		SessionId: "parent",
		Cwd:       "/tmp/work",
	})
	require.Error(t, err)
	require.ErrorContains(t, err, "fork session")
	require.ErrorContains(t, err, "agent said no")
}
