package node

import (
	"context"
	"fmt"

	"github.com/flowgent-labs/mcpfather/pkg/generator/mcpvirtual/pipeline"
)

// ProxyNode resolves explicitly mapped arguments and calls a fixed upstream MCP tool.
func ProxyNode(ctx context.Context, step *pipeline.StepConfig, rctx pipeline.StepContext, client pipeline.ProxyClient) (any, error) {
	timeout, maxBytes, err := step.Spec.ProxyLimits(pipeline.NamespaceSeparatorFromContext(ctx))
	if err != nil {
		return nil, err
	}
	tool, err := step.Spec.ProxyTool(pipeline.VirtualToolName(ctx, ""))
	if err != nil {
		return nil, err
	}
	args, err := rctx.ResolveMap(step.Spec.Vars)
	if err != nil {
		return nil, fmt.Errorf("proxy vars: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return client.CallUpstreamTool(ctx, step.Spec.ProxyBackend(), step.Spec.RelayBackend(), tool, step.Spec.Via, args, maxBytes)
}
