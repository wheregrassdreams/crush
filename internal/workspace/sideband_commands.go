package workspace

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/charmbracelet/crush/internal/sideband"
)

const (
	sidebandCommandsFeature = "commands"
	sidebandCommandsChannel = "commands"

	sidebandCommandsListMethod    = "commands.list"
	sidebandCommandsExecuteMethod = "commands.execute"
	sidebandCommandsChangedMethod = "commands/changed"
)

type sidebandCommandInput struct {
	Hint        string `json:"hint,omitempty"`
	Attachments bool   `json:"attachments,omitempty"`
}

type sidebandCommandDescriptor struct {
	Name         string                `json:"name"`
	Description  string                `json:"description,omitempty"`
	Input        *sidebandCommandInput `json:"input,omitempty"`
	InputHint    string                `json:"inputHint,omitempty"`
	Source       string                `json:"source,omitempty"`
	DefinitionID string                `json:"definitionId,omitempty"`
}

type sidebandCommandsListResult struct {
	SessionID string                      `json:"sessionId"`
	Commands  []sidebandCommandDescriptor `json:"commands"`
}

type sidebandCommandsExecuteParams struct {
	SessionID string `json:"sessionId"`
	Line      string `json:"line"`
}

type sidebandCommandExecuteResult struct {
	Matched   bool                       `json:"matched"`
	CommandID string                     `json:"commandId,omitempty"`
	Result    *sidebandCommandResultBody `json:"result,omitempty"`
}

type sidebandCommandResultBody struct {
	Kind           string `json:"kind"`
	Text           string `json:"text,omitempty"`
	SourceEventSeq int64  `json:"sourceEventSeq,omitempty"`
}

// SidebandCommandsAvailable reports whether the active sideband connection
// negotiated the commands feature and subscribed to its change channel.
func (w *ACPWorkspace) SidebandCommandsAvailable() bool {
	return w.SidebandFeatureAvailable(sidebandCommandsFeature)
}

// SidebandCommands implements [SidebandCommandHost], returning only commands
// advertised through the sideband for one session.
func (w *ACPWorkspace) SidebandCommands(sessionID string) []AgentCommand {
	cmds, _ := w.sidebandCommandsFor(sessionID)
	return cmds
}

func (w *ACPWorkspace) sidebandCommandsFor(sessionID string) ([]AgentCommand, bool) {
	if sessionID == "" {
		return nil, false
	}
	w.sidebandCommandsMu.Lock()
	defer w.sidebandCommandsMu.Unlock()
	cmds := append([]AgentCommand(nil), w.sidebandCommands[sessionID]...)
	observed := w.sidebandCommandsObserved[sessionID]
	return cmds, observed
}

// sidebandCommandsSnapshotMap copies the per-session sideband command cache
// for lookup across all observed sessions.
func (w *ACPWorkspace) sidebandCommandsSnapshotMap() map[string][]AgentCommand {
	w.sidebandCommandsMu.Lock()
	defer w.sidebandCommandsMu.Unlock()
	out := make(map[string][]AgentCommand, len(w.sidebandCommands))
	for id, cmds := range w.sidebandCommands {
		out[id] = append([]AgentCommand(nil), cmds...)
	}
	return out
}

