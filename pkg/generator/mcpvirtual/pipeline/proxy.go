package pipeline

import (
	"cmp"
	"context"
	"fmt"
	"regexp"
	"time"
)

const (
	ProxyToolNamePattern               = `^[A-Za-z0-9_.-]{1,128}$`
	ProxyDefaultTimeout                = "30s"
	ProxyDefaultMaxResponseBytes int64 = 1 << 20
	MaxRelayHops                       = 4
)

var proxyToolName = regexp.MustCompile(ProxyToolNamePattern)

func (s StepSpec) ProxyBackend() string {
	return cmp.Or(s.Backend, s.Upstream)
}

func (s StepSpec) ProxyTool(fallback string) (string, error) {
	tool := cmp.Or(s.Tool, fallback)
	if !proxyToolName.MatchString(tool) {
		return "", fmt.Errorf("proxy tool names must match %s", ProxyToolNamePattern)
	}
	return tool, nil
}

func (s StepSpec) RelayBackend() string {
	if s.Relay != "" {
		return s.Relay
	}
	return s.Transport
}

// ProxyClient executes MCP tool calls on configured upstreams.
type ProxyClient interface {
	ValidateProxyUpstream(upstream, transport string, via []string) error
	CallUpstreamTool(ctx context.Context, upstream, transport, tool string, via []string, args map[string]any, maxResponseBytes int64) (map[string]any, error)
}

// ValidateRelayHops checks configured namespace prefixes for a multi-hop Relay route.
func ValidateRelayHops(transport string, via []string, separator NamespaceSeparator) error {
	if len(via) > MaxRelayHops || len(via) != 0 && transport == "" {
		return fmt.Errorf("via requires a Relay entry and supports at most %d additional hops", MaxRelayHops)
	}
	seen := map[string]bool{transport: true}
	for _, hop := range via {
		if !separator.ValidNamespace(hop) || seen[hop] {
			return fmt.Errorf("via must contain distinct fixed backend names")
		}
		seen[hop] = true
	}
	return nil
}

// ProxyLimits validates a proxy step's fixed route and returns its effective limits.
func (s StepSpec) ProxyLimits(separator NamespaceSeparator) (time.Duration, int64, error) {
	if !separator.ValidNamespace(s.ProxyBackend()) {
		return 0, 0, fmt.Errorf("proxy spec.backend must be a fixed backend name")
	}
	if s.Backend != "" && (s.Upstream != "" || s.Relay != "" || s.Transport != "" || len(s.Via) != 0) {
		return 0, 0, fmt.Errorf("proxy spec.backend cannot be combined with legacy upstream, relay, transport or via")
	}
	if s.Relay != "" && s.Transport != "" {
		return 0, 0, fmt.Errorf("proxy spec.relay cannot be combined with legacy spec.transport")
	}
	relay := s.RelayBackend()
	if relay != "" && !separator.ValidNamespace(relay) {
		return 0, 0, fmt.Errorf("proxy spec.relay must be a fixed backend name")
	}
	if err := ValidateRelayHops(relay, s.Via, separator); err != nil {
		return 0, 0, err
	}
	if s.Tool != "" || s.Backend == "" {
		if _, err := s.ProxyTool(""); err != nil {
			return 0, 0, err
		}
	}
	timeout := s.Timeout
	if timeout == "" {
		timeout = ProxyDefaultTimeout
	}
	duration, err := time.ParseDuration(timeout)
	if err != nil || duration <= 0 {
		return 0, 0, fmt.Errorf("proxy spec.timeout must be a positive duration")
	}
	maxBytes := ProxyDefaultMaxResponseBytes
	if s.MaxResponseBytes != nil {
		maxBytes = *s.MaxResponseBytes
	}
	if maxBytes <= 0 {
		return 0, 0, fmt.Errorf("proxy spec.max_response_bytes must be positive")
	}
	return duration, maxBytes, nil
}
