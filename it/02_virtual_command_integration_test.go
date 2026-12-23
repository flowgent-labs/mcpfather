package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/flowgent-labs/mcpfather/pkg/generator/mcpvirtual/config"
	"github.com/flowgent-labs/mcpfather/pkg/generator/mcpvirtual/engine"
	"github.com/flowgent-labs/mcpfather/pkg/generator/mcpvirtual/pipeline"
)

func commandIntegrationConfig(spec string) string {
	return `
virtual_tools:
  - name: command_test
    input_schema: {type: object, properties: {filter: {type: string, maxLength: 2048, pattern: '^([^-\x00-\x1f][^\x00-\x1f]*)?$'}}}
    pipeline:
      - id: job
        kind: command
        spec:
` + spec + `
      - id: inspect
        kind: jq
        spec:
          from: $job
          expr: '{exit_code, artifact, first: .stdout[0].message}'
      - id: done
        kind: return
        spec:
          from: $inspect
`
}

func TestDSLSchema_Command(t *testing.T) {
	dir := filepath.Join(repoRoot(t), "pkg", "generator", "skills", "virtual-tool-creator", "resources")
	example, err := os.ReadFile(filepath.Join(dir, "gcp-log-query-example-config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	validateDSLConfig(t, string(example), true)
	for _, key := range []string{"backend", "target"} {
		t.Run(key, func(t *testing.T) {
			spec := fmt.Sprintf("          command: gcloud\n          %s: command-exec\n          via: [relay-west]\n          output_mode: file\n", key)
			validateDSLConfig(t, commandIntegrationConfig(spec), true)
		})
	}
	for name, spec := range map[string]string{
		"map arguments":      "          command: gcloud\n          args: {filter: value}\n",
		"invalid shell":      "          command: gcloud\n          shell: sh\n",
		"missing workdir":    "          command: gcloud\n          output: {mode: file, path: logs.json}\n",
		"missing path":       "          command: gcloud\n          output: {mode: file, workdir: /var/log}\n",
		"inline filename":    "          command: gcloud\n          output: {mode: inline, filename: logs.json}\n",
		"flat direct file":   "          command: gcloud\n          output_mode: file\n",
		"conflicting output": "          command: gcloud\n          upstream: relay\n          output_mode: file\n          output: {mode: inline}\n",
		"dynamic upstream":   "          command: gcloud\n          upstream: '$input.backend'\n",
		"dynamic backend":    "          command: gcloud\n          backend: '$input.backend'\n",
		"duplicate backend":  "          command: gcloud\n          backend: direct-exec\n          target: command-exec\n",
		"backend and relay":  "          command: gcloud\n          backend: direct-exec\n          transport: relay\n",
		"removed mode":       "          command: gcloud\n          mode: jsonrpc2\n",
	} {
		t.Run(name, func(t *testing.T) {
			validateDSLConfig(t, commandIntegrationConfig(spec), false)
		})
	}
}

func TestScenario_CommandValidation(t *testing.T) {
	for name, spec := range map[string]string{
		"dynamic executable": "          command: '{{.input.name}}'\n",
		"malformed template": "          command: gcloud\n          args: ['{{.filter | json}}']\n",
		"invalid timeout":    "          command: gcloud\n          timeout: 0s\n",
		"path traversal":     "          command: gcloud\n          output: {mode: file, path: ../logs.json, workdir: /var/log}\n",
		"path from input":    "          command: gcloud\n          output: {mode: file, path: '{{.input.name}}', workdir: /var/log}\n",
		"inline filename":    "          command: gcloud\n          output: {mode: inline, filename: logs.json}\n",
		"flat direct file":   "          command: gcloud\n          output_mode: file\n",
		"conflicting output": "          command: gcloud\n          upstream: relay\n          output_mode: file\n          output: {mode: inline}\n",
		"dynamic upstream":   "          command: gcloud\n          upstream: '$input.backend'\n",
	} {
		t.Run(name, func(t *testing.T) {
			cfg := loadCommandITConfig(t, commandIntegrationConfig(spec))
			e, err := engine.NewFromConfig(cfg, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := e.Tools(); err == nil {
				t.Fatal("registered invalid command configuration")
			}
		})
	}
}

func loadCommandITConfig(t *testing.T, contents string) *config.Config {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

type commandITTransport struct {
	url    string
	client *http.Client
}

const exampleRelayUpstream = "mcp-relay-proxy"

func exampleRelayBackends(endpoint string) map[string]map[string]string {
	return map[string]map[string]string{
		exampleRelayUpstream:           {"kind": "relay", "endpoint": endpoint},
		pipeline.DefaultCommandBackend: {"kind": "command", "endpoint": exampleRelayUpstream},
	}
}

type exampleCommandUpstream struct {
	transport pipeline.CommandTransport
}

func (u exampleCommandUpstream) Call(context.Context, string, string, string, string, string, map[string]string, map[string]string, any) (*pipeline.HTTPResponse, error) {
	return nil, fmt.Errorf("unexpected HTTP step")
}

func (u exampleCommandUpstream) CommandTransport(name string) (pipeline.CommandTransport, error) {
	if name != exampleRelayUpstream {
		return nil, fmt.Errorf("unexpected command upstream %q", name)
	}
	return u.transport, nil
}

func (u exampleCommandUpstream) ResolveCommandBackend(spec pipeline.CommandSpec) (pipeline.CommandSpec, error) {
	if spec.Backend != pipeline.DefaultCommandBackend {
		return spec, fmt.Errorf("unexpected command backend %q", spec.Backend)
	}
	spec.Transport = exampleRelayUpstream
	spec.RouteNamespace = spec.Backend
	return spec, nil
}

func (tr commandITTransport) Send(ctx context.Context, req pipeline.CommandRequest) (pipeline.CommandResponse, error) {
	var response pipeline.CommandResponse
	body, err := json.Marshal(req)
	if err != nil {
		return response, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, tr.url, bytes.NewReader(body))
	if err != nil {
		return response, err
	}
	request.Header.Set("Content-Type", "application/json")
	resp, err := tr.client.Do(request)
	if err != nil {
		return response, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return response, fmt.Errorf("relay status %d", resp.StatusCode)
	}
	err = json.NewDecoder(resp.Body).Decode(&response)
	return response, err
}

func TestScenario_CommandJSONRPCRelay(t *testing.T) {
	const artifactJSON = `[{"message":"from relay"}]`
	artifactDir, workdir := t.TempDir(), t.TempDir()
	for _, missingFile := range []bool{false, true} {
		t.Run(fmt.Sprintf("missing_file=%t", missingFile), func(t *testing.T) {
			source := filepath.Join(artifactDir, "relay.json")
			if !missingFile {
				if err := os.WriteFile(source, []byte(artifactJSON), 0600); err != nil {
					t.Fatal(err)
				}
			}
			relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req pipeline.CommandRequest
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				wantOutput := pipeline.CommandRequestOutput{Mode: "file", Path: "nested/" + req.ID + ".json", MaxBytes: 512}
				if req.JSONRPC != "2.0" || req.Method != pipeline.CommandMethod || req.ID == "" ||
					req.Name != "command-exec__command_test" ||
					req.Params.Command != "gcloud" || !reflect.DeepEqual(req.Params.Args, []string{"logging", "read", "a b"}) ||
					req.Params.Shell != "cmd" || req.Params.Timeout != "2s" || req.Params.Parse != "json" ||
					req.Params.WorkingDir != "relay-cwd" || len(req.Params.Env) != 0 ||
					!reflect.DeepEqual(req.Params.Output, wantOutput) {
					t.Errorf("unexpected relay request: %#v", req)
				}
				_ = json.NewEncoder(w).Encode(pipeline.CommandResponse{
					JSONRPC: "2.0", ID: req.ID, Result: &pipeline.CommandResult{
						ExitCode: 6, Stderr: "diagnostic", Artifact: &pipeline.CommandArtifact{
							VMPath: source, HostPath: "host-only", SizeBytes: int64(len(artifactJSON)), LineCount: 1,
						},
					},
				})
			}))
			t.Cleanup(relay.Close)
			client := exampleCommandUpstream{transport: commandITTransport{relay.URL, relay.Client()}}
			cfg := loadCommandITConfig(t, commandIntegrationConfig(fmt.Sprintf(`          backend: command-exec
          shell: cmd
          command: gcloud
          args: [logging, read, '{{.input.filter}}']
          working_dir: relay-cwd
          timeout: 2s
          parse: json
          output: {mode: file, path: 'nested/{{.request_id}}.json', workdir: %q, max_bytes: 512}
`, workdir)))
			e, err := engine.NewFromConfig(cfg, nil, client)
			if err != nil {
				t.Fatal(err)
			}
			tools, err := e.Tools()
			if err != nil {
				t.Fatal(err)
			}
			result, err := tools[0].Handler(t.Context(), map[string]any{"filter": "a b"})
			if missingFile {
				var cmdErr *pipeline.CommandError
				if result != nil || !errors.As(err, &cmdErr) || cmdErr.Data.Reason != "move" ||
					cmdErr.Data.ExitCode != 6 || cmdErr.Data.Stderr != "diagnostic" {
					t.Fatalf("unexpected result or error: %v, %v", result, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got := mustJSON(t, result.Content[0].Text)
			if got["first"] != "from relay" || got["exit_code"] != float64(6) {
				t.Fatalf("jq result: %#v", got)
			}
			artifact := got["artifact"].(map[string]any)
			path := artifact["local_path"].(string)
			if filepath.Dir(path) != filepath.Join(workdir, "nested") || artifact["size_bytes"] != float64(len(artifactJSON)) ||
				artifact["line_count"] != float64(1) || artifact["truncated"] != false {
				t.Fatalf("artifact: %#v", artifact)
			}
			if data, err := os.ReadFile(path); err != nil || string(data) != artifactJSON {
				t.Fatalf("artifact bytes: %q, %v", data, err)
			}
			if _, err := os.Stat(source); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("source file persists: %v", err)
			}
		})
	}
}

func TestE2E_VirtualTool_Command(t *testing.T) {
	printf, err := exec.LookPath("printf")
	if err != nil {
		t.Skip("printf is required for this test")
	}
	projectDir, homeDir, workdir := genProject(t, "", ""), t.TempDir(), t.TempDir()
	configYAML := fmt.Sprintf(`
virtual_tools:
  - name: command_direct
    input_schema: {type: object, required: [message], properties: {message: {type: string, maxLength: 1024, pattern: '^([^-\x00-\x1f][^\x00-\x1f]*)?$'}}}
    pipeline:
      - id: job
        kind: command
        spec:
          command: %q
          args: ['%%s\n', '{{.input.message}}']
          output: {mode: file, workdir: %q, path: '{{.request_id}}.log'}
      - id: done
        kind: return
        spec:
          from: $job
          expr: '{exit_code, artifact}'
  - name: command_spawn_error
    input_schema: {type: object}
    pipeline:
      - id: job
        kind: command
        spec:
          command: %q
      - id: done
        kind: return
        spec:
          from: $job
`, printf, workdir, filepath.Join(workdir, "missing-command"))
	cleanup, baseURL := startMultiUpstreamServer(t, projectDir, homeDir, configYAML)
	defer cleanup()

	const message = "hello world; literal $HOME"
	got := mustJSON(t, mcpCallVirtualTool(t, baseURL, "command_direct", map[string]any{"message": message}))
	artifact := got["artifact"].(map[string]any)
	path := artifact["local_path"].(string)
	if filepath.Dir(path) != workdir || got["exit_code"] != float64(0) || artifact["line_count"] != float64(1) ||
		artifact["size_bytes"] != float64(len(message)+1) || artifact["truncated"] != false {
		t.Fatalf("unexpected command result %#v", got)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != message+"\n" {
		t.Fatalf("command artifact = %q, %v", data, err)
	}

	resp, _ := mcpHTTPCall(t, baseURL, "tools/call", map[string]any{"name": "command_spawn_error", "arguments": map[string]any{}})
	defer resp.Body.Close()
	var rpc struct {
		Result struct {
			IsError           bool `json:"isError"`
			StructuredContent struct {
				Error pipeline.CommandError `json:"error"`
			} `json:"structuredContent"`
		} `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&rpc); err != nil {
		t.Fatal(err)
	}
	errorData := rpc.Result.StructuredContent.Error.Data
	if !rpc.Result.IsError || errorData.Reason != "spawn" || errorData.ExitCode != -1 ||
		!strings.Contains(rpc.Result.StructuredContent.Error.Message, "missing-command") {
		t.Fatalf("MCP command error: %#v", rpc)
	}
}

func TestE2E_VirtualTool_CommandRelayInvalidParams(t *testing.T) {
	const detail = "args[2]: invalid identifier value for --project"
	const filter = `timestamp >= "2026-12-20T17:13:52Z" AND timestamp < "2026-12-21T17:28:27Z" AND severity>=WARNING`
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request pipeline.CommandRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			http.Error(w, "invalid fixture request", http.StatusBadRequest)
			return
		}
		want := []string{"logging", "read", "--project=YOUR_GCP_PROJECT", "--", filter}
		if !reflect.DeepEqual(request.Params.Args, want) {
			t.Errorf("relay argv = %q, want %q", request.Params.Args, want)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0", "id": request.ID,
			"error": map[string]any{"code": -32602, "message": "invalid params", "data": detail},
		})
	}))
	defer relay.Close()

	cfg := fmt.Sprintf("upstream:\n  relay:\n    endpoint: %q\n", relay.URL) + commandIntegrationConfig(`
          upstream: relay
          command: gcloud
          args: [logging, read, --project=YOUR_GCP_PROJECT, --, '{{.input.filter}}']
`)
	project := genProject(t, "", "")
	cleanup, baseURL := startMultiUpstreamServer(t, project, t.TempDir(), cfg)
	defer cleanup()
	resp, _ := mcpHTTPCall(t, baseURL, "tools/call", map[string]any{
		"name": "command_test", "arguments": map[string]any{"filter": filter},
	})
	defer resp.Body.Close()
	var rpc struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			StructuredContent struct {
				Error pipeline.CommandError `json:"error"`
			} `json:"structuredContent"`
		} `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&rpc); err != nil {
		t.Fatal(err)
	}
	commandErr := rpc.Result.StructuredContent.Error
	if !rpc.Result.IsError || commandErr.Code != -32602 || commandErr.Data.ExitCode != -1 ||
		commandErr.Data.Reason != "invalid_params" || commandErr.Data.Detail != detail {
		t.Fatalf("expected the Relay validation error, got %+v", rpc.Result)
	}
	if len(rpc.Result.Content) != 1 || !strings.Contains(rpc.Result.Content[0].Text, detail) {
		t.Fatalf("MCP text content missing validation detail: %+v", rpc.Result.Content)
	}
}
