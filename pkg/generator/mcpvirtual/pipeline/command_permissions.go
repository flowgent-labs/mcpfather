package pipeline

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/flowgent-labs/mcpfather/pkg/generator/mcpvirtual/permission"
)

// CommandPolicy applies configured permissions to the rendered invocation.
type CommandPolicy struct {
	Rules        *permission.Policy
	RequireAllow bool
}

func (s CommandSpec) Authorize(args []string) error {
	if s.Permissions == nil {
		return nil
	}
	policy := s.Permissions.Rules
	shell := map[string]string{"bash": "Bash", "powershell": "PowerShell", "cmd": "WinDOS"}[s.Shell]
	input := permission.Input{Tool: shell, Argv: append([]string{s.Command}, args...)}
	decision := policy.Check(input)
	executable := filepath.Base(s.Command)
	if executable != s.Command {
		input.Argv[0] = executable
		if refusal := policy.Check(input); refusal >= permission.Ask {
			decision = refusal
		}
	}
	if decision >= permission.Ask || decision != permission.Allow && s.Permissions.RequireAllow {
		return fmt.Errorf("command %q is outside backend %q permissions", executable, s.Backend)
	}
	for name := range s.Env {
		if !policy.AllowsEnv(name) {
			return fmt.Errorf("environment variable %q is outside backend %q permissions", name, s.Backend)
		}
	}
	// The Relay host checks file operands against its own working directory.
	if s.RelayName() != "" {
		return nil
	}
	switch strings.ToLower(strings.TrimSuffix(executable, ".exe")) {
	case "cat", "head", "tail", "ls", "get-content", "get-childitem":
		directory, err := filepath.Abs(s.WorkingDir)
		if err != nil {
			return fmt.Errorf("resolve command working directory: %w", err)
		}
		home, _ := os.UserHomeDir()
		input := permission.Input{Tool: "Read", Directory: directory, Home: home}
		options := true
		for _, arg := range args {
			if options && arg == "--" {
				options = false
				continue
			}
			if arg == "-" || options && strings.HasPrefix(arg, "-") {
				continue
			}
			input.Path = arg
			if policy.Check(input) >= permission.Ask {
				return fmt.Errorf("file operand refused by backend %q permissions", s.Backend)
			}
		}
	}
	return nil
}
