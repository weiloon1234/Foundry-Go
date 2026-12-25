package notifications

import (
	"testing"

	store "github.com/weiloon1234/Foundry-Go/internal/notificationstore"
	"github.com/weiloon1234/Foundry-Go/model"
)

// Stored notifications are checked against these digests, and mail providers get the
// delivery key to refuse a repeated message. A change makes notifications that wait
// during an upgrade invalid, or lets a provider send one of them again.
func TestStoredNotificationsKeepTheirDigests(t *testing.T) {
	id, err := model.ParseID[store.Envelope]("0193fd8c-2075-7000-8000-000000000001")
	if err != nil {
		t.Fatal(err)
	}
	if got := deliveryKey(id, "mail"); got != "dd11d2073022bdcd8e8b7cb03a5a1b6ff4b87e62e7e7129b4939dac597ab01b6" {
		t.Error("the key of a delivery changed", got)
	}
	definition := &registration{key: registrationKey{recipient: "members", name: "orders.shipped", version: 2}, scope: "scope"}
	if got := fingerprintWith(definition, `"7"`, `{"order":7}`, []string{"mail:mail", "database:database"}); got != "3b3f3028bc4f4d2b50bb80ec7eed9f214473fd47ac7b5e285dffbb2495711550" {
		t.Error("the fingerprint of a notification changed", got)
	}
}
