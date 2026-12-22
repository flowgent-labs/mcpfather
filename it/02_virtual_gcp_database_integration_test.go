package tests

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/flowgent-labs/mcpfather/pkg/generator/mcpvirtual/config"
	"github.com/flowgent-labs/mcpfather/pkg/generator/mcpvirtual/pipeline"
	"gopkg.in/yaml.v3"
)

func TestE2E_MCP_GCPDatabaseQueries(t *testing.T) {
	type invocation struct {
		command string
		args    []string
	}
	requests := make(chan invocation, 12)
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request pipeline.CommandRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			http.Error(w, "invalid fixture request", http.StatusBadRequest)
			return
		}
		if request.Method != pipeline.CommandMethod || request.Params.Output.Mode != "inline" || request.Params.Parse != "json" {
			t.Errorf("unexpected Relay request: %+v", request)
		}
		requests <- invocation{request.Params.Command, request.Params.Args}
		_ = json.NewEncoder(w).Encode(pipeline.CommandResponse{JSONRPC: "2.0", ID: request.ID, Result: &pipeline.CommandResult{
			Stdout: json.RawMessage(`"[{\"status\":\"failed\"}]"`),
		}})
	}))
	defer relay.Close()

	resources := filepath.Join(repoRoot(t), "pkg", "generator", "skills", "virtual-tool-creator", "resources")
	var tools []config.VirtualToolConfig
	for _, example := range []string{"gcp-pg-query-example-config.yaml", "gcp-bq-query-example-config.yaml"} {
		cfg, err := config.LoadConfig(filepath.Join(resources, example))
		if err != nil {
			t.Fatal(err)
		}
		tools = append(tools, cfg.VirtualTools...)
	}
	cfg, err := yaml.Marshal(map[string]any{"virtual_tools": tools, "upstream": map[string]any{exampleRelayUpstream: map[string]string{"endpoint": relay.URL}}})
	if err != nil {
		t.Fatal(err)
	}
	project := genProject(t, "", "")
	cleanup, url := startMultiUpstreamServer(t, project, t.TempDir(), string(cfg))
	defer cleanup()

	const pgConnection = "'projects/xxx-12345-platdev/locations/europe-west2/connections/etl-pg-dev-01', ''' "
	const pgStart = "SELECT * FROM EXTERNAL_QUERY(" + pgConnection
	const pgGroup = `SELECT trace_id, version_id, business_date, count(1) AS row_count FROM "etl"."jobs" GROUP BY trace_id, version_id, business_date ORDER BY version_id DESC LIMIT `
	const bqGroup = "SELECT trace_id, version_id, business_date, count(1) AS row_count FROM "
	pgInputs := map[string]any{"project_id": "xxx-12345-platdev", "instance_name": "etl-pg-dev-01", "database": "etl_dev", "table_schema": "etl", "table_name": "jobs"}
	pgScoped := map[string]any{"table_schema": "etl", "table_name": "jobs", "limit": 200}
	bqInputs := map[string]any{"project_id": "xxx-12345-platuat", "dataset": "etl_uat", "table_name": "Jobs-2026"}
	for _, test := range []struct {
		tool, project, location string
		input                   map[string]any
		queryArg                string
	}{
		{
			tool: "gcp_pg_select_columns", project: "xxx-12345-platdev", location: "europe-west2", input: pgInputs,
			queryArg: "SELECT * EXCEPT (ordinal_position) FROM EXTERNAL_QUERY(" + pgConnection +
				"SELECT column_name, data_type, character_maximum_length, numeric_precision, numeric_scale, is_nullable, CAST(column_default AS text) AS column_default, ordinal_position " +
				"FROM information_schema.columns WHERE table_catalog = 'etl_dev' AND table_schema = 'etl' AND table_name = 'jobs' ''') ORDER BY ordinal_position",
		},
		{
			tool: "gcp_pg_select_group", project: "xxx-12345-platdev", location: "europe-west2", input: pgInputs,
			queryArg: pgStart + pgGroup + "10 ''') ORDER BY version_id DESC",
		},
		{
			tool: "gcp_pg_select_group_platdev", project: "xxx-12345-platdev", location: "europe-west2", input: pgScoped,
			queryArg: pgStart + pgGroup + "200 ''') ORDER BY version_id DESC",
		},
		{
			tool: "gcp_pg_select_top_platdev", project: "xxx-12345-platdev", location: "europe-west2", input: pgScoped,
			queryArg: pgStart + `SELECT * FROM "etl"."jobs" LIMIT 200 ''')`,
		},
		{
			tool: "gcp_bq_select_ddl", project: "xxx-12345-platuat", input: bqInputs,
			queryArg: "SELECT * FROM `xxx-12345-platuat`.`etl_uat`.INFORMATION_SCHEMA.TABLES WHERE table_name = 'Jobs-2026' LIMIT 1",
		},
		{
			tool: "gcp_bq_select_group", project: "xxx-12345-platuat", input: bqInputs,
			queryArg: bqGroup + "`xxx-12345-platuat.etl_uat.Jobs-2026` GROUP BY ALL ORDER BY version_id DESC LIMIT 10",
		},
		{
			tool: "gcp_bq_select_group_platdev", project: "xxx-12345-platdev",
			input:    map[string]any{"table_name": "jobs", "limit": 200},
			queryArg: bqGroup + "`xxx-12345-platdev.etl_dev.jobs` GROUP BY ALL ORDER BY version_id DESC LIMIT 200",
		},
		{
			tool: "gcp_bq_select_top_platdev", project: "xxx-12345-platdev",
			input:    map[string]any{"table_name": "jobs"},
			queryArg: "SELECT * FROM `xxx-12345-platdev.etl_dev.jobs` LIMIT 10",
		},
	} {
		t.Run(test.tool, func(t *testing.T) {
			result := mcpCallVirtualTool(t, url, test.tool, test.input)
			var rows []map[string]string
			if err := json.Unmarshal([]byte(result), &rows); err != nil || len(rows) != 1 || rows[0]["status"] != "failed" {
				t.Fatalf("query result = %s, error %v", result, err)
			}
			select {
			case got := <-requests:
				want := []string{"alpha", "bq", "query", "--project=" + test.project}
				if test.location != "" {
					want = append(want, "--location="+test.location)
				}
				want = append(want, "--format=json", "--quiet", "--no-use-legacy-sql", "--", test.queryArg)
				if got.command != "gcloud" || !slices.Equal(got.args, want) {
					t.Fatalf("Relay call = %s %q, want gcloud %q", got.command, got.args, want)
				}
			case <-time.After(time.Second):
				t.Fatal("Relay did not receive the query")
			}
		})
	}
	for _, test := range []struct {
		tool string
		args map[string]any
	}{
		{"gcp_bq_select_top_platdev", map[string]any{"table_name": "jobs", "limit": 201}},
		{"gcp_bq_select_top_platdev", map[string]any{"table_name": "jobs", "limit": 1.5}},
		{"gcp_bq_select_ddl", map[string]any{"project_id": "xxx-12345-platdev", "dataset": "etl_dev"}},
		{"gcp_bq_select_ddl", map[string]any{"project_id": "xxx-12345-platdev", "dataset": "etl_dev", "table_name": "job's"}},
		{"gcp_bq_select_group", map[string]any{"project_id": "xxx-12345-platdev", "dataset": "other_dataset", "table_name": "jobs"}},
		{"gcp_bq_select_group", map[string]any{"project_id": "other-project", "dataset": "etl_dev", "table_name": "jobs"}},
		{"gcp_bq_select_group_platdev", map[string]any{"table_name": "schema.jobs"}},
		{"gcp_bq_select_group_platdev", map[string]any{"table_name": "jobs", "dataset": "other"}},
		{"gcp_bq_select_top_platdev", map[string]any{"table_name": "jobs", "conditions": []any{}}},
		{"gcp_pg_select_group", map[string]any{"project_id": "xxx-12345-platdev", "instance_name": "pg-readonly", "database": "etl_dev", "table_schema": "etl", "table_name": "jobs"}},
		{"gcp_pg_select_columns", map[string]any{"project_id": "xxx-12345-platdev", "instance_name": "etl-pg-dev-01", "database": "analytics host=other", "table_schema": "etl", "table_name": "jobs"}},
		{"gcp_pg_select_group_platdev", map[string]any{"instance_name": "etl-pg-uat-01", "table_schema": "etl", "table_name": "jobs"}},
		{"gcp_pg_select_top_platdev", map[string]any{"table_schema": `etl"`, "table_name": "jobs"}},
	} {
		if msg := mcpCallVirtualToolError(t, url, test.tool, test.args); !strings.Contains(msg, "input_schema") {
			t.Errorf("%s(%v) = %s, want input validation error", test.tool, test.args, msg)
		}
	}
	if msg := mcpCallVirtualToolError(t, url, "gcp_pg_select_group", map[string]any{
		"project_id": "xxx-12345-platdev", "instance_name": "etl-pg-dev-01",
		"database": "etl_uat", "table_schema": "etl", "table_name": "jobs",
	}); !strings.Contains(msg, "no BigQuery connection configured") {
		t.Errorf("unexpected unmapped database error: %s", msg)
	}
	if len(requests) != 0 {
		t.Fatal("invalid query reached Relay")
	}
}
