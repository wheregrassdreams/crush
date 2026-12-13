package workspace

import acpsdk "github.com/coder/acp-go-sdk"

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
}

// CommandsUpdate announces that a session's advertised command list changed.
// The UI re-reads it from the CommandHost capability instead of carrying a
// second copy of the data.
type CommandsUpdate struct {
	SessionID string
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
