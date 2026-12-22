// Package imaging inspects and transforms bounded, untrusted raster images.
// Plans are immutable declarations. An Engine owns concurrent processing calls;
// callers retain ownership of input readers and the engine's lifecycle.
package imaging

import (
	"fmt"
	"strings"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// Format identifies an image encoding or container.
type Format string

const (
	// JPEG is read and written by every engine. Output uses quality 85 unless Plan.JPEGQuality sets
	// another. It has no alpha channel, so set Plan.Background for transparent input.
	JPEG Format = "jpeg"
	// PNG is read and written by every engine, including animated PNG; output is lossless.
	PNG Format = "png"
	// WebP is the WebP format. The built-in format table lists it as readable and writable, with animation in both directions; Engine.Capabilities reports what an engine supports.
	WebP Format = "webp"
	// GIF is read and written by every engine, with animation. Output has at most 256 colors and no
	// partial transparency; an image or animation with more colors is dithered to a fixed palette.
	GIF Format = "gif"
	// BMP is the Windows bitmap format: every engine reads its common encodings and writes a single
	// still image.
	BMP Format = "bmp"
	// TIFF is read and written by every engine. Output is Deflate-compressed, and input with several
	// pages needs Plan.Frames(FirstFrame).
	TIFF Format = "tiff"
	// AVIF is the AVIF format. The built-in format table lists it as readable and writable, with animation readable but not writable; Engine.Capabilities reports what an engine supports.
	AVIF Format = "avif"
	// ICO is the Windows icon format: input uses its largest image, the one with the most bits per pixel
	// among equal sizes, and output holds one PNG image of at most 256 by 256 pixels.
	ICO Format = "ico"
	// HEIF needs a libvips runtime with the codec. Output is HEVC at quality 85 unless Plan.HEIFQuality.
	HEIF Format = "heif"
	// HEIC is HEIF encoded with HEVC; both names use the canonical HEIF format.
	HEIC Format = HEIF
	// JPEG2000 needs a libvips runtime with the codec. Output is lossless unless Plan.JPEG2000Quality.
	JPEG2000 Format = "jp2"
	// JPEGXL needs a libvips runtime with the codec. Output is lossless unless Plan.JPEGXLQuality, and
	// animated input cannot keep its animation.
	JPEGXL Format = "jxl"
	// SVG is input only and needs a libvips runtime: a self-contained document is rasterized, and the
	// plan must select a raster output with Plan.Format.
	SVG Format = "svg"
)

// Validate rejects unrecognized formats with an invalid fault; it does not check engine
// availability.
func (f Format) Validate() error {
	if _, ok := portableFormat(f); ok || f.native() {
		return nil
	}
	return invalid("unknown image format")
}

// Extension returns the filename extension without a dot; JPEG uses jpg.
func (f Format) Extension() string {
	if f == JPEG {
		return "jpg"
	}
	return string(f)
}

// MediaType returns the image media type, or an empty string for an unknown format.
func (f Format) MediaType() string {
	switch f {
	case JPEG:
		return "image/jpeg"
	case PNG:
		return "image/png"
	case WebP:
		return "image/webp"
	case GIF:
		return "image/gif"
	case BMP:
		return "image/bmp"
	case TIFF:
		return "image/tiff"
	case AVIF:
		return "image/avif"
	case ICO:
		return "image/vnd.microsoft.icon"
	case HEIF:
		return "image/heif"
	case JPEG2000:
		return "image/jp2"
	case JPEGXL:
		return "image/jxl"
	case SVG:
		return "image/svg+xml"
	default:
		return ""
	}
}

// ParseExtension is a filename convenience, never media validation.
func ParseExtension(extension string) (Format, error) {
	value := strings.ToLower(strings.TrimPrefix(extension, "."))
	switch value {
	case "jpg":
		value = "jpeg"
	case "tif":
		value = "tiff"
	case "heic":
		value = string(HEIF)
	case "j2k", "j2c", "jpc":
		value = string(JPEG2000)
	case "apng":
		value = "png"
	}
	f := Format(value)
	return f, f.Validate()
}

func invalid(message string) error { return safeerror.NewFault(fault.Invalid, message) }
func limited() error {
	return safeerror.NewFault(fault.Invalid, "image exceeds configured resource limits")
}
func unsupported() error {
	return safeerror.NewFault(fault.Invalid, "unsupported image encoding or container")
}
func safeFormat(s fmt.State, text string) { _, _ = s.Write([]byte(text)) }

// ParseMediaType recognizes image media types. Recognition does not imply that
// a particular engine can read or write the format; consult its Capabilities.
func ParseMediaType(media string) (Format, error) {
	media = strings.ToLower(strings.TrimSpace(media))
	switch media {
	case "image/heic":
		return HEIF, nil
	case "image/j2k", "image/jpx":
		return JPEG2000, nil
	}
	for _, capability := range portableFormats() {
		if capability.Format.MediaType() == media {
			return capability.Format, nil
		}
	}
	for _, format := range nativeFormats() {
		if format.MediaType() == media {
			return format, nil
		}
	}
	return "", unsupported()
}