// ExecuteCommand implements [SidebandCommandHost] by calling
// commands.execute on the active sideband connection. The caller's context
// bounds the request; commands.execute can legitimately run long (for example
// /compact awaits compaction), so callers choose an appropriate deadline.
func (w *ACPWorkspace) ExecuteCommand(ctx context.Context, sessionID, line string) (CommandResult, error) {
	client := w.sidebandCommandClient()
	if client == nil {
		return CommandResult{}, errors.New("sideband commands are not available")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	params := sidebandCommandsExecuteParams{SessionID: sessionID, Line: line}
	var res sidebandCommandExecuteResult
	if err := client.Call(ctx, sidebandCommandsExecuteMethod, params, &res); err != nil {
		return CommandResult{}, fmt.Errorf("sideband commands.execute: %w", err)
	}
	if !res.Matched {
		return CommandResult{Matched: false}, nil
	}
	if res.Result == nil {
		return CommandResult{}, errors.New("sideband commands.execute returned no result")
	}
	return CommandResult{
		Matched:   true,
		CommandID: res.CommandID,
		Kind:      res.Result.Kind,
		Text:      res.Result.Text,
	}, nil
}

// sidebandCommandClient returns the active client when the commands feature
// is negotiated and its change channel is subscribed.
func (w *ACPWorkspace) sidebandCommandClient() *sideband.Client {
	w.sideband.mu.Lock()
	client := w.sideband.client
	w.sideband.mu.Unlock()
	if client == nil {
		return nil
	}
	if !sidebandClientFeatureAvailable(client, sidebandCommandsFeature) {
		return nil
	}
	return client
}

// requestSidebandCommandsRefresh refreshes one loaded session's command list
// off the caller goroutine when sideband commands are available.
func (w *ACPWorkspace) requestSidebandCommandsRefresh(sessionID string) {
	if sessionID == "" {
		return
	}
	w.mu.Lock()
	loaded := w.loaded[sessionID]
	w.mu.Unlock()
	if !loaded {
		return
	}
	if w.sidebandCommandClient() == nil {
		return
	}
	go w.refreshSidebandCommands(sessionID)
}

// refreshSidebandCommands fetches commands.list for one session and replaces
// its cached sideband descriptors. Results from a stale generation or a
// connection that is no longer active are discarded.
func (w *ACPWorkspace) refreshSidebandCommands(sessionID string) {
	if sessionID == "" {
		return
	}
	client := w.sidebandCommandClient()
	if client == nil {
		return
	}
	w.sidebandCommandsMu.Lock()
	if w.sidebandCommandsGen == nil {
		w.sidebandCommandsGen = make(map[string]uint64)
	}
	w.sidebandCommandsGen[sessionID]++
	gen := w.sidebandCommandsGen[sessionID]
	w.sidebandCommandsMu.Unlock()

	ctx := w.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	var res sidebandCommandsListResult
	if err := client.Call(ctx, sidebandCommandsListMethod, map[string]any{"sessionId": sessionID}, &res); err != nil {
		if !errors.Is(err, context.Canceled) && !errors.Is(err, sideband.ErrClosed) && !errors.Is(err, sideband.ErrDisconnected) {
			slog.Debug("Sideband commands.list failed", "sessionId", sessionID, "error", err)
		}
		return
	}

	w.sideband.mu.Lock()
	active := w.sideband.client == client
	w.sideband.mu.Unlock()
	if !active {
		return
	}

	cmds := sidebandCommandsFromDescriptors(res.Commands)
	w.sidebandCommandsMu.Lock()
	if w.sidebandCommandsGen[sessionID] != gen {
		w.sidebandCommandsMu.Unlock()
		return
	}
	if w.sidebandCommands == nil {
		w.sidebandCommands = make(map[string][]AgentCommand)
	}
	if w.sidebandCommandsObserved == nil {
		w.sidebandCommandsObserved = make(map[string]bool)
	}
	w.sidebandCommands[sessionID] = cmds
	w.sidebandCommandsObserved[sessionID] = true
	w.sidebandCommandsMu.Unlock()
	w.emit(CommandsUpdate{SessionID: sessionID})
}

// refreshLoadedSidebandCommands refreshes every loaded session. It runs off
// the sideband read loop because each list call waits for a response.
func (w *ACPWorkspace) refreshLoadedSidebandCommands() {
	if w.sidebandCommandClient() == nil {
		return
	}
	w.mu.Lock()
	sessions := make([]string, 0, len(w.loaded)+1)
	seen := make(map[string]bool, len(w.loaded)+1)
	for id, loaded := range w.loaded {
		if loaded && !seen[id] {
			seen[id] = true
			sessions = append(sessions, id)
		}
	}
	if w.current != "" && !seen[w.current] {
		sessions = append(sessions, w.current)
	}
	w.mu.Unlock()
	for _, id := range sessions {
		w.refreshSidebandCommands(id)
	}
}

// handleSidebandCommandsChanged handles the payload-free global
// commands/changed notification by refetching the list for loaded sessions.
func (w *ACPWorkspace) handleSidebandCommandsChanged() {
	go w.refreshLoadedSidebandCommands()
}

// clearSidebandCommands drops every cached sideband command list and tells the
// UI to re-read. It is used on disconnect and when a reconnected server does
// not negotiate commands.
func (w *ACPWorkspace) clearSidebandCommands() {
	w.sidebandCommandsMu.Lock()
	sessions := make(map[string]bool)
	for id := range w.sidebandCommands {
		sessions[id] = true
	}
	for id := range w.sidebandCommandsObserved {
		sessions[id] = true
	}
	w.sidebandCommands = make(map[string][]AgentCommand)
	w.sidebandCommandsObserved = make(map[string]bool)
	for id := range w.sidebandCommandsGen {
		w.sidebandCommandsGen[id]++
	}
	w.sidebandCommandsMu.Unlock()
	for id := range sessions {
		w.emit(CommandsUpdate{SessionID: id})
	}
}

// forgetSidebandCommands removes one session's cached sideband commands and
// invalidates any in-flight refresh for it.
func (w *ACPWorkspace) forgetSidebandCommands(sessionID string) {
	w.sidebandCommandsMu.Lock()
	_, cached := w.sidebandCommands[sessionID]
	_, observed := w.sidebandCommandsObserved[sessionID]
	delete(w.sidebandCommands, sessionID)
	delete(w.sidebandCommandsObserved, sessionID)
	if w.sidebandCommandsGen == nil {
		w.sidebandCommandsGen = make(map[string]uint64)
	}
	w.sidebandCommandsGen[sessionID]++
	w.sidebandCommandsMu.Unlock()
	if cached || observed {
		w.emit(CommandsUpdate{SessionID: sessionID})
	}
}

func sidebandCommandsFromDescriptors(descs []sidebandCommandDescriptor) []AgentCommand {
	out := make([]AgentCommand, 0, len(descs))
	seen := make(map[string]bool, len(descs))
	for _, desc := range descs {
		name := strings.TrimSpace(desc.Name)
		if name == "" {
			continue
		}
		key := strings.ToLower(name)
		if seen[key] {
			continue
		}
		seen[key] = true
		hint := desc.InputHint
		if desc.Input != nil && strings.TrimSpace(desc.Input.Hint) != "" {
			hint = desc.Input.Hint
		}
		out = append(out, AgentCommand{
			Name:         name,
			Description:  desc.Description,
			Hint:         hint,
			DefinitionID: strings.TrimSpace(desc.DefinitionID),
			Source:       strings.TrimSpace(desc.Source),
		})
	}
	return out
}
