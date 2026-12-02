package compilefail

import (
	"foundry.test/consumer/devicesocket"
	"foundry.test/consumer/devicesocket/wire"
	"github.com/weiloon1234/Foundry-Go/websocket/plain"
)

func invalid(c devicesocket.Socket, in wire.WorkerFrame) {
	_ = c.CloseWith(in, plain.PolicyViolation)
}
