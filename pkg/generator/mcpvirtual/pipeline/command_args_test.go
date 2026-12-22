package pipeline

import (
	"slices"
	"strings"
	"testing"
)

func TestRenderCommandArgs(t *testing.T) {
	for _, test := range []struct {
		name, template, value, want, errorContains string
	}{
		{name: "fixed filter", template: "severity>=ERROR", want: "severity>=ERROR"},
		{name: "enum filter", template: "severity>={{.severity}}", value: "ERROR", want: "severity>=ERROR"},
		{name: "attached flag", template: "--project={{.project}}", value: "my-proj", want: "--project=my-proj"},
		{name: "empty flag value", template: "--container={{.container}}", want: "--container="},
		{name: "literal query", template: "{{.filter}}", value: `textPayload:"two words" AND severity>=ERROR`, want: `textPayload:"two words" AND severity>=ERROR`},
		{name: "dash", template: "{{.value}}", value: "-evil", errorContains: "start with '-'"},
		{name: "dash in attached flag", template: "--project={{.project}}", value: "-evil", errorContains: "start with '-'"},
		{name: "dash with literal prefix", template: "pod/{{.name}}", value: "-evil", errorContains: "start with '-'"},
		{name: "newline", template: "{{.value}}", value: "one\ntwo", errorContains: "control characters"},
		{name: "null byte", template: "{{.value}}", value: "one\x00two", errorContains: "control characters"},
		{name: "byte limit", template: "{{.value}}", value: strings.Repeat("界", 1366), errorContains: "4096 bytes"},
		{name: "complete argument length", template: "--project={{.project}}", value: strings.Repeat("x", 4096), errorContains: "4096 bytes"},
		{name: "variable flag name", template: "--{{.name}}=example", value: "project", errorContains: "flag name must be static"},
	} {
		t.Run(test.name, func(t *testing.T) {
			args, err := RenderCommandArgs([]string{test.template}, func(string) (string, error) { return test.value, nil })
			if test.errorContains != "" {
				if err == nil || !strings.Contains(err.Error(), "spec.args[0]") || !strings.Contains(err.Error(), test.errorContains) {
					t.Fatalf("expected argument validation error containing %q, got %v", test.errorContains, err)
				}
			} else if err != nil || !slices.Equal(args, []string{test.want}) {
				t.Fatalf("got args %q, error %v; want %q", args, err, test.want)
			}
		})
	}
}

func TestRenderCommandArgsTotalLimit(t *testing.T) {
	template := "{{.value}}"
	resolve := func(string) (string, error) { return strings.Repeat("x", CommandArgMaxBytes), nil }
	if _, err := RenderCommandArgs([]string{template, template, template, template}, resolve); err != nil {
		t.Fatal(err)
	}
	if _, err := RenderCommandArgs([]string{template, template, template, template, "x"}, resolve); err == nil || !strings.Contains(err.Error(), "spec.args[4]: total argument length exceeds 16384 bytes") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestCommandRejectsDynamicSubcommandAndShell(t *testing.T) {
	for _, spec := range []CommandSpec{
		{Command: "kubectl", Args: []string{"--namespace=platdev", "{{.input.action}}", "pods"}},
		{Command: "gcloud", Args: []string{"logging", "{{.input.action}}", "severity>=ERROR"}},
		{Command: "gcloud", Args: []string{"alpha", "bq", "{{.input.action}}", "SELECT 1"}},
		{Command: "kubectl", Args: []string{"exec", "pod/diagnostics", "--", "{{.input.executable}}"}},
		{Command: "kubectl", Args: []string{"exec", "pod/diagnostics", "--", "sh", "-c", "{{.input.value}}"}},
		{Command: "sh", Args: []string{"-c", "{{.input.value}}"}},
	} {
		if _, _, err := spec.Normalize(); err == nil {
			t.Errorf("unexpectedly accepted %s %q", spec.Command, spec.Args)
		}
	}
}
