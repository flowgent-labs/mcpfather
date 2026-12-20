package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/flowgent-labs/mcpfather/pkg/generator/mcpvirtual/pipeline"
)

type testCommandTransport func(context.Context, pipeline.CommandRequest) (pipeline.CommandResponse, error)

func (f testCommandTransport) Send(ctx context.Context, req pipeline.CommandRequest) (pipeline.CommandResponse, error) {
	return f(ctx, req)
}

func directCommandFixture(t *testing.T, action string) pipeline.CommandSpec {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return pipeline.CommandSpec{
		Command: executable, Args: []string{"-test.run=^TestCommandProcessFixture$", "--"},
		Env: map[string]string{"MCPFATHER_COMMAND_TEST_ACTION": action},
	}
}

func TestCommandProcessFixture(t *testing.T) {
	switch os.Getenv("MCPFATHER_COMMAND_TEST_ACTION") {
	case "inline":
		cwd, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"args": os.Args[3:], "cwd": filepath.Base(cwd)})
		fmt.Fprint(os.Stderr, "diagnostic")
		os.Exit(7)
	case "file":
		fmt.Fprint(os.Stdout, "one\ntwo\nthree")
		os.Exit(0)
	case "large":
		fmt.Fprint(os.Stdout, strings.Repeat("x", pipeline.CommandInlineMaxBytes+256))
		os.Exit(0)
	case "sleep":
		time.Sleep(10 * time.Second)
		os.Exit(0)
	}
}

func executeCommand(t *testing.T, spec pipeline.CommandSpec, input map[string]any, transport pipeline.CommandTransport) (map[string]any, error) {
	t.Helper()
	step := pipeline.StepConfig{Kind: "command", Spec: pipeline.StepSpec{Command: &spec}}
	result, err := CommandNode(t.Context(), &step, newMockCtx(input), transport)
	if err != nil {
		return nil, err
	}
	return result.(map[string]any), nil
}

func TestCommandDirectInline(t *testing.T) {
	const argument = "value with spaces; $HOME {{.ignored}}"
	spec := directCommandFixture(t, "inline")
	spec.Args = append(spec.Args, "before={{.value}}", "end")
	spec.WorkingDir = t.TempDir()
	spec.Parse = "json"
	result, err := executeCommand(t, spec, map[string]any{"value": argument}, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"exit_code": 7, "stderr": "diagnostic",
		"stdout": map[string]any{"args": []any{"before=" + argument, "end"}, "cwd": filepath.Base(spec.WorkingDir)},
	}
	if !reflect.DeepEqual(result, want) {
		t.Fatalf("got %#v, want %#v", result, want)
	}
}

func TestCommandDirectFile(t *testing.T) {
	spec := directCommandFixture(t, "file")
	spec.Output = pipeline.CommandOutput{Mode: "file", Workdir: t.TempDir(), Path: "artifacts/result.txt", MaxBytes: 7}
	result, err := executeCommand(t, spec, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(spec.Output.Workdir, "artifacts", "result.txt")
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "one\ntwo" {
		t.Fatalf("file = %q, %v", data, err)
	}
	want := commandArtifactResult(0, "local_path", path, 2, 7, true, "")
	if !reflect.DeepEqual(result, want) {
		t.Fatalf("got %#v, want %#v", result, want)
	}
	_, err = executeCommand(t, spec, nil, nil)
	assertCommandError(t, err, "output", -1)
	if data, err = os.ReadFile(path); err != nil || string(data) != "one\ntwo" {
		t.Fatalf("existing file = %q, %v", data, err)
	}
}

func TestCommandJSONRPCInline(t *testing.T) {
	transport := testCommandTransport(func(ctx context.Context, req pipeline.CommandRequest) (pipeline.CommandResponse, error) {
		want := pipeline.CommandParams{
			Shell: "powershell", Command: "sample", Args: []string{"--size=12"}, Timeout: "60s",
			Parse: "json", Env: map[string]string{"MODE": "test"}, WorkingDir: "relay",
			Output: pipeline.CommandRequestOutput{Mode: "inline"},
		}
		if req.ID == "" || req.Method != "vtools/cmd/exec" || req.JSONRPC != "2.0" || !reflect.DeepEqual(req.Params, want) {
			t.Fatalf("unexpected request: %#v", req)
		}
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("request has no deadline")
		}
		return pipeline.CommandResponse{JSONRPC: "2.0", ID: req.ID, Result: &pipeline.CommandResult{
			ExitCode: 3, Stdout: json.RawMessage(`"{\"ok\":true}"`), Stderr: "warning",
		}}, nil
	})
	spec := pipeline.CommandSpec{
		Mode: "jsonrpc2", Shell: "powershell", Command: "sample", Parse: "json",
		Args: []string{"--size={{.input.size}}"}, Env: map[string]string{"MODE": "test"}, WorkingDir: "relay",
	}
	result, err := executeCommand(t, spec, map[string]any{"size": 12}, transport)
	want := map[string]any{"exit_code": 3, "stdout": map[string]any{"ok": true}, "stderr": "warning"}
	if err != nil || !reflect.DeepEqual(result, want) {
		t.Fatalf("got %#v, %v, want %#v", result, err, want)
	}
}

