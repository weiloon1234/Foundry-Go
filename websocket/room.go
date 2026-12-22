package websocket

import (
	"context"

	"github.com/weiloon1234/Foundry-Go/fault"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/value"
)

// Target distinguishes a whole-channel subscription from a concrete room.
// The same value type is retained through authorization and incoming handlers.
type Target[R any] struct {
	// Room is the typed room key; unset means the whole channel.
	Room value.Optional[R]
}

// Room returns a target restricted to the supplied typed room.
func Room[R any](room R) Target[R] { return Target[R]{Room: value.Set(room)} }

// WholeChannel returns a target for the entire channel without a room restriction.
func WholeChannel[R any]() Target[R] { return Target[R]{} }

// Rooms binds room values to their path codec.
type Rooms[R any] struct{ codec foundryhttp.PathCodec[R] }

// DefineRooms reuses the existing text codec and its same-value metadata.
func DefineRooms[R any](codec foundryhttp.PathCodec[R]) Rooms[R] { return Rooms[R]{codec: codec} }

// Validate checks that the room codec has valid URL scalar metadata.
func (r Rooms[R]) Validate() error { _, err := foundryhttp.DescribePathCodec(r.codec); return err }

// Description returns the room codec's URL scalar metadata.
func (r Rooms[R]) Description() (foundryhttp.URLScalarInfo, error) {
	return foundryhttp.DescribePathCodec(r.codec)
}
func (r Rooms[R]) decode(ctx context.Context, text *string) (Target[R], error) {
	if text == nil {
		return WholeChannel[R](), nil
	}
	var result R
	err := callback.Isolated("WebSocket room codec", func() error {
		var err error
		result, err = r.parse(ctx, *text)
		return err
	})
	if err != nil {
		return Target[R]{}, err
	}
	return Room(result), nil
}

// parse requires the canonical text form. Callers own callback isolation.
func (r Rooms[R]) parse(ctx context.Context, text string) (R, error) {
	var zero R
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	if !validRoom(text) {
		return zero, codeFailure(Malformed)
	}
	result, err := r.codec.Parse(text)
	if err != nil {
		return zero, err
	}
	canonical, err := r.codec.Format(result)
	if err != nil {
		return zero, err
	}
	if canonical != text {
		return zero, safeerror.NewFault(fault.Invalid, "room key is not canonical")
	}
	return result, ctx.Err()
}

// encode formats and round-trips a room inside one isolation boundary.
func (r Rooms[R]) encode(ctx context.Context, room R) (string, error) {
	if err := r.Validate(); err != nil {
		return "", err
	}
	var text string
	err := callback.Isolated("WebSocket room codec", func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		var err error
		text, err = r.codec.Format(room)
		if err != nil {
			return err
		}
		if !validRoom(text) {
			return safeerror.NewFault(fault.Invalid, "invalid room key")
		}
		_, err = r.parse(ctx, text)
		return err
	})
	return text, err
}
