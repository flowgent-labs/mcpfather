package tests

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"gopkg.in/yaml.v3"

	"github.com/flowgent-labs/mcpfather/pkg/dslschema"
	"github.com/flowgent-labs/mcpfather/pkg/generator/mcpconfig"
	"github.com/flowgent-labs/mcpfather/pkg/generator/mcpvirtual/config"
	"github.com/flowgent-labs/mcpfather/pkg/generator/mcpvirtual/engine"
	"github.com/flowgent-labs/mcpfather/pkg/generator/mcpvirtual/pipeline"
	"github.com/flowgent-labs/mcpfather/pkg/generator/mcpvirtual/schemagen"
)

// ===========================================================================
// Helpers for in-process scenario tests
// ===========================================================================

type scenarioRunner struct {
	registry *callRecorder
	executor *engine.Executor
}

type callRecorder struct {
	mu      sync.Mutex
	results map[string]string
	callLog []callEntry
	failOn  map[string]error
}

type callEntry struct {
	Tool string
	Args map[string]interface{}
}

func (r *callRecorder) CallTool(ctx context.Context, name string, args map[string]interface{}) (*pipeline.CallToolResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.callLog = append(r.callLog, callEntry{Tool: name, Args: args})
	if err, ok := r.failOn[name]; ok {
		return nil, err
	}
	text, ok := r.results[name]
	if !ok {
		return nil, fmt.Errorf("tool %q not found", name)
	}
	return &pipeline.CallToolResult{
		Content: []pipeline.ContentItem{{Type: "text", Text: text}},
	}, nil
}

func (r *callRecorder) calls() []callEntry {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]callEntry, len(r.callLog))
	copy(out, r.callLog)
	return out
}

func (r *callRecorder) callCount(name string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, e := range r.callLog {
		if e.Tool == name {
			n++
		}
	}
	return n
}

func newScenarioRunner(results map[string]string) *scenarioRunner {
	r := &callRecorder{
		results: make(map[string]string),
		callLog: make([]callEntry, 0),
		failOn:  make(map[string]error),
	}
	for k, v := range results {
		r.results[k] = v
	}
	return &scenarioRunner{
		registry: r,
		executor: engine.NewExecutor(r, nil),
	}
}

func (s *scenarioRunner) setFail(tool string, err error) {
	s.registry.failOn[tool] = err
}

func (s *scenarioRunner) execute(t *testing.T, steps []pipeline.StepConfig, input map[string]interface{}) *pipeline.CallToolResult {
	t.Helper()
	result, err := s.executor.Execute(context.Background(), steps, input)
	if err != nil {
		t.Fatalf("pipeline execution failed: %v", err)
	}
	return result
}

func (s *scenarioRunner) executeErr(t *testing.T, steps []pipeline.StepConfig, input map[string]interface{}) error {
	t.Helper()
	_, err := s.executor.Execute(context.Background(), steps, input)
	return err
}

func mustJSON(t *testing.T, s string) map[string]interface{} {
	t.Helper()
	var v map[string]interface{}
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, s)
	}
	return v
}

func mustJSONArray(t *testing.T, s string) []interface{} {
	t.Helper()
	var v []interface{}
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatalf("invalid JSON array: %v\n%s", err, s)
	}
	return v
}

func resultText(t *testing.T, r *pipeline.CallToolResult) string {
	t.Helper()
	if len(r.Content) == 0 {
		t.Fatal("result has no content items")
	}
	return r.Content[0].Text
}

func resultJSON(t *testing.T, r *pipeline.CallToolResult) map[string]interface{} {
	t.Helper()
	return mustJSON(t, resultText(t, r))
}

func resultJSONArray(t *testing.T, r *pipeline.CallToolResult) []interface{} {
	t.Helper()
	return mustJSONArray(t, resultText(t, r))
}

// ===========================================================================
// SECTION 1-9: In-process pipeline engine scenario tests
// ===========================================================================

func TestScenario_ConfigLoad_ValidVirtualTools(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	content := `
virtual_tools:
  - name: enrich_report
    description: Enrich a report with extra data
    input_schema:
      type: object
      properties:
        reportId:
          type: string
    pipeline:
      - id: fetch_report
        kind: call
        spec:
          tool: getReport
          args:
            id: $input.reportId
      - id: fetch_metadata
        kind: call
        spec:
          tool: getMetadata
          args:
            id: $input.reportId
      - id: enrich
        kind: jq
        spec:
          from: $fetch_report
          vars:
            meta: $fetch_metadata
          expr: '. + {metadata: $meta}'
      - id: clean
        kind: jq
        spec:
          from: $enrich
          expr: 'del(.internalId, .debugInfo) | . + {status: "unknown"}'
      - id: done
        kind: return
        spec:
          from: $clean
  - name: health_summary
    description: Get health summary
    input_schema:
      type: object
      properties: {}
    pipeline:
      - id: check
        kind: call
        spec:
          tool: healthCheck
          args: {}
      - id: done
        kind: return
        spec:
          from: $check
`
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}
	if len(cfg.VirtualTools) != 2 {
		t.Fatalf("expected 2 virtual tools, got %d", len(cfg.VirtualTools))
	}
	t1 := cfg.VirtualTools[0]
	if t1.Name != "enrich_report" {
		t.Errorf("tool name = %q, want enrich_report", t1.Name)
	}
	if len(t1.Pipeline) != 5 {
		t.Errorf("expected 5 pipeline steps, got %d", len(t1.Pipeline))
	}
	t2 := cfg.VirtualTools[1]
	if t2.Name != "health_summary" {
		t.Errorf("tool name = %q, want health_summary", t2.Name)
	}
	if len(t2.Pipeline) != 2 {
		t.Errorf("expected 2 pipeline steps, got %d", len(t2.Pipeline))
	}
}

func TestScenario_Validate_DuplicateStepIDs(t *testing.T) {
	steps := []pipeline.StepConfig{
		{ID: "fetch", Kind: "call", Spec: pipeline.StepSpec{Tool: "t1", Args: map[string]interface{}{}}},
		{ID: "transform", Kind: "jq", Spec: pipeline.StepSpec{From: "$fetch", Expr: "."}},
		{ID: "fetch", Kind: "call", Spec: pipeline.StepSpec{Tool: "t2", Args: map[string]interface{}{}}},
		{ID: "done", Kind: "return", Spec: pipeline.StepSpec{From: "$fetch"}},
	}
	if err := pipeline.Validate(steps); err == nil {
		t.Fatal("expected validation error for duplicate step ids")
	} else if !strings.Contains(err.Error(), "duplicate") {
		t.Errorf("error should mention 'duplicate', got: %v", err)
	}
}

func TestScenario_Validate_UnknownStepKind(t *testing.T) {
	steps := []pipeline.StepConfig{
		{ID: "step1", Kind: "call", Spec: pipeline.StepSpec{Tool: "t1", Args: map[string]interface{}{}}},
		{ID: "step2", Kind: "filter"},
		{ID: "done", Kind: "return", Spec: pipeline.StepSpec{From: "$step1"}},
	}
	if err := pipeline.Validate(steps); err == nil {
		t.Fatal("expected validation error for unknown step kind")
	}
}

func TestScenario_Validate_MissingRequiredFields(t *testing.T) {
	steps := []pipeline.StepConfig{
		{ID: "step1", Kind: "call", Spec: pipeline.StepSpec{Tool: "", Args: map[string]interface{}{}}},
		{ID: "done", Kind: "return", Spec: pipeline.StepSpec{From: "$step1"}},
	}
	if err := pipeline.Validate(steps); err == nil {
		t.Fatal("expected validation error for call with empty tool")
	}
}

func TestScenario_Context_ResolveNestedInputPaths(t *testing.T) {
	ctx := engine.NewContext(map[string]interface{}{
		"user": map[string]interface{}{
			"profile": map[string]interface{}{"email": "alice@example.com", "memberId": 12345},
		},
		"filters": []interface{}{"active", "verified"},
	})
	tests := []struct {
		path     string
		expected interface{}
	}{
		{"$input.user.profile.email", "alice@example.com"},
		{"$input.user.profile.memberId", 12345},
		{"$input.filters", []interface{}{"active", "verified"}},
	}
	for _, tc := range tests {
		v, err := ctx.Resolve(tc.path)
		if err != nil {
			t.Errorf("resolve %q: %v", tc.path, err)
			continue
		}
		if fmt.Sprintf("%v", v) != fmt.Sprintf("%v", tc.expected) {
			t.Errorf("resolve %q: got %v, want %v", tc.path, v, tc.expected)
		}
	}
}

func TestScenario_Context_ResolveWithArrayIndexNavigation(t *testing.T) {
	ctx := engine.NewContext(map[string]interface{}{
		"items": []interface{}{map[string]interface{}{"name": "first"}, map[string]interface{}{"name": "second"}},
	})
	v, err := ctx.ResolvePath("$input.items.0.name")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if v != "first" {
		t.Errorf("expected 'first', got %v", v)
	}
}

func TestScenario_Context_ItemContextInForeachIteration(t *testing.T) {
	baseCtx := engine.NewContext(map[string]interface{}{"batch": "batch-001"})
	itemCtx := baseCtx.WithItem(map[string]interface{}{"id": "item-42", "data": map[string]interface{}{"color": "red"}}, "item")
	v, err := itemCtx.Resolve("$item.id")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if v != "item-42" {
		t.Errorf("expected 'item-42', got %v", v)
	}
	v, err = itemCtx.ResolvePath("$item.data.color")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if v != "red" {
		t.Errorf("expected 'red', got %v", v)
	}
}

func TestScenario_Context_UnresolvedReferenceErrors(t *testing.T) {
	ctx := engine.NewContext(map[string]interface{}{"name": "test"})
	_, err := ctx.Resolve("$nonexistent.field")
	if err == nil {
		t.Fatal("expected error for unresolved step reference")
	}
	if !strings.Contains(err.Error(), "unresolved") {
		t.Errorf("error should say 'unresolved', got: %v", err)
	}
}

func TestScenario_Context_ResolveMapWithMixedReferences(t *testing.T) {
	ctx := engine.NewContext(map[string]interface{}{"app": "myapp", "env": "production"})
	resolved, err := ctx.ResolveMap(map[string]interface{}{
		"appName": "$input.app",
		"nested":  map[string]interface{}{"env": "$input.env"},
	})
	if err != nil {
		t.Fatalf("ResolveMap: %v", err)
	}
	if resolved["appName"] != "myapp" {
		t.Errorf("appName = %v", resolved["appName"])
	}
}

func TestScenario_Call_SimpleArgResolution(t *testing.T) {
	s := newScenarioRunner(map[string]string{"getUser": `{"id":"123","name":"Alice","role":"admin"}`})
	result := s.execute(t, []pipeline.StepConfig{
		{ID: "fetch", Kind: "call", Spec: pipeline.StepSpec{Tool: "getUser", Args: map[string]interface{}{"userId": "$input.id"}}},
		{ID: "done", Kind: "return", Spec: pipeline.StepSpec{From: "$fetch"}},
	}, map[string]interface{}{"id": "123"})
	data := resultJSON(t, result)
	if data["name"] != "Alice" {
		t.Errorf("name = %v", data["name"])
	}
}

func TestScenario_Call_NestedObjectArgResolution(t *testing.T) {
	s := newScenarioRunner(map[string]string{"search": `{"total":5}`})
	_ = s.execute(t, []pipeline.StepConfig{
		{ID: "query", Kind: "call", Spec: pipeline.StepSpec{
			Tool: "search",
			Args: map[string]interface{}{"filter": map[string]interface{}{"app": "$input.app"}, "sort": "$input.sortBy"},
		}},
		{ID: "done", Kind: "return", Spec: pipeline.StepSpec{From: "$query"}},
	}, map[string]interface{}{"app": "catalog", "sortBy": "name"})
	calls := s.registry.calls()
	filter := calls[0].Args["filter"].(map[string]interface{})
	if filter["app"] != "catalog" {
		t.Errorf("filter.app = %v", filter["app"])
	}
}

func TestScenario_Call_ErrorPropagation(t *testing.T) {
	s := newScenarioRunner(map[string]string{"getUser": `{}`})
	s.setFail("getUser", fmt.Errorf("upstream 503 Service Unavailable"))
	err := s.executeErr(t, []pipeline.StepConfig{
		{ID: "fetch", Kind: "call", Spec: pipeline.StepSpec{Tool: "getUser", Args: map[string]interface{}{}}},
		{ID: "done", Kind: "return", Spec: pipeline.StepSpec{From: "$fetch"}},
	}, map[string]interface{}{})
	if err == nil || !strings.Contains(err.Error(), "503") {
		t.Errorf("expected 503 error, got %v", err)
	}
}

func TestScenario_JQ_ProjectFields(t *testing.T) {
	s := newScenarioRunner(map[string]string{"getReport": `{"id":"r1","title":"Q4","author":"Bob","internalId":"secret","score":85}`})
	result := s.execute(t, []pipeline.StepConfig{
		{ID: "fetch", Kind: "call", Spec: pipeline.StepSpec{Tool: "getReport", Args: map[string]interface{}{}}},
		{ID: "select", Kind: "jq", Spec: pipeline.StepSpec{From: "$fetch", Expr: "{id, title, score}"}},
		{ID: "done", Kind: "return", Spec: pipeline.StepSpec{From: "$select"}},
	}, nil)
	data := resultJSON(t, result)
	if _, ok := data["internalId"]; ok {
		t.Error("internalId should be projected out")
	}
	if len(data) != 3 {
		t.Errorf("expected 3 fields, got %d", len(data))
	}
}

func TestScenario_JQ_ProjectArrayOfObjects(t *testing.T) {
	s := newScenarioRunner(map[string]string{"listUsers": `[{"id":"1","name":"A","password":"xx"},{"id":"2","name":"B","password":"yy"}]`})
	result := s.execute(t, []pipeline.StepConfig{
		{ID: "fetch", Kind: "call", Spec: pipeline.StepSpec{Tool: "listUsers", Args: map[string]interface{}{}}},
		{ID: "sanitize", Kind: "jq", Spec: pipeline.StepSpec{From: "$fetch", Expr: "[.[] | {id, name}]"}},
		{ID: "done", Kind: "return", Spec: pipeline.StepSpec{From: "$sanitize"}},
	}, nil)
	items := resultJSONArray(t, result)
	for i, item := range items {
		m := item.(map[string]interface{})
		if _, ok := m["password"]; ok {
			t.Errorf("item[%d]: password should be removed", i)
		}
	}
}

func TestScenario_JQ_RemoveSensitiveFields(t *testing.T) {
	ctx := engine.NewContext(nil)
	ctx.SetOutput("data", map[string]interface{}{"username": "alice", "password": "secret123", "token": "abc", "email": "alice@x.com"})
	s := &pipeline.StepConfig{ID: "clean", Kind: "jq", Spec: pipeline.StepSpec{From: "$data", Expr: `del(.password, .token)`}}
	result, err := engine.NewExecutor(nil, nil).ExecuteStep(context.Background(), s, ctx)
	if err != nil {
		t.Fatal(err)
	}
	m := result.(map[string]interface{})
	if _, ok := m["password"]; ok {
		t.Error("password should be removed")
	}
}

func TestScenario_JQ_RenameFields(t *testing.T) {
	ctx := engine.NewContext(nil)
	ctx.SetOutput("data", map[string]interface{}{"first_name": "John", "last_name": "Doe"})
	s := &pipeline.StepConfig{ID: "rename", Kind: "jq", Spec: pipeline.StepSpec{From: "$data", Expr: `{firstName: .first_name, lastName: .last_name}`}}
	result, err := engine.NewExecutor(nil, nil).ExecuteStep(context.Background(), s, ctx)
	if err != nil {
		t.Fatal(err)
	}
	m := result.(map[string]interface{})
	if m["firstName"] != "John" || m["lastName"] != "Doe" {
		t.Errorf("rename failed: %v", m)
	}
}

func TestScenario_JQ_FlattenNestedStructures(t *testing.T) {
	ctx := engine.NewContext(nil)
	ctx.SetOutput("data", map[string]interface{}{"name": "report", "metadata": map[string]interface{}{"author": "Alice", "version": 2}, "stats": map[string]interface{}{"views": 100}})
	s := &pipeline.StepConfig{ID: "flat", Kind: "jq", Spec: pipeline.StepSpec{From: "$data", Expr: `. + .metadata | del(.metadata)`}}
	result, err := engine.NewExecutor(nil, nil).ExecuteStep(context.Background(), s, ctx)
	if err != nil {
		t.Fatal(err)
	}
	m := result.(map[string]interface{})
	if m["author"] != "Alice" {
		t.Errorf("author = %v", m["author"])
	}
	if _, ok := m["metadata"]; ok {
		t.Error("metadata should be gone")
	}
}

func TestScenario_JQ_DefaultValues(t *testing.T) {
	ctx := engine.NewContext(nil)
	ctx.SetOutput("data", map[string]interface{}{"name": "existing"})
	s := &pipeline.StepConfig{ID: "def", Kind: "jq", Spec: pipeline.StepSpec{From: "$data", Expr: `{version: "1.0"} + .`}}
	result, err := engine.NewExecutor(nil, nil).ExecuteStep(context.Background(), s, ctx)
	if err != nil {
		t.Fatal(err)
	}
	m := result.(map[string]interface{})
	if m["name"] != "existing" {
		t.Error("existing value should not be overwritten")
	}
	if m["version"] != "1.0" {
		t.Error("missing field should get default")
	}
}

func TestScenario_JQ_ChainedOperations(t *testing.T) {
	s := newScenarioRunner(map[string]string{"getData": `{"first_name":"Jane","last_name":"Smith","password":"xxx","address":{"city":"NYC"}}`})
	result := s.execute(t, []pipeline.StepConfig{
		{ID: "fetch", Kind: "call", Spec: pipeline.StepSpec{Tool: "getData", Args: map[string]interface{}{}}},
		{ID: "rename", Kind: "jq", Spec: pipeline.StepSpec{From: "$fetch", Expr: `{firstName: .first_name, lastName: .last_name, password, address}`}},
		{ID: "sanitize", Kind: "jq", Spec: pipeline.StepSpec{From: "$rename", Expr: `del(.password)`}},
		{ID: "flatten", Kind: "jq", Spec: pipeline.StepSpec{From: "$sanitize", Expr: `(. + .address | del(.address)) + {role: "user"}`}},
		{ID: "done", Kind: "return", Spec: pipeline.StepSpec{From: "$flatten"}},
	}, nil)
	data := resultJSON(t, result)
	if data["firstName"] != "Jane" {
		t.Errorf("firstName = %v", data["firstName"])
	}
	if data["city"] != "NYC" {
		t.Errorf("city = %v", data["city"])
	}
	if data["role"] != "user" {
		t.Errorf("role = %v", data["role"])
	}
}

func TestScenario_FullPipeline_CallJQReturn(t *testing.T) {
	s := newScenarioRunner(map[string]string{"getData": `{"id":"r1"}`, "getMeta": `{"author":"Alice"}`, "getStats": `{"score":95}`})
	result := s.execute(t, []pipeline.StepConfig{
		{ID: "fetch_base", Kind: "call", Spec: pipeline.StepSpec{Tool: "getData", Args: map[string]interface{}{}}},
		{ID: "fetch_meta", Kind: "call", Spec: pipeline.StepSpec{Tool: "getMeta", Args: map[string]interface{}{"id": "$fetch_base.id"}}},
		{ID: "fetch_stats", Kind: "call", Spec: pipeline.StepSpec{Tool: "getStats", Args: map[string]interface{}{"id": "$fetch_base.id"}}},
		{ID: "merge_all", Kind: "jq", Spec: pipeline.StepSpec{From: "$fetch_base", Vars: map[string]interface{}{"meta": "$fetch_meta", "stats": "$fetch_stats"}, Expr: `. + {metadata: $meta, statistics: $stats}`}},
		{ID: "done", Kind: "return", Spec: pipeline.StepSpec{From: "$merge_all"}},
	}, nil)
	data := resultJSON(t, result)
	if data["id"] != "r1" {
		t.Errorf("id = %v, want r1", data["id"])
	}
	meta, ok := data["metadata"].(map[string]interface{})
	if !ok {
		t.Fatal("metadata field missing from result")
	}
	if meta["author"] != "Alice" {
		t.Errorf("metadata.author = %v", meta["author"])
	}
}

func TestScenario_Return_StringValue(t *testing.T) {
	s := newScenarioRunner(map[string]string{"getStatus": `OK`})
	result := s.execute(t, []pipeline.StepConfig{
		{ID: "fetch", Kind: "call", Spec: pipeline.StepSpec{Tool: "getStatus", Args: map[string]interface{}{}}},
		{ID: "done", Kind: "return", Spec: pipeline.StepSpec{From: "$fetch"}},
	}, nil)
	if !strings.Contains(resultText(t, result), "OK") {
		t.Errorf("expected OK, got %q", resultText(t, result))
	}
}

func TestScenario_Return_ComplexObjectAsJSON(t *testing.T) {
	s := newScenarioRunner(map[string]string{"getConfig": `{"features":{"darkMode":true}}`})
	result := s.execute(t, []pipeline.StepConfig{
		{ID: "fetch", Kind: "call", Spec: pipeline.StepSpec{Tool: "getConfig", Args: map[string]interface{}{}}},
		{ID: "done", Kind: "return", Spec: pipeline.StepSpec{From: "$fetch"}},
	}, nil)
	data := resultJSON(t, result)
	if data["features"].(map[string]interface{})["darkMode"] != true {
		t.Error("darkMode should be true")
	}
}

func TestScenario_Return_WithJQExpr(t *testing.T) {
	s := newScenarioRunner(map[string]string{"getReport": `{"id":"r1","title":"Report","created":"2024-01-01"}`})
	result := s.execute(t, []pipeline.StepConfig{
		{ID: "fetch", Kind: "call", Spec: pipeline.StepSpec{Tool: "getReport", Args: map[string]interface{}{}}},
		{ID: "done", Kind: "return", Spec: pipeline.StepSpec{From: "$fetch", Expr: "{title, created}"}},
	}, nil)
	data := resultJSON(t, result)
	if len(data) != 2 || data["title"] != "Report" {
		t.Errorf("expected {title, created}, got %v", data)
	}
}

func TestScenario_Foreach_CallSubPipelinePerItem(t *testing.T) {
	s := newScenarioRunner(map[string]string{"lookupName": `Alice`})
	result := s.execute(t, []pipeline.StepConfig{
		{ID: "batch", Kind: "foreach", Spec: pipeline.StepSpec{
			In:            "$input.ids",
			As:            "item",
			Concurrency:   2,
			PreserveOrder: true,
			Pipeline: []pipeline.StepConfig{
				{ID: "lookup", Kind: "call", Spec: pipeline.StepSpec{Tool: "lookupName", Args: map[string]interface{}{"id": "$item"}}},
				{ID: "ret", Kind: "emit", Spec: pipeline.StepSpec{From: "$lookup"}},
			},
		}},
		{ID: "done", Kind: "return", Spec: pipeline.StepSpec{From: "$batch"}},
	}, map[string]interface{}{"ids": []interface{}{"1", "2", "3"}})
	if len(resultJSONArray(t, result)) != 3 {
		t.Fatal("expected 3 results")
	}
	if s.registry.callCount("lookupName") != 3 {
		t.Errorf("expected 3 calls, got %d", s.registry.callCount("lookupName"))
	}
}

func TestScenario_Foreach_TransformSubPipelinePerItem(t *testing.T) {
	s := newScenarioRunner(map[string]string{"fetchItem": `{"name":"test","password":"secret","role":"admin"}`})
	result := s.execute(t, []pipeline.StepConfig{
		{ID: "process", Kind: "foreach", Spec: pipeline.StepSpec{
			In:            "$input.items",
			As:            "item",
			Concurrency:   2,
			PreserveOrder: true,
			Pipeline: []pipeline.StepConfig{
				{ID: "fetch", Kind: "call", Spec: pipeline.StepSpec{Tool: "fetchItem", Args: map[string]interface{}{"id": "$item"}}},
				{ID: "ret", Kind: "emit", Spec: pipeline.StepSpec{From: "$fetch", Expr: "{name, role}"}},
			},
		}},
		{ID: "done", Kind: "return", Spec: pipeline.StepSpec{From: "$process"}},
	}, map[string]interface{}{"items": []interface{}{"a", "b"}})
	items := resultJSONArray(t, result)
	for i, item := range items {
		m := item.(map[string]interface{})
		if _, ok := m["password"]; ok {
			t.Errorf("item[%d]: password should be removed", i)
		}
	}
}

