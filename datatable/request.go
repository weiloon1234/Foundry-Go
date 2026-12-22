// Package datatable binds typed report projections to declared client filters,
// authorization, deterministic pages and bounded CSV/XLSX exports.
package datatable

import (
	"context"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/fault"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// Operator identifies a supported, declared filter operation.
//
// Example: datatable.Equal
//
//foundry:enum
type Operator string

const (
	// Equal matches rows whose column equals the single filter value.
	Equal Operator = "eq"
	// NotEqual matches rows whose column differs from the single value, NULL rows included. On a Related
	// filter one differing related row is enough; Not around Equal matches rows with no equal one.
	NotEqual Operator = "ne"
	// In matches rows whose column equals one of 1 to MaxFilterValues values.
	In Operator = "in"
	// NotIn matches rows whose column equals none of 1 to MaxFilterValues values, NULL rows included.
	// On a Related filter one such related row is enough.
	NotIn Operator = "not_in"
	// Less matches rows whose column is below the single value; offered by ordered and text filters.
	Less Operator = "lt"
	// LessEqual matches rows whose column is at most the single value; offered by ordered and text filters.
	LessEqual Operator = "lte"
	// Greater matches rows whose column is above the single value; offered by ordered and text filters.
	Greater Operator = "gt"
	// GreaterEqual matches rows whose column is at least the single value; offered by ordered and text filters.
	GreaterEqual Operator = "gte"
	// Between takes a lower and an upper value, in that order, and matches both ends and all between.
	Between Operator = "between"
	// Contains matches text holding the single value literally and case-sensitively; % and _ are not wildcards.
	Contains Operator = "contains"
	// InsensitiveContains is Contains without case sensitivity, as PostgreSQL ILIKE decides it.
	InsensitiveContains Operator = "icontains"
	// Like matches the value as a case-sensitive SQL LIKE pattern: % and _ are wildcards and a
	// backslash escapes them; an unpaired backslash at the end is refused. A filter offers it only
	// after AllowLike.
	Like Operator = "like"
	// IsNull matches rows whose column is SQL null; it takes no values and needs a nullable column.
	IsNull Operator = "is_null"
	// IsNotNull matches rows whose column is not SQL null; it takes no values and needs a nullable column.
	IsNotNull Operator = "is_not_null"
	// All is a group that holds when every filter in Children holds.
	All Operator = "and"
	// Any is a group that holds when at least one of Children holds; they cannot mix WHERE and HAVING.
	Any Operator = "or"
	// Not is a group of exactly one child that matches every row for which the child does not hold,
	// including rows where a NULL operand keeps it from being true.
	Not Operator = "not"
)

// Direction selects ascending or descending ordering for a declared column.
//
// Example: datatable.Ascending
//
//foundry:enum
type Direction string

const (
	// Ascending orders the column from lowest to highest.
	Ascending Direction = "asc"
	// Descending orders the column from highest to lowest.
	Descending Direction = "desc"
)

// Sort requests one declared column and ordering direction.
//
// Example: datatable.Sort{Column: "email", Direction: datatable.Ascending}
//
//foundry:dto
type Sort struct {
	// Column is the name of a declared sortable column.
	Column string `json:"column"`
	// Direction orders that column; any value other than Ascending or Descending is rejected.
	Direction Direction `json:"direction"`
}

// Filter is either one declared column/operator with scalar text values, or an
// AND/OR/NOT group with children. Groups cannot carry a column or values. Scalar
// text is parsed by the column's exact codec; it never becomes a SQL identifier.
//
// Example: datatable.Filter{Column: "email", Op: datatable.Equal, Values: []string{"ada@example.com"}}
//
//foundry:dto
type Filter struct {
	// Op is a comparison, or the group operator All, Any or Not.
	Op Operator `json:"op"`
	// Column names a filterable column or a named filter; it must be empty on a group.
	Column string `json:"column,omitempty"`
	// Values are the operands as text: none for IsNull and IsNotNull, two for Between, one to
	// MaxFilterValues for In and NotIn, otherwise one. It must be empty on a group.
	Values []string `json:"values,omitempty"`
	// Children are the filters of a group; it must be empty on a comparison.
	Children []Filter `json:"children,omitempty"`
}

// Request defaults omitted/zero Page and Size to 1 and 20. Everything else is
// explicit: unknown names, unsupported operators and invalid values are errors.
// Direct Go callers retain input ownership until the operation returns.
//
// Example: datatable.Request{Page: 1, Size: 20}
//
//foundry:dto
type Request struct {
	// Page is the 1-based page number, 1 when zero. A negative number, or a page that skips more than
	// Config.MaxOffset rows, is refused.
	Page int `json:"page,omitempty"`
	// Size is the number of rows per page, DefaultPageSize when zero, at most Config.MaxPageSize.
	Size int `json:"size,omitempty"`
	// Sort orders by sortable columns, each at most once. Empty uses the table's DefaultSort, and
	// Spec.Stable is appended either way.
	Sort []Sort `json:"sort,omitempty"`
	// Filters must all hold; they narrow the rows of the table's source and cannot widen it.
	Filters []Filter `json:"filters,omitempty"`
	// Search keeps rows where any searchable column matches it. Empty means no search, and a table
	// without searchable columns refuses any other.
	Search string `json:"search,omitempty"`
}

const (
	// MaxRequestBytes bounds an encoded request given to DecodeRequest, and the total text of any
	// request's sort columns, search, filter columns and values.
	MaxRequestBytes = 64 << 10
	// MaxColumns is the most displayed columns of a table, and separately the most named and request
	// filters together.
	MaxColumns = 128
	// MaxFilters is the most filter nodes, groups and comparisons together, in one request.
	MaxFilters = 128
	// MaxFilterDepth is the most groups that may enclose one another around a comparison.
	MaxFilterDepth = 8
	// MaxFilterValues is the most values one filter may carry, which In and NotIn can reach.
	MaxFilterValues = 100
	// MaxScalarBytes is the longest single filter value or search text, in bytes.
	MaxScalarBytes = 4096
	// MaxSorts is the most sorts of a request or of Spec.DefaultSort, and the most Spec.Stable orders.
	MaxSorts = 8
	// DefaultPageSize is the page size when Request.Size is zero; Config.MaxPageSize cannot be lower.
	DefaultPageSize = 20
)

// maxRequestFilters bounds resolver occurrences because each can query the database.
const maxRequestFilters = 4

// DecodeRequest rejects unknown/duplicate JSON keys, invalid Unicode, incorrect
// scalar representations and documents exceeding the shared bounded decoder.
// Table validation then checks the declaration-specific allowlist before SQL.
// Rejected input matches http.BadRequest and retains *contract.DecodeError for
// internal diagnostics. Cancellation and decoder infrastructure faults are not
// client rejection.
//
// Example: datatable.DecodeRequest(ctx, data)
func DecodeRequest(ctx context.Context, data []byte) (Request, error) {
	request, err := RequestJSON().Decode(ctx, data, requestLimits())
	if _, rejected := safeerror.UnwrapOwned(err).(*contract.DecodeError); rejected {
		return Request{}, foundryhttp.BadRequest.WithCause(err)
	}
	return request, err
}
func requestLimits() contract.JSONLimits {
	return contract.JSONLimits{Bytes: MaxRequestBytes, Depth: 32, Nodes: 4096, Steps: 16384, Issues: 16}
}
func (r Request) page() (orm.PageRequest, error) {
	if r.Page == 0 {
		r.Page = 1
	}
	if r.Size == 0 {
		r.Size = DefaultPageSize
	}
	p := orm.PageRequest{Number: r.Page, Size: r.Size}
	if err := p.Validate(); err != nil {
		return p, foundryhttp.BadRequest.WithCause(err)
	}
	return p, nil
}
func invalid(message string) error { return safeerror.NewFault(fault.Invalid, message) }

// requestInvalid marks only rejected client input. Declaration/configuration and
// extension failures must not use this helper: plain fault.Invalid remains an
// internal error over HTTP. Preserve the original fault for existing Go callers.
func requestInvalid(message string) error {
	return foundryhttp.BadRequest.WithCause(invalid(message))
}
