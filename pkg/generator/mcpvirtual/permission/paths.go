package permission

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
)

type pathAnchor uint8

const (
	workingDirectory pathAnchor = iota
	settingsDirectory
	homeDirectory
	filesystemRoot
)

type permissionPath struct {
	anchor  pathAnchor
	parts   []string
	negated bool
	dirOnly bool
	exact   bool
}

type fileTarget struct {
	input Input
	name  string
}

func compilePermissionPath(spec string, decision Decision, exact bool) (*permissionPath, error) {
	rule := &permissionPath{dirOnly: strings.HasSuffix(spec, "/"), exact: exact}
	rule.negated = strings.HasPrefix(spec, "!")
	if rule.negated {
		if decision == Allow {
			return nil, errors.New("file negation is only valid in deny and ask rules")
		}
		spec = spec[1:]
		if strings.HasPrefix(spec, "/") || strings.HasPrefix(spec, "~/") {
			return nil, errors.New("file negation must be relative to the working directory")
		}
	}
	switch {
	case strings.HasPrefix(spec, "//"):
		rule.anchor, spec = filesystemRoot, spec[2:]
	case strings.HasPrefix(spec, "~/"):
		rule.anchor, spec = homeDirectory, spec[2:]
	case strings.HasPrefix(spec, "/"):
		rule.anchor, spec = settingsDirectory, spec[1:]
	case strings.HasPrefix(spec, "./"):
		spec = spec[2:]
	default:
		if trimmed := strings.TrimSuffix(spec, "/"); !exact && (!strings.Contains(trimmed, "/") ||
			decision != Allow && strings.HasSuffix(trimmed, "/**") && strings.Count(trimmed, "/") == 1) {
			spec = "**/" + spec
		}
	}
	rule.parts = strings.Split(strings.TrimSuffix(spec, "/"), "/")
	for _, segment := range rule.parts {
		if segment == "" || segment == "." || segment == ".." {
			return nil, errors.New("empty or ambiguous path segment")
		}
		if _, err := path.Match(segment, ""); err != nil {
			return nil, fmt.Errorf("invalid path pattern: %w", err)
		}
	}
	return rule, nil
}

func (p *Policy) checkFile(input Input) Decision {
	if input.Path == "" || strings.ContainsRune(input.Path, 0) {
		return Deny
	}
	raw := input.Path
	if runtime.GOOS == "windows" && strings.ContainsRune(strings.TrimPrefix(raw, filepath.VolumeName(raw)), ':') {
		return Deny
	}
	if !filepath.IsAbs(raw) {
		if !filepath.IsAbs(input.Directory) || filepath.VolumeName(raw) != "" || os.IsPathSeparator(raw[0]) {
			return Deny
		}
		raw = input.Directory + string(filepath.Separator) + raw
	}
	original := filepath.Clean(raw)
	resolved, err := resolvePermissionPath(raw)
	if err != nil {
		return Deny
	}
	canonical := input
	canonical.Directory = resolvedRoot(input.Directory)
	canonical.SettingsDir = resolvedRoot(input.SettingsDir)
	canonical.Home = resolvedRoot(input.Home)
	if original == resolved {
		return p.check(input, fileTarget{canonical, resolved})
	}
	return p.check(input, fileTarget{input, original}, fileTarget{canonical, resolved})
}

func resolvedRoot(dir string) string {
	if resolved, err := filepath.EvalSymlinks(dir); dir != "" && err == nil {
		return resolved
	}
	return dir
}

// Resolve existing ancestors too, so rules can be used for new file paths.
func resolvePermissionPath(raw string) (string, error) {
	var suffix []string
	for {
		resolved, err := filepath.EvalSymlinks(raw)
		if err == nil {
			for index := len(suffix) - 1; index >= 0; index-- {
				resolved = filepath.Join(resolved, suffix[index])
			}
			return resolved, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		parent, base := filepath.Split(strings.TrimRight(raw, string(filepath.Separator)))
		if parent == "" || base == "." || base == ".." {
			return "", err
		}
		if info, statErr := os.Lstat(raw); statErr == nil && info.Mode()&os.ModeSymlink != 0 {
			return "", err
		}
		suffix = append(suffix, base)
		raw = parent
	}
}

func (r *permissionPath) match(input Input, filename string) (matched, directory bool) {
	if filename == "" {
		return false, false
	}
	var name string
	if r.anchor == filesystemRoot {
		volume := filepath.VolumeName(filename)
		name = strings.TrimPrefix(filepath.ToSlash(strings.TrimPrefix(filename, volume)), "/")
		if len(volume) == 2 && volume[1] == ':' {
			name = strings.ToLower(volume[:1]) + "/" + name
		} else if volume != "" {
			return false, false
		}
	} else {
		root := input.Directory
		switch r.anchor {
		case settingsDirectory:
			if input.SettingsDir != "" {
				root = input.SettingsDir
			}
		case homeDirectory:
			root = input.Home
		}
		if !filepath.IsAbs(root) {
			return false, false
		}
		relative, err := filepath.Rel(root, filename)
		if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			return false, false
		}
		name = filepath.ToSlash(relative)
	}
	var segments []string
	if name != "." && name != "" {
		segments = strings.Split(name, "/")
	}
	// A matched directory also covers its descendants.
	if !r.exact && len(segments) != 0 && matchPathSegments(r.parts, segments[:len(segments)-1], true) {
		return true, true
	}
	if !matchPathSegments(r.parts, segments, false) {
		return false, false
	}
	if input.Tool == "Cd" || strings.HasSuffix(input.Path, "/") {
		return true, true
	}
	if !r.dirOnly && r.parts[len(r.parts)-1] != "**" {
		return true, false
	}
	info, err := os.Stat(filename)
	isDir := err == nil && info.IsDir()
	return !r.dirOnly || isDir, isDir
}

// The table also handles repeated ** components without recursive backtracking.
func matchPathSegments(pattern, name []string, matchAncestor bool) bool {
	matches := make([]bool, len(name)+1)
	matches[0] = true
	for _, component := range pattern {
		if component == "**" {
			for i := 1; i < len(matches); i++ {
				matches[i] = matches[i] || matches[i-1]
			}
			continue
		}
		for i := len(name); i > 0; i-- {
			patternPart, namePart := component, name[i-1]
			if runtime.GOOS == "windows" {
				patternPart, namePart = strings.ToLower(patternPart), strings.ToLower(namePart)
			}
			partMatches, _ := path.Match(patternPart, namePart)
			matches[i] = matches[i-1] && partMatches
		}
		matches[0] = false
	}
	if matchAncestor {
		for _, matched := range matches {
			if matched {
				return true
			}
		}
	}
	return matches[len(name)]
}