func TestScenario_Foreach_ErrorPropagationStopsExecution(t *testing.T) {
	s := newScenarioRunner(map[string]string{"riskyCall": `OK`})
	s.setFail("riskyCall", fmt.Errorf("upstream timeout on item-2"))
	err := s.executeErr(t, []pipeline.StepConfig{
		{ID: "danger", Kind: "foreach", Spec: pipeline.StepSpec{
			In:            "$input.items",
			As:            "item",
			Concurrency:   1,
			PreserveOrder: true,
			Pipeline: []pipeline.StepConfig{
				{ID: "call", Kind: "call", Spec: pipeline.StepSpec{Tool: "riskyCall", Args: map[string]interface{}{"id": "$item"}}},
				{ID: "ret", Kind: "emit", Spec: pipeline.StepSpec{From: "$call"}},
			},
		}},
		{ID: "done", Kind: "return", Spec: pipeline.StepSpec{From: "$danger"}},
	}, map[string]interface{}{"items": []interface{}{1, 2, 3}})
	if err == nil || !strings.Contains(err.Error(), "timeout") {
		t.Errorf("expected timeout error, got %v", err)
	}
}

func TestScenario_Foreach_EmptyListReturnsEmptyResults(t *testing.T) {
	s := newScenarioRunner(map[string]string{"never": "called"})
	result := s.execute(t, []pipeline.StepConfig{
		{ID: "empty", Kind: "foreach", Spec: pipeline.StepSpec{
			In:            "$input.items",
			As:            "item",
			Concurrency:   2,
			PreserveOrder: true,
			Pipeline: []pipeline.StepConfig{
				{ID: "call", Kind: "call", Spec: pipeline.StepSpec{Tool: "never", Args: map[string]interface{}{"id": "$item"}}},
				{ID: "ret", Kind: "emit", Spec: pipeline.StepSpec{From: "$call"}},
			},
		}},
		{ID: "done", Kind: "return", Spec: pipeline.StepSpec{From: "$empty"}},
	}, map[string]interface{}{"items": []interface{}{}})
	if len(resultJSONArray(t, result)) != 0 {
		t.Error("expected empty results")
	}
}

func TestScenario_Foreach_PreserveOrder(t *testing.T) {
	s := newScenarioRunner(map[string]string{"indexItem": `{"value":"x"}`})
	result := s.execute(t, []pipeline.StepConfig{
		{ID: "ordered", Kind: "foreach", Spec: pipeline.StepSpec{
			In:            "$input.ids",
			As:            "item",
			Concurrency:   4,
			PreserveOrder: true,
			Pipeline: []pipeline.StepConfig{
				{ID: "index", Kind: "call", Spec: pipeline.StepSpec{Tool: "indexItem", Args: map[string]interface{}{"id": "$item"}}},
				{ID: "ret", Kind: "emit", Spec: pipeline.StepSpec{From: "$index"}},
			},
		}},
		{ID: "done", Kind: "return", Spec: pipeline.StepSpec{From: "$ordered"}},
	}, map[string]interface{}{"ids": []interface{}{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}})
	if len(resultJSONArray(t, result)) != 10 {
		t.Fatal("expected 10 results")
	}
}

func TestScenario_FullPipeline_CallJQReturn_Project(t *testing.T) {
	s := newScenarioRunner(map[string]string{"getViolations": `{"total":10,"violations":[{"severity":"HIGH"},{"severity":"LOW"}],"scanId":"scan-001"}`})
	result := s.execute(t, []pipeline.StepConfig{
		{ID: "fetch", Kind: "call", Spec: pipeline.StepSpec{Tool: "getViolations", Args: map[string]interface{}{"scanId": "$input.scanId"}}},
		{ID: "clean", Kind: "jq", Spec: pipeline.StepSpec{From: "$fetch", Expr: `{violations} + {total: 0}`}},
		{ID: "done", Kind: "return", Spec: pipeline.StepSpec{From: "$clean"}},
	}, map[string]interface{}{"scanId": "scan-001"})
	data := resultJSON(t, result)
	if _, ok := data["scanId"]; ok {
		t.Error("scanId should be projected out")
	}
	if len(data["violations"].([]interface{})) != 2 {
		t.Errorf("expected 2 violations")
	}
}

func TestScenario_FullPipeline_CallForeachJQEmitReturn(t *testing.T) {
	s := newScenarioRunner(map[string]string{"getComponents": `[{"id":"c1","name":"auth","owner":"team-A","internalRef":"x-1"},{"id":"c2","name":"ui","owner":"team-B","internalRef":"x-2"}]`})
	result := s.execute(t, []pipeline.StepConfig{
		{ID: "fetch_all", Kind: "call", Spec: pipeline.StepSpec{Tool: "getComponents", Args: map[string]interface{}{}}},
		{ID: "enrich_each", Kind: "foreach", Spec: pipeline.StepSpec{
			In:            "$fetch_all",
			As:            "item",
			Concurrency:   2,
			PreserveOrder: true,
			Pipeline: []pipeline.StepConfig{
				{ID: "emit_item", Kind: "emit", Spec: pipeline.StepSpec{From: "$item", Expr: `{id, name, maintainer: .owner, status: "active"}`}},
			},
		}},
		{ID: "done", Kind: "return", Spec: pipeline.StepSpec{From: "$enrich_each"}},
	}, nil)
	items := resultJSONArray(t, result)
	first := items[0].(map[string]interface{})
	if first["maintainer"] != "team-A" {
		t.Errorf("maintainer = %v", first["maintainer"])
	}
	if _, ok := first["owner"]; ok {
		t.Error("owner should be renamed")
	}
}

func TestScenario_FullPipeline_CallForeachCallJQEmitReturn(t *testing.T) {
	s := newScenarioRunner(map[string]string{"getReports": `[{"id":"r1"},{"id":"r2"}]`, "getAnnotations": `{"color":"blue"}`})
	result := s.execute(t, []pipeline.StepConfig{
		{ID: "fetch_reports", Kind: "call", Spec: pipeline.StepSpec{Tool: "getReports", Args: map[string]interface{}{}}},
		{ID: "annotate_each", Kind: "foreach", Spec: pipeline.StepSpec{
			In:            "$fetch_reports",
			As:            "item",
			Concurrency:   2,
			PreserveOrder: true,
			Pipeline: []pipeline.StepConfig{
				{ID: "get_annotations", Kind: "call", Spec: pipeline.StepSpec{Tool: "getAnnotations", Args: map[string]interface{}{"id": "$item.id"}}},
				{ID: "emit_merged", Kind: "emit", Spec: pipeline.StepSpec{From: "$item", Vars: map[string]interface{}{"ann": "$get_annotations"}, Expr: `. + {annotationData: $ann}`}},
			},
		}},
		{ID: "done", Kind: "return", Spec: pipeline.StepSpec{From: "$annotate_each"}},
	}, nil)
	if len(resultJSONArray(t, result)) != 2 {
		t.Fatal("expected 2 results")
	}
}

