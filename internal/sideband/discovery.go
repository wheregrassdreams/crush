// Package sideband implements the Crush client for the DSH ACP-completion
// sideband: a loopback-only, token-authenticated NDJSON JSON-RPC channel for
// live assistant-stream frames and durable session events.
package sideband

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// ProtocolVersion is the sideband JSON-RPC protocol version this client
// speaks. The plugin advertises it in discovery and during initialize.
const ProtocolVersion = 1

// DiscoverySchemaVersion is the discovery file schema version this client
// understands.
const DiscoverySchemaVersion = 1

// Environment variables used by both the plugin and this client.
const (
	EnvDiscovery = "DSH_SIDEBAND_DISCOVERY"
	EnvSocket    = "DSH_SIDEBAND_SOCKET"
	EnvToken     = "DSH_SIDEBAND_TOKEN"
	EnvTransport = "DSH_SIDEBAND_TRANSPORT"
	EnvTCPPort   = "DSH_SIDEBAND_TCP_PORT"
)

// ErrNotConfigured is returned when no sideband endpoint is configured or the
// default discovery file does not exist. Callers treat this as "sideband is
// simply unavailable", not as a failure to report to the user.
var ErrNotConfigured = errors.New("sideband: not configured")

// ErrDiscovery indicates a discovery file exists but is malformed or
// unusable.
var ErrDiscovery = errors.New("sideband: invalid discovery")

// ServerInfo identifies the sideband server in discovery and initialize.
type ServerInfo struct {
	Name    string `json:"name,omitempty"`
	Version string `json:"version,omitempty"`
}

// Discovery is the JSON schema of the sideband discovery file.
type Discovery struct {
	SchemaVersion   int        `json:"schemaVersion"`
	ProtocolVersion int        `json:"protocolVersion"`
	Server          ServerInfo `json:"server"`
	PID             int        `json:"pid"`
	StartedAt       int64      `json:"startedAt"`
	Transport       string     `json:"transport"`
	SocketPath      string     `json:"socketPath,omitempty"`
	Host            string     `json:"host,omitempty"`
	Port            int        `json:"port,omitempty"`
	Token           string     `json:"token"`
}

// Endpoint is the resolved sideband transport target.
type Endpoint struct {
	// Network is "unix" or "tcp".
	Network string
	// Address is the Unix socket path or TCP host:port.
	Address string
	// Token is the bearer token sent during initialize.
	Token string
	// Source records how the endpoint was resolved: "env-socket",
	// "env-discovery", "discovery" or "option".
	Source string
	// Discovery is non-nil when the endpoint came from a discovery file.
	Discovery *Discovery
}

// RuntimeDir returns the runtime directory used for default discovery paths:
// $XDG_RUNTIME_DIR when set, otherwise the system temp directory.
func RuntimeDir(getenv func(string) string) string {
	if dir := strings.TrimSpace(getenv("XDG_RUNTIME_DIR")); dir != "" {
		return dir
	}
	return os.TempDir()
}

// DefaultDiscoveryPath returns $XDG_RUNTIME_DIR/dsh-acp-completion-<uid>.json
// falling back to the system temp directory when XDG_RUNTIME_DIR is unset.
func DefaultDiscoveryPath(getenv func(string) string) string {
	return filepath.Join(RuntimeDir(getenv), "dsh-acp-completion-"+processUID()+".json")
}

// ResolveEndpoint resolves the sideband endpoint from Options, environment
// variables, and the discovery file, in that order of precedence.
func ResolveEndpoint(opts Options) (Endpoint, error) {
	return resolveEndpointWithEnv(opts, os.Getenv)
}

func resolveEndpointWithEnv(opts Options, getenv func(string) string) (Endpoint, error) {
	if opts.SocketPath != "" {
		return endpointFromDirect(opts.SocketPath, opts.Transport, opts.Token, getenv, "option")
	}
	if direct := strings.TrimSpace(getenv(EnvSocket)); direct != "" {
		return endpointFromDirect(direct, opts.Transport, opts.Token, getenv, "env-socket")
	}
	// A TCP transport can also be requested without a socket path via the
	// plugin's TCP port environment variable.
	if strings.EqualFold(strings.TrimSpace(getenv(EnvTransport)), "tcp") {
		if port := strings.TrimSpace(getenv(EnvTCPPort)); port != "" {
			if _, err := strconv.Atoi(port); err != nil {
				return Endpoint{}, fmt.Errorf("%w: invalid %s: %q", ErrDiscovery, EnvTCPPort, port)
			}
			address := net.JoinHostPort("127.0.0.1", port)
			return Endpoint{
				Network: "tcp",
				Address: address,
				Token:   firstNonEmpty(opts.Token, strings.TrimSpace(getenv(EnvToken))),
				Source:  "env-tcp",
			}, nil
		}
	}

	discoveryFile := strings.TrimSpace(opts.DiscoveryFile)
	source := "option"
	if discoveryFile == "" {
		discoveryFile = strings.TrimSpace(getenv(EnvDiscovery))
		if discoveryFile != "" {
			source = "env-discovery"
		}
	}
	if discoveryFile == "" {
		discoveryFile = DefaultDiscoveryPath(getenv)
		source = "discovery"
	}
	switch strings.ToLower(discoveryFile) {
	case "off", "false", "0", "no":
		return Endpoint{}, fmt.Errorf("%w: discovery disabled", ErrNotConfigured)
	}
	return endpointFromDiscoveryFile(discoveryFile, source)
}

