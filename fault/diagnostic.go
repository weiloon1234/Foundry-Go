package fault

import (
	"log/slog"
	"slices"
	"strconv"
)

// Frame is one source location of a contained panic. It never carries argument
// values, locals or the recovered panic value.
type Frame struct {
	// Function is the package-qualified function name reported by the Go runtime.
	Function string `json:"function"`
	// File is the source path recorded in the binary; a -trimpath build records no machine-specific directory.
	File string `json:"file"`
	// Line is the line number within File.
	Line int `json:"line"`
}

// String returns the function name and file location.
func (f Frame) String() string { return f.Function + " " + f.File + ":" + strconv.Itoa(f.Line) }

// Note is one fault found in a failure's error graph. The message comes from a
// framework-owned fault constructor, which never formats causes. For a bare Code
// and for a fault that the application created, Message repeats the code.
type Note struct {
	// Code is the classification of this fault, the value errors.Is matches.
	Code Code `json:"code"`
	// Message is the fault's safe text, or the code again where that text is not the framework's own.
	Message string `json:"message"`
}

// Attribute is a framework-owned, redaction-safe classification such as a
// database error code or an HTTP error code.
type Attribute struct {
	// Key names the classification, such as "http_code", "database_code", "database_sqlstate", "database_condition",
	// "database_operation" or "database_outcome".
	Key string `json:"key"`
	// Value is the framework's identifier for Key, never application error text.
	Value string `json:"value"`
}

// Diagnostic is a bounded, redacted failure summary that is safe to log and to
// export to error reporters. It contains dynamic Go type names, fault notes,
// framework attributes and contained-panic frames. It never contains
// arbitrary Error() text, payloads, credentials or recovered panic values.
type Diagnostic struct {
	// Types holds the Go type names of the errors found in the failure's graph, at most 16.
	Types []string `json:"types,omitempty"`
	// Faults holds the faults found in the graph, at most 8: the framework's own, and those of the application by
	// their code only. An application's fault with the code Panicked, or with a code that the framework does not
	// define, is left out.
	Faults []Note `json:"faults,omitempty"`
	// Attributes holds the classifications that framework errors in the graph contributed, at most 16.
	Attributes []Attribute `json:"attributes,omitempty"`
	// Frames locates the first contained panic found, innermost call first; it is empty when there was none.
	Frames []Frame `json:"frames,omitempty"`
	// Truncated reports that bounds or a failing error method ended inspection.
	Truncated bool `json:"truncated,omitempty"`
}

// IsZero reports whether no failure information was captured.
func (d Diagnostic) IsZero() bool {
	return len(d.Types) == 0 && len(d.Faults) == 0 && len(d.Attributes) == 0 && len(d.Frames) == 0 && !d.Truncated
}

// Clone returns an owned copy whose slices do not alias d.
func (d Diagnostic) Clone() Diagnostic {
	return Diagnostic{Types: slices.Clone(d.Types), Faults: slices.Clone(d.Faults), Attributes: slices.Clone(d.Attributes), Frames: slices.Clone(d.Frames), Truncated: d.Truncated}
}

// LogValue renders the diagnostic as a structured slog group.
func (d Diagnostic) LogValue() slog.Value {
	attrs := make([]slog.Attr, 0, 5)
	if len(d.Types) != 0 {
		attrs = append(attrs, slog.Any("types", slices.Clone(d.Types)))
	}
	if len(d.Faults) != 0 {
		notes := make([]string, len(d.Faults))
		for i, note := range d.Faults {
			notes[i] = string(note.Code) + ": " + note.Message
		}
		attrs = append(attrs, slog.Any("faults", notes))
	}
	for _, attribute := range d.Attributes {
		attrs = append(attrs, slog.String(attribute.Key, attribute.Value))
	}
	if len(d.Frames) != 0 {
		attrs = append(attrs, slog.Any("frames", framesValue(d.Frames)))
	}
	if d.Truncated {
		attrs = append(attrs, slog.Bool("truncated", true))
	}
	return slog.GroupValue(attrs...)
}

func framesValue(frames []Frame) []string {
	rendered := make([]string, len(frames))
	for i, frame := range frames {
		rendered[i] = frame.String()
	}
	return rendered
}