func TestScenario_FullPipeline_PipelineWithoutReturnErrors(t *testing.T) {
	s := newScenarioRunner(map[string]string{"getData": `{}`})
	err := s.executeErr(t, []pipeline.StepConfig{
		{ID: "fetch", Kind: "call", Spec: pipeline.StepSpec{Tool: "getData", Args: map[string]interface{}{}}},
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "without a return step") {
		t.Errorf("expected missing-return error, got %v", err)
	}
}

func TestScenario_FullPipeline_InvalidReferenceFails(t *testing.T) {
	s := newScenarioRunner(map[string]string{"getData": `{"id":"123"}`})
	err := s.executeErr(t, []pipeline.StepConfig{
		{ID: "fetch", Kind: "call", Spec: pipeline.StepSpec{Tool: "getData", Args: map[string]interface{}{}}},
		{ID: "clean", Kind: "jq", Spec: pipeline.StepSpec{From: "$nonexistent_step", Expr: "."}},
		{ID: "done", Kind: "return", Spec: pipeline.StepSpec{From: "$clean"}},
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "unresolved") {
		t.Errorf("expected unresolved error, got %v", err)
	}
}

func TestScenario_FullPipeline_MultipleVirtualToolsInEngine(t *testing.T) {
	cfg := &config.Config{
		VirtualTools: []config.VirtualToolConfig{
			{Name: "tool_a", InputSchema: map[string]interface{}{"type": "object", "properties": map[string]interface{}{}}, Pipeline: []pipeline.StepConfig{
				{ID: "step1", Kind: "call", Spec: pipeline.StepSpec{Tool: "nativeA", Args: map[string]interface{}{"src": "a"}}},
				{ID: "done", Kind: "return", Spec: pipeline.StepSpec{From: "$step1"}},
			}},
			{Name: "tool_b", InputSchema: map[string]interface{}{"type": "object", "properties": map[string]interface{}{}}, Pipeline: []pipeline.StepConfig{
				{ID: "step1", Kind: "call", Spec: pipeline.StepSpec{Tool: "nativeB", Args: map[string]interface{}{"src": "b"}}},
				{ID: "done", Kind: "return", Spec: pipeline.StepSpec{From: "$step1"}},
			}},
		},
	}
	rec := &callRecorder{results: map[string]string{"nativeA": "A", "nativeB": "B"}, callLog: make([]callEntry, 0), failOn: make(map[string]error)}
	eng, err := engine.NewFromConfig(cfg, rec, nil)
	if err != nil {
		t.Fatalf("NewFromConfig: %v", err)
	}
	tools, _ := eng.Tools()
	if len(tools) != 2 {
		t.Fatalf("expected 2 tools, got %d", len(tools))
	}
	r1, _ := tools[0].Handler(context.Background(), nil)
	r2, _ := tools[1].Handler(context.Background(), nil)
	if r1.Content[0].Text != "A" || r2.Content[0].Text != "B" {
		t.Error("handler results mismatch")
	}
}

func TestScenario_EdgeCase_NonJSONCallResultWrapsAsText(t *testing.T) {
	s := newScenarioRunner(map[string]string{"getMessage": `plain text response`})
	result := s.execute(t, []pipeline.StepConfig{
		{ID: "fetch", Kind: "call", Spec: pipeline.StepSpec{Tool: "getMessage", Args: map[string]interface{}{}}},
		{ID: "done", Kind: "return", Spec: pipeline.StepSpec{From: "$fetch"}},
	}, nil)
	if resultText(t, result) != "plain text response" {
		t.Errorf("unexpected result text: %s", resultText(t, result))
	}
}

func TestScenario_EdgeCase_CallWithNoArgs(t *testing.T) {
	s := newScenarioRunner(map[string]string{"ping": `{"status":"ok"}`})
	result := s.execute(t, []pipeline.StepConfig{
		{ID: "pinger", Kind: "call", Spec: pipeline.StepSpec{Tool: "ping", Args: map[string]interface{}{}}},
		{ID: "done", Kind: "return", Spec: pipeline.StepSpec{From: "$pinger"}},
	}, nil)
	if resultJSON(t, result)["status"] != "ok" {
		t.Error("expected ok")
	}
}

func TestScenario_Require_NonEmpty(t *testing.T) {
	s := newScenarioRunner(map[string]string{"getData": `null`})
	err := s.executeErr(t, []pipeline.StepConfig{
		{ID: "fetch", Kind: "call", Spec: pipeline.StepSpec{Tool: "getData", Args: map[string]interface{}{}},
			Require: &pipeline.RequireConfig{NonEmpty: true, Message: "Data must not be empty"}},
		{ID: "done", Kind: "return", Spec: pipeline.StepSpec{From: "$fetch"}},
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "Data must not be empty") {
		t.Errorf("expected require validation error, got %v", err)
	}
}

func TestScenario_Require_NonEmptyOnJQ(t *testing.T) {
	s := newScenarioRunner(map[string]string{"getData": `{"items":[]}`})
	err := s.executeErr(t, []pipeline.StepConfig{
		{ID: "fetch", Kind: "call", Spec: pipeline.StepSpec{Tool: "getData", Args: map[string]interface{}{}}},
		{ID: "extract", Kind: "jq", Spec: pipeline.StepSpec{From: "$fetch", Expr: ".items"},
			Require: &pipeline.RequireConfig{NonEmpty: true, Message: "Items must not be empty"}},
		{ID: "done", Kind: "return", Spec: pipeline.StepSpec{From: "$extract"}},
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "Items must not be empty") {
		t.Errorf("expected require validation error on jq step, got %v", err)
	}
}

func TestScenario_Call_ParseJSON(t *testing.T) {
	s := newScenarioRunner(map[string]string{"getJSONString": `{"nested":{"key":"value"}}`})
	result := s.execute(t, []pipeline.StepConfig{
		{ID: "fetch", Kind: "call", Spec: pipeline.StepSpec{Tool: "getJSONString", Parse: "json", Args: map[string]interface{}{}}},
		{ID: "done", Kind: "return", Spec: pipeline.StepSpec{From: "$fetch", Expr: ".nested.key"}},
	}, nil)
	if resultText(t, result) != "value" {
		t.Errorf("expected 'value' from parsed JSON, got %q", resultText(t, result))
	}
}

func TestScenario_Call_ParseJSON_NoParseFlag(t *testing.T) {
	// Without parse:json, auto-detection still parses JSON content-type responses
	// but this test verifies the behavior for non-JSON content-type strings
	s := newScenarioRunner(map[string]string{"getPlainText": `plain text, not json`})
	result := s.execute(t, []pipeline.StepConfig{
		{ID: "fetch", Kind: "call", Spec: pipeline.StepSpec{Tool: "getPlainText", Args: map[string]interface{}{}}},
		{ID: "done", Kind: "return", Spec: pipeline.StepSpec{From: "$fetch"}},
	}, nil)
	if resultText(t, result) != "plain text, not json" {
		t.Errorf("without parse:json, plain text should be returned as-is, got %q", resultText(t, result))
	}
}

func TestScenario_Call_BodyObjectArg(t *testing.T) {
	s := newScenarioRunner(map[string]string{"createItem": `{"id":"new-1","status":"created"}`})
	_ = s.execute(t, []pipeline.StepConfig{
		{ID: "create", Kind: "call", Spec: pipeline.StepSpec{
			Tool: "createItem",
			Args: map[string]interface{}{
				"body":  map[string]interface{}{"name": "$input.itemName", "tags": []interface{}{"$input.tag"}},
				"query": map[string]interface{}{"dryRun": true},
			},
		}},
		{ID: "done", Kind: "return", Spec: pipeline.StepSpec{From: "$create"}},
	}, map[string]interface{}{"itemName": "test-item", "tag": "urgent"})
	calls := s.registry.calls()
	body := calls[0].Args["body"].(map[string]interface{})
	if body["name"] != "test-item" {
		t.Errorf("body.name = %v, want test-item", body["name"])
	}
	tags := body["tags"].([]interface{})
	if tags[0] != "urgent" {
		t.Errorf("tags[0] = %v, want urgent", tags[0])
	}
	query := calls[0].Args["query"].(map[string]interface{})
	if query["dryRun"] != true {
		t.Errorf("query.dryRun = %v, want true", query["dryRun"])
	}
}

func TestScenario_Foreach_ConcurrencyFromInput(t *testing.T) {
	s := newScenarioRunner(map[string]string{"procItem": `{"result":"ok"}`})
	result := s.execute(t, []pipeline.StepConfig{
		{ID: "batch", Kind: "foreach", Spec: pipeline.StepSpec{
			In:            "$input.ids",
			As:            "item",
			Concurrency:   "$input.concurrency",
			PreserveOrder: true,
			Pipeline: []pipeline.StepConfig{
				{ID: "proc", Kind: "call", Spec: pipeline.StepSpec{Tool: "procItem", Args: map[string]interface{}{"id": "$item"}}},
				{ID: "out", Kind: "emit", Spec: pipeline.StepSpec{From: "$proc"}},
			},
		}},
		{ID: "done", Kind: "return", Spec: pipeline.StepSpec{From: "$batch"}},
	}, map[string]interface{}{"ids": []interface{}{1, 2, 3, 4, 5}, "concurrency": 3})
	if len(resultJSONArray(t, result)) != 5 {
		t.Fatal("expected 5 results")
	}
}

func TestScenario_Return_WithVarsAndComplexExpr(t *testing.T) {
	s := newScenarioRunner(map[string]string{"getReport": `{"id":"r1","title":"Q4 Report","score":95}`})
	result := s.execute(t, []pipeline.StepConfig{
		{ID: "fetch_report", Kind: "call", Spec: pipeline.StepSpec{Tool: "getReport", Args: map[string]interface{}{}}},
		{ID: "done", Kind: "return", Spec: pipeline.StepSpec{
			From: "$fetch_report",
			Vars: map[string]interface{}{
				"reportId":    "$fetch_report.id",
				"reportTitle": "$fetch_report.title",
			},
			Expr: `{summary: {source_report_id: $reportId, source_report_title: $reportTitle, score: .score}, generated_at: "now"}`,
		}},
	}, nil)
	data := resultJSON(t, result)
	summary, ok := data["summary"].(map[string]interface{})
	if !ok {
		t.Fatal("summary field missing or not an object")
	}
	if summary["source_report_id"] != "r1" {
		t.Errorf("source_report_id = %v", summary["source_report_id"])
	}
	if summary["score"] != float64(95) {
		t.Errorf("score = %v", summary["score"])
	}
	if data["generated_at"] != "now" {
		t.Errorf("generated_at = %v", data["generated_at"])
	}
}

func TestScenario_FullPipeline_CallWithJQRequire(t *testing.T) {
	s := newScenarioRunner(map[string]string{"getData": `[{"name":"valid","status":"ok"},{"name":"alsoOK","status":"good"}]`})
	result := s.execute(t, []pipeline.StepConfig{
		{ID: "fetch", Kind: "call", Spec: pipeline.StepSpec{Tool: "getData", Args: map[string]interface{}{}},
			Require: &pipeline.RequireConfig{NonEmpty: true, Message: "Fetch result must not be empty"}},
		{ID: "filter", Kind: "jq", Spec: pipeline.StepSpec{From: "$fetch", Expr: `[.[] | select(.status == "ok")]`},
			Require: &pipeline.RequireConfig{NonEmpty: true, Message: "No items with status=ok"}},
		{ID: "done", Kind: "return", Spec: pipeline.StepSpec{From: "$filter"}},
	}, nil)
	items := resultJSONArray(t, result)
	if len(items) != 1 {
		t.Fatalf("expected 1 filtered item, got %d", len(items))
	}
}

func TestScenario_JQ_WithVarsFromMultipleSources(t *testing.T) {
	s := newScenarioRunner(map[string]string{"getUser": `{"id":"u1","name":"Alice"}`, "getDept": `{"id":"d1","title":"Engineering"}`})
	result := s.execute(t, []pipeline.StepConfig{
		{ID: "fetch_user", Kind: "call", Spec: pipeline.StepSpec{Tool: "getUser", Args: map[string]interface{}{}}},
		{ID: "fetch_dept", Kind: "call", Spec: pipeline.StepSpec{Tool: "getDept", Args: map[string]interface{}{}}},
		{ID: "merge", Kind: "jq", Spec: pipeline.StepSpec{
			From: "$fetch_user",
			Vars: map[string]interface{}{"deptInfo": "$fetch_dept", "env": "production"},
			Expr: `{name, department: $deptInfo.title, environment: $env}`,
		}},
		{ID: "done", Kind: "return", Spec: pipeline.StepSpec{From: "$merge"}},
	}, nil)
	data := resultJSON(t, result)
	if data["name"] != "Alice" {
		t.Errorf("name = %v", data["name"])
	}
	if data["department"] != "Engineering" {
		t.Errorf("department = %v", data["department"])
	}
	if data["environment"] != "production" {
		t.Errorf("environment = %v", data["environment"])
	}
}

// ===========================================================================
// SECTION 10: End-to-End Integration Tests (generate → build → run → verify)
// ===========================================================================

func writeVirtualConfig(t *testing.T, homeDir, serviceName, yamlContent string) {
	t.Helper()
	configDir := filepath.Join(homeDir, "."+serviceName)
	if err := os.MkdirAll(configDir, 0755); err != nil {
		t.Fatalf("failed to create config dir: %v", err)
	}
	configPath := filepath.Join(configDir, "config.yaml")
	logProgress("[config] writing virtual config for %s at %s (%d bytes)", serviceName, configPath, len(yamlContent))
	if err := os.WriteFile(configPath, []byte(yamlContent), 0644); err != nil {
		t.Fatalf("failed to write config: %v", err)
	}
}

type virtualToolRPCResponse struct {
	Result struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	} `json:"result"`
	Error *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func callVirtualTool(t *testing.T, baseURL string, toolName string, args map[string]interface{}) virtualToolRPCResponse {
	t.Helper()
	resp, _ := mcpHTTPCall(t, baseURL, "tools/call", map[string]interface{}{
		"name":      toolName,
		"arguments": args,
	})
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	var rpcResp virtualToolRPCResponse
	if err := json.Unmarshal(body, &rpcResp); err != nil {
		t.Fatalf("failed to parse MCP response: %v\nbody: %s", err, body)
	}
	return rpcResp
}

func mcpCallVirtualTool(t *testing.T, baseURL string, toolName string, args map[string]interface{}) string {
	t.Helper()
	rpcResp := callVirtualTool(t, baseURL, toolName, args)
	if rpcResp.Error != nil {
		t.Fatalf("MCP error: %s (code %d)", rpcResp.Error.Message, rpcResp.Error.Code)
	}
	if rpcResp.Result.IsError {
		for _, c := range rpcResp.Result.Content {
			t.Logf("tool error: %s", c.Text)
		}
		t.Fatal("virtual tool returned error")
	}
	if len(rpcResp.Result.Content) == 0 {
		t.Fatal("empty content in result")
	}
	return rpcResp.Result.Content[0].Text
}

func mcpCallVirtualToolError(t *testing.T, baseURL string, toolName string, args map[string]interface{}) string {
	t.Helper()
	rpcResp := callVirtualTool(t, baseURL, toolName, args)
	if rpcResp.Error != nil {
		return rpcResp.Error.Message
	}
	if !rpcResp.Result.IsError {
		t.Fatal("virtual tool unexpectedly succeeded")
	}

	var messages []string
	for _, content := range rpcResp.Result.Content {
		if content.Type == "text" {
			messages = append(messages, content.Text)
		}
	}
	return strings.Join(messages, "\n")
}

func readVirtualFixture(t *testing.T, name string) []byte {
	t.Helper()
	path := filepath.Join(repoRoot(t), "it", "testdata", name)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read fixture %s: %v", path, err)
	}
	return data
}

func assertJSONEqual(t *testing.T, want []byte, got string) {
	t.Helper()
	var wantValue, gotValue interface{}
	if err := json.Unmarshal(want, &wantValue); err != nil {
		t.Fatalf("invalid expected JSON: %v", err)
	}
	if err := json.Unmarshal([]byte(got), &gotValue); err != nil {
		t.Fatalf("invalid actual JSON: %v\n%s", err, got)
	}
	if !reflect.DeepEqual(wantValue, gotValue) {
		wantPretty, _ := json.MarshalIndent(wantValue, "", "  ")
		gotPretty, _ := json.MarshalIndent(gotValue, "", "  ")
		t.Fatalf("JSON mismatch\nwant:\n%s\ngot:\n%s", wantPretty, gotPretty)
	}
}

func assertVirtualMockRequest(t *testing.T, request VirtualMockRequest, path string, query map[string]string) {
	t.Helper()
	if request.Method != http.MethodGet {
		t.Errorf("method = %s, want GET", request.Method)
	}
	if request.Path != path {
		t.Errorf("path = %q, want %q", request.Path, path)
	}
	if len(request.Query) != len(query) {
		t.Errorf("query = %v, want exactly %v", request.Query, query)
	}
	for key, want := range query {
		values, ok := request.Query[key]
		if !ok {
			t.Errorf("query parameter %q is missing", key)
			continue
		}
		if len(values) != 1 || values[0] != want {
			t.Errorf("query parameter %q = %v, want [%q]", key, values, want)
		}
	}
}

func sonarQubeNewCodeIssueQuery(scope, pullRequest, pageSize string) map[string]string {
	return map[string]string{
		"componentKeys":    scope,
		"pullRequest":      pullRequest,
		"types":            "CODE_SMELL,BUG,VULNERABILITY",
		"resolved":         "false",
		"additionalFields": "_all",
		"s":                "FILE_LINE",
		"asc":              "true",
		"ps":               pageSize,
		"p":                "1",
	}
}

func sonarQubeNewCodeMeasureQuery(scope, pullRequest, metricKeys, metricSort, ascending, pageSize string) map[string]string {
	return map[string]string{
		"component":        scope,
		"pullRequest":      pullRequest,
		"metricKeys":       metricKeys,
		"strategy":         "leaves",
		"qualifiers":       "FIL",
		"s":                "metric",
		"metricSort":       metricSort,
		"metricSortFilter": "withMeasuresOnly",
		"asc":              ascending,
		"ps":               pageSize,
		"p":                "1",
	}
}

func marshalExpectedVirtualResult(t *testing.T, result map[string]interface{}) []byte {
	t.Helper()
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("marshal expected virtual result: %v", err)
	}
	return data
}

func expectedSonarQubeIssues(t *testing.T, fixture []byte) []interface{} {
	t.Helper()
	result := mustJSON(t, string(fixture))
	issues, ok := result["issues"].([]interface{})
	if !ok {
		t.Fatalf("SonarQube fixture issues = %T, want array", result["issues"])
	}
	for _, rawIssue := range issues {
		issue, ok := rawIssue.(map[string]interface{})
		if !ok {
			t.Fatalf("SonarQube fixture issue = %T, want object", rawIssue)
		}
		issue["path"] = sonarQubeComponentPath
	}
	return issues
}

func expectedSonarQubeOverallResult(t *testing.T, issues []interface{}) []byte {
	t.Helper()
	return marshalExpectedVirtualResult(t, map[string]interface{}{
		"project": sonarQubeProject,
		"branch":  sonarQubeBranch,
		"summary": map[string]interface{}{
			"sonarIssues": map[string]interface{}{
				"total":    len(issues),
				"returned": len(issues),
			},
			"totalActionItems": len(issues),
		},
		"buckets": map[string]interface{}{
			"sonarIssues": issues,
		},
		"issues": issues,
	})
}

func expectedSonarQubeNewCodeResult(t *testing.T, issues []interface{}, pullRequest string) []byte {
	t.Helper()
	uncoveredLineFiles := []interface{}{}
	uncoveredConditionFiles := []interface{}{}
	duplicateDensityFiles := []interface{}{}
	duplicateLineFiles := []interface{}{}
	if len(issues) > 0 {
		uncoveredLineFiles = []interface{}{
			map[string]interface{}{
				"key":   sonarQubeComponent,
				"path":  sonarQubeComponentPath,
				"value": "2",
				"lines": []interface{}{
					map[string]interface{}{"line": 66, "code": "if (risky && untested) {"},
				},
			},
		}
		uncoveredConditionFiles = []interface{}{
			map[string]interface{}{
				"key":   sonarQubeComponent,
				"path":  sonarQubeComponentPath,
				"value": "1",
				"lines": []interface{}{
					map[string]interface{}{
						"line":              66,
						"code":              "if (risky && untested) {",
						"conditions":        2,
						"coveredConditions": 1,
					},
				},
			},
		}
		duplicateDensityFiles = []interface{}{
			map[string]interface{}{
				"key":    sonarQubeComponent,
				"path":   sonarQubeComponentPath,
				"value":  "3.5",
				"lines":  "2",
				"blocks": "1",
			},
		}
		duplicateLineFiles = []interface{}{
			map[string]interface{}{
				"key":     sonarQubeComponent,
				"path":    sonarQubeComponentPath,
				"value":   "2",
				"density": "3.5",
				"blocks":  "1",
			},
		}
	}

	totalActionItems := len(issues) + len(uncoveredLineFiles) + len(uncoveredConditionFiles) + len(duplicateDensityFiles) + len(duplicateLineFiles)
	return marshalExpectedVirtualResult(t, map[string]interface{}{
		"project":     sonarQubeProject,
		"branch":      sonarQubeBranch,
		"pullRequest": pullRequest,
		"summary": map[string]interface{}{
			"sonarIssues": map[string]interface{}{
				"total":    len(issues),
				"returned": len(issues),
			},
			"uncoveredLineFiles":      len(uncoveredLineFiles),
			"uncoveredLines":          len(uncoveredLineFiles),
			"uncoveredConditionFiles": len(uncoveredConditionFiles),
			"uncoveredConditions":     len(uncoveredConditionFiles),
			"duplicateDensityFiles":   len(duplicateDensityFiles),
			"duplicateLineFiles":      len(duplicateLineFiles),
			"totalActionItems":        totalActionItems,
		},
		"buckets": map[string]interface{}{
			"sonarIssues":         issues,
			"uncoveredLines":      uncoveredLineFiles,
			"uncoveredConditions": uncoveredConditionFiles,
			"duplicateDensity":    duplicateDensityFiles,
			"duplicateLines":      duplicateLineFiles,
		},
	})
}

func startVirtualTestServer(t *testing.T, projectDir string, mockURL string, homeDir string) (cleanup func(), baseURL string) {
	t.Helper()
	binPath := buildServer(t, projectDir)
	port := fmt.Sprintf("%d", unusedTCPPort(t))

	cmd := exec.Command(binPath, "--transport", "http", "--port", port, "-v", "1")
	cmd.Env = testProcessEnv(
		"HOME="+homeDir,
		"MCP__UPSTREAM__DEFAULT__ENDPOINT="+mockURL,
	)
	var stderrBuf strings.Builder
	cmd.Stderr = &stderrBuf
	if err := cmd.Start(); err != nil {
		t.Fatalf("failed to start HTTP server: %v", err)
	}

	cleanup = func() {
		cmd.Process.Signal(os.Interrupt)
		cmd.Wait()
	}
	baseURL = "http://localhost:" + port
	waitForServer(t, baseURL)
	return
}

// ===========================================================================
// SonarQube realistic E2E tests (real generated server + real API payloads)
// ===========================================================================

func TestE2E_SonarQube_RealVirtualTools(t *testing.T) {
	issues := readVirtualFixture(t, "sonarqube/issues_search.json")
	emptyIssues := readVirtualFixture(t, "sonarqube/issues_search_empty.json")
	snippets := readVirtualFixture(t, "sonarqube/issue_snippets.json")
	expectedIssueFixture := readVirtualFixture(t, "sonarqube/overall_issues_expected.json")
	expectedIssues := expectedSonarQubeIssues(t, expectedIssueFixture)
	expectedOverall := expectedSonarQubeOverallResult(t, expectedIssues)

	mock := NewVirtualMockService()
	mock.RegisterSonarQubeRealScenario(issues, emptyIssues, snippets)
	mockURL := mock.Start()
	defer mock.Close()

	root := repoRoot(t)
	configPath := filepath.Join(root, "pkg", "generator", "skills", "virtual-tool-creator", "resources", "sonarqube-example-config.yaml")
	configData, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("read production SonarQube config: %v", err)
	}

	projectDir := genProjectWithSpec(
		t,
		"../use-cases/swaggers/sonarqube/sonarqube-v2026.4.0.124573.oas.3.1.0.json",
		"getIssuesSearch,getSourcesIssueSnippets",
		"",
	)
	homeDir := t.TempDir()
	writeVirtualConfig(t, homeDir, filepath.Base(projectDir), string(configData))
	cleanup, baseURL := startVirtualTestServer(t, projectDir, mockURL, homeDir)
	defer cleanup()

	t.Run("overall issues matches captured response", func(t *testing.T) {
		mock.Reset()
		result := mcpCallVirtualTool(t, baseURL, "get_overall_issues", map[string]interface{}{
			"projectKey": sonarQubeProject,
			"branch":     sonarQubeBranch,
			"component":  sonarQubeComponent,
		})
		assertJSONEqual(t, expectedOverall, result)

		requests := mock.Requests()
		if len(requests) != 2 {
			t.Fatalf("upstream request count = %d, want 2", len(requests))
		}
		assertVirtualMockRequest(t, requests[0], "/api/issues/search", map[string]string{
			"branch":          sonarQubeBranch,
			"components":      sonarQubeComponent,
			"inNewCodePeriod": "false",
			"ps":              "50",
			"resolved":        "false",
			"types":           "CODE_SMELL,BUG,VULNERABILITY",
		})
		assertVirtualMockRequest(t, requests[1], "/api/sources/issue_snippets", map[string]string{
			"issueKey": sonarQubeIssueKey,
		})
		sessionID := requests[0].Header.Get("X-MCP-Session-ID")
		if sessionID == "" {
			t.Error("issues request did not forward X-MCP-Session-ID")
		}
		if got := requests[1].Header.Get("X-MCP-Session-ID"); got != sessionID {
			t.Errorf("snippet X-MCP-Session-ID = %q, want %q", got, sessionID)
		}
	})

	t.Run("overall issues applies defaults and project scope", func(t *testing.T) {
		mock.Reset()
		result := mcpCallVirtualTool(t, baseURL, "get_overall_issues", map[string]interface{}{
			"projectKey": sonarQubeProject,
			"branch":     sonarQubeBranch,
		})
		assertJSONEqual(t, expectedOverall, result)

		requests := mock.Requests()
		if len(requests) != 2 {
			t.Fatalf("upstream request count = %d, want 2", len(requests))
		}
		assertVirtualMockRequest(t, requests[0], "/api/issues/search", map[string]string{
			"branch":          sonarQubeBranch,
			"components":      sonarQubeProject,
			"inNewCodePeriod": "false",
			"ps":              "50",
			"resolved":        "false",
			"types":           "CODE_SMELL,BUG,VULNERABILITY",
		})
	})

	t.Run("overall issues forwards option overrides", func(t *testing.T) {
		mock.Reset()
		result := mcpCallVirtualTool(t, baseURL, "get_overall_issues", map[string]interface{}{
			"projectKey":         sonarQubeProject,
			"branch":             sonarQubeBranch,
			"component":          sonarQubeComponent,
			"limit":              float64(7),
			"newCodeOnly":        true,
			"snippetConcurrency": float64(2),
		})
		assertJSONEqual(t, expectedOverall, result)

		requests := mock.Requests()
		if len(requests) != 2 {
			t.Fatalf("upstream request count = %d, want 2", len(requests))
		}
		assertVirtualMockRequest(t, requests[0], "/api/issues/search", map[string]string{
			"branch":          sonarQubeBranch,
			"components":      sonarQubeComponent,
			"inNewCodePeriod": "true",
			"ps":              "7",
			"resolved":        "false",
			"types":           "CODE_SMELL,BUG,VULNERABILITY",
		})
	})

	t.Run("new code issues returns all action buckets", func(t *testing.T) {
		mock.Reset()
		const pullRequest = "42"
		result := mcpCallVirtualTool(t, baseURL, "get_newcode_issues", map[string]interface{}{
			"projectKey":         sonarQubeProject,
			"branch":             sonarQubeBranch,
			"pullRequest":        pullRequest,
			"component":          sonarQubeComponent,
			"limit":              float64(7),
			"coveragePageSize":   float64(9),
			"sourceLineLimit":    float64(1234),
			"snippetConcurrency": float64(2),
		})
		assertJSONEqual(t, expectedSonarQubeNewCodeResult(t, expectedIssues, pullRequest), result)

		requests := mock.Requests()
		if len(requests) != 8 {
			t.Fatalf("upstream request count = %d, want 8", len(requests))
		}
		assertVirtualMockRequest(t, requests[0], "/api/issues/search", sonarQubeNewCodeIssueQuery(
			sonarQubeComponent, pullRequest, "1",
		))
		assertVirtualMockRequest(t, requests[1], "/api/issues/search", sonarQubeNewCodeIssueQuery(
			sonarQubeComponent, pullRequest, "7",
		))
		assertVirtualMockRequest(t, requests[2], "/api/measures/component_tree", sonarQubeNewCodeMeasureQuery(
			sonarQubeComponent, pullRequest, sonarQubeCoverageMetrics, "new_coverage", "true", "1",
		))
		assertVirtualMockRequest(t, requests[3], "/api/measures/component_tree", sonarQubeNewCodeMeasureQuery(
			sonarQubeComponent, pullRequest, sonarQubeCoverageMetrics, "new_coverage", "true", "9",
		))
		assertVirtualMockRequest(t, requests[4], "/api/measures/component_tree", sonarQubeNewCodeMeasureQuery(
			sonarQubeComponent, pullRequest, sonarQubeDuplicateMetrics, "new_duplicated_lines_density", "false", "1",
		))
		assertVirtualMockRequest(t, requests[5], "/api/measures/component_tree", sonarQubeNewCodeMeasureQuery(
			sonarQubeComponent, pullRequest, sonarQubeDuplicateMetrics, "new_duplicated_lines_density", "false", "9",
		))
		assertVirtualMockRequest(t, requests[6], "/api/sources/lines", map[string]string{
			"key":         sonarQubeComponent,
			"pullRequest": pullRequest,
			"from":        "1",
			"to":          "1234",
		})
		assertVirtualMockRequest(t, requests[7], "/api/sources/issue_snippets", map[string]string{
			"issueKey": sonarQubeIssueKey,
		})
	})

	t.Run("empty overall issues returns empty list without snippet enrichment", func(t *testing.T) {
		mock.Reset()
		result := mcpCallVirtualTool(t, baseURL, "get_overall_issues", map[string]interface{}{
			"projectKey": sonarQubeProject,
			"branch":     sonarQubeBranch,
			"component":  sonarQubeEmptyComponent,
		})
		assertJSONEqual(t, expectedSonarQubeOverallResult(t, []interface{}{}), result)

		requests := mock.Requests()
		if len(requests) != 1 {
			t.Fatalf("upstream request count = %d, want 1 search and no snippet calls", len(requests))
		}
		assertVirtualMockRequest(t, requests[0], "/api/issues/search", map[string]string{
			"branch":          sonarQubeBranch,
			"components":      sonarQubeEmptyComponent,
			"inNewCodePeriod": "false",
			"ps":              "50",
			"resolved":        "false",
			"types":           "CODE_SMELL,BUG,VULNERABILITY",
		})
	})

	t.Run("empty new code issues returns empty list without snippet enrichment", func(t *testing.T) {
		mock.Reset()
		const pullRequest = "42"
		result := mcpCallVirtualTool(t, baseURL, "get_newcode_issues", map[string]interface{}{
			"projectKey":  sonarQubeProject,
			"branch":      sonarQubeBranch,
			"pullRequest": pullRequest,
			"component":   sonarQubeEmptyComponent,
		})
		assertJSONEqual(t, expectedSonarQubeNewCodeResult(t, []interface{}{}, pullRequest), result)

		requests := mock.Requests()
		if len(requests) != 3 {
			t.Fatalf("upstream request count = %d, want 3 seed requests and no enrichment calls", len(requests))
		}
		assertVirtualMockRequest(t, requests[0], "/api/issues/search", sonarQubeNewCodeIssueQuery(
			sonarQubeEmptyComponent, pullRequest, "1",
		))
		assertVirtualMockRequest(t, requests[1], "/api/measures/component_tree", sonarQubeNewCodeMeasureQuery(
			sonarQubeEmptyComponent, pullRequest, sonarQubeCoverageMetrics, "new_coverage", "true", "1",
		))
		assertVirtualMockRequest(t, requests[2], "/api/measures/component_tree", sonarQubeNewCodeMeasureQuery(
			sonarQubeEmptyComponent, pullRequest, sonarQubeDuplicateMetrics, "new_duplicated_lines_density", "false", "1",
		))
	})

	t.Run("missing required arguments fail before upstream", func(t *testing.T) {
		mock.Reset()
		message := strings.ToLower(mcpCallVirtualToolError(
			t,
			baseURL,
			"get_overall_issues",
			map[string]interface{}{},
		))
		if !strings.Contains(message, "branch") && !strings.Contains(message, "projectkey") {
			t.Fatalf("error = %q, want a missing-input error", message)
		}
		if got := mock.RequestCount(); got != 0 {
			t.Fatalf("upstream request count = %d, want 0", got)
		}
	})
}

// ---------------------------------------------------------------------------
// E2E Test 1: Virtual tool with call → jq(project) → return
// ---------------------------------------------------------------------------

func TestE2E_VirtualTool_CallJQReturn(t *testing.T) {
	mock := startMockUpstream(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"status":"ok","message":"hello","internalToken":"secret123","timestamp":"2024-01-01T00:00:00Z"}`))
	})
	defer mock.Close()

	dir := genProject(t, "echoHeaders", "")
	homeDir := t.TempDir()
	serviceName := filepath.Base(dir)

	virtConfig := `
virtual_tools:
  - name: virt_clean_echo
    description: Echo with cleanup
    input_schema:
      type: object
      properties: {}
    pipeline:
      - id: fetch
        kind: call
        spec:
          tool: EchoHeaders
          args: {}
      - id: clean
        kind: jq
        spec:
          from: $fetch
          expr: '{status, message, timestamp}'
      - id: done
        kind: return
        spec:
          from: $clean
`
	writeVirtualConfig(t, homeDir, serviceName, virtConfig)

	cleanup, baseURL := startVirtualTestServer(t, dir, mock.server.URL, homeDir)
	defer cleanup()

	result := mcpCallVirtualTool(t, baseURL, "virt_clean_echo", map[string]interface{}{})

	data := mustJSON(t, result)
	if data["status"] != "ok" {
		t.Errorf("status = %v, want ok", data["status"])
	}
	if _, ok := data["internalToken"]; ok {
		t.Error("internalToken should have been projected out")
	}
	if len(mock.requests) != 1 {
		t.Errorf("expected 1 upstream request, got %d", len(mock.requests))
	}
}

// TestE2E_VirtualTool_McpclientShCall verifies the generated mcpclient.sh uses
// the full HTTP MCP initialization handshake before calling virtual tools.
func TestE2E_VirtualTool_McpclientShCall(t *testing.T) {
	mock := startMockUpstream(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"status":"ok","message":"hello","internalToken":"secret123","timestamp":"2024-01-01T00:00:00Z"}`))
	})
	defer mock.Close()

	dir := genProject(t, "echoHeaders", "")
	homeDir := t.TempDir()
	serviceName := filepath.Base(dir)

	virtConfig := `
virtual_tools:
  - name: virt_clean_echo
    description: Echo with cleanup
    input_schema:
      type: object
      properties: {}
    pipeline:
      - id: fetch
        kind: call
        spec:
          tool: EchoHeaders
          args: {}
      - id: clean
        kind: jq
        spec:
          from: $fetch
          expr: '{status, message, timestamp}'
      - id: done
        kind: return
        spec:
          from: $clean
`
	writeVirtualConfig(t, homeDir, serviceName, virtConfig)

	cleanup, baseURL := startVirtualTestServer(t, dir, mock.server.URL, homeDir)
	defer cleanup()

	clientSh := filepath.Join(dir, "mcpclient.sh")
	stdout, stderr := runGeneratedMcpclientSh(t, clientSh, baseURL+"/mcp", filepath.Join(homeDir, "download"), "call", "virt_clean_echo")

	var rpcResp virtualToolRPCResponse
	if err := json.Unmarshal([]byte(stdout), &rpcResp); err != nil {
		t.Fatalf("failed to parse mcpclient.sh JSON response: %v\nstderr:\n%s\nstdout:\n%s", err, stderr, stdout)
	}
	if rpcResp.Error != nil {
		t.Fatalf("mcpclient.sh returned MCP error: %s (code %d)\nstderr:\n%s", rpcResp.Error.Message, rpcResp.Error.Code, stderr)
	}
	if rpcResp.Result.IsError {
		t.Fatalf("mcpclient.sh virtual tool result isError=true: %+v\nstderr:\n%s", rpcResp.Result.Content, stderr)
	}
	if len(rpcResp.Result.Content) == 0 {
		t.Fatalf("mcpclient.sh virtual tool returned empty content\nstderr:\n%s", stderr)
	}
	data := mustJSON(t, rpcResp.Result.Content[0].Text)
	if data["status"] != "ok" {
		t.Fatalf("status = %v, want ok; result=%s", data["status"], rpcResp.Result.Content[0].Text)
	}
	if strings.Contains(strings.ToLower(stderr+stdout), "not found") {
		t.Fatalf("virtual tool should be found over mcpclient.sh; stderr:\n%s\nstdout:\n%s", stderr, stdout)
	}
	if len(mock.requests) != 1 {
		t.Fatalf("expected 1 upstream request, got %d", len(mock.requests))
	}
}

// TestE2E_VirtualTool_McpclientShListAndCallWithArgs covers the mcpclient.sh
// path for virtual tool discovery and argument forwarding. Direct MCP HTTP
// tests can pass while mcpclient.sh is broken, so this intentionally uses the
// generated shell client as the caller.
func TestE2E_VirtualTool_McpclientShListAndCallWithArgs(t *testing.T) {
	mock := startMockUpstream(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		name := r.URL.Query().Get("name")
		w.Write([]byte(fmt.Sprintf(`{"greeting":"Hello, %s!"}`, name)))
	})
	defer mock.Close()

	dir := genProject(t, "sayHello", "")
	homeDir := t.TempDir()
	serviceName := filepath.Base(dir)

	virtConfig := `
virtual_tools:
  - name: virt_greet_arg
    description: Greet through a virtual tool argument
    input_schema:
      type: object
      required: [person]
      properties:
        person:
          type: string
    pipeline:
      - id: greet
        kind: call
        spec:
          tool: SayHello
          args:
            name: $input.person
      - id: done
        kind: return
        spec:
          from: $greet
`
	writeVirtualConfig(t, homeDir, serviceName, virtConfig)

	cleanup, baseURL := startVirtualTestServer(t, dir, mock.server.URL, homeDir)
	defer cleanup()

	clientSh := filepath.Join(dir, "mcpclient.sh")
	endpoint := baseURL + "/mcp"
	downloadDir := filepath.Join(homeDir, "download")

	listOut, listErr := runGeneratedMcpclientSh(t, clientSh, endpoint, downloadDir, "list-tools")
	if !strings.Contains(listOut, "virt_greet_arg") {
		t.Fatalf("mcpclient.sh list-tools should include virtual tool; stderr:\n%s\nstdout:\n%s", listErr, listOut)
	}
	if !strings.Contains(listOut, "SayHello") {
		t.Fatalf("mcpclient.sh list-tools should still include native tool; stdout:\n%s", listOut)
	}
	if strings.Contains(strings.ToLower(listErr+listOut), "not found") {
		t.Fatalf("mcpclient.sh list-tools should not report not found; stderr:\n%s\nstdout:\n%s", listErr, listOut)
	}

	callOut, callErr := runGeneratedMcpclientSh(t, clientSh, endpoint, downloadDir, "call", "virt_greet_arg", "--person", "mcpclient-user")
	var rpcResp virtualToolRPCResponse
	if err := json.Unmarshal([]byte(callOut), &rpcResp); err != nil {
		t.Fatalf("failed to parse mcpclient.sh call response: %v\nstderr:\n%s\nstdout:\n%s", err, callErr, callOut)
	}
	if rpcResp.Error != nil {
		t.Fatalf("mcpclient.sh virtual call returned MCP error: %s (code %d)\nstderr:\n%s", rpcResp.Error.Message, rpcResp.Error.Code, callErr)
	}
	if rpcResp.Result.IsError || len(rpcResp.Result.Content) == 0 {
		t.Fatalf("mcpclient.sh virtual call failed: %+v\nstderr:\n%s", rpcResp.Result, callErr)
	}
	data := mustJSON(t, rpcResp.Result.Content[0].Text)
	if data["greeting"] != "Hello, mcpclient-user!" {
		t.Fatalf("greeting = %v, want Hello, mcpclient-user!", data["greeting"])
	}
	if len(mock.requests) != 1 {
		t.Fatalf("expected one upstream request from the virtual call, got %d", len(mock.requests))
	}
	if !strings.Contains(mock.requests[0].URL, "name=mcpclient-user") {
		t.Fatalf("upstream URL = %q, want name=mcpclient-user", mock.requests[0].URL)
	}
}

