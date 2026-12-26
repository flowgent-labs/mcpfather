package pipeline

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	CommandMethod                     = "tools/call"
	CommandInlineMaxBytes             = 1 << 20
	CommandStdinMaxBytes              = 64 << 10
	CommandStdinMaxEncodedBytes       = (CommandStdinMaxBytes + 2) / 3 * 4
	CommandFileMaxBytes         int64 = 128 << 20
	CommandUpstreamPattern            = NamedUpstreamPattern
	CommandLocalRoute                 = "local"
	DefaultCommandBackend             = "command-exec"
)

// CommandSpec is the YAML spec for a command step.
type CommandSpec struct {
	Shell          string            `yaml:"shell,omitempty"`
	Upstream       string            `yaml:"upstream,omitempty"`
	Transport      string            `yaml:"transport,omitempty"`
	Backend        string            `yaml:"backend,omitempty"`
	Via            []string          `yaml:"via,omitempty"`
	Command        string            `yaml:"command" schema:"required"`
	Args           []string          `yaml:"args,omitempty"`
	StdinBase64    string            `yaml:"stdin_base64,omitempty"`
	Timeout        string            `yaml:"timeout,omitempty"`
	Parse          string            `yaml:"parse,omitempty"`
	Env            map[string]string `yaml:"env,omitempty"`
	WorkingDir     string            `yaml:"working_dir,omitempty"`
	OutputMode     string            `yaml:"output_mode,omitempty"`
	Output         CommandOutput     `yaml:"output,omitempty"`
	RouteNamespace string            `yaml:"-"`
	DirectTFS      bool              `yaml:"-"`
	Permissions    *CommandPolicy    `yaml:"-"`
}

// UnmarshalYAML reads the legacy target key and normalizes it to Backend.
func (s *CommandSpec) UnmarshalYAML(n *yaml.Node) error {
	type plainCommand CommandSpec
	var spec struct {
		plainCommand `yaml:",inline"`
		Target       *string   `yaml:"target"`
		RemovedMode  yaml.Node `yaml:"mode"`
	}
	if err := n.Decode(&spec); err != nil {
		return err
	}
	if spec.RemovedMode.Kind != 0 {
		return fmt.Errorf("spec.mode is no longer supported; use spec.backend to select execution")
	}
	if spec.Target != nil {
		if spec.Backend != "" {
			return fmt.Errorf("spec.backend cannot be combined with legacy spec.target")
		}
		spec.Backend = *spec.Target
	}
	*s = CommandSpec(spec.plainCommand)
	return nil
}

// RelayName returns the configured relay for a resolved command.
func (s CommandSpec) RelayName() string {
	return cmp.Or(s.Transport, s.Upstream)
}

type CommandOutput struct {
	Mode     string `yaml:"mode,omitempty"`
	Stream   string `yaml:"stream,omitempty"`
	Path     string `yaml:"path,omitempty"`
	Workdir  string `yaml:"workdir,omitempty"`
	MaxBytes int64  `yaml:"max_bytes,omitempty"`
	Filename string `yaml:"filename,omitempty"`
}

type commandStep struct {
	ID      string         `yaml:"id"`
	Kind    string         `yaml:"kind"`
	Spec    *CommandSpec   `yaml:"spec"`
	Require *RequireConfig `yaml:"require,omitempty"`
}

// UnmarshalYAML keeps call arguments as a mapping and command arguments as an array.
func (s *StepConfig) UnmarshalYAML(n *yaml.Node) error {
	var header struct {
		Kind string `yaml:"kind"`
	}
	if err := n.Decode(&header); err != nil {
		return err
	}
	if header.Kind == "command" {
		var step commandStep
		if err := n.Decode(&step); err != nil {
			return err
		}
		*s = StepConfig{ID: step.ID, Kind: step.Kind, Spec: StepSpec{Command: step.Spec}, Require: step.Require}
		return nil
	}
	type plainStep StepConfig
	return n.Decode((*plainStep)(s))
}

