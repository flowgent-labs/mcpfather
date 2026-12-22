package tests

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/flowgent-labs/mcpfather/pkg/generator/mcpvirtual/config"
	"github.com/flowgent-labs/mcpfather/pkg/generator/mcpvirtual/engine"
	"github.com/flowgent-labs/mcpfather/pkg/generator/mcpvirtual/pipeline"
	"gopkg.in/yaml.v3"
)

const (
	kubernetesToolExample = "k8s-basic-diagnosis-example-config.yaml"
	flinkLifecycleExample = "k8s-flink-diagnosis-example-config.yaml"
	fixtureKubeconfig     = "$HOME/.kube/config.gke.myproject_automation"
	fixtureTraceEnv       = "MCPFATHER_KUBERNETES_FIXTURE_TRACE"
)

type kubernetesInvocation struct {
	Args         []string
	Kubeconfig   string
	KubeLogLevel string
	FixtureLabel string
	Stdin        string
}

var fixtureRelayVariable = regexp.MustCompile(`\$\$|\$\{[A-Za-z_][A-Za-z0-9_]*\}|\$[A-Za-z_][A-Za-z0-9_]*`)

func kubernetesFixtureOutput(args []string, stdin []byte) json.RawMessage {
	switch {
	case slices.Contains(args, "--dry-run=client"):
		var resource map[string]any
		if err := yaml.Unmarshal(stdin, &resource); err != nil {
			return json.RawMessage(`null`)
		}
		data, _ := json.Marshal(resource)
		return data
	case slices.Contains(args, "--field-selector=metadata.name=session"):
		return json.RawMessage(`{"items":[{"metadata":{"name":"session"},"spec":{}}]}`)
	case slices.Contains(args, "--field-selector=metadata.name=stream.v2"):
		return json.RawMessage(`{"items":[{"metadata":{"name":"stream.v2"},"spec":{"job":{"state":"running"}}}]}`)
	case slices.Contains(args, "flinkdeployments.flink.apache.org"):
		return json.RawMessage(`{"items":[{"metadata":{"name":"session"},"spec":{}},{"metadata":{"name":"stream.v2","namespace":"flink"},"spec":{"job":{"state":"running"}},"status":{"jobStatus":{"state":"RUNNING"},"lifecycleState":"STABLE"}}]}`)
	case slices.Contains(args, "configmap/settings"):
		return json.RawMessage(`"kind: ConfigMap\nmetadata:\n  name: settings\ndata:\n  logging: debug\n"`)
	case slices.Contains(args, "service/api"):
		return json.RawMessage(`{"metadata":{"name":"api"}}`)
	case slices.Contains(args, "endpointslices.discovery.k8s.io"):
		return json.RawMessage(`{"items":[{"endpoints":[{"addresses":["10.0.0.42"],"conditions":{"ready":true}}]}]}`)
	default:
		return json.RawMessage(`{"fixture":"ok"}`)
	}
}

