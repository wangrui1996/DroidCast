package device

import (
	"context"
	"remote-control/server/internal/transport"
)

// Device remains the lifecycle boundary between Android and network transports.
type Device interface {
	Start(context.Context) error
	Stop() error
	SetControlHandler(func(context.Context, transport.ControlEvent) error)
}