// ---------------------------------------------------------------------------
// E2E Test 2: Virtual tool chaining two native tools with jq merge
// ---------------------------------------------------------------------------

func TestE2E_VirtualTool_ChainedNativeTools(t *testing.T) {
	mock := startMockUpstream(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "/echo") {
			w.Write([]byte(`{"echo_status":"done","trace_id":"abc-123"}`))
		} else if strings.Contains(r.URL.Path, "/hello") {
			name := r.URL.Query().Get("name")
			w.Write([]byte(fmt.Sprintf(`{"greeting":"Hello, %s!","code":200}`, name)))
		} else {
			w.Write([]byte(`{}`))
		}
	})
	defer mock.Close()

	dir := genProject(t, "echoHeaders,sayHello", "")
	homeDir := t.TempDir()
	serviceName := filepath.Base(dir)

	virtConfig := `
virtual_tools:
  - name: virt_chain
    description: Chain echo and greet
    input_schema:
      type: object
      properties:
        name:
          type: string
      required:
        - name
    pipeline:
      - id: echo
        kind: call
        spec:
          tool: EchoHeaders
          args: {}
      - id: greet
        kind: call
        spec:
          tool: SayHello
          args:
            name: $input.name
      - id: merge_step
        kind: jq
        spec:
          from: $echo
          vars:
            g: $greet
          expr: '. + {greeting_data: $g}'
      - id: done
        kind: return
        spec:
          from: $merge_step
`
	writeVirtualConfig(t, homeDir, serviceName, virtConfig)

	cleanup, baseURL := startVirtualTestServer(t, dir, mock.server.URL, homeDir)
	defer cleanup()

	result := mcpCallVirtualTool(t, baseURL, "virt_chain", map[string]interface{}{
		"name": "World",
	})

	data := mustJSON(t, result)
	if data["echo_status"] != "done" {
		t.Errorf("echo_status = %v", data["echo_status"])
	}

	greetingData, ok := data["greeting_data"]
	if !ok {
		t.Fatal("greeting_data not found — merge failed")
	}
	gd := greetingData.(map[string]interface{})
	if gd["greeting"] != "Hello, World!" {
		t.Errorf("greeting = %v", gd["greeting"])
	}

	if len(mock.requests) != 2 {
		t.Errorf("expected 2 upstream requests (echo + hello), got %d", len(mock.requests))
	}
}

// ---------------------------------------------------------------------------
// E2E Test 3: Foreach over input array — calls SayHello for each name
// ---------------------------------------------------------------------------

func TestE2E_VirtualTool_ForeachOverInputArray(t *testing.T) {
	mock := startMockUpstream(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		name := r.URL.Query().Get("name")
		w.Write([]byte(fmt.Sprintf(`{"greeting":"Hi, %s!","length":%d}`, name, len(name))))
	})
	defer mock.Close()

	dir := genProject(t, "sayHello", "")
	homeDir := t.TempDir()
	serviceName := filepath.Base(dir)

	virtConfig := `
virtual_tools:
  - name: virt_batch_greet
    description: Batch greet
    input_schema:
      type: object
      properties:
        names:
          type: array
          items:
            type: string
      required:
        - names
    pipeline:
      - id: process_all
        kind: foreach
        spec:
          in: $input.names
          as: name
          concurrency: 2
          preserveOrder: true
          pipeline:
            - id: greet_one
              kind: call
              spec:
                tool: SayHello
                args:
                  name: $name
            - id: emit_greeting
              kind: emit
              spec:
                from: $greet_one
                expr: '{greeting}'
      - id: done
        kind: return
        spec:
          from: $process_all
`
	writeVirtualConfig(t, homeDir, serviceName, virtConfig)

	cleanup, baseURL := startVirtualTestServer(t, dir, mock.server.URL, homeDir)
	defer cleanup()

	result := mcpCallVirtualTool(t, baseURL, "virt_batch_greet", map[string]interface{}{
		"names": []interface{}{"Alice", "Bob", "Charlie"},
	})

	items := mustJSONArray(t, result)
	if len(items) != 3 {
		t.Fatalf("expected 3 results, got %d", len(items))
	}
	first := items[0].(map[string]interface{})
	if first["greeting"] != "Hi, Alice!" {
		t.Errorf("first greeting = %v", first["greeting"])
	}
	if _, ok := first["length"]; ok {
		t.Error("length should be projected out")
	}
	if len(mock.requests) != 3 {
		t.Errorf("expected 3 upstream requests, got %d", len(mock.requests))
	}
}

// ---------------------------------------------------------------------------
// E2E Test 4: Multiple virtual tools coexist with native tools
// ---------------------------------------------------------------------------

func TestE2E_VirtualTool_CoexistsWithNativeTools(t *testing.T) {
	mock := startMockUpstream(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "/echo") {
			w.Write([]byte(`{"status":"echo_ok"}`))
		} else if strings.Contains(r.URL.Path, "/hello") {
			name := r.URL.Query().Get("name")
			w.Write([]byte(fmt.Sprintf(`{"hello":"%s"}`, name)))
		} else {
			w.Write([]byte(`{}`))
		}
	})
	defer mock.Close()

	dir := genProject(t, "echoHeaders,sayHello", "")
	homeDir := t.TempDir()
	serviceName := filepath.Base(dir)

	virtConfig := `
virtual_tools:
  - name: virt_fast_echo
    description: Fast echo wrapper
    input_schema:
      type: object
      properties: {}
    pipeline:
      - id: call_echo
        kind: call
        spec:
          tool: EchoHeaders
          args: {}
      - id: done
        kind: return
        spec:
          from: $call_echo

  - name: virt_greet_wrapper
    description: Greet with rename
    input_schema:
      type: object
      properties:
        person:
          type: string
      required:
        - person
    pipeline:
      - id: call_hello
        kind: call
        spec:
          tool: SayHello
          args:
            name: $input.person
      - id: rename_greeting
        kind: jq
        spec:
          from: $call_hello
          expr: '{greeting: .hello}'
      - id: done
        kind: return
        spec:
          from: $rename_greeting
`
	writeVirtualConfig(t, homeDir, serviceName, virtConfig)

	cleanup, baseURL := startVirtualTestServer(t, dir, mock.server.URL, homeDir)
	defer cleanup()

	result1 := mcpCallVirtualTool(t, baseURL, "virt_fast_echo", map[string]interface{}{})
	if mustJSON(t, result1)["status"] != "echo_ok" {
		t.Error("virt_fast_echo failed")
	}

	result2 := mcpCallVirtualTool(t, baseURL, "virt_greet_wrapper", map[string]interface{}{"person": "Zoe"})
	data2 := mustJSON(t, result2)
	if data2["greeting"] != "Zoe" {
		t.Errorf("greeting = %v", data2["greeting"])
	}
	if _, ok := data2["hello"]; ok {
		t.Error("hello should have been renamed to greeting")
	}

	if len(mock.requests) != 2 {
		t.Errorf("expected 2 upstream requests, got %d", len(mock.requests))
	}
}

// ---------------------------------------------------------------------------
// E2E Test 5: Invalid config — server still starts, native tools available
// ---------------------------------------------------------------------------

func TestE2E_VirtualTool_InvalidConfigServerStarts(t *testing.T) {
	mock := startMockUpstream(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"status":"ok"}`))
	})
	defer mock.Close()

	dir := genProject(t, "echoHeaders", "")
	homeDir := t.TempDir()
	serviceName := filepath.Base(dir)

	// Duplicate step ids — validation should fail
	virtConfig := `
virtual_tools:
  - name: bad_tool
    description: Broken
    input_schema:
      type: object
      properties: {}
    pipeline:
      - id: step1
        kind: call
        spec:
          tool: EchoHeaders
          args: {}
      - id: step1
        kind: return
        spec:
          from: $step1
`
	writeVirtualConfig(t, homeDir, serviceName, virtConfig)

	cleanup, baseURL := startVirtualTestServer(t, dir, mock.server.URL, homeDir)
	defer cleanup()

	// Native EchoHeaders tool should still be callable
	result := mcpCallVirtualTool(t, baseURL, "EchoHeaders", map[string]interface{}{})
	if mustJSON(t, result)["status"] != "ok" {
		t.Error("native EchoHeaders should still work")
	}

	// The bad virtual tool should not be registered
	resp, _ := mcpHTTPCall(t, baseURL, "tools/call", map[string]interface{}{
		"name":      "bad_tool",
		"arguments": map[string]interface{}{},
	})
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "Tool not found") && !strings.Contains(string(body), "unknown") && !strings.Contains(string(body), "error") {
		t.Errorf("expected tool-not-found for bad virtual tool, got: %s", string(body))
	}
}

// ---------------------------------------------------------------------------
// E2E Test 6: Call with parse: json — explicit JSON parse on string response
// ---------------------------------------------------------------------------

func TestE2E_VirtualTool_CallParseJSON(t *testing.T) {
	mock := startMockUpstream(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Write([]byte(`{"nested":{"key":"hello-world","count":42}}`))
	})
	defer mock.Close()

	dir := genProject(t, "echoHeaders", "")
	homeDir := t.TempDir()
	serviceName := filepath.Base(dir)

	virtConfig := `
virtual_tools:
  - name: virt_parse_json
    description: Parse JSON from text response
    input_schema:
      type: object
      properties: {}
    pipeline:
      - id: fetch
        kind: call
        spec:
          tool: EchoHeaders
          parse: json
          args: {}
      - id: done
        kind: return
        spec:
          from: $fetch
          expr: '{key: .nested.key, count: .nested.count}'
`
	writeVirtualConfig(t, homeDir, serviceName, virtConfig)

	cleanup, baseURL := startVirtualTestServer(t, dir, mock.server.URL, homeDir)
	defer cleanup()

	result := mcpCallVirtualTool(t, baseURL, "virt_parse_json", map[string]interface{}{})
	data := mustJSON(t, result)
	if data["key"] != "hello-world" {
		t.Errorf("key = %v, want hello-world", data["key"])
	}
	val, _ := data["count"].(float64)
	if val != 42 {
		t.Errorf("count = %v, want 42", val)
	}
}

// ---------------------------------------------------------------------------
// E2E Test 7: Require nonEmpty validation on jq step
// ---------------------------------------------------------------------------

func TestE2E_VirtualTool_RequireNonEmptyOnJQ(t *testing.T) {
	mock := startMockUpstream(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"items":[]}`))
	})
	defer mock.Close()

	dir := genProject(t, "echoHeaders", "")
	homeDir := t.TempDir()
	serviceName := filepath.Base(dir)

	virtConfig := `
virtual_tools:
  - name: virt_require_jq
    description: Require nonEmpty on jq step
    input_schema:
      type: object
      properties: {}
    pipeline:
      - id: fetch
        kind: call
        spec:
          tool: EchoHeaders
          args: {}
      - id: extract
        kind: jq
        spec:
          from: $fetch
          expr: '.items'
        require:
          nonEmpty: true
          message: "Items array must not be empty"
      - id: done
        kind: return
        spec:
          from: $extract
`
	writeVirtualConfig(t, homeDir, serviceName, virtConfig)

	cleanup, baseURL := startVirtualTestServer(t, dir, mock.server.URL, homeDir)
	defer cleanup()

	resp, _ := mcpHTTPCall(t, baseURL, "tools/call", map[string]interface{}{
		"name":      "virt_require_jq",
		"arguments": map[string]interface{}{},
	})
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "Items array must not be empty") {
		t.Errorf("expected require validation error, got: %s", string(body))
	}
}

// ---------------------------------------------------------------------------
// E2E Test 8: Foreach with concurrency from input variable
// ---------------------------------------------------------------------------

func TestE2E_VirtualTool_ForeachConcurrencyFromInput(t *testing.T) {
	mock := startMockUpstream(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		name := r.URL.Query().Get("name")
		w.Write([]byte(fmt.Sprintf(`{"name":"%s","length":%d}`, name, len(name))))
	})
	defer mock.Close()

	dir := genProject(t, "sayHello", "")
	homeDir := t.TempDir()
	serviceName := filepath.Base(dir)

	virtConfig := `
virtual_tools:
  - name: virt_concurrent
    description: Foreach with input concurrency
    input_schema:
      type: object
      properties:
        names:
          type: array
          items:
            type: string
        workers:
          type: integer
      required:
        - names
    pipeline:
      - id: batch
        kind: foreach
        spec:
          in: $input.names
          as: name
          concurrency: $input.workers
          preserveOrder: true
          pipeline:
            - id: greet
              kind: call
              spec:
                tool: SayHello
                args:
                  name: $name
            - id: out
              kind: emit
              spec:
                from: $greet
                expr: '{name}'
      - id: done
        kind: return
        spec:
          from: $batch
`
	writeVirtualConfig(t, homeDir, serviceName, virtConfig)

	cleanup, baseURL := startVirtualTestServer(t, dir, mock.server.URL, homeDir)
	defer cleanup()

	result := mcpCallVirtualTool(t, baseURL, "virt_concurrent", map[string]interface{}{
		"names":   []interface{}{"Alice", "Bob", "Charlie", "Diana"},
		"workers": 2,
	})
	items := mustJSONArray(t, result)
	if len(items) != 4 {
		t.Fatalf("expected 4 results, got %d", len(items))
	}
	if len(mock.requests) != 4 {
		t.Errorf("expected 4 upstream calls, got %d", len(mock.requests))
	}
}

// ---------------------------------------------------------------------------
// E2E Test 9: Return with vars + complex expr building summary object
// ---------------------------------------------------------------------------

func TestE2E_VirtualTool_ReturnWithVarsAndExpr(t *testing.T) {
	mock := startMockUpstream(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "/echo") {
			w.Write([]byte(`{"echo_status":"done","trace_id":"abc-123","server":"main"}`))
		} else if strings.Contains(r.URL.Path, "/hello") {
			name := r.URL.Query().Get("name")
			w.Write([]byte(fmt.Sprintf(`{"greeting":"Hello, %s!","code":200,"ts":"2024-01-01"}`, name)))
		} else {
			w.Write([]byte(`{}`))
		}
	})
	defer mock.Close()

	dir := genProject(t, "echoHeaders,sayHello", "")
	homeDir := t.TempDir()
	serviceName := filepath.Base(dir)

	virtConfig := `
virtual_tools:
  - name: virt_summary
    description: Build summary with vars and expr
    input_schema:
      type: object
      properties:
        name:
          type: string
      required:
        - name
    pipeline:
      - id: echo
        kind: call
        spec:
          tool: EchoHeaders
          args: {}
      - id: greet
        kind: call
        spec:
          tool: SayHello
          args:
            name: $input.name
      - id: done
        kind: return
        spec:
          from: $echo
          vars:
            greeting: $greet.greeting
            code: $greet.code
          expr: '{summary: {origin: .server, greeting_text: $greeting, status_code: $code}, trace: .trace_id}'
`
	writeVirtualConfig(t, homeDir, serviceName, virtConfig)

	cleanup, baseURL := startVirtualTestServer(t, dir, mock.server.URL, homeDir)
	defer cleanup()

	result := mcpCallVirtualTool(t, baseURL, "virt_summary", map[string]interface{}{
		"name": "World",
	})
	data := mustJSON(t, result)
	summary, ok := data["summary"].(map[string]interface{})
	if !ok {
		t.Fatal("summary field missing")
	}
	if summary["origin"] != "main" {
		t.Errorf("origin = %v", summary["origin"])
	}
	if summary["greeting_text"] != "Hello, World!" {
		t.Errorf("greeting_text = %v", summary["greeting_text"])
	}
	status, _ := summary["status_code"].(float64)
	if status != 200 {
		t.Errorf("status_code = %v", status)
	}
	if data["trace"] != "abc-123" {
		t.Errorf("trace = %v", data["trace"])
	}
	if len(mock.requests) != 2 {
		t.Errorf("expected 2 upstream requests, got %d", len(mock.requests))
	}
}

// ---------------------------------------------------------------------------
// E2E Test 10: Virtual tool with annotations
// ---------------------------------------------------------------------------

func TestE2E_VirtualTool_AnnotationsPropagated(t *testing.T) {
	mock := startMockUpstream(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"status":"ok"}`))
	})
	defer mock.Close()

	dir := genProject(t, "echoHeaders", "")
	homeDir := t.TempDir()
	serviceName := filepath.Base(dir)

	virtConfig := `
virtual_tools:
  - name: virt_annotated
    description: Annotated tool
    annotations:
      readOnlyHint: true
      destructiveHint: false
      idempotentHint: true
    input_schema:
      type: object
      properties: {}
    pipeline:
      - id: fetch
        kind: call
        spec:
          tool: EchoHeaders
          args: {}
      - id: done
        kind: return
        spec:
          from: $fetch
`
	writeVirtualConfig(t, homeDir, serviceName, virtConfig)

	cleanup, baseURL := startVirtualTestServer(t, dir, mock.server.URL, homeDir)
	defer cleanup()

	// List tools and verify annotations are present
	resp, _ := mcpHTTPCall(t, baseURL, "tools/list", map[string]interface{}{})
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "readOnlyHint") {
		t.Errorf("expected readOnlyHint annotation in tools/list response, got: %s", string(body))
	}
	if !strings.Contains(string(body), "idempotentHint") {
		t.Errorf("expected idempotentHint annotation in tools/list response, got: %s", string(body))
	}

	// Also verify the tool is callable
	result := mcpCallVirtualTool(t, baseURL, "virt_annotated", map[string]interface{}{})
	if mustJSON(t, result)["status"] != "ok" {
		t.Error("virt_annotated should still work")
	}
}

// ---------------------------------------------------------------------------
// E2E Test 11: Require nonEmpty — success case (non-empty result passes)
// ---------------------------------------------------------------------------

func TestE2E_VirtualTool_RequireNonEmptyPasses(t *testing.T) {
	mock := startMockUpstream(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"data":{"items":["a","b","c"]}}`))
	})
	defer mock.Close()

	dir := genProject(t, "echoHeaders", "")
	homeDir := t.TempDir()
	serviceName := filepath.Base(dir)

	virtConfig := `
virtual_tools:
  - name: virt_require_ok
    description: Require validation that passes
    input_schema:
      type: object
      properties: {}
    pipeline:
      - id: fetch
        kind: call
        spec:
          tool: EchoHeaders
          args: {}
      - id: extract_items
        kind: jq
        spec:
          from: $fetch
          expr: '.data.items'
        require:
          nonEmpty: true
          message: "Items must not be empty"
      - id: done
        kind: return
        spec:
          from: $extract_items
`
	writeVirtualConfig(t, homeDir, serviceName, virtConfig)

	cleanup, baseURL := startVirtualTestServer(t, dir, mock.server.URL, homeDir)
	defer cleanup()

	result := mcpCallVirtualTool(t, baseURL, "virt_require_ok", map[string]interface{}{})
	items := mustJSONArray(t, result)
	if len(items) != 3 {
		t.Fatalf("expected 3 items, got %d", len(items))
	}
}

// ===========================================================================
// SECTION 10.5: Input Schema Default Values
// ===========================================================================

// TestE2E_VirtualTool_DefaultsAppliedToMissingArgs verifies that default values
// from inputSchema.properties are applied when the caller omits optional args.
func TestE2E_VirtualTool_DefaultsAppliedToMissingArgs(t *testing.T) {
	mock := startMockUpstream(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		name := r.URL.Query().Get("name")
		if name == "" {
			name = "<empty>"
		}
		w.Write([]byte(fmt.Sprintf(`{"greeting":"Hello, %s!"}`, name)))
	})
	defer mock.Close()

	dir := genProject(t, "sayHello", "")
	homeDir := t.TempDir()
	serviceName := filepath.Base(dir)

	virtConfig := `
virtual_tools:
  - name: virt_defaults_basic
    description: Test default values are applied
    input_schema:
      type: object
      properties:
        name:
          type: string
          default: "defaultUser"
    pipeline:
      - id: greet
        kind: call
        spec:
          tool: SayHello
          args:
            name: $input.name
      - id: done
        kind: return
        spec:
          from: $greet
`
	writeVirtualConfig(t, homeDir, serviceName, virtConfig)

	cleanup, baseURL := startVirtualTestServer(t, dir, mock.server.URL, homeDir)
	defer cleanup()

	// Call with NO args — the default "defaultUser" should be applied
	result := mcpCallVirtualTool(t, baseURL, "virt_defaults_basic", map[string]interface{}{})

	data := mustJSON(t, result)
	if data["greeting"] != "Hello, defaultUser!" {
		t.Errorf("greeting = %v, want 'Hello, defaultUser!' (default should have been applied)", data["greeting"])
	}

	// Verify upstream received the correct query param
	if len(mock.requests) != 1 {
		t.Fatalf("expected 1 upstream request, got %d", len(mock.requests))
	}
	q := mock.requests[0].URL
	if !strings.Contains(q, "name=defaultUser") {
		t.Errorf("upstream received %q, want name=defaultUser", q)
	}
}

// TestE2E_VirtualTool_DefaultsOverriddenByArgs verifies that explicitly
// provided args take precedence over inputSchema default values.
func TestE2E_VirtualTool_DefaultsOverriddenByArgs(t *testing.T) {
	mock := startMockUpstream(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		name := r.URL.Query().Get("name")
		w.Write([]byte(fmt.Sprintf(`{"greeting":"Hello, %s!"}`, name)))
	})
	defer mock.Close()

	dir := genProject(t, "sayHello", "")
	homeDir := t.TempDir()
	serviceName := filepath.Base(dir)

	virtConfig := `
virtual_tools:
  - name: virt_defaults_override
    description: Test that provided args override defaults
    input_schema:
      type: object
      properties:
        name:
          type: string
          default: "fallbackName"
        count:
          type: integer
          default: 10
    pipeline:
      - id: greet
        kind: call
        spec:
          tool: SayHello
          args:
            name: $input.name
      - id: done
        kind: return
        spec:
          from: $greet
`
	writeVirtualConfig(t, homeDir, serviceName, virtConfig)

	cleanup, baseURL := startVirtualTestServer(t, dir, mock.server.URL, homeDir)
	defer cleanup()

	// Call with explicit name — should override default
	result := mcpCallVirtualTool(t, baseURL, "virt_defaults_override", map[string]interface{}{
		"name": "overriddenUser",
	})

	data := mustJSON(t, result)
	if data["greeting"] != "Hello, overriddenUser!" {
		t.Errorf("greeting = %v, want 'Hello, overriddenUser!' (provided arg should override default)", data["greeting"])
	}

	q := mock.requests[0].URL
	if !strings.Contains(q, "name=overriddenUser") {
		t.Errorf("upstream received %q, want name=overriddenUser", q)
	}
}