func TestScenario_KubernetesRelayProcess(t *testing.T) {
	trace := os.Getenv(fixtureTraceEnv)
	if trace == "" {
		return
	}
	logFile, err := os.OpenFile(trace, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	args := os.Args[3:]
	stdin, err := io.ReadAll(os.Stdin)
	if err != nil {
		t.Fatal(err)
	}
	writeErr := json.NewEncoder(logFile).Encode(kubernetesInvocation{
		Args: args, Kubeconfig: os.Getenv("KUBECONFIG"), KubeLogLevel: os.Getenv("KUBE_LOG_LEVEL"),
		FixtureLabel: os.Getenv("RELAY_FIXTURE_LABEL"), Stdin: string(stdin),
	})
	if closeErr := logFile.Close(); closeErr != nil || writeErr != nil {
		t.Fatalf("write fixture trace: %v, close: %v", writeErr, closeErr)
	}
	if _, err := os.Stdout.Write(kubernetesFixtureOutput(args, stdin)); err != nil {
		t.Fatal(err)
	}
	os.Exit(0)
}

func relayFixtureKubeconfig(trace string) string {
	return filepath.Join(filepath.Dir(trace), "relay-home") + strings.TrimPrefix(fixtureKubeconfig, "$HOME")
}

func kubernetesRelayFixtureEnv(params pipeline.CommandParams, trace string) ([]string, bool) {
	if !slices.Contains([]string{"kubectl", "egctl"}, params.Command) {
		return nil, false
	}
	env := []string{"MCPFATHER_IT_LOCAL_ONLY=1", fixtureTraceEnv + "=" + trace}
	home := filepath.Join(filepath.Dir(trace), "relay-home")
	exported := map[string]string{
		"KUBECONFIG":          relayFixtureKubeconfig(trace),
		"KUBE_LOG_LEVEL":      "1",
		"LABEL":               "diagnostic fixture",
		"RELAY_FIXTURE_LABEL": "prefix-diagnostic fixture/diagnostic fixture",
	}
	for key, value := range params.Env {
		known := true
		expanded := fixtureRelayVariable.ReplaceAllStringFunc(value, func(token string) string {
			if token == "$$" {
				return "$"
			}
			name := strings.Trim(token[1:], "{}")
			if name == "HOME" {
				return home
			}
			replacement, found := exported[name]
			known = known && found
			return replacement
		})
		want, allowed := exported[key]
		if !known || !allowed || expanded != want {
			return nil, false
		}
		env = append(env, key+"="+expanded)
	}
	return env, true
}

func loadKubernetesTools(t *testing.T, example string) *config.Config {
	t.Helper()
	path := filepath.Join(repoRoot(t), "pkg", "generator", "skills", "virtual-tool-creator", "resources", example)
	cfg, err := config.LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func loadKubernetesDiagnostics(t *testing.T) *config.Config {
	t.Helper()
	basic := loadKubernetesTools(t, kubernetesToolExample)
	flink := loadKubernetesTools(t, flinkLifecycleExample)
	for _, tool := range basic.VirtualTools {
		if strings.HasPrefix(tool.Name, "k8s_basic_flink_") {
			t.Fatalf("Flink tool is still in the basic example: %s", tool.Name)
		}
	}
	for _, tool := range flink.VirtualTools {
		if !strings.HasPrefix(tool.Name, "k8s_flink_") {
			t.Fatalf("unexpected tool in the Flink example: %s", tool.Name)
		}
	}
	basic.VirtualTools = append(basic.VirtualTools, flink.VirtualTools...)
	for _, tool := range basic.VirtualTools {
		properties, _ := tool.InputSchema["properties"].(map[string]any)
		if scoped := strings.Contains(tool.Name, "_for_"); (properties["namespace"] == nil) != scoped {
			t.Fatalf("unexpected namespace input for %s (scoped: %v)", tool.Name, scoped)
		}
	}
	return basic
}

func kubernetesFixtureTools(t *testing.T, cfg *config.Config) (map[string]pipeline.VirtualToolEntry, string) {
	t.Helper()
	trace := filepath.Join(t.TempDir(), "invocations.jsonl")
	for _, tool := range cfg.VirtualTools {
		for _, step := range tool.Pipeline {
			if step.Kind != "command" {
				continue
			}
			spec := step.Spec.Command
			if !slices.Contains([]string{"kubectl", "egctl"}, spec.Command) || spec.Mode != "jsonrpc2" ||
				spec.Upstream != exampleRelayUpstream || spec.Env["KUBECONFIG"] == "" {
				t.Fatalf("unexpected executable configuration in %s: %#v", tool.Name, spec)
			}
		}
	}
	transport, err := engine.NewHTTPCommandTransport(startKubernetesRelayFixture(t, trace))
	if err != nil {
		t.Fatal(err)
	}
	e, err := engine.NewFromConfig(cfg, nil, exampleCommandUpstream{transport: transport})
	if err != nil {
		t.Fatal(err)
	}
	entries, err := e.Tools()
	if err != nil {
		t.Fatal(err)
	}
	tools := make(map[string]pipeline.VirtualToolEntry, len(entries))
	for _, tool := range entries {
		tools[tool.Name] = tool
	}
	return tools, trace
}

func startKubernetesRelayFixture(t *testing.T, trace string) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req pipeline.CommandRequest
		if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&req) != nil ||
			req.JSONRPC != "2.0" || req.Method != pipeline.CommandMethod || req.ID == "" || req.Params.Output.Mode != "inline" {
			http.Error(w, "expected an inline JSON-RPC command", http.StatusBadRequest)
			return
		}
		reply := pipeline.CommandResponse{JSONRPC: "2.0", ID: req.ID}
		env, ok := kubernetesRelayFixtureEnv(req.Params, trace)
		if !ok {
			reply.Error = &pipeline.CommandError{Code: -32000, Message: "command environment is not allowlisted",
				Data: pipeline.CommandErrorData{ExitCode: -1, Reason: "permission_denied"}}
			_ = json.NewEncoder(w).Encode(reply)
			return
		}
		args := append([]string{"-test.run=^TestScenario_KubernetesRelayProcess$", "--", req.Params.Command}, req.Params.Args...)
		cmd := exec.CommandContext(r.Context(), exe, args...)
		cmd.Env = env
		stdin, err := base64.StdEncoding.DecodeString(req.Params.StdinBase64)
		if err != nil {
			t.Error(err)
			http.Error(w, "invalid stdin", http.StatusBadRequest)
			return
		}
		cmd.Stdin = bytes.NewReader(stdin)
		stdout, err := cmd.Output()
		if err != nil {
			t.Error(err)
			http.Error(w, "fixture command failed", http.StatusInternalServerError)
			return
		}
		reply.Result = &pipeline.CommandResult{Stdout: stdout}
		if err := json.NewEncoder(w).Encode(reply); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(relay.Close)
	return relay.URL
}

