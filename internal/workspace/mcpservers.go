package workspace

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	acpsdk "github.com/coder/acp-go-sdk"

	"github.com/charmbracelet/crush/internal/config"
)

// MCPTransportSupport reports which MCP transports the connected agent
// accepted during initialize. ACP makes stdio mandatory; http and sse are
// capability-gated, so a server configured for a transport the agent does not
// support must not be sent at all (the agent would reject the session).
type MCPTransportSupport struct {
	Stdio bool
	HTTP  bool
	SSE   bool
}

// MCPTransportSupport returns the transports the agent advertised. The UI uses
// it to explain why a configured server is not in the session instead of
// hiding the entry.
func (w *ACPWorkspace) MCPTransportSupport() MCPTransportSupport { return w.mcpSupport }

// mcpServers builds the session/new (and session/load) server list from the
// current config. The list is never nil: NewSessionRequest has no omitempty
// and an empty slice is the honest "no servers" payload.
func (w *ACPWorkspace) mcpServers() ([]acpsdk.McpServer, []string, error) {
	cfg := w.Config()
	if cfg == nil {
		return []acpsdk.McpServer{}, nil, nil
	}
	// ACP performs no $VAR/$(cmd) expansion, so the client resolves every
	// value before serializing. The store resolver is the shell resolver;
	// workspace tests have no store and get identity semantics.
	r := w.Resolver()
	if r == nil {
		r = config.IdentityResolver()
	}
	return buildMcpServers(cfg, r, w.mcpSupport)
}

// buildMcpServers maps Crush's MCP config onto ACP's session server list.
// It is pure so the mapping is unit-testable without an agent.
//
// Servers are skipped (with a warning) rather than sent empty or malformed:
// an all-nil acpsdk.McpServer marshals to no bytes at all, which corrupts the
// enclosing JSON array. A resolution failure is an error instead: spawning a
// server with an unresolved credential is worse than not starting the
// session.
func buildMcpServers(cfg *config.Config, r config.VariableResolver, caps MCPTransportSupport) ([]acpsdk.McpServer, []string, error) {
	servers := make([]acpsdk.McpServer, 0)
	var warnings []string
	if cfg == nil {
		return servers, nil, nil
	}
	if r == nil {
		r = config.IdentityResolver()
	}
	for _, entry := range cfg.MCP.Sorted() {
		name, mc := entry.Name, entry.MCP
		if mc.Disabled {
			continue
		}
		switch config.MCPType(strings.ToLower(strings.TrimSpace(string(mc.Type)))) {
		case "", config.MCPStdio:
			server, warn, err := stdioServer(name, mc, r)
			if err != nil {
				return nil, warnings, err
			}
			if warn != "" {
				warnings = append(warnings, warn)
				continue
			}
			servers = append(servers, server)
		case config.MCPHttp:
			if !caps.HTTP {
				warnings = append(warnings, fmt.Sprintf("mcp %q: the agent does not support http transport; server not sent", name))
				continue
			}
			server, warn, err := httpServer(name, mc, r, false)
			if err != nil {
				return nil, warnings, err
			}
			if warn != "" {
				warnings = append(warnings, warn)
				continue
			}
			servers = append(servers, server)
		case config.MCPSSE:
			if !caps.SSE {
				warnings = append(warnings, fmt.Sprintf("mcp %q: the agent does not support sse transport; server not sent", name))
				continue
			}
			server, warn, err := httpServer(name, mc, r, true)
			if err != nil {
				return nil, warnings, err
			}
			if warn != "" {
				warnings = append(warnings, warn)
				continue
			}
			servers = append(servers, server)
		default:
			warnings = append(warnings, fmt.Sprintf("mcp %q: unknown transport %q (want stdio, http or sse); server not sent", name, mc.Type))
		}
	}
	return servers, warnings, nil
}

