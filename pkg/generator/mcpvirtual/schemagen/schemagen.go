// Package schemagen generates a JSON Schema (draft 2020-12) from Go struct
// types via reflection. It is designed to be embedded in generated MCP server
// projects so that `make gen-dsl-schema` can reflect over the project's own
// config types — no hardcoded type information required.
//
// Usage:
//
//	schema := schemagen.Generate(schemagen.Config{
//	    Types: []reflect.Type{
//	        reflect.TypeOf(helpers.Config{}),
//	        reflect.TypeOf(config.VirtualToolConfig{}),
//	    },
//	    SchemaTitle:  "MCPServerConfig",
//	    StepKinds:    pipeline.StepKinds,
//	    Renames:      map[string]string{"VirtualToolConfig": "VirtualTool", "StepConfig": "Step"},
//	    ExtraRootProps: map[string]Schema{
//	        "virtualTools": {...},
//	    },
//	})
//
// When a new config struct is added (e.g., a new sub-config in config.go),
// the engine discovers it automatically via its parent type's field.
// No manual wiring is needed beyond the initial Type list.
package schemagen

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"

	"github.com/flowgent-labs/mcpfather/pkg/generator/mcpvirtual/pipeline"
)

// Schema is a JSON Schema document represented as a generic map.
type Schema map[string]interface{}

// Config controls schema generation.
type Config struct {
	// Types are the root types to walk. The engine recursively discovers
	// all nested struct types and registers them as $def entries.
	// The first type's fields become the root schema properties.
	Types []reflect.Type

	// SchemaTitle is the top-level schema "title" field.
	SchemaTitle string

	// SchemaID is the top-level schema "$id" field.
	SchemaID string

	// SchemaDescription is the top-level schema "description" field.
	SchemaDescription string

	// ExtraRootProps are additional properties added to the root schema
	// beyond those discovered from the first Type.
	ExtraRootProps map[string]Schema

	// Renames maps Go type names to their desired $def key names.
	// e.g. {"VirtualToolConfig": "VirtualTool", "StepConfig": "Step"}
	Renames map[string]string

	// StepKinds defines the pipeline step kinds and their spec field mappings.
	// Usually set to pipeline.StepKinds.
	StepKinds []pipeline.StepKindDef
}

// Generate builds a complete JSON Schema from the given Config.
func Generate(cfg Config) Schema {
	defs := Schema{}

	// Walk all root types and register $def entries recursively.
	for _, t := range cfg.Types {
		structToDef(t, defs, cfg.Renames)
	}

	// Apply renames.
	for from, to := range cfg.Renames {
		if s, ok := defs[from]; ok {
			delete(defs, from)
			defs[to] = s
		}
	}

	// Build root properties from the first type.
	rootType := cfg.Types[0]
	rootProps := Schema{}
	rootType = derefType(rootType)
	for i := 0; i < rootType.NumField(); i++ {
		f := rootType.Field(i)
		if !f.IsExported() {
			continue
		}
		name, _ := parseYAMLTag(f.Tag.Get("yaml"))
		if name == "" || name == "-" {
			continue
		}
		rootProps[name] = typeToSchema(f.Type, defs, cfg.Renames)
		if hasTagOption(f, "schema", "deprecated") {
			rootProps[name].(Schema)["deprecated"] = true
		}
	}

	// Add extra root properties (e.g. virtualTools).
	for k, v := range cfg.ExtraRootProps {
		rootProps[k] = v
	}
	if _, hasNamespaceSeparator := rootProps["namespace_separator"]; hasNamespaceSeparator {
		rootProps["namespace_separator"] = namespaceSeparatorSchema(true)
	}

	return Schema{
		"$schema":              "https://json-schema.org/draft/2020-12/schema",
		"$id":                  cfg.SchemaID,
		"title":                cfg.SchemaTitle,
		"description":          cfg.SchemaDescription,
		"type":                 "object",
		"properties":           rootProps,
		"additionalProperties": true,
		"$defs":                defs,
	}
}

// Encode marshals the schema to indented JSON.
func Encode(cfg Config) ([]byte, error) {
	s := Generate(cfg)
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("failed to marshal schema: %w", err)
	}
	return b, nil
}

// ---- reflection engine ----

