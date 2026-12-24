package postgres

import (
	"database/sql"
	"reflect"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

// This file decides which conversions need a goroutine of their own. Only code of
// an application can call runtime.Goexit, so a conversion of plain Go values by
// pgx's own codecs is contained on the caller's goroutine. Everything else, and
// every type that this file does not name, stays isolated.

// scalarCodec reports a codec of pgx that holds neither a function nor the codec
// of an element.
func scalarCodec(codec pgtype.Codec) bool {
	switch codec := codec.(type) {
	case pgtype.BitsCodec, pgtype.BoolCodec, pgtype.ByteaCodec, pgtype.DateCodec, *pgtype.EnumCodec,
		pgtype.Float4Codec, pgtype.Float8Codec, pgtype.InetCodec, pgtype.Int2Codec, pgtype.Int4Codec,
		pgtype.Int8Codec, pgtype.IntervalCodec, pgtype.LtreeCodec, pgtype.MacaddrCodec, pgtype.NumericCodec,
		pgtype.QCharCodec, pgtype.TextCodec, pgtype.TimeCodec, *pgtype.TimestampCodec, *pgtype.TimestamptzCodec,
		pgtype.Uint32Codec, pgtype.Uint64Codec, pgtype.UUIDCodec:
		return true
	case *pgtype.TextFormatOnlyCodec:
		return scalarCodec(codec.Codec)
	}
	return false
}

// documentCodec reports a codec that copies text and bytes unchanged and passes
// every other value to a marshal or unmarshal function.
func documentCodec(codec pgtype.Codec) bool {
	switch codec.(type) {
	case *pgtype.JSONCodec, *pgtype.JSONBCodec, *pgtype.XMLCodec:
		return true
	}
	return false
}

// plainValue reports an argument or a destination without methods of an application.
func plainValue(value any) bool {
	switch value.(type) {
	case bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64,
		string, []byte, time.Time,
		*bool, *int, *int8, *int16, *int32, *int64, *uint, *uint8, *uint16, *uint32, *uint64, *float32, *float64,
		*string, *[]byte, *time.Time:
		return true
	}
	return false
}

// plainWrappers holds the types in which pgx offers a plain value, or a pointer to
// one, to a codec that does not accept it as it is. It never changes.
var plainWrappers = func() map[reflect.Type]bool {
	wrappers := make(map[reflect.Type]bool)
	for _, value := range []any{
		false, int(0), int8(0), int16(0), int32(0), int64(0), uint(0), uint8(0), uint16(0), uint32(0), uint64(0),
		float32(0), float64(0), "", []byte(nil), time.Time{},
	} {
		if _, wrapped, ok := pgtype.TryWrapBuiltinTypeEncodePlan(value); ok {
			wrappers[reflect.TypeOf(wrapped)] = true
		}
		if _, wrapped, ok := pgtype.TryWrapBuiltinTypeScanPlan(reflect.New(reflect.TypeOf(value)).Interface()); ok {
			wrappers[reflect.TypeOf(wrapped)] = true
		}
	}
	return wrappers
}()

// plainEncoding reports that codec encodes value without code of an application.
func plainEncoding(codec pgtype.Codec, value any) bool {
	switch value.(type) {
	case string, []byte:
		if documentCodec(codec) {
			return true
		}
	}
	return scalarCodec(codec) && (plainValue(value) || plainWrappers[reflect.TypeOf(value)])
}

// plainScan reports that codec fills target without code of an application. The
// named types of pgx are those that its database/sql driver decodes a column into.
func plainScan(codec pgtype.Codec, target any) bool {
	switch target.(type) {
	case *string, *[]byte:
		return scalarCodec(codec) || documentCodec(codec)
	case *pgtype.Uint32, *pgtype.Date, *pgtype.Timestamp, *pgtype.Timestamptz:
		return scalarCodec(codec)
	}
	return scalarCodec(codec) && (plainValue(target) || plainWrappers[reflect.TypeOf(target)])
}

// destination tells which conversion fills the target of a scanned column.
type destination uint8

const (
	// nativeDestination uses pgx's type map, which may call methods of the target.
	nativeDestination destination = iota + 1
	// scannerDestination is a sql.Scanner.
	scannerDestination
	// ordinaryDestination uses database/sql's rules for scalars and calls no method.
	ordinaryDestination
)

// destinations holds what destinationOf found, by type, for the life of the
// program: the answer depends on nothing else, and every column asks for it.
var destinations sync.Map // reflect.Type to destination

// destinationOf keeps the driver's ordinary database/sql scalar and Scanner rules.
func destinationOf(t reflect.Type) destination {
	if known, ok := destinations.Load(t); ok {
		return known.(destination)
	}
	found := findDestination(t)
	destinations.Store(t, found)
	return found
}

func findDestination(t reflect.Type) destination {
	for n := 0; t != nil && n < 64; n++ {
		if t.Implements(reflect.TypeFor[sql.Scanner]()) {
			return scannerDestination
		}
		if t.Implements(reflect.TypeFor[pgtype.ArraySetter]()) || t.Implements(reflect.TypeFor[pgtype.BytesScanner]()) {
			return nativeDestination
		}
		if t.Kind() != reflect.Pointer {
			break
		}
		t = t.Elem()
	}
	if t == nil {
		return ordinaryDestination
	}
	switch t.Kind() {
	case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64, reflect.String, reflect.Interface:
		return ordinaryDestination
	case reflect.Slice:
		if t.Elem().Kind() == reflect.Uint8 {
			return ordinaryDestination
		}
	case reflect.Struct:
		if t.ConvertibleTo(reflect.TypeFor[time.Time]()) {
			return ordinaryDestination
		}
	}
	return nativeDestination
}
