// Package config holds the TUI's client-local configuration: paths, theme
// and keybinding options, and the MCP servers to send to an ACP agent. The
// agent owns providers and models, so none are configured here.
package config

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

const (
	appName              = "crush"
	defaultDataDirectory = ".crush"
	defaultInitializeAs  = "AGENTS.md"
)

var defaultContextPaths = []string{
	".github/copilot-instructions.md",
	".cursorrules",
	".cursor/rules/",
	"CLAUDE.md",
	"CLAUDE.local.md",
	"GEMINI.md",
	"gemini.md",
	"crush.md",
	"crush.local.md",
	"Crush.md",
	"Crush.local.md",
	"CRUSH.md",
	"CRUSH.local.md",
	"AGENTS.md",
	"agents.md",
	"Agents.md",
}

const (
	AgentCoder string = "coder"
	AgentPlan  string = "plan"
	AgentTask  string = "task"
)

type MCPType string

const (
	MCPStdio MCPType = "stdio"
	MCPSSE   MCPType = "sse"
	MCPHttp  MCPType = "http"
)

type MCPConfig struct {
	Command  string            `json:"command,omitempty" jsonschema:"description=Command to execute for stdio MCP servers,example=npx"`
	Env      map[string]string `json:"env,omitempty" jsonschema:"description=Environment variables to set for the MCP server"`
	Args     []string          `json:"args,omitempty" jsonschema:"description=Arguments to pass to the MCP server command"`
	Type     MCPType           `json:"type" jsonschema:"required,description=Type of MCP connection,enum=stdio,enum=sse,enum=http,default=stdio"`
	URL      string            `json:"url,omitempty" jsonschema:"description=URL for HTTP or SSE MCP servers,format=uri,example=http://localhost:3000/mcp"`
	Disabled bool              `json:"disabled,omitempty" jsonschema:"description=Whether this MCP server is disabled,default=false"`

	// Headers are HTTP headers for HTTP/SSE MCP servers. Values run
	// through shell expansion before the server is sent to the agent. A
	// header whose value resolves to the empty string is omitted.
	Headers map[string]string `json:"headers,omitempty" jsonschema:"description=HTTP headers for HTTP/SSE MCP servers"`
}

type MCPs map[string]MCPConfig

type MCP struct {
	Name string    `json:"name"`
	MCP  MCPConfig `json:"mcp"`
}

func (m MCPs) Sorted() []MCP {
	sorted := make([]MCP, 0, len(m))
	for k, v := range m {
		sorted = append(sorted, MCP{
			Name: k,
			MCP:  v,
		})
	}
	slices.SortFunc(sorted, func(a, b MCP) int {
		return strings.Compare(a.Name, b.Name)
	})
	return sorted
}

// ResolvedEnv returns m.Env with every value expanded through the given
// resolver. The returned slice is of the form "KEY=value" sorted by key so
// callers get deterministic output; the receiver's Env map is not mutated.
func (m MCPConfig) ResolvedEnv(r VariableResolver) ([]string, error) {
	return resolveEnvs(m.Env, r)
}

// ResolvedArgs returns m.Args with every element expanded through the given
// resolver. A fresh slice is allocated; m.Args is never mutated.
func (m MCPConfig) ResolvedArgs(r VariableResolver) ([]string, error) {
	if len(m.Args) == 0 {
		return nil, nil
	}
	out := make([]string, len(m.Args))
	for i, a := range m.Args {
		v, err := r.ResolveValue(a)
		if err != nil {
			return nil, fmt.Errorf("arg %d: %w", i, err)
		}
		out[i] = v
	}
	return out, nil
}

// ResolvedURL returns m.URL expanded through the given resolver. The receiver
// is not mutated.
func (m MCPConfig) ResolvedURL(r VariableResolver) (string, error) {
	if m.URL == "" {
		return "", nil
	}
	v, err := r.ResolveValue(m.URL)
	if err != nil {
		return "", fmt.Errorf("url: %w", err)
	}
	return v, nil
}

