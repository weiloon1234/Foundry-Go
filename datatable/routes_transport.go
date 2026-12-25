package datatable

import (
	"github.com/weiloon1234/Foundry-Go/i18n"
	"github.com/weiloon1234/Foundry-Go/temporal"
	"github.com/weiloon1234/Foundry-Go/value"
)

// ExportRequest asks for every matching row as CSV or XLSX; paging is validated,
// then ignored.
//
// Example: datatable.ExportRequest{Format: datatable.CSV, Request: request}
//
//foundry:dto
type ExportRequest struct {
	// Format is the kind of file to produce, csv or xlsx.
	Format ExportFormat `json:"format"`
	// Request carries the filters, search and sort of the export. Its page and size are checked
	// against the manager's bounds and then ignored.
	Request Request `json:"request"`
	// TimeZone is the viewer's time zone for the date-times of an XLSX file, as an IANA name such as
	// Asia/Kuala_Lumpur or an offset such as +08:00. Omitted means the manager's Config.TimeZone.
	TimeZone value.Optional[temporal.ZoneName] `json:"time_zone,omitzero"`
}

// DownloadQuery opens a ticket export with its bounded JSON request.
//
// Example: datatable.DownloadQuery{Format: datatable.CSV, Request: "{}"}
//
//foundry:query
type DownloadQuery struct {
	Format  ExportFormat `query:"format"`
	Request string       `query:"request"`
	// Locale preserves the issuing request's language. Omitted values use the
	// download request's negotiated locale.
	Locale value.Optional[i18n.LocaleID] `query:"locale"`
	// TimeZone preserves the time zone of the export request. Omitted means the
	// manager's Config.TimeZone.
	TimeZone value.Optional[temporal.ZoneName] `query:"time_zone"`
}

// ExportTicket is the download URL and expiry returned by ticket issuance.
//
// Example: datatable.ExportTicket{URL: location, ExpiresAt: expiresAt}
//
//foundry:dto
type ExportTicket struct {
	// URL is the relative download address with its single-use ticket; treat it as a credential and
	// open it unchanged.
	URL string `json:"url"`
	// ExpiresAt is the time after which the unused ticket is refused.
	ExpiresAt temporal.DateTime `json:"expires_at"`
}
