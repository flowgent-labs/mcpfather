package engine

import (
	"fmt"
	"maps"

	"github.com/flowgent-labs/mcpfather/pkg/generator/mcpvirtual/pipeline"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

func containsStepKind(steps []pipeline.StepConfig, kind string) bool {
	for _, step := range steps {
		if step.Kind == kind || containsStepKind(step.Spec.Pipeline, kind) {
			return true
		}
	}
	return false
}

type localSchemaLoader struct{}

func (localSchemaLoader) Load(url string) (any, error) {
	return nil, fmt.Errorf("external schema reference is not supported: %s", url)
}

func compileInputSchema(schema map[string]any) (*jsonschema.Schema, error) {
	schema = maps.Clone(schema)
	if schema == nil {
		schema = make(map[string]any)
	}
	schema["additionalProperties"] = false
	compiler := jsonschema.NewCompiler()
	compiler.UseLoader(localSchemaLoader{})
	const resource = "https://mcpfather.invalid/tool-input.json"
	if err := compiler.AddResource(resource, schema); err != nil {
		return nil, err
	}
	return compiler.Compile(resource)
}