func kubernetesTrace(t *testing.T, path string) []kubernetesInvocation {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var calls []kubernetesInvocation
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var call kubernetesInvocation
		if err := json.Unmarshal([]byte(line), &call); err != nil {
			t.Fatalf("read invocation: %v", err)
		}
		calls = append(calls, call)
	}
	return calls
}

func TestScenario_KubernetesTroubleshootingTools(t *testing.T) {
	kube := func(namespace string, args ...string) kubernetesInvocation {
		return kubernetesInvocation{
			Args: append([]string{"kubectl", "--namespace=" + namespace, "--request-timeout=15s"}, args...),
		}
	}
	probe := func(args ...string) kubernetesInvocation {
		return kube("workloads", append([]string{"exec", "pod/mcp-diagnostics-0", "--container=diagnostics", "--pod-running-timeout=5s", "--"}, args...)...)
	}
	flinkDescribe := func(namespace string) []kubernetesInvocation {
		return []kubernetesInvocation{
			kube(namespace, "get", "flinkdeployments.flink.apache.org", "--field-selector=metadata.name=stream.v2", "-o", "json"),
			kube(namespace, "describe", "flinkdeployments.flink.apache.org/stream.v2"),
		}
	}
	for _, tc := range []struct {
		name  string
		input map[string]any
		want  []kubernetesInvocation
	}{
		{"k8s_basic_deployment_list", nil, []kubernetesInvocation{kube("workloads", "get", "deployments.apps", "-o", "wide")}},
		{"k8s_basic_statefulset_list", nil, []kubernetesInvocation{kube("workloads", "get", "statefulsets.apps", "-o", "wide")}},
		{"k8s_basic_pod_list", map[string]any{"namespace": "flink"}, []kubernetesInvocation{kube("flink", "get", "pods", "-o", "wide")}},
		{"k8s_basic_deployment_describe", map[string]any{"name": "api"}, []kubernetesInvocation{kube("workloads", "describe", "deployments.apps/api")}},
		{"k8s_basic_deployment_describe_for_platdev", map[string]any{"name": "api"}, []kubernetesInvocation{kube("platdev", "describe", "deployments.apps/api")}},
		{"k8s_basic_deployment_yaml", map[string]any{"name": "api"}, []kubernetesInvocation{kube("workloads", "get", "deployments.apps/api", "-o", "yaml")}},
		{"k8s_basic_pod_describe", map[string]any{"name": "pod-1", "namespace": "flink"}, []kubernetesInvocation{kube("flink", "describe", "pod/pod-1")}},
		{"k8s_basic_pod_yaml", map[string]any{"name": "pod-1"}, []kubernetesInvocation{kube("workloads", "get", "pod/pod-1", "-o", "yaml")}},
		{"k8s_basic_service_describe", map[string]any{"name": "api"}, []kubernetesInvocation{kube("workloads", "describe", "service/api")}},
		{"k8s_basic_service_yaml", map[string]any{"name": "api"}, []kubernetesInvocation{kube("workloads", "get", "service/api", "-o", "yaml")}},
		{"k8s_basic_pod_logs", map[string]any{"namespace": "flink", "pod": "stream-jobmanager-0", "container": "flink-main-container", "previous": true}, []kubernetesInvocation{
			kube("flink", "logs", "pod/stream-jobmanager-0", "--container=flink-main-container", "--previous=true", "--since=30m", "--since-time=", "--tail=200", "--limit-bytes=1048576", "--timestamps=true"),
		}},
		{"k8s_basic_pod_logs", map[string]any{"pod": "pod-1"}, []kubernetesInvocation{
			kube("workloads", "logs", "pod/pod-1", "--container=", "--previous=false", "--since=30m", "--since-time=", "--tail=200", "--limit-bytes=1048576", "--timestamps=true"),
		}},
		{"k8s_basic_pod_logs", map[string]any{"deployment": "api", "start_time": "2026-12-20T01:02:03Z", "tail_lines": 40}, []kubernetesInvocation{
			kube("workloads", "logs", "deployment/api", "--container=", "--previous=false", "--since=0s", "--since-time=2026-12-20T01:02:03Z", "--tail=40", "--limit-bytes=1048576", "--timestamps=true"),
		}},
		{"k8s_basic_event_list", map[string]any{"namespace": "flink"}, []kubernetesInvocation{kube("flink", "get", "events", "--sort-by=.metadata.creationTimestamp")}},
		{"k8s_basic_ingress_list", nil, []kubernetesInvocation{kube("workloads", "get", "ingresses.networking.k8s.io", "-o", "wide")}},
		{"k8s_basic_ingress_describe", map[string]any{"name": "api.main"}, []kubernetesInvocation{kube("workloads", "describe", "ingresses.networking.k8s.io/api.main")}},
		{"k8s_basic_service_endpoints", map[string]any{"name": "api", "namespace": "flink"}, []kubernetesInvocation{
			kube("flink", "get", "service/api", "-o", "json"),
			kube("flink", "get", "endpointslices.discovery.k8s.io", "--selector=kubernetes.io/service-name=api", "-o", "json"),
		}},
		{"k8s_basic_configmap_yaml", map[string]any{"name": "settings", "namespace": "flink"}, []kubernetesInvocation{kube("flink", "get", "configmap/settings", "-o", "yaml")}},
		{"k8s_basic_dns_lookup", map[string]any{"name": "api", "namespace": "flink", "probe_pod": "mcp-diagnostics-0"}, []kubernetesInvocation{probe("nslookup", "api.flink.svc.cluster.local.")}},
		{"k8s_basic_dns_resolver_config", map[string]any{"namespace": "workloads", "probe_container": "diagnostics"}, []kubernetesInvocation{probe("cat", "/etc/resolv.conf")}},
		{"k8s_basic_gateway_list", nil, []kubernetesInvocation{kube("workloads", "get", "gateways.gateway.networking.k8s.io", "-o", "wide")}},
		{"k8s_basic_httproute_list", nil, []kubernetesInvocation{kube("workloads", "get", "httproutes.gateway.networking.k8s.io", "-o", "wide")}},
		{"k8s_basic_envoyproxy_routes", map[string]any{"pod": "envoy-proxy-example-0"}, []kubernetesInvocation{{
			Args: []string{"egctl", "config", "envoy-proxy", "route", "--namespace=envoy-gateway-system", "envoy-proxy-example-0"},
		}}},
		{"k8s_flink_deployment_list", nil, []kubernetesInvocation{kube("flink", "get", "flinkdeployments.flink.apache.org", "-o", "json")}},
		{"k8s_flink_deployment_describe", map[string]any{"name": "stream.v2"}, flinkDescribe("flink")},
		{"k8s_flink_deployment_describe_for_platdev", map[string]any{"name": "stream.v2"}, flinkDescribe("platdev")},
		{"k8s_flink_deployment_logs", nil, []kubernetesInvocation{kube("flink-operator", "logs", "deployment/flink-kubernetes-operator", "--since=30m", "--since-time=", "--tail=200", "--limit-bytes=1048576", "--timestamps=true")}},
		{"k8s_flink_deployment_logs", map[string]any{"namespace": "flink", "deployment": "custom-operator", "lookback_minutes": 90, "limit_bytes": 4096, "timestamps": false}, []kubernetesInvocation{
			kube("flink", "logs", "deployment/custom-operator", "--since=90m", "--since-time=", "--tail=200", "--limit-bytes=4096", "--timestamps=false"),
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tools, trace := kubernetesFixtureTools(t, loadKubernetesDiagnostics(t))
			tool := tools[tc.name]
			if tool.Handler == nil || tool.Annotations["readOnlyHint"] != true {
				t.Fatalf("diagnostic tool was not registered as read-only: %#v", tool.Annotations)
			}
			result, err := tool.Handler(t.Context(), tc.input)
			if err != nil {
				t.Fatal(err)
			}
			for i := range tc.want {
				tc.want[i].Kubeconfig = relayFixtureKubeconfig(trace)
				tc.want[i].KubeLogLevel = "1"
			}
			if got := kubernetesTrace(t, trace); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("CLI invocations = %#v, want %#v", got, tc.want)
			}
			switch tc.name {
			case "k8s_basic_service_endpoints":
				data := mustJSON(t, result.Content[0].Text)
				slicesResult := data["endpoint_slices"].(map[string]any)["stdout"].(map[string]any)
				if len(slicesResult["items"].([]any)) != 1 || !strings.Contains(result.Content[0].Text, "10.0.0.42") {
					t.Fatalf("EndpointSlice output: %s", result.Content[0].Text)
				}
			case "k8s_basic_configmap_yaml":
				stdout := mustJSON(t, result.Content[0].Text)["stdout"].(string)
				if !strings.Contains(stdout, "kind: ConfigMap\n") || !strings.Contains(stdout, "  logging: debug\n") {
					t.Fatalf("ConfigMap YAML: %q", stdout)
				}
			case "k8s_flink_deployment_list":
				assertJSONEqual(t, []byte(`[{"name":"stream.v2","namespace":"flink","job_state":"RUNNING","lifecycle_state":"STABLE"}]`), result.Content[0].Text)
			}
		})
	}
}

