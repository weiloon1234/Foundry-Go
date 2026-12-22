package email

import (
	"encoding/json"
	"fmt"
	"github.com/weiloon1234/Foundry-Go/internal/emaildiag"
	"log/slog"
	"net/mail"
	"reflect"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/weiloon1234/Foundry-Go/contract"
)

// Address is one validated ASCII mailbox with an optional UTF-8 display name.
// SMTPUTF8 local parts and IDN conversion are deliberately not implicit.
type Address struct{ mailbox, name string }

// MaxAddressBytes is the longest address header text, display name included, that ParseAddress and text or
// JSON decoding accept.
const MaxAddressBytes = 1024

// MaxMailboxBytes is the longest mailbox (local@domain) NewAddress accepts; the local part is also limited
// to 64 bytes.
const MaxMailboxBytes = 254

// MaxDisplayNameBytes is the longest display name, in UTF-8 bytes, NewAddress accepts.
const MaxDisplayNameBytes = 256

// ParseAddress parses an address header and validates its mailbox and display name.
func ParseAddress(text string) (Address, error) {
	if len(text) > MaxAddressBytes || !headerText(text) {
		return Address{}, emaildiag.Failure(Construction)
	}
	parsed, err := mail.ParseAddress(text)
	if err != nil {
		return Address{}, emaildiag.Failure(Construction)
	}
	return NewAddress(parsed.Address, parsed.Name)
}

// NewAddress validates a mailbox and display name, returning a construction failure for invalid
// input.
func NewAddress(mailbox, name string) (Address, error) {
	if len(mailbox) > MaxMailboxBytes || len(name) > MaxDisplayNameBytes || !headerText(mailbox) || !headerText(name) {
		return Address{}, emaildiag.Failure(Construction)
	}
	for _, c := range mailbox {
		if c < 33 || c > 126 {
			return Address{}, emaildiag.Failure(Construction)
		}
	}
	parsed, err := mail.ParseAddress(mailbox)
	if err != nil || parsed.Address != mailbox || parsed.Name != "" {
		return Address{}, emaildiag.Failure(Construction)
	}
	local, domain, ok := strings.Cut(mailbox, "@")
	if !ok || local == "" || domain == "" || len(local) > 64 || strings.Contains(domain, "@") {
		return Address{}, emaildiag.Failure(Construction)
	}
	return Address{mailbox: mailbox, name: name}, nil
}

// Validate checks the mailbox and display name using NewAddress.
func (a Address) Validate() error { _, err := NewAddress(a.mailbox, a.name); return err }

// Mailbox returns the mailbox without its display name.
func (a Address) Mailbox() string { return a.mailbox }

// Name returns the display name.
func (a Address) Name() string { return a.name }

// Header explicitly reveals the formatted mailbox. Generic formatting is redacted.
func (a Address) Header() string { return (&mail.Address{Address: a.mailbox, Name: a.name}).String() }

// Format writes a fixed label without exposing the address.
func (Address) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte("email address")) }

// LogValue returns a fixed log label without exposing the address.
func (Address) LogValue() slog.Value { return slog.StringValue("email address") }

// MarshalJSON validates and encodes the address header as a JSON string.
func (a Address) MarshalJSON() ([]byte, error) {
	if err := a.Validate(); err != nil {
		return nil, err
	}
	return json.Marshal(a.Header())
}

// UnmarshalJSON decodes and validates an address header, replacing the receiver only on success.
func (a *Address) UnmarshalJSON(data []byte) error {
	if a == nil || len(data) > MaxAddressBytes*6+2 {
		return emaildiag.Failure(Construction)
	}
	var text string
	if err := json.Unmarshal(data, &text); err != nil {
		return emaildiag.Failure(Construction)
	}
	parsed, err := ParseAddress(text)
	if err != nil {
		return err
	}
	*a = parsed
	return nil
}
func headerText(text string) bool {
	if !utf8.ValidString(text) {
		return false
	}
	for _, c := range text {
		if unicode.IsControl(c) {
			return false
		}
	}
	return true
}

// JSONContract is the single scalar wire declaration used by generated DTOs and
// contract export. Display-name mailboxes are strings, not OpenAPI email-format
// strings; NewAddress/ParseAddress retain the stricter runtime mailbox checks.
func (Address) JSONContract() contract.JSON[Address] {
	typ := reflect.TypeFor[Address]()
	id := contract.TypeID(typ.PkgPath() + "." + typ.Name())
	return contract.DefineJSONValue[Address](contract.Schema{Root: id, Types: []contract.Type{{ID: id, Kind: contract.StringKind, NonEmpty: true}}})
}

// Text configuration reuses the same mailbox parser as message construction.
func (a Address) MarshalText() ([]byte, error) {
	if err := a.Validate(); err != nil {
		return nil, err
	}
	return []byte(a.Header()), nil
}

// UnmarshalText parses an address header, replacing the receiver only on success.
func (a *Address) UnmarshalText(data []byte) error {
	if a == nil {
		return emaildiag.Failure(Construction)
	}
	parsed, err := ParseAddress(string(data))
	if err != nil {
		return err
	}
	*a = parsed
	return nil
}
