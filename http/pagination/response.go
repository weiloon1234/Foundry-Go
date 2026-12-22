package pagination

import "github.com/weiloon1234/Foundry-Go/value"

// NumberedMeta preserves the ORM's exact numbered-page metadata, including zero
// last_page for an empty count. Separate count/read operations are not a snapshot.
type NumberedMeta struct {
	// Number is the requested page number, counted from 1.
	Number int `json:"current_page"`
	// Size is the requested page size.
	Size int `json:"per_page"`
	// Total is the count of all rows matching the query, not only this page.
	Total int64 `json:"total"`
	// Pages is Total divided by Size, rounded up; it is 0 when Total is 0.
	Pages int64 `json:"last_page"`
}

// SimpleMeta retains navigation information without claiming a total count.
type SimpleMeta struct {
	// Number is the requested page number, counted from 1.
	Number int `json:"current_page"`
	// Size is the requested page size, not the number of items returned.
	Size int `json:"per_page"`
	// HasMore is true when the read found a further row beyond this page.
	HasMore bool `json:"has_more"`
}

// Links contains optional next/previous URLs. A link is a navigation hint, not
// a guarantee that data will still exist when another request is executed.
// First, Last and Window are opt-in (Config.EdgeLinks, Config.PageWindow) and
// omitted from the wire when disabled; cursor pages never carry them. Last and
// Window need a count, so only numbered pages carry them. No link points beyond
// Config.MaximumPage.
type Links struct {
	// Next is the following page's URL; null when there is none or it would pass Config.MaximumPage.
	Next value.Nullable[string] `json:"next"`
	// Previous is the preceding page's URL, sent as prev; null when there is none, as on the first page.
	Previous value.Nullable[string] `json:"prev"`
	// First is the URL of page 1, set only with Config.EdgeLinks.
	First value.Optional[string] `json:"first,omitzero"`
	// Last is the URL of the final counted page, set only with Config.EdgeLinks on numbered pages within MaximumPage.
	Last value.Optional[string] `json:"last,omitzero"`
	// Window lists the pages around the current one, set only with Config.PageWindow on numbered pages.
	Window []PageLink `json:"window,omitzero"`
}

// PageLink is one numbered page around the current page, in ascending order.
type PageLink struct {
	// Number is the linked page's number, counted from 1.
	Number int `json:"page"`
	// URL requests that page with the same filters; it is absolute only with PublicLinks.
	URL string `json:"url"`
}

// NumberedResponse contains explicit DTO values and shared page metadata.
type NumberedResponse[T any] struct {
	// Data holds the page's DTOs; an empty page is [], never null.
	Data []T `json:"data"`
	// Meta reports the requested page and the counted totals.
	Meta NumberedMeta `json:"meta"`
	// Links holds the URLs of the surrounding pages.
	Links Links `json:"links"`
}

// SimpleResponse contains explicit DTO values and count-free metadata.
type SimpleResponse[T any] struct {
	// Data holds the page's DTOs; an empty page is [], never null.
	Data []T `json:"data"`
	// Meta reports the requested page and whether more rows follow.
	Meta SimpleMeta `json:"meta"`
	// Links holds next, prev and, with Config.EdgeLinks, first.
	Links Links `json:"links"`
}
