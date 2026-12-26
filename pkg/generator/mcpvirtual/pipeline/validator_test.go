package pipeline

import (
	"strings"
	"testing"

	"github.com/flowgent-labs/mcpfather/pkg/generator/mcpvirtual/permission"
	"gopkg.in/yaml.v3"
)

func TestLocalCommandPermissions(t *testing.T) {
	policy, err := permission.Compile(permission.Config{
		PrefixEnvs: []string{"KUBE_"},
		Allow:      []string{"Bash(cat *)", "WebFetch(domain:github.com)"},
		Deny:       []string{"Read(./.env)"},
	})
	if err != nil {
		t.Fatal(err)
	}
	spec := CommandSpec{
		Command: "cat", Shell: "bash", Backend: "command-local", WorkingDir: t.TempDir(),
		Env: map[string]string{"KUBE_CONTEXT": "fixture"}, Permissions: &CommandPolicy{Rules: policy, RequireAllow: true},
	}
	if err := spec.Authorize([]string{"notes.txt"}); err != nil {
		t.Fatal(err)
	}
	if err := spec.Authorize([]string{".env"}); err == nil {
		t.Fatal("expected a denied file operand")
	}
	spec.Env["OTHER_CONTEXT"] = "fixture"
	if err := spec.Authorize([]string{"notes.txt"}); err == nil {
		t.Fatal("expected a denied environment variable")
	}
}

func TestCommandBackendYAML(t *testing.T) {
	for _, test := range []struct{ name, selector string }{
		{"backend", "backend: command-exec\n"},
		{"old target", "target: command-exec\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var spec CommandSpec
			if err := yaml.Unmarshal([]byte("command: gcloud\n"+test.selector), &spec); err != nil {
				t.Fatal(err)
			}
			if spec.Backend != "command-exec" {
				t.Fatalf("backend = %q, want command-exec", spec.Backend)
			}
			data, err := yaml.Marshal(spec)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(data), "backend: command-exec") || strings.Contains(string(data), "target:") ||
				strings.Contains(string(data), "mode:") {
				t.Fatalf("command backend did not marshal with the canonical key:\n%s", data)
			}
		})
	}

	for _, field := range []string{"target: command-exec", "mode: jsonrpc2", "mode: null"} {
		var spec CommandSpec
		if err := yaml.Unmarshal([]byte("command: gcloud\nbackend: direct-exec\n"+field+"\n"), &spec); err == nil {
			t.Errorf("accepted backend with legacy selector %q", field)
		}
	}
}

func TestValidate_ValidPipeline(t *testing.T) {
	steps := []StepConfig{
		{ID: "getData", Kind: "call", Spec: StepSpec{Tool: "GetData", Args: map[string]interface{}{"id": "$input.id"}}},
		{ID: "transform", Kind: "jq", Spec: StepSpec{From: "$getData", Expr: ".items"}},
		{ID: "done", Kind: "return", Spec: StepSpec{From: "$transform"}},
	}
	if err := Validate(steps); err != nil {
		t.Fatal(err)
	}
}

func TestValidate_DuplicateID(t *testing.T) {
	steps := []StepConfig{
		{ID: "step1", Kind: "return", Spec: StepSpec{From: "$input"}},
		{ID: "step1", Kind: "return", Spec: StepSpec{From: "$input"}},
	}
	if err := Validate(steps); err == nil {
		t.Fatal("expected error for duplicate id")
	}
}

func TestValidate_MissingID(t *testing.T) {
	steps := []StepConfig{
		{ID: "", Kind: "return", Spec: StepSpec{From: "$input"}},
	}
	if err := Validate(steps); err == nil {
		t.Fatal("expected error for missing id")
	}
}

func TestValidate_UnknownKind(t *testing.T) {
	steps := []StepConfig{
		{ID: "step1", Kind: "unknown"},
	}
	if err := Validate(steps); err == nil {
		t.Fatal("expected error for unknown kind")
	}
}

func TestValidate_CallMissingTool(t *testing.T) {
	steps := []StepConfig{
		{ID: "step1", Kind: "call", Spec: StepSpec{Args: map[string]interface{}{}}},
	}
	if err := Validate(steps); err == nil {
		t.Fatal("expected error for call without tool")
	}
}

