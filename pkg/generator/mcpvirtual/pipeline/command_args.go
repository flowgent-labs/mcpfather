package pipeline

import (
	"fmt"
	"path"
	"regexp"
	"strings"
	"unicode/utf8"
)

const (
	CommandArgMaxBytes  = 4096
	commandArgsMaxBytes = 16 * 1024
)

var commandFlagName = regexp.MustCompile(`^--?[A-Za-z0-9][A-Za-z0-9_.-]*$`)

func commandExecutableName(command string) string {
	return strings.TrimSuffix(strings.ToLower(path.Base(strings.ReplaceAll(command, `\`, "/"))), ".exe")
}

func commandShellExecutable(command string) bool {
	switch commandExecutableName(command) {
	case "sh", "bash", "dash", "ash", "zsh", "ksh", "fish", "csh", "tcsh", "cmd", "powershell", "pwsh":
		return true
	}
	return false
}

func validateCommandArg(arg string) error {
	if len(arg) > CommandArgMaxBytes {
		return fmt.Errorf("exceeds %d bytes", CommandArgMaxBytes)
	}
	if !utf8.ValidString(arg) || strings.IndexFunc(arg, func(char rune) bool { return char < 0x20 }) >= 0 {
		return fmt.Errorf("must be valid UTF-8 without control characters (U+0000–U+001F)")
	}
	return nil
}

func validateCommandValue(value string) error {
	if strings.HasPrefix(value, "-") {
		return fmt.Errorf("value must not start with '-'")
	}
	return validateCommandArg(value)
}

func validateCommandSubcommands(command string, args []string) error {
	name := commandExecutableName(command)
	switch name {
	case "kubectl", "gcloud", "egctl":
	default:
		return nil
	}
	var subcommand string
	words := 1
	for index, arg := range args {
		if arg == "--" {
			if words != 0 && index+1 < len(args) {
				return fmt.Errorf("spec.args[%d]: place '--' after the static subcommand", index)
			}
			if name == "kubectl" && (subcommand == "exec" || subcommand == "debug") && index+1 < len(args) {
				child := args[index+1]
				if strings.Contains(child, "{{") || commandShellExecutable(child) {
					return fmt.Errorf("spec.args[%d]: remote executable must be static and must not be a shell", index+1)
				}
			}
			return nil
		}
		if words == 0 {
			continue
		}
		if strings.HasPrefix(arg, "-") {
			if !strings.Contains(arg, "=") && arg != "--help" && arg != "-h" && arg != "--version" {
				return fmt.Errorf("spec.args[%d]: use flag=value or move the switch after the subcommand", index)
			}
			continue
		}
		if strings.Contains(arg, "{{") {
			return fmt.Errorf("spec.args[%d]: subcommand must be static", index)
		}
		if subcommand == "" {
			subcommand = arg
			switch name + " " + subcommand {
			case "gcloud alpha", "gcloud compute", "gcloud container", "egctl config":
				words = 3
			case "gcloud logging", "gcloud projects", "gcloud storage":
				words = 2
			}
		}
		words--
	}
	return nil
}

func RenderCommandArgs(templates []string, resolve func(string) (string, error)) ([]string, error) {
	args := make([]string, 0, len(templates))
	total := 0
	afterDelimiter := false
	for index, template := range templates {
		arg, err := renderCommandArg(template, resolve, afterDelimiter)
		if err != nil {
			return nil, fmt.Errorf("spec.args[%d]: %w", index, err)
		}
		total += len(arg)
		if total > commandArgsMaxBytes {
			return nil, fmt.Errorf("spec.args[%d]: total argument length exceeds %d bytes", index, commandArgsMaxBytes)
		}
		args = append(args, arg)
		afterDelimiter = afterDelimiter || template == "--"
	}
	return args, nil
}

func renderCommandArg(template string, resolve func(string) (string, error), afterDelimiter bool) (string, error) {
	if err := validateCommandArg(template); err != nil {
		return "", err
	}
	if !afterDelimiter && template == "--" {
		return template, nil
	}
	if template == "-" {
		return template, nil
	}
	if !strings.Contains(template, "{{") && !strings.HasPrefix(template, "-") {
		return template, nil
	}
	flagPrefix, value := "", template
	if strings.HasPrefix(template, "-") && !afterDelimiter {
		flag, suffix, attached := strings.Cut(template, "=")
		if !commandFlagName.MatchString(flag) {
			return "", fmt.Errorf("flag name must be static and valid")
		}
		if !attached {
			return template, nil
		}
		flagPrefix, value = flag+"=", suffix
	}
	rendered, err := ExpandCommandTemplate(value, func(name string) (string, error) {
		resolved, err := resolve(name)
		if err != nil {
			return "", err
		}
		if err := validateCommandValue(resolved); err != nil {
			return "", fmt.Errorf("template variable %q: %w", name, err)
		}
		return resolved, nil
	})
	if err != nil {
		return "", err
	}
	if err := validateCommandValue(rendered); err != nil {
		return "", err
	}
	arg := flagPrefix + rendered
	return arg, validateCommandArg(arg)
}