func structToDef(t reflect.Type, defs Schema, renames map[string]string) Schema {
	name := goTypeName(t)
	if renamed, ok := renames[name]; ok {
		name = renamed
	}
	if _, ok := defs[name]; ok {
		return ref("#/$defs/" + name)
	}
	defs[name] = nil // placeholder to break cycles

	t = derefType(t)

	// StepConfig receives special handling for kind-conditional spec schemas.
	if t.Name() == "StepConfig" {
		schema := buildStepSchema(defs, renames)
		// Re-key under the (possibly renamed) name.
		delete(defs, name)
		defs[name] = schema
		return ref("#/$defs/" + name)
	}

	// StepSpec is handled via per-kind schemas; register a placeholder and
	// return a ref to the first kind spec (the step "spec" field is resolved
	// by kind conditionals).
	if t.Name() == "StepSpec" {
		delete(defs, name) // remove placeholder, per-kind specs replace it
		return Schema{}    // empty schema for now — kind conditional fills it in
	}

	props := Schema{}
	var required []string

	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		yamlTag := f.Tag.Get("yaml")
		propName, _ := parseYAMLTag(yamlTag)
		if propName == "" || propName == "-" {
			continue
		}
		property := typeToSchema(f.Type, defs, renames)
		if propName == "namespace_separator" {
			property = namespaceSeparatorSchema(t.Name() != "RoutingConfig")
		}
		if hasTagOption(f, "schema", "deprecated") {
			property["deprecated"] = true
		}
		props[propName] = property

		if hasTagOption(f, "schema", "required") {
			required = append(required, propName)
		}
	}

	schema := Schema{
		"type":                 "object",
		"properties":           props,
		"additionalProperties": false,
	}
	if len(required) > 0 {
		schema["required"] = strSliceToIface(required)
	}
	if t.Name() == "UpstreamEntryConfig" {
		addBackendConstraints(schema, props)
	}

	defs[name] = schema
	return ref("#/$defs/" + name)
}

func addBackendConstraints(schema, props Schema) {
	props["kind"] = Schema{"type": "string", "enum": []string{"upstream", "relay", "command"}}
	props["transport"] = Schema{
		"type": "string", "pattern": pipeline.NamedUpstreamPattern,
		"description": "local or the name of a kind: relay backend.",
	}
	kindIs := func(kind string) Schema {
		return Schema{"required": []string{"kind"}, "properties": Schema{"kind": Schema{"const": kind}}}
	}
	hasEndpoint := Schema{"anyOf": []Schema{{"required": []string{"endpoint"}}, {"required": []string{"url"}}}}
	noPermissions := Schema{"not": Schema{"required": []string{"permissions"}}}
	noTransport := Schema{"not": Schema{"required": []string{"transport"}}}
	noLocalCredentials := Schema{"not": Schema{"anyOf": []Schema{
		{"required": []string{"auth"}}, {"required": []string{"tls"}},
	}}}
	schema["allOf"] = []Schema{
		{"if": kindIs("relay"), "then": Schema{"allOf": []Schema{hasEndpoint, noPermissions, noTransport}}},
		{"if": kindIs("upstream"), "then": Schema{"allOf": []Schema{hasEndpoint, noPermissions}}},
		{"if": kindIs("command"), "then": Schema{
			"required": []string{"transport"},
			"if":       Schema{"properties": Schema{"transport": Schema{"const": "local"}}},
			"then":     Schema{"allOf": []Schema{noLocalCredentials, {"not": hasEndpoint}}},
		}},
	}
}

func namespaceSeparatorSchema(legacy bool) Schema {
	schema := Schema{"type": "string", "enum": []string{"__", "_"}}
	if legacy {
		schema["deprecated"] = true
	} else {
		schema["default"] = string(pipeline.DefaultNamespaceSeparator)
	}
	return schema
}

func typeToSchema(t reflect.Type, defs Schema, renames map[string]string) Schema {
	t = derefType(t)

	switch t.Kind() {
	case reflect.String:
		return Schema{"type": "string"}
	case reflect.Bool:
		return Schema{"type": "boolean"}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return Schema{"type": "integer"}
	case reflect.Float32, reflect.Float64:
		return Schema{"type": "number"}
	case reflect.Slice, reflect.Array:
		return Schema{"type": "array", "items": typeToSchema(t.Elem(), defs, renames)}
	case reflect.Map:
		return Schema{
			"type":                 "object",
			"additionalProperties": typeToSchema(t.Elem(), defs, renames),
		}
	case reflect.Struct:
		return structToDef(t, defs, renames)
	case reflect.Interface:
		return Schema{}
	default:
		return Schema{}
	}
}

// ---- step schema with kind conditionals ----

func buildStepSchema(defs Schema, renames map[string]string) Schema {
	// Ensure RequireConfig is registered as a $def before we reference it.
	structToDef(reflect.TypeOf(pipeline.RequireConfig{}), defs, renames)

	stepKindNames := make([]string, len(pipeline.StepKinds))
	for i, k := range pipeline.StepKinds {
		stepKindNames[i] = k.Name
	}

	// Build per-kind spec schemas from StepSpec via reflection.
	specType := derefType(reflect.TypeOf(pipeline.StepSpec{}))
	for _, sk := range pipeline.StepKinds {
		defs[sk.DefName] = buildKindSpec(specType, sk, defs, renames)
	}

	return Schema{
		"type":     "object",
		"required": []string{"id", "kind", "spec"},
		"properties": Schema{
			"id":      Schema{"type": "string"},
			"kind":    Schema{"type": "string", "enum": strSliceToIface(stepKindNames)},
			"require": ref(renameRef("RequireConfig", renames)),
			"spec":    Schema{},
		},
		"additionalProperties": false,
		"allOf":                buildKindConditionals(stepKindNames, renames),
	}
}

