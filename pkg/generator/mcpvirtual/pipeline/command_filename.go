package pipeline

import (
	"context"
	"encoding/base64"
	"fmt"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

type mcpRequestIDKey struct{}

// WithMCPRequestID carries the server's inbound JSON-RPC ID to a pipeline.
func WithMCPRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, mcpRequestIDKey{}, id)
}

var plainMCPRequestID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

func artifactNameComponent(value string) string {
	if plainMCPRequestID.MatchString(value) {
		return value
	}
	return "~" + base64.RawURLEncoding.EncodeToString([]byte(value))
}

// TFSFilename names a stored artifact using its MCP request ID.
func TFSFilename(ctx context.Context, fallbackID, ext string, at time.Time) string {
	id, _ := ctx.Value(mcpRequestIDKey{}).(string)
	if id == "" {
		id = fallbackID
	}
	id = artifactNameComponent(id)
	timestamp := strings.Replace(at.Format("20060102T150405.000000000-0700"), ".", "", 1)
	budget := 230 - len(timestamp) - len("_")
	if len(ext) > budget-1 {
		ext = ""
	}
	budget -= len(ext)
	return id[:min(len(id), budget)] + "_" + timestamp + ext
}

func TFSToolDirectory(name string) string {
	component := artifactNameComponent(name)
	component = component[:min(len(component), 80)]
	if !filepath.IsLocal(component) || strings.HasSuffix(component, ".") {
		component = "~" + base64.RawURLEncoding.EncodeToString([]byte(name))
	}
	return component[:min(len(component), 80)]
}

// RenderFilename names the local artifact independently of the relay's path.
func (o CommandOutput) RenderFilename(ctx context.Context, fallbackID string, at time.Time) (string, error) {
	name, err := ExpandCommandTemplate(o.Filename, func(variable string) (string, error) {
		switch variable {
		case "mcp_request_id":
			id, _ := ctx.Value(mcpRequestIDKey{}).(string)
			if id == "" {
				id = fallbackID
			}
			return artifactNameComponent(id), nil
		case "timestamp":
			layout := "20060102T150405.000-07:00"
			if runtime.GOOS == "windows" {
				layout = "20060102T150405.000-0700"
			}
			return strings.Replace(at.Format(layout), ".", "", 1), nil
		default:
			return "", fmt.Errorf("only mcp_request_id and timestamp are available in a local filename")
		}
	})
	if err != nil {
		return "", fmt.Errorf("spec.output.filename: %w", err)
	}
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\\x00") || len(name) > 255 {
		return "", fmt.Errorf("spec.output.filename must render to a single file name within workdir")
	}
	if _, err := filepath.Localize(name); err != nil {
		return "", fmt.Errorf("spec.output.filename: %w", err)
	}
	return name, nil
}
