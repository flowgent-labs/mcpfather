package engine

import (
	"sync"

	"github.com/flowgent-labs/mcpfather/pkg/generator/mcpvirtual/pipeline"
)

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
