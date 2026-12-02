package plainsocket

import "github.com/weiloon1234/Foundry-Go/websocket/plain"

// Ownership inspects the serving instance used by the public test connection.
func Ownership[In, Out any](c plain.Conn[In, Out]) (owners, provisional, bytes int) {
	p := c.(*connection[In, Out]).peer
	p.listener.mu.Lock()
	defer p.listener.mu.Unlock()
	return p.total.Active(), p.provisional.Active(), p.listener.bytes
}
