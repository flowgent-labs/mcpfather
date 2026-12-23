package engine

import (
	"fmt"
	"slices"
	"sync"

	"github.com/flowgent-labs/mcpfather/pkg/generator/mcpvirtual/pipeline"
)

func (e *Executor) commandTransport(spec *pipeline.CommandSpec) (pipeline.CommandTransport, error) {
	if spec == nil {
		return registeredCommandTransport(), nil
	}
	relay := spec.Transport
	if relay == "" {
		relay = spec.Upstream
	}
	if relay == "" {
		return registeredCommandTransport(), nil
	}
	resolver, ok := e.httpClient.(pipeline.CommandTransportResolver)
	if !ok {
		return nil, fmt.Errorf("command relay %q requires a named upstream client", relay)
	}
	return resolver.CommandTransport(relay)
}

func resolveCommandTargets(steps []pipeline.StepConfig, client pipeline.HTTPClient) ([]pipeline.StepConfig, error) {
	resolved := slices.Clone(steps)
	for i := range resolved {
		step := &resolved[i]
		if step.Kind == "foreach" {
			nested, err := resolveCommandTargets(step.Spec.Pipeline, client)
			if err != nil {
				return nil, err
			}
			step.Spec.Pipeline = nested
		}
		if step.Kind != "command" || step.Spec.Command == nil || step.Spec.Command.Target == "" {
			continue
		}
		resolver, ok := client.(pipeline.CommandTargetResolver)
		if !ok {
			return nil, fmt.Errorf("step %q: command target requires a backend resolver", step.ID)
		}
		spec, err := resolver.ResolveCommandTarget(*step.Spec.Command)
		if err != nil {
			return nil, fmt.Errorf("step %q: %w", step.ID, err)
		}
		step.Spec.Command = &spec
	}
	return resolved, nil
}

var commandTransport struct {
	sync.RWMutex
	value pipeline.CommandTransport
}

// RegisterCommandTransport sets the process-wide JSON-RPC command transport.
// Call it during server startup. Passing nil clears the registration.
func RegisterCommandTransport(transport pipeline.CommandTransport) {
	commandTransport.Lock()
	defer commandTransport.Unlock()
	commandTransport.value = transport
}

func registeredCommandTransport() pipeline.CommandTransport {
	commandTransport.RLock()
	defer commandTransport.RUnlock()
	return commandTransport.value
}
