// Package prunearea selects the recorder default for the operator command.
package prunearea

import (
	"context"
	"sync"
)

type selectionKey struct{}

type Selection struct {
	once sync.Once
	name string
}

func Default(ctx context.Context) (context.Context, *Selection) {
	sel := new(Selection)
	return context.WithValue(ctx, selectionKey{}, sel), sel
}

func Resolve(ctx context.Context, name string) bool {
	sel, ok := ctx.Value(selectionKey{}).(*Selection)
	if ok {
		sel.once.Do(func() { sel.name = name })
	}
	return ok
}

func (s *Selection) Name() string { return s.name }
