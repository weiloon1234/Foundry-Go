package http

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/weiloon1234/Foundry-Go/clock"
	"github.com/weiloon1234/Foundry-Go/encryption"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/nilvalue"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/secret"
)

type cookieEncryptionError string

// Error returns the cookie encryption error code text.
func (e cookieEncryptionError) Error() string { return string(e) }

// ErrInvalidEncryptedCookie identifies malformed, tampered, expired, rescoped
// or retired-key encrypted cookies through errors.Is. Transport reads wrap it as
// a shared BadRequest.
const ErrInvalidEncryptedCookie cookieEncryptionError = "invalid encrypted cookie"

// encryptedCookiePurpose separates cookie ciphertexts from every other use of
// the same keyring; the cookie scope is the authenticated binding.
const encryptedCookiePurpose encryption.Purpose = "foundry.cookie.v1"

// CookieEncrypter supplies confidentiality, integrity, scope binding, expiry and
// key rotation through the application's encryption keyring (AES-256-GCM).
// New values use the keyring's active key; retained keys decrypt existing
// values, so rotation keeps sessions readable until an old key is removed. It
// does not revoke values or prevent replay before expiry.
type CookieEncrypter struct {
	keyring *encryption.Keyring
	clock   clock.Clock
}

// String returns the redaction marker without exposing encryption keys.
func (e CookieEncrypter) String() string { return secret.Redacted }

// GoString returns the redaction marker without exposing encryption keys.
func (e CookieEncrypter) GoString() string { return secret.Redacted }

// Format writes the redaction marker without exposing encryption keys.
func (CookieEncrypter) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte(secret.Redacted)) }

// NewCookieEncrypter validates and binds the keyring and application clock.
func NewCookieEncrypter(keyring *encryption.Keyring, applicationClock clock.Clock) (CookieEncrypter, error) {
	encrypter := CookieEncrypter{keyring: keyring, clock: applicationClock}
	if err := encrypter.Validate(); err != nil {
		return CookieEncrypter{}, err
	}
	return encrypter, nil
}

// Validate checks the keyring and requires a non-nil application clock.
func (e CookieEncrypter) Validate() error {
	if err := e.keyring.Validate(); err != nil {
		return err
	}
	if nilvalue.Is(e.clock) {
		return safeerror.NewFault(fault.Invalid, "cookie encrypter requires an application clock")
	}
	return nil
}

func encryptedCookieBinding(name CookieName, options CookieOptions) (encryption.Context, error) {
	return encryption.NewContext(encryptedCookiePurpose, secret.New(cookieScope(name, options)))
}

// seal encrypts "v1.<expires>.<text>"; expiry zero means a session cookie.
func (e CookieEncrypter) seal(ctx context.Context, name CookieName, options CookieOptions, text string) (string, error) {
	now, err := signingTime(e.clock, "cookie encryption clock")
	if err != nil {
		return "", err
	}
	var expires int64
	switch {
	case options.MaxAge > 0:
		expires = now.Add(options.MaxAge).Unix()
	case !options.Expires.IsZero():
		expires = options.Expires.Unix()
	}
	if (options.MaxAge > 0 || !options.Expires.IsZero()) && expires <= now.Unix() {
		return "", safeerror.NewFault(fault.Invalid, "encrypted cookie expiry must be in the future")
	}
	binding, err := encryptedCookieBinding(name, options)
	if err != nil {
		return "", err
	}
	ciphertext, err := e.keyring.Encrypt(ctx, binding, secret.New("v1."+strconv.FormatInt(expires, 10)+"."+text))
	if err != nil {
		return "", err
	}
	if len(ciphertext.Encoded()) > MaxCookieBytes {
		return "", safeerror.NewFault(fault.Invalid, "encrypted cookie exceeds its envelope bound")
	}
	return ciphertext.Encoded(), nil
}

func (e CookieEncrypter) open(ctx context.Context, name CookieName, options CookieOptions, envelope string) (string, error) {
	if len(envelope) > MaxCookieBytes {
		return "", safeerror.Owned(string(ErrInvalidEncryptedCookie), ErrInvalidEncryptedCookie)
	}
	ciphertext, err := encryption.ParseCiphertext(envelope)
	if err != nil {
		return "", safeerror.Owned(string(ErrInvalidEncryptedCookie), ErrInvalidEncryptedCookie)
	}
	binding, err := encryptedCookieBinding(name, options)
	if err != nil {
		return "", err
	}
	plain, err := e.keyring.Decrypt(ctx, binding, ciphertext)
	if err != nil {
		if canceled := ctx.Err(); canceled != nil {
			return "", canceled
		}
		return "", safeerror.Owned(string(ErrInvalidEncryptedCookie), ErrInvalidEncryptedCookie)
	}
	version, rest, ok := strings.Cut(plain.Reveal(), ".")
	expiresText, text, found := strings.Cut(rest, ".")
	if !ok || !found || version != "v1" {
		return "", safeerror.Owned(string(ErrInvalidEncryptedCookie), ErrInvalidEncryptedCookie)
	}
	expires, err := strconv.ParseInt(expiresText, 10, 64)
	if err != nil || expires < 0 || strconv.FormatInt(expires, 10) != expiresText {
		return "", safeerror.Owned(string(ErrInvalidEncryptedCookie), ErrInvalidEncryptedCookie)
	}
	if expires != 0 {
		now, err := signingTime(e.clock, "cookie encryption clock")
		if err != nil {
			return "", err
		}
		if now.Unix() >= expires {
			return "", safeerror.Owned(string(ErrInvalidEncryptedCookie), ErrInvalidEncryptedCookie)
		}
	}
	return text, nil
}
