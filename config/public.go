package config

import (
	"fmt"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// PublicKind classifies the browser validation and decoding applied to a public setting.
type PublicKind string

const (
	// PublicString accepts any text, limited by PublicSetting.MaxLength when that is positive.
	PublicString PublicKind = "string"
	// PublicBoolean accepts true, false, 1 or 0 and decodes to a TypeScript boolean.
	PublicBoolean PublicKind = "boolean"
	// PublicNumber accepts a finite decimal or scientific number, or an unsigned 0x, 0o or 0b integer, and decodes
	// to a TypeScript number.
	PublicNumber PublicKind = "number"
	// PublicLocale marks a string setting that the generated client accepts only if it is a supported locale of the
	// contract manifest, or a valid locale when the manifest has no locale catalog. The Go config does not check it.
	PublicLocale PublicKind = "locale"
	// PublicFormatLocale accepts a locale tag for Intl date and number formatting. It need not be in the locale catalog.
	PublicFormatLocale PublicKind = "format_locale"
	// PublicCurrency accepts an upper-case ISO 4217 code that the browser's Intl supports.
	PublicCurrency PublicKind = "currency"
	// PublicTimeZone accepts a time zone name that the browser's Intl.DateTimeFormat accepts, such as Asia/Kuala_Lumpur.
	PublicTimeZone PublicKind = "time_zone"
	// PublicEnum accepts only one of PublicSetting.EnumCases and types the property as the union of those cases.
	PublicEnum PublicKind = "enum"
)

// Validate checks that the public configuration kind is supported; the empty kind is allowed.
func (k PublicKind) Validate() error {
	switch k {
	case "", PublicString, PublicBoolean, PublicNumber, PublicLocale, PublicFormatLocale, PublicCurrency, PublicTimeZone, PublicEnum:
		return nil
	default:
		return safeerror.NewFault(fault.Invalid, fmt.Sprintf("unsupported public config kind %q", string(k)))
	}
}

// PublicSetting is a browser-visible configuration setting declared in Go.
// Optional settings decode missing or blank browser values as undefined and cannot declare a non-empty fallback.
type PublicSetting struct {
	// Name is the property of the generated PublicEnv type that holds the decoded value. It must be a unique
	// JavaScript identifier.
	Name string `json:"name"`
	// Env is the unique, full environment variable name the browser build reads, such as VITE_APP_NAME. It must be a
	// JavaScript identifier: it becomes an unquoted TypeScript object key. Go configuration loading ignores it.
	Env string `json:"env"`
	// Description is bundled into browser code and quoted in the client's validation errors, so keep private notes
	// out. Generated settings copy it from the field's Go comment.
	Description string `json:"description,omitempty"`
	// Fallback is the text the client uses when the variable is absent or blank. TypeScript generation refuses one
	// that is invalid for Kind; a PublicString setting may leave it empty and an Optional one must. Go configuration
	// loading does not apply it.
	Fallback string `json:"fallback,omitzero"`
	// Optional adds undefined to the TypeScript type of the property. A supplied value is still validated against Kind.
	Optional bool `json:"optional,omitempty"`
	// Kind selects the client's validation and TypeScript type. Empty means PublicString.
	Kind PublicKind `json:"kind"`
	// MaxLength is the most UTF-16 code units a PublicString value may have after trimming; zero means no limit.
	// Other kinds ignore it.
	MaxLength int `json:"max_length,omitzero"`
	// EnumCases lists the accepted texts of a PublicEnum setting, with integer cases written in decimal.
	// TypeScript generation refuses a PublicEnum setting without cases.
	EnumCases []string `json:"enum_cases,omitempty"`
}
