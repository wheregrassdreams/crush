package workspace

import (
	"context"
	"strings"

	acpsdk "github.com/coder/acp-go-sdk"
)

// AgentCommand is one slash command an ACP agent advertised through
// session/update → available_commands_update. The frontend inserts the name
// into the composer; the agent executes it, so the workspace never runs one
// itself.
type AgentCommand struct {
	// Name is the command identifier the composer inserts, without the
	// leading slash.
	Name string
	// Description is the agent's human-readable explanation.
	Description string
	// Hint is the placeholder the agent supplied for the command's input.
	// Empty when the command takes no input.
	Hint string
	// DefinitionID is the sideband command descriptor's stable definition
	// identity (DSH CommandDescriptor.definitionId), when supplied. The
	// palette uses it to map nativized capabilities rather than matching
	// agent names or flavors.
	DefinitionID string
	// Source is the sideband command descriptor's source identity
	// (usually definitionId), when supplied.
	Source string
}

// CommandsUpdate announces that a session's advertised command list changed.
// The UI re-reads it from the CommandHost capability instead of carrying a
// second copy of the data.
type CommandsUpdate struct {
	SessionID string
}

// CommandResult is the outcome of executing a command line through the
// sideband command service. Kind is the protocol result kind ("success" or
// "error"); Text carries the result message when one was supplied.
type CommandResult struct {
	Matched   bool
	CommandID string
	Kind      string
	Text      string
}

// SidebandCommandHost is the optional capability for workspaces that cache
// commands advertised through the sideband and execute matching slash lines
// there instead of sending them as an ACP prompt. A workspace that does not
// implement it, or whose sideband is absent, simply has no sideband commands.
type SidebandCommandHost interface {
	// SidebandCommands returns only the sideband-advertised commands for one
	// session, in advertisement order.
	SidebandCommands(sessionID string) []AgentCommand
	// ExecuteCommand runs a complete slash line through commands.execute.
	// Matched is false when the sideband did not recognize the line as a
	// command.
	ExecuteCommand(ctx context.Context, sessionID, line string) (CommandResult, error)
}

// CommandHost is the optional capability for workspaces that can report the
// slash commands the agent advertises. A frontend type-asserts for it and
// simply shows no agent commands when the workspace does not implement it;
// there are no stubs.
type CommandHost interface {
	// Commands returns the commands advertised for one session, in
	// advertisement order. It is empty until the agent sends its first
	// available_commands_update.
	Commands(sessionID string) []AgentCommand
}

// mergeCommands combines ACP-advertised and sideband-advertised commands in
// deterministic order without duplicate names. ACP order is preserved and a
// sideband descriptor replaces a same-named ACP entry in place (filling in any
// missing description or hint); sideband-only commands follow in their own
// order.
func mergeCommands(acp, sideband []AgentCommand) []AgentCommand {
	if len(sideband) == 0 {
		return append([]AgentCommand(nil), acp...)
	}
	out := make([]AgentCommand, 0, len(acp)+len(sideband))
	index := make(map[string]int, len(acp)+len(sideband))
	add := func(cmd AgentCommand) {
		key := strings.ToLower(strings.TrimSpace(cmd.Name))
		if key == "" {
			return
		}
		if _, ok := index[key]; ok {
			return
		}
		index[key] = len(out)
		out = append(out, cmd)
	}
	for _, cmd := range acp {
		add(cmd)
	}
	for _, cmd := range sideband {
		key := strings.ToLower(strings.TrimSpace(cmd.Name))
		if key == "" {
			continue
		}
		if i, ok := index[key]; ok {
			merged := cmd
			if merged.Description == "" {
				merged.Description = out[i].Description
			}
			if merged.Hint == "" {
				merged.Hint = out[i].Hint
			}
			if merged.DefinitionID == "" {
				merged.DefinitionID = out[i].DefinitionID
			}
			if merged.Source == "" {
				merged.Source = out[i].Source
			}
			out[i] = merged
			continue
		}
		index[key] = len(out)
		out = append(out, cmd)
	}
	return out
}

// commandsFromACP maps the protocol's command list to the frontend type.
func commandsFromACP(cmds []acpsdk.AvailableCommand) []AgentCommand {
	out := make([]AgentCommand, 0, len(cmds))
	for _, cmd := range cmds {
		command := AgentCommand{
			Name:        cmd.Name,
			Description: cmd.Description,
		}
		if cmd.Input != nil && cmd.Input.Unstructured != nil {
			command.Hint = cmd.Input.Unstructured.Hint
		}
		out = append(out, command)
	}
	return out
}
