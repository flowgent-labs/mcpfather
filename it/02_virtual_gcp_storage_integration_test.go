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
		"MCP__BACKENDS__RELAY_BRIDGE__ENDPOINT="+relay.URL)
	defer cleanup()

	objectArgs := func(path string) map[string]any {
		return map[string]any{"bucket": "my-bucket", "objectPath": path}
	}
	if got := mcpCallVirtualTool(t, baseURL, "gcp_gs_cat", objectArgs("jobs/manifest.json")); got != manifest {
		t.Fatalf("cat = %q, want %q", got, manifest)
	}
	if got := mcpCallVirtualTool(t, baseURL, "gcp_gs_cat_etl_platdev", map[string]any{"objectPath": "jobs/deployed.json"}); got != manifest {
		t.Fatalf("scoped cat = %q, want %q", got, manifest)
	}
	for _, test := range []struct {
		tool string
		args map[string]any
	}{
		{"gcp_gs_download", objectArgs("jobs/flink job.jar")},
		{"gcp_gs_download_etl_platdev", map[string]any{"bucket": "xxx-etl-dev", "objectPath": "jobs/flink job.jar"}},
	} {
		artifact := mustJSON(t, mcpCallVirtualTool(t, baseURL, test.tool, test.args))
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

	for _, test := range []struct {
		tool string
		args map[string]any
		want string
	}{
		{"gcp_gs_cat", objectArgs("large.json"), "use the matching GCS download tool"},
		{"gcp_gs_cat", objectArgs("*.json"), "input_schema"},
		{"gcp_gs_cat", map[string]any{"bucket": "gs://my-bucket", "objectPath": "manifest.json"}, "input_schema"},
		{"gcp_gs_cat", map[string]any{"bucket": "my-bucket"}, "input_schema"},
		{"gcp_gs_cat", map[string]any{"objectPath": "manifest.json"}, "input_schema"},
		{"gcp_gs_download", objectArgs("file:///tmp/example"), "input_schema"},
		{"gcp_gs_download", map[string]any{"uri": jarURI}, "input_schema"},
		{"gcp_gs_download", objectArgs("old-relay.jar"), "update Relay Server"},
		{"gcp_gs_download", objectArgs("partial.jar"), "exceeded the download size limit"},
		{"gcp_gs_cat_etl_platdev", map[string]any{"objectPath": "gs://xxx-etl-uat/jobs/deployed.json"}, "input_schema"},
		{"gcp_gs_cat_etl_platdev", map[string]any{"objectPath": "jobs/*.json"}, "input_schema"},
		{"gcp_gs_download_etl_platdev", map[string]any{"bucket": "xxx-etl-uat", "objectPath": "jobs/job.jar"}, "input_schema"},
	} {
		resp, _ := mcpHTTPCall(t, baseURL, "tools/call", map[string]any{
			"name": test.tool, "arguments": test.args,
		})
		data, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || !bytes.Contains(data, []byte(test.want)) {
			t.Errorf("%s(%v) = %s, error %v; wanted %q", test.tool, test.args, data, err, test.want)
		}
	}
}
