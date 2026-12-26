package tests

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestE2E_MCP_ToolCallUpstreamMetadata(t *testing.T) {
	const upstreamResponse = `{"jsonrpc":"2.0","id":"relay-42","result":{"content":[{"type":"text","text":"ok"}]}}`
	mock := startMockUpstream(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, upstreamResponse)
	})
	defer mock.Close()

	project := genProjectWithSpec(t, "testdata/mcp_upstream_spec.yaml", "", "")
	cfg := fmt.Sprintf(`
backends:
  default:
    kind: relay
    endpoint: %s
  sonarqube:
    kind: relay
    endpoint: %s
virtual_tools:
  - name: forward_named_rpc
    input_schema: {type: object}
    pipeline:
      - id: forward
        kind: http
        spec:
          upstream: sonarqube
          method: POST
          path: /mcp
          body: $input.request
          parse: json
      - id: done
        kind: return
        spec: {from: $forward.body}
  - name: forward_native_rpc
    input_schema: {type: object}
    pipeline:
      - id: forward
        kind: call
        spec:
          tool: ForwardRequest
          args: {body: $input.request}
          parse: json
      - id: done
        kind: return
        spec: {from: $forward}
`, mock.server.URL, mock.server.URL)
	cleanup, baseURL := startMultiUpstreamServer(t, project, t.TempDir(), cfg)
	defer cleanup()

	t.Run("generated unit tests", func(t *testing.T) {
		cmd := exec.Command("go", "test", "-count=1", "./pkg/helpers", "-run", "^Test(MarshalUpstreamJSON|NamedBackendCompatibility|BackendTransportValidation|NamespaceSeparatorSettings|ProxyCONNECTCarriesOIDCAndMCP)$")
		cmd.Dir = project
		cmd.Env = append(os.Environ(), testBuildEnv(t)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("generated client unit tests: %v\n%s", err, out)
		}
	})

	const plain = `{"jsonrpc":"2.0","id":"relay-42","method":"tools/call","params":{"name":"issues","arguments":{"limit":10,"project":"example"}}}`
	const existing = `{"jsonrpc":"2.0","id":"relay-42","method":"tools/call","params":{"name":"issues","arguments":{"limit":10,"project":"example"},"_meta":{"upstream":"spoofed","progressToken":"p1","trace":{"sampled":true}}}}`
	const list = `{"jsonrpc":"2.0","id":"relay-42","method":"tools/list","params":{"_meta":{"upstream":"client"}}}`
	const rest = `{"method":"tools/call","params":{"name":"ordinary REST payload"}}`
	for _, tc := range []struct {
		name       string
		tool       string
		requestKey string
		body       string
		want       string
	}{
		{"native_default", "ForwardRequest", "body", plain,
			`{"jsonrpc":"2.0","id":"relay-42","method":"tools/call","params":{"name":"default__issues","arguments":{"limit":10,"project":"example"}}}`},
		{"virtual_call_uses_native_default", "forward_native_rpc", "request", existing,
			`{"jsonrpc":"2.0","id":"relay-42","method":"tools/call","params":{"name":"default__issues","arguments":{"limit":10,"project":"example"},"_meta":{"progressToken":"p1","trace":{"sampled":true}}}}`},
		{"virtual_http_uses_named_backend", "forward_named_rpc", "request", existing,
			`{"jsonrpc":"2.0","id":"relay-42","method":"tools/call","params":{"name":"sonarqube__issues","arguments":{"limit":10,"project":"example"},"_meta":{"progressToken":"p1","trace":{"sampled":true}}}}`},
		{"virtual_http_preserves_other_rpc", "forward_named_rpc", "request", list, list},
		{"native_preserves_rest", "ForwardRequest", "body", rest, rest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			callsBefore := mock.requestCount()
			resp, _ := mcpHTTPCall(t, baseURL, "tools/call", map[string]any{
				"name":      tc.tool,
				"arguments": map[string]any{tc.requestKey: json.RawMessage(tc.body)},
			})
			defer resp.Body.Close()
			clientBody, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			var result virtualToolRPCResponse
			if err := json.Unmarshal(clientBody, &result); err != nil {
				t.Fatalf("decode MCP response: %v\n%s", err, clientBody)
			}
			if resp.StatusCode != http.StatusOK || result.Error != nil || result.Result.IsError ||
				len(result.Result.Content) != 1 || result.Result.Content[0].Type != "text" ||
				strings.Contains(string(clientBody), `"_meta"`) {
				t.Fatalf("unexpected MCP response: status=%d body=%s", resp.StatusCode, clientBody)
			}
			assertJSONEqual(t, []byte(upstreamResponse), result.Result.Content[0].Text)

			mock.mu.Lock()
			requests := append([]recordedRequest(nil), mock.requests[callsBefore:]...)
			mock.mu.Unlock()
			if len(requests) != 1 || requests[0].Method != http.MethodPost || requests[0].URL != "/mcp" {
				t.Fatalf("unexpected upstream requests: %#v", requests)
			}
			assertJSONEqual(t, []byte(tc.want), string(requests[0].Body))
		})
	}
}

func TestE2E_MCP_LegacyExampleUpstreams(t *testing.T) {
	mock := startMockUpstream(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/legacy-probe" || r.Header.Get("Authorization") != "Bearer legacy-fixture-token" {
			http.Error(w, "unexpected legacy backend configuration", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"status":"legacy-upstream-ok"}`)
	})
	defer mock.Close()

	project := genProject(t, "", "")
	dir := filepath.Join(repoRoot(t), "pkg", "generator", "skills", "virtual-tool-creator", "resources", "legacy")
	for _, name := range []string{"sonarqube", "sonatypeiq", "sonatypenexus"} {
		t.Run(name, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join(dir, name+"-example-config.yaml"))
			if err != nil {
				t.Fatal(err)
			}
			// A named test backend must be loaded from the legacy map, not the
			// built-in default backend or an environment override.
			prefix := fmt.Sprintf(`upstream:
  legacy-probe:
    endpoint: %q
    auth:
      static:
        web_token: legacy-fixture-token
`, mock.server.URL)
			cfg := strings.Replace(string(data), "\nupstream:\n", "\n"+prefix, 1) + `
  - name: legacy_config_probe
    input_schema: {type: object}
    pipeline:
      - id: request
        kind: http
        spec: {upstream: legacy-probe, method: GET, path: /legacy-probe, parse: json}
      - id: done
        kind: return
        spec: {from: $request.body}
`
			cleanup, url := startMultiUpstreamServer(t, project, t.TempDir(), cfg)
			defer cleanup()
			assertJSONEqual(t, []byte(`{"status":"legacy-upstream-ok"}`), mcpCallVirtualTool(t, url, "legacy_config_probe", nil))
		})
	}
}
