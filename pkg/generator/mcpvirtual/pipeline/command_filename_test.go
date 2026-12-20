package pipeline

import (
	"runtime"
	"testing"
	"time"
)

func TestCommandOutputRenderFilename(t *testing.T) {
	output := CommandOutput{Filename: "{{.mcp_request_id}}_{{.timestamp}}.json"}
	at := time.Date(2026, 12, 20, 13, 14, 15, 123456789, time.FixedZone("test", -(3*60+30)*60))
	offset := "-03:30"
	if runtime.GOOS == "windows" {
		offset = "-0330"
	}
	for _, tt := range []struct {
		requestID string
		wantID    string
	}{
		{"mcp-42", "mcp-42"},
		{"../a", "~Li4vYQ"},
		{"", "fallback"},
	} {
		ctx := WithMCPRequestID(t.Context(), tt.requestID)
		got, err := output.RenderFilename(ctx, "fallback", at)
		want := tt.wantID + "_20261220T131415123" + offset + ".json"
		if err != nil || got != want {
			t.Errorf("filename for %q = %q, %v, want %q", tt.requestID, got, err, want)
		}
	}

	for _, filename := range []string{"../{{.mcp_request_id}}.json", "{{.input.path}}"} {
		output.Filename = filename
		if _, err := output.RenderFilename(t.Context(), "fallback", at); err == nil {
			t.Errorf("expected invalid filename error for %q", filename)
		}
	}
}
