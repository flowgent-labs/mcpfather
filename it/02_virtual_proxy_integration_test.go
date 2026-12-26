package tests

import (
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/flowgent-labs/mcpfather/pkg/generator/mcpvirtual/pipeline"
)

const (
	clickHouseTopName = "clickhouse_select_top_platdev"
	clickHouseTopSQL  = "SELECT `trace_id`, `version_id`, `business_date` FROM `etl_dev`.`job_runs` LIMIT "
)

func clickHouseProxyExample(t *testing.T) string {
	t.Helper()
	path := filepath.Join(repoRoot(t), "pkg/generator/skills/virtual-tool-creator/resources/clickhouse-proxy-example-config.yaml")
	cfg, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(cfg)
}

func TestE2E_VirtualTool_ClickHouseProxy(t *testing.T) {
	const (
		session    = "clickhouse-session"
		protocol   = "2025-03-26"
		columnsSQL = "SELECT name AS column_name, type AS data_type, character_octet_length, numeric_precision, numeric_scale, default_kind, default_expression FROM system.columns WHERE database = 'etl_uat' AND table = 'job_runs' ORDER BY position"
		groupSQL   = "SELECT trace_id, version_id, business_date, count() AS row_count FROM %s GROUP BY trace_id, version_id, business_date ORDER BY version_id DESC LIMIT %d"
	)
	queryResults := map[string]string{
		columnsSQL: "columns",
		fmt.Sprintf(groupSQL, "`etl_uat`.`job_runs`", 25):               "uat-group",
		fmt.Sprintf(groupSQL, "`etl_dev`.`job_runs`", 10):               "platdev-group",
		"SELECT `job_name`, `status` FROM `etl_dev`.`job_runs` LIMIT 5": "custom-columns",
	}
	var requests, closed atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path != "/mcp" || r.Header.Get("Authorization") != "Bearer gateway-token" {
			t.Error("proxy did not use the configured endpoint and credential")
			http.Error(w, "unexpected route or credential", http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodDelete {
			if r.Header.Get("Mcp-Session-Id") != session {
				t.Error("proxy closed the wrong session")
			}
			closed.Add(1)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var req struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Method  string          `json:"method"`
			Params  struct {
				Name      string            `json:"name"`
				Arguments map[string]string `json:"arguments"`
			} `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || r.Method != http.MethodPost || req.JSONRPC != "2.0" {
			t.Errorf("unexpected MCP request: %+v (%v)", req, err)
			http.Error(w, "invalid test request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if req.Method == "initialize" {
			if r.Header.Get("Mcp-Session-Id") != "" {
				t.Error("upstream initialization received an inbound MCP session")
			}
			w.Header().Set("Mcp-Session-Id", session)
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":%q,"capabilities":{"tools":{}},"serverInfo":{"name":"clickhouse-test","version":"1"}}}`, req.ID, protocol)
			return
		}
		if r.Header.Get("Mcp-Session-Id") != session || r.Header.Get("Mcp-Protocol-Version") != protocol {
			t.Error("proxy did not use the negotiated upstream session and protocol")
		}
		if req.Method == "notifications/initialized" {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		query := req.Params.Arguments["query"]
		if req.Method != "tools/call" || req.Params.Name != "run_query" || len(req.Params.Arguments) != 1 || string(req.ID) == "2" {
			t.Errorf("unexpected proxied call: %+v", req)
			http.Error(w, "unexpected tool call", http.StatusBadRequest)
			return
		}
		if label, ok := queryResults[query]; ok {
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"content":[],"structuredContent":{"query_case":%q}}}`, req.ID, label)
			return
		}
		switch strings.TrimPrefix(query, clickHouseTopSQL) {
		case "10":
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"content":[{"type":"text","text":"unprojected text"}],"structuredContent":{"rows":[{"trace_id":"daily","version_id":9223372036854775809,"business_date":"2026-12-26"}]}}}`, req.ID)
		case "200":
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"empty rows\"}]}}\n\n", req.ID)
		case "11":
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32602,"message":"upstream detail"}}`, req.ID)
		case "12":
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"content":[{"type":"text","text":"private error detail"}],"isError":true}}`, req.ID)
		case "13":
			fmt.Fprint(w, `{"jsonrpc":"2.0","id":"wrong-id","result":{"content":[]}}`)
		case "14":
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"content":[{"type":"text","text":%q}]}}`, req.ID, strings.Repeat("x", 1<<20))
		case "15":
			http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
		default:
			t.Errorf("unexpected SQL query %q", query)
			http.Error(w, "unexpected query", http.StatusBadRequest)
		}
	}))
	defer upstream.Close()

	cfg := clickHouseProxyExample(t)
	cleanup, gateway := startMultiUpstreamServer(t, genProject(t, "", ""), t.TempDir(), cfg,
		"MCP__BACKENDS__CLICKHOUSE_MCP__TRANSPORT=local",
		"MCP__BACKENDS__CLICKHOUSE_MCP__ENDPOINT="+upstream.URL+"/mcp",
		"MCP__UPSTREAM__CLICKHOUSE_MCP__AUTH__STATIC__WEB_TOKEN=gateway-token",
	)
	defer cleanup()

	resp, _ := mcpHTTPCall(t, gateway, "tools/list", nil)
	var listed struct {
		Result struct {
			Tools []struct{ Name string }
		}
	}
	err := json.NewDecoder(resp.Body).Decode(&listed)
	resp.Body.Close()
	var names []string
	for _, tool := range listed.Result.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	wantNames := []string{"clickhouse_select_columns", "clickhouse_select_group", "clickhouse_select_group_platdev", clickHouseTopName}
	if err != nil || !slices.Equal(names, wantNames) || requests.Load() != 0 {
		t.Fatalf("expected only the local wrappers in tools/list, got %v (%v)", names, err)
	}
	for _, test := range []struct {
		tool string
		args map[string]any
	}{
		{clickHouseTopName, map[string]any{}},
		{clickHouseTopName, map[string]any{"table_name": "job_runs", "limit": 201}},
		{clickHouseTopName, map[string]any{"table_name": "job_runs", "limit": "10"}},
		{clickHouseTopName, map[string]any{"table_name": "job_runs", "query": "SELECT 1"}},
		{clickHouseTopName, map[string]any{"table_name": "job_runs", "tool": "list_databases"}},
		{clickHouseTopName, map[string]any{"table_name": "job_runs", "columns": []string{"unknown_column"}}},
		{clickHouseTopName, map[string]any{"table_name": "job_runs", "columns": []string{}}},
		{clickHouseTopName, map[string]any{"table_name": "job_runs", "columns": []string{"trace_id", "trace_id"}}},
		{clickHouseTopName, map[string]any{"table_name": "job_runs", "database": "etl_uat"}},
		{"clickhouse_select_group_platdev", map[string]any{"table_name": "job_runs", "database": "etl_uat"}},
		{"clickhouse_select_group", map[string]any{"table_name": "job_runs", "database": "unknown_db"}},
		{"clickhouse_select_columns", map[string]any{"database": "etl_uat", "table_name": "not.a.single.identifier"}},
	} {
		mcpCallVirtualToolError(t, gateway, test.tool, test.args)
	}
	mcpCallVirtualToolError(t, gateway, "run_query", nil)
	if requests.Load() != 0 {
		t.Fatal("an undeclared or invalid tool call reached the upstream")
	}

	resp, _ = mcpHTTPCallWithAuth(t, gateway, "agent-token", "tools/call", map[string]any{
		"name": clickHouseTopName, "arguments": map[string]any{"table_name": "job_runs"},
	})
	var output virtualToolRPCResponse
	err = json.NewDecoder(resp.Body).Decode(&output)
	resp.Body.Close()
	if err != nil || output.Error != nil || output.Result.IsError || len(output.Result.Content) != 1 {
		t.Fatalf("expected a successful proxied query, got %+v (%v)", output, err)
	}
	result := output.Result.Content[0].Text
	if !strings.Contains(result, `"trace_id": "daily"`) || !strings.Contains(result, "9223372036854775809") || strings.Contains(result, "unprojected text") {
		t.Fatalf("unexpected projected tool output: %s", result)
	}
	if got := mcpCallVirtualTool(t, gateway, clickHouseTopName, map[string]any{"table_name": "job_runs", "limit": 200}); !strings.Contains(got, "empty rows") {
		t.Fatalf("unexpected SSE tool output: %s", got)
	}
	for _, test := range []struct {
		limit   int
		message string
	}{
		{11, "JSON-RPC error -32602"},
		{12, "reported a tool error"},
		{13, "response ID"},
		{14, "upstream response exceeds"},
		{15, "HTTP 307"},
	} {
		got := mcpCallVirtualToolError(t, gateway, clickHouseTopName, map[string]any{"table_name": "job_runs", "limit": test.limit})
		if !strings.Contains(got, test.message) || strings.Contains(got, "private error detail") {
			t.Errorf("limit %d: want %q in the error, got %q", test.limit, test.message, got)
		}
	}
	for _, test := range []struct {
		tool, want string
		args       map[string]any
	}{
		{"clickhouse_select_columns", "columns", map[string]any{"database": "etl_uat", "table_name": "job_runs"}},
		{"clickhouse_select_group", "uat-group", map[string]any{"database": "etl_uat", "table_name": "job_runs", "limit": 25}},
		{"clickhouse_select_group_platdev", "platdev-group", map[string]any{"table_name": "job_runs"}},
		{clickHouseTopName, "custom-columns", map[string]any{"table_name": "job_runs", "columns": []string{"job_name", "status"}, "limit": 5}},
	} {
		got := mcpCallVirtualTool(t, gateway, test.tool, test.args)
		if mustJSON(t, got)["query_case"] != test.want {
			t.Errorf("%s result = %q, want query case %q", test.tool, got, test.want)
		}
	}
	if got := closed.Load(); got != 11 {
		t.Fatalf("closed %d upstream sessions, want 11", got)
	}
}

func TestE2E_VirtualTool_NamedRelayTransport(t *testing.T) {
	for _, separator := range []string{"__", "_"} {
		t.Run(separator, func(t *testing.T) { testNamedRelayTransport(t, separator) })
	}
}

func testNamedRelayTransport(t *testing.T, separator string) {
	route := "clickhouse-mcp" + separator + "run_query"
	if separator == "_" {
		route = "relay-west" + separator + route
	}
	var calls atomic.Int32
	relay := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var req struct {
			Method string
			ID     json.RawMessage
			Params struct {
				Name      string
				Arguments map[string]any
				Meta      json.RawMessage `json:"_meta"`
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		if req.Method != pipeline.CommandMethod || len(req.Params.Meta) != 0 || r.TLS == nil ||
			r.Header.Get("X-Relay-Token") != "relay-fixture" {
			t.Errorf("wrong method, metadata or credentials on the relay link")
		}
		w.Header().Set("Content-Type", "application/json")
		switch req.Params.Name {
		case route:
			const want = "SELECT name AS column_name, type AS data_type, character_octet_length, numeric_precision, numeric_scale, default_kind, default_expression FROM system.columns WHERE database = 'etl_dev' AND table = 'job_runs' ORDER BY position"
			if req.Params.Arguments["query"] != want {
				t.Error("wrong query argument")
			}
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"content":[],"structuredContent":{"status":"ready"}}}`, req.ID)
		case "relay-exec" + separator + "host_command":
			if req.Params.Arguments["command"] != "printf" {
				t.Error("wrong command argument")
			}
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"content":[],"structuredContent":{"exit_code":0,"stdout":"relay-fixture"}}}`, req.ID)
		default:
			t.Errorf("unexpected routed tool %q", req.Params.Name)
			http.Error(w, "unexpected tool", http.StatusBadRequest)
		}
	}))
	defer relay.Close()
	caPath := filepath.Join(t.TempDir(), "relay-ca.pem")
	if err := os.WriteFile(caPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: relay.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_NAMED_RELAY_HEADER", "relay-fixture")
	example := clickHouseProxyExample(t)
	example = strings.Replace(example, "backends:\n", `backends:
  relay-exec:
    kind: command
    transport: relay-bridge
    permissions: &fixtures {allow: ["Bash(printf *)"], deny: ["Bash(printf forbidden)"], prefix_envs: [KUBE_]}
  direct-exec: {kind: command, transport: local, permissions: *fixtures}
