// Package permission implements the permission rules used by MCP Relay.
package permission

import (
	"fmt"
	"net/url"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"unicode"
)

// Config is the settings-style policy. Ask rules require approval, which
// an unattended Relay treats as a refusal.
type Config struct {
	PrefixEnvs []string `json:"prefix_envs"`
	Allow      []string `json:"allow"`
	Deny       []string `json:"deny"`
	Ask        []string `json:"ask,omitempty"`
}

type Decision uint8

const (
	Unmatched Decision = iota
	Allow
	Ask
	Deny
)

// Input describes a tool invocation using structured data. Shell
// inputs contain the executable followed by its literal argv.
type Input struct {
	Tool        string
	Argv        []string
	Path        string
	Directory   string
	SettingsDir string
	Home        string
	URL         string
	Parameters  map[string]string
}

type Policy struct {
	rules []permissionRule
	envs  []string
}

type permissionRule struct {
	tool     *regexp.Regexp
	decision Decision
	match    func(Input) bool
	path     *permissionPath
}

var (
	permissionName = regexp.MustCompile(`^[A-Za-z0-9_*-]+$`)
	envName        = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	mcpWildcard    = regexp.MustCompile(`^mcp__[A-Za-z0-9_-]+__\*$`)
	domainPattern  = regexp.MustCompile(`^[A-Za-z0-9*][A-Za-z0-9.*-]*$`)
)

func Compile(config Config) (*Policy, error) {
	policy := &Policy{envs: slices.Clone(config.PrefixEnvs)}
	for _, prefix := range policy.envs {
		if !envName.MatchString(strings.TrimSuffix(prefix, "*")) {
			return nil, fmt.Errorf("invalid prefix_envs entry %q", prefix)
		}
	}
	for _, list := range []struct {
		name     string
		decision Decision
		entries  []string
	}{{"deny", Deny, config.Deny}, {"ask", Ask, config.Ask}, {"allow", Allow, config.Allow}} {
		for index, entry := range list.entries {
			rule, err := compilePermission(entry, list.decision)
			if err != nil {
				return nil, fmt.Errorf("%s[%d] %q: %w", list.name, index, entry, err)
			}
			policy.rules = append(policy.rules, rule)
		}
	}
	return policy, nil
}

// AllowsEnv matches names ending in _ or * as prefixes and other names exactly.
func (p *Policy) AllowsEnv(name string) bool {
	if !envName.MatchString(name) || strings.HasPrefix(strings.ToUpper(name), "MCP_RELAY_") {
		return false
	}
	for _, entry := range p.envs {
		if runtime.GOOS == "windows" {
			entry, name = strings.ToUpper(entry), strings.ToUpper(name)
		}
		if strings.HasSuffix(entry, "_") || strings.HasSuffix(entry, "*") {
			if strings.HasPrefix(name, strings.TrimSuffix(entry, "*")) {
				return true
			}
		} else if name == entry {
			return true
		}
	}
	return false
}

// Check evaluates deny, ask, and allow in that order. File requests check
// both the supplied path and its resolved target.
func (p *Policy) Check(input Input) Decision {
	switch input.Tool {
	case "Read", "Edit", "Write", "NotebookEdit", "Grep", "Glob", "Cd":
		return p.checkFile(input)
	case "Bash", "PowerShell", "WinDOS", "Monitor":
		if len(input.Argv) == 0 || input.Argv[0] == "" ||
			slices.ContainsFunc(input.Argv, func(arg string) bool { return strings.ContainsRune(arg, 0) }) {
			return Deny
		}
	case "WebFetch":
		if webHost(input.URL) == "" {
			return Deny
		}
	}
	return p.check(input)
}

