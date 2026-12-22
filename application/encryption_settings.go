package application

import (
	"github.com/weiloon1234/Foundry-Go/clock"
	"github.com/weiloon1234/Foundry-Go/config"
	"github.com/weiloon1234/Foundry-Go/encryption"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/secret"
)

// EncryptionKeySettings is one retired key retained to decrypt and re-encrypt
// existing data. Key is 32 bytes encoded as unpadded base64url.
//
//foundry:config
type EncryptionKeySettings struct {
	// Key is the retired material of the key ID that names this entry; it still decrypts what was written
	// under that ID.
	Key secret.String
}

// EncryptionKeys maps retired key IDs to their material.
type EncryptionKeys map[encryption.KeyID]EncryptionKeySettings

// UnmarshalText decodes the encryption key table and replaces the receiver only on success.
func (m *EncryptionKeys) UnmarshalText(data []byte) error {
	schema, err := EncryptionKeySettingsConfigSchema()
	if err != nil {
		return err
	}
	values, err := config.DecodeTable(string(data), schema, func(encryption.KeyID) EncryptionKeySettings { return EncryptionKeySettings{} }, nil)
	if err != nil {
		return err
	}
	*m = values
	return nil
}

// EncryptionSettings configures the application key ring. KeyID names the
// active key and Key holds its material (32 bytes, unpadded base64url, for
// example from encryption.GenerateKey). Previous retains retired keys so
// existing data stays readable until it is re-encrypted. Load Key and previous
// keys from secret files or environment (NAME_FILE); never commit them. An
// empty KeyID disables application encryption.
type EncryptionSettings struct {
	// KeyID is the semantic name stored with everything the active key encrypts. Never give an existing ID
	// other material.
	KeyID encryption.KeyID
	// Key is the secret material of KeyID. Setting it without a KeyID fails Build.
	Key secret.String
	// Previous maps at most 31 retired key IDs to their material. It must not repeat KeyID, and entries
	// without a KeyID fail Build.
	Previous EncryptionKeys `config:",secret"`
}

// Enabled reports whether an active key is configured.
func (s EncryptionSettings) Enabled() bool { return s.KeyID != "" }

// keyring validates and parses the configured keys. It performs no I/O.
func (s EncryptionSettings) keyring() (*encryption.Keyring, error) {
	if !s.Enabled() {
		if s.Key.IsZero() && len(s.Previous) == 0 {
			return nil, nil
		}
		return nil, safeerror.NewFault(fault.Invalid, "application encryption keys require an active key ID")
	}
	if len(s.Previous) >= encryption.MaxKeys {
		return nil, safeerror.NewFault(fault.Invalid, "too many retained encryption keys")
	}
	active, err := encryption.ParseKey(s.KeyID, s.Key)
	if err != nil {
		return nil, err
	}
	keys := []encryption.Key{active}
	for id, retained := range s.Previous {
		if id == s.KeyID {
			return nil, safeerror.NewFault(fault.Duplicate, "the active encryption key is also listed as a previous key")
		}
		key, err := encryption.ParseKey(id, retained.Key)
		if err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return encryption.NewKeyring(s.KeyID, keys...)
}

// EncryptionProvider names the module that registers the key ring under EncryptionKey. It exists only when
// Encryption.KeyID is set.
const EncryptionProvider foundation.ProviderID = "foundry.application.encryption"

// EncryptionKey resolves the application key ring when Encryption.KeyID is set.
var EncryptionKey = foundation.NewKey[*encryption.Keyring](string(EncryptionProvider))

// registerEncryption provides the key ring Build parsed before acquiring any
// resource; the same instance serves every database connection.
func registerEncryption(builder *foundation.Builder, keyring *encryption.Keyring) {
	if keyring == nil {
		return
	}
	builder.Register(foundation.Module{Name: EncryptionProvider, OnRegister: func(r *foundation.Registrar) error {
		return foundation.Provide(r, EncryptionKey, keyring)
	}})
}

// Encryption returns the application key ring: new data uses the active key and
// retained previous keys decrypt existing data. It fails with fault.Missing
// when Encryption.KeyID is not configured.
func (s Services) Encryption() (*encryption.Keyring, error) {
	keyring, err := Resolve(s, EncryptionKey)
	if err != nil {
		return nil, safeerror.WrapFault(fault.Missing, "application encryption keys are not configured", err)
	}
	return keyring, nil
}

// CookieEncrypter encrypts cookies with the application key ring and clock, for
// Cookie.Encrypted. Rotating the key keeps existing cookies readable while the
// previous key is retained.
func (s Services) CookieEncrypter() (http.CookieEncrypter, error) {
	keyring, err := s.Encryption()
	if err != nil {
		return http.CookieEncrypter{}, err
	}
	source := s.clock
	if source == nil {
		source = clock.System{}
	}
	return http.NewCookieEncrypter(keyring, source)
}
