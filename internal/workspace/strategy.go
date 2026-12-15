package workspace

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/crush/internal/capability"
)

// Action identifies an operation whose mechanism is chosen by the strategy
// table instead of by capability checks scattered across call sites.
type Action string

const (
	ActionResume       Action = "resume"
	ActionFork         Action = "fork"
	ActionCancel       Action = "cancel"
	ActionCompact      Action = "compact"
	ActionSteer        Action = "steer"
	ActionQueue        Action = "queue"
	ActionPromptImages Action = "prompt.images"
	ActionSystemPrompt Action = "system.prompt"
)

// StrategyKind names the concrete mechanism a strategy uses.
type StrategyKind string

const (
	StrategySessionLoad        StrategyKind = "session/load"
	StrategySessionResume      StrategyKind = "session/resume"
	StrategyOpenNew            StrategyKind = "open-new"
	StrategySessionFork        StrategyKind = "session/fork"
	StrategyPortableFork       StrategyKind = "portable-fork"
	StrategySessionCancel      StrategyKind = "session/cancel"
	StrategyCompactCommand     StrategyKind = "compact-command"
	StrategySteer              StrategyKind = "steer"
	StrategyNativeQueue        StrategyKind = "native-queue"
	StrategyClientQueue        StrategyKind = "client-queue"
	StrategyPromptImages       StrategyKind = "prompt-images"
	StrategyPromptImagePaths   StrategyKind = "prompt-image-paths"
	StrategySystemPromptAppend StrategyKind = "system-prompt-append"
	StrategySystemPromptDrop   StrategyKind = "system-prompt-drop"
)

// Requirement is a non-capability prerequisite for a strategy. Capability
// requirements are expressed through Strategy.Capability instead.
type Requirement string

const (
	// RequirementAgentCommand requires Strategy.Command to appear in the
	// session's agent-advertised command list.
	RequirementAgentCommand Requirement = "agent-command"
	// RequirementConsent requires explicit user consent before the strategy
	// may run.
	RequirementConsent Requirement = "consent"
	// RequirementImplementation marks a documented strategy that is not
	// implemented yet. Resolve skips it so callers receive the honest
	// failure instead of a strategy that cannot run.
	RequirementImplementation Requirement = "implementation"
)

// Strategy is one mechanism an action can use. Capability names the
// capability.Set key that gates it; an empty Capability means no agent
// capability is needed. Requires lists non-capability prerequisites evaluated
// by Resolve. Command is the advertised command name for strategies that
// require RequirementAgentCommand.
type Strategy struct {
	Kind       StrategyKind
	Capability string
	Requires   []Requirement
	Command    string
}

// strategyRow is one action's ordered strategies plus the honest failure
// reason reported when none of them is available.
type strategyRow struct {
	strategies []Strategy
	failure    string
}

// compactCommandName is the agent-advertised slash command that asks an
// agent to compact the conversation. ACP has no client-requested compaction
// method, so only an advertised command counts.
const compactCommandName = "compact"

// strategyTable is the single policy table for every ACP action: the ordered
// strategies for an action, preferred first, and the honest failure when
// none applies. Call sites resolve an action and dispatch on the returned
// Strategy.Kind; they do not inspect capabilities directly.
var strategyTable = map[Action]strategyRow{
	ActionResume: {
		strategies: []Strategy{
			{Kind: StrategySessionLoad, Capability: capability.LoadSession},
			{Kind: StrategySessionResume, Capability: capability.ResumeSession},
			// Honest failure: open as a new session and warn.
			{Kind: StrategyOpenNew},
		},
		failure: "session/load and session/resume are not advertised",
	},
	ActionFork: {
		strategies: []Strategy{
			{Kind: StrategySessionFork, Capability: capability.ForkSession},
			// Future work: a consent-gated portable fork (summary or kept
			// turns copied into a new session). It is deliberately skipped
			// until implemented; Resolve reports session/fork unavailable
			// instead of inventing one.
			{
				Kind:     StrategyPortableFork,
				Requires: []Requirement{RequirementConsent, RequirementImplementation},
			},
		},
		failure: "session/fork is not advertised; portable fork is future work",
	},
	ActionCancel: {
		strategies: []Strategy{
			{Kind: StrategySessionCancel},
		},
		failure: "session/cancel failed",
	},
	ActionCompact: {
		strategies: []Strategy{
			{
				Kind:     StrategyCompactCommand,
				Requires: []Requirement{RequirementAgentCommand},
				Command:  compactCommandName,
			},
		},
		failure: "no compaction command",
	},
	ActionSteer: {
		strategies: []Strategy{
			{Kind: StrategySteer, Capability: capability.Steer},
			{Kind: StrategyClientQueue},
		},
		failure: "steer is not negotiated",
	},
	ActionQueue: {
		strategies: []Strategy{
			{Kind: StrategyNativeQueue, Capability: capability.Queue},
			{Kind: StrategyClientQueue},
		},
	},
	ActionPromptImages: {
		strategies: []Strategy{
			{Kind: StrategyPromptImages, Capability: capability.PromptImages},
			{Kind: StrategyPromptImagePaths},
		},
	},
	ActionSystemPrompt: {
		strategies: []Strategy{
			{Kind: StrategySystemPromptAppend, Capability: capability.SystemPrompt},
			{Kind: StrategySystemPromptDrop},
		},
	},
}