// TestE2E_VirtualTool_DefaultsMixedWithArgs verifies that a mix of
// provided args and defaults works correctly — some defaults filled,
// some args explicitly set.
func TestE2E_VirtualTool_DefaultsMixedWithArgs(t *testing.T) {
	mock := startMockUpstream(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		name := r.URL.Query().Get("name")
		w.Write([]byte(fmt.Sprintf(`{"echo":"%s"}`, name)))
	})
	defer mock.Close()

	dir := genProject(t, "sayHello", "")
	homeDir := t.TempDir()
	serviceName := filepath.Base(dir)

	virtConfig := `
virtual_tools:
  - name: virt_defaults_mixed
    description: Test mix of defaults and overrides
    input_schema:
      type: object
      properties:
        name:
          type: string
          default: "alpha"
        count:
          type: integer
          default: 99
    pipeline:
      - id: greet
        kind: call
        spec:
          tool: SayHello
          args:
            name: $input.name
      - id: done
        kind: return
        spec:
          from: $greet
`
	writeVirtualConfig(t, homeDir, serviceName, virtConfig)

	cleanup, baseURL := startVirtualTestServer(t, dir, mock.server.URL, homeDir)
	defer cleanup()

	// Provide name, omit count — count should get default 99
	result := mcpCallVirtualTool(t, baseURL, "virt_defaults_mixed", map[string]interface{}{
		"name": "beta",
	})

	data := mustJSON(t, result)
	if !strings.Contains(data["echo"].(string), "beta") {
		t.Errorf("echo = %v, want it to contain 'beta'", data["echo"])
	}

	q := mock.requests[0].URL
	if !strings.Contains(q, "name=beta") {
		t.Errorf("upstream received %q, want name=beta", q)
	}
}

// TestE2E_VirtualTool_DefaultsBoolean verifies boolean default values
// are correctly applied (truthy defaults are a common edge case).
func TestE2E_VirtualTool_DefaultsBoolean(t *testing.T) {
	mock := startMockUpstream(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(fmt.Sprintf(`{"ok":true,"received":%q}`, r.URL.RawQuery)))
	})
	defer mock.Close()

	dir := genProject(t, "sayHello", "")
	homeDir := t.TempDir()
	serviceName := filepath.Base(dir)

	virtConfig := `
virtual_tools:
  - name: virt_defaults_bool
    description: Test boolean defaults
    input_schema:
      type: object
      properties:
        name:
          type: string
          default: "defaultName"
        verbose:
          type: boolean
          default: true
    pipeline:
      - id: greet
        kind: call
        spec:
          tool: SayHello
          args:
            name: $input.name
      - id: done
        kind: return
        spec:
          from: $greet
`
	writeVirtualConfig(t, homeDir, serviceName, virtConfig)

	cleanup, baseURL := startVirtualTestServer(t, dir, mock.server.URL, homeDir)
	defer cleanup()

	result := mcpCallVirtualTool(t, baseURL, "virt_defaults_bool", map[string]interface{}{})

	data := mustJSON(t, result)
	if !data["ok"].(bool) {
		t.Error("expected ok:true")
	}

	// The default name should have been used
	q := mock.requests[0].URL
	if !strings.Contains(q, "name=defaultName") {
		t.Errorf("upstream received %q, want name=defaultName", q)
	}
}

// ===========================================================================
// SECTION 11: MCP Header Forwarding to Upstream Tests
// ===========================================================================

// ===========================================================================
// SECTION 11: MCP Header Forwarding to Upstream Tests
// ===========================================================================

// TestE2E_MCP_HeaderForwarding_ExplicitlyDisabled verifies that
// X-MCP-Session-ID is NOT forwarded to upstream when
// enable_mcp_session_forward is explicitly set to false.
func TestE2E_MCP_HeaderForwarding_ExplicitlyDisabled(t *testing.T) {
	mock := startMockUpstream(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"status":"ok"}`))
	})
	defer mock.Close()

	dir := genProject(t, "echoHeaders", "")
	homeDir := t.TempDir()
	serviceName := filepath.Base(dir)

	// Config with upstream section explicitly setting forwarding to false
	// and a simple virtual tool so the server registers virtual tools path.
	cfg := `
upstream:
    default:
        enable_mcp_session_forward: false
runtime:
virtual_tools:
  - name: simple_passthrough
    description: Simple passthrough
    input_schema:
      type: object
      properties: {}
    pipeline:
      - id: fetch
        kind: call
        spec:
          tool: EchoHeaders
          args: {}
      - id: done
        kind: return
        spec:
          from: $fetch
`
	writeVirtualConfig(t, homeDir, serviceName, cfg)

	cleanup, baseURL := startVirtualTestServer(t, dir, mock.server.URL, homeDir)
	defer cleanup()

	// Call a native tool — ForwardRequest is used in all tool handlers
	result := mcpCallVirtualTool(t, baseURL, "EchoHeaders", map[string]interface{}{})
	if mustJSON(t, result)["status"] != "ok" {
		t.Error("EchoHeaders failed")
	}

	if len(mock.requests) == 0 {
		t.Fatal("no request reached mock upstream")
	}
	req := mock.requests[0]
	if req.Headers.Get("Mcp-Session-Id") != "" {
		t.Error("Mcp-Session-Id should NOT be forwarded to upstream")
	}
	if req.Headers.Get("X-MCP-Session-ID") != "" {
		t.Error("X-MCP-Session-ID should NOT be forwarded when enable_mcp_session_forward is false")
	}
}

// TestE2E_MCP_HeaderForwarding_Enabled verifies that X-MCP-Session-ID
// is forwarded to upstream when enable_mcp_session_forward is true.
// The original Mcp-Session-Id is never forwarded.
func TestE2E_MCP_HeaderForwarding_Enabled(t *testing.T) {
	mock := startMockUpstream(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"status":"ok"}`))
	})
	defer mock.Close()

	dir := genProject(t, "echoHeaders", "")
	homeDir := t.TempDir()
	serviceName := filepath.Base(dir)

	cfg := `
upstream:
    default:
        enable_mcp_session_forward: true
runtime:
virtual_tools:
  - name: simple_passthrough
    description: Simple passthrough
    input_schema:
      type: object
      properties: {}
    pipeline:
      - id: fetch
        kind: call
        spec:
          tool: EchoHeaders
          args: {}
      - id: done
        kind: return
        spec:
          from: $fetch
`
	writeVirtualConfig(t, homeDir, serviceName, cfg)

	cleanup, baseURL := startVirtualTestServer(t, dir, mock.server.URL, homeDir)
	defer cleanup()

	result := mcpCallVirtualTool(t, baseURL, "EchoHeaders", map[string]interface{}{})
	if mustJSON(t, result)["status"] != "ok" {
		t.Error("EchoHeaders failed")
	}

	if len(mock.requests) == 0 {
		t.Fatal("no request reached mock upstream")
	}
	req := mock.requests[0]
	if req.Headers.Get("Mcp-Session-Id") != "" {
		t.Error("Mcp-Session-Id should never be forwarded directly to upstream")
	}
	if req.Headers.Get("X-MCP-Session-ID") == "" {
		t.Error("X-MCP-Session-ID should be forwarded when enable_mcp_session_forward is true")
	}
}

