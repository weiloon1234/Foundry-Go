package datatable

// ColumnKind classifies the data and filter behavior of a datatable column.
//
// Example: datatable.ColumnText
//
//foundry:enum
type ColumnKind string

const (
	// ColumnText is any string property without one of the date, time or decimal formats, identifiers included.
	ColumnText ColumnKind = "text"
	// ColumnInteger is a whole-number property without declared enum cases.
	ColumnInteger ColumnKind = "integer"
	// ColumnDecimal is a floating-point number, or an exact decimal sent as a string.
	ColumnDecimal ColumnKind = "decimal"
	// ColumnBoolean is a true or false property.
	ColumnBoolean ColumnKind = "boolean"
	// ColumnEnum is a property with declared cases, whatever its wire type; Value.Value.Cases lists them.
	ColumnEnum ColumnKind = "enum"
	// ColumnDate is a calendar date without a time of day.
	ColumnDate ColumnKind = "date"
	// ColumnDateTime is an instant, sent as RFC 3339 text with a UTC offset.
	ColumnDateTime ColumnKind = "date_time"
	// ColumnLocalDateTime is a wall-clock date and time without a time zone.
	ColumnLocalDateTime ColumnKind = "local_date_time"
	// ColumnTime is a time of day without a date.
	ColumnTime ColumnKind = "time"
)
