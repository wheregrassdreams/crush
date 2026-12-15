package dialog

import (
	"strings"

	"github.com/charmbracelet/crush/internal/workspace"
)

// Stable DSH sideband command descriptor identities. Palette merging keys off
// these identities (definitionId/source), never the agent name or flavor.
const (
	dshCompactCommandDefinitionID    = "@deepseek-ai/dsh-command-compact"
	dshPermissionPresetsDefinitionID = "@deepseek-ai/dsh-permission-presets"
	dshPlanModeDefinitionID          = "@deepseek-ai/dsh-plan-mode"
	dshGoalCommandDefinitionID       = "@deepseek-ai/dsh-command-goal"
)

// nativizedCapability is the stable key for one native TUI capability that can
// replace an agent-advertised slash command in the palette.
type nativizedCapability string

const (
	nativizedCapabilityCompact    nativizedCapability = "compact"
	nativizedCapabilityPermission nativizedCapability = "permission"
	nativizedCapabilityPlan       nativizedCapability = "plan"
	nativizedCapabilityGoal       nativizedCapability = "goal"
)

// nativizedCommandBinding describes how an agent-advertised slash command maps
// onto a native palette entry. A binding only suppresses the slash row and
// merges its metadata when its capability is actually available; otherwise the
// slash row stays visible as an honest fallback.
type nativizedCommandBinding struct {
	capability nativizedCapability
	// identities are the descriptor definitionId/source values owned by the
	// capability.
	identities []string
	// slashName is the conventional adapter slash command name, used for
	// searchable slash aliases and the legacy NativizedCommandsHost name
	// declaration when a descriptor carries no identity.
	slashName string
}

// nativizedCommandBindings is the single registry that replaces nativized
// agent slash rows with native palette entries. Adding a native capability
// only requires a binding here plus its capability availability check below.
var nativizedCommandBindings = []nativizedCommandBinding{
	{
		capability: nativizedCapabilityCompact,
		identities: []string{dshCompactCommandDefinitionID},
		slashName:  "compact",
	},
	{
		capability: nativizedCapabilityPermission,
		identities: []string{dshPermissionPresetsDefinitionID},
		slashName:  "permission",
	},
	{
		capability: nativizedCapabilityPlan,
		identities: []string{dshPlanModeDefinitionID},
		slashName:  "plan",
	},
	{
		capability: nativizedCapabilityGoal,
		identities: []string{dshGoalCommandDefinitionID},
		slashName:  "goal",
	},
}

// nativizedCommandMerge is the resolved mapping for one available native
// capability: the agent commands it absorbs and the metadata merged into its
// native palette entry.
type nativizedCommandMerge struct {
	binding  nativizedCommandBinding
	commands []workspace.AgentCommand
}

// mergedAliases returns the unique searchable aliases contributed by the
// binding: its slash name and slash-prefixed form, plus every absorbed agent
// command's advertised name and slash form.
func (m *nativizedCommandMerge) mergedAliases() []string {
	if m == nil {
		return nil
	}
	var aliases []string
	add := func(value string) {
		value = strings.TrimSpace(value)
		if value == "" {
			return
		}
		for _, existing := range aliases {
			if strings.EqualFold(existing, value) {
				return
			}
		}
		aliases = append(aliases, value)
	}
	if m.binding.slashName != "" {
		add(m.binding.slashName)
		add("/" + m.binding.slashName)
	}
	for _, cmd := range m.commands {
		name := strings.TrimSpace(cmd.Name)
		if name == "" {
			continue
		}
		add(name)
		add("/" + name)
	}
	return aliases
}

// mergeDescription merges the absorbed agent commands' descriptions and input
// hints into the native entry's description without duplicating text that is
// already present.
func (m *nativizedCommandMerge) mergeDescription(base string) string {
	result := strings.TrimSpace(base)
	appendPart := func(part string) {
		part = strings.TrimSpace(part)
		if part == "" {
			return
		}
		if result == "" {
			result = part
			return
		}
		if strings.Contains(strings.ToLower(result), strings.ToLower(part)) {
			return
		}
		result += " · " + part
	}
	if m == nil {
		return result
	}
	for _, cmd := range m.commands {
		appendPart(cmd.Description)
		appendPart(cmd.Hint)
	}
	return result
}

// nativizedCommandResolution is the per-palette-build result of matching the
// agent command list against the available native bindings.
type nativizedCommandResolution struct {
	merges   map[nativizedCapability]*nativizedCommandMerge
	consumed map[workspace.AgentCommand]bool
}

func (r *nativizedCommandResolution) merge(capability nativizedCapability) *nativizedCommandMerge {
	if r == nil {
		return nil
	}
	return r.merges[capability]
}

// legacyNativizedCommandNames returns the lower-cased names declared through
// the legacy workspace.NativizedCommandsHost interface, used only when an
// advertised command has no descriptor identity.
func (c *Commands) legacyNativizedCommandNames() map[string]bool {
	names := make(map[string]bool)
	if c.com == nil || c.com.Workspace == nil {
		return names
	}
	host, ok := c.com.Workspace.(workspace.NativizedCommandsHost)
	if !ok || host == nil {
		return names
	}
	for _, name := range host.NativizedCommands() {
		name = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(name), "/")))
		if name != "" {
			names[name] = true
		}
	}
	return names
}

