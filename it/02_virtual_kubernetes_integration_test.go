package tests

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/flowgent-labs/mcpfather/pkg/generator/mcpvirtual/config"
	"github.com/flowgent-labs/mcpfather/pkg/generator/mcpvirtual/engine"
	"github.com/flowgent-labs/mcpfather/pkg/generator/mcpvirtual/pipeline"
)

const (
	kubernetesToolExample = "k8s-basic-diagnosis-example-config.yaml"
	flinkLifecycleExample = "k8s-flink-diagnosis-example-config.yaml"
	kubernetesFixtureLog  = "MCPFATHER_KUBERNETES_TOOL_FIXTURE_LOG"
)

type kubernetesInvocation struct {
	Args       []string
	Kubeconfig string
}

func TestScenario_KubernetesToolCLI(t *testing.T) {
	trace := os.Getenv(kubernetesFixtureLog)
	if trace == "" {
		return
	}
	args := os.Args[3:]
	logFile, err := os.OpenFile(trace, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.NewEncoder(logFile).Encode(kubernetesInvocation{Args: args, Kubeconfig: os.Getenv("KUBECONFIG")}); err != nil {
		t.Fatal(err)
	}
	if err := logFile.Close(); err != nil {
		t.Fatal(err)
	}
	switch {
	case slices.Contains(args, "configmap/settings"):
		fmt.Println(`{"metadata":{"name":"settings","resourceVersion":"42"},"data":{"logging":"mock-private-value"},"binaryData":{"bundle":"AA=="}}`)
	case slices.Contains(args, "service/api"):
		fmt.Println(`{"metadata":{"name":"api"}}`)
	case slices.Contains(args, "endpointslices.discovery.k8s.io"):
		fmt.Println(`{"items":[{"endpoints":[{"addresses":["10.0.0.42"],"conditions":{"ready":true}}]}]}`)
	default:
		fmt.Println(`{"fixture":"ok"}`)
	}
	os.Exit(0)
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
		if properties["namespace"] == nil {
			t.Fatalf("namespace is missing from the input schema of %s", tool.Name)
		}
	}
	return basic
}

