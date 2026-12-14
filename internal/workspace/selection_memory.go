package workspace

import (
	"context"
	"log/slog"
	"strconv"
	"strings"

	acpsdk "github.com/coder/acp-go-sdk"

	"github.com/charmbracelet/crush/internal/config"
)

// maxRememberedSelections bounds the automatic restore on session/new. The
// restore is synchronous, so it must stay cheap: agents advertise a handful
// of options (model, effort, mode), and a cap far above that keeps a corrupt
// or stale config from adding unbounded latency to the first prompt.
const maxRememberedSelections = 8

// acpConfigIO is the slice of the ACP client the remembered-selection path
// needs: session/new advertises the options and session/set_config_option
// switches one. *acp.Client implements it; tests provide a fake so the path
// can be exercised without spawning an agent.
type acpConfigIO interface {
	NewSession(context.Context, acpsdk.NewSessionRequest) (acpsdk.NewSessionResponse, error)
	SetConfigOption(context.Context, acpsdk.SetSessionConfigOptionRequest) (acpsdk.SetSessionConfigOptionResponse, error)
}

// configOptionClient returns the config transport, falling back to the real
// ACP client outside tests.
func (w *ACPWorkspace) configOptionClient() acpConfigIO {
	if w.configIO != nil {
		return w.configIO
	}
	if w.client == nil {
		return nil
	}
	return w.client
}

// agentSelectionKey returns the stable identity used to remember config
// option selections for the connected agent. agentInfo.name is the protocol
// identity and the primary key; title and version are fallbacks for agents
// that report no name. An empty key disables the feature: a shared
// placeholder would leak one agent's choice into another agent's sessions.
func (w *ACPWorkspace) agentSelectionKey() string {
	if name := strings.TrimSpace(w.agentInfo.Name); name != "" {
		return name
	}
	if title := strings.TrimSpace(w.agentInfo.Title); title != "" {
		return title
	}
	return strings.TrimSpace(w.agentInfo.Version)
}

// rememberedSelections returns the stored selections, read through the store
// so a config reload is visible without a restart. The returned maps are
// read-only; callers copy before mutating.
func (w *ACPWorkspace) rememberedSelections() map[string]map[string]string {
	cfg := w.Config()
	if cfg == nil || cfg.Options == nil {
		return nil
	}
	return cfg.Options.ACPSelections
}

// applyRememberedSelections replays the user's last selections for this agent
// on a brand-new session. Only options the agent still advertises are
// touched, and only when the remembered value differs from the current one,
// so a new session starts on the model and effort the user last chose
// instead of the agent's default.
//
// It runs synchronously from CreateSession before the caller can send the
// first prompt. It never persists: the values it applies are the ones it
// just read, and rewriting them would loop on every session. A failed set is
// logged once and skipped; a stale memory must never fail session/new.
//
// Resumed sessions do not go through this path: the agent restores their
// selection itself, and local memory must not override it.
func (w *ACPWorkspace) applyRememberedSelections(ctx context.Context, sessionID string, options []acpsdk.SessionConfigOption) {
	if sessionID == "" {
		return
	}
	key := w.agentSelectionKey()
	if key == "" {
		return
	}
	selections := w.rememberedSelections()[key]
	if len(selections) == 0 {
		return
	}

	// Walk the advertised options rather than the stored map: the order is
	// the agent's, and an option it no longer advertises is simply skipped.
	applied := 0
	for _, raw := range options {
		if applied >= maxRememberedSelections {
			break
		}
		option, ok := configOptionFromACP(raw)
		if !ok {
			continue
		}
		want, ok := selections[option.ID]
		if !ok || want == "" || want == option.Current {
			continue
		}
		if !configOptionOffers(option, want) {
			// The remembered value is no longer offered. Ignore it instead
			// of sending a value the agent cannot accept; it stays in the
			// config in case the agent offers it again.
			continue
		}
		if err := w.setConfigOption(ctx, sessionID, option.ID, want, false); err != nil {
			w.selectionWarnOnce.Do(func() {
				slog.Warn("ACP: could not restore a remembered config option",
					"agent", key, "option", option.ID, "value", want, "error", err)
			})
			continue
		}
		applied++
	}
}

// rememberSelection stores one user-chosen value in the global client config
// so the next new session starts where this one left off. It only runs for
// user-initiated selections; the automatic restore passes remember=false so
// it can never rewrite the config it just read.
func (w *ACPWorkspace) rememberSelection(optionID, valueID string) {
	if w.store == nil || optionID == "" || valueID == "" {
		return
	}
	key := w.agentSelectionKey()
	if key == "" {
		return
	}

	w.selectionMu.Lock()
	defer w.selectionMu.Unlock()

	current := w.rememberedSelections()
	if current[key][optionID] == valueID {
		// Already remembered: skip the write and the reload.
		return
	}
	// Copy before mutating: the published config is shared with readers.
	selections := make(map[string]map[string]string, len(current)+1)
	for agent, options := range current {
		copied := make(map[string]string, len(options))
		for id, value := range options {
			copied[id] = value
		}
		selections[agent] = copied
	}
	if selections[key] == nil {
		selections[key] = make(map[string]string)
	}
	selections[key][optionID] = valueID

	if err := w.store.SetConfigField(config.ScopeGlobal, "options.acp_selections", selections); err != nil {
		slog.Warn("ACP: could not persist a config option selection",
			"agent", key, "option", optionID, "error", err)
	}
}

// configOptionOffers reports whether the agent currently advertises want as a
// selectable value of option. Boolean options accept "true" and "false";
// their protocol shape carries no value list.
func configOptionOffers(option ConfigOption, want string) bool {
	if option.Boolean {
		_, err := strconv.ParseBool(want)
		return err == nil
	}
	for _, value := range option.Values {
		if value.Value == want {
			return true
		}
	}
	for _, group := range option.Groups {
		for _, value := range group.Values {
			if value.Value == want {
				return true
			}
		}
	}
	return false
}

// selectedConfigValue returns the value the agent reports as current after a
// set, falling back to the requested value when the response does not include
// the option. Remembering the agent's answer keeps a rejected value out of the
// config.
func selectedConfigValue(options []acpsdk.SessionConfigOption, optionID, requested string) string {
	raw, ok := rawConfigOption(options, optionID)
	if !ok {
		return requested
	}
	option, ok := configOptionFromACP(raw)
	if !ok || option.Current == "" {
		return requested
	}
	return option.Current
}
