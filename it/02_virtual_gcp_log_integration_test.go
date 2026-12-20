package tests

import (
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
	"runtime"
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
	workdir := t.TempDir()
	for _, step := range cfg.VirtualTools[0].Pipeline {
		if step.Kind == "command" {
			step.Spec.Command.Output.Workdir = workdir
		}
	}

	const logs = `[{"textPayload":"test log"}]`
	source := filepath.Join(t.TempDir(), "relay.json")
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
	engine.RegisterCommandTransport(commandITTransport{relay.URL, relay.Client()})
	defer engine.RegisterCommandTransport(nil)

	e, err := engine.NewFromConfig(cfg, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	tools, err := e.Tools()
	if err != nil {
		t.Fatal(err)
	}
	if len(tools) != 2 || tools[0].Name != "gcp_log_query" {
		t.Fatal("gcp_log_query was not registered")
	}

	for _, tc := range []struct {
		name   string
		input  map[string]any
		limit  int
		filter string
	}{
		{"defaults", nil, 1000, ""},
		{"workload and absolute range", map[string]any{
			"pod_name": "api-55db-abcde", "deployment_name": "api", "namespace": "workloads",
			"start_time": "2026-12-20T01:00:00Z", "end_time": "2026-12-20T02:00:00Z",
			"filter": "severity=ERROR OR severity=WARNING", "limit": 25,
		}, 25, `timestamp >= "2026-12-20T01:00:00Z" AND timestamp < "2026-12-20T02:00:00Z" AND resource.type = "k8s_container" AND resource.labels.pod_name = "api-55db-abcde" AND labels."k8s-pod/deployment" = "api" AND resource.labels.namespace_name = "workloads" AND (severity=ERROR OR severity=WARNING)`},
		{"custom lookback without severity", map[string]any{
			"end_time": "2026-12-20T02:00:00Z", "lookback_minutes": 15, "filter": "",
		}, 1000, `timestamp >= "2026-12-20T01:45:00Z" AND timestamp < "2026-12-20T02:00:00Z"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := time.Now().UTC().Truncate(time.Second)
			result, err := tools[0].Handler(t.Context(), tc.input)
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
			if req.Params.Command != "gcloud" || len(req.Params.Args) != len(args)+1 || !reflect.DeepEqual(req.Params.Args[:len(args)], args) {
				t.Fatalf("unexpected gcloud request: %#v", req.Params)
			}
			filter := req.Params.Args[len(args)]
			if tc.filter == "" {
				checkGCPLogDefaultWindow(t, filter, before)
			} else if filter != tc.filter {
				t.Fatalf("filter = %q, want %q", filter, tc.filter)
			}
			artifact := mustJSON(t, result.Content[0].Text)["artifact"].(map[string]any)
			path := filepath.Join(workdir, "gcp-logs", req.ID+".json")
			if artifact["local_path"] != path {
				t.Fatalf("artifact = %#v, want local path %s", artifact, path)
			}
			if data, err := os.ReadFile(path); err != nil || string(data) != logs {
				t.Fatalf("artifact bytes = %q, %v", data, err)
			}
		})
	}

	for _, args := range []map[string]any{
		{"pod_name": `api" OR severity=INFO`},
		{"deployment_name": "deployment/api"},
		{"start_time": "yesterday"},
		{"start_time": "2026-12-20T03:00:00Z", "end_time": "2026-12-20T02:00:00Z"},
		{"lookback_minutes": 0},
		{"limit": 1001},
	} {
		if _, err := tools[0].Handler(t.Context(), args); err == nil {
			t.Errorf("query should reject %#v", args)
		}
	}
	if len(requests) != 0 {
		t.Fatal("invalid input reached the relay")
	}
}

func checkGCPLogDefaultWindow(t *testing.T, filter string, before time.Time) {
	t.Helper()
	clauses := strings.Split(filter, " AND ")
	if len(clauses) != 3 || clauses[2] != "(severity>=ERROR)" {
		t.Fatalf("unexpected default filter %q", filter)
	}
	start, startErr := time.Parse(time.RFC3339, strings.TrimSuffix(strings.TrimPrefix(clauses[0], `timestamp >= "`), `"`))
	end, endErr := time.Parse(time.RFC3339, strings.TrimSuffix(strings.TrimPrefix(clauses[1], `timestamp < "`), `"`))
	if startErr != nil || endErr != nil || end.Sub(start) != time.Hour || end.Before(before) || end.After(time.Now()) {
		t.Fatalf("expected the previous hour, got %q", filter)
	}
}

func TestE2E_MCP_GCPLogDownload(t *testing.T) {
	t.Setenv("TZ", "Asia/Kolkata")
	const logs = `[{"textPayload":"relay download"}]`
	source := filepath.Join(t.TempDir(), "relay.json")
	if err := os.WriteFile(source, []byte(logs), 0600); err != nil {
		t.Fatal(err)
	}

	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req pipeline.CommandRequest
		if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&req) != nil {
			http.Error(w, "expected JSON-RPC POST", http.StatusBadRequest)
			return
		}
		params := req.Params
		if req.Method != "vtools/cmd/exec" || req.ID == "download-42" || params.Command != "gcloud" ||
			params.WorkingDir != "" || params.Output.Mode != "file" ||
			params.Output.Path != "gcp-logs/"+req.ID+".json" {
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
	cfg := strings.Replace(string(data), "http://127.0.0.1:8080/", relay.URL, 1)

	projectDir, homeDir := genProject(t, "", ""), t.TempDir()
	cleanup, baseURL := startMultiUpstreamServer(t, projectDir, homeDir, cfg)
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
	req.Header.Set("X-Mcpfather-Internal-Request-Id", "spoofed")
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
	objectID, hasURL := strings.CutPrefix(downloadURL, baseURL+"/_/tfs/download/")
	if !hasPrompt || !hasURL || !regexp.MustCompile(`^[a-f0-9-]{36}$`).MatchString(objectID) {
		t.Fatalf("expected a file-reading prompt with a TFS download URL, got %q", text)
	}
	path := filepath.Join(homeDir, "."+filepath.Base(projectDir), "tfs", "download", objectID)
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
	if mediaType := download.Header.Get("Content-Type"); mediaType != "application/json" {
		t.Fatalf("TFS GET Content-Type = %q", mediaType)
	}
	_, disposition, err := mime.ParseMediaType(download.Header.Get("Content-Disposition"))
	offset := `\+05:30`
	if runtime.GOOS == "windows" {
		offset = `\+0530`
	}
	wantName := regexp.MustCompile(`^download-42_[0-9]{8}T[0-9]{9}` + offset + `\.json$`)
	if err != nil || !wantName.MatchString(disposition["filename"]) {
		t.Fatalf("unexpected download filename: %q, %v", disposition["filename"], err)
	}
	second, err := http.Get(downloadURL)
	if err != nil {
		t.Fatal(err)
	}
	second.Body.Close()
	if second.StatusCode != http.StatusNotFound {
		t.Fatalf("second TFS GET status = %d, want 404", second.StatusCode)
	}
	if data, err := os.ReadFile(source); err != nil || string(data) != logs {
		t.Fatalf("relay artifact should remain unchanged, got %q, %v", data, err)
	}
}
