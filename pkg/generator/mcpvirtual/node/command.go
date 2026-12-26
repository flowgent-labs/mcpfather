package node

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/flowgent-labs/mcpfather/pkg/generator/mcpvirtual/pipeline"
)

func CommandNode(ctx context.Context, step *pipeline.StepConfig, rctx pipeline.StepContext, transport pipeline.CommandTransport) (any, error) {
	spec, timeout, err := step.Spec.Command.Normalize()
	if err != nil {
		return nil, err
	}
	var stdin string
	if spec.StdinBase64 != "" {
		stdin, err = pipeline.ExpandCommandTemplate(spec.StdinBase64, func(name string) (string, error) {
			value, err := rctx.ResolvePath("$" + name)
			if err != nil {
				return "", err
			}
			encoded, ok := value.(string)
			if !ok || len(encoded) > pipeline.CommandStdinMaxEncodedBytes {
				return "", errors.New("expected a bounded Base64 string")
			}
			return encoded, nil
		})
		if err != nil {
			return nil, fmt.Errorf("spec.stdin_base64: %w", err)
		}
	}
	data, err := decodeCommandStdin(stdin)
	if err != nil {
		return nil, fmt.Errorf("spec.stdin_base64: %w", err)
	}
	id := rand.Text()
	args, err := pipeline.RenderCommandArgs(spec.Args, func(name string) (string, error) {
		if name == "request_id" {
			return id, nil
		}
		value, err := rctx.ResolvePath("$" + name)
		if err != nil {
			return "", err
		}
		switch value := value.(type) {
		case string:
			return value, nil
		case bool, int, int64, float64, json.Number:
			return fmt.Sprint(value), nil
		default:
			return "", fmt.Errorf("template variable %q must be a string, boolean or number", name)
		}
	})
	if err != nil {
		return nil, err
	}

	if err := spec.Authorize(args); err != nil {
		return nil, newCommandError("permission_denied", -1, "", "", err)
	}

	var path, localName string
	if spec.Output.Mode == "file" {
		if spec.Output.Path != "" {
			path, err = spec.Output.RenderPath(id)
			if err != nil {
				return nil, err
			}
			localName = path
		}
		if spec.Output.Filename != "" {
			localName, err = spec.Output.RenderFilename(ctx, id, time.Now())
			if err != nil {
				return nil, err
			}
		}
	}

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if spec.RelayName() != "" {
		return runCommandRPC(ctx, transport, spec, args, stdin, id, path, localName)
	}
	return runCommandDirect(ctx, spec, args, data, localName)
}

func decodeCommandStdin(encoded string) ([]byte, error) {
	if len(encoded) > pipeline.CommandStdinMaxEncodedBytes || strings.ContainsAny(encoded, "\r\n") {
		return nil, errors.New("expected single-line Base64 encoding no more than 64 KiB of data")
	}
	data, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil || len(data) > pipeline.CommandStdinMaxBytes {
		return nil, errors.New("invalid Base64 or decoded stdin exceeds 64 KiB")
	}
	return data, nil
}

