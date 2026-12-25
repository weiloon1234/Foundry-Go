package http

import (
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/encryption"
	"github.com/weiloon1234/Foundry-Go/secret"
	"github.com/weiloon1234/Foundry-Go/testkit"
)

// Mails hold signed URLs and browsers hold signed cookies. The texts below were
// issued under a fixed key and clock; a release that signs or reads them
// differently refuses every value that is already out there.
func TestIssuedSignedURLsStayValid(t *testing.T) {
	const pattern, target, query = "/downloads/{name}", "/downloads/a%2Fb?q=a+b%2Bc", "q=a+b%2Bc"
	signer := urlTestSigner(t, testkit.NewClock(urlTestTime))
	signer.policy.permanent = true
	for _, issued := range []struct {
		form   signedURLForm
		origin Origin
		text   string
	}{
		{signedURLForm{}, urlTestOrigin, "/downloads/a%2Fb?q=a+b%2Bc&expires=1789387260&signature=v1.url-key.afKkhuIwHnjUT_ffYo5v2-bnpRCooVukUmyT3vQn6ks"},
		{signedURLForm{relative: true}, "", "/downloads/a%2Fb?q=a+b%2Bc&expires=1789387260&signature=r1.url-key.enFcph26qPLzZo_KKLFe7sGvtj-FrBBfKD3__-TeT7E"},
		{signedURLForm{permanent: true}, urlTestOrigin, "/downloads/a%2Fb?q=a+b%2Bc&signature=v1.url-key.wKXwupqKgyfaES5IHmWpr53VAQNbsrJZKKxk-nupY5E"},
	} {
		signed, err := signer.sealForm(t.Context(), urlTestSpec(), pattern, urlTestOrigin, target, urlTestTime.Add(time.Minute), issued.form)
		if err != nil || signed != string(issued.origin)+issued.text {
			t.Errorf("signed URL of %+v changed: %s %v", issued.form, signed, err)
		}
		if got, err := signer.open(t.Context(), urlTestSpec(), pattern, urlTestOrigin, issued.text); err != nil || got != query {
			t.Errorf("issued URL of %+v refused: %q %v", issued.form, got, err)
		}
	}
}

func TestIssuedCookiesStayValid(t *testing.T) {
	now := testkit.NewClock(urlTestTime)
	options := DefaultCookieOptions()
	options.MaxAge = time.Hour
	declared := DefineCookie("__Host-preference", StringCookie[string](), options)

	signed := declared.Signed(cookieTestSigner(t, cookieTestKeys(t, "cookie-key"), now))
	const issued = "v1.cookie-key.1789390800.Y29tcGFjdDsgd2lkZQ.0zFQ8CNH78huxOWAhPcbbMs_gfrrABE-jdgjF0a_5Qc"
	if text := signedWire(t, signed, "compact; wide"); text != issued {
		t.Error("signed cookie changed", text)
	}
	got, err := signed.Read(cookieRequest(signed.Name(), issued))
	if text, _ := got.Get(); err != nil || text != "compact; wide" {
		t.Error("issued signed cookie refused", text, err)
	}

	key, err := encryption.ParseKey("primary", secret.New("AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8"))
	if err != nil {
		t.Fatal(err)
	}
	encrypter, err := NewCookieEncrypter(encryptedCookieKeyring(t, key.ID(), key), now)
	if err != nil {
		t.Fatal(err)
	}
	encrypted := declared.Encrypted(encrypter)
	got, err = encrypted.Read(cookieRequest(encrypted.Name(), "fg1:primary:oKGio6SlpqeoqaqrkClSHHLzO4xbVb_jN1SjsR3cOHPmjGIb9WpDopxQWcZAUShMd8g4314SsQ"))
	if text, _ := got.Get(); err != nil || text != "compact; wide" {
		t.Error("issued encrypted cookie refused", text, err)
	}
}