// StrategyHost is the optional capability for workspaces that expose the
// action strategy table. Frontends resolve actions through it instead of
// checking capability booleans themselves.
type StrategyHost interface {
	// Resolve returns the first available strategy for action using the
	// workspace-level capability set.
	Resolve(action Action) (Strategy, error)
	// ResolveForSession is Resolve using the session's capability set and
	// session-scoped observations such as agent-advertised commands.
	ResolveForSession(action Action, sessionID string) (Strategy, error)
}

// Resolve returns the first available strategy for action, consulting the
// workspace capability set. When no strategy is available it returns a
// *capability.UnavailableError carrying the observed state, source, scope and
// reason.
func (w *ACPWorkspace) Resolve(action Action) (Strategy, error) {
	return w.resolveAction(action, "")
}

// ResolveForSession is Resolve using the session's capability set and
// session-scoped command advertisements.
func (w *ACPWorkspace) ResolveForSession(action Action, sessionID string) (Strategy, error) {
	return w.resolveAction(action, sessionID)
}

func (w *ACPWorkspace) resolveAction(action Action, sessionID string) (Strategy, error) {
	row, ok := strategyTable[action]
	if !ok {
		return Strategy{}, &capability.UnavailableError{
			Capability: string(action),
			Observation: capability.Observation{
				State:  capability.Unknown,
				Source: capability.SourceDefault,
				Scope:  w.capabilityScope(),
				Reason: fmt.Sprintf("unknown action %q", action),
			},
		}
	}

	set := w.capabilitySet()
	if sessionID != "" {
		set = w.CapabilitySetForSession(sessionID)
	}

	var firstErr *capability.UnavailableError
	for _, strategy := range row.strategies {
		if strategy.Capability != "" {
			obs := set.Get(strategy.Capability)
			if obs.State != capability.Advertised {
				if firstErr == nil {
					firstErr = &capability.UnavailableError{
						Capability:  strategy.Capability,
						Observation: obs,
					}
				}
				continue
			}
		}

		chosen, met, reqErr := w.checkRequirements(strategy, sessionID, row.failure)
		if !met {
			if firstErr == nil && reqErr != nil {
				firstErr = reqErr
			}
			continue
		}
		return chosen, nil
	}

	if firstErr != nil {
		return Strategy{}, firstErr
	}
	reason := row.failure
	if reason == "" {
		reason = "no strategy available"
	}
	return Strategy{}, &capability.UnavailableError{
		Capability: string(action),
		Observation: capability.Observation{
			State:  capability.Denied,
			Source: capability.SourceDefault,
			Scope:  w.capabilityScope(),
			Reason: reason,
		},
	}
}