// ResolvedHeaders returns m.Headers with every value expanded through the
// given resolver. A fresh map is allocated; m.Headers is not mutated. A
// header whose value resolves to the empty string is omitted.
func (m MCPConfig) ResolvedHeaders(r VariableResolver) (map[string]string, error) {
	if len(m.Headers) == 0 {
		return map[string]string{}, nil
	}
	out := make(map[string]string, len(m.Headers))
	keys := make([]string, 0, len(m.Headers))
	for k := range m.Headers {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		v, err := r.ResolveValue(m.Headers[k])
		if err != nil {
			return nil, fmt.Errorf("header %s: %w", k, err)
		}
		if v == "" {
			continue
		}
		out[k] = v
	}
	return out, nil
}

type TUIOptions struct {
	CompactMode bool        `json:"compact_mode,omitempty" jsonschema:"description=Enable compact mode for the TUI interface,default=false"`
	DiffMode    string      `json:"diff_mode,omitempty" jsonschema:"description=Diff mode for the TUI interface,enum=unified,enum=split"`
	ActiveTheme string      `json:"active_theme,omitempty" jsonschema:"description=Name of the currently active theme,default=charmtone-panther,example=charmtone-panther,example=gruvbox-dark,example=rose-pine,example=keanu,example=kitt"`
	Completions Completions `json:"completions,omitzero" jsonschema:"description=Completions UI options"`
	Transparent *bool       `json:"transparent,omitempty" jsonschema:"description=Enable transparent background for the TUI interface,default=false"`
	Scrollbar   string      `json:"scrollbar,omitempty" jsonschema:"description=Chat scrollbar visibility,enum=default,enum=always,enum=never,default=default"`
	Mouse       *bool       `json:"mouse,omitempty" jsonschema:"description=Enable terminal mouse capture for selection\\, clicks\\, and scrolling in the TUI. Disable to let the terminal emulator or tmux handle text selection and copy/paste,default=true"`
	MouseHover  *bool       `json:"mouse_hover,omitempty" jsonschema:"description=Enable pointer motion tracking for hover highlights and tooltips in the TUI. Motion tracking means the terminal needs Shift for native drag-to-select,default=true"`
	RecapOnOpen *bool       `json:"recap_on_open,omitempty" jsonschema:"description=Automatically request a recap when opening or resuming a session,default=true"`
	NerdFonts   *bool       `json:"nerd_fonts,omitempty" jsonschema:"description=Override Nerd Font glyph detection for the TUI: true forces glyphs on\\, false forces them off\\, and unset keeps automatic detection"`
	ExitBanner  ExitBanner  `json:"exit_banner,omitempty" jsonschema:"description=Exit banner style after quitting Crush,enum=default,enum=compact,enum=none,default=default"`
}

// IsTransparent reports whether the TUI draws a transparent background. The
// nil receiver and the unset pointer both mean opaque.
func (t *TUIOptions) IsTransparent() bool {
	return t != nil && t.Transparent != nil && *t.Transparent
}

// IsMouseHoverEnabled reports whether pointer-motion hover tracking is
// enabled. The nil receiver and the unset pointer both mean enabled.
func (t *TUIOptions) IsMouseHoverEnabled() bool {
	return t == nil || t.MouseHover == nil || *t.MouseHover
}

// IsRecapOnOpenEnabled reports whether opening or resuming a session
// automatically requests a recap. The nil receiver and the unset pointer both
// mean enabled.
func (t *TUIOptions) IsRecapOnOpenEnabled() bool {
	return t == nil || t.RecapOnOpen == nil || *t.RecapOnOpen
}

// RecapOnOpenEnabled is an alias for [TUIOptions.IsRecapOnOpenEnabled].
func (t *TUIOptions) RecapOnOpenEnabled() bool {
	return t.IsRecapOnOpenEnabled()
}