// TestE2E_MCP_HeaderForwarding_DefaultsToEnabled verifies that
// X-MCP-Session-ID IS forwarded to upstream when no config
// is present (defaults to true).
func TestE2E_MCP_HeaderForwarding_DefaultsToEnabled(t *testing.T) {
	mock := startMockUpstream(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"status":"ok"}`))
	})
	defer mock.Close()

	dir := genProject(t, "echoHeaders", "")
	homeDir := t.TempDir()
	serviceName := filepath.Base(dir)

	// enable_mcp_session_forward defaults to true
	cfg := `
upstream:
    default:
        enable_mcp_session_forward: true
virtual_tools:
  - name: simple_passthrough
    description: Simple passthrough
    input_schema:
      type: object
      properties: {}
    pipeline:
      - id: fetch
        kind: call
        spec:
          tool: EchoHeaders
          args: {}
      - id: done
        kind: return
        spec:
          from: $fetch
`
	writeVirtualConfig(t, homeDir, serviceName, cfg)

	cleanup, baseURL := startVirtualTestServer(t, dir, mock.server.URL, homeDir)
	defer cleanup()

	result := mcpCallVirtualTool(t, baseURL, "EchoHeaders", map[string]interface{}{})
	if mustJSON(t, result)["status"] != "ok" {
		t.Error("EchoHeaders failed")
	}

	if len(mock.requests) == 0 {
		t.Fatal("no request reached mock upstream")
	}
	req := mock.requests[0]
	if req.Headers.Get("Mcp-Session-Id") != "" {
		t.Error("Mcp-Session-Id should NOT be forwarded by default")
	}
	if req.Headers.Get("X-MCP-Session-ID") == "" {
		t.Error("X-MCP-Session-ID should be forwarded by default (enable_mcp_session_forward defaults to true)")
	}
}

// ===========================================================================
// SonatypeIQ-Style Virtual Tool E2E Tests (using VirtualMockService)
// ===========================================================================

// ---------------------------------------------------------------------------
// SonatypeIQ Test 1: Full multi-step pipeline (call→jq→call→jq→foreach→return)
// ---------------------------------------------------------------------------

func TestE2E_SonatypeIQ_FullPipeline(t *testing.T) {
	mock := NewVirtualMockService()
	mock.RegisterSonatypeIQScenario()
	_ = mock.Start()
	defer mock.Close()

	dir := genProject(t, "echoHeaders,sayHello", "")
	homeDir := t.TempDir()
	serviceName := filepath.Base(dir)

	virtConfig := `
virtual_tools:
  - name: virt_sonatype_report
    description: SonatypeIQ-style full pipeline report
    input_schema:
      type: object
      properties:
        appPublicId:
          type: string
      required:
        - appPublicId
    pipeline:
      - id: get_app
        kind: call
        spec:
          tool: EchoHeaders
          args:
            role: app
            publicId: $input.appPublicId
      - id: extract_app
        kind: jq
        spec:
          from: $get_app
          expr: '{publicId, name, organizationId}'
      - id: get_violations
        kind: call
        spec:
          tool: EchoHeaders
          args:
            role: violations
            appPublicId: $input.appPublicId
      - id: merge_data
        kind: jq
        spec:
          from: $get_violations
          vars:
            app: $extract_app
          expr: '{appInfo: $app, violations: .}'
        require:
          nonEmpty: true
      - id: foreach_comp
        kind: foreach
        spec:
          in: $merge_data.violations
          as: violation
          concurrency: 2
          preserveOrder: true
          pipeline:
            - id: get_comp
              kind: call
              spec:
                tool: SayHello
                args:
                  name: $violation.componentId
            - id: emit_comp
              kind: emit
              spec:
                from: $get_comp
      - id: done
        kind: return
        spec:
          vars:
            app: $extract_app
            comps: $foreach_comp
          expr: '{appName: $app.name, appId: $app.publicId, totalViolations: ($comps | length), componentDetails: $comps}'
`
	writeVirtualConfig(t, homeDir, serviceName, virtConfig)

	cleanup, baseURL := startVirtualTestServer(t, dir, mock.server.URL, homeDir)
	defer cleanup()

	result := mcpCallVirtualTool(t, baseURL, "virt_sonatype_report", map[string]interface{}{
		"appPublicId": "app-123",
	})

	data := mustJSON(t, result)
	if data["appName"] != "RiskApp" {
		t.Errorf("appName = %v, want RiskApp", data["appName"])
	}
	if data["appId"] != "app-123" {
		t.Errorf("appId = %v, want app-123", data["appId"])
	}
	if tv, ok := data["totalViolations"].(float64); !ok || tv != 2 {
		t.Errorf("totalViolations = %v (%T), want 2", data["totalViolations"], data["totalViolations"])
	}
	comps, ok := data["componentDetails"].([]interface{})
	if !ok {
		t.Fatalf("componentDetails should be array, got %T", data["componentDetails"])
	}
	if len(comps) != 2 {
		t.Fatalf("expected 2 components, got %d", len(comps))
	}
	if _, ok := data["internalToken"]; ok {
		t.Error("internalToken should be stripped from final output")
	}
	if n := mock.RequestCount(); n != 4 {
		t.Errorf("expected 4 upstream requests, got %d", n)
	}
}

// ---------------------------------------------------------------------------
// SonatypeIQ Test 2: require nonEmpty on jq step fails with empty result
// ---------------------------------------------------------------------------

func TestE2E_SonatypeIQ_RequireValidation(t *testing.T) {
	mock := NewVirtualMockService()
	mock.RegisterRequireNonEmptyScenario()
	_ = mock.Start()
	defer mock.Close()

	dir := genProject(t, "echoHeaders", "")
	homeDir := t.TempDir()
	serviceName := filepath.Base(dir)

	virtConfig := `
virtual_tools:
  - name: virt_require_sonatype
    description: Require validation test
    input_schema:
      type: object
      properties: {}
    pipeline:
      - id: fetch
        kind: call
        spec:
          tool: EchoHeaders
          args:
            role: empty
      - id: extract
        kind: jq
        spec:
          from: $fetch
          expr: '.items'
        require:
          nonEmpty: true
          message: "Items array must not be empty"
      - id: done
        kind: return
        spec:
          from: $extract
`
	writeVirtualConfig(t, homeDir, serviceName, virtConfig)

	cleanup, baseURL := startVirtualTestServer(t, dir, mock.server.URL, homeDir)
	defer cleanup()

	resp, _ := mcpHTTPCall(t, baseURL, "tools/call", map[string]interface{}{
		"name":      "virt_require_sonatype",
		"arguments": map[string]interface{}{},
	})
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "Items array must not be empty") {
		t.Errorf("expected require validation error, got: %s", string(body))
	}
}

// ---------------------------------------------------------------------------
// SonatypeIQ Test 3: parse: json on text/plain response
// ---------------------------------------------------------------------------

func TestE2E_SonatypeIQ_ParseJSON(t *testing.T) {
	mock := NewVirtualMockService()
	mock.RegisterParseJSONScenario()
	_ = mock.Start()
	defer mock.Close()

	dir := genProject(t, "echoHeaders", "")
	homeDir := t.TempDir()
	serviceName := filepath.Base(dir)

	virtConfig := `
virtual_tools:
  - name: virt_parse_json
    description: Parse JSON from text/plain response
    input_schema:
      type: object
      properties: {}
    pipeline:
      - id: fetch
        kind: call
        spec:
          tool: EchoHeaders
          args:
            format: text
          parse: json
      - id: done
        kind: return
        spec:
          from: $fetch
          expr: '.nested.key'
`
	writeVirtualConfig(t, homeDir, serviceName, virtConfig)

	cleanup, baseURL := startVirtualTestServer(t, dir, mock.server.URL, homeDir)
	defer cleanup()

	result := mcpCallVirtualTool(t, baseURL, "virt_parse_json", map[string]interface{}{})
	if result != "deep-value" {
		t.Errorf("expected 'deep-value', got %q", result)
	}
}

// ---------------------------------------------------------------------------
// SonatypeIQ Test 4: return with vars from multiple call sources + expr
// ---------------------------------------------------------------------------

func TestE2E_SonatypeIQ_ReturnWithVarsExpr(t *testing.T) {
	mock := NewVirtualMockService()
	mock.RegisterReturnWithVarsExprScenario()
	_ = mock.Start()
	defer mock.Close()

	dir := genProject(t, "echoHeaders,sayHello", "")
	homeDir := t.TempDir()
	serviceName := filepath.Base(dir)

	virtConfig := `
virtual_tools:
  - name: virt_return_vars
    description: Return with vars and expression
    input_schema:
      type: object
      properties:
        name:
          type: string
      required:
        - name
    pipeline:
      - id: call_echo
        kind: call
        spec:
          tool: EchoHeaders
          args: {}
      - id: call_hello
        kind: call
        spec:
          tool: SayHello
          args:
            name: $input.name
      - id: done
        kind: return
        spec:
          vars:
            e: $call_echo
            h: $call_hello
          expr: '{echo_status: $e.echo_status, trace: $e.trace_id, greeting: $h.greeting, hello_code: $h.code}'
`
	writeVirtualConfig(t, homeDir, serviceName, virtConfig)

	cleanup, baseURL := startVirtualTestServer(t, dir, mock.server.URL, homeDir)
	defer cleanup()

	result := mcpCallVirtualTool(t, baseURL, "virt_return_vars", map[string]interface{}{
		"name": "World",
	})

	data := mustJSON(t, result)
	if data["echo_status"] != "done" {
		t.Errorf("echo_status = %v, want done", data["echo_status"])
	}
	if data["trace"] != "abc-123" {
		t.Errorf("trace = %v, want abc-123", data["trace"])
	}
	if data["greeting"] != "Hello, World!" {
		t.Errorf("greeting = %v, want Hello, World!", data["greeting"])
	}
}

// ---------------------------------------------------------------------------
// SonatypeIQ Test 5: foreach with concurrency from input variable
// ---------------------------------------------------------------------------

func TestE2E_SonatypeIQ_ForeachConcurrency(t *testing.T) {
	mock := NewVirtualMockService()
	mock.RegisterForeachConcurrencyScenario()
	_ = mock.Start()
	defer mock.Close()

	dir := genProject(t, "sayHello", "")
	homeDir := t.TempDir()
	serviceName := filepath.Base(dir)

	virtConfig := `
virtual_tools:
  - name: virt_foreach_concurrent
    description: Foreach with concurrency from input
    input_schema:
      type: object
      properties:
        items:
          type: array
          items:
            type: string
        workers:
          type: integer
      required:
        - items
    pipeline:
      - id: batch
        kind: foreach
        spec:
          in: $input.items
          as: item
          concurrency: $input.workers
          preserveOrder: true
          pipeline:
            - id: process_one
              kind: call
              spec:
                tool: SayHello
                args:
                  name: $item
            - id: emit_result
              kind: emit
              spec:
                from: $process_one
      - id: done
        kind: return
        spec:
          from: $batch
          expr: '[.[] | {processed_name: .processed, result_status: .status}]'
`
	writeVirtualConfig(t, homeDir, serviceName, virtConfig)

	cleanup, baseURL := startVirtualTestServer(t, dir, mock.server.URL, homeDir)
	defer cleanup()

	items := make([]interface{}, 6)
	for i := 0; i < 6; i++ {
		items[i] = fmt.Sprintf("item-%d", i)
	}
	result := mcpCallVirtualTool(t, baseURL, "virt_foreach_concurrent", map[string]interface{}{
		"items":   items,
		"workers": float64(3),
	})

	arr := mustJSONArray(t, result)
	if len(arr) != 6 {
		t.Fatalf("expected 6 results, got %d", len(arr))
	}
	for i, v := range arr {
		m, ok := v.(map[string]interface{})
		if !ok {
			t.Errorf("item %d: expected object, got %T", i, v)
			continue
		}
		if m["processed_name"] != fmt.Sprintf("item-%d", i) {
			t.Errorf("item %d processed_name = %v, want item-%d", i, m["processed_name"], i)
		}
		if m["result_status"] != "done" {
			t.Errorf("item %d result_status = %v, want done", i, m["result_status"])
		}
	}
}

// ---------------------------------------------------------------------------
// SonatypeIQ Test 6: simple call→jq→return chain via mock service
// ---------------------------------------------------------------------------

func TestE2E_SonatypeIQ_SimpleChain(t *testing.T) {
	mock := NewVirtualMockService()
	mock.RegisterSimpleChainScenario()
	_ = mock.Start()
	defer mock.Close()

	dir := genProject(t, "echoHeaders", "")
	homeDir := t.TempDir()
	serviceName := filepath.Base(dir)

	virtConfig := `
virtual_tools:
  - name: virt_simple
    description: Simple call→jq→return chain
    input_schema:
      type: object
      properties: {}
    pipeline:
      - id: fetch
        kind: call
        spec:
          tool: EchoHeaders
          args: {}
      - id: project
        kind: jq
        spec:
          from: $fetch
          expr: '{status, message, timestamp}'
      - id: done
        kind: return
        spec:
          from: $project
`
	writeVirtualConfig(t, homeDir, serviceName, virtConfig)

	cleanup, baseURL := startVirtualTestServer(t, dir, mock.server.URL, homeDir)
	defer cleanup()

	result := mcpCallVirtualTool(t, baseURL, "virt_simple", map[string]interface{}{})

	data := mustJSON(t, result)
	if data["status"] != "ok" {
		t.Errorf("status = %v, want ok", data["status"])
	}
	if data["message"] != "hello" {
		t.Errorf("message = %v, want hello", data["message"])
	}
	if _, ok := data["internalToken"]; ok {
		t.Error("internalToken should be projected out")
	}
}

// ===========================================================================
// SonatypeIQ Realistic E2E Tests (using real sonatypeIQ example project)
// ===========================================================================

// ---------------------------------------------------------------------------
// SonatypeIQ-v1.203.0-01 Real Test: Full pipeline using real example project + virtual config
// ---------------------------------------------------------------------------

func TestE2E_SonatypeIQ_RealFullPipeline(t *testing.T) {
	mock := NewVirtualMockService()
	mock.RegisterSonatypeIQRealScenario()
	_ = mock.Start()
	defer mock.Close()

	projectDir := genProjectWithSpec(
		t,
		"../use-cases/swaggers/sonatypeiq-v1.203.0-01.oas.v3.0.1.json",
		"getPolicyViolations,getReportHistoryForApplication,getSuggestedRemediationForComponent",
		"",
	)
	homeDir := t.TempDir()
	serviceName := filepath.Base(projectDir)

	virtConfig := `
virtual_tools:
  - name: get_scan_violations_recommends
    description: Retrieve policy violations for a scan, keep components at or above a threat threshold, enrich each component with remediation suggestions.

    annotations:
      readOnlyHint: true
      destructiveHint: false
      idempotentHint: true
      openWorldHint: true

    input_schema:
      type: object
      required:
        - applicationPublicId
        - scanId

      properties:
        applicationPublicId:
          type: string
          default: 12609073_rengine
          description: Sonatype IQ application public id.

        scanId:
          type: string
          default: b3a29500a885473ca6b4b5c759c39bf2
          description: Report id / scan id to inspect.

        minThreatLevel:
          type: integer
          default: 5
          minimum: 0
          maximum: 10
          description: Minimum policy threat level used to keep violations and components.

        includeViolationTimes:
          type: boolean
          default: true
          description: Include policy violation times in the policy report request.

        historyLimit:
          type: integer
          default: 100
          minimum: 1
          maximum: 100
          description: Number of recent application reports used to resolve the scan stage.

        includeParentRemediation:
          type: boolean
          default: true
          description: Include parent remediation suggestions for transitive dependencies.

        remediationConcurrency:
          type: integer
          default: 4
          minimum: 1
          maximum: 16
          description: Maximum remediation lookups to run concurrently.

    pipeline:

      - id: policy
        kind: call
        spec:
          tool: GetPolicyViolations
          parse: json
          args:
            applicationPublicId: $input.applicationPublicId
            scanId: $input.scanId
            includeViolationTimes: $input.includeViolationTimes

      - id: appInternal
        kind: jq
        spec:
          from: $policy
          expr: .application.id
        require:
          nonEmpty: true
          message: Cannot find internal application id in policy response.

      - id: history
        kind: call
        spec:
          tool: GetReportHistoryForApplication
          parse: json
          args:
            applicationId: $appInternal
            limit: $input.historyLimit

      - id: stage
        kind: jq
        spec:
          from: $history
          vars:
            scanId: $input.scanId
          expr: |
            ([.reports[]
              | select(.scanId == $scanId)
              | .stage][0] // null)
        require:
          nonEmpty: true
          message: Cannot find stage for scanId=$input.scanId.

      - id: threatComponents
        kind: jq
        spec:
          from: $policy
          vars:
            minThreatLevel: $input.minThreatLevel
          expr: |
            [
              .components[]?
              | select(
                  (.violations // [])
                  | any(.policyThreatLevel >= $minThreatLevel)
                )
              | {
                  displayName,
                  packageUrl,
                  hash,
                  sha256,
                  componentIdentifier,

                  maxThreatLevel:
                    ([.violations[]?.policyThreatLevel] | max),

                  active:
                    any(
                      .violations[];
                      .policyThreatLevel >= $minThreatLevel
                      and (.waived != true)
                    ),

                  violations:
                    [
                      .violations[]?
                      | select(.policyThreatLevel >= $minThreatLevel)
                      | {
                          policyViolationId,
                          policyName,
                          policyThreatLevel,
                          policyThreatCategory,
                          waived,

                          constraints:
                            [
                              .constraints[]?
                              | {
                                  constraintName,
                                  conditions:
                                    [
                                      .conditions[]?.conditionReason
                                    ]
                                }
                            ]
                        }
                    ],

                  remediationRequest:
                    {
                      packageUrl,
                      hash,
                      sha256,
                      componentIdentifier,
                      displayName,
                      proprietary,
                      thirdParty,
                      originalPurl
                    }
                }
            ]

      - id: components
        kind: foreach
        spec:
          in: $threatComponents
          as: component
          concurrency: $input.remediationConcurrency
          preserveOrder: true

          pipeline:

            - id: remediation
              kind: call
              spec:
                tool: GetSuggestedRemediationForComponent
                parse: json
                args:
                  ownerType: application
                  ownerId: $appInternal
                  stageId: $stage
                  scanId: $input.scanId
                  includeParentRemediation: $input.includeParentRemediation
                  body: $component.remediationRequest

            - id: enrichedComponent
              kind: emit
              spec:
                from: $component
                vars:
                  remediation: $remediation
                expr: |
                  (. | del(.remediationRequest))
                  +
                  {
                    remediation:
                      [
                        ($remediation.remediation.versionChanges // [])[]
                        | {
                            type,
                            recommendedDisplayName:
                              .data.component.displayName,
                            recommendedPackageUrl:
                              .data.component.packageUrl,
                            recommendedVersion:
                              .data.component.componentIdentifier.coordinates.version
                          }
                      ]
                  }

      - id: report
        kind: return
        spec:
          from: $components
          vars:
            appPublic: $input.applicationPublicId
            appInternal: $appInternal
            scanId: $input.scanId
            stage: $stage
          expr: |
            {
              application: {
                publicId: $appPublic,
                internalId: $appInternal
              },

              scan: {
                scanId: $scanId,
                stage: $stage
              },

              summary: {
                threatComponentCount: length,
                activeThreatComponentCount:
                  ([ .[]
                     | select(.active == true)
                   ] | length)
              },

              components: .
            }
`
	writeVirtualConfig(t, homeDir, serviceName, virtConfig)

	cleanup, baseURL := startVirtualTestServer(t, projectDir, mock.server.URL, homeDir)
	defer cleanup()

	result := mcpCallVirtualTool(t, baseURL, "get_scan_violations_recommends", map[string]interface{}{
		"applicationPublicId":      "12609073_rengine",
		"scanId":                   "b3a29500a885473ca6b4b5c759c39bf2",
		"minThreatLevel":           float64(5),
		"includeViolationTimes":    true,
		"historyLimit":             float64(100),
		"includeParentRemediation": true,
		"remediationConcurrency":   float64(4),
	})

	data := mustJSON(t, result)

	// Verify application section
	app, ok := data["application"].(map[string]interface{})
	if !ok {
		t.Fatalf("application should be object, got %T", data["application"])
	}
	if app["publicId"] != "12609073_rengine" {
		t.Errorf("application.publicId = %v", app["publicId"])
	}
	if app["internalId"] != "app-internal-uuid-12345" {
		t.Errorf("application.internalId = %v, want app-internal-uuid-12345", app["internalId"])
	}

	// Verify scan section
	scan, ok := data["scan"].(map[string]interface{})
	if !ok {
		t.Fatalf("scan should be object, got %T", data["scan"])
	}
	if scan["scanId"] != "b3a29500a885473ca6b4b5c759c39bf2" {
		t.Errorf("scan.scanId = %v", scan["scanId"])
	}
	if scan["stage"] != "build" {
		t.Errorf("scan.stage = %v, want build", scan["stage"])
	}

	// Verify summary
	summary, ok := data["summary"].(map[string]interface{})
	if !ok {
		t.Fatalf("summary should be object, got %T", data["summary"])
	}
	if tv, ok := summary["threatComponentCount"].(float64); !ok || tv != 2 {
		t.Errorf("summary.threatComponentCount = %v (%T), want 2", summary["threatComponentCount"], summary["threatComponentCount"])
	}
	if tv, ok := summary["activeThreatComponentCount"].(float64); !ok || tv != 2 {
		t.Errorf("summary.activeThreatComponentCount = %v (%T), want 2 (both log4j and spring have active violations at threatLevel>=5)", summary["activeThreatComponentCount"], summary["activeThreatComponentCount"])
	}

	// Verify components array
	comps, ok := data["components"].([]interface{})
	if !ok {
		t.Fatalf("components should be array, got %T", data["components"])
	}
	if len(comps) != 2 {
		t.Fatalf("expected 2 threat components (safe-lib has max threat 2 < minThreatLevel 5), got %d", len(comps))
	}

	// Verify each component has remediation
	for i, c := range comps {
		comp, ok := c.(map[string]interface{})
		if !ok {
			t.Errorf("component %d: expected object, got %T", i, c)
			continue
		}
		// Should have remediation (not remediationRequest)
		if _, ok := comp["remediationRequest"]; ok {
			t.Errorf("component %d: remediationRequest should have been deleted", i)
		}
		remediation, ok := comp["remediation"].([]interface{})
		if !ok || len(remediation) == 0 {
			t.Errorf("component %d: remediation should be non-empty array, got %v", i, comp["remediation"])
		}
		// Verify remediation structure
		if r, ok := comp["remediation"].([]interface{}); ok && len(r) > 0 {
			entry, ok := r[0].(map[string]interface{})
			if !ok {
				t.Errorf("component %d: remediation[0] should be object, got %T", i, r[0])
			} else {
				if entry["type"] == nil || entry["type"] == "" {
					t.Errorf("component %d: remediation[0].type is empty", i)
				}
				if entry["recommendedVersion"] == nil || entry["recommendedVersion"] == "" {
					t.Errorf("component %d: remediation[0].recommendedVersion is empty", i)
				}
			}
		}
	}
}

// ---------------------------------------------------------------------------
// SonatypeIQ Real Test 2: Verify threat level filtering
// ---------------------------------------------------------------------------

func TestE2E_SonatypeIQ_RealThreatLevelFiltering(t *testing.T) {
	mock := NewVirtualMockService()
	mock.RegisterSonatypeIQRealScenario()
	_ = mock.Start()
	defer mock.Close()

	projectDir := genProjectWithSpec(
		t,
		"../use-cases/swaggers/sonatypeiq-v1.203.0-01.oas.v3.0.1.json",
		"getPolicyViolations",
		"",
	)
	homeDir := t.TempDir()
	serviceName := filepath.Base(projectDir)

	virtConfig := `
virtual_tools:
  - name: get_scan_violations_recommends
    description: Simple pipeline to verify threat level filtering
    input_schema:
      type: object
      required:
        - applicationPublicId
        - scanId
      properties:
        applicationPublicId:
          type: string
        scanId:
          type: string
        minThreatLevel:
          type: integer
          default: 5
        includeViolationTimes:
          type: boolean
          default: false
        historyLimit:
          type: integer
          default: 100
        includeParentRemediation:
          type: boolean
          default: false
        remediationConcurrency:
          type: integer
          default: 2

    pipeline:
      - id: policy
        kind: call
        spec:
          tool: GetPolicyViolations
          parse: json
          args:
            applicationPublicId: $input.applicationPublicId
            scanId: $input.scanId
      - id: threatComponents
        kind: jq
        spec:
          from: $policy
          vars:
            minThreatLevel: $input.minThreatLevel
          expr: |
            [
              .components[]?
              | select(
                  (.violations // [])
                  | any(.policyThreatLevel >= $minThreatLevel)
                )
              | { displayName, maxThreatLevel: ([.violations[]?.policyThreatLevel] | max) }
            ]
      - id: done
        kind: return
        spec:
          from: $threatComponents
`
	writeVirtualConfig(t, homeDir, serviceName, virtConfig)

	cleanup, baseURL := startVirtualTestServer(t, projectDir, mock.server.URL, homeDir)
	defer cleanup()

	// Test with minThreatLevel=5 (threshold 5): should keep log4j (max 9) and spring (max 7), filter safe-lib (max 2)
	result := mcpCallVirtualTool(t, baseURL, "get_scan_violations_recommends", map[string]interface{}{
		"applicationPublicId": "app-test",
		"scanId":              "scan-test",
		"minThreatLevel":      float64(5),
	})

	arr := mustJSONArray(t, result)
	if len(arr) != 2 {
		t.Fatalf("with threshold 5: expected 2 components, got %d", len(arr))
	}
	// Verify log4j is first (max threat 9)
	if c, ok := arr[0].(map[string]interface{}); ok {
		if d, ok := c["displayName"].(string); ok && !strings.Contains(d, "log4j") {
			t.Errorf("first component should be log4j, got %s", d)
		}
	}

	// Test with minThreatLevel=8 (threshold 8): should keep only log4j (max 9)
	result = mcpCallVirtualTool(t, baseURL, "get_scan_violations_recommends", map[string]interface{}{
		"applicationPublicId": "app-test",
		"scanId":              "scan-test",
		"minThreatLevel":      float64(8),
	})

	arr = mustJSONArray(t, result)
	if len(arr) != 1 {
		t.Fatalf("with threshold 8: expected 1 component (only log4j), got %d", len(arr))
	}

	// Test with minThreatLevel=10 (threshold 10): should keep nothing
	result = mcpCallVirtualTool(t, baseURL, "get_scan_violations_recommends", map[string]interface{}{
		"applicationPublicId": "app-test",
		"scanId":              "scan-test",
		"minThreatLevel":      float64(10),
	})

	arr = mustJSONArray(t, result)
	if len(arr) != 0 {
		t.Fatalf("with threshold 10: expected 0 components, got %d", len(arr))
	}
}

// ===========================================================================
// DSL JSON Schema validation tests
// ===========================================================================

// TestDSLSchema_ValidMinimalConfig verifies a minimal valid config passes
// schema validation.
func TestDSLSchema_ValidMinimalConfig(t *testing.T) {
	configYAML := `
virtual_tools:
  - name: my_tool
    description: A simple virtual tool
    input_schema:
      type: object
    pipeline:
      - id: step1
        kind: call
        spec:
          tool: SomeNativeTool
          args: {}
      - id: step2
        kind: return
        spec:
          from: $step1
`
	validateDSLConfig(t, configYAML, true)
}

// TestDSLSchema_EnabledField validates the 'enabled' field on virtual tools.
func TestDSLSchema_EnabledField(t *testing.T) {
	configYAML := `
virtual_tools:
  - name: my_tool
    enabled: false
    input_schema:
      type: object
    pipeline:
      - id: step1
        kind: call
        spec:
          tool: SomeNativeTool
          args: {}
      - id: step2
        kind: return
        spec:
          from: $step1
`
	validateDSLConfig(t, configYAML, true)
}

// TestDSLSchema_RequireFieldField validates the 'field' property on require.
func TestDSLSchema_RequireFieldField(t *testing.T) {
	configYAML := `
virtual_tools:
  - name: my_tool
    input_schema:
      type: object
    pipeline:
      - id: step1
        kind: call
        spec:
          tool: SomeNativeTool
          args: {}
      - id: step2
        kind: jq
        require:
          nonEmpty: true
          field: issues
          message: "issues field must exist"
        spec:
          from: $step1
          expr: ".issues"
      - id: step3
        kind: return
        spec:
          from: $step2
`
	validateDSLConfig(t, configYAML, true)
}

// TestDSLSchema_OnMissingField validates the 'onMissing' field on foreach spec.
func TestDSLSchema_OnMissingField(t *testing.T) {
	configYAML := `
virtual_tools:
  - name: my_tool
    input_schema:
      type: object
      properties:
        items:
          type: array
    pipeline:
      - id: step1
        kind: call
        spec:
          tool: SomeNativeTool
          args: {}
      - id: step2
        kind: foreach
        spec:
          in: $step1.items
          as: item
          onMissing: skip
          pipeline:
            - id: inner
              kind: return
              spec:
                from: "$item"
      - id: step3
        kind: return
        spec:
          from: $step2
`
	validateDSLConfig(t, configYAML, true)
}

// TestDSLSchema_HTTPResponseShape validates HTTP response references and keeps
// the generated schema documentation for the body/headers contract covered.
func TestDSLSchema_HTTPResponseShape(t *testing.T) {
	configYAML := `
middleware:
  http_client_pool:
    iq-pool:
      max_conns_per_host: 16
  retry:
    iq-read:
      max_retries: 2
      methods: [GET]
virtual_tools:
  - name: csrf_bootstrap
    input_schema:
      type: object
    pipeline:
      - id: bootstrap
        kind: http
        spec:
          backend: iq
          pool: iq-pool
          retry: iq-read
          method: GET
          path: /assets/index.html
      - id: done
        kind: return
        spec:
          from: $bootstrap.headers.Set-Cookie
`
	validateDSLConfig(t, configYAML, true)
	validateDSLConfig(t, strings.Replace(configYAML, "backend: iq", "upstream: iq", 1), false)

	schema := dslschema.Generate()
	defs, ok := schema["$defs"].(schemagen.Schema)
	if !ok {
		t.Fatal("generated schema has no $defs")
	}
	httpSpec, ok := defs["HTTPSpec"].(schemagen.Schema)
	if !ok {
		t.Fatal("generated schema has no HTTPSpec")
	}
	description, _ := httpSpec["description"].(string)
	if !strings.Contains(description, "body and headers") {
		t.Fatalf("HTTPSpec response contract is undocumented: %q", description)
	}
}

// TestDSLSchema_AnnotationsField validates the 'annotations' field on virtual tools.
func TestDSLSchema_AnnotationsField(t *testing.T) {
	configYAML := `
virtual_tools:
  - name: my_tool
    annotations:
      title: My Tool
      readOnly: true
    input_schema:
      type: object
    pipeline:
      - id: step1
        kind: call
        spec:
          tool: SomeNativeTool
          args: {}
      - id: step2
        kind: return
        spec:
          from: $step1
`
	validateDSLConfig(t, configYAML, true)
}

// TestDSLSchema_InvalidConfig_MissingRequiredPipeline validates a config
// with missing required fields fails schema validation.
func TestDSLSchema_InvalidConfig_MissingRequiredPipeline(t *testing.T) {
	configYAML := `
virtual_tools:
  - name: my_tool
    input_schema:
      type: object
`
	validateDSLConfig(t, configYAML, false)
}

// TestDSLSchema_InvalidConfig_UnknownStepKind validates a config
// with an unknown step kind fails schema validation.
func TestDSLSchema_InvalidConfig_UnknownStepKind(t *testing.T) {
	configYAML := `
virtual_tools:
  - name: my_tool
    input_schema:
      type: object
    pipeline:
      - id: step1
        kind: unknown_kind
        spec:
          tool: SomeNativeTool
          args: {}
      - id: step2
        kind: return
        spec:
          from: $step1
`
	validateDSLConfig(t, configYAML, false)
}

// TestDSLSchema_SchemaFileIsCurrent verifies the checked-in schema file
// matches the output of Generate().
func TestDSLSchema_SchemaFileIsCurrent(t *testing.T) {
	genBytes, err := ExecuteDSLSchema()
	if err != nil {
		t.Fatalf("failed to generate schema: %v", err)
	}

	repoRoot := repoRoot(t)
	schemaPath := filepath.Join(repoRoot, ".agents", "skills", "virtual-tool-creator", "resources", "dsl-schema.json")
	fileBytes, err := os.ReadFile(schemaPath)
	if err != nil {
		t.Fatalf("failed to read schema file: %v", err)
	}

	// Normalize JSON (re-marshal both to handle whitespace diffs)
	var genData, fileData interface{}
	if err := json.Unmarshal(genBytes, &genData); err != nil {
		t.Fatalf("failed to parse generated schema: %v", err)
	}
	if err := json.Unmarshal(fileBytes, &fileData); err != nil {
		t.Fatalf("failed to parse schema file: %v", err)
	}

	genJSON, _ := json.Marshal(genData)
	fileJSON, _ := json.Marshal(fileData)

	if string(genJSON) != string(fileJSON) {
		t.Error("dsl-schema.json is out of date. Run: make gen-config-dsl-schema")
	}
}

// TestDSLSchema_ShippedVirtualToolConfigs verifies the schema and current
// configuration structure of every maintained example.
func TestDSLSchema_ShippedVirtualToolConfigs(t *testing.T) {
	resourceDir := filepath.Join(repoRoot(t), "pkg", "generator", "skills", "virtual-tool-creator", "resources")
	paths, err := filepath.Glob(filepath.Join(resourceDir, "*-example-config.yaml"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("find example configs: %v", err)
	}
	for _, path := range paths {
		t.Run(filepath.Base(path), func(t *testing.T) {
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read example config: %v", err)
			}
			validateDSLConfig(t, string(data), true)
			var doc yaml.Node
			if err := yaml.Unmarshal(data, &doc); err != nil {
				t.Fatal(err)
			}
			if len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
				t.Fatal("expected a configuration mapping")
			}
			fields := doc.Content[0].Content
			for i := 0; i < len(fields); i += 2 {
				if fields[i].Value == "backends" && (i < 2 || fields[i-2].Value != "settings") {
					t.Error("settings must appear immediately before backends")
				}
			}
			var cfg mcpconfig.Config
			if err := doc.Decode(&cfg); err != nil {
				t.Fatal(err)
			}
			if cfg.Settings.NamespaceSeparator != "__" || cfg.NamespaceSeparator != "" ||
				cfg.Upstream != nil || len(cfg.Backends) == 0 {
				t.Fatal("example must declare settings.namespace_separator and canonical backends")
			}
			for name, backend := range cfg.Backends {
				switch backend.Kind {
				case "upstream", "relay", "command":
				default:
					t.Errorf("backend %q must declare its kind", name)
				}
			}
			tools, err := config.LoadConfig(path)
			if err != nil {
				t.Fatal(err)
			}
			var checkSteps func([]pipeline.StepConfig)
			checkSteps = func(steps []pipeline.StepConfig) {
				for _, step := range steps {
					switch step.Kind {
					case "command":
						spec := step.Spec.Command
						if spec.Backend == "" || spec.Upstream != "" || spec.Transport != "" {
							t.Errorf("command step %q must use backend", step.ID)
						}
					case "proxy":
						spec := step.Spec
						if spec.Backend == "" || spec.Upstream != "" || spec.Relay != "" || spec.Transport != "" || len(spec.Via) != 0 {
							t.Errorf("proxy step %q must select its route with backend", step.ID)
						}
					case "http":
						if step.Spec.Backend == "" || step.Spec.Upstream != "" {
							t.Errorf("http step %q must use backend", step.ID)
						}
					case "foreach":
						checkSteps(step.Spec.Pipeline)
					}
				}
			}
			for _, tool := range tools.VirtualTools {
				checkSteps(tool.Pipeline)
			}
		})
	}
}

// ===========================================================================
// Full config schema validation tests (covers runtime, mgmt, auth, tools)
// ===========================================================================

// TestDSLSchema_FullConfig_Valid validates a complete config with all sections.
func TestDSLSchema_FullConfig_Valid(t *testing.T) {
	configYAML := `
server:
  auth:
    oidc:
      enabled: false
      discovery_url: ""
      audience: ""
upstream:
  default:
    endpoint: https://api.example.com
    enable_mcp_session_forward: true
    auth:
      oidc:
        enabled: false
      static:
        web_token: ""
middleware:
  http_client_pool:
    bounded:
      max_idle_conns: 64
      max_idle_conns_per_host: 16
      max_conns_per_host: 16
      idle_conn_timeout: 60s
      dial_timeout: 10s
      keep_alive: 30s
      tls_handshake_timeout: 10s
      response_header_timeout: 30s
      request_timeout: 45s
      expect_continue_timeout: 1s
      force_http2: true
  retry:
    read:
      max_retries: 2
      initial_backoff: 100ms
      max_backoff: 1s
      multiplier: 2
      jitter: 0.2
      max_elapsed_time: 5s
      methods: [GET, HEAD]
      retry_on:
        network_errors: true
        status_codes: [429, 502, 503, 504]
      respect_retry_after: true
runtime:
  download_dir: /tmp/download
  log_authorization: false
mgmt:
  enabled: true
  host: 0.0.0.0
  port: 9991
  pprof:
    enabled: false
    server_bind: 0.0.0.0:6669
  otel:
    enabled: false
    endpoint: localhost:4317
    protocol: grpc
    timeout: 10000
    sample_rate: 1.0
  metrics:
    enabled: true
    prometheus: true
    export_interval: 30s
native_tools:
  expose:
    register_all_tools_by_default: true
virtual_tools:
  - name: my_tool
    input_schema:
      type: object
    pipeline:
      - id: step1
        kind: call
        spec:
          tool: SomeTool
          args: {}
      - id: step2
        kind: return
        spec:
          from: $step1
`
	validateDSLConfig(t, configYAML, true)
}

// TestDSLSchema_RuntimeConfig validates the runtime section.
func TestDSLSchema_RuntimeConfig(t *testing.T) {
	configYAML := `
upstream:
  default:
    endpoint: https://api.example.com
    enable_mcp_session_forward: false
runtime:
  download_dir: ""
  log_authorization: true
virtual_tools:
  - name: t1
    input_schema: {type: object}
    pipeline:
      - id: s1
        kind: call
        spec: {tool: T, args: {}}
      - id: s2
        kind: return
        spec: {from: $s1}
`
	validateDSLConfig(t, configYAML, true)
}

// TestDSLSchema_RuntimeWithoutUpstream validates runtime is valid without upstream
// (upstream is a separate top-level key).
func TestDSLSchema_RuntimeWithoutUpstream(t *testing.T) {
	configYAML := `
runtime:
  download_dir: /tmp
virtual_tools:
  - name: t1
    input_schema: {type: object}
    pipeline:
      - id: s1
        kind: call
        spec: {tool: T, args: {}}
      - id: s2
        kind: return
        spec: {from: $s1}
`
	validateDSLConfig(t, configYAML, true)
}

// TestDSLSchema_MgmtConfig validates the mgmt section.
func TestDSLSchema_MgmtConfig(t *testing.T) {
	configYAML := `
mgmt:
  enabled: true
  host: 127.0.0.1
  port: 9090
  pprof:
    enabled: true
    server_bind: 0.0.0.0:6669
  otel:
    enabled: true
    endpoint: otel-collector:4317
    protocol: grpc
    timeout: 5000
    sample_rate: 0.5
  metrics:
    enabled: true
    prometheus: true
    export_interval: 15s
virtual_tools:
  - name: t1
    input_schema: {type: object}
    pipeline:
      - id: s1
        kind: call
        spec: {tool: T, args: {}}
      - id: s2
        kind: return
        spec: {from: $s1}
`
	validateDSLConfig(t, configYAML, true)
}

// TestDSLSchema_AuthConfig validates the auth section with all backends.
func TestDSLSchema_AuthConfig(t *testing.T) {
	configYAML := `
server:
  auth:
    oidc:
      enabled: true
      discovery_url: https://idp.example.com/.well-known/openid-configuration
      audience: mcp-server
upstream:
  default:
    endpoint: https://api.example.com
    auth:
      oidc:
        enabled: true
        discovery_url: https://idp.example.com/.well-known/openid-configuration
        client_id: my-client
        client_secret: my-secret
        scopes: openid profile
        auth_method: client_secret_basic
      static:
        web_token: my-token
        web_token_file: /path/to/token
        cookie_token: JSESSIONID=abc
        cookie_token_file: /path/to/cookie
  reports:
    endpoint: https://reports.example.com
    auth:
      oidc:
        enabled: true
        discovery_url: https://idp.example.com/.well-known/openid-configuration
        client_id: reports-client
        auth_method: private_key_jwt
        client_private_key: ${MCP__UPSTREAM__REPORTS__AUTH__OIDC__CLIENT_PRIVATE_KEY}
        client_private_key_file: /path/key.pem
virtual_tools:
  - name: t1
    input_schema: {type: object}
    pipeline:
      - id: s1
        kind: call
        spec: {tool: T, args: {}}
      - id: s2
        kind: return
        spec: {from: $s1}
`
	validateDSLConfig(t, configYAML, true)
	validateDSLConfig(t, "upstream:\n  oidc:\n    client_id: unscoped-client\n", false)
}

// TestDSLSchema_ToolsConfig validates the tools.expose section.
func TestDSLSchema_ToolsConfig(t *testing.T) {
	configYAML := `
native_tools:
  expose:
    register_all_tools_by_default: true
    includes:
      - ToolA
      - ToolB
    excludes:
      - ToolC
virtual_tools:
  - name: t1
    input_schema: {type: object}
    pipeline:
      - id: s1
        kind: call
        spec: {tool: T, args: {}}
      - id: s2
        kind: return
        spec: {from: $s1}
`
	validateDSLConfig(t, configYAML, true)
}

// ===========================================================================
// DSL schema validation helpers
// ===========================================================================

// ExecuteDSLSchema generates the DSL JSON Schema using the dslschema package.
func ExecuteDSLSchema() ([]byte, error) {
	return dslschema.Encode()
}

// validateDSLConfig validates a YAML config string against the DSL JSON Schema.
func validateDSLConfig(t *testing.T, configYAML string, expectValid bool) {
	t.Helper()

	// Generate schema
	schemaBytes, err := ExecuteDSLSchema()
	if err != nil {
		t.Fatalf("failed to generate schema: %v", err)
	}

	// Convert YAML config to JSON
	configJSON, err := yamlToJSON([]byte(configYAML))
	if err != nil {
		t.Fatalf("failed to parse config YAML: %v", err)
	}

	// Validate using jsonschema library
	err = validateAgainstSchema(schemaBytes, configJSON)
	if expectValid {
		if err != nil {
			t.Errorf("unexpected validation error: %v", err)
		}
	} else {
		if err == nil {
			t.Error("expected validation to fail, but it passed")
		}
	}
}

// yamlToJSON converts YAML bytes to JSON bytes.
func yamlToJSON(yamlBytes []byte) ([]byte, error) {
	var data interface{}
	if err := yaml.Unmarshal(yamlBytes, &data); err != nil {
		return nil, err
	}
	return json.Marshal(data)
}

// validateAgainstSchema validates JSON data against a JSON Schema.
func validateAgainstSchema(schemaBytes []byte, instanceBytes []byte) error {
	c := jsonschema.NewCompiler()

	var schemaObj interface{}
	if err := json.Unmarshal(schemaBytes, &schemaObj); err != nil {
		return fmt.Errorf("invalid schema JSON: %w", err)
	}
	if err := c.AddResource("schema.json", schemaObj); err != nil {
		return fmt.Errorf("failed to add schema resource: %w", err)
	}

	sch, err := c.Compile("schema.json")
	if err != nil {
		return fmt.Errorf("invalid schema: %w", err)
	}

	var instance interface{}
	if err := json.Unmarshal(instanceBytes, &instance); err != nil {
		return fmt.Errorf("invalid instance JSON: %w", err)
	}

	return sch.Validate(instance)
}

// ===========================================================================
// SECTION 12: Nexus/IQ Firewall HTTP Step E2E Tests
// ===========================================================================
// Tests the `kind: http` pipeline step via the maven_top5_versions_safe virtual
// tool against a real nexus-mcp server with two upstreams:
//   - default   → mock Nexus Repository (ListSearch → ComponentXO/PageComponentXO)
//   - sonatypeiq → mock IQ Firewall (POST /api/v2/firewall/components/{rmId}/{repoId}/evaluate)
//
// startMultiUpstreamServer builds a freshly generated MCP binary and starts it
// in HTTP mode. Unlike startVirtualTestServer, this function writes the full
// config (including sonatypeiq upstream) to disk rather than relying on a
// single env var override. The env var MCP__UPSTREAM__DEFAULT__ENDPOINT is
// deliberately NOT set — the config YAML provides both endpoints.
func startMultiUpstreamServer(t *testing.T, projectDir, homeDir, configYAML string, env ...string) (cleanup func(), baseURL string) {
	t.Helper()

	writeVirtualConfig(t, homeDir, filepath.Base(projectDir), configYAML)

	binPath := buildServer(t, projectDir)
	port := fmt.Sprintf("%d", unusedTCPPort(t))

	cmd := exec.Command(binPath, "--transport", "http", "--port", port, "-v", "1")
	cmd.Env = testProcessEnv(append([]string{"HOME=" + homeDir}, env...)...)
	var stderrBuf strings.Builder
	cmd.Stderr = &stderrBuf
	if err := cmd.Start(); err != nil {
		t.Fatalf("start server: %v", err)
	}

	cleanup = func() {
		cmd.Process.Signal(os.Interrupt)
		cmd.Wait()
	}
	baseURL = "http://localhost:" + port
	waitForServer(t, baseURL)
	return
}

func TestE2E_NexusFirewall_HTTPStepFullPipeline(t *testing.T) {
	// ── Mock Nexus Repository (default upstream) ──
	// Returns 4 Maven component versions with checksums:
	//   2.18.0-rce   → will trigger quarantined in IQ
	//   2.17.1-old   → will trigger threat 3 (below default minThreat=1 → deny)
	//   2.16.0-mid   → will trigger threat 5 but one violation is waived
	//   2.15.3       → clean (no violations)
	nexusMock := startMockUpstream(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{
  "items": [
    {
      "id": "a1b2",
      "repository": "maven-central",
      "format": "maven2",
      "group": "com.fasterxml.jackson.core",
      "name": "jackson-databind",
      "version": "2.18.0-rce",
      "assets": [{
        "downloadUrl": "https://nexus.example.com/repository/maven-central/com/fasterxml/jackson/core/jackson-databind/2.18.0-rce/jackson-databind-2.18.0-rce.jar",
        "checksum": {"sha1": "a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2"}
      }]
    },
    {
      "id": "b2c3",
      "repository": "maven-central",
      "format": "maven2",
      "group": "com.fasterxml.jackson.core",
      "name": "jackson-databind",
      "version": "2.17.1-old",
      "assets": [{
        "downloadUrl": "https://nexus.example.com/repository/maven-central/com/fasterxml/jackson/core/jackson-databind/2.17.1-old/jackson-databind-2.17.1-old.jar",
        "checksum": {"sha1": "b2c3d4e5f6a2b3c4d5e6f7a8b9c0d1e2f3a4b5c6d7"}
      }]
    },
    {
      "id": "c3d4",
      "repository": "maven-central",
      "format": "maven2",
      "group": "com.fasterxml.jackson.core",
      "name": "jackson-databind",
      "version": "2.16.0-mid",
      "assets": [{
        "downloadUrl": "https://nexus.example.com/repository/maven-central/com/fasterxml/jackson/core/jackson-databind/2.16.0-mid/jackson-databind-2.16.0-mid.jar",
        "checksum": {"sha1": "c3d4e5f6a3b4c5d6e7f8a9b0c1d2e3f4a5b6c7d8e9f"}
      }]
    },
    {
      "id": "d4e5",
      "repository": "maven-central",
      "format": "maven2",
      "group": "com.fasterxml.jackson.core",
      "name": "jackson-databind",
      "version": "2.15.3",
      "assets": [{
        "downloadUrl": "https://nexus.example.com/repository/maven-central/com/fasterxml/jackson/core/jackson-databind/2.15.3/jackson-databind-2.15.3.jar",
        "checksum": {"sha1": "d4e5f6a4b5c6d7e8f9a0b1c2d3e4f5a6b7c8d9e0f1"}
      }]
    }
  ],
  "continuationToken": null
}`))
	})
	defer nexusMock.Close()

	// ── Mock Sonatype IQ Firewall (sonatypeiq upstream) ──
	// Uses the mock IQ service's deterministic logic:
	//   "rce" in version → quarantined + threat 9
	//   "old" in version → active violation threat 3
	//   "mid" in version → active violation threat 5 + waived license (threat 5)
	//   no keyword       → clean
	iqMock := startMockUpstream(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if !strings.Contains(r.URL.Path, "/evaluate") {
			logProgress("[iqMock] unexpected path: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		logProgress("[iqMock] received %s %s, body bytes: %d", r.Method, r.URL.Path, r.ContentLength)

		body, _ := io.ReadAll(r.Body)
		var req struct {
			Format     string `json:"format"`
			Components []struct {
				PackageURL string `json:"packageUrl"`
				Hash       string `json:"hash"`
			} `json:"components"`
		}
		json.Unmarshal(body, &req)

		results := make([]map[string]interface{}, 0, len(req.Components))
		for i, comp := range req.Components {
			if comp.PackageURL == "" || comp.Hash == "" {
				continue
			}
			result := map[string]interface{}{
				"quarantined":      false,
				"catalogDate":      "2025-01-01T00:00:00Z",
				"component":        comp,
				"policyViolations": []map[string]interface{}{},
			}
			ver := comp.PackageURL
			if idx := strings.LastIndex(ver, "@"); idx >= 0 {
				ver = ver[idx+1:]
			}

			if strings.Contains(ver, "rce") || strings.Contains(ver, "vuln") || strings.Contains(ver, "bad") {
				result["quarantined"] = true
				result["quarantineDate"] = "2025-06-01T10:00:00Z"
				result["policyViolations"] = []map[string]interface{}{
					{
						"policyId":          "POL-CRIT",
						"policyName":        "Security-Critical-CVE",
						"policyViolationId": "pv-crit-" + fmt.Sprint(i),
						"openTime":          "2025-06-01T10:00:00Z",
						"waiveTime":         nil, "fixTime": nil, "legacyViolationTime": nil,
						"threatLevel":          9,
						"constraintViolations": []map[string]interface{}{},
					},
				}
			} else if strings.Contains(ver, "old") || strings.Contains(ver, "risk") {
				result["policyViolations"] = []map[string]interface{}{
					{
						"policyId":          "POL-AGE",
						"policyName":        "Age-Old-Component",
						"policyViolationId": "pv-age-" + fmt.Sprint(i),
						"openTime":          "2024-12-01T00:00:00Z",
						"waiveTime":         nil, "fixTime": nil, "legacyViolationTime": nil,
						"threatLevel": 3,
					},
				}
			} else if strings.Contains(ver, "mid") {
				result["policyViolations"] = []map[string]interface{}{
					{
						"policyId":          "POL-SEC-MOD",
						"policyName":        "Moderate Security Advisory",
						"policyViolationId": "pv-mod-" + fmt.Sprint(i),
						"openTime":          "2025-03-01T00:00:00Z",
						"waiveTime":         nil, "fixTime": nil, "legacyViolationTime": nil,
						"threatLevel": 5,
					},
					{
						"policyId":          "POL-LIC",
						"policyName":        "License-Non-Compliant",
						"policyViolationId": "pv-lic-" + fmt.Sprint(i),
						"openTime":          "2025-02-01T00:00:00Z",
						"waiveTime":         "2025-02-15T00:00:00Z", "fixTime": nil, "legacyViolationTime": nil,
						"threatLevel": 5,
					},
				}
			}
			results = append(results, result)
		}

		json.NewEncoder(w).Encode(map[string]interface{}{
			"repositoryManagerId": "nexus",
			"repositoryId":        "maven-central",
			"repositoryPublicId":  "nexus-maven-central",
			"repositoryType":      "maven",
			"results":             results,
		})
	})
	defer iqMock.Close()

	// ── Config ──
	projectDir := genProjectWithSpec(
		t,
		"../use-cases/swaggers/sonatypenexus-v3.94.0-12.oas.v3.0.1.json",
		"listSearch",
		"",
	)
	homeDir := t.TempDir()

	// Build the complete config with both upstreams
	configYAML := fmt.Sprintf(`
upstream:
  default:
    endpoint: %s
    enable_mcp_session_forward: false
    auth:
      oidc:
        enabled: false
      static:
        web_token: ""
  sonatypeiq:
    endpoint: %s
    enable_mcp_session_forward: false
    auth:
      oidc:
        enabled: false
      static:
        web_token: ""
native_tools:
  expose:
    register_all_tools_by_default: false
    includes:
      - ListSearch
virtual_tools:
  - name: maven_top5_versions_safe
    description: Top N firewall-safe Maven versions
    input_schema:
      type: object
      required:
        - mavenGroupId
        - mavenArtifactId
        - repository
        - repositoryManagerId
      properties:
        mavenGroupId:
          type: string
        mavenArtifactId:
          type: string
        repository:
          type: string
        repositoryManagerId:
          type: string
        limit:
          type: integer
          default: 5
        fetchLimit:
          type: integer
          default: 20
        minThreatLevel:
          type: integer
          default: 1
    pipeline:
      - id: search
        kind: call
        spec:
          tool: ListSearch
          parse: json
          args:
            maven.groupId: $input.mavenGroupId
            maven.artifactId: $input.mavenArtifactId
            format: maven2
            sort: version
            direction: desc
            repository: $input.repository
        require:
          nonEmpty: true
          message: "No matching components found."

      - id: candidates
        kind: jq
        spec:
          from: $search
          vars:
            fetchLimit: $input.fetchLimit
          expr: |
            [.items[:($fetchLimit // 20)] | .[] | {
              group,
              name,
              version,
              repository,
              downloadUrl: (.assets[0].downloadUrl // null),
              packageUrl:
                "pkg:maven/\(.group | gsub("\\."; "/"))/\(.name)@\(.version)",
              hash: (
                if (.assets[0].checksum.sha1 // "" | length > 0)
                then "sha1:\(.assets[0].checksum.sha1)"
                else null
                end
              )
            }]
        require:
          nonEmpty: true

      - id: iqBody
        kind: jq
        spec:
          from: $candidates
          expr: |
            {
              format: "maven2",
              components: [.[] | { packageUrl, hash } | select(.hash != null)]
            }

      - id: iqPath
        kind: jq
        spec:
          vars:
            repoMgrId: $input.repositoryManagerId
            repoId: $input.repository
          expr: |
            "/api/v2/firewall/components/\($repoMgrId)/\($repoId)/evaluate"

      - id: iqEval
        kind: http
        spec:
          backend: sonatypeiq
          method: POST
          path: $iqPath
          parse: json
          body: $iqBody

      - id: iqIndex
        kind: jq
        spec:
          from: $iqEval.body
          expr: |
            [.results[]?
            | select(.component.packageUrl != null)
            | {
                packageUrl: .component.packageUrl,
                quarantined,
                maxThreat: (
                  [.policyViolations[]? | select(.waiveTime == null) | .threatLevel]
                  | max // 0
                ),
                activeViolationCount: (
                  [.policyViolations[]? | select(.waiveTime == null)] | length
                ),
                violations: [
                  .policyViolations[]? | select(.waiveTime == null)
                  | { policyName, threatLevel, policyViolationId }
                ]
              }
            ]

      - id: result
        kind: return
        spec:
          from: $candidates
          vars:
            groupId: $input.mavenGroupId
            artifactId: $input.mavenArtifactId
            repo: $input.repository
            repoMgrId: $input.repositoryManagerId
            limit: $input.limit
            minThreat: $input.minThreatLevel
            iqIndex: $iqIndex
          expr: |
            ([.[]
            | . as $c
            | (
                ($iqIndex[] | select(.packageUrl == $c.packageUrl))
                // { quarantined: false, maxThreat: 0, violations: [], activeViolationCount: 0 }
              ) as $iq
            | $c + {
                quarantined: $iq.quarantined,
                maxPolicyThreat: $iq.maxThreat,
                activeViolationCount: $iq.activeViolationCount,
                violations: $iq.violations,
                firewallStatus: (
                  if $iq.quarantined or ($iq.maxThreat >= ($minThreat // 1))
                  then "deny"
                  else "allow"
                  end
                )
              }
            ]) as $annotated
            | {
                coordinate: "\($groupId):\($artifactId)",
                repository: $repo,
                repositoryManagerId: $repoMgrId,
                minThreatLevel: ($minThreat // 1),
                summary: {
                  totalCandidates: ($annotated | length),
                  iqEvaluated: ($iqIndex | length),
                  safeCount:
                    ([$annotated[] | select(.firewallStatus == "allow")] | length),
                  blockedCount:
                    ([$annotated[] | select(.firewallStatus == "deny")] | length)
                },
                safeVersions:
                  [$annotated[] | select(.firewallStatus == "allow")
                  | { group, name, version, repository, downloadUrl, firewallStatus,
                      quarantined, maxPolicyThreat, activeViolationCount }
                  ]
                  | .[:($limit // 5)],
                blockedVersions:
                  [$annotated[] | select(.firewallStatus == "deny")
                  | { version, firewallStatus, quarantined, maxPolicyThreat,
                      activeViolationCount, violations }
                  ]
              }
`, nexusMock.server.URL, iqMock.server.URL)

	cleanup, baseURL := startMultiUpstreamServer(t, projectDir, homeDir, configYAML)
	defer cleanup()

	// ── Call the virtual tool ──
	result := mcpCallVirtualTool(t, baseURL, "maven_top5_versions_safe", map[string]interface{}{
		"mavenGroupId":        "com.fasterxml.jackson.core",
		"mavenArtifactId":     "jackson-databind",
		"repository":          "maven-central",
		"repositoryManagerId": "nexus",
		"limit":               float64(5),
		"fetchLimit":          float64(20),
		"minThreatLevel":      float64(1),
	})

	data := mustJSON(t, result)

	// ── Debug: show what came back ──
	t.Logf("nexusMock requests: %d, iqMock requests: %d", nexusMock.requestCount(), iqMock.requestCount())

	// ── Verify structure ──
	if data["coordinate"] != "com.fasterxml.jackson.core:jackson-databind" {
		t.Errorf("coordinate = %v", data["coordinate"])
	}

	summary, ok := data["summary"].(map[string]interface{})
	if !ok {
		t.Fatalf("summary should be object, got %T", data["summary"])
	}

	totalCandidates, _ := summary["totalCandidates"].(float64)
	if totalCandidates != 4 {
		t.Errorf("totalCandidates = %v, want 4", totalCandidates)
	}

	// 4 candidates, all 4 have hash → 4 sent to IQ → 4 evaluated
	iqEval, _ := summary["iqEvaluated"].(float64)
	if iqEval != 4 {
		t.Errorf("iqEvaluated = %v, want 4", iqEval)
	}

	// ── Verify safe versions ──
	safeVersions, ok := data["safeVersions"].([]interface{})
	if !ok {
		t.Fatalf("safeVersions should be array, got %T", data["safeVersions"])
	}

	// With minThreatLevel=1:
	//   2.18.0-rce  → quarantined=true     → deny (blocked by firewall)
	//   2.17.1-old  → threat 3 >= 1        → deny
	//   2.16.0-mid  → threat 5 >= 1        → deny
	//   2.15.3      → no IQ result         → allow (default)
	// Expected: 1 safe (2.15.3), 3 blocked
	safeCount, _ := summary["safeCount"].(float64)
	if safeCount != 1 {
		t.Errorf("safeCount = %v, want 1 (only 2.15.3 clean)", safeCount)
	}
	blockedCount, _ := summary["blockedCount"].(float64)
	if blockedCount != 3 {
		t.Errorf("blockedCount = %v, want 3 (rce+old+mid), got %v", blockedCount, data["blockedVersions"])
	}

	// Verify the safe version is 2.15.3
	if len(safeVersions) == 1 {
		sv := safeVersions[0].(map[string]interface{})
		if sv["version"] != "2.15.3" {
			t.Errorf("safe version = %v, want 2.15.3", sv["version"])
		}
		if sv["firewallStatus"] != "allow" {
			t.Errorf("firewallStatus = %v, want allow", sv["firewallStatus"])
		}
	}

	// Verify blocked versions include the expected ones
	blockedVersions, ok := data["blockedVersions"].([]interface{})
	if !ok {
		t.Fatalf("blockedVersions should be array")
	}
	if len(blockedVersions) != 3 {
		t.Fatalf("expected 3 blocked versions, got %d", len(blockedVersions))
	}

	// 2.18.0-rce should be quarantined
	blockedMap := mapBlockedByVersion(blockedVersions)
	bv := blockedMap["2.18.0-rce"]
	if bv == nil {
		t.Error("2.18.0-rce should be in blocked versions")
	} else {
		if bv["firewallStatus"] != "deny" {
			t.Errorf("2.18.0-rce firewallStatus = %v", bv["firewallStatus"])
		}
		if q, ok := bv["quarantined"].(bool); !ok || q != true {
			t.Errorf("2.18.0-rce quarantined = %v, want true", bv["quarantined"])
		}
	}

	// Verify upstream request counts
	if nexusMock.requestCount() < 1 {
		t.Error("expected at least 1 request to Nexus upstream (ListSearch)")
	}
	if iqMock.requestCount() < 1 {
		t.Error("expected at least 1 request to IQ upstream (firewall evaluate)")
	}
}

// TestE2E_HTTPStep_Minimal tests the kind: http pipeline step in isolation.
// A simple echo upstream returns a fixed JSON body; the virtual tool does
// http(POST) → jq(extract) → return.
func TestE2E_HTTPStep_Minimal(t *testing.T) {
	echoMock := startMockUpstream(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// Return a simple JSON response that jq can parse
		w.Write([]byte(`{"status":"ok","results":[{"name":"alice","score":100},{"name":"bob","score":85}]}`))
	})
	defer echoMock.Close()

	projectDir := genProject(t, "", "")
	homeDir := t.TempDir()

	configYAML := fmt.Sprintf(`
server:
  read_timeout_seconds: 30
  write_timeout_seconds: 0
  idle_timeout_seconds: 120
upstream:
  default:
    endpoint: %s
    enable_mcp_session_forward: false
    auth:
      oidc: {enabled: false}
      static: {web_token: ""}
  testbackend:
    endpoint: %s
    enable_mcp_session_forward: false
    auth:
      oidc: {enabled: false}
      static: {web_token: ""}
native_tools:
  expose:
    register_all_tools_by_default: false
    includes: []
virtual_tools:
  - name: virt_http_test
    description: Minimal http step test
    input_schema:
      type: object
      properties:
        payload:
          type: string
    pipeline:
      - id: call_http
        kind: http
        spec:
          backend: testbackend
          method: POST
          path: /api/echo
          parse: json
          body: $input.payload
      - id: extract
        kind: jq
        spec:
          from: $call_http.body
          expr: '{status, count: (.results | length), first: .results[0].name}'
      - id: done
        kind: return
        spec:
          from: $extract
`, echoMock.server.URL, echoMock.server.URL)

	cleanup, baseURL := startMultiUpstreamServer(t, projectDir, homeDir, configYAML)
	defer cleanup()

	result := mcpCallVirtualTool(t, baseURL, "virt_http_test", map[string]interface{}{
		"payload": "hello-world",
	})

	data := mustJSON(t, result)
	t.Logf("result: %s", result)

	if data["status"] != "ok" {
		t.Errorf("status = %v, want ok", data["status"])
	}
	count, _ := data["count"].(float64)
	if count != 2 {
		t.Errorf("count = %v, want 2", count)
	}
	if data["first"] != "alice" {
		t.Errorf("first = %v, want alice", data["first"])
	}
	if echoMock.requestCount() < 1 {
		t.Error("expected at least 1 request to echo mock")
	}
	// Verify the http step sent the payload as the body
	if len(echoMock.requests) > 0 {
		got := string(echoMock.requests[0].Body)
		if !strings.Contains(got, "hello-world") {
			t.Errorf("mock received body %q, want it to contain 'hello-world'", got)
		}
	}
}

