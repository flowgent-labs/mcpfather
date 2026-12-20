package engine

import (
	"fmt"
	"sync"

	"github.com/flowgent-labs/mcpfather/pkg/generator/mcpvirtual/pipeline"
)

func (e *Executor) commandTransport(spec *pipeline.CommandSpec) (pipeline.CommandTransport, error) {
	if spec == nil || spec.Upstream == "" {
		return registeredCommandTransport(), nil
	}
	resolver, ok := e.httpClient.(pipeline.CommandTransportResolver)
	if !ok {
		return nil, fmt.Errorf("command upstream %q requires a named upstream client", spec.Upstream)
	}
	return resolver.CommandTransport(spec.Upstream)
}

var commandTransport struct {
	sync.RWMutex
	value pipeline.CommandTransport
}

// RegisterCommandTransport sets the process-wide JSON-RPC command transport.
// Call it during server startup. Passing nil clears the registration.
func RegisterCommandTransport(transport pipeline.CommandTransport) {
	commandTransport.Lock()
	defer commandTransport.Unlock()
	commandTransport.value = transport
}

func registeredCommandTransport() pipeline.CommandTransport {
	commandTransport.RLock()
	defer commandTransport.RUnlock()
	return commandTransport.value
}