func (p *Policy) check(input Input, targets ...fileTarget) Decision {
	decision := Unmatched
	type group struct {
		tool     string
		decision Decision
	}
	type pathMatches struct {
		relative, fixed bool
	}
	var paths [2]map[group]pathMatches
	for _, rule := range p.rules {
		if !rule.matchesTool(input.Tool) {
			continue
		}
		if rule.path == nil {
			if rule.match == nil || rule.match(input) {
				decision = max(decision, rule.decision)
			}
			continue
		}
		allow := len(targets) != 0
		for index, target := range targets {
			matched, directory := rule.path.match(target.input, target.name)
			if rule.decision == Allow {
				allow = allow && matched
				continue
			}
			if !matched {
				continue
			}
			if paths[index] == nil {
				paths[index] = make(map[group]pathMatches)
			}
			key := group{rule.tool.String(), rule.decision}
			state := paths[index][key]
			switch {
			case rule.path.negated:
				state.relative = false
			case directory || rule.path.anchor != workingDirectory:
				state.fixed = true
			default:
				state.relative = true
			}
			paths[index][key] = state
		}
		if rule.decision == Allow && allow {
			decision = max(decision, Allow)
		}
	}
	for _, matches := range paths {
		for key, state := range matches {
			if state.relative || state.fixed {
				decision = max(decision, key.decision)
			}
		}
	}
	return decision
}

func (rule permissionRule) matchesTool(tool string) bool {
	if rule.tool.MatchString(tool) {
		return true
	}
	switch tool {
	case "Edit", "Write", "Grep", "Glob":
		if rule.decision != Allow && rule.tool.MatchString("Read") {
			return true
		}
	}
	switch tool {
	case "Write", "NotebookEdit":
		return rule.path != nil && rule.tool.MatchString("Edit")
	}
	return false
}

func compilePermission(entry string, decision Decision) (permissionRule, error) {
	tool, spec, hasSpec := strings.Cut(strings.TrimSpace(entry), "(")
	if hasSpec {
		if !strings.HasSuffix(spec, ")") {
			return permissionRule{}, fmt.Errorf("expected Tool(specifier)")
		}
		spec = strings.TrimSpace(strings.TrimSuffix(spec, ")"))
		if spec == "" || strings.IndexFunc(spec, unicode.IsControl) >= 0 {
			return permissionRule{}, fmt.Errorf("invalid specifier")
		}
	}
	if !permissionName.MatchString(tool) {
		return permissionRule{}, fmt.Errorf("invalid tool name")
	}
	if decision == Allow && strings.Contains(tool, "*") && !mcpWildcard.MatchString(tool) {
		return permissionRule{}, fmt.Errorf("only named MCP servers can use an allow wildcard in the tool name")
	}
	mcp := strings.HasPrefix(tool, "mcp__")
	if mcp && hasSpec {
		return permissionRule{}, fmt.Errorf("MCP rules use a bare tool or server name")
	}
	toolPattern := wildcard(tool, ".*")
	if mcp && !strings.Contains(strings.TrimPrefix(tool, "mcp__"), "__") {
		toolPattern += `(?:__.+)?`
	}
	rule := permissionRule{tool: regexp.MustCompile("^" + toolPattern + "$"), decision: decision}
	if !hasSpec || spec == "*" {
		return rule, nil
	}
	key, value, parameter := strings.Cut(spec, ":")
	key, value = strings.TrimSpace(key), strings.TrimSpace(value)
	if tool == "WebFetch" && key == "domain" && parameter {
		host := strings.ToLower(strings.TrimSuffix(value, "."))
		if !domainPattern.MatchString(host) || strings.Contains(host, "..") || strings.HasSuffix(host, ".") {
			return rule, fmt.Errorf("invalid domain pattern")
		}
		pattern := wildcard(host, `[^.]*`)
		switch {
		case host == "*":
			pattern = ".+"
		case strings.HasPrefix(host, "*."):
			pattern = `(?:[^.]+\.)+` + wildcard(host[2:], `[^.]*`)
		}
		domain := regexp.MustCompile("^" + pattern + "$")
		rule.match = func(input Input) bool { return domain.MatchString(webHost(input.URL)) }
		return rule, nil
	}
	if decision != Allow && parameter && envName.MatchString(key) {
		switch key {
		case "command", "file_path", "path", "notebook_path", "url":
			return rule, fmt.Errorf("use the tool's specifier to match its primary input")
		}
		pattern := regexp.MustCompile("(?s)^" + wildcard(value, ".*") + "$")
		rule.match = func(input Input) bool {
			actual, exists := input.Parameters[key]
			if tool == "Skill" && key == "skill" && exists {
				_, local, qualified := strings.Cut(actual, ":")
				return pattern.MatchString(actual) || qualified && pattern.MatchString(local)
			}
			return exists && pattern.MatchString(actual)
		}
		return rule, nil
	}
	switch tool {
	case "Bash", "PowerShell", "WinDOS", "Monitor":
		pattern, err := compileCommandPattern(spec, tool != "Bash" && tool != "Monitor")
		if err != nil {
			return rule, err
		}
		rule.match = func(input Input) bool {
			return pattern.MatchString(strings.Join(input.Argv, "\x00"))
		}
	case "Read", "Edit", "Cd":
		fileRule, err := compilePermissionPath(spec, decision, tool == "Cd")
		if err != nil {
			return rule, err
		}
		rule.path = fileRule
	case "Agent":
		if decision == Allow {
			return rule, fmt.Errorf("Agent names are supported in deny and ask rules")
		}
		rule.match = func(input Input) bool { return input.Parameters["subagent_type"] == spec }
	default:
		return rule, fmt.Errorf("unsupported specifier for %s", tool)
	}
	return rule, nil
}

