package pipeline

import (
	"cmp"
	"context"
	"regexp"
)

const NamedUpstreamPattern = `^[A-Za-z0-9_-]+$`

var namedUpstream = regexp.MustCompile(NamedUpstreamPattern)

// StepConfig defines a single step in an virtual tool pipeline.
type StepConfig struct {
	ID      string         `yaml:"id"`
	Kind    string         `yaml:"kind"`
	Spec    StepSpec       `yaml:"spec"`
	Require *RequireConfig `yaml:"require,omitempty"`
}

// StepSpec holds the type-specific configuration for a step.
// Fields are disjoint across kinds — YAML only populates what's present.
type StepSpec struct {
	Command *CommandSpec `yaml:"-"`

	// call
	Tool  string                 `yaml:"tool,omitempty"`
	Parse string                 `yaml:"parse,omitempty"` // "json" to parse response, empty for raw
	Args  map[string]interface{} `yaml:"args,omitempty"`

	// Shared backend selection for HTTP and proxy steps.
	Backend  string `yaml:"backend,omitempty"`
	Upstream string `yaml:"upstream,omitempty"` // Legacy alias.

	// http — call an external HTTP API on a named backend
	Pool    string                 `yaml:"pool,omitempty"`    // named middleware.http_client_pool policy
	Retry   string                 `yaml:"retry,omitempty"`   // named middleware.retry policy
	Method  string                 `yaml:"method,omitempty"`  // GET, POST, PUT, DELETE
	Path    string                 `yaml:"path,omitempty"`    // e.g. /api/v2/components
	Query   map[string]interface{} `yaml:"query,omitempty"`   // query params with $ref resolution
	Headers map[string]interface{} `yaml:"headers,omitempty"` // extra headers with $ref resolution
	Body    interface{}            `yaml:"body,omitempty"`    // request body with $ref resolution

	// proxy — also uses tool and vars
	Relay            string   `yaml:"relay,omitempty"`
	Transport        string   `yaml:"transport,omitempty"`
	Via              []string `yaml:"via,omitempty"`
	Timeout          string   `yaml:"timeout,omitempty"`
	MaxResponseBytes *int64   `yaml:"max_response_bytes,omitempty"`

	// jq, return, emit (shared)
	From string                 `yaml:"from,omitempty"`
	Vars map[string]interface{} `yaml:"vars,omitempty"`
	Expr string                 `yaml:"expr,omitempty"`

	// foreach
	In            string       `yaml:"in,omitempty"`
	As            string       `yaml:"as,omitempty"`
	Concurrency   interface{}  `yaml:"concurrency,omitempty"` // number or $ref
	PreserveOrder bool         `yaml:"preserveOrder,omitempty"`
	OnMissing     string       `yaml:"onMissing,omitempty"` // "skip" to return [] when in path is unresolvable, "error" (default)
	Pipeline      []StepConfig `yaml:"pipeline,omitempty"`
}

func (s StepSpec) BackendName() string {
	return cmp.Or(s.Backend, s.Upstream)
}

// RequireConfig defines post-execution validation on a step's result.
type RequireConfig struct {
	NonEmpty bool   `yaml:"nonEmpty"`
	Field    string `yaml:"field"` // required field path that must exist in result (e.g. "issues")
	Message  string `yaml:"message"`
}

// StepContext provides variable resolution and output storage during pipeline execution.
type StepContext interface {
	Resolve(expr string) (interface{}, error)
	ResolvePath(path string) (interface{}, error)
	ResolveMap(m map[string]interface{}) (map[string]interface{}, error)
	SetOutput(name string, value interface{})
	WithItem(item interface{}, asName string) StepContext
}

// StepExecutor executes a single pipeline step within a context.
type StepExecutor interface {
	ExecuteStep(ctx context.Context, step *StepConfig, rctx StepContext) (interface{}, error)
}

// ToolRegistry provides access to native MCP tools.
type ToolRegistry interface {
	CallTool(ctx context.Context, name string, args map[string]interface{}) (*CallToolResult, error)
}

// HTTPClient makes HTTP requests to named backend upstream endpoints.
// The implementation resolves upstream base URL and auth from server config.
type HTTPClient interface {
	Call(ctx context.Context, upstream, pool, retry, method, path string, query, headers map[string]string, body interface{}) (*HTTPResponse, error)
}

// HTTPMiddlewareValidator is optionally implemented by HTTP clients that can
// validate named pool/retry references while virtual tools are registered.
type HTTPMiddlewareValidator interface {
	ValidateHTTPMiddleware(pool, retry, method string) error
}

// HTTPResponse contains the parts of an upstream response used by HTTP nodes.
type HTTPResponse struct {
	StatusCode int
	Headers    map[string][]string
	Body       []byte
}

// CallToolResult is a minimal representation of an MCP tool call result.
type CallToolResult struct {
	Content []ContentItem
	IsError bool
}

// ContentItem represents a single content item in a tool result.
type ContentItem struct {
	Type string
	Text string
}

// VirtualToolEntry pairs a tool name/schema with its handler.
type VirtualToolEntry struct {
	Name        string
	Description string
	InputSchema map[string]interface{}
	Annotations map[string]interface{}
	Handler     func(ctx context.Context, args map[string]interface{}) (*CallToolResult, error)
}
