// Package pagination adapts typed database pages to HTTP request and response
// contracts. Applications supply domain filters, page reads and explicit DTOs;
// the framework owns parsing, limits, metadata and navigation links.
package pagination

import (
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/httpquery"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// LinkMode selects relative or configured public-origin pagination links.
type LinkMode uint8

const (
	// RelativeLinks emits origin-relative URLs from the endpoint declaration.
	RelativeLinks LinkMode = iota + 1
	// PublicLinks uses the approved PublicURLs origin in the request context.
	PublicLinks
)

// Config owns wire names, defaults and a maximum size no greater than the ORM's
// shared bound. Explicit names permit independent paginators without implicit
// bracket/nesting conventions. Values are rejected, never silently clamped.
// MaximumPage bounds numbered/simple offset depth so a client cannot request an
// arbitrarily expensive OFFSET; zero selects DefaultMaximumPage. Deeper pages
// fail query validation and navigation omits links beyond the bound. Use cursor
// pagination for unbounded traversal.
//
// EdgeLinks adds first and, for numbered pages, last links. PageWindow lists up
// to that many numbered pages on each side of the current page with their links
// (at most MaximumPageWindow); simple pages have no count and ignore it. Both
// are off by default and absent from the wire when disabled.
type Config struct {
	// NumberParam is the query parameter that carries the page number; it must be a valid name other than SizeParam.
	NumberParam string
	// SizeParam is the query parameter that carries the page size.
	SizeParam string
	// DefaultSize is the page size of a request that omits SizeParam, from 1 to MaximumSize.
	DefaultSize int
	// MaximumSize is the largest page size a request may ask for, from 1 to orm.MaxPageSize.
	MaximumSize int
	// MaximumPage is the highest page number accepted; zero selects DefaultMaximumPage and negative is refused.
	MaximumPage int
	// Links selects RelativeLinks or PublicLinks for navigation URLs; zero is refused.
	Links LinkMode
	// EdgeLinks turns on the links.first and links.last properties.
	EdgeLinks bool
	// PageWindow is the number of pages listed in links.window on each side of the current one; zero turns it off.
	PageWindow int
}

// DefaultMaximumPage bounds offset scans at MaximumPage*MaximumSize rows.
const DefaultMaximumPage = 10_000

// MaximumPageWindow bounds the per-response link generation of a page window.
const MaximumPageWindow = 10

// DefaultConfig returns page and per_page parameters, a default size of 20, a maximum
// size of 100 and relative links.
func DefaultConfig() Config {
	return Config{NumberParam: "page", SizeParam: "per_page", DefaultSize: 20, MaximumSize: 100, MaximumPage: DefaultMaximumPage, Links: RelativeLinks}
}

// Validate checks distinct query parameter names, representable page bounds,
// page-window size and link policy.
func (c Config) Validate() error {
	if !httpquery.ValidName(c.NumberParam) || !httpquery.ValidName(c.SizeParam) || c.NumberParam == c.SizeParam {
		return safeerror.NewFault(fault.Invalid, "pagination requires distinct valid query parameter names")
	}
	if c.MaximumPage < 0 || (orm.PageRequest{Number: c.maximumPage(), Size: max(c.MaximumSize, 1)}).Validate() != nil {
		return safeerror.NewFault(fault.Invalid, "pagination maximum page must be representable with the maximum size")
	}
	if c.PageWindow < 0 || c.PageWindow > MaximumPageWindow {
		return safeerror.NewFault(fault.Invalid, "pagination page window is outside its bound")
	}
	return validateSizeConfig(c.DefaultSize, c.MaximumSize, c.Links)
}

func (c Config) navigation() navigationPolicy {
	return navigationPolicy{edges: c.EdgeLinks, window: c.PageWindow}
}

func (c Config) maximumPage() int {
	if c.MaximumPage == 0 {
		return DefaultMaximumPage
	}
	return c.MaximumPage
}

func validateSizeConfig(defaultSize, maximumSize int, links LinkMode) error {
	if err := (orm.PageRequest{Number: 1, Size: maximumSize}).Validate(); err != nil {
		return err
	}
	if defaultSize < 1 || defaultSize > maximumSize || links != RelativeLinks && links != PublicLinks {
		return safeerror.NewFault(fault.Invalid, "invalid pagination defaults, maximum size or link policy")
	}
	return nil
}