func buildKindSpec(specType reflect.Type, sk pipeline.StepKindDef, defs Schema, renames map[string]string) Schema {
	if sk.Name == "command" {
		specType = reflect.TypeOf(pipeline.CommandSpec{})
	}
	fieldSet := make(map[string]bool, len(sk.Fields))
	for _, f := range sk.Fields {
		fieldSet[f] = true
	}

	props := Schema{}
	for i := 0; i < specType.NumField(); i++ {
		f := specType.Field(i)
		if !f.IsExported() {
			continue
		}
		propName, _ := parseYAMLTag(f.Tag.Get("yaml"))
		if !fieldSet[propName] {
			continue
		}
		if propName == "pipeline" {
			// Recursive reference — use direct ref to avoid re-registering StepConfig.
			props[propName] = Schema{
				"type":     "array",
				"minItems": 1,
				"items":    ref(renameRef("Step", renames)),
			}
			continue
		}
		props[propName] = typeToSchema(f.Type, defs, renames)
	}

	schema := Schema{
		"type":                 "object",
		"properties":           props,
		"additionalProperties": false,
	}
	if sk.Description != "" {
		schema["description"] = sk.Description
	}
	if len(sk.Required) > 0 {
		schema["required"] = strSliceToIface(sk.Required)
	}
	switch sk.Name {
	case "command":
		addRelayHopConstraints(schema, props)
		addCommandConstraints(schema, defs, renames)
	case "http":
		props["backend"] = Schema{"type": "string", "pattern": pipeline.NamedUpstreamPattern}
	case "proxy":
		props["backend"] = Schema{"type": "string", "pattern": pipeline.NamedUpstreamPattern}
		props["upstream"] = Schema{"type": "string", "pattern": pipeline.NamedUpstreamPattern, "deprecated": true}
		addRelayHopConstraints(schema, props)
		props["relay"] = Schema{"type": "string", "pattern": pipeline.NamedUpstreamPattern}
		for _, key := range []string{"relay", "transport", "via"} {
			props[key].(Schema)["deprecated"] = true
		}
		delete(schema, "dependentRequired")
		schema["oneOf"] = []Schema{
			{"required": []string{"backend"}, "not": Schema{"anyOf": []Schema{
				{"required": []string{"upstream"}}, {"required": []string{"relay"}}, {"required": []string{"transport"}}, {"required": []string{"via"}},
			}}},
			{"required": []string{"upstream", "tool"}, "not": Schema{"anyOf": []Schema{
				{"required": []string{"backend"}}, {"required": []string{"relay", "transport"}},
			}}, "if": Schema{"required": []string{"via"}}, "then": Schema{"anyOf": []Schema{
				{"required": []string{"relay"}}, {"required": []string{"transport"}},
			}}},
		}
		props["tool"] = Schema{"type": "string", "pattern": pipeline.ProxyToolNamePattern}
		props["timeout"] = Schema{"type": "string", "minLength": 1, "default": pipeline.ProxyDefaultTimeout}
		props["max_response_bytes"] = Schema{"type": "integer", "minimum": 1, "default": pipeline.ProxyDefaultMaxResponseBytes}
	}
	return schema
}

func addRelayHopConstraints(schema, props Schema) {
	name := Schema{"type": "string", "pattern": pipeline.NamedUpstreamPattern}
	props["transport"] = name
	props["via"] = Schema{"type": "array", "items": name, "maxItems": pipeline.MaxRelayHops, "uniqueItems": true}
	schema["dependentRequired"] = Schema{"via": []string{"transport"}}
}