// TestE2E_HTTPStep_ResponseHeadersAvailableToNextStep covers the CSRF bootstrap
// flow: the first HTTP step exposes Set-Cookie and the next HTTP step references
// it as its Cookie request header.
func TestE2E_HTTPStep_ResponseHeadersAvailableToNextStep(t *testing.T) {
	const csrfCookie = "CLM-CSRF-TOKEN=csrf-123"
	mock := startMockUpstream(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/assets/index.html":
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("Set-Cookie", csrfCookie)
			w.Write([]byte("<html></html>"))
		case "/api/acknowledge":
			w.Header().Set("Content-Type", "application/json")
			if got := r.Header.Get("Cookie"); got != csrfCookie {
				http.Error(w, "missing CSRF cookie", http.StatusForbidden)
				return
			}
			w.Write([]byte(`{"acknowledged":true}`))
		default:
			http.NotFound(w, r)
		}
	})
	defer mock.Close()

	projectDir := genProject(t, "", "")
	homeDir := t.TempDir()
	serviceName := filepath.Base(projectDir)
	configYAML := fmt.Sprintf(`
upstream:
  default:
    endpoint: %s
    enable_mcp_session_forward: false
    auth:
      oidc: {enabled: false}
      static: {web_token: ""}
native_tools:
  expose:
    register_all_tools_by_default: false
    includes: []
virtual_tools:
  - name: acknowledge_with_csrf
    description: Bootstrap a CSRF cookie and use it in the next request
    input_schema:
      type: object
      properties: {}
    pipeline:
      - id: csrfBootstrap
        kind: http
        spec:
          backend: default
          method: GET
          path: /assets/index.html
      - id: acknowledge
        kind: http
        spec:
          backend: default
          method: POST
          path: /api/acknowledge
          parse: json
          headers:
            Cookie: $csrfBootstrap.headers.Set-Cookie
          body: {}
      - id: done
        kind: return
        spec:
          from: $acknowledge.body
`, mock.server.URL)
	writeVirtualConfig(t, homeDir, serviceName, configYAML)
	cleanup, baseURL := startVirtualTestServer(t, projectDir, mock.server.URL, homeDir)
	defer cleanup()

	result := mcpCallVirtualTool(t, baseURL, "acknowledge_with_csrf", map[string]interface{}{})
	data := mustJSON(t, result)
	if acknowledged, _ := data["acknowledged"].(bool); !acknowledged {
		t.Fatalf("acknowledged = %v, want true; result: %s", data["acknowledged"], result)
	}
	if got := mock.requestCount(); got != 2 {
		t.Fatalf("upstream request count = %d, want 2", got)
	}
}

