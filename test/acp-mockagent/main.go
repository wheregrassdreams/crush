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

// metaEcho prefixes replies with the protocol facts the agent received
// (system prompt, MCP count, model, mode). Tests set ACP_MOCK_META=1; ordinary
// runs get plain answers so the frontend shows real conversation text.
var metaEcho = envOr("ACP_MOCK_META", "") == "1"

// agentName is the implementation name reported in initialize.
// ACP_MOCK_AGENT_NAME changes it so a client can exercise profile detection.
var agentName = envOr("ACP_MOCK_AGENT_NAME", "mockagent")

// initializeMeta is the response _meta. ACP_MOCK_META=1 plus
// ACP_MOCK_NATIVE_QUEUE=1 makes the agent echo the queue extension, which is
// the only way a client may enable native queueing.
var initializeMeta = func() acp.Meta {
	if os.Getenv("ACP_MOCK_META") != "1" || os.Getenv("ACP_MOCK_NATIVE_QUEUE") != "1" {
		return nil
	}
	return acp.Meta{"crush": []byte(`{"extensions":["queue"]}`)}
}()

// chunkDelay paces the streamed reply so clients can be cancelled mid-turn.
var chunkDelay = time.Duration(envInt("ACP_MOCK_CHUNK_DELAY_MS", 20)) * time.Millisecond

// redSquarePNG is an 8x8 opaque red PNG, base64-encoded. The agent emits it
// as an image content block when the prompt contains "image:", which lets a
// client exercise inbound image rendering without a real model.
const redSquarePNG = "iVBORw0KGgoAAAANSUhEUgAAAAgAAAAICAIAAABLbSncAAAAEUlEQVR42mP4z8CAFTEMLQkAKP8/wc53yE8AAAAASUVORK5CYII="

func envInt(key string, fallback int) int {
	if v := os.Getenv(key); v != "" {
		var n int
		if _, err := fmt.Sscanf(v, "%d", &n); err == nil && n >= 0 {
			return n
		}
	}
	return fallback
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
	model        string
	mode         string
	cwd          string
	title        string
	systemPrompt string
	// mcpCount is how many servers session/new handed the agent. The
	// prompt echo exposes it so a test can assert the client payload.
	mcpCount int
	// resumed records that the client reattached with session/resume, which
	// exercises the path DSH uses instead of session/load.
	resumed   bool
	updatedAt time.Time
	// transcript is what session/load replays.
	transcript []entry
}

// entry is one user prompt and the answer it produced.
type entry struct{ user, reply string }

func main() {
	a := &agent{sessions: map[string]*session{}, turns: map[string]context.CancelFunc{}}
	a.conn = acp.NewAgentSideConnection(a, os.Stdout, os.Stdin)
	<-a.conn.Done()
}