func (s StepConfig) MarshalYAML() (any, error) {
	if s.Kind == "command" {
		return commandStep{ID: s.ID, Kind: s.Kind, Spec: s.Spec.Command, Require: s.Require}, nil
	}
	type plainStep StepConfig
	return plainStep(s), nil
}

// Normalize validates the static configuration and returns a copy with defaults.
func (s *CommandSpec) Normalize() (CommandSpec, time.Duration, error) {
	if s == nil || strings.TrimSpace(s.Command) == "" || strings.Contains(s.Command, "$") || strings.Contains(s.Command, "{{") || validateCommandArg(s.Command) != nil || commandShellExecutable(s.Command) {
		return CommandSpec{}, 0, fmt.Errorf("spec.command must be a fixed executable")
	}
	spec := *s
	switch spec.Shell {
	case "":
		spec.Shell = "bash"
	case "bash", "powershell", "cmd":
	default:
		return CommandSpec{}, 0, fmt.Errorf("invalid spec.shell %q", spec.Shell)
	}
	if spec.Upstream != "" {
		if !namedUpstream.MatchString(spec.Upstream) {
			return CommandSpec{}, 0, fmt.Errorf("spec.upstream must be a fixed upstream name")
		}
	}
	if spec.Transport != "" {
		if !namedUpstream.MatchString(spec.Transport) {
			return CommandSpec{}, 0, fmt.Errorf("spec.transport must be a fixed upstream name")
		}
	}
	if err := ValidateRelayHops(spec.Transport, spec.Via, DefaultNamespaceSeparator); err != nil {
		return CommandSpec{}, 0, err
	}
	switch spec.Parse {
	case "":
		spec.Parse = "text"
	case "text", "json":
	default:
		return CommandSpec{}, 0, fmt.Errorf("invalid spec.parse %q", spec.Parse)
	}
	if spec.Timeout == "" {
		spec.Timeout = "60s"
	}
	timeout, err := time.ParseDuration(spec.Timeout)
	if err != nil || timeout <= 0 {
		return CommandSpec{}, 0, fmt.Errorf("spec.timeout must be a positive duration")
	}
	if err := validateCommandSubcommands(spec.Command, spec.Args); err != nil {
		return CommandSpec{}, 0, err
	}
	if _, err := RenderCommandArgs(spec.Args, func(string) (string, error) { return "x", nil }); err != nil {
		return CommandSpec{}, 0, err
	}
	if spec.StdinBase64 != "" {
		if _, err := ExpandCommandTemplate(spec.StdinBase64, func(string) (string, error) { return "", nil }); err != nil {
			return CommandSpec{}, 0, fmt.Errorf("spec.stdin_base64: %w", err)
		}
	}
	for name, value := range spec.Env {
		if name == "" || strings.ContainsAny(name, "=\x00") || strings.ContainsRune(value, 0) {
			return CommandSpec{}, 0, fmt.Errorf("invalid spec.env entry %q", name)
		}
	}
	allowTFS := spec.RelayName() != "" || spec.DirectTFS
	if spec.OutputMode != "" {
		if spec.Output != (CommandOutput{}) {
			return CommandSpec{}, 0, fmt.Errorf("spec.output_mode cannot be combined with spec.output")
		}
		switch spec.OutputMode {
		case "inline":
		case "file":
			if !allowTFS {
				return CommandSpec{}, 0, fmt.Errorf("spec.output_mode=file requires a command backend or a named relay")
			}
		default:
			return CommandSpec{}, 0, fmt.Errorf("invalid spec.output_mode %q", spec.OutputMode)
		}
		spec.Output.Mode = spec.OutputMode
		spec.OutputMode = ""
	}
	if err := spec.Output.normalize(allowTFS); err != nil {
		return CommandSpec{}, 0, err
	}
	return spec, timeout, nil
}

