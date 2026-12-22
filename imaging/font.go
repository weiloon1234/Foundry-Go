package imaging

import (
	"fmt"
	"slices"

	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/gobolditalic"
	"golang.org/x/image/font/gofont/goitalic"
	"golang.org/x/image/font/gofont/gomono"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/sfnt"
)

// MaxFontBytes is the largest font file ParseFont accepts (8 MiB); larger or empty data is refused.
const MaxFontBytes = 8 << 20

// Font owns an immutable TrueType/OpenType font. Load application font assets
// once and reuse them across plans; mutable font faces never escape the engine.
// Font loading is for application assets, not arbitrary uploaded fonts.
type Font struct {
	data []byte
	font *sfnt.Font
}

// ParseFont copies data before parsing. Collections, WOFF and bitmap/color
// fonts are not supported by this portable outline renderer.
func ParseFont(data []byte) (Font, error) {
	if len(data) == 0 || len(data) > MaxFontBytes {
		return Font{}, invalid("invalid image font size")
	}
	owned := slices.Clone(data)
	f, err := sfnt.Parse(owned)
	if err != nil {
		return Font{}, invalid("invalid image font")
	}
	return Font{data: owned, font: f}, nil
}

// String returns a label without exposing font data.
func (Font) String() string { return "image font" }

// GoString returns a label without exposing font data.
func (Font) GoString() string { return "image font" }

// Format writes a label without exposing font data.
func (Font) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte("image font")) }

// FontStyle selects a bundled Go font.
type FontStyle uint8

const (
	// FontRegular selects the Go Regular face; it is the zero value.
	FontRegular FontStyle = iota
	// FontBold selects the Go Bold face.
	FontBold
	// FontItalic selects the Go Italic face.
	FontItalic
	// FontBoldItalic selects the Go Bold Italic face.
	FontBoldItalic
	// FontMono selects Go Mono, a fixed-width face.
	FontMono
)

// BuiltinFont loads one of the Go fonts already included with Foundry. Apps
// need no font download, filesystem path or additional Go dependency.
func BuiltinFont(style FontStyle) (Font, error) {
	switch style {
	case FontRegular:
		return ParseFont(goregular.TTF)
	case FontBold:
		return ParseFont(gobold.TTF)
	case FontItalic:
		return ParseFont(goitalic.TTF)
	case FontBoldItalic:
		return ParseFont(gobolditalic.TTF)
	case FontMono:
		return ParseFont(gomono.TTF)
	default:
		return Font{}, invalid("invalid built-in image font")
	}
}