func kubernetesFixtureTools(t *testing.T, cfg *config.Config) (map[string]pipeline.VirtualToolEntry, string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	trace := filepath.Join(t.TempDir(), "invocations.jsonl")
	for _, tool := range cfg.VirtualTools {
		for _, step := range tool.Pipeline {
			if step.Kind != "command" {
				continue
			}
			spec := step.Spec.Command
			if !slices.Contains([]string{"kubectl", "egctl"}, spec.Command) || spec.Mode != "" || spec.Env["KUBECONFIG"] == "" {
				t.Fatalf("unexpected executable configuration in %s: %#v", tool.Name, spec)
			}
			spec.Args = append([]string{"-test.run=^TestScenario_KubernetesToolCLI$", "--", spec.Command}, spec.Args...)
			spec.Command = exe
			spec.Env[kubernetesFixtureLog] = trace
			// Re-executing the test binary also runs TestMain.
			spec.Env["MCPFATHER_IT_LOCAL_ONLY"] = "1"
		}
	}
	e, err := engine.NewFromConfig(cfg, nil, nil)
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
	// Exercise the fixture with no local-only setting inherited from the parent.
	t.Setenv("MCPFATHER_IT_LOCAL_ONLY", "")

	kube := func(namespace string, args ...string) kubernetesInvocation {
		return kubernetesInvocation{
			Args:       append([]string{"kubectl", "--namespace=" + namespace, "--request-timeout=15s"}, args...),
			Kubeconfig: "/etc/mcpfather/kube-diagnostics.conf",
		}
	}
	probe := func(args ...string) kubernetesInvocation {
		call := kube("workloads", append([]string{"exec", "pod/mcp-diagnostics-0", "--container=diagnostics", "--pod-running-timeout=5s", "--"}, args...)...)
		call.Kubeconfig = "/etc/mcpfather/kube-dns-probe.conf"
		return call
	}
	for _, tc := range []struct {
		name  string
		input map[string]any
		want  []kubernetesInvocation
	}{
		{"k8s_basic_list_deployments", nil, []kubernetesInvocation{kube("workloads", "get", "deployments.apps", "-o", "wide")}},
		{"k8s_basic_list_statefulsets", nil, []kubernetesInvocation{kube("workloads", "get", "statefulsets.apps", "-o", "wide")}},
		{"k8s_basic_list_pods", map[string]any{"namespace": "flink"}, []kubernetesInvocation{kube("flink", "get", "pods", "-o", "wide")}},
		{"k8s_basic_describe_deployment", map[string]any{"name": "api"}, []kubernetesInvocation{kube("workloads", "describe", "deployments.apps/api")}},
		{"k8s_basic_get_deployment_yaml", map[string]any{"name": "api"}, []kubernetesInvocation{kube("workloads", "get", "deployments.apps/api", "-o", "yaml")}},
		{"k8s_basic_describe_pod", map[string]any{"name": "pod-1", "namespace": "flink"}, []kubernetesInvocation{kube("flink", "describe", "pod/pod-1")}},
		{"k8s_basic_get_pod_yaml", map[string]any{"name": "pod-1"}, []kubernetesInvocation{kube("workloads", "get", "pod/pod-1", "-o", "yaml")}},
		{"k8s_basic_describe_service", map[string]any{"name": "api"}, []kubernetesInvocation{kube("workloads", "describe", "service/api")}},
		{"k8s_basic_get_service_yaml", map[string]any{"name": "api"}, []kubernetesInvocation{kube("workloads", "get", "service/api", "-o", "yaml")}},
		{"k8s_basic_pod_logs", map[string]any{"namespace": "flink", "pod": "stream-jobmanager-0", "container": "flink-main-container", "previous": true}, []kubernetesInvocation{
			kube("flink", "logs", "pod/stream-jobmanager-0", "--container=flink-main-container", "--previous=true", "--since=30m", "--tail=200", "--limit-bytes=1048576", "--timestamps=true"),
		}},
		{"k8s_basic_pod_logs", map[string]any{"pod": "pod-1"}, []kubernetesInvocation{
			kube("workloads", "logs", "pod/pod-1", "--container=", "--previous=false", "--since=30m", "--tail=200", "--limit-bytes=1048576", "--timestamps=true"),
		}},
		{"k8s_basic_pod_logs", map[string]any{"deployment": "api", "start_time": "2026-12-20T01:02:03Z", "tail_lines": 40}, []kubernetesInvocation{
			kube("workloads", "logs", "deployment/api", "--container=", "--previous=false", "--since-time=2026-12-20T01:02:03Z", "--tail=40", "--limit-bytes=1048576", "--timestamps=true"),
		}},
		{"k8s_basic_recent_events", map[string]any{"namespace": "flink"}, []kubernetesInvocation{kube("flink", "get", "events", "--sort-by=.metadata.creationTimestamp")}},
		{"k8s_basic_ingresses", nil, []kubernetesInvocation{kube("workloads", "get", "ingresses.networking.k8s.io", "-o", "wide")}},
		{"k8s_basic_describe_ingress", map[string]any{"name": "api.main"}, []kubernetesInvocation{kube("workloads", "describe", "ingresses.networking.k8s.io/api.main")}},
		{"k8s_basic_service_endpoints", map[string]any{"name": "api", "namespace": "flink"}, []kubernetesInvocation{
			kube("flink", "get", "service/api", "-o", "json"),
			kube("flink", "get", "endpointslices.discovery.k8s.io", "--selector=kubernetes.io/service-name=api", "-o", "json"),
		}},
		{"k8s_basic_configmap_keys", map[string]any{"name": "settings", "namespace": "flink"}, []kubernetesInvocation{kube("flink", "get", "configmap/settings", "-o", "json")}},
		{"k8s_basic_dns_lookup", map[string]any{"name": "api", "namespace": "flink", "probe_pod": "mcp-diagnostics-0"}, []kubernetesInvocation{probe("nslookup", "api.flink.svc.cluster.local.")}},
		{"k8s_basic_dns_resolver_config", map[string]any{"namespace": "workloads", "probe_container": "diagnostics"}, []kubernetesInvocation{probe("cat", "/etc/resolv.conf")}},
		{"k8s_basic_gateway_routes", nil, []kubernetesInvocation{kube("workloads", "get", "gateways.gateway.networking.k8s.io,httproutes.gateway.networking.k8s.io", "-o", "wide")}},
		{"k8s_basic_envoy_proxy_routes", map[string]any{"pod": "envoy-proxy-example-0"}, []kubernetesInvocation{{
			Args:       []string{"egctl", "config", "envoy-proxy", "route", "--namespace=envoy-gateway-system", "envoy-proxy-example-0"},
			Kubeconfig: "/etc/mcpfather/kube-envoy-diagnostics.conf",
		}}},
		{"k8s_flink_list_deployments_and_session_jobs", nil, []kubernetesInvocation{kube("flink", "get", "flinkdeployments.flink.apache.org,flinksessionjobs.flink.apache.org", "-o", "wide")}},
		{"k8s_flink_describe_deployment", map[string]any{"name": "stream.v2"}, []kubernetesInvocation{kube("flink", "describe", "flinkdeployments.flink.apache.org/stream.v2")}},
		{"k8s_flink_operator_logs", nil, []kubernetesInvocation{kube("flink-operator", "logs", "deployment/flink-kubernetes-operator", "--since=30m", "--tail=200", "--limit-bytes=1048576", "--timestamps=true")}},
		{"k8s_flink_operator_logs", map[string]any{"namespace": "flink", "deployment": "custom-operator", "lookback_minutes": 90, "limit_bytes": 4096, "timestamps": false}, []kubernetesInvocation{
			kube("flink", "logs", "deployment/custom-operator", "--since=90m", "--tail=200", "--limit-bytes=4096", "--timestamps=false"),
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
			case "k8s_basic_configmap_keys":
				assertJSONEqual(t, []byte(`{"exit_code":0,"stderr":"","truncated":false,"name":"settings","resource_version":"42","data_keys":["logging"],"binary_data_keys":["bundle"]}`), result.Content[0].Text)
			}
		})
	}
}