func TestScenario_KubernetesRelayRejectsUnapprovedEnv(t *testing.T) {
	cfg := loadKubernetesTools(t, kubernetesToolExample)
	tool := cfg.VirtualTools[0]
	for _, step := range tool.Pipeline {
		if step.Kind == "command" {
			step.Spec.Command.Env["KUBECONFIG"] = "$HOME/.kube/unapproved.conf"
		}
	}
	tools, trace := kubernetesFixtureTools(t, cfg)
	_, err := tools[tool.Name].Handler(t.Context(), nil)
	var rpcErr *pipeline.CommandError
	if !errors.As(err, &rpcErr) || rpcErr.Data.Reason != "permission_denied" {
		t.Fatalf("expected environment policy denial, got %v", err)
	}
	if got := kubernetesTrace(t, trace); len(got) != 0 {
		t.Fatalf("rejected relay request started a process: %#v", got)
	}
}

func TestScenario_KubernetesRelayExpandsEnvValues(t *testing.T) {
	cfg := loadKubernetesTools(t, kubernetesToolExample)
	tool := cfg.VirtualTools[0]
	for _, step := range tool.Pipeline {
		if step.Kind == "command" {
			step.Spec.Command.Env["RELAY_FIXTURE_LABEL"] = "prefix-$LABEL/${LABEL}"
		}
	}
	tools, trace := kubernetesFixtureTools(t, cfg)
	if _, err := tools[tool.Name].Handler(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	got := kubernetesTrace(t, trace)
	if len(got) != 1 || got[0].Kubeconfig != relayFixtureKubeconfig(trace) ||
		got[0].FixtureLabel != "prefix-diagnostic fixture/diagnostic fixture" {
		t.Fatalf("unexpected child environment: %+v", got)
	}
}

func TestScenario_KubernetesTroubleshootingRejectsUnsafeInputs(t *testing.T) {
	tools, trace := kubernetesFixtureTools(t, loadKubernetesDiagnostics(t))
	for _, tc := range []struct {
		name  string
		input map[string]any
	}{
		{"k8s_basic_pod_list", map[string]any{"namespace": "kube-system"}},
		{"k8s_basic_pod_list", map[string]any{"namespace": []any{"workloads"}}},
		{"k8s_basic_pod_logs", map[string]any{"pod": "--all-pods"}},
		{"k8s_basic_pod_logs", map[string]any{"pod": "pod-1", "container": "--follow"}},
		{"k8s_basic_pod_logs", map[string]any{"pod": "pod-1", "previous": "true"}},
		{"k8s_basic_pod_logs", nil},
		{"k8s_basic_pod_logs", map[string]any{"pod": "pod-1", "deployment": "api"}},
		{"k8s_basic_pod_logs", map[string]any{"deployment": "jobs/api"}},
		{"k8s_basic_pod_logs", map[string]any{"pod": "pod-1", "start_time": "--follow"}},
		{"k8s_flink_deployment_logs", map[string]any{"tail_lines": -1}},
		{"k8s_basic_dns_lookup", map[string]any{"name": "another.namespace"}},
		{"k8s_basic_dns_lookup", map[string]any{"name": "api", "namespace": "default"}},
		{"k8s_basic_dns_lookup", map[string]any{"name": "api", "cluster_domain": "example.com"}},
		{"k8s_basic_dns_resolver_config", map[string]any{"probe_pod": "unlisted-pod"}},
		{"k8s_basic_envoyproxy_routes", map[string]any{"pod": "unlisted-pod"}},
		{"k8s_basic_service_endpoints", map[string]any{"name": "api,app=other"}},
		{"k8s_basic_ingress_describe", map[string]any{"name": "service/other"}},
		{"k8s_basic_configmap_yaml", map[string]any{"name": "settings\n--all-namespaces"}},
		{"k8s_basic_deployment_describe_for_platdev", map[string]any{"name": "api", "namespace": "flink"}},
		{"k8s_flink_deployment_describe", map[string]any{"name": "-f"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := tools[tc.name].Handler(t.Context(), tc.input); err == nil {
				t.Fatal("expected input validation error")
			}
		})
	}
	if calls := kubernetesTrace(t, trace); len(calls) != 0 {
		t.Fatalf("invalid input reached kubectl: %#v", calls)
	}
}

func TestScenario_FlinkLifecycleTools(t *testing.T) {
	t.Run("disabled by default", func(t *testing.T) {
		tools, _ := kubernetesFixtureTools(t, loadKubernetesTools(t, flinkLifecycleExample))
		for _, operation := range []string{"apply", "delete"} {
			if _, ok := tools["k8s_flink_deployment_"+operation]; ok {
				t.Fatalf("Flink %s tool should be disabled", operation)
			}
		}
		if len(tools) != 4 {
			t.Fatalf("Flink diagnostics should be registered, got %d tools", len(tools))
		}
	})
	t.Run("dynamic manifest and scoped namespace", func(t *testing.T) {
		cfg := loadKubernetesTools(t, flinkLifecycleExample)
		enabled := true
		for i := range cfg.VirtualTools {
			if cfg.VirtualTools[i].Enabled != nil {
				cfg.VirtualTools[i].Enabled = &enabled
			}
		}
		tools, trace := kubernetesFixtureTools(t, cfg)
		const manifest = "apiVersion: flink.apache.org/v1beta1\nkind: FlinkDeployment\nmetadata:\n  name: stream.v2\n  namespace: flink\nspec:\n  job:\n    state: running\n"
		const validated = `{"apiVersion":"flink.apache.org/v1beta1","kind":"FlinkDeployment","metadata":{"name":"stream.v2","namespace":"flink"},"spec":{"job":{"state":"running"}}}`
		encode := func(value string) string { return base64.StdEncoding.EncodeToString([]byte(value)) }
		var want []kubernetesInvocation
		add := func(stdin string, args ...string) {
			want = append(want, kubernetesInvocation{
				Args: append([]string{"kubectl", "--namespace=flink"}, args...), Kubeconfig: relayFixtureKubeconfig(trace), KubeLogLevel: "1", Stdin: stdin,
			})
		}
		apply := tools["k8s_flink_deployment_apply"]
		remove := tools["k8s_flink_deployment_delete"]
		for _, tool := range []pipeline.VirtualToolEntry{apply, remove} {
			if tool.Handler == nil || tool.Annotations["readOnlyHint"] != false || tool.Annotations["destructiveHint"] != true {
				t.Fatalf("unexpected lifecycle registration: %s %#v", tool.Name, tool.Annotations)
			}
		}
		for _, input := range []map[string]any{
			{"namespace": "default", "manifest_stdin_base64": encode(manifest)},
			{"path": "other.yaml", "manifest_stdin_base64": encode(manifest)},
			{"manifest_stdin_base64": "A==="},
			{},
		} {
			if _, err := apply.Handler(t.Context(), input); err == nil {
				t.Errorf("accepted invalid apply input: %v", input)
			}
		}
		if _, err := apply.Handler(t.Context(), map[string]any{"manifest_stdin_base64": encode(strings.Replace(manifest, "kind: FlinkDeployment", "kind: ConfigMap", 1))}); err == nil {
			t.Fatal("expected non-Flink manifest to fail")
		}
		badManifest := strings.Replace(manifest, "kind: FlinkDeployment", "kind: ConfigMap", 1)
		add(badManifest, "--request-timeout=25s", "create", "-f", "-", "--dry-run=client", "-o", "json")
		if _, err := apply.Handler(t.Context(), map[string]any{"manifest_stdin_base64": encode(manifest)}); err != nil {
			t.Fatal(err)
		}
		add(manifest, "--request-timeout=25s", "create", "-f", "-", "--dry-run=client", "-o", "json")
		lookup := []string{"--request-timeout=15s", "get", "flinkdeployments.flink.apache.org", "--field-selector=metadata.name=stream.v2", "-o", "json"}
		add("", lookup...)
		add(validated, "--request-timeout=25s", "apply", "-f", "-")
		if _, err := remove.Handler(t.Context(), map[string]any{"name": "stream.v2"}); err != nil {
			t.Fatal(err)
		}
		add("", lookup...)
		add("", "--request-timeout=25s", "delete", "flinkdeployments.flink.apache.org/stream.v2", "--ignore-not-found=true", "--wait=false")
		if got := kubernetesTrace(t, trace); !reflect.DeepEqual(got, want) {
			t.Fatalf("CLI invocations = %#v, want %#v", got, want)
		}
	})
	t.Run("reject session deployment", func(t *testing.T) {
		tools, trace := kubernetesFixtureTools(t, loadKubernetesTools(t, flinkLifecycleExample))
		_, err := tools["k8s_flink_deployment_describe"].Handler(t.Context(), map[string]any{"name": "session"})
		if err == nil || !strings.Contains(err.Error(), "application-mode FlinkDeployment not found") {
			t.Fatalf("expected session deployment to be rejected, got %v", err)
		}
		if calls := kubernetesTrace(t, trace); len(calls) != 1 || !slices.Contains(calls[0].Args, "--field-selector=metadata.name=session") {
			t.Fatalf("session deployment reached describe: %#v", calls)
		}
	})
}

func TestScenario_KubernetesEphemeralDNS(t *testing.T) {
	const name = "k8s_basic_dns_lookup_ephemeral"
	cfg := loadKubernetesTools(t, kubernetesToolExample)
	tools, _ := kubernetesFixtureTools(t, cfg)
	if _, ok := tools[name]; ok {
		t.Fatal("ephemeral DNS tool should be disabled by default")
	}

	cfg = loadKubernetesTools(t, kubernetesToolExample)
	enabled := true
	for i := range cfg.VirtualTools {
		if cfg.VirtualTools[i].Name == name {
			cfg.VirtualTools[i].Enabled = &enabled
		}
	}
	tools, trace := kubernetesFixtureTools(t, cfg)
	tool := tools[name]
	if tool.Handler == nil || tool.Annotations["readOnlyHint"] != false {
		t.Fatalf("ephemeral DNS tool should be registered as mutating once enabled: %#v", tool.Annotations)
	}
	for _, input := range []map[string]any{
		{"pod": "--copy-to=other", "name": "api"},
		{"pod": "api-v2", "name": "api", "service_namespace": "kube-system"},
		{"pod": "api-v2", "name": "api", "service_namespace": false},
	} {
		if _, err := tool.Handler(t.Context(), input); err == nil {
			t.Fatalf("invalid debug target accepted: %#v", input)
		}
	}
	for _, tc := range []struct {
		input   map[string]any
		service string
	}{
		{map[string]any{"namespace": "flink", "pod": "api-v2", "name": "api"}, "api.flink.svc.cluster.local."},
		{map[string]any{"namespace": "flink", "pod": "api-v2", "name": "api", "service_namespace": "workloads"}, "api.workloads.svc.cluster.local."},
	} {
		result, err := tool.Handler(t.Context(), tc.input)
		if err != nil {
			t.Fatal(err)
		}
		if result.IsError || !strings.Contains(result.Content[0].Text, "fixture") {
			t.Fatalf("unexpected attached DNS output: %#v", result)
		}
	}
	want := []kubernetesInvocation{}
	for _, service := range []string{"api.flink.svc.cluster.local.", "api.workloads.svc.cluster.local."} {
		want = append(want, kubernetesInvocation{
			Args: []string{"kubectl", "--namespace=flink", "--request-timeout=50s", "debug", "pod/api-v2",
				"--attach=true", "--quiet=true", "--profile=restricted",
				"--image=cgr.dev/chainguard/busybox:latest", "--", "nslookup", service},
			Kubeconfig:   relayFixtureKubeconfig(trace),
			KubeLogLevel: "1",
		})
	}
	if got := kubernetesTrace(t, trace); !reflect.DeepEqual(got, want) {
		t.Fatalf("CLI invocations = %#v, want %#v", got, want)
	}
}
