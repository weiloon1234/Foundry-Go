// Package logging constructs application-owned structured loggers with safe
// defaults. It never changes slog.Default or installs a global subscriber.
package logging

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/weiloon1234/Foundry-Go/secret"
)

// Options configures the standard JSON handler.
type Options struct {
	// Level is the lowest level written; nil means slog.LevelInfo. A *slog.LevelVar changes it while the logger runs.
	Level slog.Leveler
	// AddSource adds the source function, file and line of the logging call to each record.
	AddSource bool
	// Location selects log timestamps. Nil means UTC. The value is snapshotted.
	Location *time.Location
}

// JSON uses slog's structured JSON handler, redacting common credential keys
// and respecting typed slog.LogValuer values such as secret.String. Unknown
// nested application objects must still use explicit safe logging contracts.
func JSON(writer io.Writer, options Options) *slog.Logger {
	return slog.New(Correlate(newHandler(writer, options, JSONFormat)))
}

// newHandler is the shared redacting encoder without correlation. Both formats
// run the same level, time and redaction rules; JSONFormat and the empty format
// select the JSON handler.
func newHandler(writer io.Writer, options Options, format SinkFormat) slog.Handler {
	location := *time.UTC
	if options.Location != nil {
		// time.Local loads on first use through its own pointer, which a copy
		// does not have. String loads it before the value is copied.
		_ = options.Location.String()
		location = *options.Location
	}
	text := format == TextFormat
	handlerOptions := &slog.HandlerOptions{
		Level: options.Level, AddSource: options.AddSource,
		ReplaceAttr: func(groups []string, attribute slog.Attr) slog.Attr {
			if len(groups) == 0 && attribute.Key == slog.TimeKey && attribute.Value.Kind() == slog.KindTime {
				return slog.Time(attribute.Key, attribute.Value.Time().In(&location))
			}
			if sensitiveKey(attribute.Key) {
				return slog.String(attribute.Key, secret.Redacted)
			}
			for _, group := range groups {
				if sensitiveKey(group) {
					return slog.String(attribute.Key, secret.Redacted)
				}
			}
			if text && attribute.Value.Kind() == slog.KindAny {
				attribute.Value = textValue(attribute.Value)
			}
			return attribute
		},
	}
	if text {
		return slog.NewTextHandler(writer, handlerOptions)
	}
	return slog.NewJSONHandler(writer, handlerOptions)
}

// textValue encodes an arbitrary value the way the JSON handler does. The text
// handler would print unexported and `json:"-"` fields of a struct, which the
// JSON path never writes.
func textValue(value slog.Value) (result slog.Value) {
	object := value.Any()
	if _, source := object.(*slog.Source); source {
		return value
	}
	// The handler's own panic guard does not cover attribute replacement.
	defer func() {
		if recover() != nil {
			result = slog.StringValue("!PANIC")
		}
	}()
	if failure, ok := object.(error); ok {
		if _, marshals := object.(json.Marshaler); !marshals {
			return slog.StringValue(failure.Error())
		}
	}
	var output bytes.Buffer
	encoder := json.NewEncoder(&output)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(object); err != nil {
		return slog.StringValue("!ERROR:" + err.Error())
	}
	encoded := bytes.TrimSuffix(output.Bytes(), []byte("\n"))
	var decoded string
	if len(encoded) > 0 && encoded[0] == '"' && json.Unmarshal(encoded, &decoded) == nil {
		return slog.StringValue(decoded)
	}
	return slog.StringValue(string(encoded))
}

func sensitiveKey(key string) bool {
	key = strings.ToLower(strings.ReplaceAll(key, "-", "_"))
	if dot := strings.LastIndexByte(key, '.'); dot >= 0 {
		key = key[dot+1:]
	}
	switch key {
	case "password", "password_hash", "secret", "client_secret", "token", "access_token", "refresh_token", "authorization", "cookie", "set_cookie", "api_key", "access_key", "secret_key", "credentials", "tracestate", "trace_state":
		return true
	}
	return false
}