func TestScenario_KubernetesTroubleshootingRejectsUnsafeInputs(t *testing.T) {
	tools, trace := kubernetesFixtureTools(t, loadKubernetesDiagnostics(t))
	for _, tc := range []struct {
		name  string
		input map[string]any
	}{
		{"k8s_basic_list_pods", map[string]any{"namespace": "kube-system"}},
		{"k8s_basic_list_pods", map[string]any{"namespace": []any{"workloads"}}},
		{"k8s_basic_pod_logs", map[string]any{"pod": "--all-pods"}},
		{"k8s_basic_pod_logs", map[string]any{"pod": "pod-1", "container": "--follow"}},
		{"k8s_basic_pod_logs", map[string]any{"pod": "pod-1", "previous": "true"}},
		{"k8s_basic_pod_logs", nil},
		{"k8s_basic_pod_logs", map[string]any{"pod": "pod-1", "deployment": "api"}},
		{"k8s_basic_pod_logs", map[string]any{"deployment": "jobs/api"}},
		{"k8s_basic_pod_logs", map[string]any{"pod": "pod-1", "start_time": "--follow"}},
		{"k8s_flink_operator_logs", map[string]any{"tail_lines": -1}},
		{"k8s_basic_dns_lookup", map[string]any{"name": "another.namespace"}},
		{"k8s_basic_dns_lookup", map[string]any{"name": "api", "namespace": "default"}},
		{"k8s_basic_dns_lookup", map[string]any{"name": "api", "cluster_domain": "example.com"}},
		{"k8s_basic_dns_resolver_config", map[string]any{"probe_pod": "unlisted-pod"}},
		{"k8s_basic_envoy_proxy_routes", map[string]any{"pod": "unlisted-pod"}},
		{"k8s_basic_service_endpoints", map[string]any{"name": "api,app=other"}},
		{"k8s_basic_describe_ingress", map[string]any{"name": "service/other"}},
		{"k8s_basic_configmap_keys", map[string]any{"name": "settings\n--all-namespaces"}},
		{"k8s_flink_describe_deployment", map[string]any{"name": "-f"}},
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
			if _, ok := tools["k8s_flink_"+operation+"_deployment"]; ok {
				t.Fatalf("Flink %s tool should be disabled", operation)
			}
		}
		if len(tools) != 3 {
			t.Fatalf("Flink diagnostics should be registered, got %d tools", len(tools))
		}
	})
	t.Run("fixed manifest and namespace", func(t *testing.T) {
		cfg := loadKubernetesTools(t, flinkLifecycleExample)
		enabled := true
		for i := range cfg.VirtualTools {
			if cfg.VirtualTools[i].Enabled != nil {
				cfg.VirtualTools[i].Enabled = &enabled
			}
		}
		tools, trace := kubernetesFixtureTools(t, cfg)
		for _, operation := range []string{"apply", "delete"} {
			tool := tools["k8s_flink_"+operation+"_deployment"]
			if tool.Handler == nil || tool.Annotations["readOnlyHint"] != false || tool.Annotations["destructiveHint"] != true {
				t.Fatalf("unexpected registration for %s: %#v", operation, tool.Annotations)
			}
			if _, err := tool.Handler(t.Context(), map[string]any{"namespace": "default"}); err == nil {
				t.Fatal("expected unconfigured lifecycle namespace to fail")
			}
			_, err := tool.Handler(t.Context(), map[string]any{"namespace": "flink", "path": "other.yaml"})
			if err != nil {
				t.Fatal(err)
			}
		}
		want := []kubernetesInvocation{
			{[]string{"kubectl", "--namespace=flink", "--request-timeout=25s", "apply", "--filename=/etc/mcpfather/flink-manifests/flink-deployment.yaml"}, "/etc/mcpfather/kube-flink-lifecycle.conf"},
			{[]string{"kubectl", "--namespace=flink", "--request-timeout=25s", "delete", "--filename=/etc/mcpfather/flink-manifests/flink-deployment.yaml", "--ignore-not-found=true", "--wait=false"}, "/etc/mcpfather/kube-flink-lifecycle.conf"},
		}
		if got := kubernetesTrace(t, trace); !reflect.DeepEqual(got, want) {
			t.Fatalf("CLI invocations = %#v, want %#v", got, want)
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
				"--attach=true", "--quiet=true", "--profile=restricted", "--custom=/etc/mcpfather/k8s-dns-ephemeral-profile.yaml",
				"--image=busybox:1.37.0", "--", "nslookup", service},
			Kubeconfig: "/etc/mcpfather/kube-dns-debug.conf",
		})
	}
	if got := kubernetesTrace(t, trace); !reflect.DeepEqual(got, want) {
		t.Fatalf("CLI invocations = %#v, want %#v", got, want)
	}
}