func addCommandConstraints(schema, defs Schema, renames map[string]string) {
	props := schema["properties"].(Schema)
	props["shell"] = Schema{"type": "string", "enum": []string{"bash", "powershell", "cmd"}, "default": "bash"}
	props["upstream"] = Schema{"type": "string", "pattern": pipeline.CommandUpstreamPattern}
	props["backend"] = Schema{"type": "string", "pattern": pipeline.CommandUpstreamPattern, "description": "Named command backend."}
	props["target"] = Schema{"type": "string", "deprecated": true, "description": "Legacy alias for backend."}
	props["parse"] = Schema{"type": "string", "enum": []string{"json", "text"}, "default": "text"}
	props["command"] = Schema{"type": "string", "pattern": `^[^$]+$`, "minLength": 1}
	props["args"] = Schema{
		"type":        "array",
		"description": "Literal argv with static flags and subcommands; templates may supply values only. Runtime validates 4096 bytes per argument and 16384 bytes total without rewriting values.",
		"items":       Schema{"type": "string", "maxLength": pipeline.CommandArgMaxBytes, "pattern": `^[^\x00-\x1f]*$`},
	}
	props["timeout"] = Schema{"type": "string", "default": "60s", "minLength": 1}
	props["stdin_base64"] = Schema{"type": "string", "maxLength": pipeline.CommandStdinMaxEncodedBytes, "description": "Single-line Base64 input or a scalar template resolving to it. Decoded stdin is limited to 64 KiB and passed directly to the executable."}
	props["output_mode"] = Schema{"type": "string", "enum": []string{"inline", "file"}}
	name := "CommandOutput"
	if renamed, ok := renames[name]; ok {
		name = renamed
	}
	output := defs[name].(Schema)
	fields := output["properties"].(Schema)
	fields["mode"] = Schema{"type": "string", "enum": []string{"inline", "file"}, "default": "inline"}
	fields["stream"] = Schema{"type": "string", "const": "stdout"}
	fields["path"] = Schema{"type": "string", "minLength": 1}
	fields["workdir"] = Schema{"type": "string", "minLength": 1}
	fields["max_bytes"] = Schema{"type": "integer", "minimum": 1, "default": pipeline.CommandFileMaxBytes}
	output["if"] = Schema{"required": []string{"mode"}, "properties": Schema{"mode": Schema{"const": "file"}}}
	output["then"] = Schema{
		"if":   Schema{"required": []string{"workdir"}},
		"then": Schema{"required": []string{"path"}},
	}
	output["else"] = Schema{"not": Schema{"anyOf": []Schema{
		{"required": []string{"filename"}}, {"required": []string{"stream"}},
	}}}
	schema["not"] = Schema{"required": []string{"output_mode", "output"}}
	hasBackend := Schema{"anyOf": []Schema{{"required": []string{"backend"}}, {"required": []string{"target"}}}}
	schema["if"] = Schema{"not": Schema{"anyOf": []Schema{
		hasBackend,
		{"required": []string{"upstream"}},
		{"required": []string{"transport"}},
	}}}
	schema["dependentRequired"] = Schema{}
	schema["allOf"] = []Schema{
		{"not": Schema{"required": []string{"backend", "target"}}},
		{"if": Schema{"required": []string{"via"}}, "then": Schema{"anyOf": []Schema{{"required": []string{"transport"}}, hasBackend}}},
		{"if": hasBackend, "then": Schema{"not": Schema{"anyOf": []Schema{{"required": []string{"upstream"}}, {"required": []string{"transport"}}}}}},
	}
	schema["then"] = Schema{
		"not": Schema{"anyOf": []Schema{
			{"required": []string{"output_mode"}, "properties": Schema{"output_mode": Schema{"const": "file"}}},
		}},
		"properties": Schema{"output": Schema{
			"if":   output["if"],
			"then": Schema{"required": []string{"workdir"}, "not": Schema{"required": []string{"stream"}}},
		}},
	}
}

func buildKindConditionals(kinds []string, renames map[string]string) []Schema {
	var rules []Schema
	for _, k := range pipeline.StepKinds {
		rules = append(rules, Schema{
			"if":   Schema{"properties": Schema{"kind": Schema{"const": k.Name}}},
			"then": Schema{"properties": Schema{"spec": Schema{"$ref": "#/$defs/" + k.DefName}}},
		})
	}
	return rules
}

// ---- helpers ----

func ref(path string) Schema {
	return Schema{"$ref": path}
}

func renameRef(name string, renames map[string]string) string {
	if to, ok := renames[name]; ok {
		return "#/$defs/" + to
	}
	return "#/$defs/" + name
}

func goTypeName(t reflect.Type) string {
	return derefType(t).Name()
}

func derefType(t reflect.Type) reflect.Type {
	for t.Kind() == reflect.Ptr {
		t = t.Elem()
	}
	return t
}

func parseYAMLTag(tag string) (name string, omitempty bool) {
	if tag == "" {
		return "", false
	}
	parts := strings.Split(tag, ",")
	name = parts[0]
	for _, p := range parts[1:] {
		if strings.TrimSpace(p) == "omitempty" {
			omitempty = true
			break
		}
	}
	return name, omitempty
}

func hasTagOption(f reflect.StructField, tagKey, value string) bool {
	tag := f.Tag.Get(tagKey)
	if tag == "" {
		return false
	}
	for _, p := range strings.Split(tag, ",") {
		if strings.TrimSpace(p) == value {
			return true
		}
	}
	return false
}

func strSliceToIface(s []string) []interface{} {
	out := make([]interface{}, len(s))
	for i, v := range s {
		out[i] = v
	}
	return out
}
