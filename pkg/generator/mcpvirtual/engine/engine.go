package engine

import (
	"context"
	"fmt"
	"maps"

	"github.com/flowgent-labs/mcpfather/pkg/generator/mcpvirtual/config"
	"github.com/flowgent-labs/mcpfather/pkg/generator/mcpvirtual/pipeline"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

// ToolRegistry provides access to native MCP tools for the virtual tool engine.
type ToolRegistry = pipeline.ToolRegistry

// VirtualToolEntry pairs a tool name/schema with its handler.
type VirtualToolEntry = pipeline.VirtualToolEntry

// Engine manages virtual tools.
type Engine struct {
	config     *config.Config
	registry   ToolRegistry
	httpClient pipeline.HTTPClient
}

// New creates a new Engine from a config path and tool registry.
func New(configPath string, registry ToolRegistry, httpClient pipeline.HTTPClient) (*Engine, error) {
	cfg, err := config.LoadConfig(configPath)
	if err != nil {
		return nil, fmt.Errorf("failed to load virtual tool config: %w", err)
	}
	return &Engine{config: cfg, registry: registry, httpClient: httpClient}, nil
}

// NewFromConfig creates a new Engine from an already-loaded config.
func NewFromConfig(cfg *config.Config, registry ToolRegistry, httpClient pipeline.HTTPClient) (*Engine, error) {
	return &Engine{config: cfg, registry: registry, httpClient: httpClient}, nil
}

// Tools returns all virtual tool entries for registration with an MCP server.
func (e *Engine) Tools() ([]VirtualToolEntry, error) {
	if e.config == nil {
		return nil, nil
	}
	separator, err := pipeline.ParseNamespaceSeparator(e.config.Routing.EffectiveNamespaceSeparator(e.config.Settings, e.config.NamespaceSeparator))
	if err != nil {
		return nil, err
	}
	if len(e.config.VirtualTools) == 0 {
		return nil, nil
	}

	var entries []VirtualToolEntry
	names := make(map[string]bool)
	for _, at := range e.config.VirtualTools {
		if at.Enabled != nil && !*at.Enabled {
			continue
		}
		entry, err := e.buildTool(at, separator)
		if err != nil {
			return nil, fmt.Errorf("virtual tool %q: %w", at.Name, err)
		}
		if names[entry.Name] {
			return nil, fmt.Errorf("duplicate virtual tool name %q", entry.Name)
		}
		names[entry.Name] = true
		entries = append(entries, entry)
	}
	return entries, nil
}

func (e *Engine) buildTool(at config.VirtualToolConfig, separator pipeline.NamespaceSeparator) (VirtualToolEntry, error) {
	if at.Namespace != "" {
		if err := separator.ValidateNamespace(at.Namespace); err != nil {
			return VirtualToolEntry{}, err
		}
	}
	steps, err := resolveCommandBackends(at.Pipeline, e.httpClient)
	if err != nil {
		return VirtualToolEntry{}, err
	}
	at.Pipeline = steps
	if err := pipeline.ValidateWithNamespaceSeparator(at.Pipeline, separator); err != nil {
		return VirtualToolEntry{}, fmt.Errorf("pipeline validation: %w", err)
	}
	if err := pipeline.ValidateReferences(at.Pipeline); err != nil {
		return VirtualToolEntry{}, fmt.Errorf("reference validation: %w", err)
	}
	if validator, ok := e.httpClient.(pipeline.HTTPMiddlewareValidator); ok {
		if err := pipeline.ValidateHTTPMiddleware(at.Pipeline, validator); err != nil {
			return VirtualToolEntry{}, fmt.Errorf("HTTP middleware validation: %w", err)
		}
	}

	var inputKind string
	switch {
	case containsStepKind(at.Pipeline, "proxy"):
		inputKind = "proxy"
		if at.InputSchema["type"] != "object" {
			return VirtualToolEntry{}, fmt.Errorf("proxy input_schema must declare type: object")
		}
		at.InputSchema = maps.Clone(at.InputSchema)
		at.InputSchema["additionalProperties"] = false
		client, ok := e.httpClient.(pipeline.ProxyClient)
		if !ok {
			return VirtualToolEntry{}, fmt.Errorf("proxy step requires an upstream MCP client")
		}
		if err := validateProxyUpstreams(at.Pipeline, client, at.Name); err != nil {
			return VirtualToolEntry{}, err
		}
	case containsStepKind(at.Pipeline, "command"):
		inputKind = "command"
	}
	var inputValidator *jsonschema.Schema
	if inputKind != "" {
		var err error
		inputValidator, err = compileInputSchema(at.InputSchema)
		if err != nil {
			return VirtualToolEntry{}, fmt.Errorf("%s input_schema: %w", inputKind, err)
		}
	}
	handler := e.buildHandler(at, inputValidator, inputKind, separator)

	return VirtualToolEntry{
		Name:        separator.Qualify(at.Namespace, at.Name),
		Description: at.Description,
		InputSchema: at.InputSchema,
		Annotations: at.Annotations,
		Handler:     handler,
	}, nil
}

func (e *Engine) buildHandler(at config.VirtualToolConfig, inputValidator *jsonschema.Schema, inputKind string, separator pipeline.NamespaceSeparator) func(ctx context.Context, args map[string]interface{}) (*pipeline.CallToolResult, error) {
	return func(ctx context.Context, args map[string]interface{}) (*pipeline.CallToolResult, error) {
		if args == nil {
			args = make(map[string]interface{})
		}
		applyDefaults(at.InputSchema, args)
		if inputValidator != nil {
			if err := inputValidator.Validate(args); err != nil {
				return nil, fmt.Errorf("%s input_schema: %w", inputKind, err)
			}
		}
		executor := NewExecutor(e.registry, e.httpClient)
		ctx = pipeline.WithNamespaceSeparator(ctx, separator)
		return executor.Execute(pipeline.WithVirtualToolName(ctx, at.Name), at.Pipeline, args)
	}
}

func validateProxyUpstreams(steps []pipeline.StepConfig, client pipeline.ProxyClient, name string) error {
	for _, step := range steps {
		switch step.Kind {
		case "proxy":
			if _, err := step.Spec.ProxyTool(name); err != nil {
				return fmt.Errorf("Step %q: %w", step.ID, err)
			}
			if err := client.ValidateProxyUpstream(step.Spec.ProxyBackend(), step.Spec.RelayBackend(), step.Spec.Via); err != nil {
				return fmt.Errorf("Step %q: %w", step.ID, err)
			}
		case "foreach":
			if err := validateProxyUpstreams(step.Spec.Pipeline, client, name); err != nil {
				return err
			}
		}
	}
	return nil
}

// applyDefaults merges default values from JSON Schema properties into args.
// Only keys that are missing from args are set (provided values take precedence).
func applyDefaults(schema map[string]interface{}, args map[string]interface{}) {
	props, ok := schema["properties"]
	if !ok {
		return
	}
	propsMap, ok := props.(map[string]interface{})
	if !ok {
		return
	}
	for key, propRaw := range propsMap {
		if _, exists := args[key]; exists {
			continue
		}
		prop, ok := propRaw.(map[string]interface{})
		if !ok {
			continue
		}
		if defaultVal, ok := prop["default"]; ok {
			args[key] = defaultVal
		}
	}
}
