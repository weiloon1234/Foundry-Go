package compilefail

import (
	"context"
	"foundry.test/consumer/devicesocket"
	"foundry.test/consumer/devicesocket/wire"
)

func invalid(ctx context.Context, c devicesocket.Socket, in wire.WorkerFrame) {
	_ = c.Send(ctx, in)
}
