package tests

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/flowgent-labs/mcpfather/pkg/generator/mcpvirtual/config"
	"github.com/flowgent-labs/mcpfather/pkg/generator/mcpvirtual/engine"
	"github.com/flowgent-labs/mcpfather/pkg/generator/mcpvirtual/pipeline"
)

func TestScenario_GCPLogQuery(t *testing.T) {
	example := filepath.Join(repoRoot(t), "pkg", "generator", "skills", "virtual-tool-creator", "resources", "gcp-log-query-example-config.yaml")
	cfg, err := config.LoadConfig(example)
	if err != nil {
		t.Fatal(err)
	}
	const logs = `[{"textPayload":"test log"}]`
	source := filepath.Join(t.TempDir(), "relay-generated.log")
	requests := make(chan pipeline.CommandRequest, 10)
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request pipeline.CommandRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		requests <- request
		if err := os.WriteFile(source, []byte(logs), 0600); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(pipeline.CommandResponse{
			JSONRPC: "2.0", ID: request.ID, Result: &pipeline.CommandResult{
				Artifact: &pipeline.CommandArtifact{VMPath: source, LineCount: 1, SizeBytes: int64(len(logs))},
			},
		})
	}))
	defer relay.Close()
	transport, err := engine.NewHTTPCommandTransport(relay.URL)
	if err != nil {
		t.Fatal(err)
	}
	e, err := engine.NewFromConfig(cfg, nil, exampleCommandUpstream{transport: transport})
	if err != nil {
		t.Fatal(err)
	}
	tools, err := e.Tools()
	if err != nil {
		t.Fatal(err)
	}
	byName := make(map[string]pipeline.VirtualToolEntry, len(tools))
	for _, tool := range tools {
		byName[tool.Name] = tool
	}
	query := byName["gcp_log_query"]

	type logCase struct {
		name   string
		input  map[string]any
		limit  int
		filter string
		tool   string
	}
	cases := []logCase{
		{"defaults", nil, 1000, "", ""},
		{"workload and absolute range", map[string]any{
			"pod_name": "api-55db-abcde", "deployment_name": "api", "namespace": "xxx-backend",
			"start_time": "2026-12-20T01:00:00Z", "end_time": "2026-12-20T02:00:00Z",
			"filter": "severity=ERROR OR severity=WARNING", "limit": 1500,
		}, 1500, `timestamp >= "2026-12-20T01:00:00Z" AND timestamp < "2026-12-20T02:00:00Z" AND resource.type = "k8s_container" AND resource.labels.pod_name = "api-55db-abcde" AND labels."k8s-pod/deployment" = "api" AND resource.labels.namespace_name = "xxx-backend" AND (severity=ERROR OR severity=WARNING)`, ""},
		{"custom lookback without severity", map[string]any{
			"end_time": "2026-12-20T02:00:00Z", "lookback_minutes": 15, "filter": "",
		}, 1000, `timestamp >= "2026-12-20T01:45:00Z" AND timestamp < "2026-12-20T02:00:00Z"`, ""},
		{"severity enum", map[string]any{
			"end_time": "2026-12-20T02:00:00Z", "severity": "INFO",
		}, 1000, `timestamp >= "2026-12-20T01:00:00Z" AND timestamp < "2026-12-20T02:00:00Z" AND (severity>=INFO)`, ""},
		{"BigQuery Storage logs", map[string]any{
			"end_time": "2026-12-20T02:00:00Z", "resource_type": "bigquery_table", "project_id": "xxx-12345-platdev",
		}, 1000, `timestamp >= "2026-12-20T01:00:00Z" AND timestamp < "2026-12-20T02:00:00Z" AND resource.type = "bigquery_table" AND resource.labels.project_id = "xxx-12345-platdev" AND (severity>=WARNING)`, ""},
		{"Cloud SQL region", map[string]any{
			"end_time": "2026-12-20T02:00:00Z", "resource_type": "cloudsql_database", "location": "us-west1",
		}, 1000, `timestamp >= "2026-12-20T01:00:00Z" AND timestamp < "2026-12-20T02:00:00Z" AND resource.type = "cloudsql_database" AND resource.labels.region = "us-west1" AND (severity>=WARNING)`, ""},
		{"Flink workload with exact scope and fuzzy labels", map[string]any{
			"start_time": "2026-12-20T01:00:00Z", "end_time": "2026-12-20T02:00:00Z",
			"resource_type": "k8s_container", "project_id": "xxx-12345-platdev", "location": "europe-west2", "cluster_name": "platdev", "namespace": "xxx-flink-dev",
			"pod_name": "^xxx-etl-", "deployment_name": "^xxx-etl-", "container_name": "^flink-",
			"deployment_labels": map[string]any{"app": "^xxx-etl-abcd1234-xx"},
			"pod_labels":        map[string]any{"job-name": `^daily\.v[12]-`},
			"keyword":           `Flink job "关键字"`,
			"severity":          "DEFAULT",
		}, 1000, `timestamp >= "2026-12-20T01:00:00Z" AND timestamp < "2026-12-20T02:00:00Z"` +
			` AND resource.type = "k8s_container" AND resource.labels.project_id = "xxx-12345-platdev" AND resource.labels.location = "europe-west2" AND resource.labels.cluster_name = "platdev"` +
			` AND resource.labels.pod_name =~ "^xxx-etl-" AND labels."k8s-pod/deployment" =~ "^xxx-etl-" AND resource.labels.namespace_name = "xxx-flink-dev" AND resource.labels.container_name =~ "^flink-"` +
			` AND labels."k8s-pod/app" =~ "^xxx-etl-abcd1234-xx" AND labels."k8s-pod/job-name" =~ "^daily\\.v[12]-" AND "Flink job \"关键字\"" AND (severity>=DEFAULT)`, ""},
	}
	for _, action := range []string{"query", "download"} {
		for _, selector := range []struct {
			suffix, property, clauses string
			value                     any
		}{
			{"podlabels", "pod_labels", `labels."k8s-pod/app.kubernetes.io/name" =~ "^api-" AND labels."k8s-pod/tier" = "backend"`, map[string]any{"app.kubernetes.io/name": "^api-", "tier": "backend"}},
			{"containername", "container_name", `resource.labels.container_name =~ "^api-(server|worker)"`, "^api-(server|worker)"},
		} {
			name := "gcp_log_" + action + "_with_" + selector.suffix + "_for_platdev"
			input := map[string]any{
				selector.property: selector.value, "keyword": "deadline exceeded",
				"start_time": "2026-12-20T01:00:00Z", "end_time": "2026-12-20T02:00:00Z",
				"namespace": "xxx-backend", "deployment_name": "^api-",
				"deployment_labels": map[string]any{"release": "^stable-"},
			}
			workload := selector.clauses + ` AND labels."k8s-pod/release" =~ "^stable-"`
			if selector.property == "pod_labels" {
				input["container_name"] = "^api-worker"
				workload = `resource.labels.container_name =~ "^api-worker" AND labels."k8s-pod/release" =~ "^stable-" AND ` + selector.clauses
			} else {
				input["pod_labels"] = map[string]any{"role": "worker"}
				workload += ` AND labels."k8s-pod/role" = "worker"`
			}
			cases = append(cases, logCase{
				name: name, tool: name, limit: 1000, input: input,
				filter: `timestamp >= "2026-12-20T01:00:00Z" AND timestamp < "2026-12-20T02:00:00Z" AND resource.type = "k8s_container"` +
					` AND resource.labels.cluster_name = "platdev" AND labels."k8s-pod/deployment" =~ "^api-" AND resource.labels.namespace_name = "xxx-backend" AND ` + workload + ` AND "deadline exceeded" AND (severity>=WARNING)`,
			})
		}
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := time.Now().UTC().Truncate(time.Second)
			var storedURL string
			ctx := pipeline.WithCommandArtifactStore(t.Context(), func(_ context.Context, name string, input io.Reader) (string, error) {
				body, err := io.ReadAll(input)
				if err != nil {
					return "", err
				}
				if string(body) != logs || name != filepath.Base(source) {
					return "", fmt.Errorf("unexpected TFS artifact %q with body %q", name, body)
				}
				storedURL = "https://tfs.example.test/_/tfs/download/" + name
				return storedURL, nil
			})
			tool := query
			if tc.tool != "" {
				tool = byName[tc.tool]
			}
			if tool.Handler == nil {
				t.Fatalf("tool was not registered: %s", tc.tool)
			}
			result, err := tool.Handler(ctx, tc.input)
			if err != nil {
				t.Fatal(err)
			}
			var req pipeline.CommandRequest
			select {
			case req = <-requests:
			default:
				t.Fatal("no command request reached the relay")
			}
			args := []string{"logging", "read", "--project=YOUR_GCP_PROJECT", fmt.Sprintf("--limit=%d", tc.limit), "--format=json", "--quiet", "--"}
			if req.Params.Command != "gcloud" || req.Params.Env["KUBE_LOG_LEVEL"] != "1" ||
				req.Params.Output != (pipeline.CommandRequestOutput{Mode: "file"}) ||
				len(req.Params.Args) != len(args)+1 || !reflect.DeepEqual(req.Params.Args[:len(args)], args) {
				t.Fatalf("unexpected gcloud request: %#v", req.Params)
			}
			filter := req.Params.Args[len(args)]
			if tc.filter == "" {
				checkGCPLogDefaultWindow(t, filter, before)
			} else if filter != tc.filter {
				t.Fatalf("filter = %q, want %q", filter, tc.filter)
			}
			if strings.HasPrefix(tc.tool, "gcp_log_download_") {
				if storedURL == "" || result.Content[0].Text != "Please read this result file: "+storedURL {
					t.Fatalf("download result = %q, want TFS URL %s", result.Content[0].Text, storedURL)
				}
				return
			}
			artifact := mustJSON(t, result.Content[0].Text)["artifact"].(map[string]any)
			if storedURL == "" || artifact["url"] != storedURL {
				t.Fatalf("artifact = %#v, want TFS URL %s", artifact, storedURL)
			}
		})
	}

	invalidQueryContext := pipeline.WithCommandArtifactStore(t.Context(), func(context.Context, string, io.Reader) (string, error) {
		t.Error("invalid input reached the TFS store")
		return "", fmt.Errorf("unexpected TFS store")
	})
	for _, args := range []map[string]any{
		{"pod_name": `api" OR severity=INFO`},
		{"deployment_name": "deployment/api"},
		{"cluster_name": "^plat"},
		{"namespace": "^flink"},
		{"project_id": "--project=other"},
		{"project_id": "another-project"},
		{"location": "europe-west2-a"},
		{"resource_type": "global"},
		{"resource_type": "bigquery_table", "namespace": "xxx-backend"},
		{"start_time": "yesterday"},
		{"start_time": "2026-12-20T09:00:00"},
		{"end_time": "2026-12-20T10:00:00+08:00"},
		{"start_time": "2026-12-20T03:00:00Z", "end_time": "2026-12-20T02:00:00Z"},
		{"lookback_minutes": 0},
		{"limit": 0},
		{"limit": 1.5},
		{"container_name": "^api\nworker"},
		{"pod_labels": map[string]any{"app": "^"}},
		{"pod_labels": map[string]any{"type": "flink-native-kubernetes"}},
		{"deployment_labels": map[string]any{"type": "flink-native-kubernetes"}},
		{"keyword": "first\nsecond"},
		{"severity": "unsupported"},
		{"severity": "WARNNING"},
		{"filter": "-unexpected"},
	} {
		if _, err := query.Handler(invalidQueryContext, args); err == nil {
			t.Errorf("query should reject %#v", args)
		}
	}
	for _, name := range []string{"gcp_log_query_with_podlabels_for_platdev", "gcp_log_download_with_containername_for_platdev"} {
		if _, err := byName[name].Handler(invalidQueryContext, map[string]any{"namespace": "xxx-backend"}); err == nil {
			t.Errorf("%s accepted a missing selector", name)
		}
	}
	if _, err := byName["gcp_log_download_with_containername_for_platdev"].Handler(invalidQueryContext, map[string]any{"container_name": "api", "namespace": "other"}); err == nil {
		t.Fatal("scoped tool accepted a namespace override")
	}
	if len(requests) != 0 {
		t.Fatal("invalid input reached the relay")
	}
}

