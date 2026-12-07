package codec

import (
	"bytes"
	"database/sql/driver"
	"encoding/json"

	"github.com/weiloon1234/Foundry-Go/value"
)

// PostgreSQL JSONB text adds at most one space per comma or colon outside
// strings. Twice the compact limit bounds even that worst-case expansion.
const maxJSONScanBytes = 2 * value.JSONMaxBytes

// JSON persists an immutable typed JSON snapshot as PostgreSQL JSONB. SQL NULL
// remains separate from an explicitly nullable JSON payload.
func JSON[T any]() Codec[value.JSON[T]] {
	return typed(TypeJSON, func(v value.JSON[T]) (driver.Value, error) { return v.Text() }, func(source any) (value.JSON[T], error) {
		if data, ok := source.([]byte); ok && len(data) > maxJSONScanBytes {
			return value.JSON[T]{}, invalid()
		}
		encoded, err := text(source)
		if err != nil {
			return value.JSON[T]{}, err
		}
		if len(encoded) > maxJSONScanBytes {
			return value.JSON[T]{}, invalid()
		}
		if len(encoded) > value.JSONMaxBytes {
			var compact bytes.Buffer
			if err := json.Compact(&compact, []byte(encoded)); err != nil || compact.Len() > value.JSONMaxBytes {
				return value.JSON[T]{}, invalid()
			}
			encoded = compact.String()
		}
		return value.ParseJSON[T](encoded)
	})
}