func (o *CommandOutput) normalize(allowTFS bool) error {
	if o.Stream != "" && (o.Stream != "stdout" || o.Mode != "file" || !allowTFS) {
		return fmt.Errorf("spec.output.stream must be stdout and requires file output with a command backend or named relay")
	}
	switch o.Mode {
	case "", "inline":
		o.Mode = "inline"
		if o.Filename != "" {
			return fmt.Errorf("spec.output.filename requires file output")
		}
	case "file":
		if o.Workdir == "" && !allowTFS {
			return fmt.Errorf("spec.output.workdir is required for file output")
		}
		if o.Workdir != "" && (strings.TrimSpace(o.Workdir) == "" || strings.ContainsRune(o.Workdir, 0)) {
			return fmt.Errorf("spec.output.workdir must be a valid directory")
		}
		if o.Path != "" || o.Workdir != "" {
			if _, err := o.RenderPath("request_id"); err != nil {
				return err
			}
		}
		if o.Filename != "" {
			if _, err := o.RenderFilename(context.Background(), "request_id", time.Unix(0, 0)); err != nil {
				return err
			}
		}
		if o.MaxBytes < 0 {
			return fmt.Errorf("spec.output.max_bytes must be positive")
		}
		if o.MaxBytes == 0 && o.Path != "" {
			o.MaxBytes = CommandFileMaxBytes
		}
	default:
		return fmt.Errorf("invalid spec.output.mode %q", o.Mode)
	}
	return nil
}

// RenderPath returns a slash-separated path relative to both artifact directories.
func (o CommandOutput) RenderPath(id string) (string, error) {
	path, err := ExpandCommandTemplate(o.Path, func(name string) (string, error) {
		if name == "request_id" {
			return id, nil
		}
		return "", fmt.Errorf("only request_id is available in an output path")
	})
	if err != nil {
		return "", fmt.Errorf("spec.output.path: %w", err)
	}
	if !fs.ValidPath(path) || path == "." || strings.ContainsAny(path, "\\:\x00") {
		return "", fmt.Errorf("spec.output.path must be a relative file path within workdir")
	}
	if _, err := filepath.Localize(path); err != nil {
		return "", fmt.Errorf("spec.output.path: %w", err)
	}
	return path, nil
}

var commandVariable = regexp.MustCompile(`^\.[A-Za-z_][A-Za-z0-9_-]*(\.[A-Za-z0-9_-]+)*$`)

// ExpandCommandTemplate substitutes only dotted variable names and never
// evaluates a function, expression, or template appearing in a resolved value.
func ExpandCommandTemplate(value string, resolve func(string) (string, error)) (string, error) {
	var out strings.Builder
	for {
		prefix, rest, found := strings.Cut(value, "{{")
		out.WriteString(prefix)
		if !found {
			return out.String(), nil
		}
		field, suffix, closed := strings.Cut(rest, "}}")
		field = strings.TrimSpace(field)
		if !closed || !commandVariable.MatchString(field) {
			return "", fmt.Errorf("invalid template variable")
		}
		replacement, err := resolve(field[1:])
		if err != nil {
			return "", err
		}
		out.WriteString(replacement)
		value = suffix
	}
}

// CommandTransport dispatches a request and returns its matching response.
// Implementations must honor ctx and can be called concurrently.
type CommandTransport interface {
	Send(ctx context.Context, req CommandRequest) (CommandResponse, error)
}

// CommandTransportResolver resolves a command relay from named upstream configuration.
type CommandTransportResolver interface {
	CommandTransport(upstream string) (CommandTransport, error)
}

// CommandBackendResolver resolves a named command backend before execution.
type CommandBackendResolver interface {
	ResolveCommandBackend(CommandSpec) (CommandSpec, error)
}

type virtualToolNameKey struct{}

func WithVirtualToolName(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, virtualToolNameKey{}, name)
}

func VirtualToolName(ctx context.Context, fallback string) string {
	if name, ok := ctx.Value(virtualToolNameKey{}).(string); ok && name != "" {
		return name
	}
	return fallback
}

// CommandArtifactStore copies an artifact into the server's TFS and returns its address.
type CommandArtifactStore func(ctx context.Context, name string, source io.Reader) (string, error)

type commandArtifactStoreKey struct{}

func WithCommandArtifactStore(ctx context.Context, store CommandArtifactStore) context.Context {
	return context.WithValue(ctx, commandArtifactStoreKey{}, store)
}

