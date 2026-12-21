package engine

import (
	"context"
	"fmt"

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
	if e.config == nil || len(e.config.VirtualTools) == 0 {
		return nil, nil
	}

	var entries []VirtualToolEntry
	for _, at := range e.config.VirtualTools {
		if at.Enabled != nil && !*at.Enabled {
			continue
		}
		entry, err := e.buildTool(at)
		if err != nil {
			return nil, fmt.Errorf("virtual tool %q: %w", at.Name, err)
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

func (e *Engine) buildTool(at config.VirtualToolConfig) (VirtualToolEntry, error) {
	if err := pipeline.Validate(at.Pipeline); err != nil {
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

	var inputValidator *jsonschema.Schema
	if containsCommand(at.Pipeline) {
		var err error
		inputValidator, err = compileCommandInputSchema(at.InputSchema)
		if err != nil {
			return VirtualToolEntry{}, fmt.Errorf("command input_schema: %w", err)
		}
	}
	handler := e.buildHandler(at, inputValidator)

	return VirtualToolEntry{
		Name:        at.Name,
		Description: at.Description,
		InputSchema: at.InputSchema,
		Annotations: at.Annotations,
		Handler:     handler,
	}, nil
}

func (e *Engine) buildHandler(at config.VirtualToolConfig, inputValidator *jsonschema.Schema) func(ctx context.Context, args map[string]interface{}) (*pipeline.CallToolResult, error) {
	return func(ctx context.Context, args map[string]interface{}) (*pipeline.CallToolResult, error) {
		if args == nil {
			args = make(map[string]interface{})
		}
		applyDefaults(at.InputSchema, args)
		if inputValidator != nil {
			if err := inputValidator.Validate(args); err != nil {
				return nil, fmt.Errorf("command input_schema: %w", err)
			}
		}
		executor := NewExecutor(e.registry, e.httpClient)
		return executor.Execute(ctx, at.Pipeline, args)
	}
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