// matchesNativizedBinding reports whether cmd is the agent slash command that
// binding replaces. Descriptor identity always wins: a command carrying an
// unknown identity is never matched by name.
func matchesNativizedBinding(binding nativizedCommandBinding, cmd workspace.AgentCommand, legacy map[string]bool) bool {
	hasIdentity := false
	for _, identity := range []string{strings.TrimSpace(cmd.DefinitionID), strings.TrimSpace(cmd.Source)} {
		if identity == "" {
			continue
		}
		hasIdentity = true
		for _, want := range binding.identities {
			if strings.EqualFold(identity, want) {
				return true
			}
		}
	}
	if hasIdentity {
		return false
	}
	name := strings.ToLower(strings.TrimSpace(cmd.Name))
	if name == "" || name != strings.ToLower(binding.slashName) {
		return false
	}
	return legacy[name]
}

// nativizedCapabilityAvailable reports whether the native action for capability
// can actually run in the current workspace/session. When false the agent's
// slash row remains visible as the fallback.
func (c *Commands) nativizedCapabilityAvailable(capability nativizedCapability) bool {
	if c.com == nil || c.com.Workspace == nil {
		return false
	}
	switch capability {
	case nativizedCapabilityCompact:
		return c.hasSession && c.nativeCompactAvailable()
	case nativizedCapabilityPermission:
		return c.sidebandPermissionPresetsAvailable()
	case nativizedCapabilityPlan:
		return c.hasSession && c.nativePlanModeAvailable()
	case nativizedCapabilityGoal:
		return c.hasSession && workspace.GoalHostAvailable(c.com.Workspace)
	default:
		return false
	}
}

// nativeCompactAvailable reports whether Compact Conversation has a real
// command it can execute or insert.
func (c *Commands) nativeCompactAvailable() bool {
	if c.com == nil || c.com.Workspace == nil || !c.hasSession || c.sessionID == "" {
		return false
	}
	if host, ok := c.com.Workspace.(workspace.StrategyHost); ok {
		strategy, err := host.ResolveForSession(workspace.ActionCompact, c.sessionID)
		if err == nil && strategy.Kind == workspace.StrategyCompactCommand && strings.TrimSpace(strategy.Command) != "" {
			return true
		}
	}
	// Also honor an advertised sideband compact command directly, matching
	// the native action's sideband fallback.
	if host, ok := c.com.Workspace.(workspace.SidebandCommandHost); ok {
		for _, cmd := range host.SidebandCommands(c.sessionID) {
			if commandCouldCompact(cmd) {
				return true
			}
		}
	}
	return false
}

func commandCouldCompact(cmd workspace.AgentCommand) bool {
	if strings.EqualFold(strings.TrimSpace(cmd.DefinitionID), dshCompactCommandDefinitionID) ||
		strings.EqualFold(strings.TrimSpace(cmd.Source), dshCompactCommandDefinitionID) {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(cmd.Name), "compact")
}

// sidebandPermissionPresetsAvailable reports whether the connected workspace
// owns permission policy through a non-empty sideband preset catalog.
func (c *Commands) sidebandPermissionPresetsAvailable() bool {
	if c.com == nil || c.com.Workspace == nil {
		return false
	}
	host, ok := c.com.Workspace.(workspace.PermissionPresetHost)
	if !ok || host == nil {
		return false
	}
	catalog := host.PermissionPresetCatalog()
	return len(catalog.Options) > 0 || len(catalog.DefaultOptions) > 0
}

// resolveNativizedCommands matches the advertised agent commands against the
// available native bindings. One place decides both row suppression and the
// metadata merged into the native entry.
func (c *Commands) resolveNativizedCommands() *nativizedCommandResolution {
	res := &nativizedCommandResolution{
		merges:   make(map[nativizedCapability]*nativizedCommandMerge),
		consumed: make(map[workspace.AgentCommand]bool),
	}
	legacy := c.legacyNativizedCommandNames()
	for _, binding := range nativizedCommandBindings {
		if !c.nativizedCapabilityAvailable(binding.capability) {
			continue
		}
		merge := &nativizedCommandMerge{binding: binding}
		for _, cmd := range c.agentCommands {
			if matchesNativizedBinding(binding, cmd, legacy) {
				merge.commands = append(merge.commands, cmd)
				res.consumed[cmd] = true
			}
		}
		res.merges[binding.capability] = merge
	}
	return res
}

// applyNativizedMetadata merges the resolved binding aliases, descriptions and
// input hints into one native palette item. Base aliases still apply when the
// capability is unavailable and the slash row stays as the fallback.
func (c *Commands) applyNativizedMetadata(
	item *CommandItem,
	capability nativizedCapability,
	res *nativizedCommandResolution,
	baseAliases []string,
	baseDescription string,
) *CommandItem {
	aliases := make([]string, 0, len(baseAliases)+4)
	addAlias := func(value string) {
		value = strings.TrimSpace(value)
		if value == "" {
			return
		}
		for _, existing := range aliases {
			if strings.EqualFold(existing, value) {
				return
			}
		}
		aliases = append(aliases, value)
	}
	for _, alias := range baseAliases {
		addAlias(alias)
	}
	merge := res.merge(capability)
	for _, alias := range merge.mergedAliases() {
		addAlias(alias)
	}
	if len(aliases) > 0 {
		item = item.WithAliases(aliases...)
	}
	if desc := merge.mergeDescription(baseDescription); desc != "" {
		item = item.WithDescription(desc)
	}
	return item
}