func TestCommandJSONRPCFileMove(t *testing.T) {
	const body = "{\"total\":42}\n"
	source := filepath.Join(t.TempDir(), "relay.json")
	if err := os.WriteFile(source, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	spec := pipeline.CommandSpec{
		Mode: "jsonrpc2", Command: "sample", Parse: "json",
		Output: pipeline.CommandOutput{Mode: "file", Workdir: t.TempDir(), Path: "logs/{{.request_id}}.json"},
	}
	var localPath string
	transport := testCommandTransport(func(_ context.Context, req pipeline.CommandRequest) (pipeline.CommandResponse, error) {
		if req.Params.Output.Path != "logs/"+req.ID+".json" || req.Params.Output.MaxBytes != 128<<20 ||
			req.Params.Shell != "bash" || req.Params.Timeout != "60s" {
			t.Fatalf("unexpected parameters: %#v", req.Params)
		}
		localPath = filepath.Join(spec.Output.Workdir, filepath.FromSlash(req.Params.Output.Path))
		return pipeline.CommandResponse{JSONRPC: "2.0", ID: req.ID, Result: &pipeline.CommandResult{
			Artifact: &pipeline.CommandArtifact{HostPath: "relay-host-only", VMPath: source, LineCount: 1,
				SizeBytes: int64(len(body)), Truncated: true, NextCursor: "cursor"},
		}}, nil
	})
	result, err := executeCommand(t, spec, nil, transport)
	want := commandArtifactResult(0, "local_path", localPath, 1, int64(len(body)), true, "cursor")
	want["stdout"] = map[string]any{"total": float64(42)}
	if err != nil || !reflect.DeepEqual(result, want) {
		t.Fatalf("got %#v, %v, want %#v", result, err, want)
	}
	if _, err := os.Stat(source); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("relay file still exists: %v", err)
	}
	if data, err := os.ReadFile(localPath); err != nil || string(data) != body {
		t.Fatalf("local file = %q, %v", data, err)
	}
}

func TestCommandJSONRPCFileRequiresTFS(t *testing.T) {
	spec := pipeline.CommandSpec{Mode: "jsonrpc2", Command: "sample",
		Output: pipeline.CommandOutput{Mode: "file", Path: "target.log"}}
	transport := testCommandTransport(func(context.Context, pipeline.CommandRequest) (pipeline.CommandResponse, error) {
		t.Fatal("command reached the relay with no artifact store")
		return pipeline.CommandResponse{}, nil
	})
	_, err := executeCommand(t, spec, nil, transport)
	assertCommandError(t, err, "output", -1)
}

