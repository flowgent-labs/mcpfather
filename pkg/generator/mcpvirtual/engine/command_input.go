package engine

import (
	"fmt"
	"maps"

	"github.com/flowgent-labs/mcpfather/pkg/generator/mcpvirtual/pipeline"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

func containsCommand(steps []pipeline.StepConfig) bool {
	for _, step := range steps {
		if step.Kind == "command" || containsCommand(step.Spec.Pipeline) {
			return true
		}
	}
	return false
}

type commandSchemaLoader struct{}

func (commandSchemaLoader) Load(url string) (any, error) {
	return nil, fmt.Errorf("external schema reference is not supported: %s", url)
}

func compileCommandInputSchema(schema map[string]any) (*jsonschema.Schema, error) {
	schema = maps.Clone(schema)
	if schema == nil {
		schema = make(map[string]any)
	}
	schema["additionalProperties"] = false
	compiler := jsonschema.NewCompiler()
	compiler.UseLoader(commandSchemaLoader{})
	const resource = "https://mcpfather.invalid/command-input.json"
	if err := compiler.AddResource(resource, schema); err != nil {
		return nil, err
	}
	return compiler.Compile(resource)
}