func TestValidate_CallMissingArgs(t *testing.T) {
	steps := []StepConfig{
		{ID: "step1", Kind: "call", Spec: StepSpec{Tool: "SomeTool"}},
	}
	if err := Validate(steps); err == nil {
		t.Fatal("expected error for call without args")
	}
}

func TestValidate_ProxyRouteAndLimits(t *testing.T) {
	invalidLimit := int64(0)
	for _, spec := range []StepSpec{
		{Backend: "$input.backend"},
		{Backend: "clickhouse", Upstream: "clickhouse"},
		{Backend: "clickhouse", Relay: "west"},
		{Backend: "clickhouse", Via: []string{"west"}},
		{Upstream: "$input.upstream", Tool: "run_query"},
		{Upstream: "clickhouse", Transport: "$input.transport", Tool: "run_query"},
		{Upstream: "clickhouse", Tool: "$input.tool"},
		{Upstream: "clickhouse", Tool: "run_query", Timeout: "-1s"},
		{Upstream: "clickhouse", Tool: "run_query", MaxResponseBytes: &invalidLimit},
	} {
		if err := Validate([]StepConfig{{ID: "query", Kind: "proxy", Spec: spec}}); err == nil {
			t.Errorf("proxy accepted invalid route or limits: %+v", spec)
		}
	}
}

func TestValidate_JQMissingExpr(t *testing.T) {
	steps := []StepConfig{
		{ID: "step1", Kind: "jq", Spec: StepSpec{From: "$data"}},
	}
	if err := Validate(steps); err == nil {
		t.Fatal("expected error for jq without expr")
	}
}

func TestValidate_ForeachMissingIn(t *testing.T) {
	steps := []StepConfig{
		{ID: "step1", Kind: "foreach", Spec: StepSpec{As: "item", Pipeline: []StepConfig{{ID: "emit1", Kind: "emit"}}}},
	}
	if err := Validate(steps); err == nil {
		t.Fatal("expected error for foreach without in")
	}
}

func TestValidate_ForeachMissingAs(t *testing.T) {
	steps := []StepConfig{
		{ID: "step1", Kind: "foreach", Spec: StepSpec{In: "$data", Pipeline: []StepConfig{{ID: "emit1", Kind: "emit"}}}},
	}
	if err := Validate(steps); err == nil {
		t.Fatal("expected error for foreach without as")
	}
}

func TestValidate_ForeachMissingEmit(t *testing.T) {
	steps := []StepConfig{
		{ID: "step1", Kind: "foreach", Spec: StepSpec{In: "$data", As: "item", Pipeline: []StepConfig{
			{ID: "call1", Kind: "call", Spec: StepSpec{Tool: "T", Args: map[string]interface{}{}}},
		}}},
	}
	if err := Validate(steps); err == nil {
		t.Fatal("expected error for foreach without emit")
	}
}

func TestValidate_ForeachNoReturn(t *testing.T) {
	steps := []StepConfig{
		{ID: "step1", Kind: "foreach", Spec: StepSpec{In: "$data", As: "item", Pipeline: []StepConfig{
			{ID: "ret1", Kind: "return", Spec: StepSpec{From: "$item"}},
		}}},
	}
	if err := Validate(steps); err == nil {
		t.Fatal("expected error for return inside foreach")
	}
}

func TestValidate_HTTPMissingBackend(t *testing.T) {
	steps := []StepConfig{
		{ID: "step1", Kind: "http", Spec: StepSpec{Method: "GET", Path: "/api"}},
	}
	if err := Validate(steps); err == nil {
		t.Fatal("expected error for http without backend")
	}
}

func TestValidate_HTTPRejectsMixedBackendSelectors(t *testing.T) {
	steps := []StepConfig{
		{ID: "request", Kind: "http", Spec: StepSpec{Backend: "iq", Upstream: "legacy", Method: "GET", Path: "/api"}},
	}
	if err := Validate(steps); err == nil {
		t.Fatal("accepted both the canonical and legacy backend selectors")
	}
}