// UnmarshalJSON tolerates the legacy string form of the "theme" field.
func (t *TUIOptions) UnmarshalJSON(data []byte) error {
	type tuiOptionsAlias TUIOptions
	var loose struct {
		tuiOptionsAlias
		Theme json.RawMessage `json:"theme"`
	}
	if err := json.Unmarshal(data, &loose); err != nil {
		return err
	}
	*t = TUIOptions(loose.tuiOptionsAlias)
	if len(loose.Theme) == 0 || string(loose.Theme) == "null" {
		return nil
	}

	var legacyName string
	if err := json.Unmarshal(loose.Theme, &legacyName); err != nil {
		// Legacy inline theme maps are ignored now that files are the only
		// palette source, but they must remain loadable during migration.
		var legacyThemes map[string]json.RawMessage
		return json.Unmarshal(loose.Theme, &legacyThemes)
	}
	if legacyName != "" && t.ActiveTheme == "" {
		t.ActiveTheme = legacyName
	}
	return nil
}

// Completions defines options for the completions UI.
type Completions struct {
	MaxDepth *int `json:"max_depth,omitempty" jsonschema:"description=Maximum depth for the ls tool,default=0,example=10"`
	MaxItems *int `json:"max_items,omitempty" jsonschema:"description=Maximum number of items to return for the ls tool,default=1000,example=100"`
}

// Limits returns the configured completion limits. Zero means the user has not
// pinned that limit, and callers fall back to their own built-in cap.
func (c Completions) Limits() (depth, items int) {
	return ptrValOr(c.MaxDepth, 0), ptrValOr(c.MaxItems, 0)
}

// Diff mode options.
const (
	DiffModeUnified = "unified" // Inline unified diffs
	DiffModeSplit   = "split"   // Side-by-side diffs
)

// Scrollbar visibility options.
const (
	ScrollbarDefault = "default" // Auto-hide after 2 seconds
	ScrollbarAlways  = "always"  // Always show when content exceeds viewport
	ScrollbarNever   = "never"   // Never show scrollbar
)

// ExitBanner selects what Crush prints after the TUI exits.
type ExitBanner string

const (
	ExitBannerDefault ExitBanner = "default"
	ExitBannerCompact ExitBanner = "compact"
	ExitBannerNone    ExitBanner = "none"
)

