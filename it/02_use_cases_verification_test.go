package tests

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestE2E_UseCases_NativeOpenAPI(t *testing.T) {
	for _, tc := range []struct {
		name, file, operation, tool, method, path string
		args                                      map[string]any
		query                                     url.Values
	}{
		{"confluence", "confluence-server-v10.2.14.oas.v3.0.1.json", "search", "Search", "GET", "/confluence/rest/api/content/search",
			map[string]any{"cql": "type=page", "limit": 2}, url.Values{"cql": {"type=page"}, "limit": {"2"}}},
		{"jira", "jira-server-v11.2.1.oas.v3.0.1.json", "getProject", "GetProject", "GET", "/rest/api/2/project/DEMO",
			map[string]any{"projectIdOrKey": "DEMO", "expand": "description"}, url.Values{"expand": {"description"}}},
		{"sonarqube", "sonarqube/sonarqube-v2026.4.0.124573.oas.3.1.0.json", "getSystemStatus", "GetSystemStatus", "GET", "/api/system/status", nil, url.Values{}},
		{"sonatype-iq", "sonatypeiq-v1.203.0-01.oas.v3.0.1.json", "getApplications", "GetApplications", "GET", "/api/v2/applications",
			map[string]any{"publicId": "demo"}, url.Values{"publicId": {"demo"}}},
		{"nexus", "sonatypenexus-v3.94.0-12.oas.v3.0.1.json", "getComponents", "GetComponents", "GET", "/service/rest/v1/components/demo",
			map[string]any{"id": "demo"}, url.Values{}},
		{"telegram", "telegram/telegram-v20260715.oas.v3.1.0.json", "helpGetconfig", "HelpGetconfig", "POST", "/bot<token>/rpc/help.getConfig", nil, url.Values{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != tc.method || r.URL.Path != tc.path || !reflect.DeepEqual(r.URL.Query(), tc.query) {
					t.Errorf("upstream request = %s %s, want %s %s with query %v", r.Method, r.URL, tc.method, tc.path, tc.query)
					http.Error(w, "unexpected OpenAPI request", http.StatusBadRequest)
					return
				}
				if r.Header.Get("Authorization") != "Bearer use-case-fixture" {
					t.Error("upstream request did not use the configured backend credential")
					http.Error(w, "missing fixture token", http.StatusUnauthorized)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]string{"fixture": tc.name})
			}))
			t.Cleanup(upstream.Close)

			project := genProjectWithSpec(t, filepath.Join("..", "use-cases", "swaggers", tc.file), tc.operation, "")
			configYAML := "mgmt: {enabled: false}\nupstream:\n  default:\n    endpoint: " + upstream.URL +
				"\n    auth:\n      static:\n        web_token: use-case-fixture\n"
			cleanup, baseURL := startMultiUpstreamServer(t, project, t.TempDir(), configYAML)
			defer cleanup()
			if names := useCaseToolNames(t, baseURL); !reflect.DeepEqual(names, map[string]bool{tc.tool: true}) {
				t.Fatalf("tools/list returned %v, want only %q", names, tc.tool)
			}
			result := mustJSON(t, callNativeTool(t, baseURL, tc.tool, tc.args))
			if result["fixture"] != tc.name || calls.Load() != 1 {
				t.Fatalf("MCP result = %#v, upstream calls = %d", result, calls.Load())
			}
		})
	}
}

func TestE2E_UseCases_KubernetesRelay(t *testing.T) {
	const (
		describeDeployment = "k8s_basic_deployment_describe"
		operatorLogs       = "k8s_flink_deployment_logs"
	)
	diagnostics := loadKubernetesDiagnostics(t)
	trace := filepath.Join(t.TempDir(), "invocations.jsonl")
	relayURL := startKubernetesRelayFixture(t, trace)
	cfg, err := yaml.Marshal(map[string]any{
		"mgmt":          map[string]bool{"enabled": false},
		"upstream":      map[string]map[string]string{exampleRelayUpstream: {"endpoint": relayURL}},
		"virtual_tools": diagnostics.VirtualTools,
	})
	if err != nil {
		t.Fatal(err)
	}
	project := genProject(t, "echoHeaders", "")
	cleanup, baseURL := startMultiUpstreamServer(t, project, t.TempDir(), string(cfg))
	defer cleanup()

	names := useCaseToolNames(t, baseURL)
	for _, name := range []string{"EchoHeaders", describeDeployment, operatorLogs} {
		if !names[name] {
			t.Errorf("tools/list is missing %s", name)
		}
	}
	for _, name := range []string{"k8s_flink_deployment_apply", "k8s_flink_deployment_delete", "k8s_basic_dns_lookup_ephemeral"} {
		if names[name] {
			t.Errorf("disabled tool %s appears in tools/list", name)
		}
	}

	for _, call := range []struct {
		name string
		args map[string]any
	}{
		{describeDeployment, map[string]any{"name": "demo", "namespace": "workloads"}},
		{operatorLogs, map[string]any{"namespace": "flink", "deployment": "demo-operator", "tail_lines": 12}},
	} {
		result := mustJSON(t, callNativeTool(t, baseURL, call.name, call.args))
		stdout, _ := result["stdout"].(string)
		if result["exit_code"] != float64(0) || !strings.Contains(stdout, "fixture") {
			t.Errorf("%s returned %#v", call.name, result)
		}
	}
	want := []kubernetesInvocation{
		{
			Args:       []string{"kubectl", "--namespace=workloads", "--request-timeout=15s", "describe", "deployments.apps/demo"},
			Kubeconfig: relayFixtureKubeconfig(trace), KubeLogLevel: "1",
		},
		{
			Args: []string{"kubectl", "--namespace=flink", "--request-timeout=15s", "logs", "deployment/demo-operator",
				"--since=30m", "--since-time=", "--tail=12", "--limit-bytes=1048576", "--timestamps=true"},
			Kubeconfig: relayFixtureKubeconfig(trace), KubeLogLevel: "1",
		},
	}
	if got := kubernetesTrace(t, trace); !reflect.DeepEqual(got, want) {
		t.Fatalf("Relay child invocations = %#v, want %#v", got, want)
	}
}

func useCaseToolNames(t *testing.T, baseURL string) map[string]bool {
	t.Helper()
	resp, _ := mcpHTTPCall(t, baseURL, "tools/list", nil)
	defer resp.Body.Close()
	var reply struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
		Error json.RawMessage `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&reply); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || len(reply.Error) != 0 {
		t.Fatalf("tools/list status = %d, error = %s", resp.StatusCode, reply.Error)
	}
	names := make(map[string]bool, len(reply.Result.Tools))
	for _, tool := range reply.Result.Tools {
		names[tool.Name] = true
	}
	return names
}