// stdioServer maps one stdio entry. A non-empty warn means "skip this entry";
// a non-nil error means the whole session must fail.
func stdioServer(name string, mc config.MCPConfig, r config.VariableResolver) (acpsdk.McpServer, string, error) {
	if strings.TrimSpace(mc.Command) == "" {
		return acpsdk.McpServer{}, fmt.Sprintf("mcp %q: no command configured; server not sent", name), nil
	}
	command, err := r.ResolveValue(mc.Command)
	if err != nil {
		return acpsdk.McpServer{}, "", fmt.Errorf("mcp %q: command: %w", name, err)
	}
	// ACP requires a stdio server's command to be an absolute path. Users
	// naturally write a bare name ("npx"); resolve it on our PATH so the
	// agent does not reject the whole session with -32602.
	if !filepath.IsAbs(command) {
		resolved, lookErr := exec.LookPath(command)
		if lookErr != nil {
			return acpsdk.McpServer{}, fmt.Sprintf("mcp %q: command %q not found on PATH; server not sent", name, command), nil
		}
		if abs, absErr := filepath.Abs(resolved); absErr == nil {
			resolved = abs
		}
		command = resolved
	}
	args, err := mc.ResolvedArgs(r)
	if err != nil {
		return acpsdk.McpServer{}, "", fmt.Errorf("mcp %q: %w", name, err)
	}
	env, err := mc.ResolvedEnv(r)
	if err != nil {
		return acpsdk.McpServer{}, "", fmt.Errorf("mcp %q: %w", name, err)
	}
	return acpsdk.McpServer{Stdio: &acpsdk.McpServerStdio{
		Name:    name,
		Command: command,
		Args:    args,
		Env:     envVariables(env),
	}}, "", nil
}

// httpServer maps one http or sse entry. The transport type is set explicitly
// even though McpServer.MarshalJSON overwrites it from the union arm: the
// decode side switches on it, so setting it keeps round-trips honest.
func httpServer(name string, mc config.MCPConfig, r config.VariableResolver, sse bool) (acpsdk.McpServer, string, error) {
	if strings.TrimSpace(mc.URL) == "" {
		return acpsdk.McpServer{}, fmt.Sprintf("mcp %q: no url configured; server not sent", name), nil
	}
	url, err := mc.ResolvedURL(r)
	if err != nil {
		return acpsdk.McpServer{}, "", fmt.Errorf("mcp %q: %w", name, err)
	}
	headers, err := mc.ResolvedHeaders(r)
	if err != nil {
		return acpsdk.McpServer{}, "", fmt.Errorf("mcp %q: %w", name, err)
	}
	transport := string(config.MCPHttp)
	if sse {
		transport = string(config.MCPSSE)
		return acpsdk.McpServer{Sse: &acpsdk.McpServerSseInline{
			Name:    name,
			Type:    transport,
			Url:     url,
			Headers: httpHeaders(headers),
		}}, "", nil
	}
	return acpsdk.McpServer{Http: &acpsdk.McpServerHttpInline{
		Name:    name,
		Type:    transport,
		Url:     url,
		Headers: httpHeaders(headers),
	}}, "", nil
}

// envVariables converts ResolvedEnv's sorted "KEY=value" slice into ACP env
// entries. Splitting on the first '=' keeps values that contain '='.
func envVariables(resolved []string) []acpsdk.EnvVariable {
	if len(resolved) == 0 {
		return nil
	}
	out := make([]acpsdk.EnvVariable, 0, len(resolved))
	for _, kv := range resolved {
		k, v, _ := strings.Cut(kv, "=")
		out = append(out, acpsdk.EnvVariable{Name: k, Value: v})
	}
	return out
}

// httpHeaders converts the resolved header map into ACP headers in sorted
// order so the payload is deterministic. ResolvedHeaders already dropped
// empty values, which keeps env-gated optional headers absent.
func httpHeaders(resolved map[string]string) []acpsdk.HttpHeader {
	if len(resolved) == 0 {
		return nil
	}
	names := make([]string, 0, len(resolved))
	for k := range resolved {
		names = append(names, k)
	}
	slices.Sort(names)
	out := make([]acpsdk.HttpHeader, 0, len(names))
	for _, k := range names {
		out = append(out, acpsdk.HttpHeader{Name: k, Value: resolved[k]})
	}
	return out
}