type Options struct {
	ContextPaths       []string    `json:"context_paths,omitempty" jsonschema:"description=Paths to files containing context information for the AI,example=.cursorrules,example=CRUSH.md"`
	GlobalContextPaths []string    `json:"global_context_paths,omitempty" jsonschema:"description=Paths to files containing global context information for the AI,default=~/.config/crush/CRUSH.md,default=~/.config/AGENTS.md"`
	TUI                *TUIOptions `json:"tui,omitempty" jsonschema:"description=Terminal user interface options"`
	Debug              bool        `json:"debug,omitempty" jsonschema:"description=Enable debug logging,default=false"`
	// DataDirectory is where the frontend keeps local state such as prompt
	// history, themes and the log file. Relative paths are resolved against
	// the working directory; absolute paths are used verbatim.
	DataDirectory string `json:"data_directory,omitempty" jsonschema:"description=Directory for storing application data. Relative paths are resolved against the working directory; absolute paths are used as-is.,default=.crush,example=.crush"`
	InitializeAs  string `json:"initialize_as,omitempty" jsonschema:"description=Name of the context file to create/update during project initialization,default=AGENTS.md,example=AGENTS.md,example=CRUSH.md,example=CLAUDE.md,example=docs/LLMs.md"`
	Progress      *bool  `json:"progress,omitempty" jsonschema:"description=Show indeterminate progress updates during long operations,default=true"`
	Notifications string `json:"notifications,omitempty" jsonschema:"description=Notification style to use. Options: auto (default)\\, native\\, osc\\, bell\\, disabled. Auto selects based on environment: native for local sessions\\, osc for SSH (with automatic OSC 99/777 detection).,enum=auto,enum=native,enum=osc,enum=bell,enum=disabled,default=auto"`
	// ACP names the external Agent Client Protocol agent the TUI talks to.
	// The command-line flag and CRUSH_ACP_AGENT override these values.
	ACP *ACPOptions `json:"acp,omitempty" jsonschema:"description=ACP agent configuration. The TUI runs against an external Agent Client Protocol agent."`
	// SessionTitles holds titles the user set locally for agent sessions.
	// ACP has no rename method and many agents (DSH included) return no
	// title at all, so the frontend keeps its own display names.
	SessionTitles map[string]string `json:"session_titles,omitempty" jsonschema:"description=Local display titles for agent sessions, keyed by session ID."`
	// SessionHidden lists agent session IDs the user explicitly removed from
	// the sessions list. Close-only agents keep the session on their side,
	// so the frontend filters these IDs out of session/list. They stay hidden
	// until the session is explicitly resumed/created again, or until the
	// user clears this list.
	SessionHidden []string `json:"session_hidden,omitempty" jsonschema:"description=Local agent session IDs hidden from the sessions list."`
	// ACPSelections remembers the last value the user picked for each
	// agent-advertised configuration option, so a new session starts on a
	// route known to work instead of the agent's default. The outer key is
	// the negotiated agent identity as capability.Scope renders it
	// (name@version, or the known half when one is missing); the inner key
	// is the config option ID from session/new ("model",
	// "reasoning_effort", ...) and the value is the selected value ID. Only
	// user selections are stored; session IDs and config paths are never
	// used as keys, and the map holds no secrets.
	ACPSelections map[string]map[string]string `json:"acp_selections,omitempty" jsonschema:"description=Last user-selected ACP config option values, keyed by negotiated agent identity (name@version) then option ID."`
}

// ACPOptions names the external Agent Client Protocol agent the TUI talks
// to. The command-line flag and CRUSH_ACP_AGENT override these values.
type ACPOptions struct {
	Agent string   `json:"agent,omitempty" jsonschema:"description=Path to the ACP agent binary the TUI runs against,example=crush-acp,example=/usr/local/bin/claude-code-acp"`
	Args  []string `json:"args,omitempty" jsonschema:"description=Arguments passed to the ACP agent binary,example=--verbose"`
}

// Config holds the TUI's client-local configuration.
type Config struct {
	Schema  string   `json:"$schema,omitempty"`
	MCP     MCPs     `json:"mcp,omitempty" jsonschema:"description=Model Context Protocol server configurations"`
	Options *Options `json:"options,omitempty" jsonschema:"description=General application options"`
}

// cloneForWrite returns a shallow copy the store's typed field mutators may
// modify without racing readers of the currently published Config.
func (c *Config) cloneForWrite() *Config {
	nc := *c
	nc.MCP = mapClone(c.MCP)
	if c.Options != nil {
		opts := *c.Options
		if c.Options.TUI != nil {
			tui := *c.Options.TUI
			opts.TUI = &tui
		}
		nc.Options = &opts
	}
	return &nc
}

func (c *Config) ensureTUI() *TUIOptions {
	if c.Options == nil {
		c.Options = &Options{}
	}
	if c.Options.TUI == nil {
		c.Options.TUI = &TUIOptions{}
	}
	return c.Options.TUI
}

func mapClone[K comparable, V any](m map[K]V) map[K]V {
	if m == nil {
		return nil
	}
	out := make(map[K]V, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func resolveEnvs(envs map[string]string, r VariableResolver) ([]string, error) {
	keys := make([]string, 0, len(envs))
	for k := range envs {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		v, err := r.ResolveValue(envs[k])
		if err != nil {
			return nil, fmt.Errorf("env %s: %w", k, err)
		}
		out = append(out, k+"="+v)
	}
	return out, nil
}

func ptrValOr[T any](t *T, el T) T {
	if t == nil {
		return el
	}
	return *t
}
