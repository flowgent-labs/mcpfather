package tests

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/flowgent-labs/mcpfather/pkg/generator/mcpvirtual/pipeline"
)

func TestE2E_MCP_GCPStorage(t *testing.T) {
	const manifest = "{\"jar\":\"flink job.jar\"}\n"
	const manifestURI = "gs://my-bucket/jobs/manifest.json"
	const jarURI = "gs://my-bucket/jobs/flink job.jar"
	const scopedManifest = "gs://xxx-etl-dev/jobs/deployed.json"
	const scopedJAR = "gs://xxx-etl-dev/jobs/flink job.jar"
	binary := bytes.Repeat([]byte{0x50, 0x4b, 0x00, 0xff}, 320000)
	source := filepath.Join(t.TempDir(), "relay-generated.jar")
	if err := os.WriteFile(source, binary, 0600); err != nil {
		t.Fatal(err)
	}

	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request pipeline.CommandRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			http.Error(w, "bad fixture request", http.StatusBadRequest)
			return
		}
		params := request.Params
		if request.Method != pipeline.CommandMethod || params.Command != "gcloud" {
			t.Errorf("unexpected relay request: %+v", request)
		}
		result := &pipeline.CommandResult{}
		switch {
		case slices.Equal(params.Args, []string{"storage", "cat", "--range=0-65536", "--", manifestURI}),
			slices.Equal(params.Args, []string{"storage", "cat", "--range=0-65536", "--", scopedManifest}):
			if params.Output.Mode != "inline" {
				t.Errorf("unexpected cat output: %+v", params.Output)
			}
			result.Stdout, _ = json.Marshal(manifest)
		case slices.Equal(params.Args, []string{"storage", "cat", "--range=0-65536", "--", "gs://my-bucket/large.json"}):
			result.Stdout, _ = json.Marshal(strings.Repeat("x", 65537))
		case slices.Equal(params.Args, []string{"storage", "cp", "--quiet", "--verbosity=error", "--", jarURI, "-"}),
			slices.Equal(params.Args, []string{"storage", "cp", "--quiet", "--verbosity=error", "--", scopedJAR, "-"}):
			if params.Output.Mode != "file" || params.Output.Stream != "stdout" {
				t.Errorf("unexpected cp output: %+v", params.Output)
			}
			result.Artifact = &pipeline.CommandArtifact{VMPath: source, Stream: "stdout", SizeBytes: int64(len(binary))}
		case slices.Equal(params.Args, []string{"storage", "cp", "--quiet", "--verbosity=error", "--", "gs://my-bucket/old-relay.jar", "-"}):
			result.Artifact = &pipeline.CommandArtifact{VMPath: source}
		case slices.Equal(params.Args, []string{"storage", "cp", "--quiet", "--verbosity=error", "--", "gs://my-bucket/partial.jar", "-"}):
			result.Artifact = &pipeline.CommandArtifact{VMPath: source, Stream: "stdout", Truncated: true}
		default:
			t.Errorf("unexpected relay argv: %q", params.Args)
			http.Error(w, "unexpected fixture argv", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(pipeline.CommandResponse{JSONRPC: "2.0", ID: request.ID, Result: result})
	}))
	defer relay.Close()

	example := filepath.Join(repoRoot(t), "pkg", "generator", "skills", "virtual-tool-creator", "resources", "gcp-storage-example-config.yaml")
	cfg, err := os.ReadFile(example)
	if err != nil {
		t.Fatal(err)
	}
	project := genProject(t, "", "")
	cleanup, baseURL := startMultiUpstreamServer(t, project, t.TempDir(), string(cfg),
		"MCP__UPSTREAM__MCP_RELAY_PROXY__ENDPOINT="+relay.URL)
	defer cleanup()

	if got := mcpCallVirtualTool(t, baseURL, "gcp_gs_cat", map[string]any{"uri": manifestURI}); got != manifest {
		t.Fatalf("cat = %q, want %q", got, manifest)
	}
	if got := mcpCallVirtualTool(t, baseURL, "gcp_gs_cat_etl_platdev", map[string]any{"object": "jobs/deployed.json"}); got != manifest {
		t.Fatalf("scoped cat = %q, want %q", got, manifest)
	}
	for _, test := range []struct{ tool, field, value string }{
		{"gcp_gs_download", "uri", jarURI},
		{"gcp_gs_download_etl_platdev", "object", "jobs/flink job.jar"},
	} {
		artifact := mustJSON(t, mcpCallVirtualTool(t, baseURL, test.tool, map[string]any{test.field: test.value}))
		downloadURL, _ := artifact["url"].(string)
		if downloadURL == "" || artifact["size_bytes"] != float64(len(binary)) {
			t.Fatalf("unexpected artifact: %+v", artifact)
		}
		for range 2 {
			resp, err := http.Get(downloadURL)
			if err != nil {
				t.Fatal(err)
			}
			data, readErr := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK || readErr != nil || !bytes.Equal(data, binary) {
				t.Fatalf("download = HTTP %d, %d bytes, error %v", resp.StatusCode, len(data), readErr)
			}
		}
	}

	for _, test := range []struct{ tool, field, value, want string }{
		{"gcp_gs_cat", "uri", "gs://my-bucket/large.json", "use the matching GCS download tool"},
		{"gcp_gs_cat", "uri", "gs://my-bucket/*.json", "input_schema"},
		{"gcp_gs_download", "uri", "file:///tmp/example", "input_schema"},
		{"gcp_gs_download", "uri", "gs://my-bucket/old-relay.jar", "update Relay Server"},
		{"gcp_gs_download", "uri", "gs://my-bucket/partial.jar", "exceeded the download size limit"},
		{"gcp_gs_cat_etl_platdev", "object", "gs://xxx-etl-uat/jobs/deployed.json", "input_schema"},
		{"gcp_gs_cat_etl_platdev", "object", "jobs/*.json", "input_schema"},
		{"gcp_gs_download_etl_platdev", "uri", "gs://xxx-etl-uat/jobs/job.jar", "input_schema"},
	} {
		resp, _ := mcpHTTPCall(t, baseURL, "tools/call", map[string]any{
			"name": test.tool, "arguments": map[string]any{test.field: test.value},
		})
		data, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || !bytes.Contains(data, []byte(test.want)) {
			t.Errorf("%s(%q) = %s, error %v; wanted %q", test.tool, test.value, data, err, test.want)
		}
	}
}