`, 1)
	example = strings.Replace(example, "    endpoint: http://127.0.0.1:8080/", fmt.Sprintf(`    endpoint: %s
    tls: {verify: true, ca_cert: %q}
    auth_header: X-Relay-Token
    auth_env: TEST_NAMED_RELAY_HEADER`, relay.URL, caPath), 1)
	if separator == "_" {
		const upstreamRoute = "    endpoint: https://clickhouse-mcp.internal/mcp\n    transport: relay-bridge\n"
		example = strings.Replace(example, upstreamRoute, upstreamRoute+"    via: [relay-west]\n", 1)
	}
	const command = `
  - name: host_command
    namespace: %[1]s
    input_schema:
      type: object
      properties:
        message: {type: string, enum: [direct-fixture, forbidden], default: direct-fixture}
    pipeline:
      - id: host
        kind: command
        spec:
          backend: %[1]s
          command: printf
          args: ['{{.input.message}}']
      - id: done
        kind: return
        spec: {from: $host.stdout}
`
	project := genProject(t, "", "")
	for _, backend := range []string{"relay-exec", "direct-exec"} {
		t.Run(backend, func(t *testing.T) {
			cfg := example + fmt.Sprintf(command, backend)
			if separator != "__" {
				cfg = strings.Replace(cfg, "namespace_separator: \"__\"", fmt.Sprintf("namespace_separator: %q", separator), 1)
			}
			if backend == "direct-exec" {
				const fileCommand = `
  - name: host_file
    namespace: direct-exec
    input_schema: {type: object}
    pipeline:
      - id: host
        kind: command
        spec:
          backend: direct-exec
          command: printf
          args: ['file-fixture']
          output_mode: file
      - id: done
        kind: return
        spec: {from: $host.artifact.url}
