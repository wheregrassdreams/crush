// A tiny ACP agent backed by an OpenAI-compatible gateway. It exists to
// exercise a real model through the protocol, with one tool call and one
// permission request, without depending on any vendor CLI's config.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	acp "github.com/coder/acp-go-sdk"
)

// The agent reads both from the environment so tests can point it at any
// OpenAI-compatible endpoint.
var (
	gatewayURL = envOr("ACP_MOCK_GATEWAY", "http://127.0.0.1:3425/v1/chat/completions")
	modelName  = envOr("ACP_MOCK_MODEL", "zcode/GLM-5.3-Flash")
)

// models the agent advertises through session config options.
var models = []struct{ id, name string }{
	{"zcode/GLM-5.3-Flash", "GLM 5.3 Flash"},
	{"zcode/GLM-5.3", "GLM 5.3"},
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

type agent struct {
	conn *acp.AgentSideConnection

	mu       sync.Mutex
	sessions map[string]*session
	turns    map[string]context.CancelFunc
}

// session tracks the model the client picked for one conversation.
type session struct {
	model string
	mode  string
}

func main() {
	a := &agent{sessions: map[string]*session{}, turns: map[string]context.CancelFunc{}}
	a.conn = acp.NewAgentSideConnection(a, os.Stdout, os.Stdin)
	<-a.conn.Done()
}

func (a *agent) Initialize(_ context.Context, params acp.InitializeRequest) (acp.InitializeResponse, error) {
	return acp.InitializeResponse{
		ProtocolVersion: acp.ProtocolVersionNumber,
		AgentInfo:       &acp.Implementation{Name: "mockagent", Version: "0.1.0"},
	}, nil
}

func (a *agent) Authenticate(context.Context, acp.AuthenticateRequest) (acp.AuthenticateResponse, error) {
	return acp.AuthenticateResponse{}, nil
}

func (a *agent) Logout(context.Context, acp.LogoutRequest) (acp.LogoutResponse, error) {
	return acp.LogoutResponse{}, nil
}

func (a *agent) NewSession(ctx context.Context, params acp.NewSessionRequest) (acp.NewSessionResponse, error) {
	id := fmt.Sprintf("mock-%d", time.Now().UnixNano())
	a.mu.Lock()
	a.sessions[id] = &session{model: modelName, mode: "code"}
	a.mu.Unlock()
	return acp.NewSessionResponse{
		SessionId:     acp.SessionId(id),
		ConfigOptions: modelConfigOptions(modelName),
		Modes: &acp.SessionModeState{
			CurrentModeId: "code",
			AvailableModes: []acp.SessionMode{
				{Id: "code", Name: "Code"},
				{Id: "ask", Name: "Ask"},
			},
		},
	}, nil
}

func (a *agent) ListSessions(context.Context, acp.ListSessionsRequest) (acp.ListSessionsResponse, error) {
	return acp.ListSessionsResponse{}, nil
}

func (a *agent) ResumeSession(ctx context.Context, params acp.ResumeSessionRequest) (acp.ResumeSessionResponse, error) {
	return acp.ResumeSessionResponse{}, nil
}

func (a *agent) CloseSession(context.Context, acp.CloseSessionRequest) (acp.CloseSessionResponse, error) {
	return acp.CloseSessionResponse{}, nil
}

func (a *agent) DeleteSession(context.Context, acp.DeleteSessionRequest) (acp.DeleteSessionResponse, error) {
	return acp.DeleteSessionResponse{}, nil
}

func (a *agent) SetSessionMode(_ context.Context, params acp.SetSessionModeRequest) (acp.SetSessionModeResponse, error) {
	a.mu.Lock()
	if s, ok := a.sessions[string(params.SessionId)]; ok {
		s.mode = string(params.ModeId)
	}
	a.mu.Unlock()
	return acp.SetSessionModeResponse{}, nil
}

func (a *agent) SetSessionConfigOption(_ context.Context, params acp.SetSessionConfigOptionRequest) (acp.SetSessionConfigOptionResponse, error) {
	if params.ValueId == nil {
		return acp.SetSessionConfigOptionResponse{}, nil
	}
	req := params.ValueId
	a.mu.Lock()
	if s, ok := a.sessions[string(req.SessionId)]; ok && string(req.ConfigId) == "model" {
		s.model = string(req.Value)
	}
	a.mu.Unlock()
	return acp.SetSessionConfigOptionResponse{
		ConfigOptions: modelConfigOptions(string(req.Value)),
	}, nil
}

// modelConfigOptions builds the "model" select option the client renders.
func modelConfigOptions(current string) []acp.SessionConfigOption {
	ungrouped := acp.SessionConfigSelectOptionsUngrouped{}
	for _, m := range models {
		ungrouped = append(ungrouped, acp.SessionConfigSelectOption{Value: acp.SessionConfigValueId(m.id), Name: m.name})
	}
	return []acp.SessionConfigOption{{
		Select: &acp.SessionConfigOptionSelect{
			Id:           "model",
			Name:         "Model",
			Type:         "select",
			CurrentValue: acp.SessionConfigValueId(current),
			Options:      acp.SessionConfigSelectOptions{Ungrouped: &ungrouped},
		},
	}}
}

func (a *agent) Cancel(_ context.Context, params acp.CancelNotification) error {
	a.mu.Lock()
	if cancel, ok := a.turns[string(params.SessionId)]; ok {
		cancel()
	}
	a.mu.Unlock()
	return nil
}

func (a *agent) Prompt(ctx context.Context, params acp.PromptRequest) (acp.PromptResponse, error) {
	sid := params.SessionId
	var prompt string
	for _, b := range params.Prompt {
		if b.Text != nil {
			prompt += b.Text.Text
		}
	}
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
	}

	turnCtx, cancel := context.WithCancel(ctx)
	a.mu.Lock()
	a.turns[string(sid)] = cancel
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		delete(a.turns, string(sid))
		a.mu.Unlock()
		cancel()
	}()

	a.mu.Lock()
	sess := a.sessions[string(sid)]
	model, mode := modelName, "code"
	if sess != nil {
		model, mode = sess.model, sess.mode
	}
	a.mu.Unlock()

	// One visible tool call, then ask permission for it.
	title := "Ask " + model
	name := "gateway_chat"
	if err := a.conn.SessionUpdate(turnCtx, acp.SessionNotification{
		SessionId: sid,
		Update: acp.SessionUpdate{ToolCall: &acp.SessionUpdateToolCall{
			ToolCallId: acp.ToolCallId("call-1"),
			Title:      title,
			Name:       &name,
			Kind:       acp.ToolKindFetch,
			Status:     acp.ToolCallStatusInProgress,
			RawInput:   json.RawMessage(`{"model":"` + model + `"}`),
		}},
	}); err != nil {
		return acp.PromptResponse{}, err
	}

	perm, err := a.conn.RequestPermission(turnCtx, acp.RequestPermissionRequest{
		SessionId: sid,
		ToolCall: acp.ToolCallUpdate{
			ToolCallId: acp.ToolCallId("call-1"),
			Title:      acp.PatchFromPtr(&title),
		},
		Options: []acp.PermissionOption{
			{OptionId: "allow", Kind: acp.PermissionOptionKindAllowOnce, Name: "Allow"},
			{OptionId: "deny", Kind: acp.PermissionOptionKindRejectOnce, Name: "Deny"},
		},
	})
	if err != nil {
		return acp.PromptResponse{}, err
	}
	allowed := perm.Outcome.Selected != nil && perm.Outcome.Selected.OptionId == "allow"

	answer := "permission denied"
	if !allowed {
		answer = "permission denied: " + answer
	} else {
		reply, err := chat(turnCtx, model, prompt)
		if err != nil {
			answer = "gateway error: " + err.Error()
		} else {
			answer = "[model=" + model + "] [mode=" + mode + "] " + reply
		}
	}

	// Mark the tool call done.
	completed := acp.ToolCallStatusCompleted
	if !allowed {
		completed = acp.ToolCallStatusFailed
	}
	_ = a.conn.SessionUpdate(turnCtx, acp.SessionNotification{
		SessionId: sid,
		Update: acp.SessionUpdate{ToolCallUpdate: &acp.SessionToolCallUpdate{
			ToolCallId: acp.ToolCallId("call-1"),
			Status:     acp.PatchSet(completed),
		}},
	})

	// Stream the answer in small chunks so the client must render
	// incrementally.
	for _, part := range chunk(answer, 24) {
		if err := a.conn.SessionUpdate(turnCtx, acp.SessionNotification{
			SessionId: sid,
			Update: acp.SessionUpdate{AgentMessageChunk: &acp.SessionUpdateAgentMessageChunk{
				Content: acp.TextBlock(part),
			}},
		}); err != nil {
			return acp.PromptResponse{}, err
		}
		select {
		case <-turnCtx.Done():
			return acp.PromptResponse{StopReason: acp.StopReasonCancelled}, nil
		case <-time.After(20 * time.Millisecond):
		}
	}

	return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
}

func chat(ctx context.Context, model, prompt string) (string, error) {
	body, _ := json.Marshal(map[string]any{
		"model":      model,
		"messages":   []map[string]string{{"role": "user", "content": prompt}},
		"max_tokens": 400,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, gatewayURL, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var out struct {
		Choices []struct {
			Message struct {
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
			} `json:"message"`
		} `json:"choices"`
		Error any `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", err
	}
	if len(out.Choices) == 0 {
		return "", fmt.Errorf("no choices (error: %v)", out.Error)
	}
	text := out.Choices[0].Message.Content
	if text == "" {
		// Reasoning models answer with reasoning_content only.
		text = out.Choices[0].Message.ReasoningContent
	}
	if text == "" {
		return "", fmt.Errorf("no content (error: %v)", out.Error)
	}
	return text, nil
}

func chunk(s string, n int) []string {
	var out []string
	for len(s) > n {
		out = append(out, s[:n])
		s = s[n:]
	}
	if s != "" {
		out = append(out, s)
	}
	return out
}