func wildcard(pattern, replacement string) string {
	parts := strings.Split(pattern, "*")
	for index := range parts {
		parts[index] = regexp.QuoteMeta(parts[index])
	}
	return strings.Join(parts, replacement)
}

func webHost(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" && parsed.Scheme != "http" {
		return ""
	}
	return strings.ToLower(strings.TrimSuffix(parsed.Hostname(), "."))
}

// compileCommandPattern uses NUL as an unambiguous argv boundary. A space
// in a rule cannot treat one argument containing spaces as several arguments.
func compileCommandPattern(spec string, fold bool) (*regexp.Regexp, error) {
	if prefix, ok := strings.CutSuffix(spec, ":*"); ok {
		spec = prefix + " *"
	}
	words, err := commandPatternWords(spec)
	if err != nil {
		return nil, err
	}
	var pattern strings.Builder
	if fold {
		pattern.WriteString("(?i)")
	}
	pattern.WriteString("^")
	for index, word := range words {
		switch {
		case index != 0 && word == "*" && index == len(words)-1 && strings.Count(spec, "*") == 1:
			pattern.WriteString("(?:\x00.*)?")
		case word == "*":
			if index != 0 {
				pattern.WriteByte(0)
			}
			pattern.WriteString(".*")
		default:
			if index != 0 {
				pattern.WriteByte(0)
			}
			pattern.WriteString(wildcard(word, "[^\x00]*"))
			if index == len(words)-1 && strings.HasSuffix(word, "*") {
				pattern.WriteString("(?:\x00.*)?")
			}
		}
	}
	pattern.WriteString("$")
	return regexp.Compile(pattern.String())
}

func commandPatternWords(pattern string) ([]string, error) {
	var words []string
	var word strings.Builder
	var quote rune
	started := false
	for _, char := range pattern {
		switch {
		case quote != 0:
			if char == quote {
				quote = 0
			} else {
				word.WriteRune(char)
			}
		case char == '\'' || char == '"':
			started, quote = true, char
		case unicode.IsSpace(char):
			if started {
				words = append(words, word.String())
				word.Reset()
				started = false
			}
		default:
			started = true
			word.WriteRune(char)
		}
	}
	if started {
		words = append(words, word.String())
	}
	if quote != 0 || len(words) == 0 || words[0] == "" {
		return nil, fmt.Errorf("expected an executable and balanced quoting")
	}
	return words, nil
}