func endpointFromDirect(socketPath, transport, tokenOverride string, getenv func(string) string, source string) (Endpoint, error) {
	if transport == "" {
		transport = strings.TrimSpace(getenv(EnvTransport))
	}
	network := "unix"
	if strings.EqualFold(transport, "tcp") {
		network = "tcp"
		socketPath = strings.TrimPrefix(socketPath, "tcp://")
		if !strings.Contains(socketPath, ":") {
			port := strings.TrimSpace(getenv(EnvTCPPort))
			if port == "" {
				return Endpoint{}, fmt.Errorf("%w: tcp socket %q has no port", ErrDiscovery, socketPath)
			}
			socketPath = net.JoinHostPort("127.0.0.1", port)
		}
		host, _, err := net.SplitHostPort(socketPath)
		if err != nil {
			return Endpoint{}, fmt.Errorf("%w: invalid tcp socket %q: %w", ErrDiscovery, socketPath, err)
		}
		if host == "" {
			host = "127.0.0.1"
			_, port, _ := net.SplitHostPort(socketPath)
			socketPath = net.JoinHostPort(host, port)
		}
		if !isLoopbackHost(host) {
			return Endpoint{}, fmt.Errorf("%w: tcp host %q is not loopback", ErrDiscovery, host)
		}
	}
	token := firstNonEmpty(tokenOverride, strings.TrimSpace(getenv(EnvToken)))
	return Endpoint{
		Network: network,
		Address: socketPath,
		Token:   token,
		Source:  source,
	}, nil
}

func endpointFromDiscoveryFile(path, source string) (Endpoint, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Endpoint{}, fmt.Errorf("%w: %w", ErrNotConfigured, err)
		}
		return Endpoint{}, fmt.Errorf("sideband: read discovery %q: %w", path, err)
	}
	var disc Discovery
	if err := json.Unmarshal(data, &disc); err != nil {
		return Endpoint{}, fmt.Errorf("%w: parse %q: %w", ErrDiscovery, path, err)
	}
	if disc.SchemaVersion != 0 && disc.SchemaVersion != DiscoverySchemaVersion {
		return Endpoint{}, fmt.Errorf("%w: unsupported schemaVersion %d", ErrDiscovery, disc.SchemaVersion)
	}
	if disc.ProtocolVersion != 0 && disc.ProtocolVersion != ProtocolVersion {
		return Endpoint{}, fmt.Errorf("%w: %w: discovery advertises protocol version %d", ErrDiscovery, ErrUnsupportedProtocol, disc.ProtocolVersion)
	}
	if strings.TrimSpace(disc.Token) == "" {
		return Endpoint{}, fmt.Errorf("%w: discovery %q has no token", ErrDiscovery, path)
	}
	ep := Endpoint{
		Token:     disc.Token,
		Source:    source,
		Discovery: &disc,
	}
	switch strings.ToLower(strings.TrimSpace(disc.Transport)) {
	case "unix":
		if strings.TrimSpace(disc.SocketPath) == "" {
			return Endpoint{}, fmt.Errorf("%w: discovery %q has no socketPath", ErrDiscovery, path)
		}
		ep.Network = "unix"
		ep.Address = disc.SocketPath
	case "tcp":
		host := strings.TrimSpace(disc.Host)
		if host == "" {
			host = "127.0.0.1"
		}
		if !isLoopbackHost(host) {
			return Endpoint{}, fmt.Errorf("%w: tcp host %q is not loopback", ErrDiscovery, host)
		}
		if disc.Port <= 0 || disc.Port > 65535 {
			return Endpoint{}, fmt.Errorf("%w: invalid tcp port %d", ErrDiscovery, disc.Port)
		}
		ep.Network = "tcp"
		ep.Address = net.JoinHostPort(host, strconv.Itoa(disc.Port))
	default:
		return Endpoint{}, fmt.Errorf("%w: unsupported transport %q", ErrDiscovery, disc.Transport)
	}
	return ep, nil
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