func TestValidate_HTTPMissingMethod(t *testing.T) {
	steps := []StepConfig{
		{ID: "step1", Kind: "http", Spec: StepSpec{Backend: "iq", Path: "/api"}},
	}
	if err := Validate(steps); err == nil {
		t.Fatal("expected error for http without method")
	}
}

func TestValidate_HTTPMissingPath(t *testing.T) {
	steps := []StepConfig{
		{ID: "step1", Kind: "http", Spec: StepSpec{Backend: "iq", Method: "GET"}},
	}
	if err := Validate(steps); err == nil {
		t.Fatal("expected error for http without path")
	}
}

func TestValidate_HTTPValid(t *testing.T) {
	steps := []StepConfig{
		{ID: "fetch", Kind: "http", Spec: StepSpec{Backend: "iq", Method: "GET", Path: "/api/v2/components"}},
		{ID: "done", Kind: "return", Spec: StepSpec{From: "$fetch"}},
	}
	if err := Validate(steps); err != nil {
		t.Fatal(err)
	}
}

type stubHTTPMiddlewareValidator struct {
	pool   string
	retry  string
	method string
	err    error
}

func (v *stubHTTPMiddlewareValidator) ValidateHTTPMiddleware(pool, retry, method string) error {
	v.pool, v.retry, v.method = pool, retry, method
	return v.err
}

func TestValidateHTTPMiddleware_ForeachReference(t *testing.T) {
	validator := &stubHTTPMiddlewareValidator{}
	steps := []StepConfig{{ID: "items", Kind: "foreach", Spec: StepSpec{
		In: "$input.items", As: "item", Pipeline: []StepConfig{
			{ID: "fetch", Kind: "http", Spec: StepSpec{Backend: "iq", Pool: "iq-pool", Retry: "iq-read", Method: "POST", Path: "/api"}},
			{ID: "emit", Kind: "emit", Spec: StepSpec{From: "$fetch"}},
		},
	}}}
	if err := ValidateHTTPMiddleware(steps, validator); err != nil {
		t.Fatal(err)
	}
	if validator.pool != "iq-pool" || validator.retry != "iq-read" || validator.method != "POST" {
		t.Fatalf("unexpected middleware validation args: %+v", validator)
	}
}

func TestValidate_ForeachValid(t *testing.T) {
	steps := []StepConfig{
		{ID: "step1", Kind: "foreach", Spec: StepSpec{In: "$data", As: "item", Pipeline: []StepConfig{
			{ID: "emit1", Kind: "emit", Spec: StepSpec{From: "$item"}},
		}}},
	}
	if err := Validate(steps); err != nil {
		t.Fatal(err)
	}
}

func TestValidateReferences_Valid(t *testing.T) {
	steps := []StepConfig{
		{ID: "getData", Kind: "call", Spec: StepSpec{Tool: "GetData", Args: map[string]interface{}{"id": "$input.dataId"}}},
		{ID: "transform", Kind: "jq", Spec: StepSpec{From: "$getData", Expr: ".items"}},
		{ID: "done", Kind: "return", Spec: StepSpec{From: "$transform"}},
	}
	if err := ValidateReferences(steps); err != nil {
		t.Fatal(err)
	}
}

func TestValidateReferences_Unresolved(t *testing.T) {
	steps := []StepConfig{
		{ID: "getData", Kind: "call", Spec: StepSpec{Tool: "GetData", Args: map[string]interface{}{"id": "$unknownRef"}}},
	}
	if err := ValidateReferences(steps); err == nil {
		t.Fatal("expected error for unresolved reference")
	}
}

func TestValidateReferences_ForeachItemRef(t *testing.T) {
	steps := []StepConfig{
		{ID: "step1", Kind: "foreach", Spec: StepSpec{In: "$input.items", As: "item", Pipeline: []StepConfig{
			{ID: "emit1", Kind: "emit", Spec: StepSpec{From: "$item"}},
		}}},
	}
	if err := ValidateReferences(steps); err != nil {
		t.Fatal(err)
	}
}