func CommandArtifactStoreFromContext(ctx context.Context) CommandArtifactStore {
	store, _ := ctx.Value(commandArtifactStoreKey{}).(CommandArtifactStore)
	return store
}

type CommandRequest struct {
	JSONRPC string
	ID      string
	Method  string
	Name    string
	Params  CommandParams
}

type commandWireRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      string `json:"id"`
	Method  string `json:"method"`
	Params  struct {
		Name      string        `json:"name"`
		Arguments CommandParams `json:"arguments"`
	} `json:"params"`
}

func (r CommandRequest) MarshalJSON() ([]byte, error) {
	var wire commandWireRequest
	wire.JSONRPC, wire.ID, wire.Method = r.JSONRPC, r.ID, r.Method
	wire.Params.Name, wire.Params.Arguments = r.Name, r.Params
	return json.Marshal(wire)
}

func (r *CommandRequest) UnmarshalJSON(data []byte) error {
	var wire commandWireRequest
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	*r = CommandRequest{JSONRPC: wire.JSONRPC, ID: wire.ID, Method: wire.Method,
		Name: wire.Params.Name, Params: wire.Params.Arguments}
	return nil
}

type CommandParams struct {
	Shell       string               `json:"shell"`
	Command     string               `json:"command"`
	Args        []string             `json:"args"`
	StdinBase64 string               `json:"stdin_base64,omitempty"`
	Timeout     string               `json:"timeout"`
	Parse       string               `json:"parse"`
	Env         map[string]string    `json:"env,omitempty"`
	WorkingDir  string               `json:"working_dir,omitempty"`
	Output      CommandRequestOutput `json:"output"`
}

type CommandRequestOutput struct {
	Mode     string `json:"mode"`
	Stream   string `json:"stream,omitempty"`
	Path     string `json:"path,omitempty"`
	MaxBytes int64  `json:"max_bytes,omitempty"`
}

type CommandResponse struct {
	JSONRPC string         `json:"jsonrpc"`
	ID      string         `json:"id"`
	Result  *CommandResult `json:"result,omitempty"`
	Error   *CommandError  `json:"error,omitempty"`
}

type CommandResult struct {
	ExitCode  int              `json:"exit_code"`
	Stdout    json.RawMessage  `json:"stdout,omitempty"`
	Stderr    string           `json:"stderr,omitempty"`
	Truncated bool             `json:"truncated,omitempty"`
	Artifact  *CommandArtifact `json:"artifact,omitempty"`
}

func (r *CommandResult) UnmarshalJSON(data []byte) error {
	type fields CommandResult
	var wire struct {
		fields
		StructuredContent *fields `json:"structuredContent"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	if wire.StructuredContent != nil {
		wire.fields = *wire.StructuredContent
	}
	*r = CommandResult(wire.fields)
	return nil
}

type CommandArtifact struct {
	Stream     string `json:"stream,omitempty"`
	HostPath   string `json:"host_path,omitempty"`
	VMPath     string `json:"vm_path"`
	LineCount  int64  `json:"line_count"`
	SizeBytes  int64  `json:"size_bytes"`
	Truncated  bool   `json:"truncated"`
	NextCursor any    `json:"next_cursor,omitempty"`
}

type CommandError struct {
	Code    int              `json:"code"`
	Message string           `json:"message"`
	Data    CommandErrorData `json:"data"`
}

func (e *CommandError) Error() string {
	if e.Data.Detail != "" {
		return e.Message + ": " + e.Data.Detail
	}
	return e.Message
}

type CommandErrorData struct {
	ExitCode int    `json:"exit_code"`
	Stdout   string `json:"stdout"`
	Stderr   string `json:"stderr"`
	Reason   string `json:"reason"`
	Detail   string `json:"detail,omitempty"`
}

func (d *CommandErrorData) UnmarshalJSON(data []byte) error {
	if len(data) > 0 && data[0] == '"' {
		var detail string
		if err := json.Unmarshal(data, &detail); err != nil {
			return err
		}
		*d = CommandErrorData{ExitCode: -1, Detail: detail}
		return nil
	}
	type structuredData CommandErrorData
	return json.Unmarshal(data, (*structuredData)(d))
}