`
				legacy := strings.Replace(fileCommand, "name: host_file", "name: host_file_legacy", 1)
				cfg += fileCommand + strings.Replace(legacy, "backend: direct-exec", "target: direct-exec", 1)
			}
			cleanup, gateway := startMultiUpstreamServer(t, project, t.TempDir(), cfg,
				"MCP__BACKENDS__RELAY_BRIDGE__ENDPOINT="+relay.URL,
			)
			defer cleanup()
			if backend == "relay-exec" {
				if got := mcpCallVirtualTool(t, gateway, "clickhouse_select_columns", map[string]any{"database": "etl_dev", "table_name": "job_runs"}); !strings.Contains(got, `"status": "ready"`) {
					t.Fatalf("unexpected relayed query result: %s", got)
				}
			}
			mcpCallVirtualToolError(t, gateway, "host_command", nil)
			want := "relay-fixture"
			if backend == "direct-exec" {
				want = "direct-fixture"
			}
			if got := mcpCallVirtualTool(t, gateway, backend+separator+"host_command", nil); got != want {
				t.Fatalf("command result = %q, want %q", got, want)
			}
			mcpCallVirtualToolError(t, gateway, backend+separator+"host_command", map[string]any{"message": "forbidden"})
			if backend == "direct-exec" {
				for _, tool := range []string{"host_file", "host_file_legacy"} {
					link := mcpCallVirtualTool(t, gateway, backend+separator+tool, nil)
					response, err := http.Get(link)
					if err != nil {
						t.Fatal(err)
					}
					data, err := io.ReadAll(response.Body)
					response.Body.Close()
					if err != nil || response.StatusCode != http.StatusOK || string(data) != "file-fixture" {
						t.Fatalf("%s artifact: status %d, data %q (%v)", tool, response.StatusCode, data, err)
					}
				}
			}
		})
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("expected two calls across Relay, got %d", got)
	}
}

func TestE2E_VirtualTool_ConnectRejectsHTTPDestinations(t *testing.T) {
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("plaintext destination reached Relay through %s", r.Method)
		http.Error(w, "unexpected request", http.StatusBadRequest)
	}))
	defer relay.Close()

	project := genProject(t, "", "")
	for _, test := range []struct {
		name string
		env  []string
	}{
		{"mcp", []string{
			"MCP__BACKENDS__CLICKHOUSE_MCP__TRANSPORT=local",
			"MCP__BACKENDS__CLICKHOUSE_MCP__ENDPOINT=http://127.0.0.1:1/mcp",
		}},
		{"oidc_discovery", []string{
			"MCP__UPSTREAM__CLICKHOUSE_MCP__AUTH__OIDC__ENABLED=true",
			"MCP__UPSTREAM__CLICKHOUSE_MCP__AUTH__OIDC__DISCOVERY_URL=http://127.0.0.1:1/.well-known/openid-configuration",
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			env := append([]string{
				"MCP__BACKENDS__RELAY_BRIDGE__ENDPOINT=" + relay.URL,
				"MCP__BACKENDS__RELAY_BRIDGE__RELAY_PROTOCOL=connect",
			}, test.env...)
			cfg := clickHouseProxyExample(t)
			if test.name == "mcp" {
				cfg = strings.Replace(cfg, "          backend: clickhouse-mcp\n", "          upstream: clickhouse-mcp\n          relay: relay-bridge\n", 1)
			}
			cleanup, gateway := startMultiUpstreamServer(t, project, t.TempDir(), cfg, env...)
			defer cleanup()
			msg := mcpCallVirtualToolError(t, gateway, clickHouseTopName, map[string]any{"table_name": "job_runs"})
			if test.name == "oidc_discovery" && !strings.Contains(msg, "requires an HTTPS request destination") {
				t.Fatalf("expected the CONNECT HTTPS requirement, got %q", msg)
			}
		})
	}
}