func (a *agent) Initialize(_ context.Context, params acp.InitializeRequest) (acp.InitializeResponse, error) {
	caps := acp.SessionCapabilities{
		List: &acp.SessionListCapabilities{},
	}
	// ACP_MOCK_RESUME_ONLY makes the agent look like DSH: it can reattach
	// with session/resume but cannot replay a transcript with session/load.
	resumeOnly := os.Getenv("ACP_MOCK_RESUME_ONLY") == "1"
	if resumeOnly {
		caps.Resume = &acp.SessionResumeCapabilities{}
	}
	// ACP_MOCK_NO_SYSTEM_PROMPT makes the agent look like one that does
	// not advertise systemPrompt, so the client-side gate can be tested.
	if os.Getenv("ACP_MOCK_NO_SYSTEM_PROMPT") == "" {
		caps.SystemPrompt = &acp.SessionSystemPromptCapabilities{}
	}
	return acp.InitializeResponse{
		ProtocolVersion: acp.ProtocolVersionNumber,
		Meta:            initializeMeta,
		AgentInfo:       &acp.Implementation{Name: agentName, Version: "0.1.0"},
		AgentCapabilities: acp.AgentCapabilities{
			LoadSession:         !resumeOnly,
			SessionCapabilities: caps,
			// Image prompts are an agent capability: clients read it to
			// decide between image blocks and a textual path fallback.
			// ACP_MOCK_NO_IMAGE_CAP makes the agent look image-unaware.
			PromptCapabilities: acp.PromptCapabilities{
				Image: os.Getenv("ACP_MOCK_NO_IMAGE_CAP") == "",
			},
		},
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
	title := ""
	a.sessions[id] = &session{
		model:        modelName,
		mode:         "code",
		cwd:          params.Cwd,
		title:        title,
		systemPrompt: systemPromptText(params.SystemPrompt),
		mcpCount:     len(params.McpServers),
		updatedAt:    time.Now(),
	}
	a.mu.Unlock()
	// Announce slash commands right after session/new. The client buffers
	// updates that arrive before its subscriber exists, so this may race
	// the response without being lost.
	go a.sendAvailableCommands(acp.SessionId(id))
	if os.Getenv("ACP_MOCK_SUBAGENTS") == "1" {
		go a.sendSubagents(acp.SessionId(id))
	}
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

// sendAvailableCommands advertises the command set this mock agent supports.
// A client inserts a selected command into the composer and sends it back as
// a prompt; the agent is the only side that executes it.
func (a *agent) sendAvailableCommands(sid acp.SessionId) {
	_ = a.conn.SessionUpdate(context.Background(), acp.SessionNotification{
		SessionId: sid,
		Update: acp.SessionUpdate{AvailableCommandsUpdate: &acp.SessionAvailableCommandsUpdate{
			AvailableCommands: []acp.AvailableCommand{
				{
					Name:        "review",
					Description: "Review the current diff",
					Input: &acp.AvailableCommandInput{
						Unstructured: &acp.UnstructuredCommandInput{Hint: "paths or refs to review"},
					},
				},
				{
					Name:        "test",
					Description: "Run the test suite",
				},
			},
		}},
	})
}

// sendSubagents announces two children after session/new: one running and
// one idle, then a state-only patch after a short delay. The patch carries no
// title, so a client that merges instead of replacing keeps the title, and a
// client that resets on every update loses it.
func (a *agent) sendSubagents(sid acp.SessionId) {
	add := func(child, title, description string, state acp.StateUpdate) {
		_ = a.conn.SessionUpdate(context.Background(), acp.SessionNotification{
			SessionId: sid,
			Update: acp.SessionUpdate{SubagentUpdate: &acp.SessionSubagentUpdate{
				SessionId:   acp.SessionId(child),
				Title:       acp.PatchSet(title),
				Description: acp.PatchSet(description),
				Cwd:         acp.PatchSet("/tmp/project"),
				Capabilities: acp.PatchSet(acp.SubagentSessionCapabilities{
					Cancel: &acp.SessionCancelCapabilities{},
				}),
				State: acp.PatchSet(state),
			}},
		})
	}
	add("mock-child-1", "Explore parser", "map parser entry points",
		acp.StateUpdate{Running: &acp.StateUpdateRunning{State: "running"}})
	add("mock-child-2", "Write tests", "cover parser errors",
		acp.StateUpdate{Idle: &acp.StateUpdateIdle{EndTurn: &acp.StateUpdateIdleEndTurn{}}})

	time.Sleep(1500 * time.Millisecond)
	_ = a.conn.SessionUpdate(context.Background(), acp.SessionNotification{
		SessionId: sid,
		Update: acp.SessionUpdate{SubagentUpdate: &acp.SessionSubagentUpdate{
			SessionId: acp.SessionId("mock-child-1"),
			State: acp.PatchSet(acp.StateUpdate{
				RequiresAction: &acp.StateUpdateRequiresAction{State: "requires_action"},
			}),
		}},
	})
}

func (a *agent) ListSessions(context.Context, acp.ListSessionsRequest) (acp.ListSessionsResponse, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	sessions := make([]acp.SessionInfo, 0, len(a.sessions))
	for id, s := range a.sessions {
		title := s.title
		updatedAt := s.updatedAt.UTC().Format(time.RFC3339)
		sessions = append(sessions, acp.SessionInfo{
			SessionId: acp.SessionId(id),
			Cwd:       s.cwd,
			Title:     &title,
			UpdatedAt: &updatedAt,
		})
	}
	return acp.ListSessionsResponse{Sessions: sessions}, nil
}

// LoadSession replays the stored transcript as session updates.
func (a *agent) LoadSession(ctx context.Context, params acp.LoadSessionRequest) (acp.LoadSessionResponse, error) {
	a.mu.Lock()
	s := a.sessions[string(params.SessionId)]
	var transcript []entry
	if s != nil {
		transcript = append(transcript, s.transcript...)
		// Per spec the list is the complete resulting set, so a load
		// re-applies it rather than merging.
		s.mcpCount = len(params.McpServers)
	}
	a.mu.Unlock()

	for _, e := range transcript {
		if err := a.conn.SessionUpdate(ctx, acp.SessionNotification{
			SessionId: params.SessionId,
			Update: acp.SessionUpdate{UserMessageChunk: &acp.SessionUpdateUserMessageChunk{
				Content: acp.TextBlock(e.user),
			}},
		}); err != nil {
			return acp.LoadSessionResponse{}, err
		}
		if err := a.conn.SessionUpdate(ctx, acp.SessionNotification{
			SessionId: params.SessionId,
			Update: acp.SessionUpdate{AgentMessageChunk: &acp.SessionUpdateAgentMessageChunk{
				Content: acp.TextBlock(e.reply),
			}},
		}); err != nil {
			return acp.LoadSessionResponse{}, err
		}
	}
	return acp.LoadSessionResponse{}, nil
}

func (a *agent) ResumeSession(ctx context.Context, params acp.ResumeSessionRequest) (acp.ResumeSessionResponse, error) {
	a.mu.Lock()
	if s := a.sessions[string(params.SessionId)]; s != nil {
		s.resumed = true
		// Per spec a resume re-applies the complete MCP list for the session.
		s.mcpCount = len(params.McpServers)
		s.updatedAt = time.Now()
	}
	a.mu.Unlock()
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
	imageCount := 0
	for _, b := range params.Prompt {
		if b.Text != nil {
			prompt += b.Text.Text
		}
		if b.Image != nil {
			imageCount++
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
	systemPrompt := ""
	mcpCount := 0
	resumed := false
	if sess != nil {
		model, mode, systemPrompt = sess.model, sess.mode, sess.systemPrompt
		mcpCount = sess.mcpCount
		resumed = sess.resumed
	}
	a.mu.Unlock()

	// A model call is a prompt turn, never a tool call. Only prompts that
	// explicitly ask for a tool exercise tool_call and request_permission.
	useTool := strings.HasPrefix(prompt, "tool:")
	prompt = strings.TrimSpace(strings.TrimPrefix(prompt, "tool:"))

	allowed := true
	if useTool {
		allowed = a.runDemoTool(turnCtx, sid, model)
	}

	answer := "permission denied by the client"
	if allowed {
		reply, err := chat(turnCtx, model, prompt)
		if err != nil {
			answer = "gateway error: " + err.Error()
		} else if metaEcho {
			answer = "[model=" + model + "] [mode=" + mode + "] " + reply
		} else {
			answer = reply
		}
	}
	// Echo the system prompt so a test can assert that session/new carried
	// it. A gateway failure still gets the probe, so the assertion does not
	// depend on the model being reachable.
	if metaEcho {
		if resumed {
			answer = "[resumed=1] " + answer
		}
		answer = "[mcp=" + fmt.Sprintf("%d", mcpCount) + "] " + answer
		answer = "[sysprompt=" + systemPromptProbe(systemPrompt) + "] " + answer
		answer = "[images=" + fmt.Sprintf("%d", imageCount) + "] " + answer
	}

	// Keep the transcript that session/load replays.
	a.mu.Lock()
	if s := a.sessions[string(sid)]; s != nil {
		if s.title == "" {
			s.title = truncate(prompt, 40)
		}
		s.updatedAt = time.Now()
		s.transcript = append(s.transcript, entry{user: prompt, reply: answer})
	}
	a.mu.Unlock()

	// Exercise inbound image rendering: the image block lands before the
	// text reply, the way a vision model reports what it is looking at.
	if err := a.emitInboundImage(turnCtx, sid, prompt); err != nil {
		return acp.PromptResponse{}, err
	}

	// ACP_MOCK_USAGE makes the agent report a context snapshot, so a client
	// can exercise the usage_update fold and its display.
	if os.Getenv("ACP_MOCK_USAGE") == "1" {
		_ = a.conn.SessionUpdate(turnCtx, acp.SessionNotification{
			SessionId: sid,
			Update: acp.SessionUpdate{UsageUpdate: &acp.SessionUsageUpdate{
				Used: 1234,
				Size: 200000,
				Cost: &acp.Cost{Amount: 0.0123, Currency: "USD"},
			}},
		})
	}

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
		case <-time.After(chunkDelay):
		}
	}

	return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
}

// emitInboundImage sends one small PNG when the prompt asks for an image.
func (a *agent) emitInboundImage(ctx context.Context, sid acp.SessionId, prompt string) error {
	if !strings.Contains(prompt, "image:") {
		return nil
	}
	return a.conn.SessionUpdate(ctx, acp.SessionNotification{
		SessionId: sid,
		Update: acp.SessionUpdate{AgentMessageChunk: &acp.SessionUpdateAgentMessageChunk{
			Content: acp.ImageBlock(redSquarePNG, "image/png"),
		}},
	})
}

// runDemoTool emits one tool call and asks the client for permission. It
// always closes the call, even when the permission round trip fails, so the
// client never shows a spinner forever.
func (a *agent) runDemoTool(ctx context.Context, sid acp.SessionId, model string) bool {
	callID := acp.ToolCallId("call-1")
	title := "Write demo.txt"
	name := "demo_write"
	defer func() {
		_ = a.conn.SessionUpdate(ctx, acp.SessionNotification{
			SessionId: sid,
			Update: acp.SessionUpdate{ToolCallUpdate: &acp.SessionToolCallUpdate{
				ToolCallId: callID,
				Status:     acp.PatchSet(acp.ToolCallStatusCompleted),
			}},
		})
	}()

	if err := a.conn.SessionUpdate(ctx, acp.SessionNotification{
		SessionId: sid,
		Update: acp.SessionUpdate{ToolCall: &acp.SessionUpdateToolCall{
			ToolCallId: callID,
			Title:      title,
			Name:       &name,
			Kind:       acp.ToolKindEdit,
			Status:     acp.ToolCallStatusInProgress,
			RawInput:   json.RawMessage(`{"path":"demo.txt","model":"` + model + `"}`),
			Locations:  []acp.ToolCallLocation{{Path: "/tmp/demo.txt"}},
		}},
	}); err != nil {
		return false
	}

	perm, err := a.conn.RequestPermission(ctx, acp.RequestPermissionRequest{
		SessionId: sid,
		ToolCall: acp.ToolCallUpdate{
			ToolCallId: callID,
			Title:      acp.PatchFromPtr(&title),
		},
		Options: []acp.PermissionOption{
			{OptionId: "allow", Kind: acp.PermissionOptionKindAllowOnce, Name: "Allow"},
			{OptionId: "deny", Kind: acp.PermissionOptionKindRejectOnce, Name: "Deny"},
		},
	})
	return err == nil && perm.Outcome.Selected != nil && perm.Outcome.Selected.OptionId == "allow"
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

// systemPromptText concatenates the text blocks of a client-provided system
// prompt. The field is optional and this agent accepts only text blocks, so
// anything else is ignored.
func systemPromptText(prompt *acp.SystemPrompt) string {
	if prompt == nil {
		return ""
	}
	var sb strings.Builder
	for _, block := range prompt.Content {
		if block.Text != nil {
			sb.WriteString(block.Text.Text)
		}
	}
	return sb.String()
}

// systemPromptProbe returns the leading 24 runes of the system prompt on one
// line, or "none" when session/new carried none. Tests assert on it to prove
// that context files reached the agent, or that they were gated.
func systemPromptProbe(prompt string) string {
	joined := strings.Join(strings.Fields(prompt), " ")
	if joined == "" {
		return "none"
	}
	runes := []rune(joined)
	if len(runes) > 24 {
		runes = runes[:24]
	}
	return string(runes)
}

// truncate shortens a title to n runes.
func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

// chunk splits by runes: slicing bytes would cut multi-byte characters in
// half, and JSON encoding turns the invalid tail into U+FFFD.
func chunk(s string, n int) []string {
	r := []rune(s)
	var out []string
	for len(r) > n {
		out = append(out, string(r[:n]))
		r = r[n:]
	}
	if len(r) > 0 {
		out = append(out, string(r))
	}
	return out
}