// checkRequirements evaluates a strategy's non-capability prerequisites. It
// returns the strategy with any resolved command name filled in, whether the
// strategy can run, and an UnavailableError when a requirement failed with
// provenance (for example, a missing advertised command).
func (w *ACPWorkspace) checkRequirements(strategy Strategy, sessionID, failure string) (Strategy, bool, *capability.UnavailableError) {
	chosen := strategy
	for _, req := range strategy.Requires {
		switch req {
		case RequirementAgentCommand:
			name, observed, ok := w.lookupAgentCommand(sessionID, strategy.Command)
			if !ok {
				return Strategy{}, false, w.commandUnavailable(observed, strategy.Command, failure)
			}
			chosen.Command = name
		case RequirementConsent, RequirementImplementation:
			// No consent flow exists yet and the strategy is not
			// implemented; skip it instead of pretending it can run.
			return Strategy{}, false, nil
		default:
			return Strategy{}, false, nil
		}
	}
	return chosen, true, nil
}

// lookupAgentCommand finds command case-insensitively in the session's
// advertised commands. When sessionID is empty it tries the current session,
// or any observed session as a last resort. It returns the advertised name
// verbatim, whether the command list was observed, and whether it matched.
func (w *ACPWorkspace) lookupAgentCommand(sessionID, command string) (string, bool, bool) {
	w.mu.Lock()
	if sessionID == "" {
		sessionID = w.current
	}
	if sessionID != "" {
		acp, observed := w.commands[sessionID]
		acpCopy := append([]AgentCommand(nil), acp...)
		w.mu.Unlock()
		sideband, sidebandObserved := w.sidebandCommandsFor(sessionID)
		name, ok := matchAgentCommand(mergeCommands(acpCopy, sideband), command)
		return name, observed || sidebandObserved, ok
	}
	acpSessions := make(map[string][]AgentCommand, len(w.commands))
	for id, cmds := range w.commands {
		acpSessions[id] = append([]AgentCommand(nil), cmds...)
	}
	w.mu.Unlock()
	sidebandSessions := w.sidebandCommandsSnapshotMap()
	if len(acpSessions) == 0 && len(sidebandSessions) == 0 {
		return "", false, false
	}
	for id, cmds := range acpSessions {
		if name, ok := matchAgentCommand(mergeCommands(cmds, sidebandSessions[id]), command); ok {
			return name, true, true
		}
	}
	for id, cmds := range sidebandSessions {
		if _, seen := acpSessions[id]; seen {
			continue
		}
		if name, ok := matchAgentCommand(cmds, command); ok {
			return name, true, true
		}
	}
	return "", true, false
}

// matchAgentCommand compares an advertised command name to want, ignoring
// surrounding whitespace and case, and returns the advertised spelling.
func matchAgentCommand(cmds []AgentCommand, want string) (string, bool) {
	for _, cmd := range cmds {
		if strings.EqualFold(strings.TrimSpace(cmd.Name), want) {
			return cmd.Name, true
		}
	}
	return "", false
}

func (w *ACPWorkspace) commandUnavailable(observed bool, command, failure string) *capability.UnavailableError {
	state := capability.Unknown
	if observed {
		state = capability.Denied
	}
	reason := failure
	if reason == "" {
		reason = fmt.Sprintf("no %s command", command)
	}
	return &capability.UnavailableError{
		Capability: "command." + command,
		Observation: capability.Observation{
			State:  state,
			Source: capability.SourceSession,
			Scope:  w.capabilityScope(),
			Reason: reason,
		},
	}
}

// preferredUnavailable reports the provenance error for the first
// capability-gated strategy of action that is not advertised. Call sites
// that implement only the preferred strategy (rather than its fallback) use
// it to return the table's honest failure.
func (w *ACPWorkspace) preferredUnavailable(action Action, sessionID string) error {
	row := strategyTable[action]
	set := w.capabilitySet()
	if sessionID != "" {
		set = w.CapabilitySetForSession(sessionID)
	}
	for _, strategy := range row.strategies {
		if strategy.Capability == "" {
			continue
		}
		obs := set.Get(strategy.Capability)
		if obs.State != capability.Advertised {
			return &capability.UnavailableError{
				Capability:  strategy.Capability,
				Observation: obs,
			}
		}
	}
	reason := row.failure
	if reason == "" {
		reason = "no strategy available"
	}
	return &capability.UnavailableError{
		Capability: string(action),
		Observation: capability.Observation{
			State:  capability.Unknown,
			Source: capability.SourceDefault,
			Scope:  w.capabilityScope(),
			Reason: reason,
		},
	}
}