func runCommandDirect(ctx context.Context, spec pipeline.CommandSpec, args []string, stdin []byte, path string) (any, error) {
	var store pipeline.CommandArtifactStore
	if spec.DirectTFS && spec.Output.Mode == "file" && spec.Output.Workdir == "" {
		store = pipeline.CommandArtifactStoreFromContext(ctx)
		if store == nil {
			return nil, newCommandError("output", -1, "", "", errors.New("file output requires server.tfs.enabled"))
		}
		dir, err := os.MkdirTemp("", "mcpfather-command-*")
		if err != nil {
			return nil, newCommandError("output", -1, "", "", err)
		}
		defer os.RemoveAll(dir)
		spec.Output.Workdir = dir
		if path == "" {
			path = "output.log"
		}
	}
	cmd := exec.CommandContext(ctx, spec.Command, args...)
	if len(stdin) > 0 {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	cmd.Dir = spec.WorkingDir
	if len(spec.Env) > 0 {
		cmd.Env = cmd.Environ()
		for name, value := range spec.Env {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
	}
	// Bound the wait for inherited stdout and stderr pipes after process exit.
	cmd.WaitDelay = time.Second

	var stdout, stderr bytes.Buffer
	output := &commandOutputWriter{writer: &stdout, remaining: pipeline.CommandInlineMaxBytes}
	cmd.Stdout = output
	cmd.Stderr = &commandOutputWriter{writer: &stderr, remaining: pipeline.CommandInlineMaxBytes}

	var dest *commandFile
	if path != "" {
		var err error
		dest, err = openCommandFile(spec.Output.Workdir, path)
		if err != nil {
			return nil, newCommandError("output", -1, "", "", err)
		}
		defer dest.cleanup()
		output.writer, output.remaining = dest.file, spec.Output.MaxBytes
	}

	err := cmd.Run()
	exitCode := -1
	if cmd.ProcessState != nil {
		exitCode = cmd.ProcessState.ExitCode()
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, newCommandError("spawn", exitCode, stdout.String(), stderr.String(), ctx.Err())
		}
		if errors.Is(err, exec.ErrWaitDelay) {
			return nil, newCommandError("timeout", exitCode, stdout.String(), stderr.String(), err)
		}
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitCode < 0 {
			return nil, newCommandError("spawn", exitCode, stdout.String(), stderr.String(), err)
		}
	}
	if output.err != nil {
		return nil, newCommandError("output", exitCode, stdout.String(), stderr.String(), output.err)
	}
	if dest != nil {
		if err := dest.file.Close(); err != nil {
			return nil, newCommandError("output", exitCode, "", stderr.String(), err)
		}
		if store != nil {
			if exitCode != 0 || output.truncated {
				return nil, newCommandError("output", exitCode, "", stderr.String(), errors.New("command failed or exceeded its output limit"))
			}
			location, size, err := copyCommandArtifactToTFS(ctx, dest.path, filepath.Base(path), spec.Output.MaxBytes, store)
			if err != nil {
				return nil, newCommandError("output", exitCode, "", stderr.String(), err)
			}
			return commandArtifactResult(exitCode, "url", location, output.lineCount(), size, false, nil), nil
		}
		dest.keep = true
		return commandArtifactResult(exitCode, "local_path", dest.path, output.lineCount(), output.size, output.truncated, nil), nil
	}
	return inlineCommandResult(exitCode, stdout.Bytes(), stderr.String(), spec.Parse, output.truncated), nil
}

func runCommandRPC(ctx context.Context, transport pipeline.CommandTransport, spec pipeline.CommandSpec, args []string, stdin, id, relayPath, localName string) (any, error) {
	if transport == nil {
		return nil, newCommandError("transport", -1, "", "", errors.New("no command transport for the configured relay"))
	}
	var store pipeline.CommandArtifactStore
	fileOperation := "move"
	if spec.Output.Mode == "file" && spec.Output.Workdir == "" {
		store = pipeline.CommandArtifactStoreFromContext(ctx)
		if store == nil {
			return nil, newCommandError("output", -1, "", "", errors.New("file output without a workdir requires server.tfs.enabled"))
		}
		fileOperation = "copy"
	}
	params := pipeline.CommandParams{
		Shell: spec.Shell, Command: spec.Command, Args: args, StdinBase64: stdin, Timeout: spec.Timeout, Parse: spec.Parse,
		Env: maps.Clone(spec.Env), WorkingDir: spec.WorkingDir, Output: pipeline.CommandRequestOutput{Mode: spec.Output.Mode},
	}
	if spec.Output.Mode == "file" {
		params.Output.Path, params.Output.MaxBytes = relayPath, spec.Output.MaxBytes
		params.Output.Stream = spec.Output.Stream
	}
	namespace, hops := spec.RouteNamespace, spec.Via
	if namespace == "" {
		namespace = pipeline.DefaultCommandBackend
		if spec.Transport != "" && spec.Upstream != "" && spec.Upstream != pipeline.CommandLocalRoute {
			hops = append(slices.Clone(hops), spec.Upstream)
		}
	}
	name := pipeline.NamespaceSeparatorFromContext(ctx).Route(hops, namespace, pipeline.VirtualToolName(ctx, spec.Command))
	resp, err := transport.Send(ctx, pipeline.CommandRequest{
		JSONRPC: "2.0", ID: id, Method: pipeline.CommandMethod, Name: name, Params: params,
	})
	if ctx.Err() != nil {
		return nil, newCommandError("transport", -1, "", "", ctx.Err())
	}
	if err != nil {
		return nil, newCommandError("transport", -1, "", "", err)
	}
	if resp.JSONRPC != "2.0" || resp.ID != id || (resp.Result == nil) == (resp.Error == nil) {
		return nil, newCommandError("protocol", -1, "", "", errors.New("invalid or mismatched JSON-RPC command response"))
	}
	if resp.Error != nil {
		rpcErr := *resp.Error
		rpcErr.Data.Stdout = limitCommandText(rpcErr.Data.Stdout)
		rpcErr.Data.Stderr = limitCommandText(rpcErr.Data.Stderr)
		rpcErr.Data.Detail = limitCommandText(rpcErr.Data.Detail)
		if rpcErr.Code == -32602 && rpcErr.Data.Reason == "" {
			rpcErr.Data.Reason = "invalid_params"
			rpcErr.Data.ExitCode = -1
		}
		return nil, &rpcErr
	}

	result := resp.Result
	stderr := limitCommandText(result.Stderr)
	var stdout string
	if len(result.Stdout) != 0 {
		if err := json.Unmarshal(result.Stdout, &stdout); err != nil {
			stdout = string(result.Stdout)
		}
	}
	if spec.Output.Mode != "file" {
		return inlineCommandResult(result.ExitCode, []byte(limitCommandText(stdout)), stderr, spec.Parse,
			result.Truncated || len(stdout) > pipeline.CommandInlineMaxBytes), nil
	}

	if result.Artifact == nil {
		return nil, newCommandError(fileOperation, result.ExitCode, limitCommandText(stdout), stderr, errors.New("relay returned no artifact"))
	}
	artifact := result.Artifact
	if spec.Output.Stream == "stdout" {
		switch {
		case result.ExitCode != 0:
			return nil, newCommandError("execution_failed", result.ExitCode, "", stderr, errors.New("command failed; no download was published"))
		case artifact.Truncated:
			return nil, newCommandError("output", result.ExitCode, "", stderr, errors.New("command output exceeded the download size limit"))
		case artifact.Stream != "stdout":
			return nil, newCommandError("protocol", result.ExitCode, "", stderr, errors.New("relay did not confirm stdout-only file output; update Relay Server"))
		}
	}
	if store != nil {
		if localName == "" {
			localName = filepath.Base(artifact.VMPath)
		}
		maxBytes := spec.Output.MaxBytes
		if maxBytes == 0 {
			maxBytes = pipeline.CommandFileMaxBytes
		}
		location, size, err := copyCommandArtifactToTFS(ctx, artifact.VMPath, path.Base(localName), maxBytes, store)
		if err != nil {
			return nil, newCommandError(fileOperation, result.ExitCode, limitCommandText(stdout), stderr, err)
		}
		return commandArtifactResult(result.ExitCode, "url", location, artifact.LineCount, size, artifact.Truncated, artifact.NextCursor), nil
	}
	localPath, err := moveCommandArtifact(ctx, artifact.VMPath, spec.Output, localName)
	if err != nil {
		return nil, newCommandError(fileOperation, result.ExitCode, limitCommandText(stdout), stderr, err)
	}
	data, err := readCommandArtifact(localPath, spec.Output.MaxBytes)
	if err != nil {
		return nil, newCommandError("output", result.ExitCode, "", stderr, err)
	}
	value := commandArtifactResult(result.ExitCode, "local_path", localPath, artifact.LineCount, int64(len(data)), artifact.Truncated, artifact.NextCursor)
	value["stdout"] = parseCommandOutput(data, spec.Parse)
	return value, nil
}

func inlineCommandResult(exitCode int, stdout []byte, stderr, parse string, truncated bool) map[string]any {
	result := map[string]any{"exit_code": exitCode, "stdout": parseCommandOutput(stdout, parse), "stderr": stderr}
	if truncated {
		result["truncated"] = true
	}
	return result
}

func parseCommandOutput(data []byte, parse string) any {
	if parse == "json" {
		var value any
		if json.Unmarshal(data, &value) == nil {
			return value
		}
	}
	// Preserve process output when it is incomplete or the command emits diagnostics.
	return string(data)
}

func commandArtifactResult(exitCode int, locationKey, location string, lines, size int64, truncated bool, cursor any) map[string]any {
	artifact := map[string]any{
		locationKey:  location,
		"line_count": lines,
		"size_bytes": size,
		"truncated":  truncated,
	}
	if cursor != nil && cursor != "" {
		artifact["next_cursor"] = cursor
	}
	return map[string]any{"exit_code": exitCode, "artifact": artifact}
}

func limitCommandText(s string) string {
	return s[:min(len(s), pipeline.CommandInlineMaxBytes)]
}

func newCommandError(reason string, exitCode int, stdout, stderr string, err error) *pipeline.CommandError {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		reason = "timeout"
	case errors.Is(err, context.Canceled):
		reason = "canceled"
	case reason != "move" && errors.Is(err, os.ErrPermission):
		reason = "permission_denied"
	}
	return &pipeline.CommandError{
		Code: -32000, Message: fmt.Sprintf("command %s: %v", reason, err),
		Data: pipeline.CommandErrorData{ExitCode: exitCode, Stdout: stdout, Stderr: stderr, Reason: reason},
	}
}
