package pagination

import (
	"context"
	"slices"

	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/value"
)

// CursorResult retains a source-owned navigation position alongside explicit
// DTO values. MapCursorPage is its constructor; the zero value is invalid.
// Its private metadata preserves the validated ORM result without retaining
// original model rows or manufacturing cursors for the DTO type.
type CursorResult[M, T any] struct {
	items          []T
	size           int
	next, previous value.Optional[orm.Cursor[M]]
	defined        bool
}

// Items returns a copy of the page's item slice without cloning each item.
func (p CursorResult[M, T]) Items() []T { return slices.Clone(p.items) }

// Size returns the page's configured size.
func (p CursorResult[M, T]) Size() int { return p.size }

// Next returns the optional cursor for the following page.
func (p CursorResult[M, T]) Next() value.Optional[orm.Cursor[M]] { return p.next }

// Previous returns the optional cursor for the preceding page.
func (p CursorResult[M, T]) Previous() value.Optional[orm.Cursor[M]] { return p.previous }

// MapCursorPage selects DTO values while preserving the source's cursor owner,
// validated size and navigation. It never invokes a getter implicitly. Failure
// returns an invalid zero result and the same callback ownership as MapPage.
func MapCursorPage[M, T any](ctx context.Context, page orm.CursorPage[M], mapper func(M) (T, error)) (CursorResult[M, T], error) {
	if err := page.Validate(); err != nil {
		return CursorResult[M, T]{}, err
	}
	items, err := mapItems(ctx, page.Items, mapper)
	if err != nil {
		return CursorResult[M, T]{}, err
	}
	return CursorResult[M, T]{items: items, size: page.Size, next: page.Next, previous: page.Previous, defined: true}, nil
}

// CursorMeta reports page size only; cursor pagination does not count totals.
type CursorMeta struct {
	// Size is the requested page size, which can exceed the number of items returned.
	Size int `json:"per_page"`
}

// CursorResponse contains explicit DTOs and source-owned navigation serialized
// through endpoint URLs. Its data is always an array; empty pages have no links.
type CursorResponse[T any] struct {
	// Data holds the page's DTOs in the order the read returned them.
	Data []T `json:"data"`
	// Meta reports the page size; there are no totals.
	Meta CursorMeta `json:"meta"`
	// Links holds only next and prev, each set when the page has a cursor in that direction.
	Links Links `json:"links"`
}
