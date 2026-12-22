package querycore

import (
	"fmt"
	"unique"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/internal/safeformat"
	"github.com/weiloon1234/Foundry-Go/value"
)

// Cursor is an opaque model/result-owned position. Tokens are versioned and scoped to
// the query but are not signed/encrypted credentials. Apply authorization on
// every request. Token explicitly exports the transport value; formatting omits it.
type Cursor[M any] struct {
	_     [0]*M
	state cursorState
}

// The method-free private type retains only an opaque pointer. Interning keeps
// independently parsed equal tokens comparable without exposing their bytes.
type cursorState unique.Handle[string]

func retainCursor(token string) cursorState { return cursorState(unique.Make(token)) }

func cursorToken(state cursorState) string {
	if state == (cursorState{}) {
		return ""
	}
	return unique.Handle[string](state).Value()
}

func (c Cursor[M]) Token() string { return cursorToken(c.state) }

func (c Cursor[M]) String() string { return "[cursor]" }

func (c Cursor[M]) GoString() string { return c.String() }

// Format writes the cursor label without exposing the token.
func (c Cursor[M]) Format(s fmt.State, verb rune) { safeformat.Label(s, verb, c.String()) }

// ParseCursor validates bounded transport structure. CursorPaginate additionally
// verifies the model/query scope and decodes every key through its field codec.
func ParseCursor[M any](token string) (Cursor[M], error) {
	if _, err := DecodeCursor(token); err != nil {
		return Cursor[M]{}, err
	}
	return Cursor[M]{state: retainCursor(token)}, nil
}

// CursorRequest selects a bounded forward or backward page in the query's
// declared order. After and Before are mutually exclusive; omit both to start.
type CursorRequest[M any] struct {
	// Size is the number of rows per page, from 1 to MaxPageSize.
	Size int
	// After continues forward from a cursor taken from an earlier page. It excludes Before.
	After value.Optional[Cursor[M]]
	// Before continues backward from a cursor taken from an earlier page. It excludes After.
	Before value.Optional[Cursor[M]]
}

// CursorPage keeps canonical query order even for backward traversal. Next and
// Previous are navigation hints, not guarantees against concurrent data changes.
type CursorPage[M any] struct {
	// Items are the rows of this page in the query's declared order, also after a Before request.
	Items []M
	// Size is the requested page size, not the number of items.
	Size int
	// Next is the value for CursorRequest.After. An empty page has none; a forward read sets it when another row
	// follows, and a Before read sets it on any non-empty page.
	Next value.Optional[Cursor[M]]
	// Previous is the value for CursorRequest.Before. An empty page and the first page have none; a Before read
	// sets it when another row precedes, and an After read sets it on any non-empty page.
	Previous value.Optional[Cursor[M]]
}

// Validate checks the token's bounded structure without database I/O. Query
// execution still verifies the query fingerprint and every ordered key codec.
func (c Cursor[R]) Validate() error { _, err := DecodeCursor(c.Token()); return err }

// Validate checks size, exclusive directions and supplied token structure.
// Omit both directions for the first page; a supplied zero cursor is invalid.
func (r CursorRequest[R]) Validate() error {
	if !ValidCursorRequest(r.Size, r.After.IsSet(), r.Before.IsSet()) {
		return CursorInputFailure(InvalidCursor())
	}
	for _, optional := range []value.Optional[Cursor[R]]{r.After, r.Before} {
		if cursor, set := optional.Get(); set {
			if err := cursor.Validate(); err != nil {
				return CursorInputFailure(err)
			}
		}
	}
	return nil
}

// Validate checks bounded output metadata without querying for navigation.
// Empty pages carry no cursor; a nonempty page's navigation remains a hint.
func (p CursorPage[R]) Validate() error {
	if !ValidPageSize(p.Size) || len(p.Items) > p.Size || len(p.Items) == 0 && (p.Next.IsSet() || p.Previous.IsSet()) {
		return safeerror.NewFault(fault.Invalid, "invalid cursor page metadata")
	}
	for _, optional := range []value.Optional[Cursor[R]]{p.Next, p.Previous} {
		if cursor, set := optional.Get(); set {
			if err := cursor.Validate(); err != nil {
				return err
			}
		}
	}
	return nil
}

// ValidCursorRequest checks the request shape before decoding its boundary.
func ValidCursorRequest(size int, after, before bool) bool {
	return ValidPageSize(size) && !(after && before)
}
