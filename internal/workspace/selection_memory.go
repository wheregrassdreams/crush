package workspace

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"

	acpsdk "github.com/coder/acp-go-sdk"

	"github.com/charmbracelet/crush/internal/capability"
	"github.com/charmbracelet/crush/internal/config"
)

// maxRememberedSelections bounds the automatic restore on session/new. The
// restore is synchronous, so it must stay cheap: agents advertise a handful
// of options (model, effort, mode), and a cap far above that keeps a corrupt
// or stale config from adding unbounded latency to the first prompt.
const maxRememberedSelections = 8

// ConfigOptionNotice announces that a remembered config option was not
// applied to a new session because the agent no longer advertises the option
// or one of its values. The message is emitted once per stale remembered
// value and is non-blocking: the session keeps the agent's current value.
type ConfigOptionNotice struct {
	SessionID  string
	Agent      string
	OptionID   string
	Remembered string
	Current    string
	Message    string
}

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

// agentSelectionKey returns the negotiated identity used to remember config
// option selections for the connected agent, matching capability.Scope
// (name@version). Title is display-only and must not key memory: two agents
// with the same title would otherwise share each other's choices. An empty
// scope disables the feature so a placeholder can never leak one agent's
// choice into another agent's sessions.
func (w *ACPWorkspace) agentSelectionKey() string {
	return capability.NewScope(w.agentInfo.Name, w.agentInfo.Version).String()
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

type staleRemembered struct {
	optionID   string
	optionName string
	remembered string
	current    string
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
// logged once and skipped; a stale memory is reported once and skipped. A
// stale memory must never fail session/new or reach the agent as an invalid
// value.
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
	// the agent's, and an option it no longer advertises is reported once
	// below instead of being sent.
	applied := 0
	seen := make(map[string]bool, len(options))
	var stale []staleRemembered
	for _, raw := range options {
		option, ok := configOptionFromACP(raw)
		if !ok {
			continue
		}
		seen[option.ID] = true
		want, ok := selections[option.ID]
		if !ok || want == "" {
			continue
		}
		// Re-read the cached option before every set: an earlier restore or
		// agent reply can change the offered values for later options (or
		// drop an option), and a value resolved against the stale snapshot
		// must never go on the wire.
		current, ok := w.cachedConfigOption(sessionID, option.ID)
		if !ok {
			stale = append(stale, staleRemembered{
				optionID:   option.ID,
				optionName: option.Name,
				remembered: want,
			})
			continue
		}
		if want == current.Current {
			continue
		}
		if !configOptionOffers(current, want) {
			// The remembered value is no longer offered. Ignore it instead
			// of sending a value the agent cannot accept; it stays in the
			// config in case the agent offers it again.
			stale = append(stale, staleRemembered{
				optionID:   option.ID,
				optionName: option.Name,
				remembered: want,
				current:    current.Current,
			})
			continue
		}
		if applied >= maxRememberedSelections {
			continue
		}
		if err := w.setConfigOption(ctx, sessionID, option.ID, want, false); err != nil {
			w.selectionWarnOnce.Do(func() {
				slog.Warn("ACP: could not restore a remembered config option",
					"agent", key, "option", option.ID, "value", want, "error", err)
				w.emitWarning(sessionID, fmt.Sprintf("Could not restore remembered setting %s=%s: %s",
					option.ID, want, sanitizeTurnError(err)), false)
			})
			continue
		}
		applied++
	}

	// A remembered option the agent no longer advertises at all is stale as
	// well. Sort so the one-time notice is deterministic.
	missing := make([]string, 0, len(selections))
	for optionID, want := range selections {
		if want == "" || seen[optionID] {
			continue
		}
		missing = append(missing, optionID)
	}
	sort.Strings(missing)
	for _, optionID := range missing {
		stale = append(stale, staleRemembered{
			optionID:   optionID,
			remembered: selections[optionID],
		})
	}
	w.noticeStaleSelections(sessionID, key, stale)
}

// cachedConfigOption reads one option from the session's current option set.
func (w *ACPWorkspace) cachedConfigOption(sessionID, optionID string) (ConfigOption, bool) {
	w.mu.Lock()
	raw := w.options[sessionID]
	w.mu.Unlock()
	option, ok := rawConfigOption(raw, optionID)
	if !ok {
		return ConfigOption{}, false
	}
	return configOptionFromACP(option)
}

// noticeStaleSelections logs and emits one non-blocking notice the first time
// a remembered value goes stale for this workspace. A value the user picked
// can stay in the config: the agent may advertise it again later. Rebuilding
// the same session must not repeat the notice.
func (w *ACPWorkspace) noticeStaleSelections(sessionID, key string, stale []staleRemembered) {
	if len(stale) == 0 {
		return
	}

	w.selectionMu.Lock()
	if w.selectionStaleNotified == nil {
		w.selectionStaleNotified = make(map[string]bool)
	}
	fresh := make([]staleRemembered, 0, len(stale))
	for _, item := range stale {
		id := key + "\x00" + item.optionID + "\x00" + item.remembered + "\x00" + item.current
		if w.selectionStaleNotified[id] {
			continue
		}
		w.selectionStaleNotified[id] = true
		fresh = append(fresh, item)
	}
	w.selectionMu.Unlock()
	if len(fresh) == 0 {
		return
	}

	parts := make([]string, 0, len(fresh))
	for _, item := range fresh {
		label := item.optionName
		if label == "" {
			label = item.optionID
		}
		if item.current != "" {
			parts = append(parts, fmt.Sprintf("%s %q is no longer offered (using %q)", label, item.remembered, item.current))
		} else {
			parts = append(parts, fmt.Sprintf("%s %q is no longer advertised", label, item.remembered))
		}
	}
	detail := strings.Join(parts, "; ")
	message := fmt.Sprintf("Remembered setting for %s was not applied: %s.", key, detail)
	slog.Warn("ACP: remembered config option not applied",
		"agent", key, "sessionId", sessionID, "detail", detail)
	w.emit(ConfigOptionNotice{
		SessionID:  sessionID,
		Agent:      key,
		OptionID:   fresh[0].optionID,
		Remembered: fresh[0].remembered,
		Current:    fresh[0].current,
		Message:    message,
	})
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
		w.emitWarning("", fmt.Sprintf("Could not save the selected %s setting: %s",
			optionID, sanitizeTurnError(err)), false)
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
