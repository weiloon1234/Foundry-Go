package expr

import (
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"time"

	"github.com/weiloon1234/Foundry-Go/database/codec"
	"github.com/weiloon1234/Foundry-Go/internal/ormcore"
	"github.com/weiloon1234/Foundry-Go/internal/querycore"
	"github.com/weiloon1234/Foundry-Go/temporal"
)

type calendarValue interface {
	temporal.Date | temporal.LocalDateTime
}

type clockValue interface {
	temporal.Time | temporal.LocalDateTime
}

type instantValue interface{ time.Time | temporal.DateTime }

type temporalUnit = querycore.TemporalUnit

const (
	unitMicrosecond = querycore.UnitMicrosecond
	unitMillisecond = querycore.UnitMillisecond
	unitSecond      = querycore.UnitSecond
	unitMinute      = querycore.UnitMinute
	unitHour        = querycore.UnitHour
	unitDay         = querycore.UnitDay
	unitWeek        = querycore.UnitWeek
	unitMonth       = querycore.UnitMonth
	unitQuarter     = querycore.UnitQuarter
	unitYear        = querycore.UnitYear
	unitDecade      = querycore.UnitDecade
	unitCentury     = querycore.UnitCentury
	unitMillennium  = querycore.UnitMillennium
)

// DateUnit identifies a calendar boundary. Clock units cannot be supplied to
// TruncateDate without an explicit invalid conversion.
//
// Example: expr.DateMonth
type DateUnit uint8

const (
	// DateDay truncates a date to its own day, so TruncateDate returns the same date.
	DateDay DateUnit = DateUnit(unitDay)
	// DateWeek truncates to the Monday that starts the ISO 8601 week, which can fall in the month or year before the date.
	DateWeek DateUnit = DateUnit(unitWeek)
	// DateMonth truncates to the first day of the month.
	DateMonth DateUnit = DateUnit(unitMonth)
	// DateQuarter truncates to the first day of the calendar quarter: 1 January, April, July or October.
	DateQuarter DateUnit = DateUnit(unitQuarter)
	// DateYear truncates to 1 January of the year.
	DateYear DateUnit = DateUnit(unitYear)
	// DateDecade truncates to 1 January of the year ending in 0 that starts the decade: 2024 gives 2020-01-01.
	DateDecade DateUnit = DateUnit(unitDecade)
	// DateCentury truncates to 1 January of a year ending in 01: 2024 gives 2001-01-01 and 2000 gives 1901-01-01.
	DateCentury DateUnit = DateUnit(unitCentury)
	// DateMillennium truncates to 1 January of the millennium's first year: 2024 gives 2001-01-01 and 2000 gives
	// 1001-01-01.
	DateMillennium DateUnit = DateUnit(unitMillennium)
)

// TimestampUnit identifies a timestamp boundary, including fractional seconds.
//
// Example: expr.TimestampDay
type TimestampUnit uint8

const (
	// TimestampMicrosecond truncates to the microsecond, the finest precision stored, so it leaves a value unchanged.
	TimestampMicrosecond TimestampUnit = TimestampUnit(unitMicrosecond)
	// TimestampMillisecond keeps the milliseconds and zeroes the remaining microseconds.
	TimestampMillisecond TimestampUnit = TimestampUnit(unitMillisecond)
	// TimestampSecond zeroes the fraction of a second.
	TimestampSecond TimestampUnit = TimestampUnit(unitSecond)
	// TimestampMinute zeroes the seconds and their fraction.
	TimestampMinute TimestampUnit = TimestampUnit(unitMinute)
	// TimestampHour zeroes the minutes, seconds and fraction of a second.
	TimestampHour TimestampUnit = TimestampUnit(unitHour)
	// TimestampDay truncates to midnight that starts the day; TruncateInstant uses midnight in the zone passed to it.
	TimestampDay TimestampUnit = TimestampUnit(unitDay)
	// TimestampWeek truncates to midnight on the Monday that starts the ISO 8601 week.
	TimestampWeek TimestampUnit = TimestampUnit(unitWeek)
	// TimestampMonth truncates to midnight on the first day of the month.
	TimestampMonth TimestampUnit = TimestampUnit(unitMonth)
	// TimestampQuarter truncates to midnight on the first day of the quarter: 1 January, April, July or October.
	TimestampQuarter TimestampUnit = TimestampUnit(unitQuarter)
	// TimestampYear truncates to midnight on 1 January of the year.
	TimestampYear TimestampUnit = TimestampUnit(unitYear)
	// TimestampDecade truncates to the start of the year ending in 0 that starts the decade: 2024 gives 2020.
	TimestampDecade TimestampUnit = TimestampUnit(unitDecade)
	// TimestampCentury truncates to the start of a year ending in 01: 2024 gives 2001 and 2000 gives 1901.
	TimestampCentury TimestampUnit = TimestampUnit(unitCentury)
	// TimestampMillennium truncates to the start of the millennium's first year: 2024 gives 2001 and 2000 gives 1001.
	TimestampMillennium TimestampUnit = TimestampUnit(unitMillennium)
)

// TimeZone names an explicitly selected IANA timezone; its zero value is invalid.
//
// Example: expr.UTCZone()
type TimeZone struct{ name string }

// LoadTimeZone validates an explicit IANA timezone.
//
// Example: expr.LoadTimeZone(name)
func LoadTimeZone(name string) (TimeZone, error) {
	zone, err := querycore.LoadTimeZone(name)
	return TimeZone{name: zone}, err
}

// UTCZone selects UTC without a session default.
//
// Example: expr.UTCZone()
func UTCZone() TimeZone { return TimeZone{name: "UTC"} }

// String returns the explicitly selected IANA timezone name.
func (z TimeZone) String() string { return z.name }

// LocalResolution explicitly selects PostgreSQL's DST gap/overlap policy.
//
// Example: expr.PostgresStandardTime
type LocalResolution uint8

// PostgresStandardTime applies PostgreSQL's own rule, and is the only supported policy; the zero value is refused
// before SQL runs. On an ordinary daylight-saving change, a skipped or repeated wall time is read as standard time.
const PostgresStandardTime LocalResolution = LocalResolution(querycore.PostgresStandardTime)

func textOperationArgument(text string, err error) ormcore.OperationArgument {
	v, bindErr := codec.String[string]().Bind(text)
	return scalarParameter(codec.TypeText, v, safeerror.Join("operation failed", err, bindErr))
}

func unitArgument(unit, minimum temporalUnit) ormcore.OperationArgument {
	name, err := querycore.TruncationUnitName(unit, minimum)
	return textOperationArgument(name, err)
}

func zoneArgument(zone TimeZone) ormcore.OperationArgument {
	name, err := querycore.ZoneArgument(zone.name)
	return textOperationArgument(name, err)
}
func resolutionArgument(zone TimeZone, policy LocalResolution) ormcore.OperationArgument {
	name, err := querycore.ResolutionArgument(zone.name, uint8(policy))
	return textOperationArgument(name, err)
}

func intervalArgument(interval temporal.Interval) ormcore.OperationArgument {
	v, err := codec.Interval().Bind(interval)
	return scalarParameter(codec.TypeInterval, v, err)
}

func elapsedArgument(duration time.Duration) ormcore.OperationArgument {
	interval, err := temporal.Elapsed(duration)
	arg := intervalArgument(interval)
	if err != nil {
		arg.Value.Err = safeerror.Join("operation failed", arg.Value.Err, err)
	}
	return arg
}