func checkGCPLogDefaultWindow(t *testing.T, filter string, before time.Time) {
	t.Helper()
	clauses := strings.Split(filter, " AND ")
	if len(clauses) != 3 || clauses[2] != "(severity>=WARNING)" {
		t.Fatalf("unexpected default filter %q", filter)
	}
	start, startErr := time.Parse(time.RFC3339, strings.TrimSuffix(strings.TrimPrefix(clauses[0], `timestamp >= "`), `"`))
	end, endErr := time.Parse(time.RFC3339, strings.TrimSuffix(strings.TrimPrefix(clauses[1], `timestamp < "`), `"`))
	if startErr != nil || endErr != nil || end.Sub(start) != time.Hour || end.Before(before) || end.After(time.Now()) {
		t.Fatalf("expected the previous hour, got %q", filter)
	}
}

func TestE2E_MCP_GCPLogDownload(t *testing.T) {
	const logs = `[{"textPayload":"relay download"}]`
	source := filepath.Join(t.TempDir(), "relay-generated.log")
	if err := os.WriteFile(source, []byte(logs), 0600); err != nil {
		t.Fatal(err)
	}

	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req pipeline.CommandRequest
		if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&req) != nil {
			http.Error(w, "expected JSON-RPC POST", http.StatusBadRequest)
			return
		}
		if r.URL.Path != "/relay/command/" || r.URL.Query().Get("scope") != "gcp" ||
			r.Header.Get("Authorization") != "Bearer relay-fixture-token" || r.Header.Get("Cookie") != "" {
			t.Errorf("unexpected relay route %s, matching token = %t, cookie set = %t",
				r.URL.RequestURI(), r.Header.Get("Authorization") == "Bearer relay-fixture-token", r.Header.Get("Cookie") != "")
			http.Error(w, "unexpected relay route or credentials", http.StatusBadRequest)
			return
		}
		params := req.Params
		if req.Method != pipeline.CommandMethod || req.ID == "download-42" || params.Command != "gcloud" ||
			params.WorkingDir != "" || params.Env["KUBE_LOG_LEVEL"] != "1" ||
			params.Output != (pipeline.CommandRequestOutput{Mode: "file"}) {
			t.Errorf("unexpected relay request: %#v", req)
		}
		_ = json.NewEncoder(w).Encode(pipeline.CommandResponse{
			JSONRPC: "2.0", ID: req.ID, Result: &pipeline.CommandResult{
				Artifact: &pipeline.CommandArtifact{
					HostPath: "host-side-path", VMPath: source, LineCount: 1, SizeBytes: int64(len(logs)), Truncated: true, NextCursor: len(logs),
				},
			},
		})
	}))
	defer relay.Close()

	example := filepath.Join(repoRoot(t), "pkg", "generator", "skills", "virtual-tool-creator", "resources", "gcp-log-query-example-config.yaml")
	data, err := os.ReadFile(example)
	if err != nil {
		t.Fatal(err)
	}
	cfg := strings.Replace(string(data), "    endpoint: http://127.0.0.1:8080/", fmt.Sprintf(`    endpoint: %s/unused-yaml-endpoint
    auth:
      static:
        web_token: relay-fixture-token
  default:
    endpoint: %s/default
    auth:
      static:
        cookie_token: different-backend=fixture`, relay.URL, relay.URL), 1)

	projectDir, homeDir := genProject(t, "", ""), t.TempDir()
	cleanup, baseURL := startMultiUpstreamServer(t, projectDir, homeDir, cfg,
		"MCP__BACKENDS__RELAY_BRIDGE__ENDPOINT="+relay.URL+"/relay/command/?scope=gcp")
	defer cleanup()

	init, sessionID := mcpHTTPCall(t, baseURL, "ping", nil)
	init.Body.Close()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, baseURL+"/mcp", strings.NewReader(
		`{"jsonrpc":"2.0","id":"download-42","method":"tools/call","params":{"name":"gcp_log_download","arguments":{}}}`,
	))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer inbound-fixture-token")
	if sessionID != "" {
		req.Header.Set("Mcp-Session-Id", sessionID)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var rpc virtualToolRPCResponse
	if err := json.NewDecoder(resp.Body).Decode(&rpc); err != nil {
		t.Fatal(err)
	}
	if rpc.Error != nil || rpc.Result.IsError || len(rpc.Result.Content) != 1 {
		t.Fatalf("MCP download result: %#v", rpc)
	}

	text := rpc.Result.Content[0].Text
	downloadURL, hasPrompt := strings.CutPrefix(text, "Please read this result file: ")
	if !hasPrompt || !strings.HasPrefix(downloadURL, baseURL+"/_/tfs/download/") {
		t.Fatalf("expected a file-reading prompt with a TFS download URL, got %q", text)
	}
	path := tfsDownloadDiskPath(t, homeDir, projectDir, downloadURL)
	name := filepath.Base(path)
	if filepath.Base(filepath.Dir(path)) != "gcp_log_download" ||
		!regexp.MustCompile(`^download-42_[0-9]{8}T[0-9]{15}[+-][0-9]{4}\.log$`).MatchString(name) {
		t.Fatalf("unexpected TFS filename %q", name)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != logs {
		t.Fatalf("TFS artifact bytes = %q, %v", data, err)
	}
	download, err := http.Get(downloadURL)
	if err != nil {
		t.Fatal(err)
	}
	defer download.Body.Close()
	if data, err := io.ReadAll(download.Body); err != nil || download.StatusCode != http.StatusOK || string(data) != logs {
		t.Fatalf("TFS GET status = %d, body = %q, err = %v", download.StatusCode, data, err)
	}
	_, disposition, err := mime.ParseMediaType(download.Header.Get("Content-Disposition"))
	if err != nil || disposition["filename"] != name {
		t.Fatalf("expected TFS filename %q, got %q, %v", name, disposition["filename"], err)
	}
	second, err := http.Get(downloadURL)
	if err != nil {
		t.Fatal(err)
	}
	secondBody, readErr := io.ReadAll(second.Body)
	second.Body.Close()
	if second.StatusCode != http.StatusOK || readErr != nil || string(secondBody) != logs {
		t.Fatalf("second TFS GET = HTTP %d, body %q, error %v", second.StatusCode, secondBody, readErr)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("successful TFS download should retain the file: %v", err)
	}
	if data, err := os.ReadFile(source); err != nil || string(data) != logs {
		t.Fatalf("relay artifact should remain unchanged, got %q, %v", data, err)
	}
}