func TestCommandJSONRPCFileMoveFails(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "source.log")
	target := filepath.Join(dir, "target.log")
	for _, path := range []string{source, target} {
		if err := os.WriteFile(path, []byte(filepath.Base(path)), 0600); err != nil {
			t.Fatal(err)
		}
	}
	spec := pipeline.CommandSpec{Mode: "jsonrpc2", Command: "sample",
		Output: pipeline.CommandOutput{Mode: "file", Workdir: dir, Path: "target.log"}}
	transport := testCommandTransport(func(_ context.Context, req pipeline.CommandRequest) (pipeline.CommandResponse, error) {
		return pipeline.CommandResponse{JSONRPC: "2.0", ID: req.ID, Result: &pipeline.CommandResult{
			ExitCode: 9, Stderr: "relay warning", Artifact: &pipeline.CommandArtifact{VMPath: source},
		}}, nil
	})
	result, err := executeCommand(t, spec, nil, transport)
	got := assertCommandError(t, err, "move", 9)
	if result != nil || got.Data.Stderr != "relay warning" {
		t.Fatalf("result = %#v, error data = %#v", result, got.Data)
	}
	for _, path := range []string{source, target} {
		if data, err := os.ReadFile(path); err != nil || string(data) != filepath.Base(path) {
			t.Fatalf("file %s: %q, %v", path, data, err)
		}
	}
}

func TestCommandLimitsAndErrors(t *testing.T) {
	t.Run("inline limit", func(t *testing.T) {
		result, err := executeCommand(t, directCommandFixture(t, "large"), nil, nil)
		if err != nil || result["truncated"] != true || len(result["stdout"].(string)) != pipeline.CommandInlineMaxBytes {
			t.Fatalf("inline limit: %v", err)
		}
	})
	t.Run("timeout removes file", func(t *testing.T) {
		spec := directCommandFixture(t, "sleep")
		spec.Timeout = "150ms"
		spec.Output = pipeline.CommandOutput{Mode: "file", Workdir: t.TempDir(), Path: "out.txt"}
		_, err := executeCommand(t, spec, nil, nil)
		var got *pipeline.CommandError
		if !errors.As(err, &got) || got.Data.Reason != "timeout" {
			t.Fatalf("error = %v, want command timeout", err)
		}
		if _, err := os.Stat(filepath.Join(spec.Output.Workdir, spec.Output.Path)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unexpected output file: %v", err)
		}
	})
	t.Run("spawn fails", func(t *testing.T) {
		_, err := executeCommand(t, pipeline.CommandSpec{Command: filepath.Join(t.TempDir(), "missing")}, nil, nil)
		assertCommandError(t, err, "spawn", -1)
	})
	t.Run("mismatched ID", func(t *testing.T) {
		transport := testCommandTransport(func(_ context.Context, req pipeline.CommandRequest) (pipeline.CommandResponse, error) {
			return pipeline.CommandResponse{JSONRPC: "2.0", ID: req.ID + "different", Result: &pipeline.CommandResult{}}, nil
		})
		_, err := executeCommand(t, pipeline.CommandSpec{Mode: "jsonrpc2", Command: "sample"}, nil, transport)
		assertCommandError(t, err, "protocol", -1)
	})
	t.Run("relay error data", func(t *testing.T) {
		want := &pipeline.CommandError{Code: -32001, Message: "permission denied", Data: pipeline.CommandErrorData{
			ExitCode: -1, Stdout: "partial stdout", Stderr: "relay diagnostic", Reason: "permission_denied",
		}}
		transport := testCommandTransport(func(_ context.Context, req pipeline.CommandRequest) (pipeline.CommandResponse, error) {
			return pipeline.CommandResponse{JSONRPC: "2.0", ID: req.ID, Error: want}, nil
		})
		_, err := executeCommand(t, pipeline.CommandSpec{Mode: "jsonrpc2", Command: "sample"}, nil, transport)
		got := assertCommandError(t, err, "permission_denied", -1)
		if *got != *want {
			t.Fatalf("error = %#v, want %#v", got, want)
		}
	})
}

func assertCommandError(t *testing.T, err error, reason string, exitCode int) *pipeline.CommandError {
	t.Helper()
	var got *pipeline.CommandError
	if !errors.As(err, &got) || got.Data.Reason != reason || got.Data.ExitCode != exitCode {
		t.Fatalf("error = %v, want reason %q and exit code %d", err, reason, exitCode)
	}
	return got
}
