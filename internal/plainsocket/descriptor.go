// Package plainsocket owns the serving instance and physical lifetime of plain sockets.
package plainsocket

import (
	"context"
	"reflect"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/jsonwire"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

func JSONLimits(bytes int) contract.JSONLimits {
	return contract.JSONLimits{Bytes: bytes, Depth: jsonwire.MaxDepth, Nodes: jsonwire.MaxNodes, Steps: jsonwire.GraphSteps, Issues: jsonwire.GraphIssues}
}

func ValidateDescriptor[T any](d contract.JSON[T]) error {
	graph, err := d.Description()
	if err != nil {
		return err
	}
	t := reflect.TypeFor[T]()
	if t.Kind() == reflect.Struct && t.Name() != "" && t.PkgPath() != "" && contract.JSONArgumentID(d) == graph.Root {
		for _, node := range graph.Types {
			if node.ID == graph.Root && !node.Nullable && (node.Kind == contract.ObjectKind || node.Kind == contract.UnionKind) {
				return nil
			}
		}
	}
	return safeerror.NewFault(fault.Invalid, "plain WebSocket requires a named DTO or union descriptor")
}

// Encode joins the full outbound codec, including application methods used by
// input inspection before marshaling starts.
func Encode[T any](ctx context.Context, d contract.JSON[T], value T, limits contract.JSONLimits) ([]byte, error) {
	var data []byte
	var returned error
	if failure := callback.Isolated("plain WebSocket encode", func() error {
		data, returned = d.Encode(ctx, value, limits)
		return nil
	}); failure != nil {
		return nil, safeerror.WrapFault(fault.Internal, "plain WebSocket encoder failed", failure)
	}
	return data, returned
}
