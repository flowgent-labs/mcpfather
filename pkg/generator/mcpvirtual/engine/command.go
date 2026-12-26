package engine

import (
	"fmt"
	"slices"

	"github.com/flowgent-labs/mcpfather/pkg/generator/mcpvirtual/pipeline"
)

func (e *Executor) commandTransport(spec *pipeline.CommandSpec) (pipeline.CommandTransport, error) {
	if spec == nil {
		return nil, nil
	}
	relay := spec.RelayName()
	if relay == "" {
		return nil, nil
	}
	resolver, ok := e.httpClient.(pipeline.CommandTransportResolver)
	if !ok {
		return nil, fmt.Errorf("command relay %q requires a named upstream client", relay)
	}
	return resolver.CommandTransport(relay)
}

func resolveCommandBackends(steps []pipeline.StepConfig, client pipeline.HTTPClient) ([]pipeline.StepConfig, error) {
	resolved := slices.Clone(steps)
	for i := range resolved {
		step := &resolved[i]
		if step.Kind == "foreach" {
			nested, err := resolveCommandBackends(step.Spec.Pipeline, client)
			if err != nil {
				return nil, err
			}
			step.Spec.Pipeline = nested
		}
		if step.Kind != "command" || step.Spec.Command == nil || step.Spec.Command.Backend == "" {
			continue
		}
		resolver, ok := client.(pipeline.CommandBackendResolver)
		if !ok {
			return nil, fmt.Errorf("step %q: command backend requires a backend resolver", step.ID)
		}
		spec, err := resolver.ResolveCommandBackend(*step.Spec.Command)
		if err != nil {
			return nil, fmt.Errorf("step %q: %w", step.ID, err)
		}
		step.Spec.Command = &spec
	}
	return resolved, nil
}
