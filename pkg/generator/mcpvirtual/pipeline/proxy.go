package pipeline

import (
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

func validateRelayHops(transport string, via []string, separator NamespaceSeparator) error {
	if len(via) > MaxRelayHops || len(via) != 0 && transport == "" {
		return fmt.Errorf("spec.via requires a Relay entry and supports at most %d additional hops", MaxRelayHops)
	}
	seen := map[string]bool{transport: true}
	for _, hop := range via {
		if !separator.ValidNamespace(hop) || seen[hop] {
			return fmt.Errorf("spec.via must contain distinct fixed upstream names")
		}
		seen[hop] = true
	}
	return nil
}

// ProxyLimits validates a proxy step's fixed route and returns its effective limits.
func (s StepSpec) ProxyLimits(separator NamespaceSeparator) (time.Duration, int64, error) {
	if !separator.ValidNamespace(s.Upstream) {
		return 0, 0, fmt.Errorf("proxy spec.upstream must be a fixed upstream name")
	}
	if s.Relay != "" && s.Transport != "" {
		return 0, 0, fmt.Errorf("proxy spec.relay cannot be combined with legacy spec.transport")
	}
	relay := s.RelayBackend()
	if relay != "" && !separator.ValidNamespace(relay) {
		return 0, 0, fmt.Errorf("proxy spec.relay must be a fixed backend name")
	}
	if err := validateRelayHops(relay, s.Via, separator); err != nil {
		return 0, 0, err
	}
	if !proxyToolName.MatchString(s.Tool) {
		return 0, 0, fmt.Errorf("proxy spec.tool must be a fixed MCP tool name")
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
