package pipeline

import (
	"context"
	"fmt"
	"strings"
)

type NamespaceSeparator string

const DefaultNamespaceSeparator NamespaceSeparator = "__"

func ParseNamespaceSeparator(value string) (NamespaceSeparator, error) {
	switch value {
	case "", string(DefaultNamespaceSeparator):
		return DefaultNamespaceSeparator, nil
	case "_":
		return "_", nil
	default:
		return "", fmt.Errorf("routing.namespace_separator must be %q or %q", DefaultNamespaceSeparator, "_")
	}
}

func ValidNamespace(name string) bool {
	return DefaultNamespaceSeparator.ValidNamespace(name)
}

func (s NamespaceSeparator) ValidNamespace(name string) bool {
	return namedUpstream.MatchString(name) && !strings.Contains(name, string(s)) && !strings.HasSuffix(name, "_")
}

func (s NamespaceSeparator) Qualify(namespace, tool string) string {
	if namespace == "" {
		return tool
	}
	return namespace + string(s) + tool
}

func (s NamespaceSeparator) Route(via []string, backend, tool string) string {
	name := s.Qualify(backend, tool)
	for i := len(via) - 1; i >= 0; i-- {
		name = s.Qualify(via[i], name)
	}
	return name
}

func (s NamespaceSeparator) ValidateNamespace(name string) error {
	if !s.ValidNamespace(name) {
		return fmt.Errorf("invalid namespace %q for separator %q", name, s)
	}
	return nil
}

type namespaceSeparatorKey struct{}

func WithNamespaceSeparator(ctx context.Context, separator NamespaceSeparator) context.Context {
	return context.WithValue(ctx, namespaceSeparatorKey{}, separator)
}

func NamespaceSeparatorFromContext(ctx context.Context) NamespaceSeparator {
	if separator, ok := ctx.Value(namespaceSeparatorKey{}).(NamespaceSeparator); ok {
		return separator
	}
	return DefaultNamespaceSeparator
}