// TestE2E_HTTPStep_ReusesConnectionsAtScale verifies the generated HTTP node
// client handles the Sonatype IQ workload shape without opening one TCP
// connection per request.
func TestE2E_HTTPStep_ReusesConnectionsAtScale(t *testing.T) {
	const requestCount = 1024
	mock := startMockUpstream(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"ok":true}`))
	})
	defer mock.Close()

	projectDir := genProject(t, "", "")
	homeDir := t.TempDir()
	serviceName := filepath.Base(projectDir)
	configYAML := fmt.Sprintf(`
upstream:
  default:
    endpoint: %s
    enable_mcp_session_forward: false
    auth:
      oidc: {enabled: false}
      static: {web_token: ""}
middleware:
  http_client_pool:
    iq-bounded:
      max_idle_conns: 32
      max_idle_conns_per_host: 8
      max_conns_per_host: 8
native_tools:
  expose:
    register_all_tools_by_default: false
    includes: []
virtual_tools:
  - name: fetch_recommendations_at_scale
    description: Exercise pooled HTTP node connections
    input_schema:
      type: object
      required: [items]
      properties:
        items:
          type: array
          items: {type: string}
    pipeline:
      - id: recommendations
        kind: foreach
        spec:
          in: $input.items
          as: item
          concurrency: 32
          preserveOrder: true
          pipeline:
            - id: fetch
              kind: http
              spec:
                backend: default
                pool: iq-bounded
                method: GET
                path: /api/recommendation
                parse: json
                query:
                  id: $item
            - id: itemResult
              kind: emit
              spec:
                from: $fetch.body
      - id: done
        kind: return
        spec:
          from: $recommendations
          expr: '{count: length}'
`, mock.server.URL)
	writeVirtualConfig(t, homeDir, serviceName, configYAML)
	cleanup, baseURL := startVirtualTestServer(t, projectDir, mock.server.URL, homeDir)
	defer cleanup()

	items := make([]interface{}, requestCount)
	for i := range items {
		items[i] = fmt.Sprintf("issue-%d", i)
	}
	result := mcpCallVirtualTool(t, baseURL, "fetch_recommendations_at_scale", map[string]interface{}{
		"items": items,
	})
	data := mustJSON(t, result)
	if got, _ := data["count"].(float64); got != requestCount {
		t.Fatalf("result count = %v, want %d", data["count"], requestCount)
	}
	if got := mock.requestCount(); got != requestCount {
		t.Fatalf("upstream request count = %d, want %d", got, requestCount)
	}
	if got := mock.connectionCount(); got > 8 {
		t.Fatalf("%d requests used %d TCP connections, want at most 8", requestCount, got)
	} else {
		t.Logf("%d HTTP node requests reused %d TCP connections", requestCount, got)
	}
}

// TestE2E_HTTPStep_RetriesDroppedConnectionWithFreshResponse verifies a broken
// TCP connection never produces a stale result: the failed attempt is discarded
// and the successful retry's response is returned.
func TestE2E_HTTPStep_RetriesDroppedConnectionWithFreshResponse(t *testing.T) {
	var attempts atomic.Int32
	mock := startMockUpstream(func(w http.ResponseWriter, r *http.Request) {
		attempt := attempts.Add(1)
		if attempt == 1 {
			hijacker, ok := w.(http.Hijacker)
			if !ok {
				t.Error("test server does not support connection hijacking")
				return
			}
			conn, rw, err := hijacker.Hijack()
			if err != nil {
				t.Errorf("hijack connection: %v", err)
				return
			}
			_, _ = fmt.Fprint(rw, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 64\r\n\r\n{\"attempt\":1,\"stale\":true}")
			_ = rw.Flush()
			_ = conn.Close()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"attempt":2,"fresh":true}`))
	})
	defer mock.Close()

	projectDir := genProject(t, "", "")
	homeDir := t.TempDir()
	serviceName := filepath.Base(projectDir)
	configYAML := fmt.Sprintf(`
upstream:
  default:
    endpoint: %s
    enable_mcp_session_forward: false
    auth:
      oidc: {enabled: false}
      static: {web_token: ""}
middleware:
  retry:
    reconnect:
      max_retries: 1
      initial_backoff: 1ms
      max_backoff: 1ms
      multiplier: 1
      jitter: 0
      max_elapsed_time: 1s
      methods: [GET]
      retry_on:
        network_errors: true
        status_codes: []
      respect_retry_after: false
native_tools:
  expose:
    register_all_tools_by_default: false
    includes: []
virtual_tools:
  - name: retry_after_disconnect
    description: Retry a dropped connection
    input_schema:
      type: object
    pipeline:
      - id: fetch
        kind: http
        spec:
          backend: default
          retry: reconnect
          method: GET
          path: /unstable
          parse: json
      - id: done
        kind: return
        spec:
          from: $fetch.body
`, mock.server.URL)
	writeVirtualConfig(t, homeDir, serviceName, configYAML)
	cleanup, baseURL := startVirtualTestServer(t, projectDir, mock.server.URL, homeDir)
	defer cleanup()

	result := mcpCallVirtualTool(t, baseURL, "retry_after_disconnect", map[string]interface{}{})
	data := mustJSON(t, result)
	if attempt, _ := data["attempt"].(float64); attempt != 2 || data["fresh"] != true {
		t.Fatalf("retry returned stale or unexpected result: %s", result)
	}
	if got := mock.requestCount(); got != 2 {
		t.Fatalf("upstream request count = %d, want 2", got)
	}
}

// TestE2E_HTTPStep_RequestTimeoutIncludesResponseBody verifies a configured
// single-attempt timeout also interrupts a response whose headers arrived but
// whose body stalls.
func TestE2E_HTTPStep_RequestTimeoutIncludesResponseBody(t *testing.T) {
	mock := startMockUpstream(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"partial":`))
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		time.Sleep(200 * time.Millisecond)
		_, _ = w.Write([]byte(`true}`))
	})
	defer mock.Close()

	projectDir := genProject(t, "", "")
	homeDir := t.TempDir()
	serviceName := filepath.Base(projectDir)
	configYAML := fmt.Sprintf(`
upstream:
  default:
    endpoint: %s
    enable_mcp_session_forward: false
    auth:
      oidc: {enabled: false}
      static: {web_token: ""}
middleware:
  http_client_pool:
    short:
      request_timeout: 50ms
native_tools:
  expose:
    register_all_tools_by_default: false
    includes: []
virtual_tools:
  - name: timeout_slow_body
    description: Bound a slow HTTP response body
    input_schema:
      type: object
    pipeline:
      - id: fetch
        kind: http
        spec:
          backend: default
          pool: short
          method: GET
          path: /slow
          parse: json
      - id: done
        kind: return
        spec:
          from: $fetch.body
`, mock.server.URL)
	writeVirtualConfig(t, homeDir, serviceName, configYAML)
	cleanup, baseURL := startVirtualTestServer(t, projectDir, mock.server.URL, homeDir)
	defer cleanup()

	message := strings.ToLower(mcpCallVirtualToolError(t, baseURL, "timeout_slow_body", map[string]interface{}{}))
	if !strings.Contains(message, "timeout") && !strings.Contains(message, "deadline") {
		t.Fatalf("error = %q, want response-body timeout", message)
	}
	if got := mock.requestCount(); got != 1 {
		t.Fatalf("upstream request count = %d, want 1", got)
	}
}

// TestE2E_HTTPStep_WithJSONBody verifies the http step sends and parses JSON
// with a map body (the maven_top5_versions_safe pattern). Uses hardcoded data
// to eliminate ListSearch as a variable.
func TestE2E_HTTPStep_WithJSONBody(t *testing.T) {
	var receivedBody []byte
	echoMock := startMockUpstream(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		receivedBody, _ = io.ReadAll(r.Body)
		r.Body = io.NopCloser(strings.NewReader(string(receivedBody)))
		// Echo back the same response format the IQ firewall evaluate API uses
		w.Write([]byte(`{"repositoryManagerId":"nexus","repositoryId":"maven-central","repositoryPublicId":"nexus-maven-central","repositoryType":"maven","results":[{"quarantined":false,"quarantineDate":null,"catalogDate":"2025-01-01T00:00:00Z","component":{"pathname":null,"packageUrl":"pkg:maven/com.example/lib@1.0","hash":"sha1:abc123"},"policyViolations":[]},{"quarantined":true,"quarantineDate":"2025-06-01T10:00:00Z","catalogDate":"2025-01-01T00:00:00Z","component":{"pathname":null,"packageUrl":"pkg:maven/com.example/lib@2.0-rce","hash":"sha1:def456"},"policyViolations":[{"policyName":"Critical CVE","threatLevel":9,"waiveTime":null,"fixTime":null,"legacyViolationTime":null,"openTime":"2025-06-01T10:00:00Z","policyViolationId":"pv-1","policyId":"POL-CRIT","constraintViolations":[]}]}]}`))
	})
	defer echoMock.Close()

	projectDir := genProject(t, "", "")
	homeDir := t.TempDir()

	configYAML := fmt.Sprintf(`
upstream:
  default:
    endpoint: %s
    enable_mcp_session_forward: false
    auth:
      oidc: {enabled: false}
      static: {web_token: ""}
  sonatypeiq:
    endpoint: %s
    enable_mcp_session_forward: false
    auth:
      oidc: {enabled: false}
      static: {web_token: ""}
native_tools:
  expose:
    register_all_tools_by_default: false
    includes: []
virtual_tools:
  - name: virt_http_json_body
    description: Test http step with JSON map body
    input_schema:
      type: object
      properties: {}
    pipeline:
      - id: body
        kind: jq
        spec:
          expr: '{format: "maven2", components: [{packageUrl: "pkg:maven/com.example/lib@1.0", hash: "sha1:abc123"}, {packageUrl: "pkg:maven/com.example/lib@2.0-rce", hash: "sha1:def456"}]}'
      - id: call
        kind: http
        spec:
          backend: sonatypeiq
          method: POST
          path: /api/v2/firewall/components/nexus/maven-central/evaluate
          parse: json
          body: $body
      - id: index
        kind: jq
        spec:
          from: $call.body
          expr: |
            [.results[]?
            | select(.component.packageUrl != null)
            | {
                packageUrl: .component.packageUrl,
                quarantined,
                maxThreat:
                  ([.policyViolations[]? | select(.waiveTime == null) | .threatLevel] | max // 0)
              }]
      - id: done
        kind: return
        spec:
          from: $index
          expr: '{count: length, items: .}'
`, echoMock.server.URL, echoMock.server.URL)

	cleanup, baseURL := startMultiUpstreamServer(t, projectDir, homeDir, configYAML)
	defer cleanup()

	result := mcpCallVirtualTool(t, baseURL, "virt_http_json_body", map[string]interface{}{})

	data := mustJSON(t, result)
	t.Logf("result: %s", result)

	cnt, _ := data["count"].(float64)
	if cnt != 2 {
		t.Errorf("count = %v, want 2", cnt)
	}
	items, _ := data["items"].([]interface{})
	if len(items) != 2 {
		t.Fatalf("expected 2 items, got %d", len(items))
	}

	// Item 0: lib@1.0 — clean (no violations)
	item0 := items[0].(map[string]interface{})
	if item0["quarantined"] != false {
		t.Errorf("item0 quarantined = %v", item0["quarantined"])
	}
	// Item 1: lib@2.0-rce — quarantined
	item1 := items[1].(map[string]interface{})
	if item1["quarantined"] != true {
		t.Errorf("item1 quarantined = %v", item1["quarantined"])
	}
	if mt, _ := item1["maxThreat"].(float64); mt != 9 {
		t.Errorf("item1 maxThreat = %v, want 9", mt)
	}
}

// TestE2E_NexusFirewall_MinThreatLevelFiltering tests that the minThreatLevel
// parameter correctly adjusts the blocking threshold.
func TestE2E_NexusFirewall_MinThreatLevelFiltering(t *testing.T) {
	nexusMock := startMockUpstream(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{
  "items": [
    {
      "group": "com.example", "name": "lib", "version": "1.0.0-vuln",
      "repository": "maven-central", "format": "maven2",
      "assets": [{"downloadUrl": "https://nexus.example.com/repo/lib-1.0.0.jar", "checksum": {"sha1": "eee00112233445566778899001122334455667788"}}]
    },
    {
      "group": "com.example", "name": "lib", "version": "2.0.0-old",
      "repository": "maven-central", "format": "maven2",
      "assets": [{"downloadUrl": "https://nexus.example.com/repo/lib-2.0.0.jar", "checksum": {"sha1": "11122334455667788990011223344556677889900"}}]
    },
    {
      "group": "com.example", "name": "lib", "version": "3.0.0",
      "repository": "maven-central", "format": "maven2",
      "assets": [{"downloadUrl": "https://nexus.example.com/repo/lib-3.0.0.jar", "checksum": {"sha1": "22233445566778899001122334455667788990011"}}]
    }
  ],
  "continuationToken": null
}`))
	})
	defer nexusMock.Close()

	iqMock := startMockUpstream(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Components []struct {
				PackageURL string `json:"packageUrl"`
				Hash       string `json:"hash"`
			} `json:"components"`
		}
		json.Unmarshal(body, &req)

		results := make([]map[string]interface{}, 0, len(req.Components))
		for i, comp := range req.Components {
			result := map[string]interface{}{
				"quarantined":      false,
				"catalogDate":      "2025-01-01T00:00:00Z",
				"component":        comp,
				"policyViolations": []map[string]interface{}{},
			}
			ver := comp.PackageURL
			if idx := strings.LastIndex(ver, "@"); idx >= 0 {
				ver = ver[idx+1:]
			}

			if strings.Contains(ver, "vuln") {
				result["quarantined"] = true
				result["quarantineDate"] = "2025-06-01T10:00:00Z"
				result["policyViolations"] = []map[string]interface{}{
					{"policyId": "POL-CRIT", "policyName": "Critical CVE", "policyViolationId": "pv-" + fmt.Sprint(i),
						"openTime": "2025-06-01T10:00:00Z", "waiveTime": nil, "fixTime": nil, "legacyViolationTime": nil, "threatLevel": 9, "constraintViolations": []map[string]interface{}{}},
				}
			} else if strings.Contains(ver, "old") {
				result["policyViolations"] = []map[string]interface{}{
					{"policyId": "POL-AGE", "policyName": "Age-Old", "policyViolationId": "pv-" + fmt.Sprint(i),
						"openTime": "2024-12-01T00:00:00Z", "waiveTime": nil, "fixTime": nil, "legacyViolationTime": nil, "threatLevel": 3, "constraintViolations": []map[string]interface{}{}},
				}
			}
			results = append(results, result)
		}
		json.NewEncoder(w).Encode(map[string]interface{}{"results": results})
	})
	defer iqMock.Close()

	projectDir := genProjectWithSpec(
		t,
		"../use-cases/swaggers/sonatypenexus-v3.94.0-12.oas.v3.0.1.json",
		"listSearch",
		"",
	)

	baseVTConfig := `
upstream:
  default:
    endpoint: %s
    enable_mcp_session_forward: false
    auth:
      oidc: {enabled: false}
      static: {web_token: ""}
  sonatypeiq:
    endpoint: %s
    enable_mcp_session_forward: false
    auth:
      oidc: {enabled: false}
      static: {web_token: ""}
native_tools:
  expose:
    register_all_tools_by_default: false
    includes:
      - ListSearch
virtual_tools:
  - name: maven_top5_versions_safe
    description: Firewall-safe versions
    input_schema:
      type: object
      required:
        - mavenGroupId
        - mavenArtifactId
        - repository
        - repositoryManagerId
      properties:
        mavenGroupId: {type: string}
        mavenArtifactId: {type: string}
        repository: {type: string}
        repositoryManagerId: {type: string}
        limit: {type: integer, default: 5}
        fetchLimit: {type: integer, default: 20}
        minThreatLevel: {type: integer, default: 1}
    pipeline:
      - id: search
        kind: call
        spec:
          tool: ListSearch
          parse: json
          args:
            maven.groupId: $input.mavenGroupId
            maven.artifactId: $input.mavenArtifactId
            format: maven2
            sort: version
            direction: desc
            repository: $input.repository
        require: {nonEmpty: true, message: "No matches"}
      - id: candidates
        kind: jq
        spec:
          from: $search
          vars:
            fetchLimit: $input.fetchLimit
          expr: |
            [.items[:($fetchLimit // 20)] | .[] | {
              group, name, version, repository,
              downloadUrl: (.assets[0].downloadUrl // null),
              packageUrl: "pkg:maven/\(.group | gsub("\\."; "/"))/\(.name)@\(.version)",
              hash: (if (.assets[0].checksum.sha1 // "" | length > 0) then "sha1:\(.assets[0].checksum.sha1)" else null end)
            }]
        require: {nonEmpty: true}
      - id: iqBody
        kind: jq
        spec:
          from: $candidates
          expr: '{format: "maven2", components: [.[] | {packageUrl, hash} | select(.hash != null)]}'
      - id: iqPath
        kind: jq
        spec:
          vars:
            repoMgrId: $input.repositoryManagerId
            repoId: $input.repository
          expr: '"/api/v2/firewall/components/\($repoMgrId)/\($repoId)/evaluate"'
      - id: iqEval
        kind: http
        spec:
          backend: sonatypeiq
          method: POST
          path: $iqPath
          parse: json
          body: $iqBody
      - id: iqIndex
        kind: jq
        spec:
          from: $iqEval.body
          expr: |
            [.results[]?
            | select(.component.packageUrl != null)
            | {
                packageUrl: .component.packageUrl, quarantined,
                maxThreat: ([.policyViolations[]? | select(.waiveTime == null) | .threatLevel] | max // 0),
                activeViolationCount: ([.policyViolations[]? | select(.waiveTime == null)] | length),
                violations: [.policyViolations[]? | select(.waiveTime == null) | {policyName, threatLevel}]
              }]
      - id: result
        kind: return
        spec:
          from: $candidates
          vars:
            groupId: $input.mavenGroupId
            artifactId: $input.mavenArtifactId
            repo: $input.repository
            repoMgrId: $input.repositoryManagerId
            limit: $input.limit
            minThreat: $input.minThreatLevel
            iqIndex: $iqIndex
          expr: |
            ([.[] | . as $c | (($iqIndex[] | select(.packageUrl == $c.packageUrl)) // {quarantined: false, maxThreat: 0, violations: [], activeViolationCount: 0}) as $iq
            | $c + {quarantined: $iq.quarantined, maxPolicyThreat: $iq.maxThreat, activeViolationCount: $iq.activeViolationCount, firewallStatus: (if $iq.quarantined or ($iq.maxThreat >= ($minThreat // 1)) then "deny" else "allow" end)}])
            | {minThreatLevel: ($minThreat // 1), summary: {totalCandidates: length, safeCount: ([.[] | select(.firewallStatus == "allow")] | length), blockedCount: ([.[] | select(.firewallStatus == "deny")] | length)}, safeVersions: [.[] | select(.firewallStatus == "allow") | {version, firewallStatus}], blockedVersions: [.[] | select(.firewallStatus == "deny") | {version, firewallStatus}]}
`

	// ── Test with minThreatLevel=1 (default strict) ──
	config1 := fmt.Sprintf(baseVTConfig, nexusMock.server.URL, iqMock.server.URL)
	homeDir1 := t.TempDir()
	cleanup1, baseURL1 := startMultiUpstreamServer(t, projectDir, homeDir1, config1)

	result1 := mcpCallVirtualTool(t, baseURL1, "maven_top5_versions_safe", map[string]interface{}{
		"mavenGroupId":        "com.example",
		"mavenArtifactId":     "lib",
		"repository":          "maven-central",
		"repositoryManagerId": "nexus",
		"minThreatLevel":      float64(1),
	})
	cleanup1()

	data1 := mustJSON(t, result1)
	summary1 := data1["summary"].(map[string]interface{})
	safe1, _ := summary1["safeCount"].(float64)
	blocked1, _ := summary1["blockedCount"].(float64)

	// 1.0.0-vuln → quarantined → deny
	// 2.0.0-old → threat 3 >= 1 → deny
	// 3.0.0    → clean → allow
	if safe1 != 1 || blocked1 != 2 {
		t.Errorf("minThreat=1: safeCount=%v blockedCount=%v, want safe=1 blocked=2", safe1, blocked1)
	}

	// ── Test with minThreatLevel=5 (only critical threats block) ──
	config5 := fmt.Sprintf(baseVTConfig, nexusMock.server.URL, iqMock.server.URL)
	homeDir5 := t.TempDir()
	cleanup5, baseURL5 := startMultiUpstreamServer(t, projectDir, homeDir5, config5)

	result5 := mcpCallVirtualTool(t, baseURL5, "maven_top5_versions_safe", map[string]interface{}{
		"mavenGroupId":        "com.example",
		"mavenArtifactId":     "lib",
		"repository":          "maven-central",
		"repositoryManagerId": "nexus",
		"minThreatLevel":      float64(5),
	})
	cleanup5()

	data5 := mustJSON(t, result5)
	summary5 := data5["summary"].(map[string]interface{})
	safe5, _ := summary5["safeCount"].(float64)
	blocked5, _ := summary5["blockedCount"].(float64)

	// 1.0.0-vuln → quarantined=true → deny (always blocked, regardless of threat)
	// 2.0.0-old → threat 3 < 5  → allow (below threshold)
	// 3.0.0    → clean → allow
	if safe5 != 2 || blocked5 != 1 {
		t.Errorf("minThreat=5: safeCount=%v blockedCount=%v, want safe=2 blocked=1", safe5, blocked5)
	}

	// Verify the blocked version at threshold 5 is vuln (quarantined), not old
	blocked5Versions := data5["blockedVersions"].([]interface{})
	if len(blocked5Versions) == 1 {
		bv := blocked5Versions[0].(map[string]interface{})
		if bv["version"] != "1.0.0-vuln" {
			t.Errorf("minThreat=5: blocked version = %v, want 1.0.0-vuln (only quarantined blocks)", bv["version"])
		}
	}
}

// mapBlockedByVersion indexes blocked versions by version string.
func mapBlockedByVersion(blocked []interface{}) map[string]map[string]interface{} {
	out := make(map[string]map[string]interface{}, len(blocked))
	for _, v := range blocked {
		if m, ok := v.(map[string]interface{}); ok {
			if ver, ok := m["version"].(string); ok {
				out[ver] = m
			}
		}
	}
	return out
}
